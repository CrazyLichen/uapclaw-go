// symphony_rail_context.go rail 侧回调上下文访问器（D-16.7-2 适配层）。
// Python rail 直接读 ctx.inputs/session 属性；Go AgentCallbackContext 为
// 指针形态 Inputs + SessionFacade，集中在此封装。

package evolution

import (
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// cbcSessionID 回调会话标识（Python getattr(session, "get_session_id")）。
func cbcSessionID(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	if sess := cbc.Session(); sess != nil {
		return sess.GetSessionID()
	}
	return ""
}

// cbcMemberID 团队成员标识（team scope 语义；agent 模式恒空）。
func cbcMemberID(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	if member, ok := cbc.Inputs().(interface{ GetMemberID() string }); ok {
		return member.GetMemberID()
	}
	return ""
}

// cbcTeamID 团队标识。
func cbcTeamID(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	if team, ok := cbc.Inputs().(interface{ GetTeamID() string }); ok {
		return team.GetTeamID()
	}
	return ""
}

// cbcTraceID 当前回调轨迹标识（Go 基座无 ctxvar；经 RunContext 或缺省空）。
func cbcTraceID(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	// RunContext 无轨迹字段（心跳上下文专用）；Go 基座无 ctxvar trace，
	// 恢空串由 state.traceIds 以片段轨迹回填（Python state.trace_id or
	// _first_fragment_trace 等价承载）。
	_ = cbc
	return ""
}

// cbcInvokeInputs 取 invoke 输入指针。
func cbcInvokeInputs(cbc *agentinterfaces.AgentCallbackContext) *agentinterfaces.InvokeInputs {
	if cbc == nil {
		return nil
	}
	inputs, _ := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	return inputs
}
