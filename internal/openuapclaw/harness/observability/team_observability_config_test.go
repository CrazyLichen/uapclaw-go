package harnessobservability

import (
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
)

// TestBuildTeamObservabilityConfig_默认值 对齐 Python team_manager build_observability_config
// （service_name="jiuwenswarm" + traces_dir 默认用户数据根/.trace）。
func TestBuildTeamObservabilityConfig_默认值(t *testing.T) {
	cfg := BuildTeamObservabilityConfig(map[string]any{})
	if cfg.ServiceName != "jiuwenswarm" {
		t.Fatalf("ServiceName = %q, want jiuwenswarm", cfg.ServiceName)
	}
	if cfg.Exporter != "otlp_grpc" || cfg.Endpoint != "http://localhost:4317" {
		t.Fatalf("exporter/endpoint 默认错误: %q %q", cfg.Exporter, cfg.Endpoint)
	}
	wantTraces := filepath.Join(workspace.WorkspaceDir(), ".trace")
	if cfg.TracesDir != wantTraces {
		t.Fatalf("TracesDir = %q, want %q", cfg.TracesDir, wantTraces)
	}
	if cfg.AttributeValueMaxLength != 10240 || cfg.MaxAttributes != 200 || cfg.FileRetentionDays != 7 {
		t.Fatalf("默认数值不符: %+v", cfg)
	}
}

// TestBuildTeamObservabilityConfig_节覆盖 team_observability 字段覆盖默认。
func TestBuildTeamObservabilityConfig_节覆盖(t *testing.T) {
	cfg := BuildTeamObservabilityConfig(map[string]any{
		"team_observability": map[string]any{
			"service_name":               "team-svc",
			"exporter":                   "file",
			"endpoint":                   "http://127.0.0.1:9",
			"sample_rate":                0.5,
			"max_attributes":             float64(300),
			"attribute_value_max_length": float64(2048),
			"redact_prompts":             true,
			"redact_completions":         true,
			"traces_dir":                 "/tmp/team-traces",
			"file_retention_days":        float64(3),
			"langfuse_public_key":        "pk",
			"langfuse_secret_key":        "sk",
		},
	})
	if cfg.ServiceName != "team-svc" || cfg.Exporter != "file" ||
		cfg.Endpoint != "http://127.0.0.1:9" || cfg.TracesDir != "/tmp/team-traces" {
		t.Fatalf("节覆盖失败: %+v", cfg)
	}
	if cfg.SampleRate != 0.5 || cfg.MaxAttributes != 300 ||
		cfg.AttributeValueMaxLength != 2048 || cfg.FileRetentionDays != 3 {
		t.Fatalf("数值覆盖失败: %+v", cfg)
	}
	if !cfg.RedactPrompts || !cfg.RedactCompletions ||
		cfg.LangfusePublicKey != "pk" || cfg.LangfuseSecretKey != "sk" {
		t.Fatalf("布尔/密钥覆盖失败: %+v", cfg)
	}
}
