package kbadmin

import "testing"

func TestParseKBConfig_默认值(t *testing.T) {
	cfg := ParseKBConfig("")
	if cfg.MaxFileMB != 50 {
		t.Fatalf("默认上限应 50MB, got %d", cfg.MaxFileMB)
	}
	if cfg.Chunker.Type != "auto" || cfg.Chunker.ChunkSize != 512 || cfg.Chunker.ChunkOverlap != 80 { // 31.5b：出厂策略 auto；31.5c 反馈：默认值 WeKnora 对齐 512/80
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

// TestParseKBConfig_Retrieval段 30.6b：检索默认参数默认值/覆盖
func TestParseKBConfig_Retrieval段(t *testing.T) {
	// 空配置：index_type 默认 vector、use_generated_questions 默认 true、top_k 0
	cfg := ParseKBConfig("")
	if cfg.Retrieval.IndexType != "hybrid" || cfg.Retrieval.TopK != 0 {
		t.Fatalf("默认 retrieval 配置不符: %+v", cfg.Retrieval)
	}
	if cfg.Retrieval.UseGeneratedQuestions == nil || !*cfg.Retrieval.UseGeneratedQuestions {
		t.Fatalf("use_generated_questions 应默认 true: %+v", cfg.Retrieval.UseGeneratedQuestions)
	}
	if cfg.Retrieval.ScoreThreshold != nil {
		t.Fatalf("score_threshold 应默认 nil(不限): %+v", cfg.Retrieval.ScoreThreshold)
	}
	// 显式覆盖
	th := 0.42
	cfg2 := ParseKBConfig(`{"retrieval":{"top_k":8,"score_threshold":0.42,"index_type":"hybrid","use_generated_questions":false}}`)
	if cfg2.Retrieval.TopK != 8 || cfg2.Retrieval.IndexType != "hybrid" {
		t.Fatalf("retrieval 覆盖失败: %+v", cfg2.Retrieval)
	}
	if cfg2.Retrieval.ScoreThreshold == nil || *cfg2.Retrieval.ScoreThreshold != th {
		t.Fatalf("threshold 覆盖失败: %+v", cfg2.Retrieval.ScoreThreshold)
	}
	if cfg2.Retrieval.UseGeneratedQuestions == nil || *cfg2.Retrieval.UseGeneratedQuestions {
		t.Fatalf("use_generated_questions=false 覆盖失败")
	}
	// 坏 JSON 回落默认
	cfg3 := ParseKBConfig("{bad")
	if cfg3.Retrieval.IndexType != "hybrid" {
		t.Fatalf("坏 JSON retrieval 应回落默认")
	}
}
