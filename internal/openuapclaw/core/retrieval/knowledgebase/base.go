package knowledgebase

import (
	"context"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/chunker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/extractor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/parser"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 接口 ────────────────────────────

// KnowledgeBase 知识库抽象接口（Python ABC：5 抽象 + 4 模板 + Config 访问器）。
// 5 抽象方法由 SimpleKnowledgeBase（13.27）/GraphKnowledgeBase（13.28）
// 实现；4 模板方法由 BaseKnowledgeBase 提供默认实现。
type KnowledgeBase interface {
	// AddDocuments 添加文档到知识库（抽象）
	AddDocuments(ctx context.Context, documents []reranker.Document, opts ...KBOption) ([]string, error)
	// Retrieve 检索相关文档（抽象）。config nil = 用默认值。
	Retrieve(ctx context.Context, query string, config *common.RetrievalConfig, opts ...KBOption) ([]common.RetrievalResult, error)
	// DeleteDocuments 删除文档（抽象）
	DeleteDocuments(ctx context.Context, docIDs []string, opts ...KBOption) (bool, error)
	// UpdateDocuments 更新文档（抽象）
	UpdateDocuments(ctx context.Context, documents []reranker.Document, opts ...KBOption) ([]string, error)
	// GetStatistics 获取知识库统计（抽象）
	GetStatistics(ctx context.Context) (map[string]any, error)
	// ParseFiles 解析文件列表为 Document（模板）
	ParseFiles(ctx context.Context, filePaths []string, opts ...KBOption) ([]reranker.Document, error)
	// ParseURLs 解析 URL 列表为 Document（模板）
	ParseURLs(ctx context.Context, urls []string, opts ...KBOption) ([]reranker.Document, error)
	// DeleteCollection 删除集合（模板）
	DeleteCollection(ctx context.Context, collection string) error
	// Close 关闭并释放资源（模板）
	Close() error
	// Config 返回知识库配置
	Config() common.KnowledgeBaseConfig
}

// closeable 可关闭组件的最小契约（Python close 鸭子类型的静态化替代）。
type closeable interface {
	Close() error
}

// BaseKnowledgeBase 子类嵌入的共享基座（13.10 BaseParser 先例）。
// 持有知识库的 7 大组件与配置；模板方法（ParseFiles/ParseURLs/
// DeleteCollection/Close）与配置一致性防线由基座提供，5 抽象方法
// 由 SimpleKnowledgeBase（13.27）/GraphKnowledgeBase（13.28）实现。
// Python: knowledge_base.py (KnowledgeBase 的 __init__ 部分)
type BaseKnowledgeBase struct {
	// mu 保护 SetVectorStore / SetIndexManager 的写入与 getter 读取。
	// S-05 契约（与实现一致）：Set* **仅允许在构造期或发布给其他 goroutine 之前调用**。
	// 发布之后业务方法（Retrieve/AddDocuments/GetStatistics 等）直接裸读
	// vectorStore/indexManager 以求零锁开销，运行期替换会与这些裸读构成 data race。
	// 若将来确需运行期替换，必须先把业务方法改为「方法开头快照 getter」再放开限制。
	// Python 侧靠 GIL 让 `kb.vector_store = vs` 原子生效，没有该前提，故 Go 在此
	// 显式收窄调用时机（全仓生产代码当前零 Set* 调用，仅测试覆盖）。
	mu sync.RWMutex
	// strictValidation 严格校验开关（Python strict_validation，默认 true）
	strictValidation bool
	// parentProvider 父块正文提供者（31.5c 父子分块：nil = 未启用父子语义，
	// 检索出口不做父块回捞；kbadmin 工厂装配期注入，统一检索接口内生效）
	parentProvider ParentContentProvider
	// enrichProvider 命中富化提供者（31.5r 对齐 WeKnora：向量 payload 固定
	// 键集后正文/面包屑/文档标题由台账批量回查补齐；nil = 无台账路径直通）
	enrichProvider ChunkEnrichProvider
	// config 知识库配置
	config common.KnowledgeBaseConfig
	// vectorStore 读侧组件（检索）
	vectorStore vector_store.VectorStore
	// embedModel 嵌入模型
	embedModel embedding.BaseEmbedding
	// parser 文档解析器
	parser parser.Parser
	// chunker 文本分块器
	chunker chunker.Chunker
	// extractor 信息抽取器（如三元组）
	extractor extractor.Extractor
	// indexManager 写侧组件（建索引）
	indexManager indexer.Indexer
	// llmClient LLM 客户端（agentic 检索等）
	llmClient model_clients.BaseModelClient
}

// ParentContent 父块回捞结果（正文 + 父块标识）。
type ParentContent struct {
	// ParentChunkID 父块标识（metadata parent_chunk_id 消费）
	ParentChunkID string
	// Content 父块正文
	Content string
}

// ParentContentProvider 父块正文提供者（31.5c 父子分块：子块命中 → 父块正文
// 回捞——检索接口内部统一编排，调用方差异走配置输入；kbadmin 台账实现注入）。
type ParentContentProvider interface {
	// ParentContents 批量查询子块对应的父块（无父/查无的 ID 不在返回 map 中）
	ParentContents(ctx context.Context, chunkIDs []string) map[string]ParentContent
}

// KBOptions 知识库方法选项（Python **kwargs 收纳）。
type KBOptions struct {
	// FileName ParseFiles 的 file_name 参数（空串=未设回落路径末段）
	FileName string
	// Extra 其余额外参数：ParseURLs 全量透传 parser；抽象方法子类消费
	Extra map[string]any
}

// ──────────────────────────── 枚举 ────────────────────────────
// KnowledgeBaseOption BaseKnowledgeBase 构造选项。
type KnowledgeBaseOption func(*BaseKnowledgeBase)

// KBOption 知识库方法选项。
type KBOption func(*KBOptions)

// ──────────────────────────── 常量 ────────────────────────────
// logComponent knowledgebase 包日志组件常量。
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────
// 编译期断言：BaseKnowledgeBase 满足模板方法与 Config 部分。
// （5 个抽象方法由子类实现，基座不提供默认实现；完整 KnowledgeBase 断言由
// 13.27 SimpleKnowledgeBase 承接）
var _ interface {
	ParseFiles(ctx context.Context, filePaths []string, opts ...KBOption) ([]reranker.Document, error)
	ParseURLs(ctx context.Context, urls []string, opts ...KBOption) ([]reranker.Document, error)
	DeleteCollection(ctx context.Context, collection string) error
	Close() error
	Config() common.KnowledgeBaseConfig
} = (*BaseKnowledgeBase)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewBaseKnowledgeBase 构造知识库基座。
// 构造尾部：vectorStore 与 indexManager 双非空时触发 postAssignValidation
// （对齐 Python __init__ 赋值序：index_manager 赋值时刻两者配齐触发）。
func NewBaseKnowledgeBase(config common.KnowledgeBaseConfig, opts ...KnowledgeBaseOption) (*BaseKnowledgeBase, error) {
	b := &BaseKnowledgeBase{
		strictValidation: true, // Python 默认 true
		config:           config,
	}
	for _, opt := range opts {
		opt(b)
	}
	if b.vectorStore != nil && b.indexManager != nil {
		if err := b.postAssignValidation(context.Background()); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// WithVectorStore 设置读侧组件。
func WithVectorStore(vs vector_store.VectorStore) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.vectorStore = vs }
}

// WithParentContentProvider 注入父块正文提供者（父子分块检索编排用）。
func WithParentContentProvider(p ParentContentProvider) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.parentProvider = p }
}

// WithChunkEnrichProvider 注入命中富化提供者（31.5r：rerank 前批量回查
// 台账补正文/面包屑/文档标题——对齐 WeKnora 命中后 enrich）。
func WithChunkEnrichProvider(p ChunkEnrichProvider) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.enrichProvider = p }
}

// WithEmbedModel 设置嵌入模型。
func WithEmbedModel(em embedding.BaseEmbedding) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.embedModel = em }
}

// WithParser 设置解析器。
func WithParser(p parser.Parser) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.parser = p }
}

// WithChunker 设置分块器。
func WithChunker(c chunker.Chunker) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.chunker = c }
}

// WithExtractor 设置抽取器。
func WithExtractor(e extractor.Extractor) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.extractor = e }
}

// WithIndexManager 设置写侧组件。
func WithIndexManager(im indexer.Indexer) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.indexManager = im }
}

// WithLLMClient 设置 LLM 客户端。
func WithLLMClient(c model_clients.BaseModelClient) KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.llmClient = c }
}

// WithStrictValidationFalse 关闭严格校验（Python strict_validation=False）。
func WithStrictValidationFalse() KnowledgeBaseOption {
	return func(b *BaseKnowledgeBase) { b.strictValidation = false }
}

// Config 返回知识库配置（Python kb.config 属性镜像）。
func (b *BaseKnowledgeBase) Config() common.KnowledgeBaseConfig { return b.config }

// StrictValidation 返回严格校验开关。
func (b *BaseKnowledgeBase) StrictValidation() bool { return b.strictValidation }

// VectorStore 返回读侧组件。
func (b *BaseKnowledgeBase) VectorStore() vector_store.VectorStore { return b.vectorStoreRef() }

// IndexManager 返回写侧组件。
func (b *BaseKnowledgeBase) IndexManager() indexer.Indexer { return b.indexManagerRef() }

// SetVectorStore 构造后替换读侧组件（Python kb.vector_store = vs 显式对应物）。
// S-05：**仅限构造期/发布前调用**——业务方法对 vectorStore 是裸读，发布后再替换
// 会构成 data race（详见 BaseKnowledgeBase.mu 的契约说明）。
// 赋值后双组件非空时触发 postAssignValidation（对齐 Python __setattr__）。
func (b *BaseKnowledgeBase) SetVectorStore(vs vector_store.VectorStore) error {
	b.mu.Lock()
	b.vectorStore = vs
	ready := b.vectorStore != nil && b.indexManager != nil
	b.mu.Unlock()
	if ready {
		return b.postAssignValidation(context.Background())
	}
	return nil
}

// SetIndexManager 构造后替换写侧组件（Python kb.index_manager = im 显式对应物）。
// S-05：与 SetVectorStore 同一契约——仅限构造期/发布前调用。
func (b *BaseKnowledgeBase) SetIndexManager(im indexer.Indexer) error {
	b.mu.Lock()
	b.indexManager = im
	ready := b.vectorStore != nil && b.indexManager != nil
	b.mu.Unlock()
	if ready {
		return b.postAssignValidation(context.Background())
	}
	return nil
}

// NewKBOptions 从可变参数构建 KBOptions。
func NewKBOptions(opts ...KBOption) KBOptions {
	o := KBOptions{}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// WithKBFileName 设置 file_name（ParseFiles 专用）。
func WithKBFileName(name string) KBOption {
	return func(o *KBOptions) { o.FileName = name }
}

// WithKBExtra 设置额外参数键值（ParseURLs 透传/抽象方法子类消费）。
func WithKBExtra(key string, value any) KBOption {
	return func(o *KBOptions) {
		if o.Extra == nil {
			o.Extra = make(map[string]any)
		}
		o.Extra[key] = value
	}
}

// ParseFiles 解析文件列表为 Document 列表（模板方法）。
// 单文件解析失败 Error 日志后继续（Python 字面）。
// 只透传 file_name（Python parse 只收 file_name/file_id——与 ParseURLs 不对称）。
// Python: knowledge_base.py parse_files
func (b *BaseKnowledgeBase) ParseFiles(ctx context.Context, filePaths []string, opts ...KBOption) ([]reranker.Document, error) {
	if b.parser == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbParserNotFound,
			exception.WithMsg("parser is required for parse_files"),
		)
	}
	kbOpts := NewKBOptions(opts...)
	var allDocuments []reranker.Document
	for _, filePath := range filePaths {
		fileName := kbOpts.FileName
		if fileName == "" {
			// Python 字面：kwargs.get("file_name", file_path.split("/")[-1])
			parts := strings.Split(filePath, "/")
			fileName = parts[len(parts)-1]
		}
		fileID := uuid.NewString()
		documents, err := b.parser.Parse(ctx, filePath,
			parser.WithDocID(fileID), parser.WithExtra("file_name", fileName))
		if err != nil {
			logger.Error(logComponent).Str("file_path", filePath).Err(err).Msg("Failed to parse file")
			continue
		}
		allDocuments = append(allDocuments, documents...)
	}
	return allDocuments, nil
}

// ParseURLs 解析 URL 列表为 Document 列表（模板方法）。
// supports 不过 → Warn 跳过；单 URL 失败 Error 继续；
// KBOptions.Extra 全量透传 parser（Python **kwargs 直通）。
// Python: knowledge_base.py parse_urls
func (b *BaseKnowledgeBase) ParseURLs(ctx context.Context, urls []string, opts ...KBOption) ([]reranker.Document, error) {
	if b.parser == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbParserNotFound,
			exception.WithMsg("parser is required for parse_urls"),
		)
	}
	kbOpts := NewKBOptions(opts...)
	var allDocuments []reranker.Document
	for _, url := range urls {
		if !b.parser.Supports(url) {
			logger.Warn(logComponent).Str("url", url).Msg("Parser does not support URL, skipping")
			continue
		}
		docID := uuid.NewString()
		parseOpts := []parser.ParseOption{parser.WithDocID(docID)}
		for k, v := range kbOpts.Extra {
			parseOpts = append(parseOpts, parser.WithExtra(k, v))
		}
		documents, err := b.parser.Parse(ctx, url, parseOpts...)
		if err != nil {
			logger.Error(logComponent).Str("url", url).Err(err).Msg("Failed to parse URL")
			continue
		}
		allDocuments = append(allDocuments, documents...)
	}
	return allDocuments, nil
}

// DeleteCollection 删除当前数据库中的一个集合（模板方法）。
// Python: knowledge_base.py delete_collection
func (b *BaseKnowledgeBase) DeleteCollection(ctx context.Context, collection string) error {
	vs := b.vectorStoreRef()
	if vs == nil {
		return exception.BuildError(
			exception.StatusRetrievalKbVectorStoreNotFound,
			exception.WithMsg("vector_store is required for delete_collection"),
		)
	}
	return vs.DeleteTable(ctx, collection)
}

// Close 关闭知识库并释放资源（模板方法）。
// 逐组件关闭（vectorStore → indexManager 顺序字面）；组件 Close 返回错误时
// Warn 记录并聚合首个错误返回。
// **不置空字段、不做幂等短路**：与 Python knowledge_base.close（L195-211）一致——
// Python 同样只 _maybe_await 两个组件、不置 None，重复 close 由组件自身幂等
// （Chroma close 为 pass）兜住。此处刻意保持 1:1，不引入 Python 没有的状态机。
// Python: knowledge_base.py close
func (b *BaseKnowledgeBase) Close() error {
	// 快照后关闭：避免关闭期间 Set* 替换字段导致「关旧不关新」或反之。
	vs, im := b.vectorStoreRef(), b.indexManagerRef()
	var firstErr error
	if err := b.maybeClose(vs); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := b.maybeClose(im); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// vectorStoreRef 读侧组件快照（SetVectorStore 可并发替换）。
func (b *BaseKnowledgeBase) vectorStoreRef() vector_store.VectorStore {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.vectorStore
}

// indexManagerRef 写侧组件快照（SetIndexManager 可并发替换）。
func (b *BaseKnowledgeBase) indexManagerRef() indexer.Indexer {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.indexManager
}

// maybeClose 关闭单个组件并返回错误（Warn 记录后仍上抛，供 Close 聚合）。
// 参数类型用 closeable 而非 any：VectorStore / Indexer / Retriever 三个接口都已
// 声明 Close() error，编译期即可保证「可关闭」，无需运行时类型断言——原先的
// any + 断言在组件未实现 Close 时会静默跳过关闭（组件泄漏）且不可见。
func (b *BaseKnowledgeBase) maybeClose(c closeable) error {
	if c == nil {
		return nil
	}
	err := c.Close()
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("Failed to close object")
	}
	return err
}
