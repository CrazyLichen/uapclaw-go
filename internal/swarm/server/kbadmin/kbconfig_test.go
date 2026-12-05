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

// TestParseKBConfig_Enhance段（31.5m 改版）：enhance 从库配置摘除——config_json
// 中残留 enhance 键被忽略；运行时配置由文档级覆盖驱动（worker/regenerate 消费）。
func TestParseKBConfig_Enhance段(t *testing.T) {
	// 空配置：无 enhance 概念（字段已从 KBConfig 摘除），chunker 默认不变
	cfg := ParseKBConfig("")
	if cfg.Chunker.Type != defaultChunkerType || cfg.Chunker.ChunkSize != defaultChunkerChunkSize {
		t.Fatalf("chunker 默认不符: %+v", cfg.Chunker)
	}
	// 残留 enhance/retrieval 键加载不报错、不影响默认
	cfg2 := ParseKBConfig(`{"enhance":{"model":"glm-flash","question_count":99,"enabled":true}}`)
	if cfg2.Chunker.Type != defaultChunkerType {
		t.Fatalf("残留键应被忽略: %+v", cfg2)
	}
}

// TestParseKBConfig_Retrieval段（31.5m 改版）：检索段从库配置摘除——残留键
// 忽略，代码默认见 resolvedRetrievalDefaults。
func TestParseKBConfig_Retrieval段(t *testing.T) {
	cfg := ParseKBConfig(`{"retrieval":{"top_k":8,"score_threshold":0.42,"index_type":"hybrid","use_generated_questions":false}}`)
	if cfg.Chunker.ChunkSize != defaultChunkerChunkSize {
		t.Fatalf("残留 retrieval 键应被忽略: %+v", cfg)
	}
	// 坏 JSON 回落默认
	cfg3 := ParseKBConfig("{bad")
	if cfg3.Chunker.Type != defaultChunkerType {
		t.Fatalf("坏 JSON 应回落默认")
	}
}
