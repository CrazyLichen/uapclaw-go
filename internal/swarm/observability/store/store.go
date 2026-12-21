// TrajectoryStore 的 SQLite 骨架：DDL、初始化（含不兼容库归档）、关闭与 epoch 维护。
// Python: jiuwenswarm/observability/store.py:1-497（骨架段）与 1033-1064/1401-1485（init 路径助手）、2567-2660（小助手）。
package store

import (
	"bytes"
	"compress/zlib"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "github.com/mattn/go-sqlite3"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteamsobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	swarmSchema "github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

const logComponent = logger.ComponentChannel

// sequenceFetchChunk 链元素分批取回上限（SQLite 默认变量上限 999 之内）。
// Python: _SEQUENCE_FETCH_CHUNK :344
const sequenceFetchChunk = 400

// reachableNodesSQL 从一组头出发沿 prev_hash 走回根的每条链节点。
// Python: _REACHABLE_NODES_SQL :355-366
const reachableNodesSQL = `
	WITH RECURSIVE reachable(seq_hash, prev_hash, blob_hash, depth) AS (
		SELECT seq_hash, prev_hash, blob_hash, depth
		FROM trajectory_sequences
		WHERE seq_hash IN (?)
		UNION
		SELECT s.seq_hash, s.prev_hash, s.blob_hash, s.depth
		FROM trajectory_sequences AS s
		JOIN reachable AS r ON s.seq_hash = r.prev_hash
	)
	SELECT seq_hash, prev_hash, blob_hash, depth FROM reachable
`

// currentArchiveJoin final 记录的当前态行与归档行的连接。Python: _CURRENT_ARCHIVE_JOIN :368-372
const currentArchiveJoin = `
	LEFT JOIN otlp_span_records AS archive
		ON archive.trace_id = current.trace_id
	   AND archive.span_id = current.span_id
`

// currentRawJSON 当前态空 BLOB 回落归档载荷的取值表达式。Python: _CURRENT_RAW_JSON :373
const currentRawJSONExpr = "COALESCE(NULLIF(current.raw_json, X''), archive.raw_json)"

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
	"text-delta":      1,
	"reasoning-delta": 2,
	"tool-call-delta": 3,
	"usage":           4,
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
// （store.py:399-409）。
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
	dsn := fmt.Sprintf("file:%s?_busy_timeout=%d&_txlock=immediate", s.DatabasePath, busyTimeoutMs)
	// _txlock=immediate：Python 每批 BEGIN IMMEDIATE（写锁在事务起点即取），
	// database/sql 无逐事务锁档参数，落在写连接 DSN 上等价。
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
// （store.py:1033-1064），返回处理行数。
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
// （store.py:2644-2646）。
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

// encodePayload 压缩一段载荷（store.py:383-385 _encode_payload）。zlib level 3
// 处于曲线拐点：对真实载荷达 3.7x/0.65ms，level 6 花 1.35ms 才到 4.1x。
func encodePayload(rawJSON []byte) []byte {
	var buf bytes.Buffer
	writer, _ := zlib.NewWriterLevel(&buf, 3)
	_, _ = writer.Write(rawJSON)
	_ = writer.Close()
	return buf.Bytes()
}

// decodePayload 还原一段已存压缩载荷。空 BLOB 是"终态行载荷在归档表"的标记，
// 解码为空。Python: store.py:388-398 _decode_payload。
func decodePayload(stored []byte) []byte {
	if len(stored) == 0 {
		return []byte{}
	}
	reader, err := zlib.NewReader(bytes.NewReader(stored))
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to open payload")
		return []byte{}
	}
	defer func() { _ = reader.Close() }()
	out, err := io.ReadAll(reader)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read payload")
		return []byte{}
	}
	return out
}

// statusCodeKey OTLP span status code 的序列化名，用于跳过不可能携带错误
// status 的载荷解析。Python: _STATUS_CODE_KEY :26。
const statusCodeKey = `"code"`

// recordHasError 判断原始载荷是否陈述错误 status（store.py:2886-2928）。
// span status 落 OTLP JSON 是 {"status":{"code":...}}，未设 status 不携带该键，
// 因此不含此键的载荷不可能描述错误。该字节扫描是 C 级（Go 内建 bytes.Contains），
// 它挡住的解析其成本主体是逐字节嵌套检查，约为 JSON 解码的十五倍——写路径
// 对每条记录各跑一次，这曾是整批的最大开销。因其他原因出现该键只会落到下方
// 解析，由解析仍裁决答案。
func recordHasError(rawJSON []byte) bool {
	if !bytes.Contains(rawJSON, []byte(statusCodeKey)) {
		return false
	}
	payload, err := StrictOtlpPayload(rawJSON)
	if err != nil {
		return false
	}
	resourceSpans, _ := payload["resourceSpans"].([]any)
	for _, resourceSpan := range resourceSpans {
		resourceMap, isMap := resourceSpan.(map[string]any)
		if !isMap {
			continue
		}
		scopeSpans, isList := resourceMap["scopeSpans"].([]any)
		if !isList {
			continue
		}
		for _, scopeSpan := range scopeSpans {
			scopeMap, isScopeMap := scopeSpan.(map[string]any)
			if !isScopeMap {
				continue
			}
			spans, isSpanList := scopeMap["spans"].([]any)
			if !isSpanList {
				continue
			}
			for _, span := range spans {
				spanMap, isSpanMap := span.(map[string]any)
				if !isSpanMap {
					continue
				}
				status, isStatusMap := spanMap["status"].(map[string]any)
				if !isStatusMap {
					continue
				}
				code := status["code"]
				if codeInt, isNumber := code.(json.Number); isNumber {
					if codeInt.String() == "2" {
						return true
					}
				}
				if text, isStr := code.(string); isStr {
					switch strings.ToUpper(strings.TrimSpace(text)) {
					case "2", "ERROR", "STATUS_CODE_ERROR":
						return true
					}
				}
			}
		}
	}
	return false
}

// WriteRecords 提交一批并返回合并后的会话/trace 修订（store.py:497-669）。
// 记录与帧特意共享一个事务：它们携带两个独立水位，分开提交会让读者观察到
// 单边推进，读到一个从未存在过的状态。
func (s *TrajectoryStore) WriteRecords(records []TraceRecordData, frames []StreamFrameData) (WriteBatchResult, error) {
	if len(records) == 0 && len(frames) == 0 {
		return WriteBatchResult{Inserted: 0, Conflicts: 0, Updates: nil}, nil
	}
	connection, err := s.RequireConnection()
	if err != nil {
		return WriteBatchResult{}, err
	}
	inserted := 0
	conflicts := 0
	changedTraceIDs := map[string]bool{}
	incomingTraceIDs := sortedRecordTraceIDs(records)
	var updates []CommittedTraceUpdate

	tx, err := connection.Begin()
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to begin transaction")
		return WriteBatchResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	// 写锁语义：写连接 DSN 带 _txlock=immediate，Begin 即 Python 的
	// BEGIN IMMEDIATE（写锁在事务起点即取）。
	eligibilityBefore, err := s.traceEligibility(tx, incomingTraceIDs)
	if err != nil {
		return WriteBatchResult{}, err
	}
	for i := range records {
		record := records[i]
		if record.Lifecycle != "final" {
			upserted, upsertErr := upsertCurrentRecord(tx, record, nil)
			if upsertErr != nil {
				return WriteBatchResult{}, upsertErr
			}
			if upserted {
				inserted++
				changedTraceIDs[record.TraceID] = true
			}
			continue
		}
		result, execErr := tx.Exec(
			`INSERT INTO otlp_span_records (
				trace_id, span_id, parent_span_id, session_id, request_id,
				run_id, agent_mode, execution_subject_id,
				execution_subject_display_name, execution_subject_kind,
				execution_subject_parent_id, start_time_unix_nano,
				end_time_unix_nano, schema_version, source, created_at,
				has_error, raw_json, raw_sha256
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(trace_id, span_id) DO NOTHING`,
			record.TraceID, record.SpanID, record.ParentSpanID, record.SessionID,
			record.RequestID, record.RunID, record.AgentMode, record.ExecutionSubjectID,
			record.ExecutionSubjectDisplayName, record.ExecutionSubjectKind,
			record.ExecutionSubjectParentID, record.StartTimeUnixNano,
			record.EndTimeUnixNano, record.SchemaVersion, record.Source, record.CreatedAt,
			0,
			// raw_sha256 保留未压缩字节的摘要，冲突检测不受编码影响。
			encodePayload(record.RawJSON),
			record.RawSha256,
		)
		if execErr != nil {
			logger.Error(logComponent).Err(execErr).Str("trace_id", record.TraceID).Str("span_id", record.SpanID).
				Msg("[trajectory] failed to insert archive record")
			return WriteBatchResult{}, execErr
		}
		affected, rowErr := result.RowsAffected()
		if rowErr != nil {
			logger.Error(logComponent).Err(rowErr).Msg("[trajectory] failed to read insert rowcount")
			return WriteBatchResult{}, rowErr
		}
		if affected == 1 {
			inserted++
			changedTraceIDs[record.TraceID] = true
			hasError := recordHasError(record.RawJSON)
			if hasError {
				if _, err := tx.Exec(
					"UPDATE otlp_span_records SET has_error = 1 WHERE trace_id = ? AND span_id = ?",
					record.TraceID, record.SpanID); err != nil {
					logger.Error(logComponent).Err(err).Msg("[trajectory] failed to mark has_error")
					return WriteBatchResult{}, err
				}
			}
			upserted, upsertErr := upsertCurrentRecord(tx, record, &hasError)
			if upsertErr != nil {
				return WriteBatchResult{}, upsertErr
			}
			_ = upserted
			continue
		}
		var existingSha256 string
		scanErr := tx.QueryRow(
			"SELECT raw_sha256 FROM otlp_span_records WHERE trace_id = ? AND span_id = ?",
			record.TraceID, record.SpanID,
		).Scan(&existingSha256)
		if scanErr != nil && scanErr != sql.ErrNoRows {
			logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to read existing record")
			return WriteBatchResult{}, scanErr
		}
		if existingSha256 == record.RawSha256 {
			upserted, upsertErr := upsertCurrentRecord(tx, record, nil)
			if upsertErr != nil {
				return WriteBatchResult{}, upsertErr
			}
			_ = upserted
			continue
		}
		conflicts++
		if _, err := tx.Exec(
			`INSERT INTO otlp_record_conflicts (
				trace_id, span_id, existing_sha256, incoming_sha256, source, created_at
			) VALUES (?, ?, ?, ?, ?, ?)`,
			record.TraceID, record.SpanID, existingSha256, record.RawSha256,
			record.Source, record.CreatedAt); err != nil {
			logger.Error(logComponent).Err(err).Str("trace_id", record.TraceID).Str("span_id", record.SpanID).
				Msg("[trajectory] failed to record conflict")
			return WriteBatchResult{}, err
		}
		logger.Warn(logComponent).Str("trace_id", record.TraceID).Str("span_id", record.SpanID).
			Msg("Trajectory record conflict preserved the first raw record")
	}
	if err := storeAddressedSequences(tx, records); err != nil {
		return WriteBatchResult{}, err
	}
	frameWatermarks, err := s.appendStreamFrames(tx, frames)
	if err != nil {
		return WriteBatchResult{}, err
	}
	// 先追加后丢弃：同一个 flush 窗口可能同时携带一个 span 的最后几帧与终结
	// 它的那条记录。
	if err := s.discardFinalSpanFrames(tx, records); err != nil {
		return WriteBatchResult{}, err
	}
	// 本批记录未变的 span 仍可能产出帧；只有该 trace 被报为已变，读者才会
	// 得知这些帧。
	for _, watermark := range frameWatermarks {
		changedTraceIDs[watermark.traceID] = true
	}
	orphans, err := reconcileOrphans(tx, records)
	if err != nil {
		return WriteBatchResult{}, err
	}
	for traceID := range orphans {
		changedTraceIDs[traceID] = true
	}
	eligibilityAfter, err := s.traceEligibility(tx, incomingTraceIDs)
	if err != nil {
		return WriteBatchResult{}, err
	}
	visibleTraceRemoved := false
	for _, traceID := range incomingTraceIDs {
		before, beforeOK := eligibilityBefore[traceID]
		after, afterOK := eligibilityAfter[traceID]
		if beforeOK && afterOK && before[0] && before[1] && !after[1] {
			visibleTraceRemoved = true
		}
	}
	if visibleTraceRemoved {
		if err := rotateStoreEpochTx(tx); err != nil {
			return WriteBatchResult{}, err
		}
	} else if err := syncMaxIngestSeqTx(tx); err != nil {
		return WriteBatchResult{}, err
	}
	updates, err = committedUpdates(tx, changedTraceIDs, frameWatermarks)
	if err != nil {
		return WriteBatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to commit batch")
		return WriteBatchResult{}, err
	}
	committed = true
	return WriteBatchResult{Inserted: inserted, Conflicts: conflicts, Updates: updates}, nil
}

// upsertCurrentRecord 插入或更新一条当前态记录，返回是否写入。
// Python: store.py:823-947 _upsert_current_record（静态方法）。
func upsertCurrentRecord(tx *sql.Tx, record TraceRecordData, hasError *bool) (bool, error) {
	var currentLifecycle string
	var currentRevision int
	var currentSha256 string
	scanErr := tx.QueryRow(
		`SELECT lifecycle, record_revision, raw_sha256
		 FROM trajectory_current_records
		 WHERE trace_id = ? AND span_id = ?`,
		record.TraceID, record.SpanID,
	).Scan(&currentLifecycle, &currentRevision, &currentSha256)
	exists := scanErr == nil
	if scanErr != nil && scanErr != sql.ErrNoRows {
		logger.Error(logComponent).Err(scanErr).Str("trace_id", record.TraceID).Str("span_id", record.SpanID).
			Msg("[trajectory] failed to scan current record")
		return false, scanErr
	}
	if exists {
		if currentLifecycle == "final" {
			return false, nil
		}
		if record.Lifecycle != "final" && record.RecordRevision <= currentRevision {
			return false, nil
		}
	}
	var resolvedHasError bool
	if hasError != nil {
		resolvedHasError = *hasError
	} else {
		resolvedHasError = recordHasError(record.RawJSON)
	}
	changeSeq, err := nextChangeSeqTx(tx)
	if err != nil {
		return false, err
	}
	// 终态 span 已在 otlp_span_records 以同一身份归档，这里再存一份等于让库
	// 翻倍且无可恢复的信息。running span 尚无归档行，保留自己的载荷。两种情况
	// 都记大小：详情读者在取任何载荷前先按它给页计预算。
	isFinal := record.Lifecycle == "final"
	var storedRawJSON []byte
	if isFinal {
		storedRawJSON = []byte{}
	} else {
		storedRawJSON = encodePayload(record.RawJSON)
	}
	viewFacts := RecordViewFactsOf(record.RawJSON, record.TraceID, record.SpanID)
	logicalSize := record.LogicalSizeBytes
	if logicalSize == 0 {
		logicalSize = int64(len(record.RawJSON))
	}
	if _, execErr := tx.Exec(
		`INSERT INTO trajectory_current_records (
			trace_id, span_id, parent_span_id, session_id, request_id,
			run_id, agent_mode, execution_subject_id,
			execution_subject_display_name, execution_subject_kind,
			execution_subject_parent_id, lifecycle, record_revision, change_seq,
			start_time_unix_nano, observed_time_unix_nano,
			end_time_unix_nano, schema_version, source, created_at,
			has_error, raw_json, raw_size_bytes, raw_sha256, update_kind,
			view_subject_id, view_subject_kind, view_subject_session_id,
			view_projected, turn_id, turn_number
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(trace_id, span_id) DO UPDATE SET
			parent_span_id = excluded.parent_span_id,
			session_id = COALESCE(excluded.session_id, trajectory_current_records.session_id),
			request_id = COALESCE(excluded.request_id, trajectory_current_records.request_id),
			run_id = COALESCE(excluded.run_id, trajectory_current_records.run_id),
			agent_mode = COALESCE(excluded.agent_mode, trajectory_current_records.agent_mode),
			execution_subject_id = excluded.execution_subject_id,
			execution_subject_display_name = COALESCE(
				excluded.execution_subject_display_name,
				trajectory_current_records.execution_subject_display_name
			),
			execution_subject_kind = COALESCE(
				excluded.execution_subject_kind,
				trajectory_current_records.execution_subject_kind
			),
			execution_subject_parent_id = COALESCE(
				excluded.execution_subject_parent_id,
				trajectory_current_records.execution_subject_parent_id
			),
			lifecycle = excluded.lifecycle,
			record_revision = excluded.record_revision,
			change_seq = excluded.change_seq,
			start_time_unix_nano = excluded.start_time_unix_nano,
			observed_time_unix_nano = excluded.observed_time_unix_nano,
			end_time_unix_nano = excluded.end_time_unix_nano,
			schema_version = excluded.schema_version,
			source = excluded.source,
			created_at = excluded.created_at,
			has_error = excluded.has_error,
			raw_json = excluded.raw_json,
			raw_size_bytes = excluded.raw_size_bytes,
			raw_sha256 = excluded.raw_sha256,
			update_kind = excluded.update_kind,
			view_subject_id = excluded.view_subject_id,
			view_subject_kind = excluded.view_subject_kind,
			view_subject_session_id = excluded.view_subject_session_id,
			view_projected = excluded.view_projected,
			turn_id = excluded.turn_id,
			turn_number = excluded.turn_number`,
		record.TraceID, record.SpanID, record.ParentSpanID, record.SessionID,
		record.RequestID, record.RunID, record.AgentMode, record.ExecutionSubjectID,
		record.ExecutionSubjectDisplayName, record.ExecutionSubjectKind,
		record.ExecutionSubjectParentID, record.Lifecycle, record.RecordRevision, changeSeq,
		record.StartTimeUnixNano, record.ObservedTimeUnixNano,
		record.EndTimeUnixNano, record.SchemaVersion, record.Source, record.CreatedAt,
		boolToInt(resolvedHasError), storedRawJSON, logicalSize, record.RawSha256, record.UpdateKind,
		viewFacts.SubjectID, viewFacts.SubjectKind, viewFacts.SubjectSessionID,
		boolToInt(viewFacts.Projected), viewFacts.TurnID, viewFacts.TurnNumber,
	); execErr != nil {
		logger.Error(logComponent).Err(execErr).Str("trace_id", record.TraceID).Str("span_id", record.SpanID).
			Msg("[trajectory] failed to upsert current record")
		return false, execErr
	}
	return true, nil
}

// storeAddressedSequences 对每条记录引用的内容按去重后的份持久化。
// 两个写入都按构造幂等：哈希即内容自身之名，重插是数据上的 no-op、只是
// 刷新内容最近被需要的时间。Python: store.py:949-1031。
func storeAddressedSequences(tx *sql.Tx, records []TraceRecordData) error {
	blobs := map[string][2]any{} // hash -> (content []byte, created_at int64)
	type nodeValue struct {
		prevHash  string
		blobHash  string
		depth     int
		createdAt int64
	}
	nodes := map[string]nodeValue{}
	type refKey struct{ ownerID, seqHash string }
	refs := map[refKey]bool{}
	for i := range records {
		record := records[i]
		ownerID := recordOwnerID(record.TraceID, record.SpanID)
		for _, sequence := range record.Sequences {
			refs[refKey{ownerID, sequence.SeqHash}] = true
			for blobHash, content := range sequence.Blobs {
				blobs[blobHash] = [2]any{content, record.CreatedAt}
			}
			for _, node := range sequence.Nodes {
				nodes[node.SeqHash] = nodeValue{node.PrevHash, node.BlobHash, node.Depth, record.CreatedAt}
			}
		}
	}
	if len(blobs) > 0 {
		// 本批自己的水位。给本批最高已提交 change 盖章，令 first_change_seq
		// 不低于引用该内容的每条记录的 revision，于是从更早 revision 恢复的
		// 读者永远不会被告知它已持有它并没有的内容。
		batchChangeSeq, err := storedMaxChangeSeqTx(tx)
		if err != nil {
			return err
		}
		for blobHash, value := range blobs {
			content := value[0].([]byte)
			createdAt := value[1].(int64)
			if _, execErr := tx.Exec(
				`INSERT INTO trajectory_blobs (
					blob_hash, content, byte_size, first_change_seq, created_at
				) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(blob_hash) DO UPDATE SET created_at = excluded.created_at`,
				blobHash, encodePayload(content), len(content), batchChangeSeq, createdAt); execErr != nil {
				logger.Error(logComponent).Err(execErr).Str("blob_hash", blobHash).
					Msg("[trajectory] failed to store blob")
				return execErr
			}
		}
	}
	if len(nodes) > 0 {
		for seqHash, node := range nodes {
			var prevHash any
			if node.prevHash != "" {
				prevHash = node.prevHash
			}
			if _, execErr := tx.Exec(
				`INSERT INTO trajectory_sequences (
					seq_hash, prev_hash, blob_hash, depth, created_at
				) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(seq_hash) DO UPDATE SET created_at = excluded.created_at`,
				seqHash, prevHash, node.blobHash, node.depth, node.createdAt); execErr != nil {
				logger.Error(logComponent).Err(execErr).Str("seq_hash", seqHash).
					Msg("[trajectory] failed to store sequence node")
				return execErr
			}
		}
	}
	if len(refs) > 0 {
		keys := make([]refKey, 0, len(refs))
		for key := range refs {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].ownerID != keys[j].ownerID {
				return keys[i].ownerID < keys[j].ownerID
			}
			return keys[i].seqHash < keys[j].seqHash
		})
		for _, key := range keys {
			if _, execErr := tx.Exec(
				`INSERT INTO trajectory_sequence_refs (owner_kind, owner_id, seq_hash)
				 VALUES (?, ?, ?)
				 ON CONFLICT(owner_kind, owner_id, seq_hash) DO NOTHING`,
				recordOwnerKind, key.ownerID, key.seqHash); execErr != nil {
				logger.Error(logComponent).Err(execErr).Str("owner_id", key.ownerID).
					Msg("[trajectory] failed to store sequence ref")
				return execErr
			}
		}
	}
	return nil
}

// appendStreamFrames 追加所有帧并报告每 (session, trace) 的最高 seq。
// 帧只插入、绝不合并：每帧陈述一段后文不再重复的增量。一个 trace 最后一次
// 插入的 rowid 即其水位，因为 sequence 在事务内单调。
// Python: store.py:671-729 _append_stream_frames。
func (s *TrajectoryStore) appendStreamFrames(tx *sql.Tx, frames []StreamFrameData) ([]frameWatermark, error) {
	watermarks := []frameWatermark{}
	// span → 其 ref，或已知已结束的 None。
	type spanKey struct{ traceID, spanID string }
	spanRefs := map[spanKey]*int64{}
	for i := range frames {
		frame := frames[i]
		key := spanKey{frame.TraceID, frame.SpanID}
		spanRef, cached := spanRefs[key]
		if !cached {
			resolved, err := s.resolveFrameSpan(tx, frame)
			if err != nil {
				return nil, err
			}
			spanRefs[key] = resolved
			spanRef = resolved
		}
		if spanRef == nil {
			continue
		}
		code, known := frameKindCodes[frame.Kind]
		if !known {
			logger.Error(logComponent).Str("kind", frame.Kind).
				Msg("frame kind outside the closed set is a producer bug")
			return nil, errFrameKindUnknown
		}
		result, execErr := tx.Exec(
			`INSERT INTO trajectory_stream_frames (
				span_ref, sequence, kind, text, tool_call_id,
				tool_name, arguments_delta, timestamp_unix_nano
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			*spanRef, frame.Sequence, code, frame.Text, frame.ToolCallID,
			frame.ToolName, frame.ArgumentsDelta, frame.TimestampUnixNano,
		)
		if execErr != nil {
			logger.Error(logComponent).Err(execErr).Str("trace_id", frame.TraceID).
				Msg("[trajectory] failed to append stream frame")
			return nil, execErr
		}
		lastID, idErr := result.LastInsertId()
		if idErr != nil {
			logger.Error(logComponent).Err(idErr).Msg("[trajectory] failed to read frame rowid")
			return nil, idErr
		}
		watermarks = append(watermarks, frameWatermark{sessionID: frame.SessionID, traceID: frame.TraceID, frameSeq: lastID})
	}
	return watermarks, nil
}

// resolveFrameSpan 命名一帧所属的 span，首次见到时登记。
// 不跨事务缓存：写者 flush 的一批几乎总只携带一个 span，调用方为本批保留的
// 字典已把开销折叠为每 span 每 flush 一次往返。span 以自身身份登记——重复
// 登记只是找到已在的东西。span 已有终态记录时返回 nil，其帧应被丢弃。
// Python: store.py:730-768 _resolve_frame_span。
func (s *TrajectoryStore) resolveFrameSpan(tx *sql.Tx, frame StreamFrameData) (*int64, error) {
	if s.DiscardFinalSpanFrames {
		final, err := hasFinalRecordTx(tx, frame.TraceID, frame.SpanID)
		if err != nil {
			return nil, err
		}
		if final {
			return nil, nil
		}
	}
	if _, execErr := tx.Exec(
		`INSERT INTO trajectory_frame_spans (
			execution_subject_id, trace_id, span_id
		) VALUES (?, ?, ?)
		ON CONFLICT (trace_id, span_id) DO NOTHING`,
		frame.ExecutionSubjectID, frame.TraceID, frame.SpanID); execErr != nil {
		logger.Error(logComponent).Err(execErr).Str("trace_id", frame.TraceID).
			Msg("[trajectory] failed to register frame span")
		return nil, execErr
	}
	var spanRef int64
	if err := tx.QueryRow(
		"SELECT span_ref FROM trajectory_frame_spans WHERE trace_id = ? AND span_id = ?",
		frame.TraceID, frame.SpanID,
	).Scan(&spanRef); err != nil {
		logger.Error(logComponent).Err(err).Str("trace_id", frame.TraceID).Str("span_id", frame.SpanID).
			Msg("[trajectory] failed to read frame span ref")
		return nil, err
	}
	return &spanRef, nil
}

// discardFinalSpanFrames 丢弃本批带入终态的每个 span 的帧。
// 帧是"仍在书写的答案"的替身；完成 span 的记录完整陈述该答案，从它提交之刻
// 起该 span 的帧再无读者：读者自弃其副本、详情读不查询、归档排除它们。
// 保留只会让库中最大的表只剩无代码路径可达的内容。_delete_orphan_frames 也
// 够不到它们——那是按"从未产出记录"老化帧的路径，而这些 span 有记录。
// 本批自己的帧追加之后运行，因此同窗携带的末帧与记录仍会被清掉。
// Python: store.py:771-821 _discard_final_span_frames。
func (s *TrajectoryStore) discardFinalSpanFrames(tx *sql.Tx, records []TraceRecordData) error {
	if !s.DiscardFinalSpanFrames {
		return nil
	}
	finished := map[spanIdentityKey]bool{}
	for i := range records {
		if records[i].Lifecycle == "final" {
			finished[spanIdentityKey{records[i].TraceID, records[i].SpanID}] = true
		}
	}
	if len(finished) == 0 {
		return nil
	}
	// 按 span_ref 删除走帧聚集的索引；先解析 ref 意味着从未流式输出的 span
	// 只花一次查找而不是一次扫描。
	var refs []int64
	for key := range finished {
		rows, err := tx.Query(
			"SELECT span_ref FROM trajectory_frame_spans WHERE trace_id = ? AND span_id = ?",
			key.traceID, key.spanID)
		if err != nil {
			logger.Error(logComponent).Err(err).Str("trace_id", key.traceID).
				Msg("[trajectory] failed to read frame span refs")
			return err
		}
		for rows.Next() {
			var ref int64
			if scanErr := rows.Scan(&ref); scanErr != nil {
				_ = rows.Close()
				logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan frame span ref")
				return scanErr
			}
			refs = append(refs, ref)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	if len(refs) == 0 {
		return nil
	}
	for _, ref := range refs {
		if _, execErr := tx.Exec("DELETE FROM trajectory_stream_frames WHERE span_ref = ?", ref); execErr != nil {
			logger.Error(logComponent).Err(execErr).Int64("span_ref", ref).
				Msg("[trajectory] failed to delete stream frames")
			return execErr
		}
		// span 之被命名只是为了让帧指向它。外键已开，删除必须跟随其帧之后。
		if _, execErr := tx.Exec("DELETE FROM trajectory_frame_spans WHERE span_ref = ?", ref); execErr != nil {
			logger.Error(logComponent).Err(execErr).Int64("span_ref", ref).
				Msg("[trajectory] failed to delete frame span")
			return execErr
		}
	}
	return nil
}

// traceEligibility 计算 trace 的 (有记录, 全部已知模式) 二元组。
// Python: store.py:1486-1539 _trace_eligibility。
func (s *TrajectoryStore) traceEligibility(q txQuerier, traceIDs []string) (map[string][2]bool, error) {
	states := map[string][2]bool{}
	for _, traceID := range traceIDs {
		states[traceID] = [2]bool{false, false}
	}
	if len(traceIDs) == 0 {
		return states, nil
	}
	modePlaceholders := strings.Repeat("?,", len(trajectoryModeValues))
	modePlaceholders = modePlaceholders[:len(modePlaceholders)-1]
	tracePlaceholders := strings.Repeat("?,", len(traceIDs))
	tracePlaceholders = tracePlaceholders[:len(tracePlaceholders)-1]
	args := make([]any, 0, len(trajectoryModeValues)*2+len(traceIDs))
	for _, mode := range trajectoryModeValues {
		args = append(args, mode)
	}
	for _, mode := range trajectoryModeValues {
		args = append(args, mode)
	}
	for _, traceID := range traceIDs {
		args = append(args, traceID)
	}
	rows, err := q.Query(
		`SELECT trace_id,
		       COUNT(*) AS record_count,
		       SUM(CASE WHEN agent_mode IS NOT NULL AND TRIM(agent_mode) <> ''
		            AND LOWER(TRIM(agent_mode)) IN (`+modePlaceholders+`)
		           THEN 1 ELSE 0 END) AS known_count,
		       SUM(CASE WHEN agent_mode IS NOT NULL AND TRIM(agent_mode) <> ''
		            AND LOWER(TRIM(agent_mode)) NOT IN (`+modePlaceholders+`)
		           THEN 1 ELSE 0 END) AS rejected_count
		 FROM otlp_span_records
		 WHERE trace_id IN (`+tracePlaceholders+`)
		 GROUP BY trace_id`, args...)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to compute trace eligibility")
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var traceID string
		var recordCount, knownCount, rejectedCount int
		if scanErr := rows.Scan(&traceID, &recordCount, &knownCount, &rejectedCount); scanErr != nil {
			logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan eligibility")
			return nil, scanErr
		}
		states[traceID] = [2]bool{recordCount > 0, knownCount > 0 && rejectedCount == 0}
	}
	return states, rows.Err()
}

// reconcileOrphans 用归档行的会话提示回填缺失的归属，返回发生变化的 trace。
// Python: store.py:1540-1610 _reconcile_orphans。
func reconcileOrphans(tx *sql.Tx, records []TraceRecordData) (map[string]bool, error) {
	changed := map[string]bool{}
	seen := map[string]bool{}
	for i := range records {
		seen[records[i].TraceID] = true
	}
	traceIDs := make([]string, 0, len(seen))
	for traceID := range seen {
		traceIDs = append(traceIDs, traceID)
	}
	sort.Strings(traceIDs)
	for _, traceID := range traceIDs {
		rows, err := tx.Query(
			`SELECT session_id, request_id, run_id, agent_mode
			 FROM otlp_span_records
			 WHERE trace_id = ? AND session_id IS NOT NULL
			 ORDER BY ingest_seq ASC`, traceID)
		if err != nil {
			logger.Error(logComponent).Err(err).Str("trace_id", traceID).
				Msg("[trajectory] failed to read orphan hints")
			return nil, err
		}
		var hintRows []hintRow
		for rows.Next() {
			var row hintRow
			if scanErr := rows.Scan(&row.sessionID, &row.requestID, &row.runID, &row.agentMode); scanErr != nil {
				_ = rows.Close()
				logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan orphan hint")
				return nil, scanErr
			}
			hintRows = append(hintRows, row)
		}
		_ = rows.Close()
		sessionIDs := map[string]bool{}
		for _, row := range hintRows {
			sessionIDs[derefOr(row.sessionID, "")] = true
		}
		delete(sessionIDs, "")
		if len(sessionIDs) == 0 {
			continue
		}
		if len(sessionIDs) != 1 {
			logger.Warn(logComponent).Str("trace_id", traceID).
				Msg("Trajectory orphan reconciliation skipped ambiguous session hints")
			continue
		}
		sessionID := ""
		for value := range sessionIDs {
			sessionID = value
		}
		requestID := uniqueTextHint(hintRows, hintFieldRequest)
		runID := uniqueTextHint(hintRows, hintFieldRun)
		agentMode := uniqueTextHint(hintRows, hintFieldMode)
		result, execErr := tx.Exec(
			`UPDATE otlp_span_records
			 SET session_id = COALESCE(session_id, ?),
			     request_id = COALESCE(request_id, ?),
			     run_id = COALESCE(run_id, ?),
			     agent_mode = COALESCE(agent_mode, ?)
			 WHERE trace_id = ?
			   AND (session_id IS NULL OR session_id = ?)
			   AND (
			       session_id IS NULL
			       OR (request_id IS NULL AND ? IS NOT NULL)
			       OR (run_id IS NULL AND ? IS NOT NULL)
			       OR (agent_mode IS NULL AND ? IS NOT NULL)
			   )`,
			sessionID, requestID, runID, agentMode, traceID, sessionID, requestID, runID, agentMode)
		if execErr != nil {
			logger.Error(logComponent).Err(execErr).Str("trace_id", traceID).
				Msg("[trajectory] failed to reconcile orphans")
			return nil, execErr
		}
		affected, _ := result.RowsAffected()
		if affected > 0 {
			if _, execErr := tx.Exec(
				`UPDATE trajectory_current_records
				 SET session_id = COALESCE(session_id, ?),
				     request_id = COALESCE(request_id, ?),
				     run_id = COALESCE(run_id, ?),
				     agent_mode = COALESCE(agent_mode, ?)
				 WHERE trace_id = ? AND (session_id IS NULL OR session_id = ?)`,
				sessionID, requestID, runID, agentMode, traceID, sessionID); execErr != nil {
				logger.Error(logComponent).Err(execErr).Str("trace_id", traceID).
					Msg("[trajectory] failed to reconcile current orphans")
				return nil, execErr
			}
			changed[traceID] = true
		}
	}
	return changed, nil
}

// committedUpdates 汇总一批内每个 (session, trace) 的最高提交修订。
// Python: store.py:1612-1663 _committed_updates。
func committedUpdates(tx *sql.Tx, changedTraceIDs map[string]bool, watermarks []frameWatermark) ([]CommittedTraceUpdate, error) {
	frameSeqs := map[string]int64{}
	for _, wm := range watermarks {
		frameSeqs[wm.sessionID+"\x00"+wm.traceID] = wm.frameSeq
	}
	var updates []CommittedTraceUpdate
	var storeEpoch any
	if err := tx.QueryRow(
		"SELECT store_epoch FROM trajectory_store_state WHERE singleton = 1",
	).Scan(&storeEpoch); err != nil && err != sql.ErrNoRows {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read store epoch")
		return nil, err
	}
	traceIDs := make([]string, 0, len(changedTraceIDs))
	for traceID := range changedTraceIDs {
		traceIDs = append(traceIDs, traceID)
	}
	sort.Strings(traceIDs)
	for _, traceID := range traceIDs {
		rows, err := tx.Query(
			`SELECT session_id, MAX(ingest_seq) AS revision
			 FROM (
			     SELECT trace_id, session_id, change_seq AS ingest_seq
			     FROM trajectory_current_records
			 )
			 WHERE trace_id = ? AND session_id IS NOT NULL
			 GROUP BY session_id`, traceID)
		if err != nil {
			logger.Error(logComponent).Err(err).Str("trace_id", traceID).
				Msg("[trajectory] failed to read committed revisions")
			return nil, err
		}
		type revisionRow struct {
			sessionID string
			revision  int
		}
		var revisionRows []revisionRow
		for rows.Next() {
			var row revisionRow
			if scanErr := rows.Scan(&row.sessionID, &row.revision); scanErr != nil {
				_ = rows.Close()
				logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan revision")
				return nil, scanErr
			}
			revisionRows = append(revisionRows, row)
		}
		_ = rows.Close()
		for _, row := range revisionRows {
			var lifecycle string
			lifecycleErr := tx.QueryRow(
				`SELECT lifecycle
				 FROM trajectory_current_records
				 WHERE trace_id = ? AND session_id = ?
				 ORDER BY change_seq DESC
				 LIMIT 1`, traceID, row.sessionID).Scan(&lifecycle)
			if lifecycleErr != nil && lifecycleErr != sql.ErrNoRows {
				logger.Error(logComponent).Err(lifecycleErr).Msg("[trajectory] failed to read lifecycle")
				return nil, lifecycleErr
			}
			if lifecycleErr == sql.ErrNoRows {
				lifecycle = "final"
			}
			var epochPtr *string
			if epochText, isStr := storeEpoch.(string); isStr {
				epochPtr = &epochText
			}
			updates = append(updates, CommittedTraceUpdate{
				SessionID:  row.sessionID,
				TraceID:    traceID,
				Revision:   row.revision,
				StoreEpoch: epochPtr,
				Lifecycle:  lifecycle,
				FrameSeq:   frameSeqs[row.sessionID+"\x00"+traceID],
			})
		}
	}
	return updates, nil
}

// ──────────────────────────── 写路径辅助（与 Python 助手一比一） ────────────────────────────

// recordOwnerKind 链 owner 的"记录"种类。Python: _RECORD_OWNER_KIND :329
const recordOwnerKind = "record"

// checkpointOwnerKind 链 owner 的"checkpoint"种类。Python: _CHECKPOINT_OWNER_KIND :330
const checkpointOwnerKind = "checkpoint"

// checkpointMessagesKey checkpoint 消息列表在链上的寻址键；该键不指名任何属性，
// 只在链构建期间为序列贴标签。Python: _CHECKPOINT_MESSAGES_KEY :334
const checkpointMessagesKey = "openjiuwen.retention.messages"

// trajectoryModeValues 轨迹库 eligible_traces 判定的模式闭集（稳定升序）。
// Python: _TRAJECTORY_MODE_VALUES :31-34
var trajectoryModeValues = swarmSchema.TrajectoryEligibleModes()

// errFrameKindUnknown 帧种类超出闭集。
var errFrameKindUnknown = errors.New("stream frame kind outside the closed set")

// frameWatermark 一条 (session, trace) 的帧水位。
type frameWatermark struct {
	sessionID string
	traceID   string
	frameSeq  int64
}

// spanIdentityKey 帧处理用的 span 身份键。
type spanIdentityKey struct{ traceID, spanID string }

// txQuerier 事务内查询面的最小接口（*sql.Tx 与 *sql.DB 皆满足）。
type txQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// hintRow 孤儿对账的会话提示行。
type hintRow struct {
	sessionID *string
	requestID *string
	runID     *string
	agentMode *string
}

// hintField 孤儿提示字段。
type hintField int

// 提示字段枚举。
const (
	hintFieldRequest hintField = iota
	hintFieldRun
	hintFieldMode
)

// uniqueTextHint 从提示行集合读唯一非空文本；空缺或值互相矛盾即 nil。
// Python: store.py:2845-2854 _unique_text_hint。
func uniqueTextHint(rows []hintRow, field hintField) *string {
	var unique *string
	for _, row := range rows {
		var value *string
		switch field {
		case hintFieldRequest:
			value = row.requestID
		case hintFieldRun:
			value = row.runID
		case hintFieldMode:
			value = row.agentMode
		}
		if value == nil || *value == "" {
			continue
		}
		if unique != nil && *unique != *value {
			return nil
		}
		copied := *value
		unique = &copied
	}
	return unique
}

// nextChangeSeqTx 事务面发号。
func nextChangeSeqTx(tx *sql.Tx) (int, error) {
	result, err := tx.Exec(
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
	var value int
	if err := tx.QueryRow("SELECT max_change_seq FROM trajectory_store_state WHERE singleton = 1").Scan(&value); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read change seq")
		return 0, err
	}
	return value, nil
}

// storedMaxChangeSeqTx 事务面读状态计数。
func storedMaxChangeSeqTx(tx *sql.Tx) (int, error) {
	var value int
	if err := tx.QueryRow("SELECT max_change_seq FROM trajectory_store_state WHERE singleton = 1").Scan(&value); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read max_change_seq")
		return 0, err
	}
	return value, nil
}

// hasFinalRecordTx 事务面终态判定。
func hasFinalRecordTx(tx *sql.Tx, traceID, spanID string) (bool, error) {
	row := tx.QueryRow(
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

// rotateStoreEpochTx 事务面轮换 epoch。
func rotateStoreEpochTx(tx *sql.Tx) error {
	if _, execErr := tx.Exec(
		"UPDATE trajectory_store_state SET store_epoch = ? WHERE singleton = 1",
		newStoreEpoch()); execErr != nil {
		logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to rotate store epoch")
		return execErr
	}
	return nil
}

// syncMaxIngestSeqTx 事务面同步水位。
func syncMaxIngestSeqTx(tx *sql.Tx) error {
	var currentMax int
	if err := tx.QueryRow(
		"SELECT COALESCE(MAX(ingest_seq), 0) AS max_ingest_seq FROM otlp_span_records").Scan(&currentMax); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read max ingest seq")
		return err
	}
	if _, execErr := tx.Exec(
		"UPDATE trajectory_store_state SET max_ingest_seq = ? WHERE singleton = 1", currentMax); execErr != nil {
		logger.Error(logComponent).Err(execErr).Msg("[trajectory] failed to sync max_ingest_seq")
		return execErr
	}
	return nil
}

// sortedRecordTraceIDs 去重升序的记录 trace id。
func sortedRecordTraceIDs(records []TraceRecordData) []string {
	seen := map[string]bool{}
	for i := range records {
		seen[records[i].TraceID] = true
	}
	out := make([]string, 0, len(seen))
	for traceID := range seen {
		out = append(out, traceID)
	}
	sort.Strings(out)
	return out
}

// boolToInt 布尔 → SQLite 整数。
func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// ──────────────────────────── 超期清理（store.py:1065-1355） ────────────────────────────

// DeleteExpired 以整页为单位退役每个会话最旧的过期 turn 页。
// 一个事务移除 plan_session_retention 选出的页、把它们留下的东西折叠进每个
// subject 的 checkpoint，然后回收不再被任何剩余记录或 checkpoint 可达的内容。
// 读者以新 store epoch 看到移除并从 checkpoint 重建。文件随后由增量 vacuum
// 收缩。retention 天数为零时跳过全部过期工作。Python: :1065-1098。
func (s *TrajectoryStore) DeleteExpired(now *int64) (int, error) {
	if s.RetentionDays == 0 {
		return 0, nil
	}
	connection, err := s.RequireConnection()
	if err != nil {
		return 0, err
	}
	currentTime := time.Now().Unix()
	if now != nil {
		currentTime = *now
	}
	cutoff := currentTime - int64(s.RetentionDays)*86400
	tx, err := connection.Begin()
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to begin expiry transaction")
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	removed, err := s.retireExpiredPages(tx, cutoff)
	if err != nil {
		return 0, err
	}
	if removed > 0 {
		if err := collectUnreachableContent(tx); err != nil {
			return 0, err
		}
		if err := rotateStoreEpochTx(tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to commit expiry")
		return 0, err
	}
	committed = true
	return removed, nil
}

// retireExpiredPages 移除过期 turn 页并推进它们留下的 checkpoint。
// Python: :1100-1168。
func (s *TrajectoryStore) retireExpiredPages(tx *sql.Tx, cutoff int64) (int, error) {
	// 页要等它上面每条记录都过期才过期，因此一条过期记录都没有的库无需规划。
	var one int
	err := tx.QueryRow(
		"SELECT 1 FROM trajectory_current_records WHERE created_at < ? LIMIT 1", cutoff).Scan(&one)
	hasExpired := err == nil
	if err != nil && err != sql.ErrNoRows {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to probe expired records")
		return 0, err
	}
	if !hasExpired {
		if err := deleteOrphanFrames(tx, cutoff); err != nil {
			return 0, err
		}
		return 0, nil
	}
	rows, err := tx.Query(
		`SELECT session_id, trace_id, span_id, parent_span_id, agent_mode,
		        view_subject_id, view_subject_kind, view_subject_session_id, view_projected,
		        turn_id, turn_number, start_time_unix_nano,
		        observed_time_unix_nano, lifecycle, created_at, change_seq
		 FROM trajectory_current_records
		 ORDER BY change_seq ASC`)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read current records")
		return 0, err
	}
	rowsBySession := map[string][]RetentionRow{}
	var sessionOrder []string
	for rows.Next() {
		row, scanErr := scanRetentionRow(rows)
		if scanErr != nil {
			_ = rows.Close()
			return 0, scanErr
		}
		key := checkpointSessionKey(derefOr(row.SessionID, ""))
		if _, ok := rowsBySession[key]; !ok {
			sessionOrder = append(sessionOrder, key)
		}
		rowsBySession[key] = append(rowsBySession[key], row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	resolver := newSequenceValueResolver(tx)
	removed := 0
	for _, sessionKey := range sessionOrder {
		sessionRows := rowsBySession[sessionKey]
		allFresh := true
		for _, row := range sessionRows {
			if row.CreatedAt < cutoff {
				allFresh = false
				break
			}
		}
		if allFresh {
			continue
		}
		var sessionID *string
		if sessionKey != "" {
			sessionID = &sessionKey
		}
		turnIDs, err := checkpointTraceTurnIDs(tx, sessionID)
		if err != nil {
			return 0, err
		}
		plan := PlanSessionRetention(sessionID, sessionRows, turnIDs, cutoff, trajectoryModesSet())
		if len(plan.DeletedRows) == 0 {
			continue
		}
		// 只有丢页的会话才付回读 checkpoint（连消息列表一起）的代价。
		checkpoints, err := s.loadCheckpoints(tx, sessionID, resolver)
		if err != nil {
			return 0, err
		}
		payloads, err := retiredPayloads(tx, plan.DeletedRows)
		if err != nil {
			return 0, err
		}
		updated := map[string]*RetentionCheckpoint{}
		subjectIDs := make([]string, 0, len(plan.Groups))
		for subjectID := range plan.Groups {
			subjectIDs = append(subjectIDs, subjectID)
		}
		sort.Strings(subjectIDs)
		for _, subjectID := range subjectIDs {
			retention := plan.Groups[subjectID]
			updated[subjectID] = AdvanceCheckpoint(checkpoints[subjectID], retention, payloads, resolver.value)
		}
		for subjectID, usage := range retiredUsage(plan.DeletedRows, payloads) {
			checkpoint := updated[subjectID]
			if checkpoint == nil {
				checkpoint = checkpoints[subjectID]
			}
			if checkpoint == nil {
				checkpoint = NewRetentionCheckpoint(subjectID)
			}
			checkpoint.AddUsage(usage)
			updated[subjectID] = checkpoint
		}
		if err := deleteRetiredRecords(tx, plan.DeletedRows); err != nil {
			return 0, err
		}
		values := make([]*RetentionCheckpoint, 0, len(updated))
		for _, subjectID := range subjectIDs {
			if checkpoint, ok := updated[subjectID]; ok {
				values = append(values, checkpoint)
			}
		}
		if err := writeCheckpoints(tx, sessionID, values); err != nil {
			return 0, err
		}
		removed += len(plan.DeletedRows)
	}
	if err := deleteOrphanFrames(tx, cutoff); err != nil {
		return 0, err
	}
	return removed, nil
}

// trajectoryModesSet 模式闭集的 set 形态。
func trajectoryModesSet() map[string]bool {
	out := map[string]bool{}
	for _, mode := range trajectoryModeValues {
		out[mode] = true
	}
	return out
}

// scanRetentionRow 读一行当前态记录为 RetentionRow（store.py:2669-2689）。
func scanRetentionRow(rows *sql.Rows) (RetentionRow, error) {
	var row RetentionRow
	var sessionID, parentSpanID, agentMode, subjectSessionID, turnID sql.NullString
	var turnNumber sql.NullInt64
	err := rows.Scan(
		&sessionID, &row.TraceID, &row.SpanID, &parentSpanID, &agentMode,
		&row.SubjectID, &row.SubjectKind, &subjectSessionID, &row.Projected,
		&turnID, &turnNumber, &row.StartTimeUnixNano,
		&row.ObservedTimeUnixNano, &row.Lifecycle, &row.CreatedAt, &row.ChangeSeq,
	)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to scan retention row")
		return row, err
	}
	if sessionID.Valid {
		row.SessionID = &sessionID.String
	}
	if parentSpanID.Valid {
		row.ParentSpanID = &parentSpanID.String
	}
	if agentMode.Valid {
		row.AgentMode = &agentMode.String
	}
	if subjectSessionID.Valid {
		row.SubjectSessionID = &subjectSessionID.String
	}
	if turnID.Valid {
		row.TurnID = &turnID.String
	}
	if turnNumber.Valid {
		value := turnNumber.Int64
		row.TurnNumber = &value
	}
	return row, nil
}

// loadCheckpoints 读一个会话的 checkpoint，消息列表一并解析。
// Python: :1170-1194 _load_checkpoints。
func (s *TrajectoryStore) loadCheckpoints(tx *sql.Tx, sessionID *string, resolver *sequenceValueResolver) (map[string]*RetentionCheckpoint, error) {
	checkpoints := map[string]*RetentionCheckpoint{}
	sessionKey := checkpointSessionKey(derefOr(sessionID, ""))
	rows, err := tx.Query(
		`SELECT subject_id, boundary_turn_id, boundary_change_seq, state_json
		 FROM trajectory_retention_checkpoints
		 WHERE session_id = ?`, sessionKey)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("session_id", sessionKey).
			Msg("[trajectory] failed to read checkpoints")
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var subjectID string
		var boundaryTurnID sql.NullString
		var boundaryChangeSeq int64
		var stateJSON string
		if scanErr := rows.Scan(&subjectID, &boundaryTurnID, &boundaryChangeSeq, &stateJSON); scanErr != nil {
			logger.Error(logComponent).Err(scanErr).Msg("[trajectory] failed to scan checkpoint")
			return nil, scanErr
		}
		var state map[string]any
		if err := jsonUnmarshal([]byte(stateJSON), &state); err != nil {
			logger.Error(logComponent).Err(err).Str("subject_id", subjectID).
				Msg("[trajectory] failed to parse checkpoint state")
			return nil, err
		}
		var boundaryKey *string
		if boundaryTurnID.Valid {
			boundaryKey = &boundaryTurnID.String
		}
		checkpoints[subjectID] = RetentionCheckpointFromState(
			subjectID, state, resolver.messages, boundaryKey, boundaryChangeSeq)
	}
	return checkpoints, rows.Err()
}

// deleteRetiredRecords 移除退役记录及其归档副本、冲突账、帧与引用。
// Python: :1195-1234 _delete_retired_records。
func deleteRetiredRecords(tx *sql.Tx, rows []RetentionRow) error {
	if _, err := tx.Exec(
		`CREATE TEMP TABLE IF NOT EXISTS retention_retired (
			trace_id TEXT NOT NULL,
			span_id TEXT NOT NULL,
			PRIMARY KEY (trace_id, span_id)
		)`); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to create retired temp table")
		return err
	}
	if _, err := tx.Exec("DELETE FROM temp.retention_retired"); err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := tx.Exec(
			"INSERT OR IGNORE INTO temp.retention_retired (trace_id, span_id) VALUES (?, ?)",
			row.TraceID, row.SpanID); err != nil {
			return err
		}
	}
	retired := "(trace_id, span_id) IN (SELECT trace_id, span_id FROM temp.retention_retired)"
	for _, table := range []string{
		"trajectory_current_records", "otlp_span_records", "otlp_record_conflicts",
	} {
		if _, err := tx.Exec("DELETE FROM " + table + " WHERE " + retired); err != nil {
			logger.Error(logComponent).Err(err).Str("table", table).
				Msg("[trajectory] failed to delete retired records")
			return err
		}
	}
	if _, err := tx.Exec(
		`DELETE FROM trajectory_stream_frames
		 WHERE span_ref IN (SELECT span_ref FROM trajectory_frame_spans WHERE ` + retired + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM trajectory_frame_spans WHERE " + retired); err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := tx.Exec(
			"DELETE FROM trajectory_sequence_refs WHERE owner_kind = ? AND owner_id = ?",
			recordOwnerKind, recordOwnerID(row.TraceID, row.SpanID)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM temp.retention_retired"); err != nil {
		return err
	}
	return nil
}

// deleteOrphanFrames 老化从未产出记录的 span 的帧。
// 有记录的 span 的帧由记录释放——提交时，或配置为保留时随其 turn 页。流在
// span 结束前被切断会给帧留下永无记录释放的局面，这些帧仍按模型产出时刻老化。
// Python: :1235-1269 _delete_orphan_frames。
func deleteOrphanFrames(tx *sql.Tx, cutoff int64) error {
	if _, err := tx.Exec(
		`DELETE FROM trajectory_stream_frames
		 WHERE timestamp_unix_nano < ?
		   AND span_ref IN (
		       SELECT spans.span_ref FROM trajectory_frame_spans AS spans
		       WHERE NOT EXISTS (
		           SELECT 1 FROM trajectory_current_records AS current
		           WHERE current.trace_id = spans.trace_id
		             AND current.span_id = spans.span_id
		       )
		   )`, cutoff*1_000_000_000); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to delete orphan frames")
		return err
	}
	// span 之被命名只是为了让帧指向它，retention 收走最后一帧后它的名字一文不值。
	if _, err := tx.Exec(
		`DELETE FROM trajectory_frame_spans
		 WHERE NOT EXISTS (
		     SELECT 1 FROM trajectory_stream_frames AS frames
		     WHERE frames.span_ref = trajectory_frame_spans.span_ref
		 )`); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to delete empty frame spans")
		return err
	}
	return nil
}

// writeCheckpoints 持久化 checkpoint、其消息列表为内容及其引用。
// Python: :1271-1320 _write_checkpoints。
func writeCheckpoints(tx *sql.Tx, sessionID *string, checkpoints []*RetentionCheckpoint) error {
	sessionKey := checkpointSessionKey(derefOr(sessionID, ""))
	updatedAt := time.Now().Unix()
	for _, checkpoint := range checkpoints {
		state := checkpoint.ToState(func(messages []map[string]any) any {
			return storeMessageSequence(tx, messages, updatedAt)
		})
		stateJSON, err := json.Marshal(state)
		if err != nil {
			logger.Error(logComponent).Err(err).Str("subject_id", checkpoint.SubjectID).
				Msg("[trajectory] failed to encode checkpoint state")
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO trajectory_retention_checkpoints (
				session_id, subject_id, boundary_turn_id,
				boundary_change_seq, state_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id, subject_id) DO UPDATE SET
				boundary_turn_id = excluded.boundary_turn_id,
				boundary_change_seq = excluded.boundary_change_seq,
				state_json = excluded.state_json,
				updated_at = excluded.updated_at`,
			sessionKey, checkpoint.SubjectID, checkpoint.BoundaryTurnKey,
			checkpoint.BoundaryChangeSeq, string(stateJSON), updatedAt); err != nil {
			logger.Error(logComponent).Err(err).Str("subject_id", checkpoint.SubjectID).
				Msg("[trajectory] failed to write checkpoint")
			return err
		}
		ownerID := checkpointOwnerID(sessionKey, checkpoint.SubjectID)
		if _, err := tx.Exec(
			"DELETE FROM trajectory_sequence_refs WHERE owner_kind = ? AND owner_id = ?",
			checkpointOwnerKind, ownerID); err != nil {
			return err
		}
		for _, seqHash := range CheckpointSequenceHeads(state) {
			if _, err := tx.Exec(
				`INSERT INTO trajectory_sequence_refs (owner_kind, owner_id, seq_hash)
				 VALUES (?, ?, ?)
				 ON CONFLICT(owner_kind, owner_id, seq_hash) DO NOTHING`,
				checkpointOwnerKind, ownerID, seqHash); err != nil {
				return err
			}
		}
	}
	return nil
}

// collectUnreachableContent 删除无记录或 checkpoint 可达的链节点与元素。
// Python: :1322-1354 _collect_unreachable_content。
func collectUnreachableContent(tx *sql.Tx) error {
	if _, err := tx.Exec(
		"CREATE TEMP TABLE IF NOT EXISTS retention_reachable (seq_hash TEXT PRIMARY KEY)"); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM temp.retention_reachable"); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`WITH RECURSIVE reachable(seq_hash) AS (
		     SELECT seq_hash FROM trajectory_sequence_refs
		     UNION
		     SELECT sequences.prev_hash
		     FROM trajectory_sequences AS sequences
		     JOIN reachable ON sequences.seq_hash = reachable.seq_hash
		     WHERE sequences.prev_hash IS NOT NULL
		 )
		 INSERT INTO temp.retention_reachable (seq_hash)
		 SELECT seq_hash FROM reachable`); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to collect reachable sequences")
		return err
	}
	if _, err := tx.Exec(
		"DELETE FROM trajectory_sequences WHERE seq_hash NOT IN (SELECT seq_hash FROM temp.retention_reachable)"); err != nil {
		return err
	}
	if _, err := tx.Exec(
		"DELETE FROM trajectory_blobs WHERE blob_hash NOT IN (SELECT blob_hash FROM trajectory_sequences)"); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM temp.retention_reachable"); err != nil {
		return err
	}
	return nil
}

// ──────────────────────────── 退役读取助手（store.py:2669-2854） ────────────────────────────

// retiredPayloads 读取每条即将退役记录的已存 OTLP 载荷。
// Python: :2690-2717。
func retiredPayloads(tx *sql.Tx, rows []RetentionRow) (map[string]map[string]any, error) {
	payloads := map[string]map[string]any{}
	const chunkSize = sequenceFetchChunk / 2
	for start := 0; start < len(rows); start += chunkSize {
		end := start + chunkSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		clauses := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk)*2)
		for _, row := range chunk {
			clauses = append(clauses, "(current.trace_id = ? AND current.span_id = ?)")
			args = append(args, row.TraceID, row.SpanID)
		}
		query := "SELECT current.trace_id AS trace_id, current.span_id AS span_id, " +
			currentRawJSONExpr + " AS raw_json FROM trajectory_current_records AS current " +
			currentArchiveJoin + " WHERE " + strings.Join(clauses, " OR ")
		stored, err := tx.Query(query, args...)
		if err != nil {
			logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read retired payloads")
			return nil, err
		}
		for stored.Next() {
			var traceID, spanID string
			var rawJSON []byte
			if scanErr := stored.Scan(&traceID, &spanID, &rawJSON); scanErr != nil {
				_ = stored.Close()
				return nil, scanErr
			}
			payload := ParseOtlpPayload(decodePayload(rawJSON))
			if payload != nil {
				payloads[traceID+"\x00"+spanID] = payload
			}
		}
		if err := stored.Err(); err != nil {
			_ = stored.Close()
			return nil, err
		}
		_ = stored.Close()
	}
	return payloads, nil
}

// retiredUsage 按用量主体汇总退役请求的 token 用量。
// Python: :2719-2742。
func retiredUsage(rows []RetentionRow, payloads map[string]map[string]any) map[string]map[string]int64 {
	facts := map[string]usageFact{}
	for _, row := range rows {
		payload := payloads[rowIdentity(row)]
		if payload == nil {
			continue
		}
		fact := requestUsageFactFromPayload(payload, row.TraceID, row.StartTimeUnixNano)
		if fact != nil {
			facts[fact.TraceID+"\x00"+fact.InferenceID] = *fact
		}
	}
	totals := map[string]map[string]int64{}
	for _, fact := range facts {
		subjectTotals, ok := totals[fact.SubjectID]
		if !ok {
			subjectTotals = map[string]int64{}
			totals[fact.SubjectID] = subjectTotals
		}
		for key, value := range fact.Usage {
			subjectTotals[key] += value
		}
	}
	return totals
}

// usageFact 一次推断的用量事实。
type usageFact struct {
	TraceID           string
	InferenceID       string
	SubjectID         string
	StartTimeUnixNano int64
	Usage             map[string]int64
}

// otlpAttributeValue 读 OTLP AnyValue 的四个标量分支。Python: :2929-2941。
func otlpAttributeValue(value any) any {
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		return nil
	}
	for _, key := range []string{"stringValue", "intValue", "doubleValue", "boolValue"} {
		if inner, present := valueMap[key]; present {
			return inner
		}
	}
	return nil
}

// requestUsageFactFromPayload 从已解析 OTLP 载荷提取一次推断的用量。
// Python: :2957-3021。
func requestUsageFactFromPayload(payload map[string]any, traceID string, startTimeUnixNano int64) *usageFact {
	var spans []any
	resources, _ := payload["resourceSpans"].([]any)
	for _, resourceSpan := range resources {
		resourceMap, isMap := resourceSpan.(map[string]any)
		if !isMap {
			continue
		}
		scopeSpans, _ := resourceMap["scopeSpans"].([]any)
		for _, scopeSpan := range scopeSpans {
			scopeMap, isScope := scopeSpan.(map[string]any)
			if !isScope {
				continue
			}
			inner, _ := scopeMap["spans"].([]any)
			spans = append(spans, inner...)
		}
	}
	if len(spans) != 1 {
		return nil
	}
	span, isMap := spans[0].(map[string]any)
	if !isMap {
		return nil
	}
	attributeEntriesMap := map[string]any{}
	attrs, _ := span["attributes"].([]any)
	for _, attribute := range attrs {
		attributeMap, isAttr := attribute.(map[string]any)
		if !isAttr {
			continue
		}
		key, isStr := attributeMap["key"].(string)
		if !isStr {
			continue
		}
		attributeEntriesMap[key] = attributeMap["value"]
	}
	attributes := map[string]any{}
	for key, value := range attributeEntriesMap {
		attributes[key] = otlpAttributeValue(value)
	}
	operation, _ := attributes["gen_ai.operation.name"].(string)
	if operation != "chat" && operation != "generate_content" && operation != "text_completion" {
		return nil
	}
	// viewer 按它读到的 inference id（精确字符串值）把累计用量接到请求上，
	// 因此按同一方式键控。⚠️ 22.9 真链实证修复：读发射面 semconv 常量
	// （uapclaw.*）——22.3 改名后此处残留 openjiuwen.* 旧键致 usage 恒空
	// （D-22.9-9）。
	inferenceValue, hasInference := attributeEntriesMap[agentteamsobs.UCInferenceID]
	inferenceID := ""
	if inferenceMap, isMap := inferenceValue.(map[string]any); hasInference && isMap {
		inferenceID, _ = inferenceMap["stringValue"].(string)
	}
	if strings.TrimSpace(inferenceID) == "" {
		return nil
	}
	subjectID := strings.TrimSpace(asString(attributes[agentteamsobs.UCExecutionSubjectID]))
	if subjectID == "" {
		subjectID = "main"
	}
	// token 计数按 viewer 读请求自身用量的方式：只读 int64 分支，且为它能精确
	// 表示的非负整数。
	usage := map[string]int64{}
	usageKeys := [][2]string{
		{"input", "gen_ai.usage.input_tokens"},
		{"cacheRead", "gen_ai.usage.cache_read.input_tokens"},
		{"cacheWrite", "gen_ai.usage.cache_write.input_tokens"},
		{"output", "gen_ai.usage.output_tokens"},
		{"reasoning", "gen_ai.usage.reasoning.output_tokens"},
	}
	for _, pair := range usageKeys {
		value, ok := Int64AttributeValue(attributeEntriesMap[pair[1]])
		if ok && value >= 0 && value <= MaxSafeInteger {
			usage[pair[0]] = value
		}
	}
	inputTokens, hasInput := usage["input"]
	outputTokens, hasOutput := usage["output"]
	if hasInput && hasOutput {
		total := inputTokens + outputTokens
		if total <= MaxSafeInteger {
			usage["total"] = total
		}
	}
	return &usageFact{
		TraceID:           traceID,
		InferenceID:       inferenceID,
		SubjectID:         subjectID,
		StartTimeUnixNano: startTimeUnixNano,
		Usage:             usage,
	}
}

// checkpointTraceTurnIDs 读一个会话每个 checkpoint 记录的 turn id，按 subject
// 与 trace。Python: :2654-2667。
func checkpointTraceTurnIDs(tx *sql.Tx, sessionID *string) (map[string]map[string][]string, error) {
	turnIDs := map[string]map[string][]string{}
	sessionKey := checkpointSessionKey(derefOr(sessionID, ""))
	rows, err := tx.Query(
		"SELECT subject_id, state_json FROM trajectory_retention_checkpoints WHERE session_id = ?",
		sessionKey)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to read checkpoint turn ids")
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var subjectID, stateJSON string
		if err := rows.Scan(&subjectID, &stateJSON); err != nil {
			return nil, err
		}
		var state map[string]any
		if err := jsonUnmarshal([]byte(stateJSON), &state); err != nil {
			return nil, err
		}
		turns, _ := state["turns"].(map[string]any)
		byTrace := map[string][]string{}
		if raw, ok := turns["trace_turn_ids"].(map[string]any); ok {
			for traceID, idsAny := range raw {
				var ids []string
				if list, isList := idsAny.([]any); isList {
					for _, id := range list {
						ids = append(ids, asString(id))
					}
				}
				byTrace[traceID] = ids
			}
		}
		turnIDs[subjectID] = byTrace
	}
	return turnIDs, rows.Err()
}

// storeMessageSequence 把一个消息列表存成内容寻址链并返回其引用。
// 链与所有持有相同消息的列表共享节点与元素，因此一个 checkpoint 的代价是
// 它的窗口新增的部分。Python: :2744-2792。
func storeMessageSequence(tx *sql.Tx, messages []map[string]any, createdAt int64) map[string]any {
	text, err := json.Marshal(messages)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to encode messages")
		return map[string]any{"hash": nil, "depth": 0}
	}
	sequence := agentteamsobs.BuildSequence(checkpointMessagesKey, string(text))
	if sequence == nil {
		return map[string]any{"hash": nil, "depth": 0}
	}
	firstChangeSeq, err := storedMaxChangeSeqTx(tx)
	if err != nil {
		return map[string]any{"hash": nil, "depth": 0}
	}
	for blobHash, content := range sequence.Blobs {
		if _, err := tx.Exec(
			`INSERT INTO trajectory_blobs (
				blob_hash, content, byte_size, first_change_seq, created_at
			) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(blob_hash) DO NOTHING`,
			blobHash, encodePayload(content), len(content), firstChangeSeq, createdAt); err != nil {
			logger.Error(logComponent).Err(err).Str("blob_hash", blobHash).
				Msg("[trajectory] failed to store checkpoint blob")
		}
	}
	for _, node := range sequence.Nodes {
		var prevHash any
		if node.PrevHash != "" {
			prevHash = node.PrevHash
		}
		if _, err := tx.Exec(
			`INSERT INTO trajectory_sequences (
				seq_hash, prev_hash, blob_hash, depth, created_at
			) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(seq_hash) DO NOTHING`,
			node.SeqHash, prevHash, node.BlobHash, node.Depth, createdAt); err != nil {
			logger.Error(logComponent).Err(err).Str("seq_hash", node.SeqHash).
				Msg("[trajectory] failed to store checkpoint node")
		}
	}
	return map[string]any{"hash": sequence.SeqHash, "depth": sequence.Depth}
}

// sequenceValueResolver 在写事务内重建链值，每链一次。Python: :2794-2843。
type sequenceValueResolver struct {
	tx     *sql.Tx
	values map[string]*string
}

// newSequenceValueResolver 构造。
func newSequenceValueResolver(tx *sql.Tx) *sequenceValueResolver {
	return &sequenceValueResolver{tx: tx, values: map[string]*string{}}
}

// value 返回一条链陈述的值；无法重建即 nil。Python: :2799-2828。
func (r *sequenceValueResolver) value(seqHash string) *string {
	if cached, ok := r.values[seqHash]; ok {
		return cached
	}
	rows, err := r.tx.Query(reachableNodesSQL, seqHash)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("seq_hash", seqHash).
			Msg("[trajectory] failed to walk sequence chain")
		r.values[seqHash] = nil
		return nil
	}
	nodes := map[string][2]any{} // seq_hash -> (prev_hash any, blob_hash string)
	for rows.Next() {
		var seq, blobHash string
		var prevHash any
		if scanErr := rows.Scan(&seq, &prevHash, &blobHash, new(int)); scanErr != nil {
			_ = rows.Close()
			r.values[seqHash] = nil
			return nil
		}
		nodes[seq] = [2]any{prevHash, blobHash}
	}
	_ = rows.Close()
	var elements []string
	cursor := seqHash
	for cursor != "" {
		node, ok := nodes[cursor]
		if !ok {
			break
		}
		elements = append(elements, node[1].(string))
		prev, isStr := node[0].(string)
		if !isStr {
			break
		}
		cursor = prev
	}
	// elements 已从尾到头，反转。
	for i, j := 0, len(elements)-1; i < j; i, j = i+1, j-1 {
		elements[i], elements[j] = elements[j], elements[i]
	}
	contents := map[string]string{}
	seen := map[string]bool{}
	var distinct []string
	for _, element := range elements {
		if !seen[element] {
			seen[element] = true
			distinct = append(distinct, element)
		}
	}
	for start := 0; start < len(distinct); start += sequenceFetchChunk {
		end := start + sequenceFetchChunk
		if end > len(distinct) {
			end = len(distinct)
		}
		chunk := distinct[start:end]
		marks := strings.Repeat("?,", len(chunk))
		marks = marks[:len(marks)-1]
		args := make([]any, 0, len(chunk))
		for _, hash := range chunk {
			args = append(args, hash)
		}
		blobRows, err := r.tx.Query(
			"SELECT blob_hash, content FROM trajectory_blobs WHERE blob_hash IN ("+marks+")", args...)
		if err != nil {
			logger.Error(logComponent).Err(err).Msg("[trajectory] failed to fetch sequence blobs")
			r.values[seqHash] = nil
			return nil
		}
		for blobRows.Next() {
			var hash string
			var content []byte
			if scanErr := blobRows.Scan(&hash, &content); scanErr != nil {
				_ = blobRows.Close()
				r.values[seqHash] = nil
				return nil
			}
			contents[hash] = string(decodePayload(content))
		}
		_ = blobRows.Close()
	}
	var resolved *string
	complete := len(elements) > 0
	for _, element := range elements {
		if _, ok := contents[element]; !ok {
			complete = false
			break
		}
	}
	if complete {
		values := make([]string, 0, len(elements))
		for _, element := range elements {
			values = append(values, contents[element])
		}
		rebuilt := agentteamsobs.RebuildValue(values)
		resolved = &rebuilt
	}
	r.values[seqHash] = resolved
	return resolved
}

// messages 返回 checkpoint 引用陈述的消息列表；无即 nil。Python: :2830-2842。
func (r *sequenceValueResolver) messages(reference any) []map[string]any {
	referenceMap, isMap := reference.(map[string]any)
	if !isMap {
		return nil
	}
	seqHash, hasHash := referenceMap["hash"]
	if !hasHash || seqHash == nil {
		depth, _ := referenceMap["depth"].(int64)
		if depth == 0 {
			return []map[string]any{}
		}
		return nil
	}
	value := r.value(asString(seqHash))
	if value == nil {
		return nil
	}
	var parsed any
	if err := jsonUnmarshal([]byte(*value), &parsed); err != nil {
		return nil
	}
	list, isList := parsed.([]any)
	if !isList {
		return nil
	}
	var messages []map[string]any
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			messages = append(messages, m)
		}
	}
	return messages
}
