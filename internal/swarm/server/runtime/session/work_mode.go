package session

import (
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionWorkModeParams session.create 参数归一化结果（纯归一化，非最终归属绑定）。
// Python: work_mode.py SessionWorkModeParams（:95-104）
type SessionWorkModeParams struct {
	// ProjectID 归一化后的项目标识
	ProjectID string
	// ProjectDir 归一化后的项目目录
	ProjectDir string
	// WorkMode 归一化后的工作模式
	WorkMode string
	// Error 错误说明
	Error string
	// Code 错误码
	Code string
	// HasExplicitWorkMode 是否显式指定工作模式
	HasExplicitWorkMode bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// WorkModeWeb 工作模式：work（对齐 DEFAULT_WEB_WORK_MODE）
	WorkModeWeb = "work"
	// WorkModeCode 工作模式：code（对齐 DEFAULT_TUI_WORK_MODE）
	WorkModeCode = "code"
	// WorkModeDesign 工作模式：design（对齐 DESIGN_WORK_MODE）
	WorkModeDesign = "design"
	// DefaultProjectIDWork work 模式默认项目标识（DEFAULT_PROJECT_ID_WORK）
	DefaultProjectIDWork = "default"
	// DefaultProjectIDCode code 模式默认项目标识（DEFAULT_PROJECT_ID_CODE）
	DefaultProjectIDCode = "default_code"
	// DefaultWebWorkMode Web 默认工作模式
	DefaultWebWorkMode = WorkModeWeb
	// DefaultTuiWorkMode TUI 默认工作模式
	DefaultTuiWorkMode = WorkModeCode
)

// ──────────────────────────── 全局变量 ────────────────────────────

// supportedWorkModes 合法工作模式集合（对齐 SUPPORTED_WORK_MODES）
var supportedWorkModes = map[string]bool{"code": true, "design": true, "work": true}

// executionWorkModes 支持定时任务的工作模式（对齐 EXECUTION_WORK_MODES）
var executionWorkModes = map[string]bool{"code": true, "work": true}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsSupportedWorkMode 判断是否为受支持的 work_mode。
func IsSupportedWorkMode(mode string) bool {
	return supportedWorkModes[trimLower(mode)]
}

// IsExecutionWorkMode 判断是否为支持执行（cron）的 work_mode。
func IsExecutionWorkMode(mode string) bool {
	return executionWorkModes[trimLower(mode)]
}

// IsDefaultProjectID 是否为虚拟默认项目 ID（含空串，归默认项目）。
// Python: gateway/common/work_mode.py is_default_project_id。
func IsDefaultProjectID(projectID string) bool {
	if projectID == "" {
		return true
	}
	return projectID == DefaultProjectIDWork || projectID == DefaultProjectIDCode
}

// ResolveDefaultProjectID 按 work_mode 返回默认项目 ID。
// Python: gateway/common/work_mode.py resolve_default_project_id。
func ResolveDefaultProjectID(workMode string) string {
	if trimLower(workMode) == WorkModeCode {
		return DefaultProjectIDCode
	}
	return DefaultProjectIDWork
}

// NormalizeWorkMode 归一工作模式，非法回退 default（对齐 normalize_work_mode）。
func NormalizeWorkMode(raw any, defaultMode string) string {
	if s, ok := raw.(string); ok {
		trimmed := trimLower(s)
		if supportedWorkModes[trimmed] {
			return trimmed
		}
	}
	if supportedWorkModes[trimLower(defaultMode)] {
		return trimLower(defaultMode)
	}
	return WorkModeWeb
}

// DefaultWorkModeForChannel 按通道推断默认 work_mode：tui→code，其他→work。
// Python: work_mode.py default_work_mode_for_channel。
func DefaultWorkModeForChannel(channelID string) string {
	if trimLower(channelID) == "tui" {
		return WorkModeCode
	}
	return WorkModeWeb
}

// ResolveRequestWorkMode 从请求参数解析 work_mode，严格校验：
// 未传/空 → 按通道默认；非法 → BAD_REQUEST。
// Python: work_mode.py resolve_request_work_mode。返回 (mode, errCode)。
func ResolveRequestWorkMode(params map[string]any, channelID string) (string, string) {
	if params == nil {
		return DefaultWorkModeForChannel(channelID), ""
	}
	raw, present := params["work_mode"]
	if !present {
		return DefaultWorkModeForChannel(channelID), ""
	}
	if raw == nil {
		return DefaultWorkModeForChannel(channelID), ""
	}
	s, isStr := raw.(string)
	if isStr && trimLower(s) == "" {
		return DefaultWorkModeForChannel(channelID), ""
	}
	if isStr && supportedWorkModes[trimLower(s)] {
		return trimLower(s), ""
	}
	return "", "BAD_REQUEST"
}

// ResolveSessionWorkModeParams 为 session.create 归一化 project_id / project_dir / work_mode。
// Python: work_mode.py resolve_session_work_mode_params（:106-191）
func ResolveSessionWorkModeParams(params map[string]any, channelID string) SessionWorkModeParams {
	hasExplicitWorkMode := false
	if rawWorkMode, ok := params["work_mode"]; ok {
		if s, isStr := rawWorkMode.(string); isStr && strings.TrimSpace(s) != "" {
			hasExplicitWorkMode = true
		}
	}
	workMode, modeError := ResolveRequestWorkMode(params, channelID)
	if modeError != "" {
		return SessionWorkModeParams{
			Error: fmt.Sprintf("invalid work_mode: %s", pythonsem.PyRepr(params["work_mode"])),
			Code:  modeError,
		}
	}
	projectID := ""
	if raw, ok := params["project_id"].(string); ok {
		projectID = strings.TrimSpace(raw)
	}
	projectDir := ""
	if raw, ok := params["project_dir"].(string); ok {
		projectDir = strings.TrimSpace(raw)
	}
	if projectID == "" || projectID == DefaultProjectIDWork || projectID == DefaultProjectIDCode {
		if workMode == WorkModeDesign {
			return SessionWorkModeParams{
				Error: "design sessions require a real Design project",
				Code:  "BAD_REQUEST",
			}
		}
		normalizedDefaultID := ResolveDefaultProjectID(workMode)
		if projectID == DefaultProjectIDWork {
			if hasExplicitWorkMode && workMode != DefaultWebWorkMode {
				return SessionWorkModeParams{
					Error: fmt.Sprintf("work_mode=%s conflicts with project_id=%s (expected 'work')",
						pythonsem.PyRepr(workMode), pythonsem.PyRepr(projectID)),
					Code: "BAD_REQUEST",
				}
			}
			workMode = DefaultWebWorkMode
			normalizedDefaultID = DefaultProjectIDWork
		} else if projectID == DefaultProjectIDCode {
			if hasExplicitWorkMode && workMode != DefaultTuiWorkMode {
				return SessionWorkModeParams{
					Error: fmt.Sprintf("work_mode=%s conflicts with project_id=%s (expected 'code')",
						pythonsem.PyRepr(workMode), pythonsem.PyRepr(projectID)),
					Code: "BAD_REQUEST",
				}
			}
			workMode = DefaultTuiWorkMode
			normalizedDefaultID = DefaultProjectIDCode
		}
		return SessionWorkModeParams{
			ProjectID:           normalizedDefaultID,
			ProjectDir:          projectDir,
			WorkMode:            workMode,
			HasExplicitWorkMode: hasExplicitWorkMode,
		}
	}
	return SessionWorkModeParams{
		ProjectID:           projectID,
		ProjectDir:          projectDir,
		WorkMode:            workMode,
		HasExplicitWorkMode: hasExplicitWorkMode,
	}
}

// InferLegacyProjectWorkMode 旧项目记录推断 work_mode：有合法字段用之，否则回退 "work"。
// Python: work_mode.py infer_legacy_project_work_mode。
func InferLegacyProjectWorkMode(rawProject map[string]any) string {
	if rawProject == nil {
		return DefaultWebWorkMode
	}
	return NormalizeWorkMode(rawProject["work_mode"], DefaultWebWorkMode)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trimLower 空格裁剪 + 小写（ASCII 语义，对齐 Python str.strip().lower() 的常用面）。
func trimLower(s string) string {
	return asciiLower(strings.TrimSpace(s))
}

// asciiLower 仅小写化 ASCII 字母（work_mode 取值均为 ASCII）。
func asciiLower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
