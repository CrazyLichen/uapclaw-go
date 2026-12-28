package utils

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// todoStatusToFrontend 待办状态到前端文案映射。
// Python: _STATUS_TO_FRONTEND（todo_snapshot.py:28-37）。
var todoStatusToFrontend = map[string]string{
	"pending":     "pending",
	"waiting":     "pending",
	"in_progress": "in_progress",
	"running":     "in_progress",
	"completed":   "completed",
	"cancelled":   "cancelled",
	"canceled":    "cancelled",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// LoadTodoSnapshotForFrontend 读取会话 todo.json 并格式化为前端 todo.updated 载荷。
// Python: load_todo_snapshot_for_frontend（todo_snapshot.py:177-202）。
// 缺失/不可读/空数组文件返回 []，供前端在会话恢复时显式清空任务栏。
func LoadTodoSnapshotForFrontend(sessionID, projectDir, workMode, mode string) []map[string]any {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []map[string]any{}
	}
	for _, candidate := range todoSnapshotCandidatePaths(sid, projectDir, workMode, mode) {
		loaded, ok := loadTodoJSON(candidate)
		if ok {
			return loaded
		}
	}
	return []map[string]any{}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// todoSnapshotSessionUsesProjectTodoDir 判断会话待办是否落在 {project_dir}/todo。
// Python: session_uses_project_todo_dir（todo_snapshot.py:110-125）。
func todoSnapshotSessionUsesProjectTodoDir(projectDir, workMode, mode string) bool {
	if strings.TrimSpace(projectDir) == "" {
		return false
	}
	if schema.IsTeamMode(mode) {
		return false
	}
	if schema.NormalizeWorkMode(workMode) == "code" {
		return true
	}
	return schema.IsCodeProfileMode(mode)
}

// todoSnapshotCandidatePaths 返回待办文件候选路径（最具体优先，去重）。
// Python: todo_snapshot_candidate_paths（todo_snapshot.py:128-158）。
func todoSnapshotCandidatePaths(sessionID, projectDir, workMode, mode string) []string {
	candidates := make([]string, 0, 2)
	if lockedProject := strings.TrimSpace(projectDir); todoSnapshotSessionUsesProjectTodoDir(lockedProject, workMode, mode) {
		candidates = append(candidates, filepath.Join(lockedProject, "todo", sessionID, "todo.json"))
	}
	candidates = append(candidates, filepath.Join(pathutil.DeepAgentTodoDir(), sessionID, "todo.json"))
	unique := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, p := range candidates {
		key := p
		if abs, err := filepath.Abs(p); err == nil {
			key = abs
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, p)
	}
	return unique
}

// loadTodoJSON 读取并格式化一个 todo.json（文件缺失/解析失败/非数组返回 false）。
// Python: _load_todo_json（todo_snapshot.py:161-171）。
func loadTodoJSON(path string) ([]map[string]any, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	return formatTodoSnapshotRaw(list), true
}

// formatTodoSnapshotRaw 按 Python format_todos_for_frontend 规则格式化原始 todo 列表。
// cancelled 保留；deleted 丢弃；空 id 丢弃；activeForm 缺失时回落 content。
func formatTodoSnapshotRaw(rawList []any) []map[string]any {
	formatted := make([]map[string]any, 0, len(rawList))
	for _, raw := range rawList {
		item, ok := raw.(map[string]any)
		if !ok || item == nil {
			continue
		}
		statusRaw, hasStatus := item["status"]
		if !hasStatus {
			statusRaw = "pending"
		}
		status, statusKey := frontendTodoStatus(statusRaw)
		if statusKey == "deleted" {
			continue
		}
		todoID, hasID := item["id"]
		if !hasID || todoID == nil || todoID == "" {
			continue
		}
		content, _ := item["content"].(string)
		activeForm, ok := item["activeForm"].(string)
		if !ok {
			activeForm = content
		}
		formatted = append(formatted, map[string]any{
			"id":         utils.PyStr(todoID),
			"content":    content,
			"activeForm": activeForm,
			"status":     status,
		})
	}
	return formatted
}

// frontendTodoStatus 状态映射，同时返回小写 status_key 供 deleted 判定。
func frontendTodoStatus(statusRaw any) (string, string) {
	rawKey := utils.PyStr(statusRaw)
	statusKey := strings.ToLower(rawKey)
	if mapped, ok := todoStatusToFrontend[rawKey]; ok {
		return mapped, statusKey
	}
	if mapped, ok := todoStatusToFrontend[statusKey]; ok {
		return mapped, statusKey
	}
	return "pending", statusKey
}
