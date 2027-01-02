package subagent_runtime

import (
	"context"

	"go.opentelemetry.io/otel/trace"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentAgent 子代理执行体能力面（*harness.DeepAgent 满足）。
// Python: DeepAgent.create_subagent 返回值（鸭子类型读取 card/stream/invoke）。
type SubagentAgent interface {
	// Card 返回子代理身份卡片（对应 Python subagent.card）
	Card() *agentschema.AgentCard
}

// SubagentSpecInfo 父代理配置中单个子代理规格的展示字段。
// Python: SubAgentConfig.agent_card / display_name / role（control.py:1003-1006）
type SubagentSpecInfo struct {
	// AgentCard 规格的 Agent 卡片（nil 表示跳过）
	AgentCard *agentschema.AgentCard
	// DisplayName 配置的展示名
	DisplayName string
	// Role 配置的角色描述
	Role string
}

// ObservabilityPort 观测根 span 别名依赖端口。
// Python: instance.py/task_tool.py 内延迟 import extensions.observability.span_context.get_root_span
// 与 harness.observability.span_context.register_run_root_span/unregister_run_root_span；
// Go 因 subagent_runtime 无法反向 import harness/observability，由 harness 构造注入。
type ObservabilityPort struct {
	// GetRootSpan 按会话标识解析运行根 span（未找到返回 nil）
	GetRootSpan func(sessionID string) trace.Span
	// RegisterRunRootSpan 把根 span 别名到子会话标识
	RegisterRunRootSpan func(span trace.Span, sessionID string)
	// UnregisterRunRootSpan 移除子会话标识的根 span 别名
	UnregisterRunRootSpan func(span trace.Span, sessionID string)
}

// ParentPorts 父代理协作能力端口（依赖倒置，替代 Python getattr 鸭子类型）。
// Python: control.py / session_manager.py / output_file.py 对 parent_agent 的调用集合；
// Go 由 harness 构造并在构造 SubagentControl / SubagentSessionManager 时注入。
type ParentPorts struct {
	// CreateSubagent 创建指定类型的子代理执行体（Python: parent_agent.create_subagent）
	CreateSubagent func(ctx context.Context, subagentType, subSessionID string) (SubagentAgent, error)
	// SubagentSpecs 返回父代理配置的子代理规格（Python: parent_agent.deep_config.subagents）
	SubagentSpecs func() []SubagentSpecInfo
	// WorkspaceRoot 返回父代理工作空间根目录（Python: resolve_parent_workspace_root）
	WorkspaceRoot func() string
	// AffinityEnabled 是否启用 KV cache 亲和（Python: affinity_enabled(parent_agent)）
	AffinityEnabled func() bool
	// Observability 观测根别名端口
	Observability ObservabilityPort
}
