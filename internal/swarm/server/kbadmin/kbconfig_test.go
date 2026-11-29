package kbadmin

import "testing"

func TestParseKBConfig_默认值(t *testing.T) {
	cfg := ParseKBConfig("")
	if cfg.MaxFileMB != 50 {
		t.Fatalf("默认上限应 50MB, got %d", cfg.MaxFileMB)
	}
	if cfg.Chunker.Type != "text" || cfg.Chunker.ChunkSize != 500 || cfg.Chunker.ChunkOverlap != 50 {
		t.Fatalf("默认 chunker 配置不符: %+v", cfg.Chunker)
	}
}

func TestParseKBConfig_覆盖(t *testing.T) {
	cfg := ParseKBConfig(`{"max_file_mb":10,"chunker":{"type":"token","chunk_size":200,"chunk_overlap":20},
		"embedding":{"provider":"openai","model_name":"text-embedding-3-small","base_url":"http://127.0.0.1:9","api_key":"k"}}`)
	if cfg.MaxFileMB != 10 || cfg.Chunker.ChunkSize != 200 || cfg.Chunker.ChunkOverlap != 20 {
		t.Fatalf("覆盖失败: %+v", cfg)
	}
	if cfg.Embedding.Provider != "openai" || cfg.Embedding.ModelName != "text-embedding-3-small" {
		t.Fatalf("embedding 覆盖失败: %+v", cfg.Embedding)
	}
}

func TestParseKBConfig_坏JSON回退默认(t *testing.T) {
	cfg := ParseKBConfig("{bad json")
	if cfg.MaxFileMB != 50 {
		t.Fatalf("坏 JSON 应回退默认, got %+v", cfg)
	}
}

// TestParseKBConfig_Enhance段 30.4：enhance 配置默认值/钳制/显式关闭
func TestParseKBConfig_Enhance段(t *testing.T) {
	// 空配置：question_count 默认 3、enabled 默认 true
	cfg := ParseKBConfig("")
	if !cfg.Enhance.Enabled || cfg.Enhance.QuestionCount != 3 || cfg.Enhance.Model != "" {
		t.Fatalf("默认 enhance 配置不符: %+v", cfg.Enhance)
	}
	// 显式配置：count 钳制 [0,10]
	cfg2 := ParseKBConfig(`{"enhance":{"model":"glm-flash","question_count":99,"enabled":true}}`)
	if cfg2.Enhance.Model != "glm-flash" || cfg2.Enhance.QuestionCount != 10 {
		t.Fatalf("enhance 显式配置不符: %+v", cfg2.Enhance)
	}
	// 显式关闭
	cfg3 := ParseKBConfig(`{"enhance":{"enabled":false}}`)
	if cfg3.Enhance.Enabled {
		t.Fatalf("enabled=false 应保持关闭")
	}
	// 0=关闭（显式 question_count=0 落 0，不回默认 3）
	cfg4 := ParseKBConfig(`{"enhance":{"question_count":0,"enabled":true}}`)
	if cfg4.Enhance.QuestionCount != 0 {
		t.Fatalf("question_count=0 应落 0(关闭), got %d", cfg4.Enhance.QuestionCount)
	}
}
