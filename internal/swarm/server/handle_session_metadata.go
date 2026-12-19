// Package server session.get_metadata handler。
// Python: control/repositories/session_repository.py handle_get_metadata（:113-133）
// 经 gateway_adapter/session_adapter.py SessionAdapter 分发（:115/:142）；
// gateway WS 侧为薄代理（app_web_handlers.py:5690）。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// handleSessionGetMetadata 处理 session.get_metadata：返回单会话元数据
// （mode/model/project_dir/last_user_message_at 等），运行态快照由 AgentServer
// 权威提供，避免 Gateway 重启后空 busy 缓存覆盖执行中状态。
// Python: session_repository.py handle_get_metadata——cache_bust=True 直读盘；
// GET_METADATA 非会话域控制面 method（:215 分派 + guard 会话存活校验）。
func (s *AgentServer) handleSessionGetMetadata(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	var params struct {
		SessionID       string `json:"session_id"`
		EnableWriteback *bool  `json:"enable_writeback"`
	}
	if request.Params != nil {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			logger.Warn(logComponent).Err(err).Str("request_id", request.RequestID).
				Msg("session.get_metadata failed to parse params")
		}
	}
	sid := strings.TrimSpace(params.SessionID)
	if sid == "" && request.SessionID != nil {
		sid = strings.TrimSpace(*request.SessionID)
	}
	if sid == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	// Python: guard(str(params.get("session_id") or request.session_id))——
	// 归档/删除中的会话拒绝读取（LifecycleError → code 透传）。
	if err := lifecycle.Guard(sid, ""); err != nil {
		if lcErr := lifecycle.AsLifecycleError(err); lcErr != nil {
			return &schema.AgentResponse{
				RequestID: request.RequestID,
				ChannelID: request.ChannelID,
				OK:        false,
				Payload:   map[string]any{"code": lcErr.Code, "error": lcErr.Message},
			}, nil
		}
		return nil, err
	}
	// Python: get_session_metadata(sid, cache_bust=True, enable_writeback=...)——
	// 读时绕缓存直读盘（Gateway 远端读的只读语义靠 enable_writeback 声明）。
	meta := session.ReadSessionMetadata(session.GetSessionsDir(), sid)
	if len(meta) == 0 {
		return &schema.AgentResponse{
			RequestID: request.RequestID,
			ChannelID: request.ChannelID,
			OK:        false,
			Payload:   map[string]any{"error": "session not found", "code": "NOT_FOUND"},
		}, nil
	}
	// Python agent_ws_server.py:2589-2604：web 渠道附加邮箱队列状态
	//（queued_session_messages / can_continue_queued_session_messages）。
	if request.ChannelID == "web" && s.sessionMessageService != nil {
		var userID string
		if request.UserID != nil {
			userID = *request.UserID
		}
		queueState, err := s.sessionMessageService.QueueStateForTarget(
			ctx, sid, strings.TrimSpace(userID))
		if err != nil {
			logger.Warn(logComponent).Err(err).Str("session_id", sid).
				Msg("session.get_metadata queue state read failed")
		} else if _, hasMessages := meta["queued_session_messages"]; !hasMessages {
			meta["queued_session_messages"] = queueState["messages"]
			meta["can_continue_queued_session_messages"] = queueState["can_continue_queued"]
		}
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithPayload(meta),
	), nil
}
