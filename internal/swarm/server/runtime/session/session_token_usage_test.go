//go:build !integration

package session

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// newTestLedger 创建指向临时目录的台账实例。
func newTestLedger(t *testing.T) (*SessionTokenUsageLedger, string) {
	t.Helper()
	dir := t.TempDir()
	return NewSessionTokenUsageLedger(dir, "sess-1", "WAL"), dir
}

// TestLedger_RecordAndSnapshot 记两笔（main+others）后快照聚合正确
func TestLedger_RecordAndSnapshot(t *testing.T) {
	ledger, _ := newTestLedger(t)
	in1, out1 := 100, 20
	in2, out2 := 50, 10
	ledger.Record("r1", "main", &in1, &out1)
	ledger.Record("r2", "others", &in2, &out2)

	snap := ledger.Snapshot()
	if snap["schema_version"] != 1 {
		t.Fatalf("schema_version = %v", snap["schema_version"])
	}
	main := snap["main"].(map[string]any)
	if main["input_tokens"] != 100 || main["output_tokens"] != 20 || main["calls_total"] != 1 {
		t.Fatalf("main 聚合不符: %v", main)
	}
	others := snap["others"].(map[string]any)
	if others["input_tokens"] != 50 || others["calls_total"] != 1 {
		t.Fatalf("others 聚合不符: %v", others)
	}
	if snap["revision"] != 2 {
		t.Fatalf("revision = %v", snap["revision"])
	}
}

// TestLedger_RequestIdempotent 同 request_id 重复记录不累计、revision 不增长
func TestLedger_RequestIdempotent(t *testing.T) {
	ledger, _ := newTestLedger(t)
	in, out := 10, 5
	ledger.Record("r1", "main", &in, &out)
	ledger.Record("r1", "main", &in, &out)
	main := ledger.Snapshot()["main"].(map[string]any)
	if main["input_tokens"] != 10 || main["calls_total"] != 1 {
		t.Fatalf("幂等失败: %v", main)
	}
}

// TestLedger_InvalidInput 空 request_id / 非法 category 报错；越界 token 记 NULL
func TestLedger_InvalidInput(t *testing.T) {
	ledger, _ := newTestLedger(t)
	if err := ledger.Record("", "main", nil, nil); err == nil {
		t.Fatalf("空 request_id 应报错")
	}
	in := 5
	if err := ledger.Record("r1", "bogus", &in, nil); err == nil {
		t.Fatalf("非法 category 应报错")
	}
	// 越界值 → NULL（COUNT 不计、SUM 忽略）
	huge := (1 << 53)
	if err := ledger.Record("r2", "main", &huge, nil); err != nil {
		t.Fatalf("越界值应静默记 NULL: %v", err)
	}
	main := ledger.Snapshot()["main"].(map[string]any)
	if main["input_tokens"] != nil {
		t.Fatalf("越界 input 应为 null: %v", main["input_tokens"])
	}
	if main["input_calls"] != 0 {
		t.Fatalf("input_calls = %v", main["input_calls"])
	}
}

// TestLedger_SnapshotEmptyOnMissingFile 文件不存在返回空快照
func TestLedger_SnapshotEmptyOnMissingFile(t *testing.T) {
	ledger, _ := newTestLedger(t)
	snap := ledger.Snapshot()
	main := snap["main"].(map[string]any)
	if main["calls_total"] != 0 || main["input_tokens"] != nil {
		t.Fatalf("空快照不符: %v", main)
	}
	if snap["revision"] != 0 {
		t.Fatalf("revision = %v", snap["revision"])
	}
}

// TestLedger_SnapshotMissingTables 库文件存在但缺表 → 空快照
func TestLedger_SnapshotMissingTables(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "session_token_usage.sqlite3")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE other(x)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	ledger := NewSessionTokenUsageLedger(dir, "sess-1", "WAL")
	snap := ledger.Snapshot()
	if snap["revision"] != 0 {
		t.Fatalf("缺表应返回空快照")
	}
}

// TestLedger_DELETEJournalMode DELETE 模式可设置；非法模式构造报错
func TestLedger_DELETEJournalMode(t *testing.T) {
	dir := t.TempDir()
	ledger := NewSessionTokenUsageLedger(dir, "sess-1", "DELETE")
	in := 1
	if err := ledger.Record("r1", "main", &in, nil); err != nil {
		t.Fatalf("DELETE 模式记录失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "session_token_usage.sqlite3")); err != nil {
		t.Fatalf("库文件未创建")
	}
	defer func() { recover() }()
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("非法 journal_mode 应 panic")
			}
		}()
		NewSessionTokenUsageLedger(dir, "sess-1", "BOGUS")
	}()
}

// TestClassifyUsageOwner 归类七分支
func TestClassifyUsageOwner(t *testing.T) {
	cases := []struct {
		name   string
		values map[string]any
		role   string
		want   string
	}{
		{"delegation", map[string]any{"delegation_id": "d1"}, "", "others"},
		{"leader", map[string]any{"role": "leader"}, "", "main"},
		{"teammate", map[string]any{"role": "teammate"}, "", "others"},
		{"depth", map[string]any{"depth": 2}, "", "others"},
		{"parent_invocation", map[string]any{"parent_invocation_id": "p1"}, "", "others"},
		{"agent_path", map[string]any{"agent_path": []any{"a", "b"}}, "", "others"},
		{"member_name", map[string]any{"member_name": "m"}, "", "others"},
		{"fallback_role", map[string]any{}, "leader", "main"},
		{"default", map[string]any{}, "", "main"},
	}
	for _, tc := range cases {
		if got := ClassifyUsageOwner(tc.values, tc.role); got != tc.want {
			t.Fatalf("%s: got %s want %s", tc.name, got, tc.want)
		}
	}
}
