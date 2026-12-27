package harnessobservability

// observability_config.go 观测 SDK 配置装配（agent/team 共享）
// 对齐 Python jiuwenswarm/agents/harness/observability_runtime.py:23-56
// build_observability_config；dict.get 映射，backend 键告警移除。

import (
	"os"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// BuildTeamObservabilityConfig 从 config.yaml 的 team_observability 节装配
// SDK 配置（Python team_manager.py:193-197 传 service_name="jiuwenswarm"）。
func BuildTeamObservabilityConfig(cfgData map[string]any) *obs.ObservabilityConfig {
	return buildObservabilityConfigFromSection(config.TeamObservabilityConfig(cfgData), "jiuwenswarm")
}

// buildObservabilityConfigFromSection 通用节映射（Python build_observability_config）。
func buildObservabilityConfigFromSection(section map[string]any, defaultServiceName string) *obs.ObservabilityConfig {
	str := func(key, def string) string {
		if v, ok := section[key].(string); ok && v != "" {
			return v
		}
		return def
	}
	floatOf := func(key string, def float64) float64 {
		if v, ok := section[key].(float64); ok {
			return v
		}
		return def
	}
	boolOf := func(key string, def bool) bool {
		if v, ok := section[key].(bool); ok {
			return v
		}
		return def
	}
	intOf := func(key string, def int) int {
		if v, ok := section[key].(float64); ok {
			return int(v)
		}
		return def
	}
	// service_name 缺省由调用方传入（agent=jiuwenswarm-agent；team=jiuwenswarm）。
	// traces_dir 缺省用户数据根下 .trace（Python get_user_workspace_dir() / ".trace"）。
	tracesDir := str("traces_dir", "")
	if tracesDir == "" {
		tracesDir = workspace.WorkspaceDir() + string(os.PathSeparator) + ".trace"
	}
	return &obs.ObservabilityConfig{
		// enabled 强制 true：开关判定在 sync 层的 want_enabled（Python enabled=True）。
		Enabled:                 true,
		ServiceName:             str("service_name", defaultServiceName),
		Exporter:                str("exporter", "otlp_grpc"),
		Endpoint:                str("endpoint", "http://localhost:4317"),
		SampleRate:              floatOf("sample_rate", 1.0),
		MaxAttributes:           intOf("max_attributes", 200),
		RedactPrompts:           boolOf("redact_prompts", false),
		RedactCompletions:       boolOf("redact_completions", false),
		AttributeValueMaxLength: intOf("attribute_value_max_length", 10240),
		LangfusePublicKey:       str("langfuse_public_key", ""),
		LangfuseSecretKey:       str("langfuse_secret_key", ""),
		TracesDir:               tracesDir,
		FileRetentionDays:       intOf("file_retention_days", 7),
	}
}
