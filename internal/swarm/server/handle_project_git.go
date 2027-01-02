// 项目 Git RPC 执行平面（project_adapter.py git 域）。
//
// 对齐 Python jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py：
// 项目 Git 操作解析参数、校验并委托 runtime/session.ProjectGitService，
// 响应统一采用 dual_replace 语义（结构化 GitError 直接作为失败 payload）。
package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/sessionops"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
)

// ──────────────────────────── 结构体 ────────────────────────────

// projectGitCommitParams commit 参数解析结果。
type projectGitCommitParams struct {
	// message 提交信息
	message string
	// stageAll 是否先暂存全部改动
	stageAll bool
	// paths 显式暂存路径（nil 表示未传）
	paths []string
	// amend 是否 amend 最近提交
	amend bool
	// noVerify 是否跳过 hooks
	noVerify bool
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleProjectGitStatus 处理 project.git.status / project.git.probe。
// Python: project_adapter.py _run_git_status（:480-507）。
func (s *AgentServer) handleProjectGitStatus(_ context.Context, request *schema.AgentRequest, probe bool) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, probe)
	if project == nil {
		if !probe && code == "NOT_FOUND" {
			code = "PROJECT_NOT_FOUND"
		}
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	var status swarmsession.GitRepoStatus
	if probe {
		status = swarmsession.GetProjectGitService().Probe(project)
	} else {
		status = swarmsession.GetProjectGitService().Status(project)
	}
	if status.Error != nil {
		return projectGitErrorPayloadResponse(request, status.Error), nil
	}
	return projectOKResponse(request, projectGitStatusPayload(project, status)), nil
}

// handleProjectGitInit 处理 project.git.init。
// Python: project_adapter.py _run_git_init（:509-531）。
func (s *AgentServer) handleProjectGitInit(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, true)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	initialBranch := projectStringParam(params, "initial_branch")
	if initialBranch == "" {
		initialBranch = "main"
	}
	status := swarmsession.GetProjectGitService().Init(project, initialBranch)
	if status.Error != nil {
		return projectGitErrorPayloadResponse(request, status.Error), nil
	}
	return projectOKResponse(request, projectGitStatusPayload(project, status)), nil
}

// handleProjectGitSwitchBranch 处理 project.git.switch_branch。
func (s *AgentServer) handleProjectGitSwitchBranch(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	return s.handleProjectGitBranchOperation(request, false)
}

// handleProjectGitCreateBranch 处理 project.git.create_branch。
func (s *AgentServer) handleProjectGitCreateBranch(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	return s.handleProjectGitBranchOperation(request, true)
}

// handleProjectGitBranchOperation 处理分支切换/创建公共流程。
// Python: project_adapter.py _run_git_branch_operation（:533-600）。
func (s *AgentServer) handleProjectGitBranchOperation(request *schema.AgentRequest, create bool) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, true)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	branch := projectStringParam(params, "branch")
	if branch == "" {
		return projectErrorResponse(request, "branch is required", "BAD_REQUEST"), nil
	}
	if create {
		checkout := true
		if value, ok := params["checkout"]; ok {
			checkout = pyTruthyValue(value)
		}
		var startPoint *string
		if raw, ok := params["start_point"]; ok && raw != nil {
			trimmed := strings.TrimSpace(pyAnyString(raw))
			if trimmed != "" {
				startPoint = &trimmed
			}
		}
		result := swarmsession.GetProjectGitService().CreateBranch(project, branch, checkout, startPoint)
		if !result.Success {
			return projectGitResultErrorResponse(request, result.Error), nil
		}
		return projectOKResponse(request, map[string]any{
			"created":     true,
			"checked_out": checkout,
			"branch":      branch,
			"status":      projectGitStatusPayload(project, result.RepoStatus),
		}), nil
	}
	requireClean := pyTruthyValue(params["require_clean"])
	result := swarmsession.GetProjectGitService().SwitchBranch(project, branch, requireClean)
	if !result.Success {
		return projectGitResultErrorResponse(request, result.Error), nil
	}
	return projectOKResponse(request, map[string]any{
		"switched":        true,
		"previous_branch": projectGitNullableString(result.PreviousBranch),
		"current_branch":  projectGitNullableString(result.RepoStatus.Branch),
		"status":          projectGitStatusPayload(project, result.RepoStatus),
	}), nil
}

// handleProjectGitCommit 处理 project.git.commit。
// Python: project_adapter.py _run_git_commit（:603-678）。
func (s *AgentServer) handleProjectGitCommit(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, true)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	parsed, parseErr, parseCode := parseProjectGitCommitParams(params)
	if parseErr != "" {
		return projectErrorResponse(request, parseErr, parseCode), nil
	}
	result := swarmsession.GetProjectGitService().Commit(project, parsed.message,
		parsed.stageAll, parsed.paths, parsed.amend, parsed.noVerify)
	if !result.Success {
		return projectGitResultErrorResponse(request, result.Error), nil
	}
	return projectOKResponse(request, map[string]any{
		"committed":   true,
		"commit_hash": projectGitNullableString(result.CommitHash),
		"amended":     parsed.amend,
		"status":      projectGitStatusPayload(project, result.RepoStatus),
	}), nil
}

// parseProjectGitCommitParams 解析并校验 commit 参数。
// Python: project_adapter.py _run_git_commit 参数段（:611-652）。
func parseProjectGitCommitParams(params map[string]any) (projectGitCommitParams, string, string) {
	var result projectGitCommitParams
	rawMessage, hasMessage := params["message"]
	if !hasMessage || rawMessage == nil {
		return result, "message is required", "BAD_REQUEST"
	}
	message, ok := rawMessage.(string)
	if !ok {
		return result, fmt.Sprintf("message must be a string, got %s: %s",
			projectGitPythonTypeName(rawMessage), pythonsem.PyRepr(rawMessage)), "BAD_REQUEST"
	}
	if strings.TrimSpace(message) == "" {
		return result, "message must not be empty", "BAD_REQUEST"
	}
	result.message = message
	var paths []string
	rawPaths := params["paths"]
	if rawPaths != nil {
		items, ok := rawPaths.([]any)
		if !ok {
			return result, "paths must be an array of strings", "BAD_REQUEST"
		}
		paths = make([]string, 0, len(items))
		for index, item := range items {
			path, isString := item.(string)
			if !isString {
				return result, fmt.Sprintf("paths[%d] must be a string, got %s: %s",
					index, projectGitPythonTypeName(item), pythonsem.PyRepr(item)), "BAD_REQUEST"
			}
			if strings.TrimSpace(path) == "" {
				return result, fmt.Sprintf("paths[%d] must not be empty or whitespace", index), "BAD_REQUEST"
			}
			paths = append(paths, path)
		}
		if len(paths) == 0 {
			return result, "paths is empty", "BAD_REQUEST"
		}
	}
	amend, boolErr := projectGitStrictBoolParam(params, "amend", false)
	if boolErr != "" {
		return result, boolErr, "BAD_REQUEST"
	}
	defaultStageAll := rawPaths == nil && !amend
	stageAll, boolErr := projectGitStrictBoolParam(params, "stage_all", defaultStageAll)
	if boolErr != "" {
		return result, boolErr, "BAD_REQUEST"
	}
	if stageAll && len(paths) > 0 {
		return result, "stage_all and paths are mutually exclusive", "BAD_REQUEST"
	}
	noVerify, boolErr := projectGitStrictBoolParam(params, "no_verify", false)
	if boolErr != "" {
		return result, boolErr, "BAD_REQUEST"
	}
	result.paths = paths
	result.amend = amend
	result.stageAll = stageAll
	result.noVerify = noVerify
	return result, "", ""
}

// handleProjectGitPush 处理 project.git.push。
// Python: project_adapter.py _run_git_push（:681-737）。
func (s *AgentServer) handleProjectGitPush(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, true)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	remote := projectStringParam(params, "remote")
	if remote == "" {
		remote = "origin"
	}
	var branch *string
	if rawBranch, ok := params["branch"]; ok && rawBranch != nil {
		branchValue, isString := rawBranch.(string)
		if !isString {
			return projectErrorResponse(request, fmt.Sprintf("branch must be a string, got %s: %s",
				projectGitPythonTypeName(rawBranch), pythonsem.PyRepr(rawBranch)), "BAD_REQUEST"), nil
		}
		trimmed := strings.TrimSpace(branchValue)
		if trimmed != "" {
			branch = &trimmed
		}
	}
	setUpstream, boolErr := projectGitStrictBoolParam(params, "set_upstream", false)
	if boolErr != "" {
		return projectErrorResponse(request, boolErr, "BAD_REQUEST"), nil
	}
	force, boolErr := projectGitStrictBoolParam(params, "force", false)
	if boolErr != "" {
		return projectErrorResponse(request, boolErr, "BAD_REQUEST"), nil
	}
	deleteFlag, boolErr := projectGitStrictBoolParam(params, "delete", false)
	if boolErr != "" {
		return projectErrorResponse(request, boolErr, "BAD_REQUEST"), nil
	}
	if deleteFlag && (setUpstream || force) {
		return projectErrorResponse(request, "delete is mutually exclusive with set_upstream and force", "BAD_REQUEST"), nil
	}
	result := swarmsession.GetProjectGitService().Push(project, remote, branch, setUpstream, force, deleteFlag)
	if !result.Success {
		return projectGitResultErrorResponse(request, result.Error), nil
	}
	pushedRemote := remote
	if result.PushedRemote != nil {
		pushedRemote = *result.PushedRemote
	}
	var pushedBranch any
	if branch != nil {
		pushedBranch = *branch
	} else {
		pushedBranch = projectGitNullableString(result.RepoStatus.Branch)
	}
	return projectOKResponse(request, map[string]any{
		"pushed":       true,
		"remote":       pushedRemote,
		"branch":       pushedBranch,
		"deleted":      deleteFlag,
		"upstream_set": setUpstream,
		"status":       projectGitStatusPayload(project, result.RepoStatus),
	}), nil
}

// projectGitStatusPayload 构造 Web Git 状态稳定载荷。
// Python: project_adapter.py _git_status_payload（:434-473）。
func projectGitStatusPayload(project *swarmsession.Project, status swarmsession.GitRepoStatus) map[string]any {
	workMode := project.WorkMode
	return map[string]any{
		"project_id":   project.ProjectID,
		"project_name": project.Name,
		"project_dir":  project.ProjectDir,
		"work_mode":    workMode,
		"repo": map[string]any{
			"is_git":    status.IsGit,
			"repo_root": projectGitNullableString(status.RepoRoot),
			"branch":    projectGitNullableString(status.Branch),
			"head":      projectGitNullableString(status.Head),
			"detached":  status.Detached,
			"transient": status.Transient,
			"upstream":  projectGitNullableString(status.Upstream),
		},
		"working_tree": map[string]any{
			"is_dirty":   status.IsDirty,
			"staged":     status.Staged,
			"unstaged":   status.Unstaged,
			"untracked":  status.Untracked,
			"conflicted": status.Conflicted,
		},
		"branches": map[string]any{
			"current": projectGitNullableString(status.Branch),
			"locals":  append([]string{}, status.LocalBranches...),
			"remotes": append([]string{}, status.RemoteBranches...),
		},
		"generated_at": float64(time.Now().UnixNano()) / float64(time.Second),
	}
}

// projectGitErrorPayload 将 GitError 编码为 dual_replace 失败 payload。
// Python: project_adapter.py _git_error_payload（:476-489）。
func projectGitErrorPayload(gitErr *swarmsession.GitError) map[string]any {
	if gitErr == nil {
		return map[string]any{"error": "handler error: <nil>", "code": "INTERNAL_ERROR"}
	}
	return map[string]any{
		"error":  gitErr.Message,
		"code":   gitErr.Code,
		"detail": gitErr.ToDict(),
	}
}

// projectGitErrorPayloadResponse 构造结构化 GitError 失败响应。
func projectGitErrorPayloadResponse(request *schema.AgentRequest, gitErr *swarmsession.GitError) *schema.AgentResponse {
	return projectGitFailureResponse(request, projectGitErrorPayload(gitErr))
}

// projectGitResultErrorResponse 构造操作结果失败响应（result.Error 可能缺失）。
func projectGitResultErrorResponse(request *schema.AgentRequest, gitErr *swarmsession.GitError) *schema.AgentResponse {
	if gitErr == nil {
		return projectGitFailureResponse(request, map[string]any{
			"error": "handler error: git operation failed",
			"code":  "INTERNAL_ERROR",
		})
	}
	return projectGitErrorPayloadResponse(request, gitErr)
}

// projectGitFailureResponse 构造 dual_replace 失败响应（payload 即错误明细）。
func projectGitFailureResponse(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false),
		schema.WithResponseMetadata(request.Metadata),
		schema.WithPayload(payload),
	)
}

// projectGitStrictBoolParam 严格布尔参数解析（仅接受 JSON bool）。
// Python: project_adapter.py _strict_bool_param（:602-616）。
func projectGitStrictBoolParam(params map[string]any, key string, defaultValue bool) (bool, string) {
	value, exists := params[key]
	if !exists {
		return defaultValue, ""
	}
	if b, ok := value.(bool); ok {
		return b, ""
	}
	return defaultValue, fmt.Sprintf("%s must be a JSON boolean (true/false), got %s: %s",
		key, projectGitPythonTypeName(value), pythonsem.PyRepr(value))
}

// projectGitPythonTypeName 返回值的 Python 类型名（用于错误文案）。
func projectGitPythonTypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return "float"
		}
		if v == math.Trunc(v) {
			return "int"
		}
		return "float"
	case int:
		return "int"
	case int64:
		return "int"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// projectGitNullableString 指针字符串转 payload 可空值。
func projectGitNullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// handleProjectGitDiffStatus 处理 project.git.diff_status。
// Python: project_adapter.py _run_git_diff_status（:740-775）。
func (s *AgentServer) handleProjectGitDiffStatus(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, false)
	if project == nil {
		if code == "NOT_FOUND" {
			code = "PROJECT_NOT_FOUND"
		}
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return projectErrorResponse(request, errMsg, code), nil
	}
	var sessionID *string
	if raw, exists := params["session_id"]; exists && raw != nil {
		trimmed := strings.TrimSpace(pyAnyString(raw))
		if trimmed != "" {
			sessionID = &trimmed
		}
	}
	includeHunks := pyTruthyValue(params["include_hunks"])
	includeFiles := pyTruthyValue(params["include_files"]) || includeHunks
	var hunkPaths []string
	if rawHunkPaths, ok := params["hunk_paths"].([]any); ok {
		paths := make([]string, 0, len(rawHunkPaths))
		for _, item := range rawHunkPaths {
			text, isString := item.(string)
			if isString && strings.TrimSpace(text) != "" {
				paths = append(paths, text)
			}
		}
		if len(paths) > 0 {
			hunkPaths = paths
		}
	}
	status, err := utils.GetDiffStatusService().GetProjectDiffStatus(
		project, sessionID, includeFiles, includeHunks, hunkPaths,
	)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("project.git.diff_status failed")
		return projectGitFailureResponse(request, projectGitDiffErrorPayload(err)), nil
	}
	return projectOKResponse(request, status.ToDict(includeHunks)), nil
}

// handleProjectGitTurnDiffList 处理 project.git.turn_diff_list。
// Python: project_adapter.py _run_turn_diff_list（:812-845）。
func (s *AgentServer) handleProjectGitTurnDiffList(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	project, failure := projectGitResolveDiffProject(params)
	if failure != nil {
		return projectGitFailureResponse(request, failure), nil
	}
	sessionID := projectStringParam(params, "session_id")
	if sessionID == "" {
		return projectErrorResponse(request, "session_id is required", "BAD_REQUEST"), nil
	}
	if bindingErr, bindingCode := projectGitValidateDiffSessionBinding(project.ProjectID, sessionID); bindingErr != "" {
		return projectErrorResponse(request, bindingErr, bindingCode), nil
	}
	limit := projectGitIntParamOrDefault(params, "limit", 50)
	cursor := projectGitIntParamOrDefault(params, "cursor", 0)
	if limit < 0 {
		limit = 50
	}
	if cursor < 0 {
		cursor = 0
	}
	payload, err := utils.GetDiffStatusService().GetTurnDiffList(project, sessionID, limit, cursor)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("project.git.turn_diff_list failed")
		return projectGitFailureResponse(request, projectGitDiffErrorPayload(err)), nil
	}
	return projectOKResponse(request, payload), nil
}

// handleProjectGitTurnDiff 处理 project.git.turn_diff。
// Python: project_adapter.py _run_turn_diff（:858-906）。
func (s *AgentServer) handleProjectGitTurnDiff(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	project, failure := projectGitResolveDiffProject(params)
	if failure != nil {
		return projectGitFailureResponse(request, failure), nil
	}
	sessionID := projectStringParam(params, "session_id")
	if sessionID == "" {
		return projectErrorResponse(request, "session_id is required", "BAD_REQUEST"), nil
	}
	changeSetID := projectStringParam(params, "change_set_id")
	var turnIndex *int
	if changeSetID == "" {
		parsed, ok := projectGitRequiredIntParam(params, "turn_index")
		if !ok {
			return projectErrorResponse(request, "either change_set_id or turn_index (integer) is required", "BAD_REQUEST"), nil
		}
		turnIndex = &parsed
	}
	includeHunks := projectGitPermissiveBool(params, "include_hunks", true)
	includeFiles := projectGitPermissiveBool(params, "include_files", true) || includeHunks
	if bindingErr, bindingCode := projectGitValidateDiffSessionBinding(project.ProjectID, sessionID); bindingErr != "" {
		return projectErrorResponse(request, bindingErr, bindingCode), nil
	}
	payload, err := utils.GetDiffStatusService().GetTurnDiffDetail(
		project, sessionID, turnIndex, changeSetID, includeFiles, includeHunks,
	)
	if err != nil {
		var expired *utils.DiffHistoryExpiredError
		if errors.As(err, &expired) {
			message := expired.Error()
			if message == "" {
				message = "diff history expired"
			}
			return projectErrorResponse(request, message, "DIFF_HISTORY_EXPIRED"), nil
		}
		logger.Warn(logComponent).Err(err).Msg("project.git.turn_diff failed")
		return projectGitFailureResponse(request, projectGitDiffErrorPayload(err)), nil
	}
	if payload == nil {
		identifier := changeSetID
		code := "CHANGE_SET_NOT_FOUND"
		if changeSetID == "" {
			identifier = fmt.Sprintf("turn_index=%d", *turnIndex)
			code = "TURN_DIFF_NOT_FOUND"
		}
		return projectErrorResponse(request, fmt.Sprintf("turn diff not found for %s", identifier), code), nil
	}
	return projectOKResponse(request, payload), nil
}

// handleProjectGitDiscardTurnChanges 处理 project.git.discard_turn_changes。
// Python: project_adapter.py _run_discard_turn_changes（:927-1049）。
func (s *AgentServer) handleProjectGitDiscardTurnChanges(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	project, sessionID, failure := projectGitResolveTurnOperation(params)
	if failure != nil {
		return projectGitDualMergeResponse(request, nil, failure), nil
	}
	lock := sessionops.TurnMutationLock(sessionID)
	lock.Lock()
	defer lock.Unlock()

	roots := utils.GetSessionExtraHistoryRoots(sessionID)
	lastTurn, err := sessionops.GetLastModifiedTurnInfo(sessionID, project.ProjectDir, roots)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("project.git.discard_turn_changes failed to locate target")
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": fmt.Sprintf("failed to locate last modified turn: %v", err),
			"code":  "INTERNAL_ERROR",
		}), nil
	}
	turnIndex := lastTurn.TurnIndex
	cutTimestamp := lastTurn.Timestamp
	if turnIndex <= 0 {
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": "no turn to discard: session has no modified turns",
			"code":  "NO_TURN_TO_DISCARD",
		}), nil
	}
	if cutTimestamp <= 0 {
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": fmt.Sprintf("diff history for last modified turn (index=%d) has no usable timestamp", turnIndex),
			"code":  "DIFF_HISTORY_EXPIRED",
		}), nil
	}
	service := utils.GetDiffService()
	target, err := service.GetTurnDiff(sessionID, &turnIndex, "", project.ProjectDir, nil, roots)
	if err != nil {
		var expired *utils.DiffHistoryExpiredError
		if errors.As(err, &expired) {
			message := expired.Error()
			if message == "" {
				message = fmt.Sprintf("diff history for last modified turn (index=%d) expired", turnIndex)
			}
			return projectGitDualMergeResponse(request, nil, map[string]any{
				"error": message,
				"code":  "DIFF_HISTORY_EXPIRED",
			}), nil
		}
		logger.Warn(logComponent).Err(err).Msg("project.git.discard_turn_changes failed")
		return projectErrorResponse(request, err.Error(), "INTERNAL_ERROR"), nil
	}
	if raw, exists := params["change_set_id"]; exists && raw != nil {
		expected, isString := raw.(string)
		targetChangeSetID := ""
		if target != nil {
			targetChangeSetID = target.ChangeSetID
		}
		if !isString || expected == "" || expected != targetChangeSetID {
			return projectGitDualMergeResponse(request, nil, map[string]any{
				"error": "the requested change set is no longer the last modified turn; refresh history",
				"code":  "TURN_TARGET_CHANGED",
			}), nil
		}
	}
	status := ""
	if target != nil {
		status = target.Status
	}
	if status == "discarded" {
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": fmt.Sprintf("last modified turn (index=%d) is already discarded; nothing to discard", turnIndex),
			"code":  "NOTHING_TO_DISCARD",
		}), nil
	}
	restored := sessionops.RestoreSessionFilesWithOptions(sessionID, turnIndex, project.ProjectDir, roots)
	restoreErrors := restored.Errors
	var changeSetID any
	truncated := false
	if len(restoreErrors) == 0 {
		marked := service.MarkTurnDiscarded(sessionID, turnIndex, project.ProjectDir, roots, target)
		if marked != "" {
			changeSetID = marked
		}
		service.TruncateFileOpsByTimestamp(sessionID, cutTimestamp, project.ProjectDir, true, roots, true)
		truncated = true
	}
	partial := len(restoreErrors) > 0
	payload := map[string]any{
		"session_id":                sessionID,
		"turn_index":                turnIndex,
		"change_set_id":             changeSetID,
		"restored_files":            restored.RestoredFiles,
		"deleted_files":             restored.DeletedFiles,
		"errors":                    projectGitFileRestoreErrorsPayload(restoreErrors),
		"file_ops_truncated":        truncated,
		"global_file_ops_truncated": false,
		"partial":                   partial,
	}
	if partial {
		return projectGitDualMergeResponse(request, payload, map[string]any{
			"error":  fmt.Sprintf("partial failure: %d file(s) failed to restore; file_ops not truncated, retryable", len(restoreErrors)),
			"code":   "PARTIAL_RESTORE_FAILED",
			"result": "partial",
		}), nil
	}
	return projectGitDualMergeResponse(request, payload, nil), nil
}

// handleProjectGitRedoTurnChanges 处理 project.git.redo_turn_changes。
// Python: project_adapter.py _run_redo_turn_changes（:1052-1176）。
func (s *AgentServer) handleProjectGitRedoTurnChanges(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := projectParams(request)
	if lcErr := guardProjectLifecycle(params); lcErr != nil {
		return projectErrorResponse(request, lcErr.Error(), lcErr.Code), nil
	}
	project, sessionID, failure := projectGitResolveTurnOperation(params)
	if failure != nil {
		return projectGitDualMergeResponse(request, nil, failure), nil
	}
	lock := sessionops.TurnMutationLock(sessionID)
	lock.Lock()
	defer lock.Unlock()

	roots := utils.GetSessionExtraHistoryRoots(sessionID)
	lastTurn, err := sessionops.GetLastModifiedTurnInfo(sessionID, project.ProjectDir, roots)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("project.git.redo_turn_changes failed to locate target")
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": fmt.Sprintf("failed to locate last modified turn: %v", err),
			"code":  "INTERNAL_ERROR",
		}), nil
	}
	turnIndex := lastTurn.TurnIndex
	if turnIndex <= 0 {
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": "no turn to redo: session has no modified turns",
			"code":  "NO_TURN_TO_REDO",
		}), nil
	}
	service := utils.GetDiffService()
	target, err := service.GetTurnDiff(sessionID, &turnIndex, "", project.ProjectDir, nil, roots)
	if err != nil {
		var expired *utils.DiffHistoryExpiredError
		if errors.As(err, &expired) {
			message := expired.Error()
			if message == "" {
				message = fmt.Sprintf("diff history for last modified turn (index=%d) expired", turnIndex)
			}
			return projectGitDualMergeResponse(request, nil, map[string]any{
				"error": message,
				"code":  "DIFF_HISTORY_EXPIRED",
			}), nil
		}
		logger.Warn(logComponent).Err(err).Msg("project.git.redo_turn_changes failed")
		return projectErrorResponse(request, err.Error(), "INTERNAL_ERROR"), nil
	}
	if raw, exists := params["change_set_id"]; exists && raw != nil {
		expected, isString := raw.(string)
		targetChangeSetID := ""
		if target != nil {
			targetChangeSetID = target.ChangeSetID
		}
		if !isString || expected == "" || expected != targetChangeSetID {
			return projectGitDualMergeResponse(request, nil, map[string]any{
				"error": "the requested change set is no longer the last modified turn; refresh history",
				"code":  "TURN_TARGET_CHANGED",
			}), nil
		}
	}
	status := ""
	if target != nil {
		status = target.Status
	}
	if status != "discarded" {
		display := status
		if display == "" {
			display = "unknown"
		}
		return projectGitDualMergeResponse(request, nil, map[string]any{
			"error": fmt.Sprintf("last turn (index=%d) is not discarded (status=%s); nothing to redo", turnIndex, display),
			"code":  "NOTHING_TO_REDO",
		}), nil
	}
	redone := sessionops.RedoSessionFiles(sessionID, turnIndex, project.ProjectDir, roots)
	redoErrors := redone.Errors
	redoneFiles := redone.RedoneFiles
	deletedFiles := redone.DeletedFiles
	base := map[string]any{
		"session_id":    sessionID,
		"turn_index":    turnIndex,
		"redone_files":  redoneFiles,
		"deleted_files": deletedFiles,
		"errors":        projectGitFileRestoreErrorsPayload(redoErrors),
	}
	if len(redoErrors) == 0 && len(redoneFiles) == 0 && len(deletedFiles) == 0 {
		return projectGitDualMergeResponse(request, base, map[string]any{
			"error": "no redoable files found: file_ops for this discarded turn is missing or has no discarded_out entries; discarded status preserved",
			"code":  "REDO_HISTORY_MISSING",
		}), nil
	}
	var changeSetID any
	if len(redoErrors) == 0 {
		marked := service.UnmarkTurnDiscarded(sessionID, turnIndex, project.ProjectDir, roots, target)
		if marked != "" {
			changeSetID = marked
		}
	}
	partial := len(redoErrors) > 0
	payload := map[string]any{}
	for key, value := range base {
		payload[key] = value
	}
	payload["change_set_id"] = changeSetID
	payload["partial"] = partial
	if partial {
		return projectGitDualMergeResponse(request, payload, map[string]any{
			"error":  fmt.Sprintf("partial failure: %d file(s) failed to redo; discarded status not cleared, retryable", len(redoErrors)),
			"code":   "PARTIAL_REDO_FAILED",
			"result": "partial",
		}), nil
	}
	return projectGitDualMergeResponse(request, payload, nil), nil
}

// projectGitResolveDiffProject 解析 diff 读接口项目参数（不转换 NOT_FOUND）。
// Python: project_adapter.py _resolve_diff_project（:804-810）。
func projectGitResolveDiffProject(params map[string]any) (*swarmsession.Project, map[string]any) {
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, false)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return nil, map[string]any{"error": errMsg, "code": code}
	}
	return project, nil
}

// projectGitResolveTurnOperation 解析 discard/redo 的项目与会话参数并校验绑定。
// Python: project_adapter.py _resolve_turn_operation（:908-925）。
func projectGitResolveTurnOperation(params map[string]any) (*swarmsession.Project, string, map[string]any) {
	projectID := projectStringParam(params, "project_id")
	project, errMsg, code := swarmsession.ResolveGitProject(projectID, true)
	if project == nil {
		if errMsg == "" {
			errMsg = "project not found"
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		return nil, "", map[string]any{"error": errMsg, "code": code}
	}
	sessionID := projectStringParam(params, "session_id")
	if sessionID == "" {
		return nil, "", map[string]any{"error": "session_id is required", "code": "BAD_REQUEST"}
	}
	if bindingErr, bindingCode := projectGitValidateDiffSessionBinding(projectID, sessionID); bindingErr != "" {
		return nil, "", map[string]any{"error": bindingErr, "code": bindingCode}
	}
	return project, sessionID, nil
}

// projectGitValidateDiffSessionBinding 校验会话历史归属请求项目。
// Python: project_adapter.py _validate_diff_session_binding（:777-802）。
func projectGitValidateDiffSessionBinding(projectID, sessionID string) (string, string) {
	metadata := swarmsession.ReadSessionMetadata(swarmsession.GetSessionsDir(), sessionID)
	if len(metadata) == 0 {
		return fmt.Sprintf("session not found: %s", sessionID), "SESSION_NOT_FOUND"
	}
	sessionProjectID := ""
	if value, exists := metadata["project_id"]; exists && pyTruthyValue(value) {
		sessionProjectID = strings.TrimSpace(pyAnyString(value))
	}
	if sessionProjectID == "" {
		return "session has no project_id binding; cannot verify project ownership", "SESSION_NOT_BOUND"
	}
	if sessionProjectID != projectID {
		return fmt.Sprintf("session_id does not belong to project_id: expected %s, got %s", projectID, sessionProjectID), "PROJECT_SESSION_MISMATCH"
	}
	return "", ""
}

// projectGitDiffErrorPayload 将错误编码为 Git 域失败 payload（非 GitError 走 handler error）。
// Python: project_adapter.py _git_error_payload（:467-477）。
func projectGitDiffErrorPayload(err error) map[string]any {
	if err == nil {
		return map[string]any{"error": "handler error: <nil>", "code": "INTERNAL_ERROR"}
	}
	var opErr *swarmsession.GitOperationError
	if errors.As(err, &opErr) && opErr.GitError != nil {
		return projectGitErrorPayload(opErr.GitError)
	}
	return map[string]any{"error": "handler error: " + err.Error(), "code": "INTERNAL_ERROR"}
}

// projectGitDualMergeResponse 构造 dual_merge 响应：失败时把错误字段合并进成功 payload。
// Python: project_adapter.py _run_threaded dual_merge 分支（:1260-1264）。
func projectGitDualMergeResponse(request *schema.AgentRequest, payload, errorPayload map[string]any) *schema.AgentResponse {
	if errorPayload == nil {
		if payload == nil {
			payload = map[string]any{}
		}
		return projectOKResponse(request, payload)
	}
	merged := map[string]any{}
	for key, value := range payload {
		merged[key] = value
	}
	for key, value := range errorPayload {
		if key == "result" {
			continue
		}
		merged[key] = value
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false),
		schema.WithResponseMetadata(request.Metadata),
		schema.WithPayload(merged),
	)
}

// projectGitFileRestoreErrorsPayload 将文件恢复错误列表转为 payload 形态。
func projectGitFileRestoreErrorsPayload(errs []sessionops.FileRestoreError) []map[string]any {
	result := make([]map[string]any, 0, len(errs))
	for _, item := range errs {
		result = append(result, map[string]any{"file": item.File, "error": item.Error})
	}
	return result
}

// projectGitPermissiveBool 宽松布尔参数解析。
// Python: project_adapter.py _permissive_bool（:847-856）。
func projectGitPermissiveBool(params map[string]any, key string, defaultValue bool) bool {
	value, exists := params[key]
	if !exists {
		return defaultValue
	}
	if b, ok := value.(bool); ok {
		return b
	}
	if value == nil {
		return defaultValue
	}
	switch v := value.(type) {
	case float64:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	}
	text := strings.ToLower(strings.TrimSpace(pyAnyString(value)))
	switch text {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// projectGitIntValue 按 Python int(value) 语义转换 JSON 值。
func projectGitIntValue(value any) (int, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, false
		}
		parsed, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// projectGitIntParamOrDefault 解析整数参数，缺省/非法时回退默认值。
// Python: try: int(params.get(key, default)) except: default。
func projectGitIntParamOrDefault(params map[string]any, key string, defaultValue int) int {
	value, exists := params[key]
	if !exists || value == nil {
		return defaultValue
	}
	parsed, ok := projectGitIntValue(value)
	if !ok {
		return defaultValue
	}
	return parsed
}

// projectGitRequiredIntParam 解析必填整数参数（缺失/非法返回 false）。
// Python: turn_index = int(params.get("turn_index"))，异常映射 BAD_REQUEST。
func projectGitRequiredIntParam(params map[string]any, key string) (int, bool) {
	value, exists := params[key]
	if !exists || value == nil {
		return 0, false
	}
	return projectGitIntValue(value)
}
