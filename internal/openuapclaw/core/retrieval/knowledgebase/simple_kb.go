package knowledgebase

import (
	"context"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/retriever"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SimpleKnowledgeBase 简单知识库（13.27）。
// 实现 KnowledgeBase 的 5 个抽象方法；4 个模板方法（ParseFiles/ParseURLs/
// DeleteCollection/Close）与配置一致性防线全部继承 BaseKnowledgeBase。
// retriever 为 nil 时首次 Retrieve 按 index_type 懒创建（并发安全）。
// Python: openjiuwen/core/retrieval/simple_knowledge_base.py (SimpleKnowledgeBase)
type SimpleKnowledgeBase struct {
	// BaseKnowledgeBase 共享基座（13.26；指针嵌入，13.8 HybridChunker 先例）
	*BaseKnowledgeBase
	// retriever 检索器（nil = 待懒创建；构造期可由调用方显式注入）
	retriever retriever.Retriever
	// retrieverMu 懒创建并发保护（同一 KB 并发 Retrieve 只建一次）
	retrieverMu sync.Mutex
	// sparseRetriever 仅关键词检索器（31.5z 查询扩展兜底消费——懒创建，
	// 与 hybrid retriever 共享同一 vector store）
	sparseRetriever retriever.Retriever
}

// 编译期断言：SimpleKnowledgeBase 完整实现 KnowledgeBase 接口
// （兑现 13.26 base.go 预留的断言缺口）。
var _ KnowledgeBase = (*SimpleKnowledgeBase)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSimpleKnowledgeBase 构造简单知识库。
// r 为显式参数（Python 签名不对称的直译：基类不收 retriever，子类特有）；
// 其余组件经 KnowledgeBaseOption 透传基座，构造期的配置一致性校验
// （postAssignValidation）随之继承。
// Python: SimpleKnowledgeBase.__init__
func NewSimpleKnowledgeBase(config common.KnowledgeBaseConfig,
	r retriever.Retriever, opts ...KnowledgeBaseOption) (*SimpleKnowledgeBase, error) {
	base, err := NewBaseKnowledgeBase(config, opts...)
	if err != nil {
		return nil, err
	}
	return &SimpleKnowledgeBase{BaseKnowledgeBase: base, retriever: r}, nil
}

// AddDocuments 添加文档到知识库，返回文档 ID 列表。
// 空白 id（含纯空格）才补 uuid → 分块 → 建索引。IndexConfig **带**
// UseCaptionForImages（与 UpdateDocuments 不对称，Python 真实行为）。
// database_name 经 WithIndexExtra 传入（对齐 Python build_index 关键字参数）。
// Python: add_documents
func (s *SimpleKnowledgeBase) AddDocuments(ctx context.Context, documents []reranker.Document, opts ...KBOption) ([]string, error) {
	_ = opts
	if s.chunker == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbChunkerNotFound,
			exception.WithMsg("chunker is required for add_documents"),
		)
	}
	if s.indexManager == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("index_manager is required for add_documents"),
		)
	}
	if s.strictValidation && s.vectorStore != nil {
		if err := s.vectorStore.CheckVectorField(); err != nil {
			return nil, err
		}
	}

	for i := range documents {
		if strings.TrimSpace(documents[i].ID) == "" {
			documents[i].ID = uuid.NewString()
		}
	}

	chunks, err := s.chunker.ChunkDocuments(ctx, documents)
	if err != nil {
		return nil, err
	}
	logger.Info(logComponent).
		Int("document_count", len(documents)).
		Int("chunk_count", len(chunks)).
		Msg("Chunked documents into chunks")

	indexConfig := common.IndexConfig{
		IndexName:           "kb_" + s.config.KBID + "_chunks",
		IndexType:           s.config.IndexType,
		UseCaptionForImages: s.config.UseCaptionForImages,
	}
	success, err := s.indexManager.BuildIndex(ctx, chunks, indexConfig, s.embedModel,
		indexer.WithIndexExtra("database_name", vectorStoreDatabaseName(s.vectorStore)))
	if err != nil {
		return nil, err
	}
	if !success {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbIndexBuildExecutionError,
			exception.WithMsg("Failed to build index"),
		)
	}

	docIDs := make([]string, len(documents))
	for i := range documents {
		docIDs[i] = documents[i].ID
	}
	logger.Info(logComponent).Int("document_count", len(docIDs)).
		Msg("Successfully added documents to knowledge base")
	return docIDs, nil
}

// Retrieve 检索相关文档。
// retriever 为 nil 时按 index_type 懒创建（vector→VectorRetriever /
// bm25→SparseRetriever / 其他→HybridRetriever），加锁双检保证只建一次；
// config.Agentic 为真时外包 AgenticRetriever。filters 写入 RetrieveOptions
// 但四个 retriever 实现均不消费（Python 死参数字面复刻）。
// Python: retrieve
func (s *SimpleKnowledgeBase) Retrieve(ctx context.Context, query string, config *common.RetrievalConfig, opts ...KBOption) ([]common.RetrievalResult, error) {
	r, err := s.ensureRetriever()
	if err != nil {
		return nil, err
	}

	// 对齐 Python `config or RetrievalConfig()`：nil 回落默认 top_k=5
	retrievalConfig := config
	if retrievalConfig == nil {
		retrievalConfig = defaultRetrievalConfig()
	}

	mode := resolveRetrievalMode(s.config.IndexType)

	// 对齐 Python retrieval_config.agentic 分支
	if retrievalConfig.Agentic {
		r, err = wrapAgenticRetriever(s.llmClient, r, opts...)
		if err != nil {
			return nil, err
		}
	}

	res, err := r.Retrieve(ctx, query, retrievalConfig.TopK, retrievalConfig.ScoreThreshold, mode,
		retriever.WithRetrieveFilters(retrievalConfig.Filters),
		retriever.WithSparseScoreThresholdOf(retrievalConfig.SparseScoreThreshold))
	if err != nil {
		return nil, err
	}
	// 31.5o：对齐 WeKnora knowledgebase_search_rerank.go 顺序——rerank 打分
	// 用 **chunk 本体文本** 的模型 passage（标题+面包屑+清洗正文，rerank_stage
	// 构造），父块/nearby 上下文扩展在 rerank **之后**（enrichRerankedResults
	// 同语义）。31.5c 的"父文本打分"口径废止（qa 链理解误判，spec §19）
	// 31.5r：命中富化在 rerank 前（对齐 WeKnora enrich→rerank 顺序——
	// rerank passage 的正文/标题/面包屑取台账富化结果）
	// 31.5z：管线顺序对齐 WeKnora chat pipeline——Retrieve 收敛为
	// RetrieveRaw + rerank + 父块回捞（扩展合并由上层编排插在 rerank 前）
	res = enrichStage(ctx, s.enrichProvider, res)
	return s.finishRetrieve(ctx, query, res), nil
}

// RetrieveRaw 原始检索（31.5z 对齐 WeKnora chat pipeline 顺序——检索层只到
// enrich 止，rerank/父块回捞由调用方在扩展合并去重之后统一执行：
// search → expansion merge → dedupe → rerank → parent expansion）。
func (s *SimpleKnowledgeBase) RetrieveRaw(ctx context.Context, query string, config *common.RetrievalConfig, opts ...KBOption) ([]common.RetrievalResult, error) {
	r, err := s.ensureRetriever()
	if err != nil {
		return nil, err
	}
	retrievalConfig := config
	if retrievalConfig == nil {
		retrievalConfig = defaultRetrievalConfig()
	}
	mode := resolveRetrievalMode(s.config.IndexType)
	res, err := r.Retrieve(ctx, query, retrievalConfig.TopK, retrievalConfig.ScoreThreshold, mode,
		retriever.WithRetrieveFilters(retrievalConfig.Filters),
		retriever.WithSparseScoreThresholdOf(retrievalConfig.SparseScoreThreshold))
	if err != nil {
		return nil, err
	}
	return enrichStage(ctx, s.enrichProvider, res), nil
}

// finishRetrieve rerank + 父块回捞收尾（31.5z 编排拆分共用半区）
func (s *SimpleKnowledgeBase) finishRetrieve(ctx context.Context, query string, res []common.RetrievalResult) []common.RetrievalResult {
	res = applyRerankStage(ctx, s.config.Rerank, query, res)
	return applyParentStage(ctx, s.parentProvider, res)
}

// RerankEndpoint rerank 端点访问器（31.5z——上层扩展编排统一 rerank 用）。
func (s *SimpleKnowledgeBase) RerankEndpoint() *common.RerankEndpoint {
	return s.config.Rerank
}

// ParentProvider 父块回捞提供者访问器（31.5z——上层统一编排用）。
func (s *SimpleKnowledgeBase) ParentProvider() ParentContentProvider {
	return s.parentProvider
}

// RetrieveKeywordOnly 仅关键词检索（31.5z 对齐 WeKnora query_expansion——
// 低召回兜底的变体检索入口，DisableVectorMatch 同语义：变体嵌入与原 query
// 几乎相同，向量路无增益只补关键词召回；不做 enrich/rerank/父块回捞——
// 扩展结果由调用方与主检索结果合并后统一处理）
func (s *SimpleKnowledgeBase) RetrieveKeywordOnly(ctx context.Context, query string, topK int, threshold *float64) ([]common.RetrievalResult, error) {
	s.retrieverMu.Lock()
	if s.sparseRetriever == nil {
		s.sparseRetriever = retriever.NewSparseRetriever(s.vectorStore)
	}
	sr := s.sparseRetriever
	s.retrieverMu.Unlock()
	return sr.Retrieve(ctx, query, topK, threshold, retriever.RetrievalModeSparse)
}

// DeleteDocuments 删除文档。
// 逐 doc_id 删除，循环不中断；任一返回 false → 总结果为 false。
// Python: delete_documents
func (s *SimpleKnowledgeBase) DeleteDocuments(ctx context.Context, docIDs []string, opts ...KBOption) (bool, error) {
	_ = opts
	if s.indexManager == nil {
		return false, exception.BuildError(
			exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("index_manager is required for delete_documents"),
		)
	}
	if s.strictValidation && s.vectorStore != nil {
		if err := s.vectorStore.CheckVectorField(); err != nil {
			return false, err
		}
	}

	indexName := "kb_" + s.config.KBID + "_chunks"
	success := true
	for _, docID := range docIDs {
		result, err := s.indexManager.DeleteIndex(ctx, docID, indexName)
		if err != nil {
			return false, err
		}
		if !result {
			success = false
		}
	}
	return success, nil
}

// UpdateDocuments 更新文档，返回更新成功的文档 ID 列表。
// 与 AddDocuments 不对称（Python 真实行为）：不做 uuid 填充；
// IndexConfig **不带** UseCaptionForImages。按 DocID 过滤 chunks 后
// 逐文档 UpdateIndex，成功才收集 doc_id。
// Python: update_documents
func (s *SimpleKnowledgeBase) UpdateDocuments(ctx context.Context, documents []reranker.Document, opts ...KBOption) ([]string, error) {
	_ = opts
	if s.chunker == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbChunkerNotFound,
			exception.WithMsg("chunker is required for update_documents"),
		)
	}
	if s.indexManager == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("index_manager is required for update_documents"),
		)
	}
	if s.strictValidation && s.vectorStore != nil {
		if err := s.vectorStore.CheckVectorField(); err != nil {
			return nil, err
		}
	}

	chunks, err := s.chunker.ChunkDocuments(ctx, documents)
	if err != nil {
		return nil, err
	}

	// 注意：不带 UseCaptionForImages（与 add_documents 的不对称是 Python 真实行为）
	indexConfig := common.IndexConfig{
		IndexName: "kb_" + s.config.KBID + "_chunks",
		IndexType: s.config.IndexType,
	}

	var docIDs []string
	for i := range documents {
		var docChunks []common.TextChunk
		for _, c := range chunks {
			if c.DocID == documents[i].ID {
				docChunks = append(docChunks, c)
			}
		}
		if len(docChunks) == 0 {
			continue
		}
		success, err := s.indexManager.UpdateIndex(ctx, docChunks, documents[i].ID, indexConfig, s.embedModel)
		if err != nil {
			return nil, err
		}
		if success {
			docIDs = append(docIDs, documents[i].ID)
		}
	}
	return docIDs, nil
}

// GetStatistics 获取知识库统计信息。
// index_manager 缺失时返回 2 键短路（kb_id + index_exists=false）；
// 存在时 GetIndexInfo 的错误直接冒泡（Python 无 try 包裹）。
// Python: get_statistics
func (s *SimpleKnowledgeBase) GetStatistics(ctx context.Context) (map[string]any, error) {
	indexName := "kb_" + s.config.KBID + "_chunks"

	if s.indexManager == nil {
		return map[string]any{
			"kb_id":        s.config.KBID,
			"index_exists": false,
		}, nil
	}

	indexInfo, err := s.indexManager.GetIndexInfo(ctx, indexName)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"kb_id":            s.config.KBID,
		"index_type":       string(s.config.IndexType),
		"index_info":       indexInfo,
		"has_parser":       s.parser != nil,
		"has_chunker":      s.chunker != nil,
		"has_extractor":    s.extractor != nil,
		"has_embed_model":  s.embedModel != nil,
		"has_vector_store": s.vectorStore != nil,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ensureRetriever 返回可用 retriever，nil 时持锁懒创建。
// Python 侧在 retrieve 内按 index_type 三分支延迟 import 并构造；Go 为
// 包级 import，分支逻辑保持一致。
// 并发说明：Go 内存模型下"锁外读 + 锁内写"的经典双重检查属于数据竞争，
// 故读路径也持锁（13.27 实施期 -race 捕获）。锁粒度仅覆盖字段读取与
// 一次性构造，实际检索在锁外执行，无吞吐影响。
func (s *SimpleKnowledgeBase) ensureRetriever() (retriever.Retriever, error) {
	s.retrieverMu.Lock()
	defer s.retrieverMu.Unlock()
	if s.retriever != nil {
		return s.retriever, nil
	}

	if s.vectorStore == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbVectorStoreNotFound,
			exception.WithMsg("vector_store or retriever is required for retrieve"),
		)
	}

	// 对齐 Python：vector→VectorRetriever / bm25→SparseRetriever / 其他→HybridRetriever
	switch s.config.IndexType {
	case common.IndexTypeVector:
		s.retriever = retriever.NewVectorRetriever(s.vectorStore, s.embedModel)
	case common.IndexTypeBM25:
		s.retriever = retriever.NewSparseRetriever(s.vectorStore)
	default:
		s.retriever = retriever.NewHybridRetriever(s.vectorStore, s.embedModel)
	}
	return s.retriever, nil
}
