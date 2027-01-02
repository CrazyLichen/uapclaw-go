// 项目控制面写方法（project_adapter.py project 域执行平面）。
//
// 对齐 Python jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py：
// 与 control/repositories 的只读项目查询不同，create/rename/pin/remove/restore
// 归属 AgentServer 执行平面（项目数据在执行进程注入目录内）。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	swruntime "github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	controlstore "github.com/uapclaw/uapclaw-go/internal/swarm/server/control/store"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// projectStopTarget 项目移除后台停止目标（会话/渠道/代次）。
// Python: project_adapter.py _project_stop_snapshot 的 (session_id, channel_id, generation)。
type projectStopTarget struct {
	// SessionID 会话标识
	SessionID string
	// ChannelID 渠道标识（原始元数据缺失时为空串）
	ChannelID string
	// Generation 隐藏前捕获的运行时代次（快照不存在时为 nil）
	Generation *int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// projectStopMaxAttempts 项目移除后台停止会话的最大尝试次数。
	// Python: project_adapter.py _PROJECT_STOP_MAX_ATTEMPTS
	projectStopMaxAttempts = 2
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// projectStopBackoff 后台停止会话失败后的重试退避（对齐 Python 5s/30s）。
	// 测试可缩短以观察重试次数。
	projectStopBackoff = []time.Duration{5 * time.Second, 30 * time.Second}
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleProjectCreate 处理 project.create。
// Python: project_adapter.py _create_project（:95-157）。
func (s *AgentServer) handleProjectCreate(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	name := projectStringParam(params, "name")
	if name == "" {
		return projectErrorResponse(request, "name is required", "BAD_REQUEST"), nil
	}
	projectDir := projectStringParam(params, "project_dir")
	if projectDir != "" && !filepath.IsAbs(projectDir) {
		return projectErrorResponse(request, "project_dir must be an absolute path", "BAD_REQUEST"), nil
	}
	if projectDir != "" {
		info, statErr := os.Stat(projectDir)
		if statErr != nil || !info.IsDir() {
			return projectErrorResponse(request, "project directory does not exist", "PROJECT_DIR_MISSING"), nil
		}
	}
	workMode, modeError := swarmsession.ResolveRequestWorkMode(params, request.ChannelID)
	if modeError != "" {
		message := "invalid work_mode: " + pythonsem.PyRepr(params["work_mode"])
		return projectErrorResponse(request, message, modeError), nil
	}
	if projectDir == "" {
		resolved, resolveErr := swarmsession.ResolveDefaultProjectDir(name, workMode)
		if resolveErr != nil {
			var validation *swarmsession.ProjectValidationError
			if errors.As(resolveErr, &validation) {
				return projectErrorResponse(request, validation.Error(), "BAD_REQUEST"), nil
			}
			return projectErrorResponse(request, resolveErr.Error(), "INTERNAL_ERROR"), nil
		}
		projectDir = resolved
		if mkErr := os.MkdirAll(projectDir, 0o755); mkErr != nil {
			return projectErrorResponse(request,
				"failed to create project directory: "+mkErr.Error(), "INTERNAL_ERROR"), nil
		}
	}
	project, restored, createErr := swarmsession.CreateProjectChecked(name, projectDir, workMode)
	if createErr != nil {
		var dirConflict *swarmsession.ProjectDirConflict
		var nameConflict *swarmsession.ProjectNameConflict
		var validation *swarmsession.ProjectValidationError
		switch {
		case errors.As(createErr, &dirConflict):
			return projectErrorResponse(request, "project_dir already exists", "CONFLICT"), nil
		case errors.As(createErr, &nameConflict):
			return projectErrorResponse(request, "project name already exists", "CONFLICT"), nil
		case errors.As(createErr, &validation):
			return projectErrorResponse(request, validation.Error(), "BAD_REQUEST"), nil
		default:
			logger.Warn(logComponent).Err(createErr).
				Str("name", name).Str("project_dir", projectDir).
				Msg("project.create failed")
			return projectErrorResponse(request, createErr.Error(), "INTERNAL_ERROR"), nil
		}
	}
	if !restored && project.WorkMode == swarmsession.WorkModeCode {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Warn(logComponent).
						Str("project_id", project.ProjectID).
						Str("project_dir", project.ProjectDir).
						Interface("panic", r).
						Msg("git probe failed on project create")
				}
			}()
			swarmsession.GetProjectGitService().EnsureOnProjectCreate(&project)
			refreshed := swarmsession.GetProjectByID(project.ProjectID, true)
			if refreshed != nil {
				project = *refreshed
			}
		}()
	}
	info := controlstore.ProjectInfoPayload(&project)
	workModeOut := project.WorkMode
	if workModeOut == "" {
		workModeOut = swarmsession.DefaultWebWorkMode
	}
	return projectOKResponse(request, map[string]any{
		"project_id":  project.ProjectID,
		"project_dir": project.ProjectDir,
		"restored":    restored,
		"work_mode":   workModeOut,
		"git":         info["git"],
		"project":     info,
	}), nil
}

// handleProjectRename 处理 project.rename。
// Python: project_adapter.py _rename_project（:41-72）。
func (s *AgentServer) handleProjectRename(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	if projectID == "" {
		return projectErrorResponse(request, "project_id is required", "BAD_REQUEST"), nil
	}
	name := projectStringParam(params, "name")
	if name == "" {
		return projectErrorResponse(request, "name is required", "BAD_REQUEST"), nil
	}
	if swarmsession.IsDefaultProjectID(projectID) {
		return projectErrorResponse(request, "default project cannot be renamed", "FORBIDDEN"), nil
	}
	updated, err := swarmsession.RenameProject(projectID, name)
	if err != nil {
		var conflict *swarmsession.ProjectNameConflict
		if errors.As(err, &conflict) {
			return projectErrorResponse(request, "project name already exists", "CONFLICT"), nil
		}
		var validation *swarmsession.ProjectValidationError
		if errors.As(err, &validation) {
			return projectErrorResponse(request, validation.Error(), "BAD_REQUEST"), nil
		}
		return projectErrorResponse(request, err.Error(), "INTERNAL_ERROR"), nil
	}
	if updated == nil {
		return projectErrorResponse(request, "project not found", "NOT_FOUND"), nil
	}
	workMode := updated.WorkMode
	if workMode == "" {
		workMode = swarmsession.DefaultWebWorkMode
	}
	return projectOKResponse(request, map[string]any{
		"project_id": updated.ProjectID,
		"name":       updated.Name,
		"work_mode":  workMode,
	}), nil
}

// handleProjectPin 处理 project.pin。
// Python: project_adapter.py _pin_project（:75-110）。
func (s *AgentServer) handleProjectPin(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	if projectID == "" {
		return projectErrorResponse(request, "project_id is required", "BAD_REQUEST"), nil
	}
	pinned, ok := params["pinned"].(bool)
	if !ok {
		return projectErrorResponse(request, "pinned must be boolean", "BAD_REQUEST"), nil
	}
	if swarmsession.IsDefaultProjectID(projectID) {
		return projectErrorResponse(request, "default project cannot be pinned", "FORBIDDEN"), nil
	}
	project := swarmsession.GetProjectByID(projectID, true)
	if project == nil || project.Hidden {
		return projectErrorResponse(request, "project not found", "NOT_FOUND"), nil
	}
	project.Pinned = pinned
	if !pinned {
		project.PinOrder = 0
	}
	if _, err := swarmsession.SaveProject(*project); err != nil {
		return projectErrorResponse(request, err.Error(), "INTERNAL_ERROR"), nil
	}
	if err := swarmsession.ReindexProjectPinOrders(); err != nil {
		return projectErrorResponse(request, err.Error(), "INTERNAL_ERROR"), nil
	}
	updated := swarmsession.GetProjectByID(projectID, true)
	pinOrder := 0
	if updated != nil {
		pinOrder = updated.PinOrder
	}
	return projectOKResponse(request, map[string]any{
		"pinned":    pinned,
		"pin_order": pinOrder,
	}), nil
}

// handleProjectRemove 处理 project.remove。
// Python: project_adapter.py（:1362-1394 分派 + _remove_project :366-396）。
func (s *AgentServer) handleProjectRemove(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	runtime := s.agentRuntime
	// 隐藏前捕获运行中会话快照：移除响应不得等待这些会话，隐藏后的新工作也
	// 不得加入停止集合。扫描在所有会话元数据上执行，异常降级为空快照。
	var stopSnapshot []projectStopTarget
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warn(logComponent).
					Str("project_id", projectID).
					Interface("panic", r).
					Msg("project stop snapshot failed; removal proceeds")
				stopSnapshot = []projectStopTarget{}
			}
		}()
		stopSnapshot = projectStopSnapshot(projectID, runtime)
	}()
	payload, errMsg, code := removeProject(params, runtime)
	var response *schema.AgentResponse
	if errMsg != "" {
		response = projectErrorResponse(request, errMsg, code)
	} else {
		response = projectOKResponse(request, payload)
	}
	if response.OK {
		s.scheduleProjectStop(runtime, stopSnapshot, projectID)
		stopped := make([]string, 0, len(stopSnapshot))
		for _, target := range stopSnapshot {
			stopped = append(stopped, target.SessionID)
		}
		response.Payload["stopped_sessions"] = stopped
	}
	return response, nil
}

// handleProjectRestore 处理 project.restore。
// Python: project_adapter.py _restore_project（:399-432）。
func (s *AgentServer) handleProjectRestore(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	payload, errMsg, code := restoreProject(params)
	if errMsg != "" {
		return projectErrorResponse(request, errMsg, code), nil
	}
	return projectOKResponse(request, payload), nil
}

// guardProjectLifecycle 项目写方法 lifecycle 准入判定。
// Python: project_adapter.py ProjectAdapter.handle（:1296-1303）。
func guardProjectLifecycle(params map[string]any) *lifecycle.LifecycleError {
	projectID := ""
	if value := params["project_id"]; pyTruthyValue(value) {
		projectID = pyAnyString(value)
	}
	err := lifecycle.Guard("", projectID)
	if err == nil {
		return nil
	}
	var lcErr *lifecycle.LifecycleError
	if errors.As(err, &lcErr) {
		return lcErr
	}
	return &lifecycle.LifecycleError{Code: "INTERNAL_ERROR", Message: err.Error()}
}

// projectConversationState 统计项目影响的 Web 会话数并收集运行中会话。
// Python: project_adapter.py _project_conversation_state（:174-201）。
//
// count 仅 channel_id == "web" 的非 cron 会话；busy 检查所有渠道的
// runtime.IsSessionRunning（受 ignoreHeartbeats 控制）。
func projectConversationState(
	projectID string, runtime *swruntime.AgentRuntime, ignoreHeartbeats bool,
) (int, []string) {
	count := 0
	busy := make([]string, 0)
	for _, meta := range controlstore.CollectAllSessionsMetadata() {
		sessionID := projectMetaString(meta, "session_id")
		if projectMetaTruthy(meta, "cron_id") || strings.HasPrefix(sessionID, "cron_") {
			continue
		}
		if projectMetaString(meta, "project_id") != projectID {
			continue
		}
		if channelID, ok := meta["channel_id"].(string); ok && channelID == "web" {
			count++
		}
		if runtime == nil {
			continue
		}
		if sessionID == "" || !runtime.IsSessionRunning(sessionID, ignoreHeartbeats) {
			continue
		}
		busy = append(busy, sessionID)
	}
	return count, busy
}

// projectRunningSessions 项目移除时仍持有工作的会话列表。
// Python: project_adapter.py _project_running_sessions（:204-233）。
//
// 偏差：Python 还会从 admission controller 的 active_heartbeat_sessions() 补入
// 心跳会话；Go 侧心跳服务体未装配（⤴️15.20，SetHeartbeatService(nil)），
// 无 active_heartbeat_sessions 等价面，该补集为空。
func projectRunningSessions(projectID string, runtime *swruntime.AgentRuntime) []string {
	if runtime == nil || projectID == "" {
		return []string{}
	}
	_, busy := projectConversationState(projectID, runtime, false)
	return append([]string{}, busy...)
}

// projectStopSnapshot 隐藏前捕获 (session, channel, generation) 停止目标。
// Python: project_adapter.py _project_stop_snapshot（:236-260）。
func projectStopSnapshot(projectID string, runtime *swruntime.AgentRuntime) []projectStopTarget {
	if runtime == nil || projectID == "" {
		return []projectStopTarget{}
	}
	coordinator := runtime.Coordinator()
	snapshot := make([]projectStopTarget, 0)
	for _, sessionID := range projectRunningSessions(projectID, runtime) {
		meta := map[string]any{}
		if raw, err := lifecycle.RawMetadata(sessionID); err == nil && raw != nil {
			meta = raw
		}
		channelID := ""
		if value, ok := meta["channel_id"]; ok && pyTruthyValue(value) {
			channelID = pyAnyString(value)
		}
		var generation *int
		if coordinator != nil {
			if sessionSnapshot := coordinator.SnapshotSession(sessionID); sessionSnapshot != nil {
				gen := sessionSnapshot.Generation
				generation = &gen
			}
		}
		snapshot = append(snapshot, projectStopTarget{
			SessionID:  sessionID,
			ChannelID:  channelID,
			Generation: generation,
		})
	}
	return snapshot
}

// scheduleProjectStop 在响应返回后后台停止被移除项目的运行中会话。
// Python: project_adapter.py _schedule_project_stop（:271-286）。
func (s *AgentServer) scheduleProjectStop(
	runtime *swruntime.AgentRuntime, snapshot []projectStopTarget, projectID string,
) {
	if runtime == nil || projectID == "" {
		return
	}
	s.projectStopWG.Add(1)
	go func() {
		defer s.projectStopWG.Done()
		s.stopProjectSessions(runtime, snapshot, projectID)
	}()
}

// stopProjectSessions 以固定的小重试预算后台停止被移除项目的会话。
// Python: project_adapter.py _stop_project_sessions（:289-363）。
func (s *AgentServer) stopProjectSessions(
	runtime *swruntime.AgentRuntime, snapshot []projectStopTarget, projectID string,
) {
	// 尽力补抓一次快照：隐藏后才被准入的轮次否则永不被停。已存在的条目保留
	// 隐藏前捕获的代次，项目恢复后重开的会话不会被过期移除意图误停。
	order := make([]string, 0, len(snapshot))
	merged := make(map[string]projectStopTarget, len(snapshot))
	for _, target := range snapshot {
		if _, exists := merged[target.SessionID]; !exists {
			order = append(order, target.SessionID)
		}
		merged[target.SessionID] = target
	}
	project := swarmsession.GetProjectByID(projectID, true)
	if project == nil || project.Hidden {
		refreshed := projectStopSnapshot(projectID, runtime)
		for _, target := range refreshed {
			if _, exists := merged[target.SessionID]; !exists {
				order = append(order, target.SessionID)
				merged[target.SessionID] = target
			}
		}
	} else {
		logger.Debug(logComponent).
			Str("project_id", projectID).
			Msg("project restored before cleanup; not expanding stop set")
	}

	semaphore := make(chan struct{}, 4)
	var waitGroup sync.WaitGroup
	for _, sessionID := range order {
		target := merged[sessionID]
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			s.stopOneProjectSession(runtime, target)
		}()
	}
	waitGroup.Wait()
}

// stopOneProjectSession 停止单个会话，失败最多重试 projectStopMaxAttempts 次。
// Python: project_adapter.py _stop_project_sessions 内的 _one（:332-359）。
func (s *AgentServer) stopOneProjectSession(runtime *swruntime.AgentRuntime, target projectStopTarget) {
	for attempt := 1; attempt <= projectStopMaxAttempts; attempt++ {
		if err := s.stopSessionForProjectRemoval(runtime, target); err == nil {
			return
		} else if attempt >= projectStopMaxAttempts {
			logger.Warn(logComponent).
				Err(err).
				Str("session_id", target.SessionID).
				Int("attempts", attempt).
				Msg("giving up on session stop after project removal")
			return
		}
		index := attempt - 1
		if index >= len(projectStopBackoff) {
			index = len(projectStopBackoff) - 1
		}
		if index >= 0 {
			time.Sleep(projectStopBackoff[index])
		}
	}
}

// stopSessionForProjectRemoval 停止移除项目下的单个会话（按隐藏前代次绑定）。
// Python: runtime/service.py stop_session_for_lifecycle → stop_session_for_archive。
//
// 偏差：Go 心跳服务体未装配（⤴️15.20），跳过 stop_heartbeat_runs；
// 实际停止走既有 quiesceSessionForDelete（等价 stop_session_for_archive 主体）。
func (s *AgentServer) stopSessionForProjectRemoval(
	runtime *swruntime.AgentRuntime, target projectStopTarget,
) error {
	if target.Generation != nil && runtime != nil {
		coordinator := runtime.Coordinator()
		if coordinator != nil {
			snapshot := coordinator.SnapshotSession(target.SessionID)
			if snapshot == nil || snapshot.Generation != *target.Generation {
				return nil
			}
		}
	}
	return s.quiesceSessionForDelete(context.Background(), target.ChannelID, target.SessionID)
}

// removeProject 隐藏项目并报告随之移除的活动会话数。
// Python: project_adapter.py _remove_project（:366-396）。
func removeProject(
	params map[string]any, runtime *swruntime.AgentRuntime,
) (map[string]any, string, string) {
	projectID := projectStringParam(params, "project_id")
	if projectID == "" {
		return nil, "project_id is required", "BAD_REQUEST"
	}
	if swarmsession.IsDefaultProjectID(projectID) {
		return nil, "default project cannot be removed", "FORBIDDEN"
	}
	project := swarmsession.GetProjectByID(projectID, true)
	if project == nil {
		return nil, "project not found", "NOT_FOUND"
	}
	if project.Hidden {
		return map[string]any{"project_id": projectID, "hidden": true, "affected_sessions": 0}, "", ""
	}
	affected, _ := projectConversationState(projectID, runtime, false)
	hidden, err := swarmsession.HideProject(projectID)
	if err != nil {
		return nil, err.Error(), "INTERNAL_ERROR"
	}
	if hidden == nil {
		return map[string]any{"project_id": projectID, "hidden": true, "affected_sessions": 0}, "", ""
	}
	if reindexErr := swarmsession.ReindexProjectPinOrders(); reindexErr != nil {
		return nil, reindexErr.Error(), "INTERNAL_ERROR"
	}
	return map[string]any{
		"project_id":        projectID,
		"hidden":            true,
		"affected_sessions": affected,
	}, "", ""
}

// restoreProject 恢复已隐藏项目并报告随之回归的会话数。
// Python: project_adapter.py _restore_project（:399-432）。
func restoreProject(params map[string]any) (map[string]any, string, string) {
	projectID := projectStringParam(params, "project_id")
	if projectID == "" {
		return nil, "project_id is required", "BAD_REQUEST"
	}
	if swarmsession.IsDefaultProjectID(projectID) {
		return nil, "default project cannot be restored", "FORBIDDEN"
	}
	project := swarmsession.GetProjectByID(projectID, true)
	if project == nil {
		return nil, "project not found", "NOT_FOUND"
	}
	if !project.Hidden {
		return nil, "project is not hidden", "CONFLICT"
	}
	affected, _ := projectConversationState(projectID, nil, false)
	restored, err := swarmsession.RestoreProject(projectID)
	if err != nil {
		var conflict *swarmsession.ProjectNameConflict
		if errors.As(err, &conflict) {
			return nil, "a project with this name exists; rename it before restoring", "PROJECT_NAME_CONFLICT"
		}
		return nil, err.Error(), "INTERNAL_ERROR"
	}
	if restored == nil {
		return nil, "project is not hidden", "CONFLICT"
	}
	workMode := restored.WorkMode
	if workMode == "" {
		workMode = swarmsession.DefaultWebWorkMode
	}
	return map[string]any{
		"project_id":        restored.ProjectID,
		"restored":          true,
		"work_mode":         workMode,
		"affected_sessions": affected,
	}, "", ""
}

// projectMetaString 读取会话元数据字符串字段（对齐 Python str(meta.get(k) or "")）。
func projectMetaString(meta map[string]any, key string) string {
	value := meta[key]
	if !pyTruthyValue(value) {
		return ""
	}
	return pyAnyString(value)
}

// projectMetaTruthy 会话元数据字段在 Python 真值语义下是否为真。
func projectMetaTruthy(meta map[string]any, key string) bool {
	return pyTruthyValue(meta[key])
}

// projectOKResponse 构造 project 域成功响应（对齐 Python _ok_response）。
func projectOKResponse(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithResponseMetadata(request.Metadata),
		schema.WithPayload(payload),
	)
}

// projectErrorResponse 构造 project 域失败响应（对齐 Python build_error_response：
// payload 仅 {error, code}）。
func projectErrorResponse(request *schema.AgentRequest, message, code string) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false),
		schema.WithResponseMetadata(request.Metadata),
		schema.WithPayload(map[string]any{"error": message, "code": code}),
	)
}

// projectParams 解析请求 params；非对象/缺省回空表（对齐 Python _request_params）。
func projectParams(request *schema.AgentRequest) map[string]any {
	params := map[string]any{}
	if len(request.Params) == 0 {
		return params
	}
	_ = json.Unmarshal(request.Params, &params)
	if params == nil {
		params = map[string]any{}
	}
	return params
}

// projectStringParam 读取字符串参数并 trim（对齐 Python str(params.get(k) or "").strip()）。
// Python 的 `or ""` 按真值判断：nil/false/0/空串/空容器均视为空。
func projectStringParam(params map[string]any, key string) string {
	v := params[key]
	if !pyTruthyValue(v) {
		return ""
	}
	return strings.TrimSpace(pyAnyString(v))
}

// pyTruthyValue 判断值在 Python 真值语义下是否为真。
func pyTruthyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

// pyAnyString 非字符串值转字符串（对齐 Python str(value)）。
func pyAnyString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		b, err := json.Marshal(t)
		if err == nil {
			return string(b)
		}
		return ""
	}
}
