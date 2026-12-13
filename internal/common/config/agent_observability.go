// Package config 内 agent_observability.go：单 agent 可观测性配置节读取。
//
// 对应 Python 代码：
//   - jiuwenswarm/common/config.py:384-403（_get_ttse_config / get_ttse_enabled）
//   - jiuwenswarm/agents/harness/agent_observability.py（cfg 读取：节 getter 与
//     enabled 开关；映射到 SDK 结构体在 harness/observability 层，同 Python
//     observability_runtime.build_observability_config 的分层）
package config

// ──────────────────────────── 导出函数 ────────────────────────────

// AgentObservabilityConfig 返回 agent_observability 配置节（非 dict 返回空 map）。
// Python: agent_observability.py `_sync_agent_observability_locked` 的
// `config.get("agent_observability", {}) or {}`（agent_observability.py:157）。
func AgentObservabilityConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	section, ok := cfg["agent_observability"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return section
}

// AgentObservabilityEnabled 返回 agent_observability.enabled 开关。
// Python: `bool(cfg.get("enabled", False))`（agent_observability.py:163）——
// 出厂 false，缺省未设置即关。
func AgentObservabilityEnabled(cfg map[string]any) bool {
	return AgentObservabilityConfig(cfg)["enabled"] == true
}

// TtseConfig 返回 TTSE（FACT/TIP）配置块。
// Python: _get_ttse_config (config.py:384-394)——先读 react.ttse，
// 再读顶层 ttse。
func TtseConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	if react, ok := cfg["react"].(map[string]any); ok {
		if ttse, ok := react["ttse"].(map[string]any); ok {
			return ttse
		}
	}
	if ttse, ok := cfg["ttse"].(map[string]any); ok {
		return ttse
	}
	return map[string]any{}
}

// TtseEnabled 返回 TTSE rail 是否应挂载（opt-in：缺省/未设置即 false）。
// Python: get_ttse_enabled (config.py:397-403)——读 react.ttse.enabled，
// 回落顶层 ttse.enabled。
func TtseEnabled(cfg map[string]any) bool {
	return TtseConfig(cfg)["enabled"] == true
}
