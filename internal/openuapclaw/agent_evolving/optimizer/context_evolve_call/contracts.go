package context_evolve_call

import "context"

// ──────────────────────────── 结构体 ────────────────────────────

// ContextRetrievalResult 读侧结果：可注入文本 + 私有演化上下文。
// Python: openjiuwen/agent_evolving/optimizer/context_evolve_call/contracts.py:14
type ContextRetrievalResult struct {
	// Content 渲染后可注入 Agent 的文本
	Content string
	// EvolutionContext 算法私有跨阶段携带上下文（如 selected_tip_ids）
	EvolutionContext map[string]any
	// Metadata 可观测元数据
	Metadata map[string]any
}

// ContextEvolveRecord 在 Store 边界构建的提交信封。
// Python: contracts.py:22 ContextEvolveRecord
type ContextEvolveRecord struct {
	// ScopeID 演化作用域标识
	ScopeID string
	// Algorithm 算法标识（如 "metis"）
	Algorithm string
	// Payload 算法私有提交载荷
	Payload any
	// Metadata 扩展元数据
	Metadata map[string]any
	// EntryType 可选条目类型
	EntryType *string
}

// ContextRetriever 读侧契约：按 scope 与 query 检索待注入上下文。
// Python: contracts.py:33 ContextRetriever(Protocol)
type ContextRetriever interface {
	// Retrieve 检索渲染后的上下文与私有演化元数据
	Retrieve(ctx context.Context, scopeID string, query string) (*ContextRetrievalResult, error)
}

// ContextStore 状态边界契约：加载作用域状态并提交演化记录。
// Python: contracts.py:42 ContextStore(Protocol)
type ContextStore interface {
	// LoadState 读取某一演化作用域的 working state 快照
	LoadState(ctx context.Context, scopeID string) (any, error)
	// Commit 将一条已校验的演化记录提交到权威存储
	Commit(ctx context.Context, record ContextEvolveRecord) error
}

// ──────────────────────────── 常量 ────────────────────────────

// ScopeStatesConfigKey 维度级 Bind config 中承载 {scope_id: state} 快照的键。
// Python: contracts.py:12 SCOPE_STATES_CONFIG_KEY
const ScopeStatesConfigKey = "scope_states"

// ──────────────────────────── 导出函数 ────────────────────────────

// NewContextRetrievalResult 构造检索结果（保证两个 map 非 nil）。
func NewContextRetrievalResult(content string, evolutionContext, metadata map[string]any) *ContextRetrievalResult {
	if evolutionContext == nil {
		evolutionContext = map[string]any{}
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	return &ContextRetrievalResult{
		Content:          content,
		EvolutionContext: evolutionContext,
		Metadata:         metadata,
	}
}
