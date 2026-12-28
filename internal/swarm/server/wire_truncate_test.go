package server

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestSanitizeHistoryRecordForWire_短记录原样保留 验证小记录不被改动。
func TestSanitizeHistoryRecordForWire_短记录原样保留(t *testing.T) {
	record := map[string]any{"role": "user", "content": "hello", "id": "1"}
	got := sanitizeHistoryRecordForWire(record)
	if got["content"] != "hello" || got["role"] != "user" {
		t.Fatalf("小记录不应被改动: %v", got)
	}
	if _, truncated := got["truncated"]; truncated {
		t.Fatalf("小记录不应带 truncated: %v", got)
	}
}

// TestSanitizeHistoryRecordForWire_字符串截断UTF8安全 验证 16KB 截断不切坏多字节字符。
func TestSanitizeHistoryRecordForWire_字符串截断UTF8安全(t *testing.T) {
	long := strings.Repeat("中文", 12000) // 24000 字符，远超 16KB
	got := sanitizeHistoryRecordForWire(map[string]any{"role": "user", "content": long})
	content, ok := got["content"].(string)
	if !ok {
		t.Fatalf("content 类型 = %T", got["content"])
	}
	if len(content) > historyWireStringLimit {
		t.Fatalf("截断后字节数 = %d, 上限 %d", len(content), historyWireStringLimit)
	}
	if !strings.HasSuffix(content, historyWireTruncateSuffix) {
		t.Fatalf("应带截断后缀: %q", content[len(content)-20:])
	}
	if !utf8.ValidString(content) {
		t.Fatal("截断结果必须是合法 UTF-8")
	}
}

// TestSanitizeHistoryRecordForWire_保留MCPApp MCP App 结构化块原样保留。
func TestSanitizeHistoryRecordForWire_保留MCPApp(t *testing.T) {
	mcpApp := map[string]any{"structuredContent": map[string]any{"n": 42, "deep": strings.Repeat("a", 20000)}}
	record := map[string]any{
		"role":       "assistant",
		"event_type": "chat.tool_result",
		"content":    strings.Repeat("x", 20000),
		"raw_output": map[string]any{"mcp_app": mcpApp},
	}
	got := sanitizeHistoryRecordForWire(record)
	raw, _ := got["raw_output"].(map[string]any)
	if raw == nil || raw["mcp_app"] == nil {
		t.Fatalf("mcp_app 应保留: %v", got)
	}
	if len(raw["mcp_app"].(map[string]any)["structuredContent"].(map[string]any)) != 2 {
		t.Fatalf("mcp_app 内容异常: %v", raw["mcp_app"])
	}
}

// TestSanitizeHistoryRecordForWire_超大记录折叠 记录超过 64KB 折叠为元数据 stub。
func TestSanitizeHistoryRecordForWire_超大记录折叠(t *testing.T) {
	record := map[string]any{
		"id": "rec-1", "role": "assistant", "event_type": "chat.tool_result",
		"content": strings.Repeat("z", 30000),
	}
	// 多个 16KB 字段，sanitize 后仍 >64KB
	for _, key := range []string{"field_a", "field_b", "field_c", "field_d", "field_e"} {
		record[key] = strings.Repeat("q", 20000)
	}
	got := sanitizeHistoryRecordForWire(record)
	if got["truncated"] != true {
		t.Fatalf("超大记录应折叠并标 truncated: %v", got)
	}
	if got["id"] != "rec-1" {
		t.Fatalf("应保留折叠键 id: %v", got)
	}
	if _, exists := got["field_a"]; exists {
		t.Fatalf("折叠应丢弃非保留键: %v", got)
	}
	content, _ := got["content"].(string)
	if len(content) > 512+len(historyWireTruncateSuffix) {
		t.Fatalf("折叠后 content 应被砍短: len=%d", len(content))
	}
}

// TestSanitizeHistoryRecordForWire_列表与深度限制 验证列表至多 100 项、深度上限。
func TestSanitizeHistoryRecordForWire_列表与深度限制(t *testing.T) {
	items := make([]any, 150)
	for i := range items {
		items[i] = i
	}
	var nested any = "leaf"
	for i := 0; i < historyWireDepthLimit+2; i++ {
		nested = map[string]any{"n": nested}
	}
	record := map[string]any{"role": "assistant", "items": items, "deep": nested}
	got := sanitizeHistoryRecordForWire(record)
	list, _ := got["items"].([]any)
	if len(list) != historyWireListLimit {
		t.Fatalf("列表长度 = %d, want %d", len(list), historyWireListLimit)
	}
	cur := any(got["deep"])
	depth := 0
	for {
		m, ok := cur.(map[string]any)
		if !ok {
			break
		}
		depth++
		cur = m["n"]
	}
	if depth > historyWireDepthLimit+1 {
		t.Fatalf("递归深度未受限: %v", got["deep"])
	}
}

// TestSplitHistoryRecordForStream_chatFinal切片 超大 chat.final 按字符切分并带 _part。
func TestSplitHistoryRecordForStream_chatFinal切片(t *testing.T) {
	original := strings.Repeat("大回答内容🚀", 12000) // 5 rune/组 * 12000 = 60000 rune，JSON 远超 64KB
	record := map[string]any{
		"id": "big-final-1", "role": "assistant", "event_type": "chat.final",
		"content": original,
	}
	chunks := splitHistoryRecordForStream(record)
	if len(chunks) < 2 {
		t.Fatalf("应切片为多帧，实际 %d", len(chunks))
	}
	var rebuilt strings.Builder
	seenIdx := map[int]bool{}
	for i, chunk := range chunks {
		part, ok := chunk["_part"].(map[string]any)
		if !ok {
			t.Fatalf("chunk %d 缺 _part: %v", i, chunk)
		}
		if part["record_id"] != "big-final-1" || part["total_parts"] != len(chunks) {
			t.Fatalf("_part 字段异常: %v", part)
		}
		idx := part["part_idx"].(int)
		if seenIdx[idx] {
			t.Fatalf("part_idx 重复: %d", idx)
		}
		seenIdx[idx] = true
		content, _ := chunk["content"].(string)
		if utf8.RuneCountInString(content) > historyWireRecordPartBytes/4 {
			t.Fatalf("单片字符数超限: %d", utf8.RuneCountInString(content))
		}
		rebuilt.WriteString(content)
	}
	if rebuilt.String() != original {
		t.Fatal("重组内容与原文不一致")
	}
}

// TestSplitHistoryRecordForStream_小chatFinal单帧 不超预算单帧且不带 _part。
func TestSplitHistoryRecordForStream_小chatFinal单帧(t *testing.T) {
	record := map[string]any{"id": "s1", "role": "assistant", "event_type": "chat.final", "content": "短回答"}
	chunks := splitHistoryRecordForStream(record)
	if len(chunks) != 1 {
		t.Fatalf("应单帧，实际 %d", len(chunks))
	}
	if _, hasPart := chunks[0]["_part"]; hasPart {
		t.Fatalf("单帧不应带 _part: %v", chunks[0])
	}
	if chunks[0]["content"] != "短回答" {
		t.Fatalf("content 被改写: %v", chunks[0])
	}
}

// TestSplitHistoryRecordForStream_非chatFinal走sanitize 非白名单事件走裁剪单帧。
func TestSplitHistoryRecordForStream_非chatFinal走sanitize(t *testing.T) {
	record := map[string]any{
		"id": "t1", "role": "assistant", "event_type": "chat.tool_result",
		"content": strings.Repeat("y", 30000),
	}
	chunks := splitHistoryRecordForStream(record)
	if len(chunks) != 1 {
		t.Fatalf("非 chat.final 应单帧，实际 %d", len(chunks))
	}
	content, _ := chunks[0]["content"].(string)
	if len(content) > historyWireStringLimit {
		t.Fatalf("应裁剪到 16KB 内: %d", len(content))
	}
}

// TestSplitHistoryRecordForStream_无ID使用兜底recordID 缺 id/request_id 时生成 hist- 前缀 id。
func TestSplitHistoryRecordForStream_无ID使用兜底recordID(t *testing.T) {
	record := map[string]any{
		"role": "assistant", "event_type": "chat.final",
		"content": strings.Repeat("x", 100000),
	}
	chunks := splitHistoryRecordForStream(record)
	if len(chunks) < 2 {
		t.Fatalf("应多帧，实际 %d", len(chunks))
	}
	part := chunks[0]["_part"].(map[string]any)
	id, _ := part["record_id"].(string)
	if !strings.HasPrefix(id, "hist-") {
		t.Fatalf("兜底 record_id 应以 hist- 开头: %q", id)
	}
}

// TestHistoryRecordsForStream_按通道分流 web 切片、非 web 仅裁剪。
func TestHistoryRecordsForStream_按通道分流(t *testing.T) {
	record := map[string]any{
		"id": "c1", "role": "assistant", "event_type": "chat.final",
		"content": strings.Repeat("a", 100000),
	}
	web := historyRecordsForStream(record, "web")
	if len(web) < 2 {
		t.Fatalf("web 应切片，实际 %d", len(web))
	}
	tui := historyRecordsForStream(record, "tui")
	if len(tui) != 1 {
		t.Fatalf("非 web 应单帧，实际 %d", len(tui))
	}
	content, _ := tui[0]["content"].(string)
	if len(content) > historyWireStringLimit {
		t.Fatalf("非 web 应裁剪到 16KB: %d", len(content))
	}
}
