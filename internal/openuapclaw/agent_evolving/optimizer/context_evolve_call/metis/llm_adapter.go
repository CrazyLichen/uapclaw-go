package metis

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisReflectorLLM 将 Metis 反射器/Manager 绑定到核心 Model 客户端。
// Python: llm_adapter.py:22 MetisReflectorLLM
type MetisReflectorLLM struct {
	llm    *llm.Model
	model  string
	policy llm_resilience.LLMInvokePolicy
}

// ──────────────────────────── 全局变量 ────────────────────────────

// MetisLLMPolicy Metis Manager/反射器默认重试策略。
// Python: llm_adapter.py:14 METIS_LLM_POLICY
var MetisLLMPolicy = llm_resilience.LLMInvokePolicy{
	AttemptTimeoutSecs: 120.0,
	TotalBudgetSecs:    300.0,
	MaxAttempts:        2,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMetisReflectorLLM 绑定核心 Model、模型名与可选重试策略。
// Python: llm_adapter.py:22 MetisReflectorLLM(llm, model, policy=METIS_LLM_POLICY)
func NewMetisReflectorLLM(model *llm.Model, modelName string, policy ...llm_resilience.LLMInvokePolicy) *MetisReflectorLLM {
	p := MetisLLMPolicy
	if len(policy) > 0 {
		p = policy[0]
	}
	return &MetisReflectorLLM{llm: model, model: modelName, policy: p}
}

// AsyncGenerate 为一次 Metis Manager/ reflector 提示词生成文本。
// Python: llm_adapter.py:33 async_generate
func (r *MetisReflectorLLM) AsyncGenerate(ctx context.Context, prompt string) (string, error) {
	return llm_resilience.InvokeTextWithRetry(ctx, r.llm, r.model, prompt, r.policy)
}

// 编译期校验实现 PromptLLM。
var _ PromptLLM = (*MetisReflectorLLM)(nil)
