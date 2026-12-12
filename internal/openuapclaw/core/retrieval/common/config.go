package common

import (
	"fmt"
	"regexp"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 结构体 ────────────────────────────

// IndexConfig 索引配置。
// Python: openjiuwen/core/retrieval/common/config.py (IndexConfig)
type IndexConfig struct {
	// IndexName 索引名称（必填）
	IndexName string
	// IndexType 索引类型，取值 IndexTypeHybrid / IndexTypeBM25 / IndexTypeVector
	IndexType IndexTypeKind
	// UseCaptionForImages 为 true 时，图片分块仅用文本/标题嵌入（纯文本路径）
	UseCaptionForImages bool
}

// KnowledgeBaseConfig 知识库配置。
// Python: openjiuwen/core/retrieval/common/config.py (KnowledgeBaseConfig)
type KnowledgeBaseConfig struct {
	// KBID 知识库标识（必填）
	KBID string
	// IndexType 索引类型，取值 IndexTypeHybrid / IndexTypeBM25 / IndexTypeVector
	IndexType IndexTypeKind
	// UseGraph 是否使用图索引
	UseGraph bool
	// ChunkSize 分块大小
	ChunkSize int
	// ChunkOverlap 分块重叠
	ChunkOverlap int
	// UseCaptionForImages 为 true 时，图片分块仅用文本/标题嵌入
	UseCaptionForImages bool
	// Rerank rerank 精排端点（KB 检索编排层阶段，31.5a）。nil/配不齐 = 跳过——
	// 无开关概念，配置存在性即开关（spec 2026-12-05 拍板 8）
	Rerank *RerankEndpoint
}

// RerankEndpoint rerank 精排服务端点（OpenAI 兼容 /rerank 协议，31.5a）。
// Python 基线检索链无此阶段：新增能力域，偏差登记见 31.5 spec §6。
type RerankEndpoint struct {
	// APIKey API 密钥
	APIKey string
	// BaseURL API 地址
	BaseURL string
	// Model 模型名称
	Model string
	// Threshold rerank 精排阈值（31.5h WeKnora rerank_threshold 对齐；nil =
	// 不过滤。rerank 分数有绝对相关性语义，此层是精度闸门）
	Threshold *float64
}

// Enabled 三项配齐判定（配齐即启用）
func (e *RerankEndpoint) Enabled() bool {
	return e != nil && e.APIKey != "" && e.BaseURL != "" && e.Model != ""
}

// RetrievalConfig 检索配置。
// Python: openjiuwen/core/retrieval/common/config.py (RetrievalConfig)
type RetrievalConfig struct {
	// TopK 返回结果数量
	TopK int
	// ScoreThreshold 分数阈值，nil 表示不限制
	ScoreThreshold *float64
	// RerankTopK rerank 后最大返回条数（31.5w 对齐 WeKnora
	// types/retrieval_config.go RerankTopK，default:10；0 = 不截断）
	RerankTopK int
	// EnableQueryExpansion 查询扩展兜底开关（31.5w 编排下沉：首轮召回不足
	// 时变体走关键词路补召回，对齐 WeKnora runQueryExpansion；代码默认关闭，
	// 调用方按 resolvedRetrievalDefaults 开启）
	EnableQueryExpansion bool
	// SparseScoreThreshold 混合检索关键词腿融合前阈值（31.5i WeKnora
	// keyword_threshold 对齐；Go 私有扩展，Python RetrievalConfig 无对应字段
	// ——spec 30.3 §12 偏差登记）
	SparseScoreThreshold *float64
	// UseGraph 是否使用图检索，nil 表示使用默认配置
	UseGraph *bool
	// Agentic 是否使用 Agentic 检索
	Agentic bool
	// UseGeneratedQuestions 生成问题召回开关（2026-12-10 gq 换回正文语义：
	// nil/true=gq 命中归并为正文行；false=旧行为直接过滤 gq 行）
	UseGeneratedQuestions *bool
	// ParentExpansion 父块回捞展开开关（nil/true=默认展开——命中正文替换为
	// 父块全文供 LLM 渲染，原子块正文保留 metadata["child_text"] 供检索面
	// 呈现子块；false=保持子块正文不回捞。2026-12-18 用户拍板二改：检索测试
	// 面同样走父块渲染（WithAnswer），不再关闭展开）
	ParentExpansion *bool
	// GraphExpansion 是否启用图扩展
	GraphExpansion bool
	// GraphStrategy 图扩展策略名（2026-12-11 LightRAG 复刻 spec §三：
	// "beam"=13.23 现状默认（空串同）/"one_hop"=LightRAG 一跳扩展复刻；
	// 未知值在 retriever 工厂内报错不静默回退）。kbadmin config_json
	// retrieval 段 graph_strategy 键透传
	GraphStrategy string
	// GraphKeywordExtraction OneHop 关键词抽取 LLM 开关（2026-12-12 拍板：
	// 默认 false=查询原文嵌入直查；config_json graph_keyword_extraction 键
	// 透传；仅 one_hop 策略消费）
	GraphKeywordExtraction bool
	// Filters 元数据过滤条件
	Filters map[string]any
}

// VectorStoreConfig 向量存储配置。
// Python: openjiuwen/core/retrieval/common/config.py (VectorStoreConfig)
type VectorStoreConfig struct {
	// StoreProvider 向量存储提供商
	StoreProvider StoreType
	// DatabaseName 数据库名称（仅字母数字下划线）
	DatabaseName string
	// CollectionName 集合名称（必填）
	CollectionName string
	// DistanceMetric 距离度量方式
	DistanceMetric DistanceMetricKind
}

// ──────────────────────────── 枚举 ────────────────────────────

// IndexTypeKind 索引类型，对齐 Python Literal["hybrid", "bm25", "vector"]。
type IndexTypeKind string

// StoreType 向量存储提供商类型，对齐 Python StoreType 枚举。
type StoreType string

// DistanceMetricKind 距离度量方式，对齐 Python Literal["cosine", "euclidean", "dot"]。
type DistanceMetricKind string

// ──────────────────────────── 常量 ────────────────────────────

const (
	// IndexTypeHybrid 混合索引（BM25 + 向量）
	IndexTypeHybrid IndexTypeKind = "hybrid"
	// IndexTypeBM25 BM25 稀疏索引
	IndexTypeBM25 IndexTypeKind = "bm25"
	// IndexTypeVector 向量索引
	IndexTypeVector IndexTypeKind = "vector"
)

const (
	// StoreTypeMilvus Milvus 向量库
	StoreTypeMilvus StoreType = "milvus"
	// StoreTypeChroma ChromaDB 向量库
	StoreTypeChroma StoreType = "chroma"
	// StoreTypePGVector PGVector 向量库
	StoreTypePGVector StoreType = "pgvector"
	// StoreTypeSqlite SQLite 向量库（Go 侧私有 provider，spec D-25-7：
	// 上游无此类型；FTS5 bm25 + sqlite-vec dense；回收条件见 spec）
	StoreTypeSqlite StoreType = "sqlite"
)

const (
	// DistanceMetricCosine 余弦距离（默认）
	DistanceMetricCosine DistanceMetricKind = "cosine"
	// DistanceMetricEuclidean 欧几里得距离
	DistanceMetricEuclidean DistanceMetricKind = "euclidean"
	// DistanceMetricDot 点积距离
	DistanceMetricDot DistanceMetricKind = "dot"
)

// 重导出类型，对齐 Python config.py __all__
// 注意：EmbeddingConfig 在 retrieval/embedding 中，import 会形成循环依赖，
// 因此不在 common 包重导出，使用方应直接 import retrieval/embedding。

// RerankerConfig 重排序模型配置。
// 重导出自 foundation/store/reranker，对齐 Python config.py __all__。
type RerankerConfig = reranker.RerankerConfig

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// validIndexTypeKinds 有效的索引类型集合
	validIndexTypeKinds = map[IndexTypeKind]bool{
		IndexTypeHybrid: true,
		IndexTypeBM25:   true,
		IndexTypeVector: true,
	}
	// validStoreTypes 有效的存储类型集合
	validStoreTypes = map[StoreType]bool{
		StoreTypeMilvus:   true,
		StoreTypeChroma:   true,
		StoreTypePGVector: true,
		StoreTypeSqlite:   true, // Go 侧私有 provider（spec D-25-7）
	}
	// validDistanceMetrics 有效的距离度量集合
	validDistanceMetrics = map[DistanceMetricKind]bool{
		DistanceMetricCosine:    true,
		DistanceMetricEuclidean: true,
		DistanceMetricDot:       true,
	}
	// dbNamePattern 数据库名称正则，仅允许字母数字下划线
	dbNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]*$`)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDefaultIndexConfig 创建默认索引配置。
// Python: IndexConfig(index_name=..., index_type="hybrid", use_caption_for_images=False)
func NewDefaultIndexConfig(indexName string) *IndexConfig {
	return &IndexConfig{
		IndexName:           indexName,
		IndexType:           IndexTypeHybrid,
		UseCaptionForImages: false,
	}
}

// NewDefaultKnowledgeBaseConfig 创建默认知识库配置。
// Python: KnowledgeBaseConfig(kb_id=..., index_type="hybrid", use_graph=False, chunk_size=512, chunk_overlap=50, use_caption_for_images=False)
func NewDefaultKnowledgeBaseConfig(kbID string) *KnowledgeBaseConfig {
	return &KnowledgeBaseConfig{
		KBID:                kbID,
		IndexType:           IndexTypeHybrid,
		UseGraph:            false,
		ChunkSize:           512,
		ChunkOverlap:        50,
		UseCaptionForImages: false,
	}
}

// NewDefaultRetrievalConfig 创建默认检索配置。
// Python: RetrievalConfig(top_k=5, score_threshold=None, use_graph=None, agentic=False, graph_expansion=False, filters=None)
func NewDefaultRetrievalConfig() *RetrievalConfig {
	return &RetrievalConfig{
		TopK:           5,
		ScoreThreshold: nil,
		UseGraph:       nil,
		Agentic:        false,
		GraphExpansion: false,
		Filters:        nil,
	}
}

// Validate 校验 IndexConfig 字段。
func (c *IndexConfig) Validate() error {
	if c.IndexName == "" {
		return exception.BuildError(
			exception.StatusRetrievalIndexingPathNotFound,
			exception.WithParam("error_msg", "索引名称不能为空"),
		)
	}
	return validateIndexTypeKind(c.IndexType)
}

// Validate 校验 KnowledgeBaseConfig 字段。
func (c *KnowledgeBaseConfig) Validate() error {
	if c.KBID == "" {
		return exception.BuildError(
			exception.StatusRetrievalIndexingPathNotFound,
			exception.WithParam("error_msg", "知识库标识不能为空"),
		)
	}
	return validateIndexTypeKind(c.IndexType)
}

// Validate 校验 RetrievalConfig 字段。
func (c *RetrievalConfig) Validate() error {
	return nil
}

// Validate 校验 VectorStoreConfig 字段。
func (c *VectorStoreConfig) Validate() error {
	if err := validateStoreType(c.StoreProvider); err != nil {
		return err
	}
	if c.CollectionName == "" {
		return exception.BuildError(
			exception.StatusRetrievalIndexingPathNotFound,
			exception.WithParam("error_msg", "集合名称不能为空"),
		)
	}
	if err := validateDatabaseName(c.DatabaseName); err != nil {
		return err
	}
	// M-01: 对齐 Python Field(default="cosine")——空值视为默认 cosine，
	// 避免零值构造的 config 因 DistanceMetric="" 校验失败
	dm := c.DistanceMetric
	if dm == "" {
		dm = DistanceMetricCosine
	}
	return validateDistanceMetricKind(dm)
}

// IsValidIndexType 判断索引类型是否为合法枚举值。
// 供「需要自己决定错误码」的调用方复用：例如 ConfigManager 加载配置文件时
// 应报 155511（配置非法）而不是 validateIndexTypeKind 的「索引构建」错误码。
// 与 validateIndexTypeKind 共用 validIndexTypeKinds 单一真源，避免合法类型
// 清单在多处字面量不同步。
func IsValidIndexType(kind IndexTypeKind) bool {
	return validIndexTypeKinds[kind]
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validateIndexTypeKind 校验索引类型是否有效。
func validateIndexTypeKind(kind IndexTypeKind) error {
	if !validIndexTypeKinds[kind] {
		return exception.BuildError(
			exception.StatusRetrievalIndexingVectorFieldInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("无效的索引类型: %s，可选值: hybrid, bm25, vector", kind)),
		)
	}
	return nil
}

// validateStoreType 校验存储类型是否有效。
func validateStoreType(st StoreType) error {
	if !validStoreTypes[st] {
		return exception.BuildError(
			exception.StatusRetrievalIndexingVectorFieldInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("无效的存储类型: %s，可选值: milvus, chroma, pgvector", st)),
		)
	}
	return nil
}

// validateDistanceMetricKind 校验距离度量是否有效。
func validateDistanceMetricKind(dm DistanceMetricKind) error {
	if !validDistanceMetrics[dm] {
		return exception.BuildError(
			exception.StatusRetrievalIndexingVectorFieldInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("无效的距离度量: %s，可选值: cosine, euclidean, dot", dm)),
		)
	}
	return nil
}

// validateDatabaseName 校验数据库名称是否合法（仅字母数字下划线）。
func validateDatabaseName(name string) error {
	if name != "" && !dbNamePattern.MatchString(name) {
		return exception.BuildError(
			exception.StatusRetrievalIndexingVectorFieldInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("数据库名称含非法字符: %s，仅允许字母数字下划线", name)),
		)
	}
	return nil
}
