package observability

import (
	"testing"
)

func TestDefaultObservabilityConfig(t *testing.T) {
	cfg := DefaultObservabilityConfig()
	if !cfg.Enabled {
		t.Error("期望 Enabled=true")
	}
	if cfg.ServiceName != "openjiuwen-agent-teams" {
		t.Errorf("期望 ServiceName=openjiuwen-agent-teams，实际 %s", cfg.ServiceName)
	}
	if cfg.Exporter != "otlp_grpc" {
		t.Errorf("期望 Exporter=otlp_grpc，实际 %s", cfg.Exporter)
	}
	if cfg.Endpoint != "http://localhost:4317" {
		t.Errorf("期望 Endpoint=http://localhost:4317，实际 %s", cfg.Endpoint)
	}
	if cfg.SampleRate != 1.0 {
		t.Errorf("期望 SampleRate=1.0，实际 %f", cfg.SampleRate)
	}
	if cfg.AttributeValueMaxLength != 8192 {
		t.Errorf("期望 AttributeValueMaxLength=8192，实际 %d", cfg.AttributeValueMaxLength)
	}
	if cfg.ExportTimeoutMs != 5000 {
		t.Errorf("期望 ExportTimeoutMs=5000，实际 %d", cfg.ExportTimeoutMs)
	}
}

func TestObservabilityConfig_自定义值(t *testing.T) {
	cfg := &ObservabilityConfig{
		Enabled:       false,
		ServiceName:   "test-service",
		Exporter:      "console",
		Endpoint:      "http://localhost:4318",
		SampleRate:    0.5,
		RedactPrompts: true,
	}
	if cfg.Enabled {
		t.Error("期望 Enabled=false")
	}
	if cfg.ServiceName != "test-service" {
		t.Errorf("期望 ServiceName=test-service，实际 %s", cfg.ServiceName)
	}
	if !cfg.RedactPrompts {
		t.Error("期望 RedactPrompts=true")
	}
}

func TestObservabilityConfig_GlobalInstrumentEnable默认关闭(t *testing.T) {
	cfg := &ObservabilityConfig{}
	if cfg.GlobalInstrumentEnable {
		t.Error("默认值必须为 false（对齐 config.py:89）")
	}
	if DefaultObservabilityConfig().GlobalInstrumentEnable {
		t.Error("默认配置必须为 false")
	}
}

func TestDefaultObservabilityConfig_FileLangfuseDefaults(t *testing.T) {
	cfg := DefaultObservabilityConfig()
	if cfg.LangfuseIngestionVersion != 4 {
		t.Errorf("期望 LangfuseIngestionVersion=4，实际 %d", cfg.LangfuseIngestionVersion)
	}
	if cfg.LangfuseLegacyPromptProjection {
		t.Error("期望 LangfuseLegacyPromptProjection=false")
	}
	if cfg.LangfusePublicKey != "" || cfg.LangfuseSecretKey != "" {
		t.Errorf("期望 Langfuse 双 key 默认为空，实际 %q/%q", cfg.LangfusePublicKey, cfg.LangfuseSecretKey)
	}
	if cfg.TracesDir != "./traces" {
		t.Errorf("期望 TracesDir=./traces，实际 %s", cfg.TracesDir)
	}
	if cfg.FileRetentionDays != 7 {
		t.Errorf("期望 FileRetentionDays=7，实际 %d", cfg.FileRetentionDays)
	}
}
