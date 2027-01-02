package server

import (
	"context"
	"errors"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleSessionMessageContinueQueued 处理 session.message.continue_queued 请求。
// 目标用户显式动作后恢复持久排队消息。
// Python: agent_ws_server.py _handle_session_message_continue_queued（:5400-5429）
// 与 server/handlers/session.py handle_session_message_continue_queued（:704-729）。
func (s *AgentServer) handleSessionMessageContinueQueued(
	ctx context.Context, request *schema.AgentRequest,
) (*schema.AgentResponse, error) {
	params := parseSessionParams(request)
	sessionID := strings.TrimSpace(forkParamString(params["session_id"]))
	if sessionID == "" && request.SessionID != nil {
		sessionID = strings.TrimSpace(*request.SessionID)
	}
	service := s.sessionMessageService
	var payload map[string]any
	ok := false
	var msgErr *SessionMessagingError
	switch {
	case sessionID == "":
		msgErr = &SessionMessagingError{Code: "INVALID_ARGUMENT", Msg: "session_id is required"}
	case service == nil:
		msgErr = &SessionMessagingError{
			Code: "HOST_CAPABILITY_UNAVAILABLE",
			Msg:  "Session messaging is unavailable",
		}
	default:
		result, err := service.ContinueQueuedForTarget(ctx, sessionID, requestUserID(request))
		if err == nil {
			payload = result
			ok = true
			break
		}
		if !errors.As(err, &msgErr) {
			return nil, err
		}
	}
	if msgErr != nil {
		logger.Warn(logComponent).
			Str("code", msgErr.Code).
			Str("session_id", sessionID).
			Msg("session.message.continue_queued rejected")
		payload = map[string]any{"code": msgErr.Code, "error": msgErr.Error()}
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(ok),
		schema.WithPayload(payload),
	), nil
}
