// Package config 内 subagent_runtime.go：常驻子代理 runtime 开关读取。
//
// 对应 Python 代码：jiuwenswarm/common/config.py:425-431（is_subagent_runtime_enabled）
package config

// ──────────────────────────── 导出函数 ────────────────────────────

// IsSubagentRuntimeEnabled 返回 react.subagent_runtime.enabled 开关。
// react / subagent_runtime 缺失或非 dict 时返回 false；enabled 按 Python bool() 语义转换。
// Python: is_subagent_runtime_enabled (config.py:425-431)
func IsSubagentRuntimeEnabled(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	reactCfg, ok := cfg["react"].(map[string]any)
	if !ok {
		return false
	}
	runtimeCfg, ok := reactCfg["subagent_runtime"].(map[string]any)
	if !ok {
		return false
	}
	return isTruthyValue(runtimeCfg["enabled"])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isTruthyValue 按 Python bool(value) 语义判断配置值真假。
func isTruthyValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}
