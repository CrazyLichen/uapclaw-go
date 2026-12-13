package langfuseproj

import "testing"

// TestExporterConfig_字段语义 校验契约类型字段可赋值且零值语义明确
// （IngestionVersion 零值由消费方兜底为 4，见 exporters.ProjectLangfuseAttributes）。
func TestExporterConfig_字段语义(t *testing.T) {
	cfg := ExporterConfig{}
	if cfg.IngestionVersion != 0 {
		t.Errorf("零值 IngestionVersion 应为 0（由消费方兜底），实际 %d", cfg.IngestionVersion)
	}
	if cfg.LegacyPromptProjection {
		t.Error("零值 LegacyPromptProjection 应为 false")
	}
	cfg.IngestionVersion = 4
	cfg.LegacyPromptProjection = true
	if cfg.IngestionVersion != 4 || !cfg.LegacyPromptProjection {
		t.Error("字段赋值失败")
	}

	params := ExporterParams{PublicKey: "pk", SecretKey: "sk", IngestionVersion: 4}
	if params.PublicKey != "pk" || params.SecretKey != "sk" {
		t.Error("ExporterParams 字段赋值失败")
	}
	if params.LegacyPromptProjection {
		t.Error("ExporterParams 零值 LegacyPromptProjection 应为 false")
	}
}
