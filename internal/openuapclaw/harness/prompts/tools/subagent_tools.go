package tools

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentSpawnMetadataProvider subagent_spawn 工具元数据提供者
type SubagentSpawnMetadataProvider struct{}

// SubagentWaitMetadataProvider subagent_wait 工具元数据提供者
type SubagentWaitMetadataProvider struct{}

// SubagentListMetadataProvider subagent_list 工具元数据提供者
type SubagentListMetadataProvider struct{}

// SubagentSendInputMetadataProvider subagent_send_input 工具元数据提供者
type SubagentSendInputMetadataProvider struct{}

// SubagentCloseMetadataProvider subagent_close 工具元数据提供者
type SubagentCloseMetadataProvider struct{}

// SubagentResumeMetadataProvider subagent_resume 工具元数据提供者
type SubagentResumeMetadataProvider struct{}

// ──────────────────────────── 全局变量 ────────────────────────────

// SubagentResumeIdleMessage resume 后 idle 状态的引导文案（双语，非法语言回退 cn）。
// Python: SUBAGENT_RESUME_IDLE_MESSAGE (prompts/tools/subagent_tools.py:120)
var SubagentResumeIdleMessage = map[string]string{
	"cn": "实例已就绪，本次 resume 未投递新任务；turn_outcome 描述恢复前的上一轮结果，" +
		"不代表本次 resume 执行了新请求。" +
		"仅要求恢复时保持待命；有后续消息时直接 subagent_send_input，再 subagent_wait。" +
		"不要仅因 idle/completed 关闭实例或再次 resume。",
	"en": "Instance is ready; this resume call did not enqueue new work. " +
		"turn_outcome describes the previous turn before restoration; " +
		"it does not mean this resume call executed a new request. " +
		"If only restoration was requested, leave it idle. " +
		"For follow-up work, use subagent_send_input, then subagent_wait. " +
		"Do not close or resume it again just because it is idle/completed.",
}

// subagentSpawnDescription subagent_spawn 工具双语描述。
// Python: SUBAGENT_SPAWN_DESCRIPTION (prompts/tools/subagent_tools.py:14)
var subagentSpawnDescription = map[string]string{
	"cn": "为目标具体、范围清晰、可独立完成的子任务创建常驻子代理并下发首轮任务，立即返回 subagent_id 与 task_id。" +
		"仅当用户或 AGENTS.md/skill 明确要求委派/并行子代理时使用；" +
		"用户要求深度调研或细读代码库，本身不构成 spawn 条件。" +
		"spawn 不返回最终 output，必须在同一 turn 内调用 subagent_wait。" +
		"调用时必须提供 display_name（界面展示名）和 role（本轮子任务角色）。" +
		"优先委派可与本地工作并行的子任务；不要把必须先等结果才能继续的工作 spawn 出去后空等。" +
		"\n\n可用子代理类型（仅用于选择 subagent_type，不能单凭此列表 spawn）：\n{available_agents}",
	"en": "Create a persistent subagent for a concrete, bounded, self-contained subtask; " +
		"returns subagent_id and task_id immediately. " +
		"Use only when the user or AGENTS.md/skill explicitly asks for delegation or parallel sub-agents; " +
		"depth, research, or codebase analysis alone is not permission. " +
		"spawn does not return output—you must subagent_wait in the same turn. " +
		"Always provide display_name (UI label) and role (this subtask's role). " +
		"Prefer parallel sidecar tasks; do not spawn blocking critical-path work and idle-wait." +
		"\n\nAvailable agent types (choose subagent_type only; does not authorize spawning alone):\n" +
		"{available_agents}",
}

// subagentWaitDescription subagent_wait 工具双语描述。
// Python: SUBAGENT_WAIT_DESCRIPTION (prompts/tools/subagent_tools.py:35)
// 注：下方"1800000（30 分钟）"为上游文案笔误，逐字保留（偏差 D-25.8a-3）；
// 实际默认值为 2400000。

var subagentWaitDescription = map[string]string{
	"cn": "阻塞等待一个或多个 subagent_id 达到终态，返回 statuses、results、output_files 与 timed_out。" +
		"output_files[subagent_id] 是该子代理本轮回答的完整文件路径；" +
		"正文较长或后续还要引用细节时，用 read_file 读该文件，勿让子代理重复输出。" +
		"timeout_ms 默认 1800000（30 分钟）；简单查询可传 120000（2 分钟），" +
		"超长调研/编码可到上限 3600000。",
	"en": "Block until all listed subagent_ids reach a final status; returns statuses, " +
		"results, output_files, and timed_out. " +
		"output_files[subagent_id] is the absolute path to that subagent's full turn answer; " +
		"for long output or later reference, read_file that path instead of asking the subagent " +
		"to repeat it. Default timeout_ms is 1800000 (30 min); use 120000 (2 min) for " +
		"simple queries, and up to 3600000 for very long research or coding.",
}

// subagentListDescription subagent_list 工具双语描述。
// Python: SUBAGENT_LIST_DESCRIPTION (prompts/tools/subagent_tools.py:52)
var subagentListDescription = map[string]string{
	"cn": "列出当前父会话下的子代理与容量占用。" +
		"subagents / live_subagents 为存活实例（可 send_input）；" +
		"closed_subagents 为已关闭、可 subagent_resume 的实例；" +
		"summary 给出 live_count / closed_count。" +
		"向用户汇报时须以本次返回为准，勿凭对话历史臆造列表。",
	"en": "List subagents and capacity for the parent session. " +
		"subagents / live_subagents are live instances (send_input eligible); " +
		"closed_subagents are closed instances restorable via subagent_resume; " +
		"summary provides live_count / closed_count. " +
		"Report only what this call returns—do not reconstruct the roster from chat history.",
}

// subagentSendInputDescription subagent_send_input 工具双语描述。
// Python: SUBAGENT_SEND_INPUT_DESCRIPTION (prompts/tools/subagent_tools.py:70)
var subagentSendInputDescription = map[string]string{
	"cn": "向已存在的 subagent_id 投递后续消息，立即返回新 task_id。" +
		"wait 超时且方向错误时可传 interrupt=true 中止当前轮并改向。" +
		"实例已 close 或被淘汰时须先 subagent_resume。",
	"en": "Send follow-up input to an existing subagent_id; returns a new task_id immediately. " +
		"Use interrupt=true after a timed-out wait to cancel the current turn and redirect. " +
		"If the instance was closed or evicted, call subagent_resume first.",
}

// subagentCloseDescription subagent_close 工具双语描述。
// Python: SUBAGENT_CLOSE_DESCRIPTION (prompts/tools/subagent_tools.py:82)
var subagentCloseDescription = map[string]string{
	"cn": "在子代理不再需要时关闭实例并释放常驻名额；返回关闭前的状态。" +
		"已完成任务的子代理仍会占用名额，不要长期保留不再需要的实例。" +
		"用户刚要求恢复或还有待发送的后续消息时，应保留实例；不要仅因 idle/completed 就关闭。" +
		"会话上下文保留在 checkpointer，之后可用 subagent_resume 恢复。" +
		"RUNNING 实例会被拒绝，请先 subagent_wait 或 subagent_send_input(interrupt=true)。",
	"en": "Close a subagent when it is no longer needed and release its persistent slot; " +
		"returns the target's previous status before shutdown was requested. " +
		"Completed subagents remain open and count toward the capacity limit until closed—" +
		"don't keep instances around longer than necessary. " +
		"Keep an instance the user just asked to restore or that has follow-up input to send; " +
		"idle/completed alone is not a reason to close it. " +
		"Conversation history stays in checkpointer and can be restored with subagent_resume. " +
		"RUNNING instances are rejected—subagent_wait or subagent_send_input(interrupt=true) first.",
}

// subagentResumeDescription subagent_resume 工具双语描述。
// Python: SUBAGENT_RESUME_DESCRIPTION (prompts/tools/subagent_tools.py:101)
var subagentResumeDescription = map[string]string{
	"cn": "从 checkpointer 恢复 status=closed（manual/evicted）的 subagent，重新占用名额，不自动投递任务。" +
		"status=idle 的存活实例无需 resume，直接 subagent_send_input。" +
		"返回 restored=false 表示实例本就在内存中，不是恢复失败，无需 close 后重试。" +
		"仅要求恢复时保持实例待命；有后续消息时直接 subagent_send_input，再 subagent_wait。" +
		"恢复后的 idle/completed 不代表新请求已执行，不要因此立即 close 或再次 resume。",
	"en": "Restore a status=closed (manual/evicted) subagent from checkpointer and reclaim a slot; " +
		"does not enqueue work. Live status=idle instances need subagent_send_input, not resume. " +
		"restored=false means the instance was already in memory, not a restore failure; do not close and retry. " +
		"If only restoration was requested, leave the instance idle. " +
		"For follow-up work, use subagent_send_input, then subagent_wait. " +
		"idle/completed after resume does not mean a new request was executed; " +
		"do not immediately close or resume again.",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// GetSubagentSpawnInputParams 构建 subagent_spawn 工具的参数 Schema。
// Python: get_subagent_spawn_input_params (prompts/tools/subagent_tools.py:136)
func GetSubagentSpawnInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subagent_type": map[string]any{
				"type":        "string",
				"description": "Registered subagent type name.",
			},
			"task_description": map[string]any{
				"type":        "string",
				"description": "First-turn task prompt for the subagent.",
			},
			"display_name": map[string]any{
				"type":        "string",
				"description": "Short human-readable name shown in the UI (e.g. 'API Researcher').",
			},
			"role": map[string]any{
				"type":        "string",
				"description": "One-line role for this subtask (e.g. 'Review auth module changes').",
			},
			"browser_capabilities": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Required for browser_agent only; empty list for core-only tasks.",
			},
		},
		"required": []any{"subagent_type", "task_description", "display_name", "role"},
	}
}

// GetSubagentWaitInputParams 构建 subagent_wait 工具的参数 Schema。
// Python: get_subagent_wait_input_params (prompts/tools/subagent_tools.py:165)
func GetSubagentWaitInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subagent_ids": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Subagent ids to wait for.",
			},
			"timeout_ms": map[string]any{
				"type": "integer",
				"description": "Wait deadline in milliseconds. Default 1800000 (30 min); " +
					"use 120000 for quick tasks, up to 3600000 for very long research/coding.",
			},
		},
		"required": []any{"subagent_ids"},
	}
}

// GetSubagentListInputParams 构建 subagent_list 工具的参数 Schema。
// Python: get_subagent_list_input_params (prompts/tools/subagent_tools.py:184)
func GetSubagentListInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
		"required":   []any{},
	}
}

// GetSubagentSendInputInputParams 构建 subagent_send_input 工具的参数 Schema。
// Python: get_subagent_send_input_input_params (prompts/tools/subagent_tools.py:193)
func GetSubagentSendInputInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subagent_id": map[string]any{
				"type":        "string",
				"description": "Target subagent id.",
			},
			"query": map[string]any{
				"type":        "string",
				"description": "Follow-up task prompt for the subagent.",
			},
			"interrupt": map[string]any{
				"type":        "boolean",
				"description": "Cancel the active turn before enqueueing the new input.",
			},
		},
		"required": []any{"subagent_id", "query"},
	}
}

// GetSubagentCloseInputParams 构建 subagent_close 工具的参数 Schema。
// Python: get_subagent_close_input_params (prompts/tools/subagent_tools.py:217)
func GetSubagentCloseInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subagent_id": map[string]any{
				"type":        "string",
				"description": "Subagent id to close (from subagent_spawn).",
			},
		},
		"required": []any{"subagent_id"},
	}
}

// GetSubagentResumeInputParams 构建 subagent_resume 工具的参数 Schema。
// Python: get_subagent_resume_input_params (prompts/tools/subagent_tools.py:231)
func GetSubagentResumeInputParams(language string) map[string]any {
	_ = language
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subagent_id": map[string]any{
				"type":        "string",
				"description": "Subagent id to restore from checkpointer.",
			},
		},
		"required": []any{"subagent_id"},
	}
}

// GetName 返回工具名称 "subagent_spawn"。
func (p *SubagentSpawnMetadataProvider) GetName() string { return "subagent_spawn" }

// GetDescription 返回 "subagent_spawn" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentSpawnMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentSpawnDescription[language]; ok {
		return d
	}
	return subagentSpawnDescription["cn"]
}

// GetInputParams 返回 "subagent_spawn" 工具的参数 Schema。
func (p *SubagentSpawnMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentSpawnInputParams(language)
}

// GetName 返回工具名称 "subagent_wait"。
func (p *SubagentWaitMetadataProvider) GetName() string { return "subagent_wait" }

// GetDescription 返回 "subagent_wait" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentWaitMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentWaitDescription[language]; ok {
		return d
	}
	return subagentWaitDescription["cn"]
}

// GetInputParams 返回 "subagent_wait" 工具的参数 Schema。
func (p *SubagentWaitMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentWaitInputParams(language)
}

// GetName 返回工具名称 "subagent_list"。
func (p *SubagentListMetadataProvider) GetName() string { return "subagent_list" }

// GetDescription 返回 "subagent_list" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentListMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentListDescription[language]; ok {
		return d
	}
	return subagentListDescription["cn"]
}

// GetInputParams 返回 "subagent_list" 工具的参数 Schema。
func (p *SubagentListMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentListInputParams(language)
}

// GetName 返回工具名称 "subagent_send_input"。
func (p *SubagentSendInputMetadataProvider) GetName() string { return "subagent_send_input" }

// GetDescription 返回 "subagent_send_input" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentSendInputMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentSendInputDescription[language]; ok {
		return d
	}
	return subagentSendInputDescription["cn"]
}

// GetInputParams 返回 "subagent_send_input" 工具的参数 Schema。
func (p *SubagentSendInputMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentSendInputInputParams(language)
}

// GetName 返回工具名称 "subagent_close"。
func (p *SubagentCloseMetadataProvider) GetName() string { return "subagent_close" }

// GetDescription 返回 "subagent_close" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentCloseMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentCloseDescription[language]; ok {
		return d
	}
	return subagentCloseDescription["cn"]
}

// GetInputParams 返回 "subagent_close" 工具的参数 Schema。
func (p *SubagentCloseMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentCloseInputParams(language)
}

// GetName 返回工具名称 "subagent_resume"。
func (p *SubagentResumeMetadataProvider) GetName() string { return "subagent_resume" }

// GetDescription 返回 "subagent_resume" 工具的描述文本，按 language 选择中文或英文，未命中时用中文。
func (p *SubagentResumeMetadataProvider) GetDescription(language string) string {
	if d, ok := subagentResumeDescription[language]; ok {
		return d
	}
	return subagentResumeDescription["cn"]
}

// GetInputParams 返回 "subagent_resume" 工具的参数 Schema。
func (p *SubagentResumeMetadataProvider) GetInputParams(language string) map[string]any {
	return GetSubagentResumeInputParams(language)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// init 注册本文件的工具元数据提供者。
func init() {
	RegisterToolProvider(&SubagentSpawnMetadataProvider{})
	RegisterToolProvider(&SubagentWaitMetadataProvider{})
	RegisterToolProvider(&SubagentListMetadataProvider{})
	RegisterToolProvider(&SubagentSendInputMetadataProvider{})
	RegisterToolProvider(&SubagentCloseMetadataProvider{})
	RegisterToolProvider(&SubagentResumeMetadataProvider{})
}
