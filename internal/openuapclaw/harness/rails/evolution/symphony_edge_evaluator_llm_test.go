//go:build llm

// 16.7 LLM 边判决真模型冒烟（沿 KReal/16.3 llm 冒烟先例：ark deepseek-v4.1-flash 契约）。
// 运行方式: go test -tags llm ./internal/openuapclaw/harness/rails/evolution/ -run TestEvaluateSymphonyEdgeLLM -v
package evolution

import (
	"context"
	"os"
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	symllm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// modelSymphonyLLM core Model → SymphonyLLM 适配（llm 冒烟测试内联形态）。
type modelSymphonyLLM struct{ model *corellm.Model }

func (a *modelSymphonyLLM) Invoke(ctx context.Context, messages symllm.SymphonyMessages, options *symllm.InvokeOptions) (any, error) {
	dicts := []map[string]any{}
	for _, item := range messages.Items {
		role, _ := item["role"].(string)
		content, _ := item["content"].(string)
		dicts = append(dicts, map[string]any{"role": role, "content": content})
	}
	var invokeOpts []modelclients.InvokeOption
	if options != nil {
		if options.Temperature != nil {
			invokeOpts = append(invokeOpts, modelclients.WithInvokeTemperature(*options.Temperature))
		}
		if options.MaxTokens != nil {
			invokeOpts = append(invokeOpts, modelclients.WithInvokeMaxTokens(int(*options.MaxTokens)))
		}
	}
	message, err := a.model.Invoke(ctx, modelclients.NewDictsMessagesParam(dicts), invokeOpts...)
	if err != nil {
		return nil, err
	}
	content := message.Content.Text()
	if content == "" {
		for _, part := range message.Content.Parts() {
			if partText, isString := part.(string); isString {
				content += partText
			}
		}
	}
	return map[string]any{"content": content}, nil
}

// TestEvaluateSymphonyEdgeLLM_真模型判决 真模型严格解析冒烟。
func TestEvaluateSymphonyEdgeLLM_真模型判决(t *testing.T) {
	apiKey := os.Getenv("ARK_API_KEY")
	if apiKey == "" {
		t.Skip("ARK_API_KEY 未设置，跳过真模型冒烟")
	}
	model, err := corellm.NewModel(&llmschema.ModelClientConfig{
		ClientProvider: "openai",
		APIKey:         apiKey,
		APIBase:        os.Getenv("ARK_API_BASE"),
	}, &llmschema.ModelRequestConfig{ModelName: os.Getenv("ARK_MODEL")})
	if err != nil {
		t.Fatalf("构造 Model: %v", err)
	}
	var llm interfaces.SymphonyLLM = &modelSymphonyLLM{model: model}
	candidate := evaluatorCandidate("t-llm", "a", "b", "excel分析", "图表生成")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	summaries := map[string]SymphonyEdgeEvaluationSummary{candidate.CandidateID: {
		EndpointA: SymphonyEdgeEndpointSummary{Output: `{"tool": "run", "ok": true, "output": "销售汇总"}`},
		EndpointB: SymphonyEdgeEndpointSummary{Input: `{"tool": "run", "ok": true, "input": "销售汇总"}`},
	}}
	decisions = EvaluateSymphonyEdgeCandidates(context.Background(), llm, "分析销售数据并生成图表",
		[]SymphonyEdgeCandidate{candidate}, decisions, summaries)
	requireDecision := decisions[0]
	t.Logf("真模型判决: status=%s reason=%s", requireDecision.Status, requireDecision.Reason)
	if requireDecision.Status != EdgeStatusSuccess && requireDecision.Status != EdgeStatusFailure &&
		requireDecision.Status != EdgeStatusNoRelation {
		t.Fatalf("真模型判决状态非法: %s", requireDecision.Status)
	}
	if requireDecision.EvidenceMethod != EvidenceMethodModelAssisted {
		t.Fatalf("方法应为 model_assisted")
	}
}
