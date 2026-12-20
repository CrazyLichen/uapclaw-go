package symphony

import (
	"context"
	"testing"
)

func TestLLMTokenUsageTracker_累计与汇总(t *testing.T) {
	tracker := NewLLMTokenUsageTracker()
	tracker.Add(&LLMTokenUsageRecord{Stage: "plan", Operation: "one_shot", Backend: "jiuwenswarm", Model: "m", PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30})
	tracker.Add(&LLMTokenUsageRecord{Stage: "plan", Operation: "one_shot", Backend: "jiuwenswarm", Model: "m", PromptTokens: 5, CompletionTokens: 5, TotalTokens: 10})
	summary := tracker.Summary()
	total := summary["total"].(map[string]any)
	if total["request_count"].(int) != 2 || total["prompt_tokens"].(int) != 15 || total["total_tokens"].(int) != 40 {
		t.Fatalf("total = %v", total)
	}
	byStage := summary["by_stage"].(map[string]map[string]any)
	if len(byStage) != 1 {
		t.Fatalf("by_stage = %v", byStage)
	}
	records := summary["records"].([]map[string]any)
	if len(records) != 2 || records[0]["source"] != "provider" {
		t.Fatalf("records = %v", records)
	}
}

func TestResetLLMTokenUsage(t *testing.T) {
	tokenUsageTracker.Add(&LLMTokenUsageRecord{Stage: "s", Operation: "o"})
	ResetLLMTokenUsage()
	if GetLLMTokenUsageSummary()["total"].(map[string]any)["request_count"].(int) != 0 {
		t.Fatal("reset 后应清零")
	}
}

func TestUsageContext作用域(t *testing.T) {
	restore := LLMUsageContext("beam", "final_rerank")
	defer restore()
	recordUsageFromResponse(&LLMConfig{Model: "m"}, map[string]any{"usage": map[string]any{"input_tokens": 3, "output_tokens": 4}}, "orchestration")
	records := tokenUsageTracker.Records()
	last := records[len(records)-1]
	if last.Stage != "beam" || last.Operation != "final_rerank" || last.PromptTokens != 3 || last.CompletionTokens != 4 || last.TotalTokens != 7 {
		t.Fatalf("record = %+v", last)
	}
	// operation 覆盖（_USAGE_OPERATION 优先于入参）
	restore2 := LLMUsageContext("stage2", "override_op")
	recordUsageFromResponse(&LLMConfig{Model: "m"}, map[string]any{}, "plain_op")
	restore2()
	last2 := tokenUsageTracker.Records()[len(tokenUsageTracker.Records())-1]
	if last2.Operation != "override_op" || last2.Source != "provider_missing_usage" {
		t.Fatalf("record2 = %+v", last2)
	}
}

func TestUsageInt多名尝试(t *testing.T) {
	if usageInt(map[string]any{"input_tokens": 7}, "prompt_tokens", "input_tokens") != 7 {
		t.Fatal("第二名命中")
	}
	if usageInt(map[string]any{"total_tokens": "9"}, "total_tokens") != 9 {
		t.Fatal("字符串数字解析")
	}
	if usageInt(nil, "x") != 0 {
		t.Fatal("nil 回 0")
	}
}

func TestProbeModelConnection_不可达端点(t *testing.T) {
	cfg := &LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://127.0.0.1:1"}}
	if err := ProbeModelConnection(context.Background(), cfg); err == nil {
		t.Fatal("不可达端点应报错")
	}
}

func TestCreateModelResponseObserver_记账桥接(t *testing.T) {
	observer := CreateModelResponseObserver(&LLMConfig{Model: "m"})
	if observer == nil {
		t.Fatal("应返回回调")
	}
	observer(map[string]any{"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 3}}, "plan", "one_shot")
	records := tokenUsageTracker.Records()
	last := records[len(records)-1]
	if last.TotalTokens != 5 || last.Model != "m" {
		t.Fatalf("record = %+v", last)
	}
}

func TestThinkingDisabledRequestOverrides_三键(t *testing.T) {
	extra := ThinkingDisabledRequestOverrides()["extra_body"].(map[string]any)
	if extra["thinking"].(map[string]any)["type"] != "disabled" || extra["enable_thinking"] != false {
		t.Fatalf("extra = %v", extra)
	}
	if extra["chat_template_kwargs"].(map[string]any)["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %v", extra)
	}
}
