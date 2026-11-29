package kbadmin

import (
	"encoding/json"
)

// ──────────────────────────── 常量 ────────────────────────────

// 默认值常量（spec §1：上限无配置回退 50MiB；chunker 默认对齐 13.x 文本切分基线）
const (
	// defaultMaxFileMB 默认单文件上限（MB）
	defaultMaxFileMB = 50
	// defaultChunkerType 默认切分器类型
	defaultChunkerType = "text"
	// defaultChunkerChunkSize 默认块大小
	defaultChunkerChunkSize = 500
	// defaultChunkerChunkOverlap 默认块重叠
	defaultChunkerChunkOverlap = 50
	// defaultQuestionCount 每 chunk 生成问题数默认（WK question_count 对齐）
	defaultQuestionCount = 3
	// defaultQuestionCountMax 生成问题数上限（WK 上限 10）
	defaultQuestionCountMax = 10
	// defaultRetrievalIndexType 默认检索模式（30.6c 拍板：hybrid=向量+bm25，
	// chroma_bleve/sqlite 组合存储均真支持，为通用文本库当前最优默认）
	defaultRetrievalIndexType = "hybrid"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBConfig kb_info.config_json 的解析结果（kbadmin 编排消费面）
type KBConfig struct {
	// MaxFileMB 单文件上限（MB），D-30-5-1 回填消费点
	MaxFileMB int `json:"max_file_mb"`
	// Chunker 切分配置
	Chunker ChunkerConfig `json:"chunker"`
	// Embedding 向量化配置，D-30-1-4 回填消费点
	Embedding EmbeddingEndpointConfig `json:"embedding"`
	// Store 向量存储 provider 配置（spec §9 分派；缺省 chroma）
	Store StoreConfig `json:"store"`
	// Enhance AI 增强配置（30.4）
	Enhance EnhanceConfig `json:"enhance"`
	// Retrieval 检索默认参数（30.6b：KB config 级默认，请求级可覆盖）
	Retrieval RetrievalDefaults `json:"retrieval"`
}

// RetrievalDefaults 检索默认参数（30.6b spec §3：KB config 级默认，请求级可覆盖）
type RetrievalDefaults struct {
	// TopK 检索默认条数（0 = 内部回落 5）
	TopK int `json:"top_k"`
	// ScoreThreshold 相似度阈值（nil = 不限制）
	ScoreThreshold *float64 `json:"score_threshold"`
	// IndexType 检索模式：vector / bm25 / hybrid（默认 vector——对齐 embedStep 既有默认）
	IndexType string `json:"index_type"`
	// UseGeneratedQuestions 生成问题召回开关（默认 true；请求级参数临时覆盖）
	UseGeneratedQuestions *bool `json:"use_generated_questions"`
	// UseGraph 图检索开关（nil = 由 KB 类型决定：graph 库 true，document 库 false——
	// 仅 graph 类型建 triple 索引，document 库无图可检索）
	UseGraph *bool `json:"use_graph"`
}

// EnhanceConfig AI 增强（extracting 后处理）配置（30.4）
type EnhanceConfig struct {
	// Model enhance 用模型（config.yaml models.defaults 条目的 alias 或 model_name；
	// 留空/未命中回落 is_default 条目——spec §5 三级匹配）
	Model string `json:"model"`
	// QuestionCount 每 chunk 生成问题数（默认 3，上限 10，0=关闭——WK QuestionGenerationConfig 对齐）
	QuestionCount int `json:"question_count"`
	// Enabled 生成问题开关（默认 true）
	Enabled bool `json:"enabled"`
}

// StoreConfig 向量存储 provider 配置
type StoreConfig struct {
	// Provider 存储类型：chroma（默认）/ sqlite / milvus
	Provider string `json:"provider"`
	// MilvusURI milvus 连接地址（provider=milvus 时必填）
	MilvusURI string `json:"milvus_uri"`
	// MilvusToken milvus 认证 token
	MilvusToken string `json:"milvus_token"`
}

// ChunkerConfig 切分器配置
type ChunkerConfig struct {
	// Type 切分器类型
	Type string `json:"type"`
	// ChunkSize 块大小
	ChunkSize int `json:"chunk_size"`
	// ChunkOverlap 块重叠
	ChunkOverlap int `json:"chunk_overlap"`
}

// EmbeddingEndpointConfig embedding 服务端点配置
type EmbeddingEndpointConfig struct {
	// Provider 提供方（openai/dashscope/vllm；缺省 openai 兼容协议）
	Provider string `json:"provider"`
	// ModelName 模型名称
	ModelName string `json:"model_name"`
	// BaseURL API 地址
	BaseURL string `json:"base_url"`
	// APIKey API 密钥
	APIKey string `json:"api_key"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// boolPtr 布尔指针助手（检索段默认值构造）
func boolPtr(v bool) *bool { return &v }

// ParseKBConfig 解析 config_json；空/坏 JSON 回退默认（防御性：坏配置不让管理面挂死）
func ParseKBConfig(raw string) KBConfig {
	cfg := KBConfig{
		MaxFileMB: defaultMaxFileMB,
		Chunker: ChunkerConfig{Type: defaultChunkerType,
			ChunkSize: defaultChunkerChunkSize, ChunkOverlap: defaultChunkerChunkOverlap},
		Enhance: EnhanceConfig{Enabled: true, QuestionCount: defaultQuestionCount},
		Retrieval: RetrievalDefaults{IndexType: defaultRetrievalIndexType,
			UseGeneratedQuestions: boolPtr(true)},
	}
	if raw == "" {
		return cfg
	}
	var parsed KBConfig
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return cfg
	}
	if parsed.MaxFileMB > 0 {
		cfg.MaxFileMB = parsed.MaxFileMB
	}
	if parsed.Chunker.Type != "" {
		cfg.Chunker.Type = parsed.Chunker.Type
	}
	if parsed.Chunker.ChunkSize > 0 {
		cfg.Chunker.ChunkSize = parsed.Chunker.ChunkSize
	}
	if parsed.Chunker.ChunkOverlap > 0 {
		cfg.Chunker.ChunkOverlap = parsed.Chunker.ChunkOverlap
	}
	if parsed.Embedding.Provider != "" {
		cfg.Embedding = parsed.Embedding
	}
	if parsed.Store.Provider != "" {
		cfg.Store = parsed.Store
	}
	if parsed.Retrieval.TopK > 0 {
		cfg.Retrieval.TopK = parsed.Retrieval.TopK
	}
	if parsed.Retrieval.ScoreThreshold != nil {
		cfg.Retrieval.ScoreThreshold = parsed.Retrieval.ScoreThreshold
	}
	if parsed.Retrieval.IndexType != "" {
		cfg.Retrieval.IndexType = parsed.Retrieval.IndexType
	}
	if parsed.Retrieval.UseGeneratedQuestions != nil {
		cfg.Retrieval.UseGeneratedQuestions = parsed.Retrieval.UseGeneratedQuestions
	}
	if parsed.Retrieval.UseGraph != nil {
		cfg.Retrieval.UseGraph = parsed.Retrieval.UseGraph
	}
	// enhance 段：JSON 显式出现才覆盖（区分"未配"与"显式 0/关闭"——用指针探针）
	if raw != "" {
		var probe struct {
			Enhance *struct {
				Model         *string `json:"model"`
				QuestionCount *int    `json:"question_count"`
				Enabled       *bool   `json:"enabled"`
			} `json:"enhance"`
		}
		if json.Unmarshal([]byte(raw), &probe) == nil && probe.Enhance != nil {
			if probe.Enhance.Model != nil {
				cfg.Enhance.Model = *probe.Enhance.Model
			}
			if probe.Enhance.Enabled != nil {
				cfg.Enhance.Enabled = *probe.Enhance.Enabled
			}
			if probe.Enhance.QuestionCount != nil {
				cfg.Enhance.QuestionCount = *probe.Enhance.QuestionCount
				if cfg.Enhance.QuestionCount > defaultQuestionCountMax {
					cfg.Enhance.QuestionCount = defaultQuestionCountMax
				}
			}
		}
	}
	return cfg
}
