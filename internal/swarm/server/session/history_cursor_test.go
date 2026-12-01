package session

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// fixtureRoot 隔离数据目录（对齐 session_flush_test 惯例）。
func fixtureRoot(t *testing.T) {
	t.Helper()
	t.Setenv("UAPCLAW_DATA_DIR", t.TempDir())
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
}

// history cursor 快照协议单测（对齐 session_history.py cursor 段）。

// TestEncodeDecodeCursorRoundtrip 编解码往返与跨语言兼容。
func TestEncodeDecodeCursorRoundtrip(t *testing.T) {
	payload := map[string]any{
		"v": 1, "stream": "abc", "dev": uint64(1), "ino": uint64(2),
		"end": 123, "pos": 45,
	}
	encoded := encodeHistoryCursor(payload)
	decoded, err := decodeHistoryCursor(encoded)
	if err != nil {
		t.Fatalf("解码不应失败: %v", err)
	}
	if decoded["v"].(float64) != 1 || decoded["stream"] != "abc" {
		t.Errorf("往返字段不一致: %v", decoded)
	}
	if decoded["end"].(float64) != 123 || decoded["pos"].(float64) != 45 {
		t.Errorf("end/pos 不一致: %v", decoded)
	}
	// Python sort_keys + ensure_ascii 的 JSON 布局：手工解码验证键序
	raw, _ := base64RawURLDecode(encoded)
	if !strings.HasPrefix(string(raw), `{"dev":`) {
		t.Errorf("应按字典序键序编码（Python sort_keys 等价），实际 %s", raw)
	}
}

// TestDecodeCursor_版本不符 报"version is unsupported"。
func TestDecodeCursor_版本不符(t *testing.T) {
	encoded := encodeHistoryCursor(map[string]any{"v": 999})
	if _, err := decodeHistoryCursor(encoded); err == nil {
		t.Fatal("版本不符应报错")
	} else if _, ok := err.(*InvalidHistoryCursor); !ok {
		t.Errorf("应为 InvalidHistoryCursor，实际 %T", err)
	}
}

// makeCursorFixture 建一个含 n 条 JSONL 记录的会话目录。
func makeCursorFixture(t *testing.T, sessionID string, n int) {
	t.Helper()
	dir := filepath.Join(GetSessionsDir(), sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	var sb strings.Builder
	for i := 0; i < n; i++ {
		line, _ := json.Marshal(map[string]any{
			"role": "user", "content": "msg-" + string(rune('a'+i)), "seq": i,
		})
		sb.Write(line)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, jsonlHistoryFileName), []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("写 JSONL 失败: %v", err)
	}
}

// TestReadHistoryCursorPage_分页幂等 首页固定快照、同 cursor 重复读取结果一致。
func TestReadHistoryCursorPage_分页幂等(t *testing.T) {
	fixtureRoot(t)
	const total = 7
	makeCursorFixture(t, "cur_a", total)
	restorable := func(m map[string]any) bool { return true }

	page1, err := ReadHistoryCursorPage("cur_a", "", false, 3, restorable, "")
	if err != nil {
		t.Fatalf("首页不应失败: %v", err)
	}
	if len(page1.Messages) != 3 || !page1.HasMore {
		t.Fatalf("首页应 3 条且 has_more，实际 %d/%v", len(page1.Messages), page1.HasMore)
	}
	if page1.Messages[0]["seq"].(float64) != 6 {
		t.Errorf("首页应为最新在前（seq=6），实际 %v", page1.Messages[0]["seq"])
	}
	if page1.NextCursor == nil || *page1.NextCursor == "" {
		t.Fatal("有更多页时应返回非空 next_cursor")
	}

	// 同 cursor 重复读取幂等（Python :963-966 注释语义）
	page1Again, err := ReadHistoryCursorPage("cur_a", *page1.NextCursor, true, 3, restorable, "")
	if err != nil {
		t.Fatalf("同 cursor 重读不应失败: %v", err)
	}
	if len(page1Again.Messages) != 3 {
		t.Fatalf("幂等重读应仍 3 条，实际 %d", len(page1Again.Messages))
	}

	// 翻到末页：2 条 + has_more=false + next_cursor null
	page3, err := ReadHistoryCursorPage("cur_a", *page1Again.NextCursor, true, 3, restorable, "")
	if err != nil {
		t.Fatalf("末页不应失败: %v", err)
	}
	if len(page3.Messages) != 1 || page3.HasMore {
		t.Fatalf("末页应 1 条且无更多，实际 %d/%v", len(page3.Messages), page3.HasMore)
	}
	if !page3.NextCursorIsNull() {
		t.Error("无更多页时 next_cursor 应为 null 语义")
	}
}

// TestReadHistoryCursorPage_快照变更 追加不破坏快照；截断报 HistorySnapshotChanged。
func TestReadHistoryCursorPage_快照变更(t *testing.T) {
	fixtureRoot(t)
	makeCursorFixture(t, "cur_b", 4)
	restorable := func(m map[string]any) bool { return true }

	page1, err := ReadHistoryCursorPage("cur_b", "", false, 2, restorable, "")
	if err != nil {
		t.Fatalf("首页不应失败: %v", err)
	}
	// 追加不破坏快照（Python :961-962 "never inspect appended bytes"）
	f, err := os.OpenFile(filepath.Join(GetSessionsDir(), "cur_b", jsonlHistoryFileName),
		os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	if _, err := f.WriteString(`{"role":"user","content":"appended"}` + "\n"); err != nil {
		t.Fatalf("写追加失败: %v", err)
	}
	_ = f.Close()
	if _, err := ReadHistoryCursorPage("cur_b", *page1.NextCursor, true, 2, restorable, ""); err != nil {
		t.Fatalf("追加后同 cursor 读取不应失败: %v", err)
	}

	// 截断快照 → HistorySnapshotChanged
	if err := os.WriteFile(filepath.Join(GetSessionsDir(), "cur_b", jsonlHistoryFileName),
		[]byte(`{}`), 0o644); err != nil {
		t.Fatalf("截断失败: %v", err)
	}
	if _, err := ReadHistoryCursorPage("cur_b", *page1.NextCursor, true, 2, restorable, ""); err == nil {
		t.Fatal("截断后应报快照变更")
	}
}

// TestEnsureCursorJSONLPath_legacy迁移 history.json 一次性迁移为 JSONL。
func TestEnsureCursorJSONLPath_legacy迁移(t *testing.T) {
	fixtureRoot(t)
	dir := filepath.Join(GetSessionsDir(), "cur_c")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	legacy := `[{"role":"user","content":"legacy-1"},{"role":"user","content":"legacy-2"}]`
	if err := os.WriteFile(filepath.Join(dir, "history.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("写 legacy 失败: %v", err)
	}
	path, err := ensureCursorJSONLPath("cur_c", "")
	if err != nil {
		t.Fatalf("迁移不应失败: %v", err)
	}
	if filepath.Base(path) != jsonlHistoryFileName {
		t.Errorf("应返回 JSONL 路径，实际 %s", path)
	}
	page, err := ReadHistoryCursorPage("cur_c", "", false, 10, func(m map[string]any) bool { return true }, "")
	if err != nil {
		t.Fatalf("迁移后读取不应失败: %v", err)
	}
	if len(page.Messages) != 2 {
		t.Errorf("迁移后应读到 2 条 legacy 记录，实际 %d", len(page.Messages))
	}
}

// base64RawURLDecode 测试辅助。
func base64RawURLDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}
