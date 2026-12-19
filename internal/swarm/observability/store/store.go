// TrajectoryStore 的 SQLite 骨架：DDL、初始化（含不兼容库归档）、关闭与 epoch 维护。
// Python: jiuwenswarm/observability/store.py:1-497（骨架段）与 1033-1064/1401-1485（init 路径助手）、2567-2660（小助手）。
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

const logComponent = logger.ComponentChannel

// ──────────────────────────── 常量 ────────────────────────────

// schemaVersion 当前 schema 版本；旧版本库在重建前先归档（store.py:22）。
// 归档保留原 schema 供离线历史访问。
const schemaVersion = 6

// busyTimeoutMs 写连接 busy_timeout（store.py:23）。
const busyTimeoutMs = 5000

// absentStoreEpoch 缺省 epoch 哨兵（store.py:25）。
const absentStoreEpoch = "absent"

// 归档 JSONL 契约：版本 3 为按提交序的内容寻址行流（store.py:27-29）。
const (
	// TrajectoryArchiveFormat 归档格式标识
	TrajectoryArchiveFormat = "openjiuwen.trajectory.archive"
	// TrajectoryArchiveVersion 归档格式版本
	TrajectoryArchiveVersion = 3
)

// schemaSQL 建表脚本（store.py:100-337 _SCHEMA_SQL 逐字翻译，注释语义保留）。
const schemaSQL = `
CREATE TABLE IF NOT EXISTS otlp_span_records (
    ingest_seq INTEGER PRIMARY KEY AUTOINCREMENT,
    trace_id TEXT NOT NULL,
    span_id TEXT NOT NULL,
    parent_span_id TEXT,
    session_id TEXT,
    request_id TEXT,
    run_id TEXT,
    agent_mode TEXT,
    execution_subject_id TEXT NOT NULL DEFAULT 'main',
    execution_subject_display_name TEXT,
    execution_subject_kind TEXT,
    execution_subject_parent_id TEXT,
    start_time_unix_nano INTEGER NOT NULL,
    end_time_unix_nano INTEGER NOT NULL,
    schema_version TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'processor',
    created_at INTEGER NOT NULL,
    has_error INTEGER NOT NULL DEFAULT 0,
    raw_json BLOB NOT NULL,
    raw_sha256 TEXT NOT NULL,
    UNIQUE(trace_id, span_id)
);

CREATE INDEX IF NOT EXISTS idx_otlp_records_session_start_ingest
    ON otlp_span_records(session_id, start_time_unix_nano DESC, ingest_seq DESC);
CREATE INDEX IF NOT EXISTS idx_otlp_records_session_ingest
    ON otlp_span_records(session_id, ingest_seq);
CREATE INDEX IF NOT EXISTS idx_otlp_records_session_request_ingest
    ON otlp_span_records(session_id, request_id, ingest_seq);
CREATE INDEX IF NOT EXISTS idx_otlp_records_trace_ingest
    ON otlp_span_records(trace_id, ingest_seq);

CREATE TABLE IF NOT EXISTS otlp_record_conflicts (
    conflict_id INTEGER PRIMARY KEY AUTOINCREMENT,
    trace_id TEXT NOT NULL,
    span_id TEXT NOT NULL,
    existing_sha256 TEXT NOT NULL,
    incoming_sha256 TEXT NOT NULL,
    source TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_otlp_conflicts_identity
    ON otlp_record_conflicts(trace_id, span_id, created_at);

CREATE TABLE IF NOT EXISTS trajectory_store_state (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    store_epoch TEXT NOT NULL,
    max_ingest_seq INTEGER NOT NULL,
    max_change_seq INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS trajectory_current_records (
    trace_id TEXT NOT NULL,
    span_id TEXT NOT NULL,
    parent_span_id TEXT,
    session_id TEXT,
    request_id TEXT,
    run_id TEXT,
    agent_mode TEXT,
    execution_subject_id TEXT NOT NULL DEFAULT 'main',
    execution_subject_display_name TEXT,
    execution_subject_kind TEXT,
    execution_subject_parent_id TEXT,
    lifecycle TEXT NOT NULL,
    record_revision INTEGER NOT NULL,
    change_seq INTEGER NOT NULL,
    start_time_unix_nano INTEGER NOT NULL,
    observed_time_unix_nano INTEGER NOT NULL,
    end_time_unix_nano INTEGER NOT NULL,
    schema_version TEXT NOT NULL,
    source TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    has_error INTEGER NOT NULL DEFAULT 0,
    raw_json BLOB NOT NULL,
    raw_size_bytes INTEGER NOT NULL DEFAULT 0,
    raw_sha256 TEXT NOT NULL,
    update_kind TEXT NOT NULL,
    -- retention 按载荷一次性投影出的分组与分页列：viewer 列举的 subject、
    -- 是否被 viewer 投影、以及它声明的 turn。
    view_subject_id TEXT NOT NULL,
    view_subject_kind TEXT NOT NULL,
    view_subject_session_id TEXT,
    view_projected INTEGER NOT NULL DEFAULT 0,
    turn_id TEXT,
    turn_number INTEGER,
    PRIMARY KEY(trace_id, span_id)
);

CREATE INDEX IF NOT EXISTS idx_trajectory_current_session_change
    ON trajectory_current_records(session_id, change_seq);
-- 一个 execution subject 的记录按提交序排列，这是读者端到端跟随的链，
-- 也是详情读面依赖的索引。
CREATE INDEX IF NOT EXISTS idx_trajectory_current_subject_change
    ON trajectory_current_records(session_id, execution_subject_id, change_seq);
CREATE INDEX IF NOT EXISTS idx_trajectory_current_trace_change
    ON trajectory_current_records(trace_id, change_seq);

-- 一轮帧所属的 span 只命名一次，而不是每帧重复。一轮流式输出从单个 span
-- 发出几百帧，32 字符 trace id 加 16 字符 span id 若逐帧重复代价不可接受。
CREATE TABLE IF NOT EXISTS trajectory_frame_spans (
    span_ref INTEGER PRIMARY KEY AUTOINCREMENT,
    execution_subject_id TEXT NOT NULL,
    trace_id TEXT NOT NULL,
    span_id TEXT NOT NULL,
    UNIQUE (trace_id, span_id)
);

-- 一条模型流帧。帧是追加式的小增量：一帧陈述答案的一段，从不陈述全部，
-- 因此流式一轮的代价是它实际产出的大小而不是长度的平方。
--
-- 帧的内容是 text、arguments_delta 与工具身份；帧自身身份是 span_ref 与
-- sequence，来源信息不在此重复。
--
-- 帧只在它代表的答案未完成时存在；span 的终态记录完整陈述该答案，因此默认
-- 帧随该记录提交而清除；discard_final_span_frames=false 则保留到 turn 页
-- 生命周期结束（逐帧回放已完成答案所需）。
CREATE TABLE IF NOT EXISTS trajectory_stream_frames (
    frame_seq INTEGER PRIMARY KEY AUTOINCREMENT,
    span_ref INTEGER NOT NULL REFERENCES trajectory_frame_spans(span_ref),
    sequence INTEGER NOT NULL,
    -- 模型流可陈述种类的代码，而非逐帧拼出单词。
    kind INTEGER NOT NULL,
    text TEXT,
    tool_call_id TEXT,
    tool_name TEXT,
    arguments_delta TEXT,
    -- 帧产出时间。不设独立写时间戳：帧从入队到提交仅数毫秒，唯一读者
    -- retention 以天为量纲。
    timestamp_unix_nano INTEGER NOT NULL
);

-- 不设 session 列与索引：写者每会话开一个文件，session 是文件的属性而非
-- 33,000 行各自重复的列。追赶沿提交序走文件，frame_seq 即 rowid，主键扫描。
--
-- 回放一个答案、丢弃终态记录覆盖的帧、丢弃未完成 span 的帧，都按产出它们的
-- span 寻址帧。
CREATE INDEX IF NOT EXISTS idx_trajectory_frames_span_ref
    ON trajectory_stream_frames(span_ref, sequence);

-- 一份内容无论被多少记录重述都只存一份。GenAI 约定让每次模型调用重述全部
-- 输入；重复到此为止。retention 在 trajectory_sequence_refs 仍可达期间保留
-- 内容，不管它上次被重述是多久以前。
CREATE TABLE IF NOT EXISTS trajectory_blobs (
    blob_hash  TEXT PRIMARY KEY,
    content    BLOB NOT NULL,
    byte_size  INTEGER NOT NULL,
    -- 内容首次被引用的时刻。从某个 revision 恢复的读者已持有此前首见的一切，
    -- 因此一次响应只需携带该读者未见过的新内容。与 created_at 不同，它永不
    -- 刷新：陈述的是首见而非最近使用。
    first_change_seq INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

-- 序列的一个前缀，按该前缀的内容寻址：
--     seq_hash = H(prev_hash || blob_hash)
-- seq_hash 相等即所有元素按序相等，读者无需取回即知未变。共享前缀的序列
-- 共享这些行——这正是让持续增长的会话只按增量计费的原因。
CREATE TABLE IF NOT EXISTS trajectory_sequences (
    seq_hash   TEXT PRIMARY KEY,
    prev_hash  TEXT,
    blob_hash  TEXT NOT NULL,
    depth      INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);

-- 沿 prev_hash 走回链根。
CREATE INDEX IF NOT EXISTS idx_trajectory_sequences_prev
    ON trajectory_sequences(prev_hash);

-- 每条记录与每个 retention checkpoint 引用了哪些链。内容在仍被引用期间
-- 保留，retention 回收的是无人再达的内容，而非只是久未重述的内容。
CREATE TABLE IF NOT EXISTS trajectory_sequence_refs (
    owner_kind TEXT NOT NULL,
    owner_id   TEXT NOT NULL,
    seq_hash   TEXT NOT NULL,
    PRIMARY KEY (owner_kind, owner_id, seq_hash)
);

-- retention 为一个会话的一个 execution subject 留下的 derived 状态，使保留下
-- 的 turn 渲染如旧。state_json 的契约见 jiuwenswarm/observability/retention.py。
CREATE TABLE IF NOT EXISTS trajectory_retention_checkpoints (
    session_id TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    boundary_turn_id TEXT,
    boundary_change_seq INTEGER NOT NULL,
    state_json TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, subject_id)
);
`

// frameKindCodes 模型流帧种类 → 存储代码的闭集（store.py:341-347）。集合之外
// 的 kind 是产出方的 bug，在这里响亮失败，而不是存成读者无法渲染的东西。
var frameKindCodes = map[string]int{
	"text-delta":       1,
	"reasoning-delta":  2,
	"tool-call-delta":  3,
	"usage":            4,
}

// frameKindNames 代码 → 种类名（store.py:348）。
var frameKindNames = map[int]string{
	1: "text-delta",
	2: "reasoning-delta",
	3: "tool-call-delta",
	4: "usage",
}

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryStore 单写者 SQLite 存储器，保留原始字节；零天即关闭过期清理
//（store.py:399-409）。
type TrajectoryStore struct {
	// DatabasePath 数据库文件路径
	DatabasePath string
	// RetentionDays 保留天数；0 关闭过期与清扫
	RetentionDays int
	// DiscardFinalSpanFrames 终态 record 落库后丢弃流帧
	DiscardFinalSpanFrames bool
	// connection 单写者连接；未初始化为 nil
	connection *sql.DB
}

// NewTrajectoryStore 构造存储器（store.py:410-419）。retention_days 非 0 时钳到
// 至少 1。
func NewTrajectoryStore(databasePath string, retentionDays int, discardFinalSpanFrames bool) *TrajectoryStore {
	parsed := retentionDays
	if parsed != 0 && parsed < 1 {
		parsed = 1
	}
	return &TrajectoryStore{
		DatabasePath:           databasePath,
		RetentionDays:          parsed,
		DiscardFinalSpanFrames: discardFinalSpanFrames,
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Initialize 初始化 schema，重建前先归档不兼容数据库（store.py:421-455）。
// 幂等：连接已开则直接返回。
func (s *TrajectoryStore) Initialize() error {
	if s.connection != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.DatabasePath), 0o755); err != nil {
		logger.Error(logComponent).Err(err).Str("path", s.DatabasePath).
			Msg("[trajectory] failed to create database directory")
		return err
	}
	connection, err := s.openWriterConnection()
	if err != nil {
		logger.Error(logComponent).Err(err).Str("path", s.DatabasePath).
			Msg("[trajectory] failed to open writer connection")
		return err
	}
	version, err := readUserVersion(connection)
	if err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read user_version")
		return err
	}
	if version != 0 && version != schemaVersion {
		archiveErr := s.archiveIncompatibleDatabase(connection, version)
		if archiveErr != nil {
			logger.Error(logComponent).Err(archiveErr).Int("version", version).
				Msg("[trajectory] failed to archive incompatible database")
			return archiveErr
		}
		connection, err = s.openWriterConnection()
		if err != nil {
			logger.Error(logComponent).Err(err).Str("path", s.DatabasePath).
				Msg("[trajectory] failed to reopen writer connection")
			return err
		}
	}
	if _, err := connection.Exec("PRAGMA foreign_keys=ON"); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to set foreign_keys")
		return err
	}
	// retention 整 turn 释放，只有增量 vacuum 才把页还给文件系统。该模式只能在
	// 第一张表存在前选择，因此先于 WAL 与 schema；对既有库无效果。
	if _, err := connection.Exec("PRAGMA auto_vacuum=INCREMENTAL"); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to set auto_vacuum")
		return err
	}
	if _, err := connection.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to set journal_mode")
		return err
	}
	if _, err := connection.Exec("PRAGMA synchronous=NORMAL"); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to set synchronous")
		return err
	}
	if _, err := connection.Exec(schemaSQL); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to execute schema")
		return err
	}
	if _, err := connection.Exec(fmt.Sprintf("PRAGMA user_version=%d", schemaVersion)); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to set user_version")
		return err
	}
	if err := initializeStoreState(connection); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to initialize store state")
		return err
	}
	// _abandon_running_current 的返回行数仅用于日志观测，这里忽略不影响语义。
	if _, err := abandonRunningCurrent(connection); err != nil {
		_ = connection.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to abandon running current records")
		return err
	}
	s.connection = connection
	return nil
}

// Close 提交并关闭写连接（store.py:486-495）；未打开则无事。
func (s *TrajectoryStore) Close() error {
	connection := s.connection
	if connection == nil {
		return nil
	}
	s.connection = nil
	return connection.Close()
}

// RequireConnection 返回写连接（store.py:1401-1406 _require_connection）；未初始化
// 即报错。
func (s *TrajectoryStore) RequireConnection() (*sql.DB, error) {
	if s.connection == nil {
		logger.Error(logComponent).Msg("[trajectory] store is not initialized")
		return nil, errors.New("TrajectoryStore is not initialized")
	}
	return s.connection, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// openWriterConnection 打开单写者连接并设 busy_timeout（store.py:444-449）。
func (s *TrajectoryStore) openWriterConnection() (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?_busy_timeout=%d&_fk=0", s.DatabasePath, busyTimeoutMs)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	// 单写者：Python 经 aiosqlite 用单连接串行写，这里限制连接数为 1 等价。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// readUserVersion 读取 PRAGMA user_version。
func readUserVersion(connection *sql.DB) (int, error) {
	var version int
	if err := connection.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	return version, nil
}

// archiveIncompatibleDatabase 重建活动文件前备份不兼容库（store.py:450-485）。
// SQLite backup API 会把已提交的 WAL 内容并入独立库；归档目录名唯一且位于
// 旧库清扫的搜索深度之外。备份失败先于任何活动文件删除上抛，防止失败的归档
// 静默丢史。归档保留原 schema 且永不过期。
// 偏差 D-22.7-1：Python 用 connection.backup()，Go database/sql 无 backup API，
// 等价改用 VACUUM INTO 产出含已提交内容的独立完整副本。
func (s *TrajectoryStore) archiveIncompatibleDatabase(connection *sql.DB, version int) error {
	timestamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	archiveDir := fmt.Sprintf("%s.schema-%d.%s.%s.archive",
		s.DatabasePath, version, timestamp, hexUUID())
	if err := os.Mkdir(archiveDir, 0o755); err != nil {
		return err
	}
	archivePath := filepath.Join(archiveDir, filepath.Base(s.DatabasePath))
	if _, err := connection.Exec(fmt.Sprintf("VACUUM INTO '%s'", archivePath)); err != nil {
		return err
	}
	if err := connection.Close(); err != nil {
		return err
	}
	logger.Warn(logComponent).
		Int("version", version).
		Int("schema_version", schemaVersion).
		Str("path", s.DatabasePath).
		Str("archive", archivePath).
		Msg("Trajectory database schema is not current; archived before rebuild")
	for _, path := range databaseFiles(s.DatabasePath) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// databaseFiles 数据库与其 WAL/SHM 伴生文件（config.py database_files）。
func databaseFiles(databasePath string) []string {
	return []string{
		databasePath,
		databasePath + "-wal",
		databasePath + "-shm",
	}
}

// initializeStoreState 创建状态行，失效则轮换 epoch（store.py:1408-1467）。
// max_change_seq 是 revision 计数器本身而非某表汇总，只需对它必须约束的对象
// 校验：任何已存记录的 revision 不得晚于发出的计数。
func initializeStoreState(connection *sql.DB) error {
	currentMax, err := currentMaxIngestSeq(connection)
	if err != nil {
		return err
	}
	highestChange, err := highestRecordChangeSeq(connection)
	if err != nil {
		return err
	}
	var storedEpoch string
	var storedMax, storedChangeMax int
	row := connection.QueryRow(
		`SELECT store_epoch, max_ingest_seq, max_change_seq
		 FROM trajectory_store_state
		 WHERE singleton = 1`)
	scanErr := row.Scan(&storedEpoch, &storedMax, &storedChangeMax)
	if errors.Is(scanErr, sql.ErrNoRows) {
		_, execErr := connection.Exec(
			`INSERT INTO trajectory_store_state (
				singleton, store_epoch, max_ingest_seq, max_change_seq
			) VALUES (1, ?, ?, ?)`,
			newStoreEpoch(), currentMax, highestChange)
		if execErr != nil {
			logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to insert store state")
			return execErr
		}
		return nil
	}
	if scanErr != nil {
		logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan store state")
		return scanErr
	}
	storedStateInvalid := storedEpoch == "" ||
		storedMax < 0 ||
		storedChangeMax < highestChange
	if storedStateInvalid || currentMax < storedMax {
		_, execErr := connection.Exec(
			`UPDATE trajectory_store_state
			 SET store_epoch = ?, max_ingest_seq = ?, max_change_seq = ?
			 WHERE singleton = 1`,
			newStoreEpoch(), currentMax, maxInt(storedChangeMax, highestChange))
		if execErr != nil {
			logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to rotate store state")
			return execErr
		}
		return nil
	}
	if currentMax > storedMax {
		return syncMaxIngestSeq(connection)
	}
	return nil
}

// syncMaxIngestSeq 把 max_ingest_seq 同步到当前最大值（store.py:1468-1473）。
func syncMaxIngestSeq(connection *sql.DB) error {
	currentMax, err := currentMaxIngestSeq(connection)
	if err != nil {
		return err
	}
	if _, execErr := connection.Exec(
		"UPDATE trajectory_store_state SET max_ingest_seq = ? WHERE singleton = 1", currentMax); execErr != nil {
		logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to sync max_ingest_seq")
		return execErr
	}
	return nil
}

// rotateStoreEpoch 轮换 epoch（store.py:1475-1485）。
func rotateStoreEpoch(connection *sql.DB) error {
	if _, execErr := connection.Exec(
		"UPDATE trajectory_store_state SET store_epoch = ? WHERE singleton = 1",
		newStoreEpoch()); execErr != nil {
		logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to rotate store epoch")
		return execErr
	}
	return nil
}

// abandonRunningCurrent 把上一次进程遗留的 running 当前态行标记为 abandoned
//（store.py:1033-1064），返回处理行数。
func abandonRunningCurrent(connection *sql.DB) (int, error) {
	rows, err := connection.Query(
		`SELECT trace_id, span_id
		 FROM trajectory_current_records
		 WHERE lifecycle = 'running'
		 ORDER BY change_seq ASC`)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to select running records")
		return 0, err
	}
	type pair struct{ traceID, spanID string }
	var pairs []pair
	for rows.Next() {
		var p pair
		if scanErr := rows.Scan(&p.traceID, &p.spanID); scanErr != nil {
			_ = rows.Close()
			logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan running record")
			return 0, scanErr
		}
		pairs = append(pairs, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to iterate running records")
		return 0, err
	}
	_ = rows.Close()
	observedTime := time.Now().UnixNano()
	createdAt := time.Now().Unix()
	for _, p := range pairs {
		changeSeq, changeErr := nextChangeSeq(connection)
		if changeErr != nil {
			return 0, changeErr
		}
		if _, execErr := connection.Exec(
			`UPDATE trajectory_current_records
			 SET lifecycle = 'abandoned',
			     change_seq = ?,
			     observed_time_unix_nano = ?,
			     created_at = ?,
			     update_kind = 'recovered'
			 WHERE trace_id = ? AND span_id = ?`,
			changeSeq, observedTime, createdAt, p.traceID, p.spanID); execErr != nil {
			logger.Error(logComponent).Err(execErr).Str("trace_id", p.traceID).Str("span_id", p.spanID).
				Msg("[trajectory] failed to abandon running record")
			return 0, execErr
		}
	}
	return len(pairs), nil
}

// currentMaxIngestSeq 归档表当前最大 ingest_seq（store.py:2567-2572）。
func currentMaxIngestSeq(connection *sql.DB) (int, error) {
	var value int
	if err := connection.QueryRow(
		"SELECT COALESCE(MAX(ingest_seq), 0) AS max_ingest_seq FROM otlp_span_records",
	).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

// highestRecordChangeSeq 当前态表最大 change_seq（store.py:2574-2580）。
func highestRecordChangeSeq(connection *sql.DB) (int, error) {
	var value int
	if err := connection.QueryRow(
		"SELECT COALESCE(MAX(change_seq), 0) AS change_seq FROM trajectory_current_records",
	).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

// storedMaxChangeSeq 状态行中的 max_change_seq（store.py:2581-2586）。
func storedMaxChangeSeq(connection *sql.DB) (int, error) {
	var value int
	if err := connection.QueryRow(
		"SELECT max_change_seq FROM trajectory_store_state WHERE singleton = 1",
	).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

// hasFinalRecord 报告一个 span 是否已持有终态记录（store.py:2588-2612）。
func hasFinalRecord(connection *sql.DB, traceID, spanID string) (bool, error) {
	row := connection.QueryRow(
		`SELECT 1
		 FROM trajectory_current_records
		 WHERE trace_id = ? AND span_id = ? AND lifecycle = 'final'`,
		traceID, spanID)
	var one int
	err := row.Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		logger.Error(logComponent).Err(err).Str("trace_id", traceID).Str("span_id", spanID).
			Msg("[trajectory] failed to check final record")
		return false, err
	}
	return true, nil
}

// nextChangeSeq 在调用方写事务内发出下一个 revision（store.py:2614-2633）。
// revision 是读者恢复的凭据，只增不减（retention 删记录但不回拨计数）。
// bump 与读取分两条语句而非 UPDATE...RETURNING（需 SQLite 3.35+）；调用方的
// 写事务保证原子性。
func nextChangeSeq(connection *sql.DB) (int, error) {
	result, err := connection.Exec(
		`UPDATE trajectory_store_state
		 SET max_change_seq = max_change_seq + 1
		 WHERE singleton = 1`)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to bump change seq")
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read change seq rowcount")
		return 0, err
	}
	if affected != 1 {
		logger.Error(logComponent).Msg("Trajectory store state is missing")
		return 0, errors.New("Trajectory store state is missing")
	}
	return storedMaxChangeSeq(connection)
}

// newStoreEpoch 生成新 epoch（store.py:2635-2636）。
func newStoreEpoch() string {
	return hexUUID()
}

// recordOwnerID 以记录名命名其引用链的归属（store.py:2639-2641）。
func recordOwnerID(traceID, spanID string) string {
	return traceID + ":" + spanID
}

// checkpointSessionKey 按会话为 checkpoint 键控；无会话记录共享空键
//（store.py:2644-2646）。
func checkpointSessionKey(sessionID string) string {
	return sessionID
}

// checkpointOwnerID 以 checkpoint 命名其引用链的归属（store.py:2649-2651）。
func checkpointOwnerID(sessionKey, subjectID string) string {
	return `["` + sessionKey + `","` + subjectID + `"]`
}

// maxInt 返回较大值。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// hexUUID 生成无连字符的 uuid hex（对齐 Python uuid.uuid4().hex）。
func hexUUID() string {
	return strings.ReplaceAll(uuid.New().String(), "-", "")
}
