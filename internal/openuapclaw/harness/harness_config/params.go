package harness_config

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/todo"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CreateDeepAgentParams 创建 DeepAgent 的参数集。
// Python: create_deep_agent() 的全部关键字参数。
// 定义在 harness_config 包而非 harness 包，以避免 harness_config → harness 循环依赖。
// harness 包的 CreateDeepAgent() 接收此类型作为入参。
type CreateDeepAgentParams struct {
	// Model 预构造的 Model 实例
	Model *llm.Model
	// Card Agent 身份卡片，nil 时创建默认卡片
	Card *agentschema.AgentCard
	// SystemPrompt 内层 ReActAgent 的系统提示词
	SystemPrompt string
	// ToolInstances Tool 实例列表，从中提取 ToolCard + 注册到 resource_mgr
	ToolInstances []tool.Tool
	// ToolCards 纯 ToolCard 列表（不含 Tool 实例），注册到 AbilityManager 提供 schema
	// Python: _normalize_tools 返回的 normalized_cards 中来自纯 ToolCard 的部分
	ToolCards []*tool.ToolCard
	// Mcps MCP 服务器配置列表
	Mcps []*mcptypes.McpServerConfig
	// Subagents 子 Agent 规格列表，支持 *SubAgentConfig 和 *DeepAgent
	Subagents []hschema.SubagentSpec
	// Rails AgentRail 实例列表
	Rails []interfaces.AgentRail
	// EnableTaskLoop 启用外层任务循环
	EnableTaskLoop bool
	// EnableAsyncSubagent 启用异步子 Agent 模式
	EnableAsyncSubagent bool
	// EnableSubagentRuntime 启用常驻子 Agent runtime
	EnableSubagentRuntime bool
	// AddGeneralPurposeAgent 添加通用目的子 Agent
	AddGeneralPurposeAgent bool
	// MaxIterations 每次 invoke 的最大 ReAct 迭代次数（0 表示不限）
	MaxIterations int
	// TaskLoopNoProgressGuard 任务循环无进展守卫，nil 时使用默认（启用 / 3 / 20）
	TaskLoopNoProgressGuard *hschema.TaskLoopNoProgressGuardConfig
	// SkillBudgetMaxSkills 技能提示词最大技能数，0 表示不限
	SkillBudgetMaxSkills int
	// SkillBudgetMaxTotalChars 技能提示词字符总预算，0 表示不限
	SkillBudgetMaxTotalChars int
	// Workspace 工作空间，nil 时创建默认
	Workspace *workspace.Workspace
	// Skills 技能定义列表
	Skills []string
	// Backend 后端协议实例（any 占位，P2 预留，等 Backend 实现时回填）
	Backend any
	// SysOperation 系统操作，nil 时自动创建默认
	SysOperation sysop.SysOperation
	// Language 提示词语言
	Language string
	// PromptMode 提示词模式
	PromptMode hschema.PromptMode
	// VisionModelConfig 视觉模型配置
	VisionModelConfig *hschema.VisionModelConfig
	// AudioModelConfig 音频模型配置
	AudioModelConfig *hschema.AudioModelConfig
	// EnableReadImageMultimodal 启用图像多模态读取；nil=auto（声明/探测解析链判定）。
	// Python: schema/deep_agent_spec.py:475 enable_read_image_multimodal: Optional[bool] = None
	EnableReadImageMultimodal *bool
	// EnableTaskPlanning 启用任务规划
	EnableTaskPlanning bool
	// ParallelToolCalls 是否并行执行同批工具调用；nil 沿用默认 true。
	// Python: create_deep_agent(parallel_tool_calls: bool = True)
	ParallelToolCalls *bool
	// EnableModelAnomalyDetectionRail 是否注册默认的模型异常检测 Rail。
	// nil 表示跟随上游默认（true）。用指针是为了区分"未设置"与"显式关闭"。
	// Python: factory.py create_deep_agent(enable_model_anomaly_detection_rail: bool = True)
	EnableModelAnomalyDetectionRail *bool
	// ProgressiveToolEnabled 启用渐进式工具暴露（deferred 工具目录）
	ProgressiveToolEnabled bool
	// ToolSearchLimit tool_search 默认结果条数（0 用默认 5）
	ToolSearchLimit int
	// RestrictToWorkDir 限制文件访问到工作空间目录。
	// 使用 *bool 指针以区分"未设置"(nil)和"显式设为 false"，与 SubagentCreateParams 保持一致。
	RestrictToWorkDir *bool
	// InvocationLogDir 调用日志目录（17.4b2 增强件，Python create_deep_agent(invocation_log_dir=...)）
	InvocationLogDir string
	// DefaultMode 初始 Agent 模式
	DefaultMode hschema.AgentMode
	// ModelSelection 模型选择配置
	ModelSelection []hschema.ModelSelectionEntry
	// EnableSkillDiscovery 启用技能发现
	EnableSkillDiscovery bool
	// AutoCreateWorkspace 是否自动创建工作空间
	AutoCreateWorkspace bool
	// FactoryKwargs 工厂额外参数，对齐 Python: **factory_kwargs 展开合并。
	// Python 中 factory_kwargs 会展开合并到 create_kwargs，Go 中暂存为 map，
	// 由 CreateDeepAgent 内部按需展开到对应字段。
	FactoryKwargs map[string]any
	// CompletionTimeout 完成超时时间（秒）
	CompletionTimeout float64
	// ContextEngineConfig 上下文引擎配置
	// Python: context_engine_config=_deep_agent_context_engine_config(config)
	ContextEngineConfig *schema.ContextEngineConfig
	// TodoModifyFactory todo_modify 工具工厂注入（Python 无此字段）。
	// Python 通过 install_todo_modify_compat_patch() 模块级 monkey-patch 实现，
	// Go 机制差异显式注入；nil 时 TaskPlanningRail 使用原生工具。
	TodoModifyFactory todo.TodoModifyToolFactory
}
