// mergeDescriptions（LightRAG _summarize_descriptions 等价物）单测：短列表
// 拼接 / 无 LLM 拼接 / LLM 摘要 / LLM 失败回落；摘要提示词槽位渲染断言。
//
// 文件目录：
//
//	（见 knowledgebase/doc.go）
package knowledgebase

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 测试桩 ────────────────────────────

// kbSummarizeLLM 记录 prompt 的 LLM 桩（嵌 stubKBLlm 补全接口面——
// simple_kb_test.go 同款空行为基座）。
type kbSummarizeLLM struct {
	stubKBLlm
	payload string
	prompts []string
}

func (f *kbSummarizeLLM) Invoke(_ context.Context, param model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	for _, m := range param.Messages() {
		if u, ok := m.(*llmschema.UserMessage); ok {
			f.prompts = append(f.prompts, u.Content.Text())
			break
		}
	}
	return llmschema.NewAssistantMessage(f.payload), nil
}

// ──────────────────────────── 用例 ────────────────────────────

// TestMergeDescriptions_短列表拼接 低于阈值直接拼接（无 LLM 调用）。
func TestMergeDescriptions_短列表拼接(t *testing.T) {
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{llmClient: &kbSummarizeLLM{payload: "should not be called"}}}
	got := kb.mergeDescriptions("entity", "证书轮换", []string{"描述一", "描述二"})
	assert.Equal(t, "描述一\n描述二", got)
}

// TestMergeDescriptions_空列表回落实体名。
func TestMergeDescriptions_空列表(t *testing.T) {
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{}}
	assert.Equal(t, "N", kb.mergeDescriptions("entity", "N", nil))
}

// TestMergeDescriptions_达阈值LLM摘要 达 defaultForceLLMSummaryOnMerge 且
// llmClient 可用 → 摘要提示词（槽位渲染 + JSON 行列表）。
func TestMergeDescriptions_达阈值LLM摘要(t *testing.T) {
	llm := &kbSummarizeLLM{payload: "  merged summary  "}
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{llmClient: llm}}
	descs := make([]string, defaultForceLLMSummaryOnMerge)
	for i := range descs {
		descs[i] = "描述" + strings.Repeat("x", i+1)
	}
	got := kb.mergeDescriptions("entity", "订单网关", descs)
	assert.Equal(t, "merged summary", got)
	require.Len(t, llm.prompts, 1)
	assert.Contains(t, llm.prompts[0], "entity Name: 订单网关")
	assert.Contains(t, llm.prompts[0], "1200")
	assert.Contains(t, llm.prompts[0], "```")
	assert.NotContains(t, llm.prompts[0], "~FENCE~")
	assert.Contains(t, llm.prompts[0], `"description":"描述x"`)
}

// TestMergeDescriptions_LLM失败回落摘要 llmClient 失败形态（返回空 payload）。
func TestMergeDescriptions_LLM失败回落(t *testing.T) {
	llm := &kbSummarizeLLM{payload: ""}
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{llmClient: llm}}
	descs := make([]string, defaultForceLLMSummaryOnMerge)
	for i := range descs {
		descs[i] = "d"
	}
	got := kb.mergeDescriptions("relationship", "A-B", descs)
	assert.Equal(t, strings.Join(descs, "\n"), got)
}

// TestMergeDescriptions_无LLM达阈值拼接 llmClient nil（GraphKB 无 LLM 装配）。
func TestMergeDescriptions_无LLM达阈值拼接(t *testing.T) {
	kb := &GraphKnowledgeBase{}
	descs := make([]string, defaultForceLLMSummaryOnMerge)
	for i := range descs {
		descs[i] = "d"
	}
	got := kb.mergeDescriptions("entity", "N", descs)
	assert.Equal(t, strings.Join(descs, "\n"), got)
}
