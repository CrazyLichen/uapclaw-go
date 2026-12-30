package kbadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	vs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// KBService 知识库 CRUD 编排（30.1 方案 C：DAO 全真 + create/delete
// 最小编排 SimpleKB 先行；graph/MultiKB 差异 ⤵️30.2 回填，spec D-30-1-1）
type KBService struct {
	// store kbadmin SQLite 存储
	store *Store
	// kbFactory collection 生命周期接线（具体类型直调，用户拍板：禁止为
	// 未发生的未来需求预留窄接口）
	kbFactory *RetrievalKBFactory
	// cancelTask 取消在途解析任务（删库前置；Domain 组装期注入 worker.CancelTask）
	cancelTask func(taskID string) bool
	// store_ 访问任务 DAO（store.Task 直访；与 docService 同款拍板）
}

// RetrievalKBFactory collection/indexer 生命周期接线（spec §9 provider 分派）：
// 按 KB config store.provider 分派 chroma（默认）/ sqlite / milvus
type RetrievalKBFactory struct {
	// enrichProvider 命中富化提供者（31.5r；nil=直通）
	enrichProvider knowledgebase.ChunkEnrichProvider
	// dataDir 各 KB collection 持久化根目录（<dataDir>/<kbID>/chroma 或 kbvector.db）
	dataDir string
	// mu stores/configs 并发保护
	mu sync.Mutex
	// stores kbID → 已建向量库（delete 时取用；chroma/sqlite 两 provider 登记）
	stores map[string]vs.VectorStore
	// configs kbID → KB config 解析结果（D-30-1-4 收口：configJSON 消费登记，
	// worker 管线装配读取）
	configs map[string]KBConfig
	// indexers kbID → 缓存的 indexer（单实例复用：chroma PersistentClient
	// 反复新建存在跨实例读可见性抖动，实测 155108 dedup 误报；单实例消除）
	indexers map[string]indexer.Indexer
	// parentProvider 父块正文提供者（31.5c：Domain 装配期注入——检索接口内
	// 统一父块回捞，kb.search.test 与诊断工作流 kbsearch 双链自动生效）
	parentProvider knowledgebase.ParentContentProvider
}

// KBStatistics 单个 KB 的聚合计数（列表页卡片统计）
type KBStatistics struct {
	// KBID 知识库 ID
	KBID string `json:"kb_id"`
	// DocCount 文档数
	DocCount int64 `json:"doc_count"`
	// ChunkCount 分块数
	ChunkCount int64 `json:"chunk_count"`
}

// chunkMetaParentProvider 台账实现：子块 chunkID → 父块（ParentChunkID →
// Content）。无父/查无的 ID 不在返回 map 中（applyParentStage 保留子块正文）。
type chunkMetaParentProvider struct {
	store *Store
}

// ParentContents 批量回捞父块（31.5c 检索接口内父块回捞的台账实现）。
func (c chunkMetaParentProvider) ParentContents(_ context.Context, chunkIDs []string) map[string]knowledgebase.ParentContent {
	// 31.5r：批量回查（对齐 WeKnora listChunksByIDWithShared——原 N+1 GetMeta
	// 两跳改 IN 查询一次 + 内存两跳）
	metas, err := c.store.Chunk().ListByIDs(chunkIDs)
	if err != nil {
		return map[string]knowledgebase.ParentContent{}
	}
	parentIDs := make([]string, 0, len(chunkIDs))
	for _, id := range chunkIDs {
		if m := metas[id]; m != nil && m.ParentChunkID != "" {
			parentIDs = append(parentIDs, m.ParentChunkID)
		}
	}
	parents, perr := c.store.Chunk().ListByIDs(parentIDs)
	if perr != nil {
		return map[string]knowledgebase.ParentContent{}
	}
	out := make(map[string]knowledgebase.ParentContent)
	for _, id := range chunkIDs {
		m := metas[id]
		if m == nil || m.ParentChunkID == "" {
			continue
		}
		pmeta := parents[m.ParentChunkID]
		if pmeta == nil || pmeta.Content == "" {
			continue
		}
		out[id] = knowledgebase.ParentContent{ParentChunkID: m.ParentChunkID, Content: pmeta.Content}
	}
	return out
}

// CreateCollection 为 KB 创建向量库 collection（按 KB config store.provider 分派，
// spec §9；缺省 chroma）。configJSON 消费收口（D-30-1-4）：解析登记到 configs，
// 供 worker 管线装配读取。
func (f *RetrievalKBFactory) CreateCollection(_ context.Context, kbID, configJSON string) error {
	if f.dataDir == "" {
		err := fmt.Errorf("kb 数据目录未配置")
		logger.Error(logComponent).Str("kb_id", kbID).Err(err).
			Msg("kb collection creation failed")
		return err
	}
	cfg := ParseKBConfig(configJSON)
	// sqlite provider 不自建父目录（chroma 客户端自建），统一先建
	if err := os.MkdirAll(filepath.Join(f.dataDir, kbID), 0o755); err != nil {
		logger.Error(logComponent).Str("kb_id", kbID).Err(err).
			Msg("kb collection dir creation failed")
		return fmt.Errorf("创建 kb collection 目录失败: %w", err)
	}
	// 2026-12-16 修复（重启检索恒空主因）：chroma 向量半边 collection 与
	// bleve 稀疏半边统一为 kb_<kbID>_chunks——写入链（chroma_bleve_indexer
	// BuildIndex Scoped 切换）与检索链的数据归属跨进程对称。原主名 kb_<kbID>
	// collection 恒空：进程内共享 store 被 BuildIndex 切走"碰巧"命中 chunks
	// 库，重启后 store 初始化回主名查空库。存量数据已在 chunks 库（历史写入
	// 全落该名下），改名后存量直接可用，无需重建。
	vsConfig := common.VectorStoreConfig{
		CollectionName: KBChunkCollectionName(kbID),
		DistanceMetric: common.DistanceMetricCosine,
	}
	var store vs.VectorStore
	var err error
	switch cfg.Store.Provider {
	case "", "chroma":
		// 30.9c 反馈⑧：先定位随程序分发的运行库（程序目录存在 chroma_shim.dll/
		// libchroma_shim.so 时设 CHROMA_LIB_PATH）——必须在首个 chroma client
		// 创建前就位；幂等（env 已设直接返回）。系统库启动 upsert 同样走本分支。
		EnsureChromaRuntimeLib()
		// chroma 域扩展实现（spec §10）：ChromaVectorStore + Bleve 倒排组合——
		// 向量半边原样 chroma，稀疏半边由 Bleve BM25 接管（替代伪 EF 路径）
		vsConfig.StoreProvider = common.StoreTypeChroma
		vsConfig.DatabaseName = "kb_" + kbID
		store, err = vs.NewChromaBleveStore(vsConfig,
			filepath.Join(f.dataDir, kbID, "chroma"),
			filepath.Join(f.dataDir, kbID, "bleve"),
			"content", vector_fields.NewDefaultChromaVectorField(),
			"sparse_vector", "metadata", "document_id",
		)
		// 30.9c 反馈⑧：运行库类错误附中文修复指引（离线机器 auto-download 必然失败）
		err = WrapChromaRuntimeErr(err)
	case "sqlite":
		// D-25-7 私有 provider：FTS5 bm25 + sqlite-vec，本地零依赖真混合检索
		vsConfig.StoreProvider = common.StoreTypeSqlite
		vsConfig.DatabaseName = "kb_" + kbID
		store, err = vs.NewSQLiteVectorStore(vsConfig, filepath.Join(f.dataDir, kbID, "kbvector.db"),
			"content", "vector", "sparse_vector", "metadata", "document_id")
	case "milvus":
		// milvus collection 由 MilvusIndexer 建表时创建（13.3 路径），无独立构造步骤
		vsConfig.StoreProvider = common.StoreTypeMilvus
		vsConfig.DatabaseName = "kb_" + kbID
		store = nil
	default:
		err = fmt.Errorf("未知存储 provider: %s（支持 chroma/sqlite/milvus）", cfg.Store.Provider)
	}
	if err != nil {
		logger.Error(logComponent).Str("kb_id", kbID).Str("provider", cfg.Store.Provider).Err(err).
			Msg("kb collection creation failed")
		return fmt.Errorf("创建 kb collection 失败: %w", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stores[kbID] = store
	f.configs[kbID] = cfg
	return nil
}

// Config 读取已登记的 KB config 解析结果（未登记返回 false）
func (f *RetrievalKBFactory) Config(kbID string) (KBConfig, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, ok := f.configs[kbID]
	return cfg, ok
}

// GraphStrategy 读取库级图扩展策略（config_json retrieval 段 graph_strategy；
// 未登记/未配置回落空串 = beam 默认，兼容存量）。
func (f *RetrievalKBFactory) GraphStrategy(kbID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.configs[kbID].GraphStrategy
}

// GraphKeywordExtraction 读取库级关键词抽取开关（config_json
// graph_keyword_extraction；未登记回落 false = 嵌入直查默认）。
func (f *RetrievalKBFactory) GraphKeywordExtraction(kbID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.configs[kbID].GraphKeywordExtraction
}

// GraphRelatedHops 读取库级关系扩展跳数（config_json graph_related_hops；
// 未登记/0 回落 1 = LightRAG 一跳原路径）。
func (f *RetrievalKBFactory) GraphRelatedHops(kbID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.configs[kbID].GraphRelatedHops; h > 0 {
		return h
	}
	return 1
}

// CreateKnowledgeBase 构造检索用 KB 实例（30.6b spec §2；读侧组件取 factory
// 缓存单例，与 CreateIndexer 同源——不新建装配路径）。kbType 由调用方从
// kb_info 行传入（factory 不读台账，保持单一职责）。
// graph 类型走 GraphKnowledgeBase（chunks+triples 双索引检索，13.28 既有）。
// 空 store（milvus collection 由 Indexer 侧建表）暂不支持检索测试——明确报错。
// CreateKnowledgeBaseWithRerank 同 CreateKnowledgeBase，请求级 rerank 覆盖
// （31.5b：rerank 从新建向导迁移至检索测试，nil = 走 KB config；KB 实例是
// factory 缓存单例的旁路构造——rerank 属 KB 实例装配参数，不回写登记表）
func (f *RetrievalKBFactory) CreateKnowledgeBaseWithRerank(ctx context.Context, kbID, kbType string, rerank *RerankConfig) (knowledgebase.KnowledgeBase, error) {
	if rerank != nil {
		f.mu.Lock()
		saved := f.configs[kbID]
		ok := false
		if cfg, ok2 := f.configs[kbID]; ok2 {
			ok = true
			_ = cfg
			overridden := cfg
			overridden.Rerank = *rerank
			f.configs[kbID] = overridden
		}
		f.mu.Unlock()
		kb, err := f.CreateKnowledgeBase(ctx, kbID, kbType)
		f.mu.Lock()
		if ok {
			f.configs[kbID] = saved
		}
		f.mu.Unlock()
		return kb, err
	}
	return f.CreateKnowledgeBase(ctx, kbID, kbType)
}

// CreateKnowledgeBaseForSettle settle 专用写入实例（31.8 决议 1/10）：graph 形态 +
// 调用方注入的附加组件（chunker/indexManager）+ strict_validation 关闭——种子集合
// 与 KB config 的空间差异不阻塞沉淀主链（检索侧未启用该校验，写入侧同口径）
func (f *RetrievalKBFactory) CreateKnowledgeBaseForSettle(_ context.Context, kbID, kbType string,
	extra ...knowledgebase.KnowledgeBaseOption) (knowledgebase.KnowledgeBase, error) {
	return f.createKnowledgeBase(kbID, kbType, extra...)
}

// CreateKnowledgeBase 按 kbID/kbType 创建知识库实例（用于检索测试）。
func (f *RetrievalKBFactory) CreateKnowledgeBase(_ context.Context, kbID, kbType string) (knowledgebase.KnowledgeBase, error) {
	return f.createKnowledgeBase(kbID, kbType)
}

// createKnowledgeBase 按已登记配置与存储创建知识库实例（含图检索/分块配置）。
func (f *RetrievalKBFactory) createKnowledgeBase(kbID, kbType string,
	extra ...knowledgebase.KnowledgeBaseOption) (knowledgebase.KnowledgeBase, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, ok := f.configs[kbID]
	if !ok {
		return nil, fmt.Errorf("kb %s config 未登记", kbID)
	}
	store, ok := f.stores[kbID]
	if !ok || store == nil {
		return nil, fmt.Errorf("kb %s store 未登记（milvus 暂不支持检索测试）", kbID)
	}
	kbCfg := common.KnowledgeBaseConfig{
		KBID:      kbID,
		IndexType: resolveKBIndexType(resolvedRetrievalDefaults().IndexType),
		// graph 类型 KB 启用图检索（31.5m 摘除检索配置段后 use_graph 不再从
		// config_json 解析——此前这里漏设导致 GraphKB 永远回落 SimpleKB，
		// 图扩展与三元组召回静默死亡；图库读侧以 kbType 为准）
		UseGraph:     kbType == "graph",
		ChunkSize:    cfg.Chunker.ChunkSize,
		ChunkOverlap: cfg.Chunker.ChunkOverlap,
	}
	// 31.5a：rerank 端点注入（KBConfig per-KB 覆盖全局后已解析在 cfg.Rerank；
	// 配不齐时传 nil——knowledgebase 侧 Enabled() 判定跳过）。31.5m：精排阈值
	// 走代码默认（KB 级检索配置摘除）
	if ResolveRerankEnabled(cfg.Rerank) {
		kbCfg.Rerank = &common.RerankEndpoint{
			APIKey:    cfg.Rerank.APIKey,
			BaseURL:   cfg.Rerank.BaseURL,
			Model:     cfg.Rerank.Model,
			Threshold: ptrFloat64(resolvedRetrievalDefaults().RerankThreshold), // 31.5h：精排阈值闸门
		}
	}
	emb, err := kbEmbedFactory(cfg)
	if err != nil {
		return nil, err
	}
	opts := []knowledgebase.KnowledgeBaseOption{
		knowledgebase.WithVectorStore(store),
		knowledgebase.WithEmbedModel(emb),
	}
	// 31.5c：父子回捞 provider 注入（nil = 未装配，检索出口原样返回）
	if f.parentProvider != nil {
		opts = append(opts, knowledgebase.WithParentContentProvider(f.parentProvider))
		if f.enrichProvider != nil {
			opts = append(opts, knowledgebase.WithChunkEnrichProvider(f.enrichProvider))
		}
	}
	opts = append(opts, extra...)
	if kbType == "graph" {
		kb, err := knowledgebase.NewGraphKnowledgeBase(kbCfg, nil, nil, opts...)
		if err != nil {
			return nil, err
		}
		// 实体池独立 collection 存储（kb_{id}_entities）：实体行与三元组行
		// 物理隔离（2026-12-07 beam search 候选炸链修复）。构造失败软降级
		// （Warn + 不注入）——实体池读写将显式报错，不阻断 KB 主链。
		// 调用方已持 f.mu，直接内联构造（非重入锁）
		entityStore, err := f.buildEntityStoreLocked(kbID, cfg, store)
		if err != nil {
			logger.Warn(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb entity store creation failed, entity pool disabled")
		} else if entityStore != nil {
			kb.SetEntityStore(entityStore)
		}
		// 关系独立 collection 存储（kb_{id}_relations）：LightRAG 复刻
		// OneHop 策略读侧入口（2026-12-11 spec §二/§三）。构造失败软降级同款
		relationStore, err := f.buildEntityStoreLocked(kbID, cfg, store)
		if err != nil {
			logger.Warn(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb relation store creation failed, one-hop strategy disabled")
		} else if relationStore != nil {
			vsConfigName := knowledgebase.RelationCollectionName(kbID)
			if sw, ok := relationStore.(interface {
				CollectionName() string
				SetCollectionName(string)
			}); ok {
				sw.SetCollectionName(vsConfigName)
			}
			kb.SetRelationStore(relationStore)
		}
		return kb, nil
	}
	return knowledgebase.NewSimpleKnowledgeBase(kbCfg, nil, opts...)
}

// buildEntityStoreLocked 构造实体池独立 collection 存储（调用方须已持 f.mu）。
// 按 KB config provider 分派：chroma 复用既有 store 的 chroma client（同
// 进程同路径二次创建 embedded System 曾挂死——共享 client 走 WithChromaClientOption，
// 实体池只走向量检索，不需要 Bleve 倒排半边）；sqlite 复用同一 db 文件、
// 独立表前缀；milvus 未装配返回 nil。
func (f *RetrievalKBFactory) buildEntityStoreLocked(kbID string, cfg KBConfig, mainStore vs.VectorStore) (vs.VectorStore, error) {
	vsConfig := common.VectorStoreConfig{
		CollectionName: knowledgebase.EntityCollectionName(kbID),
		DatabaseName:   "kb_" + kbID,
	}
	switch cfg.Store.Provider {
	case "", "chroma":
		// 复用主 store 的 chroma client（ChromaBleveStore 解包到向量半边）
		inner := mainStore
		if bs, ok := mainStore.(*vs.ChromaBleveStore); ok {
			inner = bs.Inner()
		}
		cv, ok := inner.(*vs.ChromaVectorStore)
		if !ok || cv == nil || cv.Client() == nil {
			return nil, fmt.Errorf("kb %s chroma 主 store 未装配，实体池 store 无 client 可复用", kbID)
		}
		vsConfig.StoreProvider = common.StoreTypeChroma
		return vs.NewChromaVectorStore(vsConfig,
			filepath.Join(f.dataDir, kbID, "chroma"),
			"content", vector_fields.NewDefaultChromaVectorField(),
			"sparse_vector", "metadata", "document_id",
			vs.WithChromaClientOption(cv.Client()))
	case "sqlite":
		vsConfig.StoreProvider = common.StoreTypeSqlite
		return vs.NewSQLiteVectorStore(vsConfig, filepath.Join(f.dataDir, kbID, "kbvector.db"),
			"content", "vector", "sparse_vector", "metadata", "document_id")
	default:
		// milvus collection 由 Indexer 侧建表，检索测试未支持（既有口径），
		// 实体池同样不装配
		return nil, nil
	}
}

// CreateIndexer 为已建 collection 构造 indexer（chunk/triple 索引共用；按 KB
// config store.provider 分派，spec §9；缺省 chroma）。实例按 kbID 缓存复用
// （并发安全）：反复新建 chroma PersistentClient 存在读可见性抖动（155108
// dedup 误报实测），单实例消除；调用方不再各自 Close。
func (f *RetrievalKBFactory) CreateIndexer(_ context.Context, kbID string) (indexer.Indexer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if idx, ok := f.indexers[kbID]; ok {
		return idx, nil
	}
	cfg := f.configs[kbID]
	// 未登记 config（如域重建后直接 reparse）回退 chroma 默认
	provider := cfg.Store.Provider
	// sqlite provider 不自建父目录，统一先建
	if err := os.MkdirAll(filepath.Join(f.dataDir, kbID), 0o755); err != nil {
		logger.Error(logComponent).Str("kb_id", kbID).Err(err).
			Msg("kb indexer dir creation failed")
		return nil, fmt.Errorf("创建 kb collection 目录失败: %w", err)
	}
	// 2026-12-16 修复：chroma collection 名统一 KBChunkCollectionName（对齐
	// graph_kb.chunkCollectionName 分派语义 + CreateCollection 同款）——原主名
	// kb_<kbID> 与写入链 Scoped 切换的 chunks 名错位（见 CreateCollection 注释）
	vsConfig := common.VectorStoreConfig{
		CollectionName: KBChunkCollectionName(kbID),
		DistanceMetric: common.DistanceMetricCosine,
		// 与 BuildIndex 的 database_name extra 同源（kb_<kbID>）：client 建在
		// 正确 database 上，否则 DeleteIndex 在默认库中查不到 collection 恒
		// 返回 false（M-44 路径缺陷，30.2 update/delete 路径首次踩中）
		DatabaseName: "kb_" + kbID,
	}
	var idx indexer.Indexer
	var err error
	switch provider {
	case "", "chroma":
		// 30.10 实测缺口修复：解析链构造索引器同样必须先定位运行库——此前只有
		// CreateCollection 分支调 EnsureChromaRuntimeLib，域重建后 reparse / 直接
		// 上传解析路径漏调 → CHROMA_LIB_PATH 未设 → chroma-go 联网下载失败报
		// 155402（部署机无缓存+离线必现；本机/CI 被 ~/.cache 残留掩盖）。幂等。
		EnsureChromaRuntimeLib()
		// spec §10：chroma 路径走组合 store 单实例（chroma 向量 + Bleve 倒排），
		// 入库/检索共享同一 chroma client（消除双 client 读可见性抖动根因）
		vsConfig.StoreProvider = common.StoreTypeChroma
		inner, ok := f.stores[kbID].(*vs.ChromaBleveStore)
		if !ok || inner == nil {
			// 未登记（域重建后直接 reparse）：构造完整组合 store（与 CreateCollection 同构）
			inner, err = vs.NewChromaBleveStore(vsConfig,
				filepath.Join(f.dataDir, kbID, "chroma"),
				filepath.Join(f.dataDir, kbID, "bleve"),
				"content", vector_fields.NewDefaultChromaVectorField(),
				"sparse_vector", "metadata", "document_id",
			)
			if err != nil {
				break
			}
			f.stores[kbID] = inner
		}
		idx = indexer.NewChromaBleveIndexer(inner)
	case "sqlite":
		vsConfig.StoreProvider = common.StoreTypeSqlite
		// 31.5c 反馈⑧修复：vec0 扩展 KNN 只对写入连接可见（跨连接 knn 恒 0 行
		// → 检索链 BM25 兜底、分数全错）——入库/检索共享 factory 登记的同一
		// store 实例（chroma 单实例拍板同款）；未登记（域重建后 reparse）才新建
		if inner, ok := f.stores[kbID].(*vs.SQLiteVectorStore); ok && inner != nil {
			idx = indexer.NewSQLiteIndexerWithStore(vsConfig, inner)
		} else {
			idx, err = indexer.NewSQLiteIndexer(vsConfig, filepath.Join(f.dataDir, kbID, "kbvector.db"))
			if err == nil {
				if si, ok := idx.(*indexer.SQLiteIndexer); ok {
					f.stores[kbID] = si.Store()
				}
			}
		}
	case "milvus":
		vsConfig.StoreProvider = common.StoreTypeMilvus
		idx, err = indexer.NewMilvusIndexer(vsConfig, cfg.Store.MilvusURI, cfg.Store.MilvusToken)
	default:
		err = fmt.Errorf("未知存储 provider: %s（支持 chroma/sqlite/milvus）", provider)
	}
	if err != nil {
		logger.Error(logComponent).Str("kb_id", kbID).Str("provider", provider).Err(err).
			Msg("kb indexer construction failed")
		return nil, err
	}
	f.indexers[kbID] = idx
	return idx, nil
}

// DeleteCollection 删除 KB 的向量库 collection（DeleteTable 模板方法路径）；
// 同步关闭并逐出缓存的 indexer 实例
func (f *RetrievalKBFactory) DeleteCollection(ctx context.Context, kbID string) error {
	f.mu.Lock()
	store, ok := f.stores[kbID]
	delete(f.stores, kbID)
	delete(f.configs, kbID)
	idx, hasIdx := f.indexers[kbID]
	delete(f.indexers, kbID)
	f.mu.Unlock()
	if hasIdx {
		_ = idx.Close()
	}
	// 30.10 残留修复：先 DeleteTable（chroma 内部 sqlite 系统库须可用），
	// 再关句柄（sqlite provider 的 db 连接——Windows 上句柄未释放 RemoveAll 会失败），
	// 最后删 collection 落盘目录（DeleteTable 只删 collection/表，
	// <dataDir>/<kbID>/ 父目录残留——chroma 持久化目录与 sqlite kbvector.db）。
	if ok && store != nil {
		if err := store.DeleteTable(ctx, KBChunkCollectionName(kbID)); err != nil {
			logger.Error(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb collection deletion failed")
			return fmt.Errorf("删除 kb collection 失败: %w", err)
		}
		_ = store.Close()
	}
	// milvus provider（及未登记——域重建后删除）无本地 store，本地 DeleteTable
	// 不适用；目录清理照常执行（幂等）
	if f.dataDir != "" {
		if err := os.RemoveAll(filepath.Join(f.dataDir, kbID)); err != nil {
			logger.Warn(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb collection dir removal failed")
		}
	}
	return nil
}

// Has 登记/存在判定
func (f *RetrievalKBFactory) Has(kbID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.stores[kbID]
	return ok
}

// CloseAll 关闭并逐出全部缓存的 indexer（域停机/重建清理）。
// chroma PersistentClient 对同一路径多实例并发存在锁竞争与读可见性抖动
// （30.2 集成 flake 根因：域重建后旧域 client 未释放，新旧双实例打架），
// 域重建前必须先经本方法释放旧域持有的全部 client
func (f *RetrievalKBFactory) CloseAll() {
	f.mu.Lock()
	idxs := make(map[string]indexer.Indexer, len(f.indexers))
	stores := make(map[string]vs.VectorStore, len(f.stores))
	for kbID, idx := range f.indexers {
		idxs[kbID] = idx
		delete(f.indexers, kbID)
	}
	for kbID, st := range f.stores {
		stores[kbID] = st
		delete(f.stores, kbID)
		delete(f.configs, kbID)
	}
	f.mu.Unlock()
	for kbID, idx := range idxs {
		if err := idx.Close(); err != nil {
			logger.Error(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb indexer close failed")
		}
	}
	// 组合 store 的 bleve 索引句柄随 store 关闭（chroma inner Close 为空操作惯例）
	for kbID, st := range stores {
		if err := st.Close(); err != nil {
			logger.Error(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb store close failed")
		}
	}
}

// Create 创建知识库：类型校验 → DAO 落行 → collection 创建（向量库失败则 DAO 回滚）。
// 类型编排（D-30-1-1 收口）：document/graph 建向量 collection；multi 为聚合配置
// 只落库不建 collection（config 须可解析 JSON）；其余类型拒单
func (s *KBService) Create(ctx context.Context, id, name, typ, configJSON, folderPath string) (*KBInfo, error) {
	now := time.Now().Unix()
	if id == "" {
		id = uuid.NewString()
	}
	switch typ {
	case "document", "graph":
	case "multi":
		var probe map[string]any
		if err := json.Unmarshal([]byte(configJSON), &probe); err != nil {
			return nil, fmt.Errorf("multi 聚合配置不可解析: %w", err)
		}
	default:
		return nil, fmt.Errorf("不支持的库类型: %s", typ)
	}
	kb := &KBInfo{ID: id, Name: name, Type: typ, ConfigJSON: configJSON,
		FolderPath: folderPath, CreatedAt: now, UpdatedAt: now}
	if err := s.store.KB().Create(kb); err != nil {
		return nil, err
	}
	if typ != "multi" {
		if err := s.kbFactory.CreateCollection(ctx, id, configJSON); err != nil {
			_ = s.store.KB().Delete(id) // 回滚
			return nil, err
		}
	}
	return kb, nil
}

// Get 查询知识库（纯 DAO）
func (s *KBService) Get(id string) (*KBInfo, error) { return s.store.KB().Get(id) }

// CloseIndexers 释放工厂缓存的全部 chroma client（Domain.Stop 消费）
func (s *KBService) CloseIndexers() { s.kbFactory.CloseAll() }

// Factory 工厂访问器（31.5 集成测试/诊断节点装配消费：CreateKnowledgeBase/
// CreateIndexer 生命周期单点）
func (s *KBService) Factory() *RetrievalKBFactory { return s.kbFactory }

// RefreshConfigFactory 工厂配置登记刷新（31.5 系统库重建链路消费；
// handle_kb SetConfig 走 KBService.SetConfig，不走此透传）
func (s *KBService) RefreshConfigFactory(kbID, configJSON string) KBConfig {
	return s.kbFactory.RefreshConfig(kbID, configJSON)
}

// List 列表（纯 DAO）
func (s *KBService) List() ([]KBInfo, error) { return s.store.KB().List() }

// Update 更新（纯 DAO）
func (s *KBService) Update(kb *KBInfo) (*KBInfo, error) {
	kb.UpdatedAt = time.Now().Unix()
	if err := s.store.KB().Update(kb); err != nil {
		return nil, err
	}
	return kb, nil
}

// Pin 置顶/取消置顶（单字段更新，同步刷新 UpdatedAt；库不存在报 ErrKBNotFound）
func (s *KBService) Pin(id string, pinned bool) (*KBInfo, error) {
	kb, err := s.store.KB().Get(id)
	if err != nil {
		return nil, ErrKBNotFound
	}
	kb.Pinned = pinned
	kb.UpdatedAt = time.Now().Unix()
	if err := s.store.KB().Update(kb); err != nil {
		return nil, err
	}
	return kb, nil
}

// Statistics 按 KB 聚合文档数与分块数（无文档 KB 也出零值条目；单次调用供列表页整页取全）
func (s *KBService) Statistics() ([]KBStatistics, error) {
	kbs, err := s.store.KB().List()
	if err != nil {
		return nil, err
	}
	type countRow struct {
		KBID  string
		Count int64
	}
	var docRows, chunkRows []countRow
	if err := s.store.DB().Model(&KBDoc{}).
		Select("kb_id, count(*) as count").Group("kb_id").
		Scan(&docRows).Error; err != nil {
		return nil, err
	}
	if err := s.store.DB().Model(&KBChunkMeta{}).
		Select("kb_id, count(*) as count").Group("kb_id").
		Scan(&chunkRows).Error; err != nil {
		return nil, err
	}
	docCount := map[string]int64{}
	for _, r := range docRows {
		docCount[r.KBID] = r.Count
	}
	chunkCount := map[string]int64{}
	for _, r := range chunkRows {
		chunkCount[r.KBID] = r.Count
	}
	stats := make([]KBStatistics, 0, len(kbs))
	for _, kb := range kbs {
		stats = append(stats, KBStatistics{
			KBID: kb.ID, DocCount: docCount[kb.ID], ChunkCount: chunkCount[kb.ID],
		})
	}
	return stats, nil
}

// Delete 删除知识库：MultiKB 引用检查 → 先删 collection 再删 DAO 行（固定顺序，spec §7 一致性）
func (s *KBService) Delete(ctx context.Context, id string) error {
	if err := s.checkMultiReferences(id); err != nil {
		return err
	}
	// 取文档清单（上传目录清理要先用；MetaJSON.final_path 在 KBDoc 无独立列）
	docs, err := s.store.Doc().ListByKB(id)
	if err != nil {
		return err
	}
	// ① 取消在途解析任务（worker 继续解析会写孤儿分块；pending 无执行体直接取消）
	for i := range docs {
		tasks, terr := s.store.Task().ListByDoc(docs[i].ID)
		if terr != nil {
			continue
		}
		for j := range tasks {
			if tasks[j].Status == "pending" || tasks[j].Status == "processing" {
				if s.cancelTask != nil {
					_ = s.cancelTask(tasks[j].ID)
				}
			}
		}
	}
	// ② 向量 collection 整删（collection 内含全部分块向量，无需逐块删）
	if err := s.kbFactory.DeleteCollection(ctx, id); err != nil {
		return err
	}
	// ③ 台账清理（对齐 WeKnora knowledge_delete.go「行先删→文件后删」防僵尸：
	// 文件先删但行还在会破坏 reparse/重删，issue #2192 同款教训）——
	// 30.10 孤儿行缺陷修复：原实现漏了 task/chunk/doc 三张表
	if err := s.store.Task().DeleteByKB(id); err != nil {
		return err
	}
	if err := s.store.Chunk().DeleteByKB(id); err != nil {
		return err
	}
	if err := s.store.Doc().DeleteByKB(id); err != nil {
		return err
	}
	// ④ 上传源文件清理（kb_uploads/{upload_id}/{file}）；路径必须落在
	// kb_uploads 根内（防 MetaJSON 被改后的路径逃逸）
	uploadsRoot := filepath.Join(pathutil.WorkspaceDir(), "kb_uploads")
	for i := range docs {
		var meta struct {
			FinalPath string `json:"final_path"`
		}
		if json.Unmarshal([]byte(docs[i].MetaJSON), &meta) != nil || meta.FinalPath == "" {
			continue
		}
		cleanDir := filepath.Clean(filepath.Dir(meta.FinalPath))
		if !strings.HasPrefix(cleanDir+string(filepath.Separator), uploadsRoot+string(filepath.Separator)) {
			continue
		}
		if err := os.RemoveAll(cleanDir); err != nil {
			logger.Warn(logComponent).Str("kb_id", id).Str("dir", cleanDir).Err(err).
				Msg("kb upload source dir removal failed")
		}
	}
	// ⑤ kb 行收尾
	return s.store.KB().Delete(id)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// checkMultiReferences MultiKB 级联引用检查：任一聚合库 config 的 sub_kb_ids
// 含目标 ID 即拒绝删除（引用解除后可删——先删聚合库）
func (s *KBService) checkMultiReferences(id string) error {
	kbs, err := s.store.KB().List()
	if err != nil {
		return err
	}
	for _, kb := range kbs {
		if kb.Type != "multi" {
			continue
		}
		var cfg struct {
			SubKBIDs []string `json:"sub_kb_ids"`
		}
		if json.Unmarshal([]byte(kb.ConfigJSON), &cfg) != nil {
			continue
		}
		for _, sub := range cfg.SubKBIDs {
			if sub == id {
				return fmt.Errorf("知识库被聚合库 %s 引用，先解除引用再删除", kb.ID)
			}
		}
	}
	return nil
}

// Move KB 移动文件夹（30.6c；纯 DAO，collection 无目录语义）
func (s *KBService) Move(id, folderPath string) (*KBInfo, error) {
	kb, err := s.store.KB().Get(id)
	if err != nil {
		return nil, err
	}
	if folderPath != "" {
		kb.FolderPath = folderPath
	}
	kb.UpdatedAt = time.Now().Unix()
	if err := s.store.KB().Update(kb); err != nil {
		return nil, err
	}
	return kb, nil
}

// SetConfig 更新 KB 配置并触发全库重解析（30.6c 拍板①方案 B：config_json
// 与 config.yaml 无关——前者是每库一份的 SQLite 台账配置，后者是全局应用
// 配置；变更通知机制不适用，全库重解析为自建编排）。reparse 循环复用
// DocService.Reparse 的建任务链（worker 池排队执行，embedStep 读 factory
// 登记的新配置）；旧索引由 embedStep 先删后建替换（含旧 embedding 维度）。
func (f *RetrievalKBFactory) RefreshConfig(kbID, configJSON string) KBConfig {
	cfg := ParseKBConfig(configJSON)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs[kbID] = cfg
	return cfg
}

// SetConfig 更新配置并触发全库重解析（30.6c 拍板①方案 B）。返回逐文档任务结果。
func (s *KBService) SetConfig(ctx context.Context, id, configJSON string,
	reparse func(docID string) (*KBTask, error)) (*KBInfo, []BatchItem, error) {
	kb, err := s.store.KB().Get(id)
	if err != nil {
		return nil, nil, err
	}
	// 解析合法性前置（坏配置拒绝落库——ParseKBConfig 防御性回退会吞错，这里显式校验）
	if !json.Valid([]byte(configJSON)) {
		return nil, nil, fmt.Errorf("config_json 非法 JSON")
	}
	if cfg := ParseKBConfig(configJSON); cfg.Store.Provider != "" &&
		cfg.Store.Provider != "chroma" && cfg.Store.Provider != "sqlite" && cfg.Store.Provider != "milvus" {
		return nil, nil, fmt.Errorf("未知存储 provider: %s", cfg.Store.Provider)
	}
	kb.ConfigJSON = configJSON
	kb.UpdatedAt = time.Now().Unix()
	if err := s.store.KB().Update(kb); err != nil {
		return nil, nil, err
	}
	s.kbFactory.RefreshConfig(id, configJSON)
	// 全库重解析：逐 doc 建任务（reparse 注入 DocService.Reparse，避依赖倒挂）
	docs, err := s.store.Doc().ListByKB(id)
	if err != nil {
		return nil, nil, err
	}
	items := make([]BatchItem, 0, len(docs))
	for i := range docs {
		if docs[i].ParseStatus == "processing" || docs[i].ParseStatus == "pending" {
			items = append(items, BatchItem{ID: docs[i].ID, OK: false, Error: "解析进行中，跳过"})
			continue
		}
		task, rerr := reparse(docs[i].ID)
		if rerr != nil {
			items = append(items, BatchItem{ID: docs[i].ID, OK: false, Error: rerr.Error()})
			continue
		}
		items = append(items, BatchItem{ID: docs[i].ID, OK: true, TaskID: task.ID})
	}
	_ = ctx
	return kb, items, nil
}

// GenerateProfile KB 描述 AI 生成（30.6c；复用 enhance LLM 装配与 summary
// prompt，采样库内 chunk 正文拼接近原文——对齐 WeKnora generated_profile）
func (s *KBService) GenerateProfile(ctx context.Context, id string) (*KBInfo, error) {
	kb, err := s.store.KB().Get(id)
	if err != nil {
		return nil, err
	}
	client, _ := enhanceLLMHook("") // 31.5m：KB 级 enhance 模型摘除，回落 is_default 条目
	if client == nil {
		return nil, fmt.Errorf("generate profile: enhance LLM 未装配")
	}
	// 采样 chunk 正文（正文在向量库，经 ChunkEditor.GetChunk 回查；上限 20 块）
	idx, err := s.kbFactory.CreateIndexer(ctx, id)
	if err != nil {
		return nil, err
	}
	editor, ok := idx.(indexer.ChunkEditor)
	if !ok {
		return nil, fmt.Errorf("%w: indexer %T", indexer.ErrChunkOpUnsupported, idx)
	}
	metas, err := s.store.Chunk().ListByKB(id)
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	count := 0
	for i := range metas {
		if count >= 20 {
			break
		}
		ch, gerr := editor.GetChunk(ctx, "kb_"+id+"_chunks", metas[i].ID)
		if gerr != nil {
			continue
		}
		sb.WriteString(ch.Text)
		sb.WriteString("\n")
		count++
	}
	if count == 0 {
		return nil, fmt.Errorf("generate profile: KB %s 无可采样 chunk", id)
	}
	resp, err := invokeText(ctx, client, RenderSummaryPrompt("中文", sb.String()[:min(len(sb.String()), enhanceSummaryLimit)]))
	if err != nil {
		return nil, err
	}
	var profile struct {
		Summary string   `json:"summary"`
		Topics  []string `json:"topics"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp)), &profile); err != nil {
		return nil, err
	}
	kb.Description = profile.Summary
	kb.UpdatedAt = time.Now().Unix()
	if err := s.store.KB().Update(kb); err != nil {
		return nil, err
	}
	return kb, nil
}

// chunkMetaEnrichProvider 台账富化实现（31.5r 对齐 WeKnora
// processSearchResultsAtRevisions）：批量 ListByIDs + doc 表文件名回查。
type chunkMetaEnrichProvider struct {
	store *Store
}

// EnrichChunks 批量富化（缺失 ID=Found false 保留命中——gq 纯向量行）。
func (c chunkMetaEnrichProvider) EnrichChunks(ctx context.Context, ids []string) map[string]knowledgebase.ChunkEnrich {
	metas, err := c.store.Chunk().ListByIDs(ids)
	if err != nil {
		return map[string]knowledgebase.ChunkEnrich{}
	}
	// 文档标题回查（rerank passage 第一段；对齐 WK KnowledgeTitle 来自 Knowledge 表）
	docIDs := make([]string, 0)
	for _, m := range metas {
		docIDs = append(docIDs, m.DocID)
	}
	docNames := map[string]string{}
	if len(docIDs) > 0 {
		var docs []KBDoc
		if err := c.store.db.Where("id IN ?", docIDs).Find(&docs).Error; err == nil {
			for i := range docs {
				// passage 标题源对齐 WeKnora ModelPassage 的 KnowledgeTitle——
				// Title 空回退 FileName（WK 回退序 KnowledgeTitle→KnowledgeFilename）
				title := docs[i].Title
				if title == "" {
					title = docs[i].FileName
				}
				docNames[docs[i].ID] = title
			}
		}
	}
	out := make(map[string]knowledgebase.ChunkEnrich, len(metas))
	for id, m := range metas {
		// image_vector 等纯向量行不参与检索正文（对齐 WK isSearchableChunk
		// 类型白名单——image_* 台账行在检索面由 search_service 处理）
		var qs []string
		if m.QuestionsJSON != "" {
			_ = json.Unmarshal([]byte(m.QuestionsJSON), &qs)
		}
		// 31.5t：ImageInfo → caption/OCR 富化文本（对齐 WeKnora EnrichedPassage
		// ——去重、≠正文）
		imgTexts := imageTextsFromInfo(m.ImageInfo, m.Content)
		// 31.5x：台账 MetadataJSON 自由键回灌（诊断案例 title/root_cause_brief/
		// hit_count 等检索消费方依赖；向量固定键不在台账自由键列）
		var freeMeta map[string]any
		if m.MetadataJSON != "" {
			_ = json.Unmarshal([]byte(m.MetadataJSON), &freeMeta)
		}
		out[id] = knowledgebase.ChunkEnrich{
			Content:       m.Content,
			ContextHeader: m.ContextHeader,
			FileName:      docNames[m.DocID],
			Enabled:       m.Enabled,
			Found:         true,
			Questions:     qs,
			ImageTexts:    imgTexts,
			Metadata:      freeMeta,
		}
	}
	if missed := diffIDs(ids, out); len(missed) > 0 {
		// 定位日志（不该为空）：按 chunk_id 查台账常态必有行（向量行主键
		// 即台账 id）；查空=行 id 与台账错位/台账缺行（对齐 enrichStage 的
		// ENRICH_DEBUG，双端对账）
		logger.Info(logComponent).
			Str("event_type", "ENRICH_MISS_DEBUG").
			Int("requested", len(ids)).
			Int("found", len(out)).
			Strs("missed_chunk_ids", missed).
			Msg("enrich ledger lookup missed rows (chunk_id not in ledger)")
	}
	return out
}

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 日志组件
const logComponent = logger.ComponentAgentServer

// ──────────────────────────── 导出函数 ────────────────────────────
// NewKBService 构造 KBService
func NewKBService(store *Store, kbFactory *RetrievalKBFactory) (*KBService, error) {
	return &KBService{store: store, kbFactory: kbFactory}, nil
}

// NewRetrievalKBFactory 构造 collection 生命周期接线（dataDir 为空时 CreateCollection 必然失败，
// 供回滚用例与调用方校验）
func NewRetrievalKBFactory(dataDir string) *RetrievalKBFactory {
	return &RetrievalKBFactory{dataDir: dataDir, stores: make(map[string]vs.VectorStore),
		configs: make(map[string]KBConfig), indexers: make(map[string]indexer.Indexer)}
}

// SetParentContentProvider 注入父块正文提供者（Domain 装配期调用一次；
// 31.5c 统一检索接口——检索差异化走配置与 provider 输入，调用方不再各自编排）。
// SetChunkEnrichProvider 注入命中富化提供者（31.5r）。
func (f *RetrievalKBFactory) SetChunkEnrichProvider(p knowledgebase.ChunkEnrichProvider) {
	f.enrichProvider = p
}

// SetParentContentProvider 注入父块内容提供者（31.5r）。
func (f *RetrievalKBFactory) SetParentContentProvider(p knowledgebase.ParentContentProvider) {
	f.parentProvider = p
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// resolveKBIndexType kbconfig 检索模式字符串 → common.IndexTypeKind
// （"bm25"→BM25、"hybrid"→Hybrid、缺省 vector——对齐 embedStep 既有默认）
func resolveKBIndexType(s string) common.IndexTypeKind {
	switch s {
	case "bm25":
		return common.IndexTypeBM25
	case "hybrid":
		return common.IndexTypeHybrid
	default:
		return common.IndexTypeVector
	}
}

// imageTextsFromInfo 解析 ImageInfo JSON → caption/OCR 文本列表（31.5t；
// 去重与空值过滤，正文本身不再重复）
func imageTextsFromInfo(infoJSON, body string) []string {
	if infoJSON == "" {
		return nil
	}
	var info map[string]any
	if json.Unmarshal([]byte(infoJSON), &info) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, key := range []string{"caption", "ocr"} {
		v, _ := info[key].(string)
		v = strings.TrimSpace(v)
		if v == "" || v == strings.TrimSpace(body) || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// diffIDs 返回 ids 中未出现在 out 键集里的部分（上限 20 条防刷屏）。
func diffIDs(ids []string, out map[string]knowledgebase.ChunkEnrich) []string {
	missed := make([]string, 0)
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			missed = append(missed, id)
			if len(missed) >= 20 {
				break
			}
		}
	}
	return missed
}
