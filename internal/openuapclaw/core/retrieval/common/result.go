package common

// ──────────────────────────── 结构体 ────────────────────────────

// SearchResult 搜索结果数据模型。
// Python: retrieval/common/retrieval_result.py (SearchResult)
type SearchResult struct {
	// ID 结果 ID
	ID string `json:"id"`
	// Text 文本内容
	Text string `json:"text"`
	// Score 相关性分数
	Score float64 `json:"score"`
	// Metadata 元数据（chunk 存储态；检索期标注一律走 Annot，严禁写入）
	Metadata map[string]any `json:"metadata"`
	// Annot 检索期标注（nil=无标注；hybrid 双路腿标注等，wire 顶层字段唯一来源）
	Annot *RetrievalAnnotations `json:"-"`
}

// GraphTriple 命中三元组溯源摘要（graph_retriever stampSourceTriples 写入）。
type GraphTriple struct {
	// Kind 三元组形态（relationship / settle_edge 等）
	Kind string `json:"kind"`
	// Subject 主语
	Subject string `json:"subject"`
	// Predicate 谓语
	Predicate string `json:"predicate"`
	// Object 宾语
	Object string `json:"object"`
}

// RetrievalAnnotations 检索期标注（typed carrier）：检索过程中产生的、
// 仅对本次检索有意义的标注（命中来源/双路原始分/生成问题命中/图扩展标记）。
// 严禁写入 Metadata——Metadata 只承载 chunk 存储态，wire 出口只从本载体
// 映射到 SearchHit 顶层字段（2026-12-18 用户拍板：不再"打标再剥离"）。
type RetrievalAnnotations struct {
	// Legs hybrid 条目级命中来源："vector" / "sparse" / "vector+sparse"
	Legs string
	// VectorScore 向量腿原始分（余弦相似度；legs 含 vector 时有效）
	VectorScore float64
	// SparseScore 关键词腿原始分（-bm25 归一；legs 含 sparse 时有效）
	SparseScore float64
	// GQHit 生成问题命中（gq_merge 归并打标）
	GQHit bool
	// GQQuestions 本次命中的生成问题列表
	GQQuestions []string
	// GraphExpanded 图扩展召回（仅被三元组捞回的 chunk 打标）
	GraphExpanded bool
	// GraphSourceTriples 锚定三元组溯源摘要（多条去重并集）
	GraphSourceTriples []GraphTriple
	// TruncationReasons 图检索截断原因（去重追加）
	TruncationReasons []string
	// BaseScore rerank 前融合分（rerank_stage 写；rerank 分回写 Score 前保真）
	BaseScore float64
	// Expansion 查询扩展变体召回（RunRetrievePipeline ①阶段打标）
	Expansion bool
	// RawScore 源库原始分（chroma/milvus 度量换算保真；nil=未换算）
	RawScore *float64
	// RawScoreScaled 缩放到 [0,1] 的原始分（nil=未换算）
	RawScoreScaled *float64
}

// RetrievalResult 检索结果数据模型。
// Python: retrieval/common/retrieval_result.py (RetrievalResult)
type RetrievalResult struct {
	// Text 文本内容
	Text string `json:"text"`
	// Score 相关性分数
	Score float64 `json:"score"`
	// Metadata 元数据
	Metadata map[string]any `json:"metadata"`
	// DocID 文档 ID
	DocID string `json:"doc_id,omitempty"`
	// ChunkID 分块 ID
	ChunkID string `json:"chunk_id,omitempty"`
	// Annot 检索期标注（nil=无标注；编排各阶段透传/合并）
	Annot *RetrievalAnnotations `json:"-"`
}

// EnsureAnnot 返回行的标注载体（nil 时初始化并挂回）。
func (r *RetrievalResult) EnsureAnnot() *RetrievalAnnotations {
	if r.Annot == nil {
		r.Annot = &RetrievalAnnotations{}
	}
	return r.Annot
}

// MergeAnnot 把 src 的标注并入 dst（nil 安全；并集/取或语义——与旧
// metadata 键并集同语义）。dst 与 src 可为同一行（幂等）。
func (r *RetrievalResult) MergeAnnot(src *RetrievalAnnotations) {
	if src == nil {
		return
	}
	a := r.EnsureAnnot()
	if a.Legs == "" {
		a.Legs = src.Legs
	}
	if a.VectorScore == 0 {
		a.VectorScore = src.VectorScore
	}
	if a.SparseScore == 0 {
		a.SparseScore = src.SparseScore
	}
	if src.GQHit {
		a.GQHit = true
		for _, q := range src.GQQuestions {
			a.GQQuestions = append(a.GQQuestions, q)
		}
	}
	if src.GraphExpanded {
		a.GraphExpanded = true
	}
	if src.Expansion {
		a.Expansion = true
	}
	if src.BaseScore != 0 {
		a.BaseScore = src.BaseScore
	}
	if src.RawScore != nil && (a.RawScore == nil || *src.RawScore > *a.RawScore) {
		v := *src.RawScore
		a.RawScore = &v
	}
	if src.RawScoreScaled != nil && (a.RawScoreScaled == nil || *src.RawScoreScaled > *a.RawScoreScaled) {
		v := *src.RawScoreScaled
		a.RawScoreScaled = &v
	}
	if len(src.GraphSourceTriples) > 0 {
		seen := map[string]bool{}
		for _, t := range a.GraphSourceTriples {
			seen[t.Subject+"|"+t.Predicate+"|"+t.Object] = true
		}
		for _, t := range src.GraphSourceTriples {
			if !seen[t.Subject+"|"+t.Predicate+"|"+t.Object] {
				a.GraphSourceTriples = append(a.GraphSourceTriples, t)
			}
		}
	}
	for _, reason := range src.TruncationReasons {
		dup := false
		for _, have := range a.TruncationReasons {
			if have == reason {
				dup = true
				break
			}
		}
		if !dup {
			a.TruncationReasons = append(a.TruncationReasons, reason)
		}
	}
}

// MultiKBRetrievalResult 多知识库聚合检索结果数据模型。
// 多 KB 并行检索按 text 聚合去重后的出口契约：Score 为跨 KB 融合
// 最大值，RawScore/RawScoreScaled 保真源库分数，KbIDs 记录命中的
// 全部知识库。
// Python: openjiuwen/core/retrieval/common/retrieval_result.py (MultiKBRetrievalResult)
// RawScore/RawScoreScaled 用 float64 非指针——13.27 构造点默认值
// 回落使实际数据流恒非 None；metadata 显式 None 理论路径归档 spec §8-3。
type MultiKBRetrievalResult struct {
	// Text 文本内容（聚合键）
	Text string `json:"text"`
	// Score 跨 KB 融合分数（最大值）
	Score float64 `json:"score"`
	// RawScore 源库原始分数
	RawScore float64 `json:"raw_score"`
	// RawScoreScaled 缩放到 [0,1] 的原始分数
	RawScoreScaled float64 `json:"raw_score_scaled"`
	// KbIDs 命中的知识库 ID 列表（无 omitempty——default_factory 先例，
	// nil 序列化为 null 由构造方初始化保证，同 Metadata 契约）
	KbIDs []string `json:"kb_ids"`
	// Metadata 元数据（同上无 omitempty）
	Metadata map[string]any `json:"metadata"`
	// Annot 检索期标注（首见行携带；跨库合并按 MergeAnnot 语义并入）
	Annot *RetrievalAnnotations `json:"-"`
}
