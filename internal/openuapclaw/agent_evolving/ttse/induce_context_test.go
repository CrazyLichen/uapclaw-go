package ttse

import (
	"strings"
	"testing"
)

func TestFormatBankSection(t *testing.T) {
	if got := FormatBankSection([]string{"a", " ", "b"}, 0); got != "" {
		t.Errorf("max<=0 应返回空: %q", got)
	}
	if got := FormatBankSection([]string{"a", "b"}, 100); got != "- a\n- b" {
		t.Errorf("正常拼接不符: %q", got)
	}
	// 不切断行："- a" 长度 3；总预算 6 时只能容纳 "- b"（换行+3=4，前一行 3 共 7 > 6）
	if got := FormatBankSection([]string{"aaaa", "bbbb"}, 8); got != "- aaaa" {
		t.Errorf("超预算应整行截止: %q", got)
	}
	// 中文按字符计数。
	if got := FormatBankSection([]string{"中文规则"}, 6); got != "- 中文规则" {
		t.Errorf("中文计数不符: %q", got)
	}
}

func TestBuildInduceEvidence_完整与空(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "画图"},
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"name": "write_file", "arguments": map[string]any{"path": "a.py"}},
		}},
		{"role": "tool", "name": "write_file", "content": "ok"},
	}
	overall := 0.55
	ev := BuildInduceEvidence(messages, "画图", map[string]any{"accuracy": 0.4, "skip": nil, "str": "x"},
		&overall, 0, "en")
	if ev.IsEmpty() {
		t.Fatalf("非空消息不应 IsEmpty")
	}
	if !strings.Contains(ev.EvidenceText, "User query (task):\n画图") {
		t.Errorf("evidence_text 缺 query: %s", ev.EvidenceText)
	}
	if !strings.Contains(ev.EvidenceText, "Conversation snippet:\n") || !strings.Contains(ev.EvidenceText, "Tool call chain:\n") {
		t.Errorf("evidence_text 缺证据块: %s", ev.EvidenceText)
	}
	if !strings.Contains(ev.GraderNote, "[GRADER SCORES 0-1 per dimension, lower = weaker] accuracy=0.40 overall=0.55") {
		t.Errorf("grader note 不符: %s", ev.GraderNote)
	}
	// 空消息：chain 占位，snippet 空 → IsEmpty。
	emptyEv := BuildInduceEvidence(nil, "", nil, nil, 0, "en")
	if !emptyEv.IsEmpty() {
		t.Errorf("空消息证据应 IsEmpty")
	}
	if strings.Contains(emptyEv.EvidenceText, "Tool call chain:") {
		t.Errorf("占位工具链不应进入 evidence_text: %s", emptyEv.EvidenceText)
	}
	// 预算截断取首部。
	budgetEv := BuildInduceEvidence(messages, "画图", nil, nil, 12, "en")
	if runeLen(budgetEv.EvidenceText) != 12 {
		t.Errorf("预算截断不符: %q", budgetEv.EvidenceText)
	}
	// dim 全 nil 不产生 grader note。
	ev2 := BuildInduceEvidence(messages, "q", map[string]any{"a": nil}, nil, 0, "en")
	if ev2.GraderNote != "" {
		t.Errorf("全 nil dim 不应生成 grader note: %q", ev2.GraderNote)
	}
}
