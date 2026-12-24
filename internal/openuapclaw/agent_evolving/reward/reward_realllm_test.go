//go:build llm

package reward

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	// OpenAI 客户端工厂注册（model_clients registry init 面；单测进程需显式
	// blank import，生产经 host 装配链触发）。
	_ "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients/openai"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
)

// TestReward_真模型五步_文本交付物（llm tag，真实 ark 端点）：绕开诊断基建，
// reward.Reward 直连真模型——真出题/真取证（mini ReAct 驱动 run_checks/
// read_evidence 工具）/真判定/代码计分/代码总评，断言 payload 维度与总分。
// 无 LLM_API_KEY 时 Skip（规则 3.2）。
func TestReward_真模型五步_文本交付物(t *testing.T) {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		t.Skip("LLM_API_KEY 未设置：真模型 reward 引擎测试跳过")
	}
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("LLM_MODEL_NAME")
	if modelName == "" {
		modelName = "glm-5-3-flash-260828"
	}
	route := map[string]any{
		"model": modelName, "base_url": apiBase, "api_key": apiKey, "provider": "OpenAI",
	}
	model, err := NewModel(route)
	require.NoError(t, err)
	config := map[string]any{
		"producer": route, "judge": route, "evidence_model": route, "criteria_budget": 3,
	}
	options := &RewardOptions{
		TxtResponse: "# 季度报告\n\n**结论一：** 本季度核心业务整体稳定增长，重点项目按计划完成。\n\n" +
			"**结论二：** 部分流程协作效率仍有优化空间，下季度将聚焦降本增效。\n\n" +
			"**一句话总结：** 本季度稳中有进，目标基本达成。",
		Log: func(line string) { t.Logf("reward: %s", line) },
	}
	runner := &realModelEvidenceRunner{model: model}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	result, err := Reward(ctx, "直接回复一份季度报告（最终回复即交付物）", nil, config, options, runner)
	require.NoError(t, err, "真模型 reward 五步应成功")
	assert.Equal(t, SchemaVersion, result["schema_version"])
	total, _ := result["total"].(map[string]any)
	require.NotNil(t, total["score"], "总分应产出（模型不打分，代码计分）")
	dimensions := anyItems(result["sub_category_items"])
	require.NotEmpty(t, dimensions, "子项应非空")
	for _, raw := range dimensions {
		item, _ := raw.(map[string]any)
		assert.Contains(t, []string{"met", "partial", "unmet", "unknown"}, stringOf(item["status"]))
	}
	t.Logf("真模型 reward 总分=%v 子项=%d", total["score"], len(dimensions))
}

// realModelEvidenceRunner 真模型 + mini ReAct 的取证 runner（llm 测试专用）：
// 用 EVIDENCE_AGENT_PROMPT + 种子载荷直调模型，解析 run_checks/read_evidence
// 工具调用并经 EvidenceRun 执行，结果以 tool 消息回喂，直到无工具调用或轮限。
type realModelEvidenceRunner struct {
	model *Model
}

// RunRound 驱动一轮取证（evidence_agent.py run_agent 的 llm 测试等价）。
func (r *realModelEvidenceRunner) RunRound(ctx context.Context, run *EvidenceRun, seed map[string]any, turns int, already []map[string]any, stop <-chan struct{}) string {
	specs := EvidenceToolSpecs(run)
	toolInfos := make([]commonschema.ToolInfoInterface, 0, len(specs))
	for _, spec := range specs {
		toolInfos = append(toolInfos, commonschema.NewToolInfo(spec.Name, spec.Description, spec.InputParams))
	}
	seedJSON, _ := json.Marshal(seed)
	messages := []map[string]any{
		{"role": "system", "content": EvidenceAgentPrompt},
		{"role": "user", "content": string(seedJSON)},
	}
	for round := 0; round < turns; round++ {
		select {
		case <-stop:
			return ""
		default:
		}
		response, err := r.model.client.Invoke(ctx, model_clients.NewDictsMessagesParam(messages),
			model_clients.WithTools(toolInfos...))
		if err != nil {
			return fmt.Sprintf("Error: %v", err)
		}
		if len(response.ToolCalls) == 0 {
			return "" // 无工具调用 = 取证完成（evidence_agent.py:174-180 停止语义）
		}
		messages = append(messages, map[string]any{
			"role": "assistant",
			"content": func() any {
				if text := response.Content.Text(); text != "" {
					return text
				}
				return ""
			}(),
			"tool_calls": func() []map[string]any {
				calls := []map[string]any{}
				for _, call := range response.ToolCalls {
					calls = append(calls, map[string]any{"name": call.Name, "arguments": call.Arguments})
				}
				return calls
			}(),
		})
		for _, call := range response.ToolCalls {
			result := map[string]any{"action_error": fmt.Sprintf("unknown tool %q", call.Name)}
			switch call.Name {
			case "run_checks":
				var parsed struct {
					Checks []any `json:"checks"`
				}
				if json.Unmarshal([]byte(call.Arguments), &parsed) == nil {
					result = run.RunChecks(parsed.Checks)
				} else {
					result = map[string]any{"action_error": "checks 参数解析失败"}
				}
			case "read_evidence":
				var parsed struct {
					ID      string `json:"id"`
					Pattern string `json:"pattern"`
					Start   int    `json:"start"`
					Count   int    `json:"count"`
				}
				_ = json.Unmarshal([]byte(call.Arguments), &parsed)
				result = run.ReadEvidence(parsed.ID, parsed.Pattern, parsed.Start, parsed.Count)
			}
			payload, _ := json.Marshal(result)
			messages = append(messages, map[string]any{
				"role": "tool", "content": string(payload),
				"tool_call_id": call.ID,
			})
		}
		_ = strings.TrimSpace("")
	}
	return ""
}
