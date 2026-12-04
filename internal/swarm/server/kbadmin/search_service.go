package kbadmin

// SearchService 检索测试编排（30.6b spec §2-§4）：三类型 KB 统一经
// KnowledgeBase.Retrieve（factory.CreateKnowledgeBase 构造）；跨库聚合直调
// 13.2x RetrieveMultiKBWithSource（聚合逻辑零新增）。徽标：生成问题逐条精确
// （metadata kind），向量/稀疏/混合按 KB IndexType 打 mode 级（spec 偏差 1）。

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SearchService 检索测试编排（30.6b 真实现）
type SearchService struct {
	// store kbadmin SQLite 台账（enabled 回查）
	store *Store
	// kbFactory KB 实例构造接线（具体类型直调，同 KBService/ChunkService 拍板）
	kbFactory *RetrievalKBFactory
}

// SearchTestRequest kb.search.test 请求（spec §3 全参数）
type SearchTestRequest struct {
	// KBID 主库标识（必填）
	KBID string
	// KBIDs 跨库聚合成员（可选，方案 α：显式传值时对这组库聚合检索）
	KBIDs []string
	// Query 检索文本
	Query string
	// TopK 请求级条数（真值链：请求 → KB config → 5）
	TopK int
	// ScoreThreshold 请求级阈值（nil = 走 KB config，仍无则不限制）
	ScoreThreshold *float64
	// UseGeneratedQuestions 生成问题召回开关（显式传值临时覆盖 KB config）
	UseGeneratedQuestions *bool
	// Rerank 请求级 rerank 覆盖（31.5b 反馈：rerank 从新建向导迁移至检索测试；
	// nil = 走 KB config（默认 config.yaml 全局段））
	Rerank *RerankConfig
}

// SearchHit kb.search.test 单条命中（spec §4 响应契约）
type SearchHit struct {
	// Text 命中正文
	Text string `json:"text"`
	// Score 相关性分数（多库聚合 = 跨库最大值）
	Score float64 `json:"score"`
	// DocID 来源文档
	DocID string `json:"doc_id,omitempty"`
	// ChunkID 分块标识（生成问题条目指原文块）
	ChunkID string `json:"chunk_id,omitempty"`
	// FileName 来源文档名（回查 kb_doc；展示用，缺失留空）
	FileName string `json:"file_name,omitempty"`
	// Locators 原文定位原文（kb_chunk_meta.locators_json 原样透传，前端 parseLocators 消费）
	Locators string `json:"locators,omitempty"`
	// Source 召回来源徽标：generated_question（逐条精确）/ vector / sparse / hybrid（mode 级；
	// 31.5d：hybrid 模式下 legs 非空时以条目级 legs 为准）
	Source string `json:"source"`
	// GraphTruncations 图检索截断原因（31.5v 对齐 WeKnora truncation_reasons
	// ——graph 路径上限裁剪时记录，调用方据此判断结果完整性）
	GraphTruncations []string `json:"graph_truncations,omitempty"`
	// Legs 条目级命中来源（31.5d hybrid 融合标注 metadata kb_hybrid_legs 透传：
	// vector / sparse / vector+sparse；非 hybrid 或旧数据为空）
	Legs string `json:"legs,omitempty"`
	// VectorScore 向量腿原始分（余弦相似度；legs 含 vector 时有效）
	VectorScore float64 `json:"vector_score,omitempty"`
	// SparseScore 关键词腿原始分（-bm25 归一；legs 含 sparse 时有效）
	SparseScore float64 `json:"sparse_score,omitempty"`
	// KBIDs 多库聚合时的来源库并集（单库为空）
	KBIDs []string `json:"kb_ids,omitempty"`
	// Metadata 向量条目元数据透传
	Metadata map[string]any `json:"metadata,omitempty"`
	// Enabled 台账启停标记（缺行视为 true——生成问题条目 chunk_id 指原文块）
	Enabled bool `json:"enabled"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSearchService 构造 SearchService
func NewSearchService(store *Store, kbFactory *RetrievalKBFactory) *SearchService {
	return &SearchService{store: store, kbFactory: kbFactory}
}

// Test 检索测试主链（spec §4 编排顺序固定：构造实例 → 检索/聚合 → 生成问题
// 过滤 → 徽标 → enabled 回查）
func (s *SearchService) Test(ctx context.Context, req SearchTestRequest) ([]SearchHit, error) {
	kbType, err := s.kbType(ctx, req.KBID)
	if err != nil {
		return nil, err
	}
	// 31.5b 修复：config 登记是进程内存态（建库/改配置时登记），服务重启/域重建后
	// 直接检索测试 → factory 未登记 → "kb %s config 未登记"。此处从台账 config_json
	// 懒登记（CreateCollection 对 chroma get-or-create 幂等，重复调用安全）
	if _, ok := s.kbFactory.Config(req.KBID); !ok {
		kb, gerr := s.store.KB().Get(req.KBID)
		if gerr != nil {
			return nil, gerr
		}
		if cerr := s.kbFactory.CreateCollection(ctx, req.KBID, kb.ConfigJSON); cerr != nil {
			return nil, cerr
		}
	}
	mainKB, err := s.kbFactory.CreateKnowledgeBaseWithRerank(ctx, req.KBID, kbType, req.Rerank)
	if err != nil {
		return nil, err
	}
	// 31.5m：KB 级检索配置摘除——检索参数全部走请求级 + 代码默认

	retrievalCfg := &common.RetrievalConfig{
		TopK: searchTopK(req.TopK),
		// 31.5i：keyword_threshold → 关键词腿融合前阈值（WeKnora keywords
		// min_score 对齐——双路各自独立带参召回 → RRF → rerank → 阈值）。
		// 31.5m：KB 级检索配置摘除，代码默认内化（resolvedRetrievalDefaults）
		SparseScoreThreshold: ptrFloat64(resolvedRetrievalDefaults().KeywordThreshold),
	}
	// 31.5h：请求级阈值覆盖向量腿（hybrid 余弦阈值语义，31.5 E3e）；
	// 31.5m：无请求级阈值 → nil（向量路只 topK 不设阈值——31.5i 拍板口径）
	if req.ScoreThreshold != nil {
		retrievalCfg.ScoreThreshold = req.ScoreThreshold
	}

	type hitSeed struct {
		text     string
		score    float64
		docID    string
		chunkID  string
		metadata map[string]any
		kbIDs    []string
		sourceKB string // 徽标判定的库（单库=主库；多库=首见来源）
	}
	var seeds []hitSeed

	// ── 检索 / 聚合 ──
	if len(req.KBIDs) > 0 {
		kbs := make([]knowledgebase.KnowledgeBase, 0, len(req.KBIDs))
		for _, id := range req.KBIDs {
			t, gerr := s.kbType(ctx, id)
			if gerr != nil {
				// 软失败：成员库缺席跳过（对齐 RetrieveMultiKBGather 单库留空语义）
				logger.Warn(logComponent).Str("kb_id", id).Err(gerr).
					Msg("kb search test: member kb skipped")
				continue
			}
			kb, gerr := s.kbFactory.CreateKnowledgeBase(ctx, id, t)
			if gerr != nil {
				logger.Warn(logComponent).Str("kb_id", id).Err(gerr).
					Msg("kb search test: member kb construct failed")
				continue
			}
			kbs = append(kbs, kb)
		}
		if len(kbs) == 0 {
			return []SearchHit{}, nil
		}
		merged, err := knowledgebase.RetrieveMultiKBWithSource(ctx, kbs, req.Query, retrievalCfg, &retrievalCfg.TopK)
		if err != nil {
			return nil, err
		}
		for i := range merged {
			m := merged[i]
			seed := hitSeed{text: m.Text, score: m.Score, metadata: m.Metadata, kbIDs: m.KbIDs, sourceKB: req.KBID}
			seed.docID = metaStr(m.Metadata, "doc_id")
			if seed.docID == "" {
				seed.docID = metaStr(m.Metadata, "document_id") // 13.x MergeChunkMetadata 键名（31.5c 反馈：file_name 恒空根因）
			}
			seed.chunkID = metaStr(m.Metadata, "chunk_id")
			if seed.chunkID == "" {
				seed.chunkID = metaStr(m.Metadata, "chunk_id_field")
			}
			seeds = append(seeds, seed)
		}
	} else {
		// 31.5z：管线顺序对齐 WeKnora chat pipeline——主链 RetrieveRaw（enrich
		// 止）→ 扩展合并去重 → 统一 rerank → 父块回捞（search → expansion
		// merge → dedupe → rerank → parent expansion 同构）
		results, err := mainKB.(*knowledgebase.SimpleKnowledgeBase).RetrieveRaw(ctx, req.Query, retrievalCfg)
		if err != nil {
			return nil, err
		}
		for i := range results {
			r := results[i]
			chunkID := r.ChunkID
			if chunkID == "" {
				chunkID = metaStr(r.Metadata, "chunk_id")
			}
			docID := r.DocID
			if docID == "" {
				docID = metaStr(r.Metadata, "doc_id")
			}
			if docID == "" {
				docID = metaStr(r.Metadata, "document_id") // 13.x MergeChunkMetadata 键名（31.5c 反馈：file_name 恒空根因）
			}
			seeds = append(seeds, hitSeed{text: r.Text, score: r.Score, docID: docID,
				chunkID: chunkID, metadata: r.Metadata, sourceKB: req.KBID})
		}
	}

	// 31.5v：图检索截断原因透传（payload meta——对齐 WeKnora
	// truncation_reasons；仅图路径命中带 metadata 键）
	truncReasons := []string{}
	seenReason := map[string]bool{}
	for i := range seeds {
		if raw, ok := seeds[i].metadata["graph_truncation_reasons"].([]string); ok {
			for _, r := range raw {
				if !seenReason[r] {
					seenReason[r] = true
					truncReasons = append(truncReasons, r)
				}
			}
		}
	}

	// ── 生成问题开关 ──
	// 31.5m：KB 级开关摘除，代码默认 true，请求级临时覆盖
	useGQ := resolvedRetrievalDefaults().UseGeneratedQuestions
	if req.UseGeneratedQuestions != nil {
		useGQ = *req.UseGeneratedQuestions // 请求级临时覆盖（spec §4）
	}

	// ── 徽标 + 批量回查富化（31.5r 对齐 WeKnora
	// processSearchResultsAtRevisions：命中仅带主键/分数 → 台账批量回查补
	// 富字段 Text=Content/Locators/Enabled/ContextHeader）──
	mainIndexType := resolveKBIndexType(resolvedRetrievalDefaults().IndexType)
	docNames := map[string]string{} // docID → file_name 回查缓存（31.5b 前端展示消费）
	allIDs := make([]string, 0, len(seeds))
	for i := range seeds {
		if seeds[i].chunkID != "" {
			allIDs = append(allIDs, seeds[i].chunkID)
		}
	}
	metaByID, merr := s.store.Chunk().ListByIDs(allIDs)
	if merr != nil {
		return nil, merr
	}
	hits := make([]SearchHit, 0, len(seeds))
	for i := range seeds {
		sd := &seeds[i]
		kind, _ := sd.metadata["kind"].(string)
		if kind == "generated_question" && !useGQ {
			continue
		}
		hit := SearchHit{
			Text: sd.text, Score: sd.score, DocID: sd.docID, ChunkID: sd.chunkID,
			KBIDs: sd.kbIDs, Metadata: sd.metadata, Enabled: true,
			Source: indexTypeBadge(mainIndexType),
		}
		// 31.5d：hybrid 条目级命中来源 + 双路原始分（spec 偏差 1 的回收半边）
		hit.Legs, _ = sd.metadata["kb_hybrid_legs"].(string)
		hit.VectorScore, _ = sd.metadata["kb_vector_score"].(float64)
		hit.SparseScore, _ = sd.metadata["kb_sparse_score"].(float64)
		if kind == "generated_question" {
			hit.Source = "generated_question" // 逐条精确（spec 偏差 1 例外半边）
		}
		hit.GraphTruncations = truncReasons
		if sd.chunkID != "" {
			if meta, ok := metaByID[sd.chunkID]; ok {
				hit.Enabled = meta.Enabled
				hit.Locators = meta.LocatorsJSON // 原文定位原样透传（前端 parseLocators 消费）
				// 31.5r：富化职责在 SimpleKB.Retrieve 内部（enrichStage，rerank
				// 前）——本层不覆盖 Text（父块回捞文本不能被子块 Content 冲掉）
				if meta.ContextHeader != "" {
					if hit.Metadata == nil {
						hit.Metadata = map[string]any{}
					}
					hit.Metadata["context_header"] = meta.ContextHeader
				}
				if !meta.Enabled {
					continue // 停用块剔除（spec §4；topK 截取后过滤，偏差 3）
				}
			} // 缺行视为 true（生成问题条目 chunk_id 指原文块，原文块行已查）
		}
		if sd.docID != "" {
			name, ok := docNames[sd.docID]
			if !ok {
				if doc, err := s.store.Doc().Get(sd.docID); err == nil {
					name = doc.FileName
				}
				docNames[sd.docID] = name
			}
			hit.FileName = name
		}
		hits = append(hits, hit)
	}
	// 31.5n：基础去重（WeKnora merge 插件 Step2/Step8 对齐——ID + 文本签名）
	hits = dedupeHits(hits)
	// 31.5t：跨库近重复合并（WeKnora removePartialOverlaps 对齐——子串包含
	// 或 token 重叠 0.85/独有词 2%/规模比 3）
	hits = removePartialOverlaps(hits)

	// ── 31.5z：查询扩展兜底（WeKnora runQueryExpansion 一比一——首轮召回
	// 不足（结果数 < topK）且开关开启时，生成 ≤5 个本地变体仅走关键词路
	// 检索（阈值放宽 ×0.8、向量腿关闭——变体嵌入与原 query 几乎相同无增益），
	// 结果并入统一去重。此时全链尚为 chunk 本体文本（父块未回捞）——
	// partial overlap 对撞不可能，与 WK merge 阶段同语义）
	if resolvedRetrievalDefaults().EnableQueryExpansion &&
		len(hits) < max(1, resolvedRetrievalDefaults().TopK) {
		if kwKB, ok := mainKB.(*knowledgebase.SimpleKnowledgeBase); ok {
			topK := resolvedRetrievalDefaults().TopK
			expTopK := topK * 2
			expKwTh := resolvedRetrievalDefaults().KeywordThreshold * 0.8
			for _, variant := range ExpandQueries(req.Query) {
				res, xerr := kwKB.RetrieveKeywordOnly(ctx, variant, expTopK, ptrFloat64(expKwTh))
				if xerr != nil {
					logger.Warn(logComponent).Str("query", variant).Err(xerr).
						Msg("query expansion variant search failed")
					continue
				}
				for _, r := range res {
					chunkID := r.ChunkID
					if chunkID == "" {
						chunkID = metaStr(r.Metadata, "chunk_id")
					}
					if chunkID == "" {
						continue // 变体命中无主键（不应发生——固定键集）
					}
					docID := r.DocID
					if docID == "" {
						docID = metaStr(r.Metadata, "knowledge_id")
					}
					hits = append(hits, SearchHit{
						Text: r.Text, Score: r.Score, DocID: docID, ChunkID: chunkID,
						KBIDs: []string{req.KBID}, Metadata: map[string]any{
							"chunk_id": chunkID, "expansion": true,
						}, Enabled: true, Source: "expansion",
					})
				}
			}
					// 扩展并入后统一去重（WeKnora merge 插件同款——ID+文本签名+
			// partial overlap；此刻全链为 chunk 本体文本，父块未回捞，对撞
			// 不可能——31.5z 初版误删父块回归的根因已由管线顺序对齐消除）
			hits = dedupeHits(hits)
			hits = removePartialOverlaps(hits)
		}
	}
		// ── 31.5z：统一 rerank + 父块回捞（扩展合并去重之后——对齐 WeKnora
	// search → expansion merge → dedupe → rerank → parent expansion 顺序；
	// rerank 打分对象=chunk 本体 passage，父块上下文扩展在其后）
	if skb, ok := mainKB.(*knowledgebase.SimpleKnowledgeBase); ok {
		rr := make([]common.RetrievalResult, 0, len(hits))
		for i := range hits {
			md := hits[i].Metadata
			if md == nil {
				md = map[string]any{}
			}
			md["__hit_idx"] = i // 索引映射（gq/正文可能同 chunk_id，不能按 ID 重排）
			rr = append(rr, common.RetrievalResult{
				Text: hits[i].Text, Score: hits[i].Score, ChunkID: hits[i].ChunkID,
				DocID: hits[i].DocID, Metadata: md,
			})
		}
		rr = knowledgebase.ApplyRerankStage(ctx, skb.RerankEndpoint(), req.Query, rr)
		rr = knowledgebase.ApplyParentStage(ctx, skb.ParentProvider(), rr)
		ordered := make([]SearchHit, len(hits))
		filled := make([]bool, len(hits))
		for i := range rr {
			idx, _ := rr[i].Metadata["__hit_idx"].(int)
			if idx < 0 || idx >= len(hits) {
				continue
			}
			ordered[idx] = hits[idx]
			filled[idx] = true
			if rr[i].Text != "" {
				ordered[idx].Text = rr[i].Text
			}
			for k, v := range rr[i].Metadata {
				if k == "__hit_idx" {
					continue
				}
				if _, exists := ordered[idx].Metadata[k]; !exists {
					ordered[idx].Metadata[k] = v
				}
			}
		}
		final := make([]SearchHit, 0, len(hits))
		for i := range rr {
			idx, _ := rr[i].Metadata["__hit_idx"].(int)
			if idx >= 0 && idx < len(hits) && filled[idx] {
				final = append(final, ordered[idx])
				filled[idx] = false
			}
		}
		for i := range ordered {
			if filled[i] {
				final = append(final, ordered[i])
			}
		}
		hits = final
	}

	// 31.5l 批 B：image 证据合并（WeKnora InheritImageEvidence 对齐）——
	// 同 image_path 的 image_vector 命中与 caption/ocr 命中去重：保留文本命中
	// （rerank/回答上下文更稳），继承图片证据标记（kb_image_evidence=true）
	return mergeImageEvidence(hits), nil
}

// dedupeHits 基础去重（WeKnora removeDuplicateResults 基础语义——按命中实体
// ID + 内容签名保留首个；rerank 是否配置均执行：WeKnora merge 插件在 rerank
// 之后无条件运行，selectInputResults 无 rerank 时回落 search 结果）。
// 30.4 差异：我们的生成问题命中是独立台账 chunk（chunk_id 映射原文块，
// spec 偏差 1 例外半边）——WeKnora 无此形态（questions 存 chunk metadata 不产
// 独立命中），去重键区分 gq 视图（同原文块的 gq 命中与正文命中不互斥）。
func dedupeHits(hits []SearchHit) []SearchHit {
	seenID := map[string]bool{}
	seenText := map[string]bool{}
	out := make([]SearchHit, 0, len(hits))
	for _, h := range hits {
		id, _ := h.Metadata["chunk_id"].(string)
		idKey := id
		if h.Source == "generated_question" {
			idKey = id + "|gq"
		}
		key := strings.TrimSpace(h.Text)
		// 31.5m 顺手修（基线既有红）：同 chunk_id 去重此前 seenID 只记不查，
		// 同块不同文本命中重复保留；gq 条目 idKey 带 |gq 后缀视图独立
		if idKey != "" && seenID[idKey] {
			continue
		}
		if key != "" && seenText[key] {
			continue
		}
		if idKey != "" {
			seenID[idKey] = true
		}
		if key != "" {
			seenText[key] = true
		}
		out = append(out, h)
	}
	return out
}

// mergeImageEvidence 同 image_path 去重：image_vector 命中被 caption/ocr 命中
// 吸收（保留方 metadata 标 kb_image_evidence=true 供前端取原图）；无冲突原样。
func mergeImageEvidence(hits []SearchHit) []SearchHit {
	isVector := func(h SearchHit) bool {
		st, _ := h.Metadata["source_type"].(string)
		return st == "image_vector"
	}
	byPath := map[string]int{}
	kept := make([]SearchHit, 0, len(hits))
	for _, h := range hits {
		path, _ := h.Metadata["image_path"].(string)
		if path != "" {
			if i, ok := byPath[path]; ok {
				prevIsVector := isVector(kept[i])
				// 同图冲突：保留文本命中，吸收 vector 命中的证据
				if isVector(h) && !prevIsVector {
					if kept[i].Metadata == nil {
						kept[i].Metadata = map[string]any{}
					}
					kept[i].Metadata["kb_image_evidence"] = true
					continue
				}
				if !isVector(h) && prevIsVector {
					h.Metadata["kb_image_evidence"] = true
					kept[i] = h
					continue
				}
			} else {
				byPath[path] = len(kept)
			}
		}
		kept = append(kept, h)
	}
	return kept
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// kbType 读 kb_info 归属类型（主库必查；不存在 → ErrKBNotFound）
func (s *SearchService) kbType(_ context.Context, kbID string) (string, error) {
	kb, err := s.store.KB().Get(kbID)
	if err != nil {
		return "", err
	}
	return kb.Type, nil
}

// searchTopK 真值链：请求 → 代码默认 30（31.5h 对齐 WeKnora embedding_top_k=30：
// 大召回粗筛 + rerank 精排兜底；非零即采用。31.5m：KB config 级摘除）
func searchTopK(req int) int {
	if req != 0 {
		return req
	}
	return defaultRetrievalTopK
}

// ptrFloat64 浮点指针助手（检索默认阈值构造；地址不可取常量故经变量）
func ptrFloat64(v float64) *float64 { return &v }

// indexTypeBadge mode 级徽标（spec 偏差 1：hybrid 条目级来源不可得）
func indexTypeBadge(t common.IndexTypeKind) string {
	switch t {
	case common.IndexTypeBM25:
		return "sparse"
	case common.IndexTypeHybrid:
		return "hybrid"
	default:
		return "vector"
	}
}

// metaStr metadata 字符串字段安全读取
func metaStr(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
