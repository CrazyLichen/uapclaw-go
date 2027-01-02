package sections

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SectionIdentity 身份节名称
	SectionIdentity = "identity"
	// SectionSafety 安全节名称
	SectionSafety = "safety"
	// SectionSkills 技能节名称
	SectionSkills = "skills"
	// SectionTools 工具节名称
	SectionTools = "tools"
	// SectionTodo 待办节名称
	SectionTodo = "todo"
	// SectionTaskTool 任务工具节名称
	SectionTaskTool = "task_tool"
	// SectionToolNavigation 工具导航节名称
	SectionToolNavigation = "tool_navigation"
	// SectionProgressiveToolRules 渐进式工具规则节名称
	SectionProgressiveToolRules = "progressive_tool_rules"
	// SectionRuntime 运行时节名称
	SectionRuntime = "runtime"
	// SectionMemory 记忆节名称
	SectionMemory = "memory"
	// SectionSessionTools 会话工具节名称
	SectionSessionTools = "session_tools"
	// SectionSubagentTools 常驻子代理工具节名称
	// Python: SectionName.SUBAGENT_TOOLS = "subagent_tools" (sections/__init__.py L20)
	SectionSubagentTools = "subagent_tools"
	// SectionModeInstructions 模式指令节名称
	SectionModeInstructions = "mode_instructions"
	// SectionWorkspace 工作空间节名称
	SectionWorkspace = "workspace"
	// SectionHeartbeat 心跳节名称
	SectionHeartbeat = "heartbeat"
	// SectionContext 上下文节名称
	SectionContext = "context"
	// SectionExternalMemory 外部记忆节名称
	SectionExternalMemory = "external_memory"
	// SectionResponse 响应节名称
	SectionResponse = "response"
	// SectionCompletionSignal 完成信号节名称
	SectionCompletionSignal = "completion_signal"
	// SectionVerificationContract 验证契约节名称
	SectionVerificationContract = "verification_contract"
	// SectionGoalProtocol goal 协议节名称
	// Python: SectionName.GOAL_PROTOCOL = "goal_protocol" (sections/__init__.py L34)
	SectionGoalProtocol = "goal_protocol"
	// SectionTTSEFactsTips TTSE FACT/TIP 指引节名称
	// Python: SectionName.TTSE_FACTS_TIPS = "ttse_facts_tips" (sections/__init__.py L35)
	SectionTTSEFactsTips = "ttse_facts_tips"
)
