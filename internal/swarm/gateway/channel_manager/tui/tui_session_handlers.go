package tui

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// tuiErrBadRequest 参数错误码
	tuiErrBadRequest = "BAD_REQUEST"
	// tuiErrServiceUnavailable AgentServer 不可达/转发异常错误码
	tuiErrServiceUnavailable = "SERVICE_UNAVAILABLE"
	// tuiErrAgentServerTimeout AgentServer unary 请求超时错误码
	tuiErrAgentServerTimeout = "AGENT_SERVER_TIMEOUT"
	// tuiUnaryRequestTimeout TUI unary 转发默认超时秒数（对齐 Python
	// agent_request_timeout.py 默认 25s；环境变量覆盖能力待按需补齐）
	tuiUnaryRequestTimeout = 25 * time.Second
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// sessionRebindProjectHandler TUI /workspace set 切换目录时重绑当前会话所属项目。
// Python: tui_connect.py:688-764 _session_rebind_project。
// 会话运行态与 metadata 写入权由 AgentServer 持有，始终经 E2A 转发到
// AgentServer 的 session.rebind_project handler。
func sessionRebindProjectHandler(send ResponseSender, ac *routing.AgentClient) routing.LocalHandlerFunc {
	return func(ws *websocket.Conn, reqID string, params map[string]any, sessionID string) error {
		if params == nil {
			send.SendResFrame(ws, reqID, false, nil, "params must be object", tuiErrBadRequest)
			return nil
		}
		// Python: target = str(params.get("session_id") or session_id or "").strip()
		rawTarget := any(sessionID)
		if v, ok := params["session_id"]; ok && tuiTruthy(v) {
			rawTarget = v
		}
		target := strings.TrimSpace(utils.PyStr(rawTarget))
		if target == "" {
			send.SendResFrame(ws, reqID, false, nil, "session_id is required", tuiErrBadRequest)
			return nil
		}
		// Python: candidate_dir = str(params.get("project_dir") or "").strip()
		candidateRaw := ""
		if v, ok := params["project_dir"]; ok && tuiTruthy(v) {
			candidateRaw = utils.PyStr(v)
		}
		candidateDir := strings.TrimSpace(candidateRaw)
		if candidateDir == "" {
			send.SendResFrame(ws, reqID, false, nil, "project_dir is required", tuiErrBadRequest)
			return nil
		}

		// forward_params = {"session_id": target, "project_dir": candidate_dir, **其余透传}
		forwardParams := make(map[string]any, len(params)+2)
		forwardParams["session_id"] = target
		forwardParams["project_dir"] = candidateDir
		for k, v := range params {
			if k == "session_id" || k == "project_dir" {
				continue
			}
			forwardParams[k] = v
		}

		if ac == nil || !ac.ServerReady() {
			send.SendResFrame(ws, reqID, false, nil, "AgentServer is unavailable", tuiErrServiceUnavailable)
			return nil
		}
		env := e2a.E2AFromAgentFields(reqID,
			e2a.WithFieldChannelID("tui"),
			e2a.WithFieldSessionID(target),
			e2a.WithFieldReqMethod("session.rebind_project"),
			e2a.WithFieldParams(forwardParams),
		)
		fwdCtx, cancel := context.WithTimeout(context.Background(), tuiUnaryRequestTimeout)
		resp, err := ac.SendRequest(fwdCtx, env)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = errors.New("AgentServer request timed out")
			}
			logger.Warn(logComponent).
				Err(err).
				Str("method", "session.rebind_project").
				Str("request_id", reqID).
				Msg("[tui] session.rebind_project forward to agent failed")
			send.SendResFrame(ws, reqID, false, nil, err.Error(), tuiErrServiceUnavailable)
			return nil
		}

		pl := map[string]any{}
		if resp != nil && resp.Payload != nil {
			pl = resp.Payload
		}
		if resp != nil && resp.OK {
			send.SendResFrame(ws, reqID, true, pl, "", "")
			return nil
		}
		// Python: err = pl.get("error", "session.rebind_project failed")
		errMsg := "session.rebind_project failed"
		if v, ok := pl["error"]; ok {
			errMsg = utils.PyStr(v)
		}
		// Python: code = pl.get("code") or None; 空白字符串视为 None
		code := ""
		if v, ok := pl["code"]; ok && tuiTruthy(v) {
			code = utils.PyStr(v)
			if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
				code = ""
			}
		}
		send.SendResFrame(ws, reqID, false, nil, errMsg, code)
		return nil
	}
}

// sessionProxyHandler 会话只读/轻量方法的薄代理 handler（session.color_set / session.preview）。
// Python: tui_connect.py:1193-1235 _session_color_set / _session_preview
// → gateway/routing/e2a_proxy.py:99-236 proxy_unary_request（default_error_code=BAD_REQUEST）。
func sessionProxyHandler(send ResponseSender, ac *routing.AgentClient, method string) routing.LocalHandlerFunc {
	return func(ws *websocket.Conn, reqID string, params map[string]any, sessionID string) error {
		if params == nil {
			params = map[string]any{}
		}
		if ac == nil || !ac.ServerReady() {
			send.SendResFrame(ws, reqID, false, nil, "AgentServer is unavailable", tuiErrServiceUnavailable)
			return nil
		}
		env := e2a.E2AFromAgentFields(reqID,
			e2a.WithFieldChannelID("tui"),
			e2a.WithFieldSessionID(sessionID),
			e2a.WithFieldReqMethod(method),
			e2a.WithFieldParams(params),
		)
		fwdCtx, cancel := context.WithTimeout(context.Background(), tuiUnaryRequestTimeout)
		resp, err := ac.SendRequest(fwdCtx, env)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				logger.Warn(logComponent).
					Err(err).
					Str("method", method).
					Str("request_id", reqID).
					Msg("[tui] AgentServer unary request timed out")
				send.SendResFrame(ws, reqID, false, nil,
					"AgentServer request timed out", tuiErrAgentServerTimeout)
				return nil
			}
			logger.Warn(logComponent).
				Err(err).
				Str("method", method).
				Str("request_id", reqID).
				Msg("[tui] proxy forward failed")
			send.SendResFrame(ws, reqID, false, nil, err.Error(), tuiErrServiceUnavailable)
			return nil
		}

		payload := map[string]any{}
		if resp != nil && resp.Payload != nil {
			payload = resp.Payload
		}
		if resp != nil && resp.OK {
			send.SendResFrame(ws, reqID, true, payload, "", "")
			return nil
		}
		// Python: error=None if ok else str(payload.get("error") or f"{req_method.value} failed")
		errMsg := method + " failed"
		if v, ok := payload["error"]; ok && tuiTruthy(v) {
			errMsg = utils.PyStr(v)
		}
		// Python: code=None if ok else str(payload.get("code") or default_error_code)
		code := tuiErrBadRequest
		if v, ok := payload["code"]; ok && tuiTruthy(v) {
			code = utils.PyStr(v)
		}
		send.SendResFrame(ws, reqID, false, nil, errMsg, code)
		return nil
	}
}

// tuiTruthy Python 真值语义判定（用于复刻 `value or default` 分支）。
func tuiTruthy(value any) bool {
	if value == nil {
		return false
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool()
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	}
	return true
}
