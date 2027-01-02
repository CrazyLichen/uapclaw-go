package server

import (
	"context"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// handleSessionRebindProject 处理 session.rebind_project：TUI /workspace set
// 切换工作目录时重绑当前会话。
// AgentServer 拥有会话运行态与 metadata 写入权，因此重绑必须在 AgentServer
// 完成：分离部署 / user_id 隔离目录时，Gateway 本地写不会落到 AgentServer
// 所在的会话目录。本 handler 复用 FindOrCreateCodeProjectForTuiParams 解析/创建
// 新目录对应的 code 项目，再 RebindSessionProject 强制更新 metadata（含
// channel_metadata.project_dir/cwd，保证 /resume current-dir 过滤正确归位）。
// Python: agent_ws_server.py:5199-5334 _handle_session_rebind_project。
func (s *AgentServer) handleSessionRebindProject(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	sid := ""
	if request.SessionID != nil {
		sid = strings.TrimSpace(*request.SessionID)
	}
	params := parseSessionParams(request)
	candidateDir := strings.TrimSpace(forkParamString(params["project_dir"]))
	if candidateDir == "" {
		candidateDir = strings.TrimSpace(forkParamString(params["cwd"]))
	}
	if sid == "" {
		return sessionRebindResponse(request, "BAD_REQUEST", "session_id is required", nil), nil
	}
	if candidateDir == "" {
		return sessionRebindResponse(request, "BAD_REQUEST", "project_dir is required", nil), nil
	}
	if len(swarmsession.GetSessionMetadata(sid)) == 0 {
		return sessionRebindResponse(request, "NOT_FOUND", "session not found", nil), nil
	}

	project, err := swarmsession.FindOrCreateCodeProjectForTuiParams(
		map[string]any{"project_dir": candidateDir})
	if err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("session_id", sid).
			Msg("[AgentServer] session.rebind_project resolve project failed")
		return sessionRebindResponse(request, "PROJECT_RESOLVE_FAILED", err.Error(), nil), nil
	}
	if project == nil {
		return sessionRebindResponse(request, "BAD_REQUEST",
			"project_dir must be a non-empty absolute path", nil), nil
	}

	// Python: get_session_metadata(sid, cache_bust=True, enable_writeback=False)
	// 读旧 project_id（直读盘，用于 recommendation hook 比较项目变化）
	previousProjectID := ""
	if prev := swarmsession.ReadSessionMetadata(swarmsession.GetSessionsDir(), sid); len(prev) > 0 {
		previousProjectID = forkParamString(prev["project_id"])
	}
	updated := swarmsession.RebindSessionProject(
		sid, project.ProjectID, project.ProjectDir, project.WorkMode)
	if !updated {
		return sessionRebindResponse(request, "NOT_FOUND", "session not found", nil), nil
	}

	// Python: recommendation_host 的 session_left_project 钩子（old project != new
	// project 且 previous_project_id 非空时调用）。Go 侧尚无 active recommendation
	// host 对应物（grep session_left_project 0 命中），此处跳过；接入后需在此补调。
	_ = previousProjectID

	return sessionRebindResponse(request, "", "", map[string]any{
		"session_id":   sid,
		"project_id":   project.ProjectID,
		"project_dir":  project.ProjectDir,
		"project_name": project.Name,
		"work_mode":    project.WorkMode,
	}), nil
}

// sessionRebindResponse 构造 session.rebind_project 响应。
// code 为空表示成功（ok=true）；否则 ok=false 且 payload 带 error/code。
func sessionRebindResponse(
	request *schema.AgentRequest,
	code, message string,
	payload map[string]any,
) *schema.AgentResponse {
	if code != "" {
		payload = map[string]any{"error": message, "code": code}
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(code == ""),
		schema.WithResponseMetadata(request.Metadata),
		schema.WithPayload(payload),
	)
}
