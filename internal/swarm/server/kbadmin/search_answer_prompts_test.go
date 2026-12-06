package kbadmin

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// TestRenderSearchAnswerPrompts_占位符全量渲染 五个占位符均渲染为真实值、无残留
func TestRenderSearchAnswerPrompts_占位符全量渲染(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 30, 0, 0, time.Local)
	system, user, err := RenderSearchAnswerPrompts("中文", "[ref-1]\n正文", "退款流程", now)
	require.NoError(t, err)
	require.NotContains(t, system, "{{")
	require.NotContains(t, user, "{{")
	require.Contains(t, system, "Default response language: 中文")
	require.Contains(t, user, "[ref-1]\n正文")
	require.Contains(t, user, "2026-12-05 10:30:00")
	require.Contains(t, user, "星期") // 中文星期
	require.Contains(t, user, "退款流程")
}

// TestRenderSearchAnswerPrompts_星期映射 周日正确映射为星期日
func TestRenderSearchAnswerPrompts_星期映射(t *testing.T) {
	sunday := time.Date(2026, 12, 6, 0, 0, 0, 0, time.Local)
	_, user, err := RenderSearchAnswerPrompts("中文", "c", "q", sunday)
	require.NoError(t, err)
	require.Contains(t, user, "星期日")
}

// TestRenderSearchAnswerPrompts_占位漏渲报错 contexts 含占位符 → 校验拦截
func TestRenderSearchAnswerPrompts_占位漏渲报错(t *testing.T) {
	_, _, err := RenderSearchAnswerPrompts("中文", "{{contexts}}", "q", time.Now())
	require.ErrorContains(t, err, "占位符")
}

// TestBuildSearchAnswerContext 序号从 1 起与 hits 对齐、空行分隔
func TestBuildSearchAnswerContext(t *testing.T) {
	hits := []SearchHit{{Text: "甲"}, {Text: "乙"}}
	ctx := BuildSearchAnswerContext(hits)
	require.Equal(t, "[ref-1]\n甲\n\n[ref-2]\n乙", ctx)
}

// TestEffectiveRerankOverride 开关与覆盖段合成优先级
func TestEffectiveRerankOverride(t *testing.T) {
	full := &RerankConfig{APIKey: "k", BaseURL: "u", Model: "m"}
	f := false
	tr := true
	// false 显式关闭优先于三键覆盖
	got := effectiveRerankOverride(SearchTestRequest{Rerank: full, RerankEnabled: &f})
	require.Equal(t, RerankConfig{}, *got)
	// true 时走既有覆盖
	got = effectiveRerankOverride(SearchTestRequest{Rerank: full, RerankEnabled: &tr})
	require.Equal(t, *full, *got)
	// 均未传 = nil 回落
	require.Nil(t, effectiveRerankOverride(SearchTestRequest{}))
}

// TestSearchTest_答案渲染 with_answer=true → answer/answer_refs 对齐（MockLLM 经 enhanceLLMHook）
func TestSearchTest_答案渲染(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) { return "根据资料回答", nil }), "fallback"
	}
	defer func() { enhanceLLMHook = old }()

	hits, answer, refs, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	require.Equal(t, "根据资料回答", answer)
	require.Len(t, refs, len(hits))
	require.Equal(t, 1, refs[0].Ref)
	require.Equal(t, "sc1", refs[0].ChunkID)
}

// TestSearchTest_答案渲染_零结果不调LLM 0 命中 → answer 为空、不报错
func TestSearchTest_答案渲染_零结果不调LLM(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", false)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) { return "不该被调", nil }), "fallback"
	}
	defer func() { enhanceLLMHook = old }()

	hits, answer, refs, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.NoError(t, err)
	require.Empty(t, hits)
	require.Empty(t, answer)
	require.Empty(t, refs)
}

// TestSearchTest_答案渲染_LLM未装配 无默认模型 → 显式报错不静默
func TestSearchTest_答案渲染_LLM未装配(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "none" }
	defer func() { enhanceLLMHook = old }()

	_, _, _, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.ErrorContains(t, err, "LLM 未装配")
}

// collectStreamAnswer 答案流式测试助手：StreamTest 收集 hits 事件 + answer_delta
// 拼接 + done 携带的 refs（原同步 generateAnswer 断言口径等价迁移）
func collectStreamAnswer(t *testing.T, svc *SearchService, req SearchTestRequest) ([]SearchHit, string, []SearchAnswerRef, error) {
	t.Helper()
	var hits []SearchHit
	var answer string
	var refs []SearchAnswerRef
	err := svc.StreamTest(context.Background(), req, "test-sid", func(ev SearchEvent) {
		switch ev.Phase {
		case "hits":
			hits = ev.Hits
		case "answer_delta":
			answer += ev.Delta
		case "done":
			refs = ev.Refs
		}
	})
	return hits, answer, refs, err
}
