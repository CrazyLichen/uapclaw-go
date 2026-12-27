package context_evolve_call

import "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"

// ──────────────────────────── 类型别名 ────────────────────────────
// 为避免 Go 包循环依赖（父包 metis_optimizer 导入 metis 子包，子包需 Record/Store），
// 契约类型下沉至 contracts 叶子包，父包保留同名别名维持 Python 对齐的公开面。

// ContextRetrievalResult 读侧结果别名。
// Python: contracts.py:14
type ContextRetrievalResult = contracts.ContextRetrievalResult

// ContextEvolveRecord 提交信封别名。
// Python: contracts.py:22
type ContextEvolveRecord = contracts.ContextEvolveRecord

// ContextRetriever 读侧契约别名。
// Python: contracts.py:33
type ContextRetriever = contracts.ContextRetriever

// ContextStore 状态边界契约别名。
// Python: contracts.py:42
type ContextStore = contracts.ContextStore

// ──────────────────────────── 常量 ────────────────────────────

// ScopeStatesConfigKey 与 contracts 包常量同值。
// Python: contracts.py:12
const ScopeStatesConfigKey = contracts.ScopeStatesConfigKey

// ──────────────────────────── 导出函数 ────────────────────────────

// NewContextRetrievalResult 构造检索结果（转发叶子包）。
func NewContextRetrievalResult(content string, evolutionContext, metadata map[string]any) *ContextRetrievalResult {
	return contracts.NewContextRetrievalResult(content, evolutionContext, metadata)
}
