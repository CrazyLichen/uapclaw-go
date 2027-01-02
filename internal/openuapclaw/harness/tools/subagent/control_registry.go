package subagent

import (
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// GetSubagentControl 返回或懒创建父会话级子代理控制表。
// Python: get_subagent_control(parent_agent, session)（_control_registry.py:20）
func GetSubagentControl(
	parent interfaces.DeepAgentInterface,
	sessionID string,
) *subagent_runtime.SubagentControl {
	if parent == nil {
		return nil
	}
	return parent.GetSubagentControl(sessionID)
}

// ReleaseSubagentControl 取消父会话下全部子代理并摘除缓存的控制表。
// 失败仅记 Warn 日志不 panic，返回 error 供调用方决定是否继续上报。
// Python: release_subagent_control(parent_agent, parent_session_id, reason)（_control_registry.py:39）
func ReleaseSubagentControl(
	parent interfaces.DeepAgentInterface,
	sessionID, reason string,
) error {
	if parent == nil {
		return nil
	}
	err := parent.ReleaseSubagentControl(sessionID, reason)
	if err != nil {
		logger.Warn(logComponent).Err(err).
			Str("parent_session_id", sessionID).
			Str("reason", reason).
			Msg("release subagent control failed")
	}
	return err
}

// ReleaseAllSubagentControls 取消该 agent 上全部父会话缓存的子代理控制表。
// 失败仅记 Warn 日志不 panic。
// Python: release_all_subagent_controls(parent_agent, reason)（_control_registry.py:55）
func ReleaseAllSubagentControls(parent interfaces.DeepAgentInterface, reason string) {
	if parent == nil {
		return
	}
	parent.ReleaseAllSubagentControls(reason)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// requireSubagentSession 提取并校验工具调用的父会话标识。
// Python: get_subagent_control 的 `isinstance(session, Session)` 校验（_control_registry.py:22-26）
func requireSubagentSession(session sessioninterfaces.SessionFacade) (string, error) {
	if session == nil {
		return "", exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "subagent tools require a valid session in kwargs"),
		)
	}
	return session.GetSessionID(), nil
}
