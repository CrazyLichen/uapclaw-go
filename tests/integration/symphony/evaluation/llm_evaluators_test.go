//go:build integration && llm

// 16.9 真模型用例：6 个 LLM 判分评估器（2 static + 4 trace）走真实模型端到端。
// 运行方式：
//
//	LLM_API_KEY=... LLM_API_BASE=... LLM_MODEL_NAME=... \
//	  go test -tags "integration llm" ./tests/integration/symphony/evaluation/ -v -run LLM
package symphonyevaluation

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// realModelAdapter core Model → interfaces.SymphonyLLM 适配（对齐 coreModelSymphonyLLM）
type realModelAdapter struct {
	model *corellm.Model
}

// Invoke 实现 interfaces.SymphonyLLM
func (a *realModelAdapter) Invoke(ctx context.Context, messages interfaces.SymphonyMessages,
	options *interfaces.InvokeOptions) (any, error) {
	params := model_clients.MessagesParam(model_clients.NewTextMessagesParam(messages.Text))
	if !messages.IsText {
		params = model_clients.NewDictsMessagesParam(messages.Items)
	}
	invokeOptions := []model_clients.InvokeOption{}
	if options != nil {
		if options.Timeout != nil {
			invokeOptions = append(invokeOptions, model_clients.WithInvokeTimeout(*options.Timeout))
		}
		if options.MaxTokens != nil {
			invokeOptions = append(invokeOptions, model_clients.WithInvokeMaxTokens(int(*options.MaxTokens)))
		}
	}
	return a.model.Invoke(ctx, params, invokeOptions...)
}

// realModelFromEnv 从环境变量构造真实 core Model（无配置 Skip）
func realModelFromEnv(t *testing.T) *realModelAdapter {
	t.Helper()
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey == "" {
		t.Skip("LLM_API_KEY/OPENAI_API_KEY 未配置，跳过真模型用例")
	}
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("LLM_MODEL_NAME")
	if modelName == "" {
		modelName = "deepseek-v4.1-flash"
	}
	model, err := corellm.NewModel(&schema.ModelClientConfig{
		ClientID:       "symphony-evaluation-llm",
		ClientProvider: "llm_OpenAI",
		APIKey:         apiKey,
		APIBase:        apiBase,
		Timeout:        120,
	}, &schema.ModelRequestConfig{ModelName: modelName})
	require.NoError(t, err)
	return &realModelAdapter{model: model}
}

// llmEvalFingerprint 真模型评估用指纹
func llmEvalFingerprint() *models.CapabilityFingerprint {
	return &models.CapabilityFingerprint{
		CapabilityDescriptor: &models.CapabilityDescriptor{
			CapabilityID:   "skill_flight",
			CapabilityType: "skill",
			Name:           "flight_booking",
			Description:    "查询指定日期与起降城市的航班并完成机票预订，不提供退改签服务",
			Classification: "travel",
			Tags:           []string{"机票", "出行"},
			ContentHash:    "hash_llm_eval",
			Inputs:         []models.CapabilityIO{{Name: "departure_city", Type: "string"}},
			Outputs:        []models.CapabilityIO{{Name: "ticket", Type: "string"}},
		},
	}
}

// llmEvalCase 真模型评估用轨迹用例（含两次工具调用与最终回答）
func llmEvalCase() models.EvaluationCase {
	success := true
	ttft := 150.0
	e2e := 1200.0
	return models.EvaluationCase{
		CaseID:         "case_llm_1",
		CapabilityID:   "skill_flight",
		CapabilityType: "skill",
		Query:          "帮我订明天北京到上海的机票",
		Output:         "已为您预订明天北京飞往上海的 MU5101 航班机票。",
		Success:        &success,
		Latency:        &models.Latency{TTFT: &ttft, E2E: &e2e},
		Message: []map[string]any{
			{"role": "user", "content": "帮我订明天北京到上海的机票"},
			{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "tc1", "type": "function",
					"function": map[string]any{"name": "flight_booking", "arguments": `{"from":"北京","to":"上海"}`}},
				map[string]any{"id": "tc2", "type": "function",
					"function": map[string]any{"name": "payment", "arguments": `{"order":"O1"}`}},
			}},
			{"role": "tool", "tool_call_id": "tc1", "content": "MU5101 航班余票充足"},
			{"role": "tool", "tool_call_id": "tc2", "content": "支付成功"},
		},
	}
}

// assertRealJudgeResult 真模型判分结果公共断言（不断言具体分值与文案）
func assertRealJudgeResult(t *testing.T, result *models.MetricResult) {
	t.Helper()
	require.NotNil(t, result)
	require.NotEqual(t, models.MetricStatusError, result.Status, "reason=%s failures=%+v", result.Reason, result.Failures)
	require.NotEmpty(t, result.Reason)
	switch result.Status {
	case models.MetricStatusPass:
		require.NotNil(t, result.Score)
		require.Equal(t, 1.0, *result.Score)
	case models.MetricStatusFail:
		require.NotNil(t, result.Score)
		require.Equal(t, 0.0, *result.Score)
	case models.MetricStatusNotApplicable:
		require.Nil(t, result.Score)
		require.Equal(t, "llm_not_applicable", result.Details["not_applicable_code"])
	default:
		t.Fatalf("非预期真模型判分状态: %s", result.Status)
	}
}

// TestLLMEvaluators_所有语义评估器 6 个 LLM 判分评估器真实模型端到端
func TestLLMEvaluators_所有语义评估器(t *testing.T) {
	llm := realModelFromEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fp := llmEvalFingerprint()
	traceCase := llmEvalCase()

	staticCtx := func() *evaluation.EvaluationContext {
		ev := evaluation.NewEvaluationContext(fp)
		ev.LLM = llm
		ev.LLMEnabled = true
		return ev
	}
	traceCtx := func() *evaluation.EvaluationContext {
		ev := staticCtx()
		ev.Case = &traceCase
		return ev
	}

	type judgeCase struct {
		name      string
		evaluator evaluation.Evaluator
		context   *evaluation.EvaluationContext
	}
	cases := []judgeCase{
		{"description_quality", evaluation.NewDescriptionQualityEvaluator(), staticCtx()},
		{"classification_consistency", evaluation.NewClassificationConsistencyEvaluator(), staticCtx()},
		{"accuracy", evaluation.NewAccuracyEvaluator(), traceCtx()},
		{"completeness", evaluation.NewCompletenessEvaluator(), traceCtx()},
		{"capability_selection", evaluation.NewCapabilitySelectionEvaluator(), traceCtx()},
		{"composition_effectiveness", evaluation.NewCompositionEffectivenessEvaluator(), traceCtx()},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			result := item.evaluator.Evaluate(ctx, item.context)
			assertRealJudgeResult(t, result)
			t.Logf("%s => status=%s score=%v reason=%.120s", item.name, result.Status, ptrValue(result.Score), result.Reason)
		})
	}
}

// TestLLMEvaluators_准确性明显正确样本 准确性三值分支与明显正确样本
func TestLLMEvaluators_准确性明显正确样本(t *testing.T) {
	llm := realModelFromEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	fp := llmEvalFingerprint()
	traceCase := llmEvalCase()
	ev := evaluation.NewEvaluationContext(fp)
	ev.Case = &traceCase
	ev.LLM = llm
	ev.LLMEnabled = true
	result := evaluation.NewAccuracyEvaluator().Evaluate(ctx, ev)
	assertRealJudgeResult(t, result)
	t.Logf("accuracy(明显正确) => status=%s score=%v reason=%s", result.Status, ptrValue(result.Score), result.Reason)

	// 无关 query 样本：期望三值 null（若模型给出 0/1 也接受，不做脆弱断言）
	unrelated := traceCase
	unrelated.CaseID = "case_llm_unrelated"
	unrelated.Query = "今天天气怎么样"
	unrelated.Output = "今天北京晴，气温 5 度。"
	unrelated.Message = []map[string]any{
		{"role": "user", "content": "今天天气怎么样"},
		{"role": "assistant", "content": "今天北京晴，气温 5 度。"},
	}
	ev2 := evaluation.NewEvaluationContext(fp)
	ev2.Case = &unrelated
	ev2.LLM = llm
	ev2.LLMEnabled = true
	result2 := evaluation.NewAccuracyEvaluator().Evaluate(ctx, ev2)
	assertRealJudgeResult(t, result2)
	t.Logf("accuracy(无关query) => status=%s score=%v details=%v reason=%s",
		result2.Status, ptrValue(result2.Score), result2.Details, result2.Reason)
}

// ptrValue 指针取值展示
func ptrValue(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}
