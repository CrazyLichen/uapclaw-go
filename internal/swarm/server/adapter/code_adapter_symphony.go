package adapter

// code_adapter_symphony.go Code 模式 Symphony 接线支撑
// （对齐 jiuwenswarm/server/runtime/agent_adapter/interface_code.py:503-531,1182,1789,2151）。

// ──────────────────────────── 全局变量 ────────────────────────────

// codePlanAllowedTools Code 模式 plan 白名单（完整 24 项逐字对齐
// Python _CODE_PLAN_ALLOWED_TOOLS；通用 defaultPlanModeAllowedTools 不改）。
var codePlanAllowedTools = []string{
	"enter_plan_mode",
	"exit_plan_mode",
	"ask_user",
	"request_a4p_intent_authorization",
	"task_tool",
	"subagent_spawn",
	"subagent_wait",
	"subagent_list",
	"subagent_send_input",
	"subagent_close",
	"subagent_resume",
	"read_file",
	"pcs_search",
	"grep",
	"list_files",
	"glob",
	"bash",
	"write_file",
	"edit_file",
	"tool_search",
	"tool_call",
	"symphony_read_graph",
	"symphony_refresh_graph",
	"symphony_compose_graph",
}
