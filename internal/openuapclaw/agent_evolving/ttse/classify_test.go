package ttse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func TestParseAssignments_解析与回落(t *testing.T) {
	items := []RuleEntry{{Text: "f", RType: "fact"}, {Text: "t", RType: "tip"}}
	got := ParseAssignments("```json\n{\"assignments\":{\"1\":\"data-analytics-and-visualization\",\"2\":\"bogus\"}}\n```", items, nil)
	if len(got) != 2 || got[0].Category != "data-analytics-and-visualization" || got[1].Category != OtherCategory {
		t.Fatalf("assignments=%+v", got)
	}
	// 无 assignments 包装直接用 map；非法 key 忽略；缺失归 other。
	got2 := ParseAssignments("前缀 {\"1\":\"other\",\"x\":\"data-metrics\"} 后缀", items, nil)
	if got2[0].Category != OtherCategory || got2[1].Category != OtherCategory {
		t.Fatalf("assignments2=%+v", got2)
	}
	// 非法 JSON → 全 other。
	got3 := ParseAssignments("not json", items, nil)
	if got3[0].Category != OtherCategory {
		t.Fatalf("非法 JSON 应回落 other: %+v", got3)
	}
	if got := ParseAssignments("", nil, nil); len(got) != 0 {
		t.Fatalf("空 items 应返回空")
	}
	// 自定义 valid 白名单。
	got4 := ParseAssignments(`{"1":"custom","2":"x"}`, items, []string{"custom"})
	if got4[0].Category != "custom" || got4[1].Category != OtherCategory {
		t.Fatalf("自定义 valid 不符: %+v", got4)
	}
}

func TestClassifyRules_成功与失败(t *testing.T) {
	policy := llm_resilience.LLMInvokePolicy{AttemptTimeoutSecs: 5, TotalBudgetSecs: 10, MaxAttempts: 1}
	items := []RuleEntry{{Text: "matplotlib 中文字体", RType: "fact"}, {Text: "When chart: use python_exec to plot", RType: "tip"}}
	var captured string
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		captured = prompt
		return llmschema.NewAssistantMessage(`{"assignments":{"1":"data-analytics-and-visualization","2":"other"}}`), nil
	})
	got := ClassifyRules(context.Background(), model, "m", policy, items, nil)
	if len(got) != 2 || got[0].Category != "data-analytics-and-visualization" || got[1].Category != OtherCategory {
		t.Fatalf("ClassifyRules=%+v", got)
	}
	if !strings.Contains(captured, "1. [FACT] matplotlib 中文字体") || !strings.Contains(captured, "2. [TIP] When chart") ||
		!strings.Contains(captured, "- data-analytics-and-visualization:") {
		t.Fatalf("prompt 缺内容: %s", captured)
	}
	// LLM 失败 → 全部 other。
	failModel := newTTSEFakeModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return nil, errors.New("boom")
	})
	failed := ClassifyRules(context.Background(), failModel, "m", policy, items, nil)
	if len(failed) != 2 || failed[0].Category != OtherCategory || failed[1].Category != OtherCategory {
		t.Fatalf("失败回落不符: %+v", failed)
	}
	// 空白规则过滤后为空 → 不调 LLM。
	empty := ClassifyRules(context.Background(), failModel, "m", policy, []RuleEntry{{Text: " ", RType: "fact"}}, nil)
	if len(empty) != 0 {
		t.Fatalf("空规则应返回空")
	}
}

func TestExtractJSONObject(t *testing.T) {
	if got := extractJSONObject(""); got != nil {
		t.Fatalf("空应 nil")
	}
	if got := extractJSONObject(`{"a":1}`); got["a"].(float64) != 1 {
		t.Fatalf("直接对象解析失败: %v", got)
	}
	if got := extractJSONObject("```json\n{\"b\":2}\n```"); got["b"].(float64) != 2 {
		t.Fatalf("围栏对象解析失败: %v", got)
	}
	if got := extractJSONObject("xx {\"c\":3} yy"); got["c"].(float64) != 3 {
		t.Fatalf("子串对象解析失败: %v", got)
	}
	if got := extractJSONObject("{bad"); got != nil {
		t.Fatalf("坏 JSON 应 nil")
	}
}
