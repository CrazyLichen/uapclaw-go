package kbadmin

import "testing"

func TestParseKBConfig_默认值(t *testing.T) {
	cfg := ParseKBConfig("")
	if cfg.MaxFileMB != 256 {
		t.Fatalf("默认上限应 256MB, got %d", cfg.MaxFileMB)
	}
	// 2026-12-19 拍板：解析默认对齐 WeKnora——auto/512/80、父子分块
	// 默认开（父块 4096）、图像描述默认显式关
	if cfg.Chunker.Type != "auto" || cfg.Chunker.ChunkSize != 512 || cfg.Chunker.ChunkOverlap != 80 {
		t.Fatalf("默认 chunker 配置不符: %+v", cfg.Chunker)
	}
	if !cfg.Chunker.EnableParentChild || cfg.Chunker.ParentChunkSize != 4096 {
		t.Fatalf("父子分块默认应开且父块 4096: %+v", cfg.Chunker)
	}
	if cfg.ImageCaption == nil || cfg.ImageCaption.Enabled {
		t.Fatalf("图像描述默认应显式关闭: %+v", cfg.ImageCaption)
	}
}

// TestParseKBConfig_父子分块显式覆盖（2026-12-29）：默认开 + 指针探针区分
// 显式 false 与段缺省
func TestParseKBConfig_父子分块显式覆盖(t *testing.T) {
	// 显式 false：探针取到显式值，覆盖默认 true
	cfg := ParseKBConfig(`{"chunker":{"enable_parent_child":false}}`)
	if cfg.Chunker.EnableParentChild {
		t.Fatalf("显式 false 应关闭父子分块: %+v", cfg.Chunker)
	}
	// 显式 true + 自定义父块大小
	cfg2 := ParseKBConfig(`{"chunker":{"enable_parent_child":true,"parent_chunk_size":2048}}`)
	if !cfg2.Chunker.EnableParentChild || cfg2.Chunker.ParentChunkSize != 2048 {
		t.Fatalf("显式配置应生效: %+v", cfg2.Chunker)
	}
	// chunker 段无 enable_parent_child 键 → 保持默认开
	cfg3 := ParseKBConfig(`{"chunker":{"type":"text","chunk_size":512}}`)
	if !cfg3.Chunker.EnableParentChild {
		t.Fatalf("段缺省应保持默认开: %+v", cfg3.Chunker)
	}
}

// TestParseKBConfig_图像描述显式覆盖（2026-12-29）：默认显式关，显式 true 才启用
func TestParseKBConfig_图像描述显式覆盖(t *testing.T) {
	cfg := ParseKBConfig(`{"image_caption":{"enabled":true,"model":"vlm-1"}}`)
	if cfg.ImageCaption == nil || !cfg.ImageCaption.Enabled || cfg.ImageCaption.Model != "vlm-1" {
		t.Fatalf("显式开启应生效: %+v", cfg.ImageCaption)
	}
	// 段缺省 → 默认关（坏 JSON 同样回落默认关）
	cfg2 := ParseKBConfig("{bad json")
	if cfg2.ImageCaption == nil || cfg2.ImageCaption.Enabled {
		t.Fatalf("坏 JSON 应回落默认关: %+v", cfg2.ImageCaption)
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
	if cfg.MaxFileMB != 256 {
		t.Fatalf("坏 JSON 应回退默认(256MB), got %+v", cfg)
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
