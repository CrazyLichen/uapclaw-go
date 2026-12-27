// Package config 内 team_observability.go：团队可观测性配置节读取。
//
// 对应 Python 代码：
//   - jiuwenswarm/agents/harness/team/team_manager.py:162
//     （config.get("team_observability", {}) or {} 与 enabled 门控）
package config

// TeamObservabilityConfig 返回 team_observability 配置节（非 dict 返回空 map）。
// Python: team_manager.py sync_team_observability 的 cfg 取值。
func TeamObservabilityConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	section, ok := cfg["team_observability"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return section
}

// TeamObservabilityEnabled 返回 team_observability.enabled 开关。
// Python: bool(cfg.get("enabled", False))（team_manager.py:171）——缺省关闭。
func TeamObservabilityEnabled(cfg map[string]any) bool {
	return TeamObservabilityConfig(cfg)["enabled"] == true
}
