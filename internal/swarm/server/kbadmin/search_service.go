package kbadmin

// SearchService 检索测试编排（30.6b spec §2-§4）：三类型 KB 统一经
// KnowledgeBase.Retrieve（factory.CreateKnowledgeBase 构造）；跨库聚合直调
// 13.2x RetrieveMultiKBWithSource（聚合逻辑零新增）。徽标：生成问题逐条精确
// （metadata kind），向量/稀疏/混合按 KB IndexType 打 mode 级（spec 偏差 1）。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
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
	// KeywordThreshold 请求级关键词腿阈值覆盖（31.5 gse 词级分词批：nil =
	// 代码默认 0.3；原始 BM25 分数量纲随语料 df/块长漂移，检索测试面需要
	// 可调——与 ScoreThreshold 同款请求级覆盖模式）
	KeywordThreshold *float64
	// UseGeneratedQuestions 生成问题召回开关（显式传值临时覆盖 KB config）
	UseGeneratedQuestions *bool
	// Rerank 请求级 rerank 覆盖（31.5b 反馈：rerank 从新建向导迁移至检索测试；
	// nil = 走 KB config（默认 config.yaml 全局段））
	Rerank *RerankConfig
	// RerankEnabled rerank 显式开关（2026-12-05 spec §1.1：false = 显式跳过
	// rerank 腿——即使 per-KB/config.yaml 已配置；nil/true = 走三层回落链。
	// false 时以空 rerank 段覆盖 KB config，ResolveRerankEnabled 判定关闭）
	RerankEnabled *bool
	// WithAnswer 答案渲染开关（spec §1.2：true = 检索合并后取 chunks 经
	// config.yaml 主模型同步一次调用生成答案；0 结果不调 LLM）
	WithAnswer bool
}

// SearchTestResult kb.search.test 响应（2026-12-05 spec §1.5）：
// hits 既有契约不变；answer/answer_refs 仅 WithAnswer 且调用成功时存在。
type SearchTestResult struct {
	// Hits 检索命中（顺序即 <context id=N> 序号序，N 从 1 起）
	Hits []SearchHit `json:"hits"`
	// Answer LLM 答案原文（未开启答案渲染时为空）
	Answer string `json:"answer,omitempty"`
	// AnswerRefs 引用清单（与上下文 <context id=N> 一一对应，前端据此跳转）
	AnswerRefs []SearchAnswerRef `json:"answer_refs,omitempty"`
}

// SearchAnswerRef 答案引用条目
type SearchAnswerRef struct {
	// Ref 引用序号（context 中 <context id=N>）
	Ref int `json:"ref"`
	// ChunkID 来源分块
	ChunkID string `json:"chunk_id"`
	// DocID 来源文档
	DocID string `json:"doc_id"`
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
	// DocTitle 文档标题（对齐 WK KnowledgeTitle；<documents> 头 <title> 节点源，
	// 回查 doc.Title 透传，空由 buildDocumentHeader 回退 FileName）
	DocTitle string `json:"title,omitempty"`
	// Summary 文档 AI 摘要（doc.Summary 透传；<documents> 头 <description> 源，
	// 对齐 WK Description=summary）
	Summary string `json:"summary,omitempty"`
	// Locators 原文定位原文（kb_chunk_meta.locators_json 原样透传，前端 parseLocators 消费）
	Locators string `json:"locators,omitempty"`
	// Source 召回来源徽标：generated_question（逐条精确）/ vector / sparse / hybrid（mode 级；
	// 31.5d：hybrid 模式下 legs 非空时以条目级 legs 为准）
	Source string `json:"source"`
	// GQHit 问题增强命中（2026-12-10：gq 已在编排层换回正文——命中原因
	// =问题增强，区别于向量/关键词腿徽标）
	GQHit bool `json:"gq_hit,omitempty"`
	// Questions 命中的生成问题列表（gq 行换回正文时捕获的问题文本）
	Questions []string `json:"questions,omitempty"`
	// GraphTruncations 图检索截断原因（31.5v 对齐 WeKnora truncation_reasons
	// ——graph 路径上限裁剪时记录，调用方据此判断结果完整性）
	GraphTruncations []string `json:"graph_truncations,omitempty"`
	// Legs 条目级命中来源（31.5d hybrid 融合标注 metadata kb_hybrid_legs 透传：
	// vector / sparse / vector+sparse；非 hybrid 或旧数据为空）
	Legs string `json:"legs,omitempty"`
	// GraphExpanded 图扩展标志（graph_retriever_impl.go GraphExpansion 扩展
	// 打标；回落 SimpleKB 路径为 false——前端"图扩展"徽标消费）
	GraphExpanded bool `json:"graph_expanded,omitempty"`
	// GraphSourceTriples 命中三元组溯源（graph_retriever_impl.go
	// stampSourceTriples 打标：经三元组扩回的 chunk 挂其锚定三元组摘要
	// {kind,subject,predicate,object}——前端"命中三元组"展示消费）
	GraphSourceTriples []common.GraphTriple `json:"graph_source_triples,omitempty"`
	// VectorScore 向量腿原始分（余弦相似度；legs 含 vector 时有效）
	VectorScore float64 `json:"vector_score,omitempty"`
	// SparseScore 关键词腿原始分（-bm25 归一；legs 含 sparse 时有效）
	SparseScore float64 `json:"sparse_score,omitempty"`
	// BaseScore rerank 前融合分（rerank_stage Annot 保真；未走 rerank 时为 0）
	BaseScore float64 `json:"base_score,omitempty"`
	// Expansion 查询扩展变体召回标记（编排层 Annot 打标）
	Expansion bool `json:"expansion,omitempty"`
	// RawScore 源库原始分（chroma/milvus 度量换算保真；未换算为 0）
	RawScore float64 `json:"raw_score,omitempty"`
	// RawScoreScaled 缩放到 [0,1] 的源库原始分（未换算为 0）
	RawScoreScaled float64 `json:"raw_score_scaled,omitempty"`
	// KBIDs 多库聚合时的来源库并集（单库为空）
	KBIDs []string `json:"kb_ids,omitempty"`
	// Metadata 向量条目元数据透传
	Metadata map[string]any `json:"metadata,omitempty"`
	// Enabled 台账启停标记（缺行视为 true——生成问题条目 chunk_id 指原文块）
	Enabled bool `json:"enabled"`
	// MatchedImages 冻结的原图证据（image_evidence.go CaptureImageEvidence
	// 产出；vision 回答链 ContextImages 与前端命中图渲染消费）
	MatchedImages []MatchedImage `json:"matched_images,omitempty"`
}

// MetadataKBID 命中的来源库（聚合单库取 KBIDs 首元素；多库时非图片证据
// 场景不用——图片证据仅单库命中产生）
func (h SearchHit) MetadataKBID() string {
	if len(h.KBIDs) > 0 {
		return h.KBIDs[0]
	}
	return ""
}

// SearchEvent 检索流式事件（kb.search.stream 载荷，31.5 收编批）：phase =
// started / hits / answer_delta / done / error。对齐 WK 聊天流式检索呈现
// （RagPipelineProgress：检索中 → 命中上屏 → 答案流式）——检索测试面板不再
// 同步阻塞等全量结果。
type SearchEvent struct {
	// SearchID 流次标识（发起 RPC 应答下发，前端按此过滤事件）
	SearchID string `json:"search_id"`
	// Phase 事件相位
	Phase string `json:"phase"`
	// Hits 命中列表（phase=hits 时有值）
	Hits []SearchHit `json:"hits,omitempty"`
	// Delta 答案增量文本（phase=answer_delta 时有值）
	Delta string `json:"delta,omitempty"`
	// Answer 完整答案（phase=done 时有值，兜底校验用）
	Answer string `json:"answer,omitempty"`
	// Refs 引用映射（phase=done 时有值）
	Refs []SearchAnswerRef `json:"refs,omitempty"`
	// Error 错误信息（phase=error 时有值）
	Error string `json:"error,omitempty"`
	// ErrorCode 业务错误码（phase=error 时有值；KB_NOT_FOUND 等前端分流消费）
	ErrorCode string `json:"error_code,omitempty"`
}

// StreamTest 流式检索编排：started → hits（检索定稿一次性上屏）→
// answer_delta（LLM 流式增量）→ done（完整答案 + 引用映射）/ error。
// 0 结果不调 LLM（对齐 WeKnora CLI 语义：0 结果给诊断提示而非空答案）。
func (s *SearchService) StreamTest(ctx context.Context, req SearchTestRequest, searchID string, emit func(SearchEvent)) error {
	push := func(ev SearchEvent) {
		ev.SearchID = searchID
		emit(ev)
	}
	push(SearchEvent{Phase: "started"})
	start := time.Now()
	hits, err := s.retrieve(ctx, req)
	if err != nil {
		// 取消定位（2026-12-07）：streamCtx 独立于请求（Background+5min），运行期
		// Canceled 必有外部取消源——区分超时/取消并记录耗时，定位检索测试面板
		// 触发的 embedding context canceled 归属
		if errors.Is(err, context.Canceled) {
			logger.Error(logComponent).Str("event_type", "KB_SEARCH_CANCELED").
				Str("method", "SearchService.StreamTest").
				Int64("elapsed_ms", time.Since(start).Milliseconds()).
				Str("ctx_err", fmt.Sprint(ctx.Err())).
				Msg("search stream ctx canceled mid-retrieval (external cancel source)")
		}
		logger.Error(logComponent).Str("event_type", "KB_SEARCH_ERROR").
			Str("method", "SearchService.StreamTest").Err(err).
			Msg("kb search stream retrieve failed")
		push(SearchEvent{Phase: "error", Error: err.Error(), ErrorCode: searchEventErrCode(err)})
		return err
	}
	push(SearchEvent{Phase: "hits", Hits: hits})
	if !req.WithAnswer || len(hits) == 0 {
		// done 携带 Hits 兜底（2026-12-19 缺陷修复：gateway server_push 乱序
		// 防线二——即使 hits 帧因排队晚于 done 到达，前端在 done 里也能拿到
		// 完整命中列表渲染，不再出现"检索面板空"假象）
		push(SearchEvent{Phase: "done", Hits: hits})
		return nil
	}
	answer, refs, aerr := s.streamAnswer(ctx, req.Query, hits, req.KBID, push)
	if aerr != nil {
		push(SearchEvent{Phase: "error", Error: aerr.Error(), ErrorCode: searchEventErrCode(aerr), Hits: hits})
		return aerr
	}
	push(SearchEvent{Phase: "done", Answer: answer, Refs: refs, Hits: hits})
	return nil
}

// streamAnswer 答案流式生成（2026-12-05 spec §1.2-§1.4 的流式版）：hits 拼
// 上下文 → WeKnora default_kb 系统消息 + default_context 用户消息 → 主模型
// Stream 调用逐增量 emit；prompt 对齐 enhance 链路（enhanceLLMHook("") 回落）。
// buildAnswerMessages 构造回答消息：limit>0 且模型 supports_vision 时附命中原图
// （严格门控 answerModelSupportsVision；limit=0 纯文本）。
func (s *SearchService) buildAnswerMessages(client *llm.Model, hits []SearchHit, system, user string, limit int) model_clients.MessagesParam {
	if limit > 0 && answerModelSupportsVision(client) {
		images, _ := ContextImages(hits, limit)
		if len(images) > 0 {
			// 附图日志锚点（对齐 WeKnora attachContextImages 的 pipelineInfo
			// "context_images"——运维确认"图是否真给了 LLM"的观测点）
			logger.Info(logComponent).Str("event_type", "context_images").
				Str("method", "SearchService.streamAnswer").
				Int("count", len(images)).
				Int("hits_count", len(hits)).
				Int("limit", limit).
				Bool("vision_attached", true).
				Msg("kb search answer context images attached")
			parts := []llmschema.ContentPart{{Type: "text", Text: user + ImageSourcesNote(images)}}
			for _, img := range images {
				parts = append(parts, llmschema.ContentPart{
					Type:     "image_url",
					ImageURL: &llmschema.ImageURL{URL: img.DataURI},
				})
			}
			return model_clients.NewMessagesParam(
				llmschema.NewSystemMessage(system),
				llmschema.NewUserMessage("", llmschema.WithMultiModalContent(parts...)))
		}
	}
	return model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(system), llmschema.NewUserMessage(user))
}

// isImageLimitError endpoint 图片数超限错误识别（HTTP 400 + "image(s) may be
// provided"——ark/openai 兼容面常见文案）。
func isImageLimitError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "400") && strings.Contains(msg, "image(s) may be provided")
}

// streamAnswer 流式生成检索答案：拼装模型上下文、解码引用标签并逐段发出事件。
func (s *SearchService) streamAnswer(ctx context.Context, query string, hits []SearchHit, kbID string, emit func(SearchEvent)) (string, []SearchAnswerRef, error) {
	client, _ := enhanceLLMHook("")
	if client == nil {
		return "", nil, fmt.Errorf("generate answer: LLM 未装配（config.yaml 无默认模型）")
	}
	system, user, reg, err := PrepareAnswerMessagesWithModelContext(hits, kbID, query, time.Now())
	if err != nil {
		return "", nil, err
	}
	// 流式解码器（对齐 WK chat_completion_stream.go:127 answerDecoder）：
	// 模型输出的 <ref id="chunk://N"/> 经 decoder 展开为 <kb> 标签并扣住
	// 半截 tag 不出线（citations.go citationStreamExpander）。
	answerDecoder := reg.StreamDecoder()
	// 2026-12-14 批：vision 回答模型附命中原图（对齐 WeKnora
	// attachContextImages——caption 可能漏掉命中点，直接给原图；严格门控
	// supports_vision 显式 true，WeKnora ChatModelSupportsVision 同口径）。
	// 非 vision 模型保持纯文本（占位符仍在上下文中由模型自行引用）。
	// 2026-12-16 修复：附图上限可配置（config.yaml kb.answer_image_limit，默认 3
	// 对齐 WeKnora MaxContextImages）+ endpoint 图片数超限自适应降级——ark 等
	// 上游限制每请求图片数（实测 deepseek-v4-1-flash 限 2："At most 2 image(s)
	// may be provided in one prompt"），超限 400 时逐次减 1 重试直至 0（纯文本）。
	limit := config.GetKBAnswerImageLimit()
	if limit > MaxContextImages {
		limit = MaxContextImages
	}
	var chunks <-chan *llmschema.AssistantMessageChunk
	var serr error
	for {
		msgParams := s.buildAnswerMessages(client, hits, system, user, limit)
		chunks, serr = client.Stream(ctx, msgParams)
		if serr == nil || limit <= 0 || !isImageLimitError(serr) {
			break
		}
		logger.Warn(logComponent).Str("method", "SearchService.streamAnswer").
			Int("prev_limit", limit).
			Msg("endpoint rejected image count, retrying with fewer images")
		limit--
	}
	if serr != nil {
		logger.Error(logComponent).Str("event_type", "LLM_CALL_ERROR").
			Str("method", "SearchService.streamAnswer").
			Int("hits_count", len(hits)).Bool("with_answer", true).Err(serr).
			Msg("kb search answer stream open failed")
		return "", nil, serr
	}
	var b strings.Builder
	for chunk := range chunks {
		if chunk == nil {
			continue
		}
		if chunk.StreamError != nil {
			logger.Error(logComponent).Str("event_type", "LLM_CALL_ERROR").
				Str("method", "SearchService.streamAnswer").
				Int("hits_count", len(hits)).Bool("with_answer", true).Err(chunk.StreamError).
				Msg("kb search answer stream failed")
			return "", nil, chunk.StreamError
		}
		if text := chunk.Content.Text(); text != "" {
			text = answerDecoder.Feed(text) // <ref/> 展开为 <kb>；半截 tag 扣字
			if text == "" {
				continue
			}
			b.WriteString(text)
			emit(SearchEvent{Phase: "answer_delta", Delta: text})
		}
	}
	if tail := answerDecoder.Flush(); tail != "" { // 流末尾尾差补发（WK flushDecoders 语义）
		b.WriteString(tail)
		emit(SearchEvent{Phase: "answer_delta", Delta: tail})
	}
	refs := make([]SearchAnswerRef, 0, len(hits))
	for i := range hits {
		refs = append(refs, SearchAnswerRef{Ref: i + 1, ChunkID: hits[i].ChunkID, DocID: hits[i].DocID})
	}
	// 确定性归一化（2026-12-26 批）：done 事件下发前把参考资料节强制转规范
	// markdown（格式强制段对弱模型不生效时兜底），done 的 Answer 会整体替换
	// 前端流式累积文本
	return NormalizeSearchAnswer(b.String()), refs, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSearchService 构造 SearchService
func NewSearchService(store *Store, kbFactory *RetrievalKBFactory) *SearchService {
	return &SearchService{store: store, kbFactory: kbFactory}
}

// Test 检索测试主链（spec §4 编排顺序固定：构造实例 → 检索/聚合 → 生成问题
// 过滤 → 徽标 → enabled 回查 → [WithAnswer 答案渲染]）
func (s *SearchService) retrieve(ctx context.Context, req SearchTestRequest) ([]SearchHit, error) {
	kbType, err := s.kbType(ctx, req.KBID)
	if err != nil {
		return nil, err
	}
	// ── 生成问题开关 ──
	// 31.5m：代码默认 true，请求级临时覆盖；2026-12-10 下传编排层
	// （gq 归并/过滤统一在 SimpleKB.Retrieve 处理）
	useGQ := resolvedRetrievalDefaults().UseGeneratedQuestions
	if req.UseGeneratedQuestions != nil {
		useGQ = *req.UseGeneratedQuestions // 请求级临时覆盖（spec §4）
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
	mainKB, err := s.kbFactory.CreateKnowledgeBaseWithRerank(ctx, req.KBID, kbType, effectiveRerankOverride(req))
	if err != nil {
		return nil, err
	}
	// 31.5m：KB 级检索配置摘除——检索参数全部走请求级 + 代码默认

	retrievalCfg := &common.RetrievalConfig{
		TopK: searchTopK(req.TopK),
		// 31.5i：keyword_threshold → 关键词腿融合前阈值（WeKnora keywords
		// min_score 对齐——双路各自独立带参召回 → RRF → rerank → 阈值）。
		// 31.5m：KB 级检索配置摘除，代码默认内化（resolvedRetrievalDefaults）；
		// 请求级 KeywordThreshold 显式覆盖（原始 BM25 分数量纲随语料漂移）
		SparseScoreThreshold: func() *float64 {
			if req.KeywordThreshold != nil {
				return req.KeywordThreshold
			}
			return ptrFloat64(resolvedRetrievalDefaults().KeywordThreshold)
		}(),
		// 31.5w：编排下沉 SimpleKB.Retrieve（扩展合并去重→rerank→父块→
		// FilterTopK），检索面仅传开关与截断条数
		EnableQueryExpansion: resolvedRetrievalDefaults().EnableQueryExpansion,
		RerankTopK:           resolvedRetrievalDefaults().RerankTopK,
		// 2026-12-10：useGQ 下传编排层（gq 归并/过滤在 SimpleKB.Retrieve 内
		// 统一处理，service 层不再特判）
		UseGeneratedQuestions: func() *bool { b := useGQ; return &b }(),
		// 2026-12-18 用户拍板（二改）：检索测试面也有 WithAnswer LLM 渲染——
		// rerank 后一律回父块正文（渲染上下文完整）；界面呈现子块走 metadata
		// child_text（呈现层特殊处理），不再关闭父块展开
		ParentExpansion: nil,
		// graph_strategy 库级配置（config_json retrieval 段；beam 默认/空串
		// 兼容存量——kbconfig.go KBConfig.GraphStrategy）
		GraphStrategy: s.kbFactory.GraphStrategy(req.KBID),
		// graph_keyword_extraction 库级开关（默认 false=嵌入直查——2026-12-12
		// 拍板：LLM 抽取长尾在线不可接受）
		GraphKeywordExtraction: s.kbFactory.GraphKeywordExtraction(req.KBID),
		// graph_related_hops 库级跳数（1=默认一跳 / 2=对端再扩一阶——
		// 2026-12-13 增强项）
		GraphRelatedHops: s.kbFactory.GraphRelatedHops(req.KBID),
	}
	// 31.5h：请求级阈值覆盖向量腿（hybrid 余弦阈值语义，31.5 E3e）；
	// 2026-12-18 用户拍板：无请求级阈值 → 编排层默认 0.15 对齐 WeKnora
	// vector_threshold（此前"只 topK 不设阈值"退役）
	if req.ScoreThreshold != nil {
		retrievalCfg.ScoreThreshold = req.ScoreThreshold
	} else {
		retrievalCfg.ScoreThreshold = ptrFloat64(resolvedRetrievalDefaults().VectorThreshold)
	}

	type hitSeed struct {
		text     string
		score    float64
		docID    string
		chunkID  string
		metadata map[string]any
		kbIDs    []string
		annot    *common.RetrievalAnnotations // 检索期标注（legs/gq/graph）
		sourceKB string                       // 徽标判定的库（单库=主库；多库=首见来源）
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
		// 31.5w：跨库聚合去重（WeKnora merge 插件 Step2/Step8 +
		// removePartialOverlaps——各成员库已过 per-KB 编排，此处聚合面收口；
		// 索引暂存 metadata 过桥，去重后按下标还原完整 MultiKBRetrievalResult）
		flat := make([]common.RetrievalResult, 0, len(merged))
		for i := range merged {
			m := merged[i]
			if m.Metadata == nil {
				m.Metadata = map[string]any{}
			}
			m.Metadata["__mkb_idx"] = i
			flat = append(flat, common.RetrievalResult{
				Text: m.Text, Score: m.Score, Metadata: m.Metadata,
			})
		}
		flat = knowledgebase.DedupeResults(flat)
		flat = knowledgebase.MergePartialOverlaps(flat)
		kept := make([]common.MultiKBRetrievalResult, 0, len(flat))
		for i := range flat {
			idx, _ := flat[i].Metadata["__mkb_idx"].(int)
			if idx < 0 || idx >= len(merged) {
				continue
			}
			kept = append(kept, merged[idx])
		}
		merged = kept
		for i := range merged {
			m := merged[i]
			// 过桥键回收（flat 行与 merged 行共享同一 metadata map，不删会随
			// wire 泄漏给前端）
			delete(m.Metadata, "__mkb_idx")
			seed := hitSeed{text: m.Text, score: m.Score, metadata: m.Metadata, kbIDs: m.KbIDs, annot: m.Annot, sourceKB: req.KBID}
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
		// 31.5w：编排已下沉 SimpleKB.Retrieve（search → expansion merge →
		// dedupe → rerank → parent expansion → filter top_k 对齐 WeKnora
		// chat pipeline 顺序）——检索面只做结果映射，不再自行编排
		results, err := mainKB.Retrieve(ctx, req.Query, retrievalCfg)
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
				chunkID: chunkID, metadata: r.Metadata, annot: r.Annot, sourceKB: req.KBID})
		}
	}

	// 31.5v：图检索截断原因透传（payload meta——对齐 WeKnora
	// truncation_reasons；仅图路径命中带 Annot 标注）
	truncReasons := []string{}
	seenReason := map[string]bool{}
	for i := range seeds {
		if seeds[i].annot == nil {
			continue
		}
		for _, r := range seeds[i].annot.TruncationReasons {
			if !seenReason[r] {
				seenReason[r] = true
				truncReasons = append(truncReasons, r)
			}
		}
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
		hit := SearchHit{
			Text: sd.text, Score: sd.score, DocID: sd.docID, ChunkID: sd.chunkID,
			KBIDs: sd.kbIDs, Metadata: sd.metadata, Enabled: true,
			Source: indexTypeBadge(mainIndexType),
		}
		// 31.5d：hybrid 条目级命中来源 + 双路原始分（Annot 载体，2026-12-18 起
		// metadata 不再承载检索期标注）
		if sd.annot != nil {
			hit.Legs = sd.annot.Legs
			hit.VectorScore = sd.annot.VectorScore
			hit.SparseScore = sd.annot.SparseScore
			hit.GraphExpanded = sd.annot.GraphExpanded
			hit.GraphSourceTriples = append(hit.GraphSourceTriples, sd.annot.GraphSourceTriples...)
			hit.BaseScore = sd.annot.BaseScore
			hit.Expansion = sd.annot.Expansion
			if sd.annot.RawScore != nil {
				hit.RawScore = *sd.annot.RawScore
			}
			if sd.annot.RawScoreScaled != nil {
				hit.RawScoreScaled = *sd.annot.RawScoreScaled
			}
		}
		// 2026-12-10：问题增强标记透传（gq 已在编排层换回正文，Annot 载体
		// GQHit/GQQuestions——检索测试面板徽标 + 命中问题列表消费）
		if sd.annot != nil && sd.annot.GQHit {
			hit.GQHit = true
			hit.Questions = sd.annot.GQQuestions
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
					// 答案面 <title>/<description> 数据源（DocTitle 空回退
					// FileName 在 buildDocumentHeader；Summary 对齐 WK
					// Description=summary）
					hit.DocTitle = doc.Title
					hit.Summary = doc.Summary
				}
				docNames[sd.docID] = name
			}
			hit.FileName = name
		}
		hits = append(hits, hit)
	}

	// 31.5l 批 B：image 证据合并（WeKnora InheritImageEvidence 对齐）——
	// 同 image_path 的 image_vector 命中与 caption/ocr 命中去重：保留文本命中
	// （rerank/回答上下文更稳），继承图片证据标记（kb_image_evidence=true）。
	// 31.5w：基础去重/近重复合并/查询扩展/rerank/父块回捞/FilterTopK 已全部
	// 下沉 SimpleKB.Retrieve（编排统一，对齐 WeKnora chat pipeline 顺序），
	// 检索测试面不再重复编排（原 31.5z 编排段删除——规则 8）
	return hits, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// searchEventErrCode 检索错误 → 业务码（前端分流消费；同 handle 层同步映射口径）
func searchEventErrCode(err error) string {
	if errors.Is(err, ErrKBNotFound) {
		return ErrCodeKBNotFound
	}
	if errors.Is(err, ErrDocNotFound) {
		return ErrCodeKBNotFound
	}
	return ErrCodeKBInternal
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

// effectiveRerankOverride rerank 开关与覆盖段合成（2026-12-05 spec §1.1）：
// RerankEnabled=false 优先——空 rerank 段覆盖 KB config（ResolveRerankEnabled
// 三键判空即关闭），显式关闭优先于回落链；其余走既有语义（req.Rerank 覆盖 / nil 回落）
func effectiveRerankOverride(req SearchTestRequest) *RerankConfig {
	if req.RerankEnabled != nil && !*req.RerankEnabled {
		return &RerankConfig{}
	}
	return req.Rerank
}
