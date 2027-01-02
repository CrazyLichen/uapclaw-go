package subagent_runtime

import (
	"strconv"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// RaiseSubagentNotFound 构建子代理实例未找到错误（123029）。
// Python: raise_subagent_not_found (errors.py:11)
func RaiseSubagentNotFound(subagentID string) *exception.BaseError {
	return exception.BuildError(
		exception.StatusDeepagentSubagentNotFound,
		exception.WithMsg("subagent_id="+subagentID),
	)
}

// RaiseSubagentCapacityInvalid 构建子代理容量无效错误（123030）。
// Python: raise_subagent_capacity_invalid (errors.py:18)
func RaiseSubagentCapacityInvalid(used, limit int) *exception.BaseError {
	return exception.BuildError(
		exception.StatusDeepagentSubagentCapacityInvalid,
		exception.WithMsg("used="+strconv.Itoa(used)+", limit="+strconv.Itoa(limit)),
	)
}

// BuildSubagentRuntimeError 构建子代理运行时错误（123031）。
// Python: build_subagent_runtime_error (errors.py:29)
func BuildSubagentRuntimeError(reason string, cause error) *exception.BaseError {
	opts := []exception.ErrorOption{exception.WithMsg(reason)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return exception.BuildError(exception.StatusDeepagentSubagentRuntimeError, opts...)
}
