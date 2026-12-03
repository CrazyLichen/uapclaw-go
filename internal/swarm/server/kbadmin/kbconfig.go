package kbadmin

import (
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
)

// ──────────────────────────── 常量 ────────────────────────────

// 默认值常量（spec §1：上限无配置回退 50MiB；chunker 默认对齐 13.x 文本切分基线）
const (
	// defaultMaxFileMB 默认单文件上限（MB）
	defaultMaxFileMB = 50
	// defaultChunkerType 默认切分策略（31.5b WeKnora 对齐：auto=文档画像自适应，
	// 合法值 auto/heading/heuristic/recursive/legacy；旧值 text/char 兼容映射 legacy）
	defaultChunkerType = "auto"
	// defaultChunkerChunkSize 默认块大小（WeKnora chunking 包 DefaultChunkSize 对齐）
	defaultChunkerChunkSize = 512
	// defaultChunkerChunkOverlap 默认块重叠（DefaultChunkOverlap 对齐，约 15%）
	defaultChunkerChunkOverlap = 80
	// defaultQuestionCount 每 chunk 生成问题数默认（WK question_count 对齐）
	defaultQuestionCount = 3
	// defaultQuestionCountMax 生成问题数上限（WK 上限 10）
	defaultQuestionCountMax = 10
	// defaultRetrievalIndexType 默认检索模式（30.6c 拍板：hybrid=向量+bm25，
	// chroma_bleve/sqlite 组合存储均真支持，为通用文本库当前最优默认）
	defaultRetrievalIndexType = "hybrid"
	// defaultRetrievalTopK 默认召回量（31.5h 对齐 WeKnora embedding_top_k=30：
	// 大召回粗筛 + rerank 精排兜底，替代小召回高阈值）
	defaultRetrievalTopK = 30
	// 默认三层阈值（31.5h 对齐 WeKnora：vector_threshold 0.2 / keyword_threshold
	// 0.3 / rerank_threshold 0.3——召回层低阈值粗筛，rerank 层精度闸门）
	defaultVectorThreshold  = 0.2
	defaultKeywordThreshold = 0.3
	defaultRerankThreshold  = 0.3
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
	// Rerank 重排序 per-KB 配置（31.5a 拍板 8：per-KB 显式 > 全局默认 > 未配置不启用）
	Rerank RerankConfig `json:"rerank"`
}

// RerankConfig per-KB rerank 配置（与 EmbeddingEndpointConfig 同构；空段回落全局默认）
type RerankConfig struct {
	// APIKey API 密钥
	APIKey string `json:"api_key"`
	// BaseURL 服务端点地址
	BaseURL string `json:"base_url"`
	// Model 模型名称
	Model string `json:"model"`
}

// ParseOption ParseKBConfig 可选项（注入全局默认回落源）
type ParseOption func(*parseOptions)

// parseOptions ParseKBConfig 内部选项
type parseOptions struct {
	globalEmbed  config.GlobalEndpoint
	globalRerank config.GlobalEndpoint
	globalSet    bool
}

// WithGlobalEndpoint 注入全局 embed/rerank 默认（31.5a：per-KB 未配时回落）
func WithGlobalEndpoint(embed, rerank config.GlobalEndpoint) ParseOption {
	return func(o *parseOptions) {
		o.globalEmbed = embed
		o.globalRerank = rerank
		o.globalSet = true
	}
}

// ResolveRerankEnabled 三项配齐即启用 rerank（31.5a 拍板 8：无开关概念，配置存在性即开关）
func ResolveRerankEnabled(r RerankConfig) bool {
	return r.APIKey != "" && r.BaseURL != "" && r.Model != ""
}

// RetrievalDefaults 检索默认参数（30.6b spec §3：KB config 级默认，请求级可覆盖）
type RetrievalDefaults struct {
	// TopK 检索默认条数（0 = 内部回落 30，31.5h 对齐 WeKnora embedding_top_k）
	TopK int `json:"top_k"`
	// ScoreThreshold 相似度阈值（nil = 不限制）。31.5h 兼容字段：显式配置时
	// 映射为 VectorThreshold（其语义本就是 hybrid 向量腿余弦阈值），新配置
	// 建议直接用 retrieval.vector_threshold
	ScoreThreshold *float64 `json:"score_threshold"`
	// VectorThreshold 向量腿余弦阈值（nil = 默认 0.2，WeKnora 对齐）
	VectorThreshold *float64 `json:"vector_threshold"`
	// KeywordThreshold 关键词腿阈值（-bm25 归一分，nil = 默认 0.3，WeKnora 对齐）
	KeywordThreshold *float64 `json:"keyword_threshold"`
	// RerankThreshold rerank 精排阈值（nil = 默认 0.3，WeKnora 对齐；rerank
	// 启用时生效）
	RerankThreshold *float64 `json:"rerank_threshold"`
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
	// EnableParentChild 父子分块开关（31.5c：子块检索、父块回答——WeKnora
	// enable_parent_child 对齐；子块大小=ChunkSize，父块=ParentChunkSize）
	EnableParentChild bool `json:"enable_parent_child"`
	// ParentChunkSize 父块大小（0=4096 对齐 WeKnora 默认）
	ParentChunkSize int `json:"parent_chunk_size,omitempty"`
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

// floatPtr 浮点指针助手（31.5h 三层阈值默认值构造）
func floatPtr(v float64) *float64 { return &v }

// resolveVectorThreshold 生效向量腿阈值：显式 vector_threshold > 兼容
// score_threshold > 默认 0.2（nil 返回 nil 表示不限制）
func (r RetrievalDefaults) resolveVectorThreshold() *float64 {
	switch {
	case r.VectorThreshold != nil:
		return r.VectorThreshold
	case r.ScoreThreshold != nil:
		return r.ScoreThreshold
	default:
		return floatPtr(defaultVectorThreshold)
	}
}

// ParseKBConfig 解析 config_json；空/坏 JSON 回退默认（防御性：坏配置不让管理面挂死）。
// opts 可注入全局 embed/rerank 默认（31.5a：per-KB 未配项逐项回落）。
func ParseKBConfig(raw string, opts ...ParseOption) KBConfig {
	o := &parseOptions{}
	for _, fn := range opts {
		fn(o)
	}
	// 31.5a：未显式注入全局默认时自动读取 config.yaml 顶层段（单一解析点，
	// 全部调用方——factory/worker/doc_upload——自动获得 per-KB 未配回落）
	if !o.globalSet {
		o.globalEmbed = config.GetGlobalEmbed()
		o.globalRerank = config.GetGlobalRerank()
		o.globalSet = true
	}
	cfg := KBConfig{
		MaxFileMB: defaultMaxFileMB,
		Chunker: ChunkerConfig{Type: defaultChunkerType,
			ChunkSize: defaultChunkerChunkSize, ChunkOverlap: defaultChunkerChunkOverlap},
		Enhance: EnhanceConfig{Enabled: true, QuestionCount: defaultQuestionCount},
		Retrieval: RetrievalDefaults{IndexType: defaultRetrievalIndexType,
			UseGeneratedQuestions: boolPtr(true),
			VectorThreshold:       floatPtr(defaultVectorThreshold),
			KeywordThreshold:      floatPtr(defaultKeywordThreshold),
			RerankThreshold:       floatPtr(defaultRerankThreshold)},
	}
	if raw == "" {
		return applyGlobalFallback(cfg, o)
	}
	var parsed KBConfig
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return applyGlobalFallback(cfg, o)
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
	// 31.5c：父子分块开关/父块大小（显式配置才生效；false 缺省=关闭）
	cfg.Chunker.EnableParentChild = parsed.Chunker.EnableParentChild
	if parsed.Chunker.ParentChunkSize > 0 {
		cfg.Chunker.ParentChunkSize = parsed.Chunker.ParentChunkSize
	}
	if parsed.Chunker.ChunkOverlap > 0 {
		cfg.Chunker.ChunkOverlap = parsed.Chunker.ChunkOverlap
	}
	if parsed.Embedding.Provider != "" {
		cfg.Embedding = parsed.Embedding
	}
	if parsed.Rerank != (RerankConfig{}) {
		cfg.Rerank = parsed.Rerank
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
	if parsed.Retrieval.VectorThreshold != nil {
		cfg.Retrieval.VectorThreshold = parsed.Retrieval.VectorThreshold
	}
	if parsed.Retrieval.KeywordThreshold != nil {
		cfg.Retrieval.KeywordThreshold = parsed.Retrieval.KeywordThreshold
	}
	if parsed.Retrieval.RerankThreshold != nil {
		cfg.Retrieval.RerankThreshold = parsed.Retrieval.RerankThreshold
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
			Chunker *struct {
				// ChunkOverlap 指针探针：显式 0（整单不切，31.5 历史工单库）与未配回落默认的区分
				ChunkOverlap *int `json:"chunk_overlap"`
			} `json:"chunker"`
		}
		if json.Unmarshal([]byte(raw), &probe) == nil {
			if probe.Chunker != nil && probe.Chunker.ChunkOverlap != nil {
				cfg.Chunker.ChunkOverlap = *probe.Chunker.ChunkOverlap
			}
			if probe.Enhance != nil {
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
	}
	// rerank/embedding 段：31.5a 双层配置——per-KB 显式 > 全局默认（逐项回落）
	return applyGlobalFallback(cfg, o)
}

// applyGlobalFallback per-KB 未配项逐项回落全局默认（31.5a 拍板 8）。
func applyGlobalFallback(cfg KBConfig, o *parseOptions) KBConfig {
	if !o.globalSet {
		return cfg
	}
	if cfg.Embedding.APIKey == "" {
		cfg.Embedding.APIKey = o.globalEmbed.APIKey
	}
	if cfg.Embedding.BaseURL == "" {
		cfg.Embedding.BaseURL = o.globalEmbed.BaseURL
	}
	if cfg.Embedding.ModelName == "" {
		cfg.Embedding.ModelName = o.globalEmbed.Model
	}
	if cfg.Rerank.APIKey == "" {
		cfg.Rerank.APIKey = o.globalRerank.APIKey
	}
	if cfg.Rerank.BaseURL == "" {
		cfg.Rerank.BaseURL = o.globalRerank.BaseURL
	}
	if cfg.Rerank.Model == "" {
		cfg.Rerank.Model = o.globalRerank.Model
	}
	return cfg
}
