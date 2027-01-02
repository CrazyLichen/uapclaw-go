package subagent_runtime

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTaskID 返回新的不透明任务标识（uuid4 hex）。
// Python: new_task_id (ids.py:13)
func NewTaskID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

// BuildSubagentID 构造与 TaskTool._build_sub_session_id 对齐的子代理会话标识。
// Python: build_subagent_id (ids.py:17)
func BuildSubagentID(parentSessionID, subagentType string, sticky bool) string {
	normalizedType := strings.TrimSpace(subagentType)
	if sticky {
		return fmt.Sprintf("%s_sub_%s", parentSessionID, normalizedType)
	}
	shortID := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	return fmt.Sprintf("%s_sub_%s_%s", parentSessionID, normalizedType, shortID)
}
