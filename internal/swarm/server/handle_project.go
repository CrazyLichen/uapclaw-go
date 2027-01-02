// 项目控制面写方法（project_adapter.py project 域执行平面）。
//
// 对齐 Python jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py：
// 与 control/repositories 的只读项目查询不同，create/rename/pin/remove/restore
// 归属 AgentServer 执行平面（项目数据在执行进程注入目录内）。
package server

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleProjectCreate 处理 project.create。
// Python: project_adapter.py _create_project（:113-171）。
func (s *AgentServer) handleProjectCreate(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	_ = projectParams(request)
	return projectErrorResponse(request, errMsgNotImplemented, errCodeNotImplemented), nil
}

// handleProjectRename 处理 project.rename。
// Python: project_adapter.py _rename_project（:41-72）。
func (s *AgentServer) handleProjectRename(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	_ = projectParams(request)
	return projectErrorResponse(request, errMsgNotImplemented, errCodeNotImplemented), nil
}

// handleProjectPin 处理 project.pin。
// Python: project_adapter.py _pin_project（:75-110）。
func (s *AgentServer) handleProjectPin(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	_ = projectParams(request)
	return projectErrorResponse(request, errMsgNotImplemented, errCodeNotImplemented), nil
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
