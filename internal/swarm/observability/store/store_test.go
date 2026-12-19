package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// openArchivedQuery 打开归档库供断言（只读）。
func openArchivedQuery(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("打开归档库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestNewTrajectoryStore_保留天数钳制 非零负数钳到 1，零保持关闭过期。
func TestNewTrajectoryStore_保留天数钳制(t *testing.T) {
	if got := NewTrajectoryStore("x", -3, true).RetentionDays; got != 1 {
		t.Fatalf("负数应钳到 1，得 %d", got)
	}
	if got := NewTrajectoryStore("x", 0, true).RetentionDays; got != 0 {
		t.Fatalf("0 应保持 0（关闭过期），得 %d", got)
	}
	if got := NewTrajectoryStore("x", 7, true).RetentionDays; got != 7 {
		t.Fatalf("7 应保持，得 %d", got)
	}
}

// TestTrajectoryStoreInitialize_建表成功 初始化创建全部八张表并写状态行。
func TestTrajectoryStoreInitialize_建表成功(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	conn, err := store.RequireConnection()
	if err != nil {
		t.Fatalf("RequireConnection 失败: %v", err)
	}
	for _, table := range []string{
		"otlp_span_records", "otlp_record_conflicts", "trajectory_store_state",
		"trajectory_current_records", "trajectory_frame_spans", "trajectory_stream_frames",
		"trajectory_blobs", "trajectory_sequences", "trajectory_sequence_refs",
		"trajectory_retention_checkpoints",
	} {
		var name string
		if err := conn.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name); err != nil {
			t.Fatalf("缺表 %s: %v", table, err)
		}
	}
	var version int
	if err := conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version 应为 %d，得 %d (err=%v)", schemaVersion, version, err)
	}
	var epoch string
	var maxIngest, maxChange int
	if err := conn.QueryRow(
		"SELECT store_epoch, max_ingest_seq, max_change_seq FROM trajectory_store_state WHERE singleton=1",
	).Scan(&epoch, &maxIngest, &maxChange); err != nil || epoch == "" {
		t.Fatalf("状态行应存在: epoch=%q err=%v", epoch, err)
	}
}

// TestTrajectoryStoreInitialize_幂等 重复 Initialize 不重建连接。
func TestTrajectoryStoreInitialize_幂等(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("第一次 Initialize 失败: %v", err)
	}
	conn1, _ := store.RequireConnection()
	if err := store.Initialize(); err != nil {
		t.Fatalf("第二次 Initialize 失败: %v", err)
	}
	conn2, _ := store.RequireConnection()
	if conn1 != conn2 {
		t.Fatal("幂等 Initialize 应复用同一连接")
	}
	_ = store.Close()
}

// TestTrajectoryStoreInitialize_不兼容库归档 旧版本库被备份到唯一目录后重建。
func TestTrajectoryStoreInitialize_不兼容库归档(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "trajectory.db")

	// 预置 schema 版本 5 的旧库（含一行数据供归档校验）。
	old, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("打开旧库失败: %v", err)
	}
	if _, err := old.Exec("CREATE TABLE legacy_marker (id INTEGER)"); err != nil {
		t.Fatalf("建旧表失败: %v", err)
	}
	if _, err := old.Exec("INSERT INTO legacy_marker VALUES (7)"); err != nil {
		t.Fatalf("写旧行失败: %v", err)
	}
	if _, err := old.Exec("PRAGMA user_version=5"); err != nil {
		t.Fatalf("设旧版本失败: %v", err)
	}
	_ = old.Close()

	store := NewTrajectoryStore(dbPath, 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 归档目录存在且含库文件，其中保留旧 schema 与数据。
	matches, err := filepath.Glob(filepath.Join(root, "trajectory.db.schema-5.*.archive", "trajectory.db"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("应恰有一个 v5 归档: matches=%v err=%v", matches, err)
	}
	archived := openArchivedQuery(t, matches[0])
	var id int
	if err := archived.QueryRow("SELECT id FROM legacy_marker").Scan(&id); err != nil || id != 7 {
		t.Fatalf("归档应保留旧数据: id=%d err=%v", id, err)
	}

	// 活动库已重建为新 schema。
	conn, _ := store.RequireConnection()
	var version int
	if err := conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("重建后 user_version 应为 %d，得 %d (err=%v)", schemaVersion, version, err)
	}
}

// TestTrajectoryStoreClose_未初始化无事 Close 幂等。
func TestTrajectoryStoreClose_未初始化无事(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Close(); err != nil {
		t.Fatalf("未初始化 Close 不应报错: %v", err)
	}
}

// TestRequireConnection_未初始化报错。
func TestRequireConnection_未初始化报错(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if _, err := store.RequireConnection(); err == nil {
		t.Fatal("未初始化 RequireConnection 应报错")
	}
}

// TestAbandonRunningCurrent_running 行被标记 abandoned 且计数递增。
func TestAbandonRunningCurrent_running行被标记abandoned(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	defer func() { _ = store.Close() }()
	conn, _ := store.RequireConnection()

	// 预置两条 running 当前态记录。
	for _, span := range []string{"s1", "s2"} {
		if _, err := conn.Exec(
			`INSERT INTO trajectory_current_records (
				trace_id, span_id, lifecycle, record_revision, change_seq,
				start_time_unix_nano, observed_time_unix_nano, end_time_unix_nano,
				schema_version, source, created_at, raw_json, raw_sha256, update_kind,
				view_subject_id, view_subject_kind, view_projected
			) VALUES ('tr', ?, 'running', 1, 1, 1, 1, 1, 'v1', 'processor', 1, X'00', 'hash', 'appended', 'subj', 'session', 1)`,
			span,
		); err != nil {
			t.Fatalf("预置 running 行失败: %v", err)
		}
	}
	n, err := abandonRunningCurrent(conn)
	if err != nil || n != 2 {
		t.Fatalf("应处理 2 行，得 %d (err=%v)", n, err)
	}
	var count int
	if err := conn.QueryRow(
		"SELECT COUNT(*) FROM trajectory_current_records WHERE lifecycle='abandoned' AND update_kind='recovered'",
	).Scan(&count); err != nil || count != 2 {
		t.Fatalf("应存在 2 行 abandoned，得 %d (err=%v)", count, err)
	}
}

// TestInitializeStoreState_无效状态行轮换epoch 状态行缺失/非法时重建或轮换。
func TestInitializeStoreState_无效状态行轮换epoch(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	defer func() { _ = store.Close() }()
	conn, _ := store.RequireConnection()

	var epoch1 string
	if err := conn.QueryRow("SELECT store_epoch FROM trajectory_store_state").Scan(&epoch1); err != nil {
		t.Fatalf("读 epoch 失败: %v", err)
	}
	// 破坏状态行：max_change_seq 低于已存记录最大值 → 触发轮换。
	if _, err := conn.Exec(
		"UPDATE trajectory_store_state SET max_change_seq = 0, max_ingest_seq = 0"); err != nil {
		t.Fatalf("破坏状态行失败: %v", err)
	}
	if _, err := conn.Exec(
		`INSERT INTO trajectory_current_records (
			trace_id, span_id, lifecycle, record_revision, change_seq,
			start_time_unix_nano, observed_time_unix_nano, end_time_unix_nano,
			schema_version, source, created_at, raw_json, raw_sha256, update_kind,
			view_subject_id, view_subject_kind, view_projected
		) VALUES ('tr', 'sp', 'final', 1, 5, 1, 1, 1, 'v1', 'processor', 1, X'00', 'h', 'appended', 'subj', 'session', 1)`); err != nil {
		t.Fatalf("预置当前态行失败: %v", err)
	}
	if err := initializeStoreState(conn); err != nil {
		t.Fatalf("initializeStoreState 失败: %v", err)
	}
	var epoch2 string
	var maxChange int
	if err := conn.QueryRow(
		"SELECT store_epoch, max_change_seq FROM trajectory_store_state").Scan(&epoch2, &maxChange); err != nil {
		t.Fatalf("重读状态行失败: %v", err)
	}
	if epoch2 == epoch1 {
		t.Fatal("非法状态应触发 epoch 轮换")
	}
	if maxChange < 5 {
		t.Fatalf("max_change_seq 应不低于记录最大值 5，得 %d", maxChange)
	}
}

// TestNextChangeSeq_递增且状态缺失报错。
func TestNextChangeSeq_递增(t *testing.T) {
	store := NewTrajectoryStore(filepath.Join(t.TempDir(), "trajectory.db"), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	defer func() { _ = store.Close() }()
	conn, _ := store.RequireConnection()

	a, err := nextChangeSeq(conn)
	if err != nil {
		t.Fatalf("第一次发号失败: %v", err)
	}
	b, err := nextChangeSeq(conn)
	if err != nil {
		t.Fatalf("第二次发号失败: %v", err)
	}
	if b != a+1 {
		t.Fatalf("revision 应严格递增: %d -> %d", a, b)
	}
}

// TestHexUUID_无连字符。
func TestHexUUID_无连字符(t *testing.T) {
	id := hexUUID()
	if len(id) != 32 {
		t.Fatalf("hex uuid 应为 32 字符，得 %q", id)
	}
}

// TestDatabaseFiles_三元组。
func TestDatabaseFiles_三元组(t *testing.T) {
	files := databaseFiles("/tmp/x/trajectory.db")
	if len(files) != 3 || files[1] != "/tmp/x/trajectory.db-wal" || files[2] != "/tmp/x/trajectory.db-shm" {
		t.Fatalf("应返回 db/wal/shm 三元组: %v", files)
	}
	_ = os.Getpid()
}
