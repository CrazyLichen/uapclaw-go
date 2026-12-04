package state

import (
	"testing"
)

func TestAppendHistory_追加时序(t *testing.T) {
	st := &DiagnosisState{}
	st.AppendHistory(HistoryEvent{Role: "user", Stage: "intent", Text: "收不到消息"})
	st.AppendHistory(HistoryEvent{Role: "assistant", Stage: "guidance", Text: "偶发还是必现？"})
	if len(st.History) != 2 {
		t.Fatalf("条数: %d", len(st.History))
	}
	if st.History[0].Role != "user" || st.History[1].Role != "assistant" {
		t.Fatalf("时序错: %+v", st.History)
	}
	// 空文本不产出（与 Trail append 同纪律）
	st.AppendHistory(HistoryEvent{Role: "user", Text: "  "})
	if len(st.History) != 2 {
		t.Fatalf("空文本应被丢弃: %d", len(st.History))
	}
}

func TestAppendHistory_时间戳自动补(t *testing.T) {
	st := &DiagnosisState{}
	st.AppendHistory(HistoryEvent{Role: "user", Text: "无时间戳"})
	if st.History[0].Timestamp.IsZero() {
		t.Fatalf("时间戳未补")
	}
}
