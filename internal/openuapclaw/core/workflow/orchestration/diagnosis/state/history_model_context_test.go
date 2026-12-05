package state

import (
	"testing"
	"time"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func TestHistoryToMessages_有序映射与元数据(t *testing.T) {
	h := []HistoryEvent{
		{Role: "user", Stage: "intent", Text: "首问"},
		{Role: "assistant", Stage: "guidance", Text: "问题卡"},
	}
	msgs := HistoryToMessages(h)
	if len(msgs) != 2 {
		t.Fatalf("条数: %d", len(msgs))
	}
	if msgs[0].GetContent().Text() != "[intent] 首问" {
		t.Fatalf("首条内容: %q", msgs[0].GetContent().Text())
	}
	// 有时间戳时入 metadata
	h[0].Timestamp = time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local)
	msgs = HistoryToMessages(h)
	if msgs[0].GetMetadata()["history_ts"] == nil {
		t.Fatalf("时间戳未入 metadata")
	}
}

func TestHistoryToMessages_空历史(t *testing.T) {
	if got := HistoryToMessages(nil); got != nil {
		t.Fatalf("空历史应返回 nil: %v", got)
	}
}

func TestNewHistoryModelContext_GetMessages尾部语义(t *testing.T) {
	h := []HistoryEvent{
		{Role: "user", Stage: "kb_history", Text: "m1"},
		{Role: "assistant", Stage: "guidance", Text: "m2"},
		{Role: "user", Stage: "confirm", Text: "m3"},
	}
	msgs := HistoryToMessages(h)
	mc, err := NewHistoryModelContext("ctx-1", "sess-1", msgs)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	all, err := mc.GetMessages(0, true)
	if err != nil || len(all) != 3 {
		t.Fatalf("全量: %v %d", err, len(all))
	}
	tail, err := mc.GetMessages(2, true)
	if err != nil || len(tail) != 2 || tail[0].GetContent().Text() != "[guidance] m2" {
		t.Fatalf("尾部: %v %+v", err, tail)
	}
	// 压缩写回落临时实例（不回写源 History 切片）
	mc.SetMessages([]llmschema.BaseMessage{llmschema.NewSystemMessage("compressed")}, true)
	if len(h) != 3 {
		t.Fatalf("写回污染了源 History")
	}
}
