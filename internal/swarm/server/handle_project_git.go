// 项目 Git RPC 执行平面（project_adapter.py git 域）。
//
// 对齐 Python jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py：
// 项目 Git 操作解析参数、校验并委托 runtime/session.ProjectGitService，
// 响应统一采用 dual_replace 语义（结构化 GitError 直接作为失败 payload）。
package server

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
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
