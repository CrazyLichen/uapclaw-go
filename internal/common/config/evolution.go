// Package config 内 evolution.go：技能演进开关读取。
//
// 对应 Python 代码：jiuwenswarm/common/config.py:317-337
// （_get_evolution_config / get_skill_evolution_enabled）
package config

// ──────────────────────────── 导出函数 ────────────────────────────

// EvolutionConfig 返回 react.evolution 配置段（非 dict 返回空 map）。
// Python: _get_evolution_config (config.py:317-328)
func EvolutionConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	reactCfg, ok := cfg["react"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	evoCfg, ok := reactCfg["evolution"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return evoCfg
}

// SkillEvolutionEnabled 返回规范化的 react.evolution.skill_evolution 开关。
// Python: get_skill_evolution_enabled (config.py:335-337)
func SkillEvolutionEnabled(cfg map[string]any) bool {
	return EvolutionConfig(cfg)["skill_evolution"] == true
}

// EvolutionReviewFeedbackMinConfidence 返回审查器驱动演进的最低置信度。
// Python: get_evolution_review_feedback_min_confidence (config.py:514-521)：
// 缺省 0.7，钳制 [0,1]，非法值回落 0.7。
func EvolutionReviewFeedbackMinConfidence(cfg map[string]any) float64 {
	raw, ok := EvolutionConfig(cfg)["review_feedback_min_confidence"]
	if !ok {
		return 0.7
	}
	switch v := raw.(type) {
	case float64:
		if v < 0.0 {
			return 0.0
		}
		if v > 1.0 {
			return 1.0
		}
		return v
	case int:
		f := float64(v)
		if f < 0.0 {
			return 0.0
		}
		if f > 1.0 {
			return 1.0
		}
		return f
	default:
		return 0.7
	}
}

// EvolutionAutoSaveEnabled 返回规范化的 react.evolution.auto_save 开关
// （纯配置读取，不落盘不读 env）。
// Python: get_evolution_auto_save_enabled (config.py:524-526)
func EvolutionAutoSaveEnabled(cfg map[string]any) bool {
	return EvolutionConfig(cfg)["auto_save"] == true
}

// ──────────────────────────── 结构体 ────────────────────────────

// MetisEvolutionSettings react.evolution.metis 段的规范化配置。
type MetisEvolutionSettings struct {
	// Enabled 是否挂载 MetisContextEvolveRail（默认 false）
	Enabled bool
	// PersistDir 快照目录（默认 ./memories/metis）
	PersistDir string
	// Threshold 执行方案触发提炼阈值（默认 3）
	Threshold int
	// InjectMemories 是否注入检索结果（默认 true）
	InjectMemories bool
	// AutoEvolve 是否自动演进（默认 true）
	AutoEvolve bool
	// UserID 记忆作用域（默认 default）
	UserID string
	// AsyncEvolution 是否后台演进（默认 true）
	AsyncEvolution bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// MetisEvolutionConfig 读取并规范化 react.evolution.metis 配置。
func MetisEvolutionConfig(cfg map[string]any) MetisEvolutionSettings {
	settings := MetisEvolutionSettings{
		Enabled:        false,
		PersistDir:     "./memories/metis",
		Threshold:      3,
		InjectMemories: true,
		AutoEvolve:     true,
		UserID:         "default",
		AsyncEvolution: true,
	}
	raw, ok := EvolutionConfig(cfg)["metis"].(map[string]any)
	if !ok || raw == nil {
		return settings
	}
	if v, ok := raw["enabled"].(bool); ok {
		settings.Enabled = v
	}
	if v, ok := raw["persist_dir"].(string); ok && v != "" {
		settings.PersistDir = v
	}
	if v, ok := raw["threshold"].(int); ok && v > 0 {
		settings.Threshold = v
	} else if v, ok := raw["threshold"].(float64); ok && v > 0 {
		settings.Threshold = int(v)
	}
	if v, ok := raw["inject_memories"].(bool); ok {
		settings.InjectMemories = v
	}
	if v, ok := raw["auto_evolve"].(bool); ok {
		settings.AutoEvolve = v
	}
	if v, ok := raw["user_id"].(string); ok && v != "" {
		settings.UserID = v
	}
	if v, ok := raw["async_evolution"].(bool); ok {
		settings.AsyncEvolution = v
	}
	return settings
}

// MetisEvolutionEnabled 返回 react.evolution.metis.enabled 开关。
func MetisEvolutionEnabled(cfg map[string]any) bool {
	return MetisEvolutionConfig(cfg).Enabled
}
