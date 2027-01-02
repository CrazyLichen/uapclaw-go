// 项目控制面写方法（27.6）：create/rename/pin/remove/restore 薄代理与事件广播。
// Python: gateway/channel_manager/web/app_web_handlers.py:3183-3455,5701-5709。
package web

import (
	"context"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 结构体 ────────────────────────────

// projectAfterFunc 项目写方法转发完成后的网关侧维护回调。
// Python: proxy_unary_request(on_done=...) 回调，参数为 (ok, payload)；
// Go 额外透传请求 params（restore 的广播目标取请求里的 project_id）。
type projectAfterFunc func(wc *WebChannel, ok bool, payload map[string]any, params map[string]any)

// ──────────────────────────── 非导出函数 ────────────────────────────

// projectForwardHandler 把项目写方法经 E2A 转发 AgentServer，保留结构化错误 payload。
// Python: _project_create/_project_rename/_project_pin/_project_restore →
// proxy_unary_request(preserve_error_payload=True / on_done=...)。
// 客户端不可达 → SERVICE_UNAVAILABLE「AgentServer is unavailable」；
// 失败回包保留完整 payload（create 的结构化错误明细），code 缺省 BAD_REQUEST。
func projectForwardHandler(wc *WebChannel, ac *routing.AgentClient, method string, after projectAfterFunc) methodHandler {
	return func(ws wsSender, reqID string, params map[string]any, sessionID string) {
		if ac == nil || !ac.ServerReady() {
			logger.Warn(logComponent).
				Str("method", method).
				Str("req_id", reqID).
				Msg("project forward skipped: AgentServer unavailable")
			wc.sendResponse(ws, reqID, false, nil, "AgentServer is unavailable", WsErrServiceUnavailable)
			return
		}
		env := e2a.E2AFromAgentFields(reqID,
			e2a.WithFieldChannelID(wc.ChannelID()),
			e2a.WithFieldSessionID(sessionID),
			e2a.WithFieldReqMethod(method),
			e2a.WithFieldParams(params),
		)
		fwdCtx, fwdCancel := context.WithTimeout(context.Background(), configForwardTimeout)
		resp, err := ac.SendRequest(fwdCtx, env)
		fwdCancel()
		if err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("method", method).
				Str("req_id", reqID).
				Msg("project forward failed")
			wc.sendResponse(ws, reqID, false, nil, err.Error(), WsErrServiceUnavailable)
			return
		}
		if resp == nil {
			wc.sendResponse(ws, reqID, false, nil, "AgentServer returned empty response", WsErrServiceUnavailable)
			return
		}
		// Python proxy_unary_request：dict(response.payload) 浅拷贝后交回调与回写，
		// 回调可安全补充字段而不污染底层响应对象。
		payload := make(map[string]any)
		if resp.Payload != nil {
			for k, v := range resp.Payload {
				payload[k] = v
			}
		}
		if after != nil {
			func() {
				defer func() {
					if r := recover(); r != nil {
						logger.Warn(logComponent).
							Str("method", method).
							Str("req_id", reqID).
							Str("panic", fmt.Sprintf("%v", r)).
							Msg("project forward done callback failed")
					}
				}()
				after(wc, resp.OK, payload, params)
			}()
		}
		if resp.OK {
			wc.sendResponse(ws, reqID, true, payload, "", "")
			return
		}
		// 失败帧：保留 AgentServer 结构化 payload（preserve_error_payload=True）。
		errMsg := method + " failed"
		switch ev := payload["error"].(type) {
		case string:
			if ev != "" {
				errMsg = ev
			}
		case map[string]any:
			if m, ok := ev["message"].(string); ok && m != "" {
				errMsg = m
			}
		}
		code := WsErrBadRequest
		if c, ok := payload["code"].(string); ok && c != "" {
			code = c
		}
		wc.sendResponse(ws, reqID, false, payload, errMsg, code)
	}
}

// projectRemoveHandler project.remove 网关侧入口：先校验 project_id，再转发。
// Python: _project_remove 开头 project_id strip、空/默认项目拦截（:3346-3360）。
func projectRemoveHandler(wc *WebChannel, ac *routing.AgentClient) methodHandler {
	forward := projectForwardHandler(wc, ac, "project.remove", projectRemoveAfter)
	return func(ws wsSender, reqID string, params map[string]any, sessionID string) {
		projectID := projectIDParam(params)
		if projectID == "" {
			wc.sendResponse(ws, reqID, false, nil, "project_id is required", WsErrBadRequest)
			return
		}
		if projectID == "default" || projectID == "default_code" {
			wc.sendResponse(ws, reqID, false, nil, "default project cannot be removed", "FORBIDDEN")
			return
		}
		forward(ws, reqID, params, sessionID)
	}
}

// projectCreateAfter project.create 成功回调：restored==true 时广播 project.restored。
// Python: after_create —— 先 _schedule_agent_prewarm_sync("project.create")（Go 无
// prewarm 等价物，no-op，偏差登记见 spec §9）；payload.get("restored") 真值时广播。
func projectCreateAfter(wc *WebChannel, ok bool, payload map[string]any, _ map[string]any) {
	if !ok {
		return
	}
	restored, _ := payload["restored"].(bool)
	if !restored {
		return
	}
	pid, _ := payload["project_id"].(string)
	broadcastProjectEvent(wc, "project.restored", pid)
}

// projectRemoveAfter project.remove 成功回调。
// Python: _after_remove（app_web_handlers.py:3365-3398）：
//  1. git_watcher cleanup_project(project_id) 清理该项目全部 /ws/git watch；
//  2. prewarm（Go 无等价物，no-op，偏差登记见 spec §9）；
//  3. stopped_sessions 逐个 clear_session_busy，避免 restore 后
//     session.get_metadata 把已停会话报成仍在处理；
//  4. 广播 project.removed。
func projectRemoveAfter(wc *WebChannel, ok bool, payload map[string]any, params map[string]any) {
	if !ok {
		return
	}
	projectID := projectIDParam(params)
	if wc != nil && wc.gitWatcherRegistry != nil && projectID != "" {
		wc.gitWatcherRegistry.CleanupProject(projectID)
	}
	if wc != nil {
		clearBusy := func(raw any) {
			// Python: sid = str(raw_sid or ""); if sid: clear_busy(sid)
			if !gitPyTruthy(raw) {
				return
			}
			if sid := gitStr(raw); sid != "" {
				wc.clearSessionBusy(sid)
			}
		}
		switch stopped := payload["stopped_sessions"].(type) {
		case []string:
			for _, sid := range stopped {
				clearBusy(sid)
			}
		case []any:
			for _, sid := range stopped {
				clearBusy(sid)
			}
		}
	}
	broadcastProjectEvent(wc, "project.removed", projectID)
}

// projectRestoreAfter project.restore 成功回调：广播 project.restored。
// Python: _after_restore —— prewarm（no-op）后广播，project_id 取请求 params。
func projectRestoreAfter(wc *WebChannel, ok bool, _ map[string]any, params map[string]any) {
	if !ok {
		return
	}
	broadcastProjectEvent(wc, "project.restored", projectIDParam(params))
}

// broadcastProjectEvent 项目可见性变更广播（project.removed/project.restored）。
// Python: _broadcast_project_event 按 connection_user_id 过滤同属主连接；
// Go 个人版单用户语义退化为 broadcastEvent 全量连接（偏差登记见 spec §9）。
func broadcastProjectEvent(wc *WebChannel, event, projectID string) {
	if projectID == "" {
		return
	}
	wc.broadcastEvent(event, map[string]any{"project_id": projectID})
}

// projectIDParam 取请求 params["project_id"] 并去空白。
// Python: str((params or {}).get("project_id") or "").strip()。
func projectIDParam(params map[string]any) string {
	if params == nil {
		return ""
	}
	raw, _ := params["project_id"].(string)
	return strings.TrimSpace(raw)
}
