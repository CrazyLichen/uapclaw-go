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

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	controlstore "github.com/uapclaw/uapclaw-go/internal/swarm/server/control/store"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleProjectCreate 处理 project.create。
// Python: project_adapter.py _create_project（:95-157）。
func (s *AgentServer) handleProjectCreate(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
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
// Python: project_adapter.py（:1362-1394 分派 + _remove_project）。
func (s *AgentServer) handleProjectRemove(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	_ = projectParams(request)
	return projectErrorResponse(request, errMsgNotImplemented, errCodeNotImplemented), nil
}

// handleProjectRestore 处理 project.restore。
// Python: project_adapter.py _restore_project（:399-432）。
func (s *AgentServer) handleProjectRestore(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	_ = projectParams(request)
	return projectErrorResponse(request, errMsgNotImplemented, errCodeNotImplemented), nil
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
