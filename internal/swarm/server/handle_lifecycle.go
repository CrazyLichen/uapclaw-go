// Package server lifecycle 请求分发。
// Python: agent_ws_server.py _handle_lifecycle_request（:6104-6251）——
// dispatch_parsed_request 主链最前（:2856）独占消费 lifecycle method 集合，
// 不落入后续 adapter/旧路径。
package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 常量 ────────────────────────────

// stringError 简单 error 包装。
type stringError struct{ msg string }

// Error 返回错误消息。
func (e *stringError) Error() string { return e.msg }

// ──────────────────────────── 全局变量 ────────────────────────────
// lifecycleMethods lifecycle 分发独占的 method 集合。
// Python: agent_ws_server.py:6110-6116——比 Gateway 注册面多
// cron.sessions.delete 与 project.lifecycle（watch 数据源）。
var lifecycleMethods = map[string]bool{
	"session.archive":                  true,
	"session.unarchive":                true,
	"session.archived.list":            true,
	"session.delete":                   true,
	"project.sessions.archive":         true,
	"project.sessions.delete_archived": true,
	"cron.sessions.delete":             true,
	"project.lifecycle":                true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// HandleLifecycleRequest lifecycle method 独占分发；consumed=false 表示
// method 不在集合内（调用方继续走既有分发链）。响应由调用方写回。
// Python: _handle_lifecycle_request（:6104-6251）。
func (s *AgentServer) HandleLifecycleRequest(request *schema.AgentRequest) (*schema.AgentResponse, bool) {
	method := string(request.ReqMethod)
	if !lifecycleMethods[method] {
		return nil, false
	}
	// Python: service = getattr(self, "_archive_service", None) 懒建兜底（:6119-6121）。
	if s.archiveService == nil {
		s.archiveService = s.AssembleArchiveService()
	}
	var params map[string]any
	if request.Params != nil {
		_ = json.Unmarshal(request.Params, &params)
	}
	if params == nil {
		params = map[string]any{}
	}
	ok := true
	var payload map[string]any
	var okOverride = true
	var lcErr *lifecycle.LifecycleError
	var genericErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				genericErr = assertError(r)
			}
		}()
		payload, ok, lcErr, genericErr = s.lifecyclePayload(method, params, request.ChannelID)
	}()
	if lcErr != nil {
		ok, payload = false, lifecycleErrorPayload(lcErr)
	} else if genericErr != nil {
		logger.Error(logComponent).Err(genericErr).Str("method", method).
			Msg("lifecycle operation failed")
		ok, payload = false, map[string]any{"code": "INTERNAL_ERROR", "error": genericErr.Error()}
	}
	if !okOverride {
		ok = false
	}
	resp := schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(ok),
		schema.WithPayload(payload),
	)
	return resp, true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// lifecyclePayload method → payload 的分派主体（Python :6126-6235 逐分支）。
func (s *AgentServer) lifecyclePayload(
	method string, params map[string]any, channelID string,
) (payload map[string]any, okOverride bool, lcErr *lifecycle.LifecycleError, err error) {
	okOverride = true
	switch {
	case method == "session.archived.list":
		payload, err := s.archiveService.ListSessions(params)
		return payload, okOverride, nil, err

	case method == "cron.sessions.delete":
		payload, err := s.archiveService.DeleteCronSessions(
			s.lifecycleContext(), lifecycleStringOf(params, "cron_id"), lifecycleFirstNonEmpty(channelID))
		if err != nil {
			return nil, okOverride, lifecycle.AsLifecycleError(err), err
		}
		return payload, okOverride, nil, nil

	case strings.HasPrefix(method, "project.sessions."):
		// Python: method.rsplit(".", 1)[1] → archive / delete_archived
		parts := strings.Split(method, ".")
		action := parts[len(parts)-1]
		payload, err := s.archiveService.ProjectBatch(
			s.lifecycleContext(), lifecycleStringOf(params, "project_id"), action, lifecycleFirstNonEmpty(channelID))
		if err != nil {
			return nil, okOverride, lifecycle.AsLifecycleError(err), err
		}
		return payload, okOverride, nil, nil

	case method == "project.lifecycle" && lifecycleBoolOf(params, "events"):
		events, err := lifecycle.EventSnapshots()
		if err != nil {
			return nil, okOverride, nil, err
		}
		return map[string]any{"events": events}, okOverride, nil, nil

	case method == "project.lifecycle" && lifecycleBoolOf(params, "inventory"):
		return s.projectLifecycleInventory()

	case method == "project.lifecycle":
		return s.projectLifecycleSnapshot(params)

	case strings.HasPrefix(method, "session."):
		return s.lifecycleSessionBatch(method, params, channelID)
	}
	// lifecycleMethods 已穷尽分支；新增方法必须在此拿到显式分支。
	return nil, okOverride, &lifecycle.LifecycleError{Code: "BAD_REQUEST", Message: "unknown lifecycle method"}, nil
}

// lifecycleSessionBatch session.* 逐条受理（Python :6197-6234）。
func (s *AgentServer) lifecycleSessionBatch(
	method string, params map[string]any, channelID string,
) (payload map[string]any, okOverride bool, lcErr *lifecycle.LifecycleError, err error) {
	okOverride = true
	ids, err := lifecycle.ParseIDs(params, method == "session.delete")
	if err != nil {
		return nil, okOverride, lifecycle.AsLifecycleError(err), err
	}
	action := strings.Split(method, ".")[1]
	results := make([]map[string]any, 0, len(ids))
	for _, sid := range ids {
		result, err := s.archiveService.Session(
			s.lifecycleContext(), sid, action, lifecycleFirstNonEmpty(channelID), "")
		if err != nil {
			if lcErr := lifecycle.AsLifecycleError(err); lcErr != nil {
				item := map[string]any{
					"session_id": sid, "ok": false,
					"code": lcErr.Code, "error": lcErr.Message,
				}
				for k, v := range lcErr.Details {
					item[k] = v
				}
				results = append(results, item)
				continue
			}
			return nil, okOverride, nil, err
		}
		results = append(results, result)
	}
	if method == "session.delete" {
		if _, hasBatch := params["session_ids"]; !hasBatch {
			// Python :6209-6231 单条特形：ok 决定 payload 形状；
			// project_id 超出单条字段表，但 Gateway 需要
			// 它发出符合 §5.10.11 契约的 session.deleted 事件。
			first := results[0]
			if ok, _ := first["ok"].(bool); ok {
				payload := map[string]any{
					"session_id": ids[0],
					"project_id": lifecycleStringOf(first, "project_id"),
				}
				for _, key := range []string{"accepted", "finalizing", "stop_pending"} {
					if v, exists := first[key]; exists {
						payload[key] = v
					}
				}
				return payload, okOverride, nil, nil
			}
			// Python: ok = results[0]["ok"]——单条失败把 ok 传播到响应。
			okOverride = false
			payload := map[string]any{}
			for key, value := range first {
				if key != "session_id" && key != "ok" {
					payload[key] = value
				}
			}
			return payload, okOverride, nil, nil
		}
	}
	succeeded := 0
	for _, item := range results {
		if ok, _ := item["ok"].(bool); ok {
			succeeded++
		}
	}
	return map[string]any{
		"succeeded_count": succeeded,
		"failed_count":    len(results) - succeeded,
		"results":         results,
	}, okOverride, nil, nil
}

// projectLifecycleInventory project.lifecycle inventory 分支（Python :6139-6152）。
// 先列全部项目（含隐藏）生成 {project_id, operation}，再补 lifecycle/resources
// 中未知且未 completed 的项目操作。
func (s *AgentServer) projectLifecycleInventory() (map[string]any, bool, *lifecycle.LifecycleError, error) {
	projects := make([]map[string]any, 0)
	known := make(map[string]bool)
	for _, project := range swarmsession.ListProjects(true, true) {
		var operation any
		if op, ok := lifecycle.State("project", project.ProjectID)["operation"].(map[string]any); ok {
			operation = op
		}
		projects = append(projects, map[string]any{
			"project_id": project.ProjectID,
			"operation":  operation,
		})
		known[project.ProjectID] = true
	}
	directory := filepath.Join(lifecycle.GetAgentRootDir(), "lifecycle", "resources")
	paths, _ := filepath.Glob(filepath.Join(directory, "project_*.json"))
	for _, path := range paths {
		value, err := lifecycle.ReadJSON(path)
		if err != nil {
			return nil, true, lifecycle.AsLifecycleError(err), err
		}
		operation, _ := value["operation"].(map[string]any)
		if operation == nil {
			continue
		}
		projectID, _ := operation["resource_id"].(string)
		if projectID == "" || known[projectID] {
			continue
		}
		if status, _ := operation["status"].(string); status == lifecycle.OperationStatusCompleted {
			continue
		}
		projects = append(projects, map[string]any{"project_id": projectID, "operation": operation})
	}
	return map[string]any{"projects": projects}, true, nil, nil
}

// projectLifecycleSnapshot project.lifecycle 默认分支（Python :6153-6196）。
// exists/hidden 读真实项目清单；running_sessions 兼容旧 Gateway 预检。
func (s *AgentServer) projectLifecycleSnapshot(params map[string]any) (map[string]any, bool, *lifecycle.LifecycleError, error) {
	projectID, err := lifecycle.ValidateID(lifecycleStringOf(params, "project_id"))
	if err != nil {
		return nil, true, lifecycle.AsLifecycleError(err), err
	}
	value := lifecycle.State("project", projectID)
	project := swarmsession.GetProjectByID(projectID, true)
	payload := lifecycle.Projection("project", projectID, "", value, nil, nil)
	payload["exists"] = project != nil
	payload["hidden"] = project != nil && project.Hidden
	var operation any
	if op, ok := value["operation"].(map[string]any); ok {
		operation = op
	}
	payload["operation"] = operation
	if lifecycleBoolOf(params, "running_sessions") {
		if project == nil || project.Hidden {
			payload["has_running_sessions"] = false
		} else {
			_, busy := projectConversationState(projectID, s.agentRuntime, true)
			payload["has_running_sessions"] = len(busy) > 0
		}
	}
	return payload, true, nil, nil
}

// lifecycleContext 归档服务调用的上下文。
// Python 侧为 asyncio 原生取消传播；生命周期操作不随单个 WS 请求取消
// （受理后的 finalizer 独立于调用方），统一 Background。
func (s *AgentServer) lifecycleContext() context.Context {
	return context.Background()
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// lifecycleErrorPayload LifecycleError → {code, error, **details}（Python :6237-6239）。
func lifecycleErrorPayload(exc *lifecycle.LifecycleError) map[string]any {
	payload := map[string]any{"code": exc.Code, "error": exc.Message}
	for k, v := range exc.Details {
		payload[k] = v
	}
	return payload
}

// assertError 把 panic recover 值转为 error（对齐 Python except Exception 兜底）。
func assertError(r any) error {
	if err, ok := r.(error); ok {
		return err
	}
	return &stringError{msg: lifecycleToString(r)}
}

// stringOf / boolOf / firstNonEmptyStr / toString 参数读取小件。
func lifecycleStringOf(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// lifecycleBoolOf 取 map 中布尔字段（缺失返回 false）。
func lifecycleBoolOf(m map[string]any, key string) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}

// lifecycleFirstNonEmpty 返回首个非空白字符串。
func lifecycleFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// lifecycleToString 将值转为字符串（非字符串返回空串）。
func lifecycleToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
