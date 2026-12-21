package kbadmin

// enhance 30.4 AI 增强后处理（对齐 WK knowledge:post_process）。
// 主链成功后执行；三子项顺序独立成败互不影响；失败降级不阻塞
// 任务 completed（spec §3 §4）。对应 Python 代码：无上游（WeKnora 对标域），
// 语义对齐 Tencent/WeKnora internal/application/service/knowledge_process.go。
import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
)

// ──────────────────────────── 常量 ────────────────────────────

// enhance 子项状态值域（KB doc 三状态字段共用）
const (
	enhanceStateNone      = "none"
	enhanceStateSucceeded = "succeeded"
	enhanceStateFailed    = "failed"
)

// enhanceSummaryLimit 摘要画像拼接正文总长上限（字符；超限截断记日志）
const enhanceSummaryLimit = 8000

// enhanceSummaryTruncate 降级摘要截断长度（首 chunk）
const enhanceSummaryTruncate = 512

// ──────────────────────────── 全局变量 ────────────────────────────
// enhanceLLMHook LLM 装配注入钩子（单测替换装配面；生产恒为 resolveEnhanceLLM）
var enhanceLLMHook = resolveEnhanceLLM

// invokeTextHook 文本调用注入钩子（单测替换调用面；生产恒为 invokeText）
var invokeTextHook = invokeText

// ──────────────────────────── 导出函数 ────────────────────────────
// SetEnhanceHooksForTest 集成测试注入口（跨包集成套件无法直改包级钩子变量；
// 返回还原函数供 Cleanup 恢复——仅测试装配，生产代码禁用）
func SetEnhanceHooksForTest(
	llmHook func(enhanceModel string) (*llm.Model, string),
	invoke func(ctx context.Context, client *llm.Model, prompt string) (string, error),
) (restore func()) {
	origLLM, origInvoke := enhanceLLMHook, invokeTextHook
	enhanceLLMHook, invokeTextHook = llmHook, invoke
	return func() { enhanceLLMHook, invokeTextHook = origLLM, origInvoke }
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// runEnhance enhance 后处理入口：装配 LLM → 三子项顺序执行 → kb_doc 终写。
// 调用方（worker.runOne）在 runPipeline 成功后调用；本函数不返回 error——
// 子项失败已降级落库，任务终态由调用方照常置 completed（spec §3）。
func runEnhance(ctx context.Context, job *ParseJob, env *pipelineEnv) {
	// stale 清理（spec §7）：旧 QuestionsJSON 重置（向量半边由 reparse
	// embedStep DeleteIndex(docID) 双删连带清理——buildQuestionIndex 注释）
	cleanupGeneratedQuestions(env, job)
	summaryState, tagsState, questionsState := enhanceStateNone, enhanceStateNone, enhanceStateNone
	summaryText, tagsJSON := "", "[]"

	// 摘要+标签子项开关（WeKnora uploadConfirm 文档摘要区对齐：nil = 开启默认）
	summaryOn := job.Enhance.SummaryEnabled == nil || *job.Enhance.SummaryEnabled
	client, match := enhanceLLMHook(job.Enhance.Model)
	if client != nil {
		// 子项 1+2：摘要+标签（WK 文档画像单调用，偏差 D-30-4-4；摘要关闭跳过，
		// 两态维持 none——问题生成不受此开关影响）
		if summaryOn {
			s, tg, err := enhanceSummaryAndTags(ctx, client, job)
			if err != nil {
				logger.Error(logComponent).Str("doc_id", job.DocID).Err(err).
					Msg("kb enhance summary/tags failed")
				summaryState, tagsState = enhanceStateFailed, enhanceStateFailed
			} else {
				summaryText, tagsJSON = s, tg
				summaryState, tagsState = enhanceStateSucceeded, enhanceStateSucceeded
			}
		}
		// 子项 3：生成问题（开关关闭跳过，questions_state 维持 none——spec §7）
		if job.Enhance.Enabled && job.Enhance.QuestionCount > 0 {
			questionsState = enhanceQuestions(ctx, client, job, env)
		}
	} else {
		summaryState, tagsState, questionsState = enhanceStateFailed, enhanceStateFailed, enhanceStateFailed
	}

	// 摘要降级兜底（WK summary exhausted retries：先落降级再标 failed）
	if summaryState == enhanceStateFailed {
		summaryText = fallbackSummary(job)
		tagsJSON = "[]"
	}

	writeEnhanceResult(env, job, summaryState, tagsState, questionsState, summaryText, tagsJSON, match)

	// 31.5t：summary chunk（对齐 WeKnora knowledge_process.go:1905-1974——
	// 摘要作为 chunk_type=summary 落台账 + 入同一向量索引（source_type=2），
	// ParentChunkID=首正文块、ChunkIndex=max+1；白名单含 summary 参与检索）
	if strings.TrimSpace(summaryText) != "" {
		if err := createSummaryChunk(ctx, env, job, summaryText); err != nil {
			logger.Error(logComponent).Str("doc_id", job.DocID).Err(err).
				Msg("kb summary chunk create failed")
		}
	}
}

// enhanceSummaryAndTags 文档级单调用：chunks 拼接近原文（超限截断记日志）→
// WK summary prompt → 严格 JSON {summary, topics} → 摘要串 + TagsJSON
func enhanceSummaryAndTags(ctx context.Context, client *llm.Model, job *ParseJob) (string, string, error) {
	content := joinChunkTexts(job.chunks, enhanceSummaryLimit)
	resp, err := invokeText(ctx, client, RenderSummaryPrompt("中文", content))
	if err != nil {
		return "", "", err
	}
	var profile struct {
		Summary string   `json:"summary"`
		Topics  []string `json:"topics"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp)), &profile); err != nil {
		return "", "", err
	}
	tags := profile.Topics
	if tags == nil {
		tags = []string{}
	}
	tagsJSON, _ := json.Marshal(tags)
	return profile.Summary, string(tagsJSON), nil
}

// enhanceQuestions 逐 chunk 单次调用（spec §6-3，WK 默认 3 问/块）。
// 返回子项状态：任一 chunk 失败即 failed，成功 chunk 照常落库。
func enhanceQuestions(ctx context.Context, client *llm.Model, job *ParseJob, env *pipelineEnv) string {
	state := enhanceStateSucceeded
	for _, ch := range job.chunks {
		prompt := RenderQuestionsPrompt(job.Enhance.QuestionCount, "中文",
			job.docName, ch.Text, "", job.enhanceInstructions)
		resp, err := invokeText(ctx, client, prompt)
		if err != nil {
			logger.Error(logComponent).Str("chunk_id", ch.ID).Err(err).
				Msg("kb enhance question generation failed for chunk")
			state = enhanceStateFailed
			writeChunkQuestions(env, ch.ID, []string{}) // 失败 chunk 记空
			continue
		}
		qs := splitQuestionLines(resp, job.Enhance.QuestionCount)
		writeChunkQuestions(env, ch.ID, qs)
		// 步骤标记：该 chunk 问题生成成功（失败 chunk 记空不标记——2026-12-11 拍板）
		markChunkStep(env, ch.ID, "gq")
		for seq, q := range qs {
			if berr := buildQuestionIndex(ctx, env, job, ch.ID, q, seq+1); berr != nil {
				logger.Error(logComponent).Str("chunk_id", ch.ID).Err(berr).
					Str("question", q).Int("seq", seq+1).
					Msg("kb enhance question index build failed")
				state = enhanceStateFailed
			}
		}
	}
	return state
}

// invokeText 文本单轮调用（captioner.go:228/248 同构）：user message →
// Invoke → resp.Content.Text()
func invokeText(ctx context.Context, client *llm.Model, prompt string) (string, error) {
	msg := llmschema.NewUserMessage(prompt)
	resp, err := client.Invoke(ctx, model_clients.NewMessagesParam(msg))
	if err != nil {
		return "", err
	}
	if resp == nil {
		return "", fmt.Errorf("llm invoke returned nil response")
	}
	return resp.Content.Text(), nil
}

// invokeMessages 系统消息 + 用户消息单轮调用（2026-12-05 检索测试答案渲染，
// spec §1.2）：system message → Invoke → resp.Content.Text()
func invokeMessages(ctx context.Context, client *llm.Model, system, user string) (string, error) {
	resp, err := client.Invoke(ctx, model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(system), llmschema.NewUserMessage(user)))
	if err != nil {
		return "", err
	}
	if resp == nil {
		return "", fmt.Errorf("llm invoke returned nil response")
	}
	return resp.Content.Text(), nil
}

// joinChunkTexts 按序拼接 chunk 正文（\n\n 分隔）；超限截断 + Warn 日志
func joinChunkTexts(chunks []common.TextChunk, limit int) string {
	var b strings.Builder
	total := 0
	for i, ch := range chunks {
		if i > 0 {
			b.WriteString("\n\n")
			total += 2
		}
		text := ch.Text
		if total+len(text) > limit {
			text = text[:max(0, limit-total)]
			logger.Warn(logComponent).Int("limit", limit).
				Bool("truncated", true).
				Msg("kb enhance summary content truncated")
		}
		b.WriteString(text)
		total += len(text)
		if total >= limit {
			break
		}
	}
	return b.String()
}

// splitQuestionLines 按行拆问题：去空行/序号前缀（"1." "1、"），钳 n 条
func splitQuestionLines(resp string, n int) []string {
	qs := make([]string, 0, n)
	for _, line := range strings.Split(resp, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 序号前缀剥离（rune 感知："1." "2、" "3：" 等多字节分隔符不切坏）
		runes := []rune(line)
		if len(runes) > 1 && isDigits(string(runes[0])) && len(runes) > 2 &&
			strings.ContainsRune(".、：:", runes[1]) {
			line = strings.TrimSpace(string(runes[2:]))
		} else if len(runes) > 2 && isDigits(string(runes[:2])) &&
			strings.ContainsRune(".、：:", runes[2]) {
			line = strings.TrimSpace(string(runes[3:]))
		}
		if line == "" {
			continue
		}
		qs = append(qs, line)
		if len(qs) >= n {
			break
		}
	}
	return qs
}

// isDigits 判断是否全数字（序号前缀识别）
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// fallbackSummary 摘要降级兜底（WK first_chunk/empty）：首 chunk 前 512 字；
// 无 chunk 返回空串（fallback=empty）
func fallbackSummary(job *ParseJob) string {
	if len(job.chunks) == 0 {
		return ""
	}
	text := job.chunks[0].Text
	if len(text) > enhanceSummaryTruncate {
		text = text[:enhanceSummaryTruncate]
	}
	return text
}

// markChunkStep 分块成功步骤标记（steps_json 并集追加；只标成功不标失败，
// 2026-12-11 用户拍板）。读改写失败仅 Warn 不阻断主链——步骤标记属展示性数据
func markChunkStep(env *pipelineEnv, chunkID, step string) {
	meta, err := env.store.Chunk().GetMeta(chunkID)
	if err != nil {
		logger.Warn(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("kb chunk step mark read meta failed")
		return
	}
	var steps []string
	if meta.StepsJSON != "" {
		_ = json.Unmarshal([]byte(meta.StepsJSON), &steps)
	}
	for _, s := range steps {
		if s == step {
			return
		}
	}
	steps = append(steps, step)
	data, err := json.Marshal(steps)
	if err != nil {
		return
	}
	meta.StepsJSON = string(data)
	if err := env.store.Chunk().UpdateMeta(meta); err != nil {
		logger.Warn(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("kb chunk step mark write failed")
	}
}

// writeChunkQuestions 单 chunk 问题列表落 QuestionsJSON（qs 空/序列化失败落 "[]"）
func writeChunkQuestions(env *pipelineEnv, chunkID string, qs []string) {
	meta, err := env.store.Chunk().GetMeta(chunkID)
	if err != nil {
		logger.Warn(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("kb enhance read chunk meta failed")
		return
	}
	data, err := json.Marshal(qs)
	if err != nil {
		data = []byte("[]")
	}
	meta.QuestionsJSON = string(data)
	if err := env.store.Chunk().UpdateMeta(meta); err != nil {
		logger.Warn(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("kb enhance write questions failed")
	}
}

// writeEnhanceResult kb_doc enhance 结果终写：五字段 + UpdatedAt
func writeEnhanceResult(env *pipelineEnv, job *ParseJob,
	summaryState, tagsState, questionsState, summaryText, tagsJSON, match string) {
	doc, err := env.store.Doc().Get(job.DocID)
	if err != nil {
		logger.Error(logComponent).Str("doc_id", job.DocID).Err(err).
			Msg("kb enhance read doc failed")
		return
	}
	doc.Summary = summaryText
	doc.TagsJSON = tagsJSON
	doc.SummaryState = summaryState
	doc.TagsState = tagsState
	doc.QuestionsState = questionsState
	doc.UpdatedAt = time.Now().Unix()
	if err := env.store.Doc().Update(doc); err != nil {
		logger.Error(logComponent).Str("doc_id", job.DocID).Err(err).
			Msg("kb enhance write doc failed")
	}
	logger.Info(logComponent).Str("doc_id", job.DocID).
		Str("summary_state", summaryState).Str("tags_state", tagsState).
		Str("questions_state", questionsState).Str("match", match).
		Msg("kb enhance finished")
}

// buildQuestionIndex 单条问题向量条目（对齐 WK IndexInfo：Content=问题、
// SourceID=chunkID-gqID、ChunkID 指原文——spec §6-4）。同 collection 不新建；
// DocID 随条目入库（document_id 字段），重解析 embedStep 的 DeleteIndex(docID)
// 双删通道会连带清理问句条目（spec §7 stale 清理的向量半边——不新增
// DeleteByMetadata 侵入点，偏差 D-30-4-5）。
func buildQuestionIndex(ctx context.Context, env *pipelineEnv, job *ParseJob,
	chunkID, question string, seq int) error {
	idx, err := env.kbFactory.CreateIndexer(ctx, job.KBID)
	if err != nil {
		return err
	}
	qc := questionEntry(job, chunkID, question, seq)
	cfg := common.IndexConfig{IndexName: "kb_" + job.KBID + "_chunks",
		IndexType: "vector", UseCaptionForImages: false}
	qc.Metadata = NormalizeVectorMetadata(qc.Metadata)
	success, err := idx.BuildIndex(ctx, []common.TextChunk{qc}, cfg, env.embedModel,
		indexer.WithIndexExtra("database_name", "kb_"+job.KBID))
	if err != nil {
		return err
	}
	if !success {
		return fmt.Errorf("Failed to build generated question index")
	}
	return nil
}

// questionEntry 构造单条问题向量条目的 TextChunk（对齐 WK IndexInfo：
// SourceID=chunkID-gqID、ChunkID 指原文——spec §6-4；纯函数便于元数据断言）
func questionEntry(job *ParseJob, chunkID, question string, seq int) common.TextChunk {
	// 31.5o：行文本拼文档标题前缀（WeKnora buildKnowledgeIndexContent 对齐
	// ——title+"\n"+content；问题不带主题上下文时标题保证可召回）。
	// 标题源对齐 WK KnowledgeTitle→KnowledgeFilename 回退序：docTitle（doc.Title）
	// 优先，空回退 docName——此前只用 docName 且 runOne 装配顺序缺陷期恒空
	//（2026-12-21 缺口补齐）
	prefix := job.docTitle
	if prefix == "" {
		prefix = job.docName
	}
	if prefix != "" {
		question = prefix + "\n" + question
	}
	return common.TextChunk{
		ID:    fmt.Sprintf("%s-gq%d", chunkID, seq),
		Text:  question,
		DocID: job.DocID,
		Metadata: map[string]any{
			"kind":          "generated_question",
			"vector_row_id": fmt.Sprintf("%s-gq%d", chunkID, seq),
			"chunk_id":      chunkID,
			"doc_id":        job.DocID,
			"kb_id":         job.KBID,
		},
	}
}

// cleanupGeneratedQuestions stale 清理（spec §7，规避 WK #3867）DAO 半边：
// 各 chunk QuestionsJSON 重置 "[]"。向量半边由重解析链 embedStep 的
// DeleteIndex(docID) 双删连带清理（buildQuestionIndex 注释 D-30-4-5）。
func cleanupGeneratedQuestions(env *pipelineEnv, job *ParseJob) {
	metas, err := env.store.Chunk().ListByDoc(job.DocID)
	if err != nil {
		logger.Warn(logComponent).Str("doc_id", job.DocID).Err(err).
			Msg("kb enhance cleanup list chunks failed")
		return
	}
	for i := range metas {
		if metas[i].QuestionsJSON == "" {
			continue
		}
		metas[i].QuestionsJSON = "[]"
		if err := env.store.Chunk().UpdateMeta(&metas[i]); err != nil {
			logger.Warn(logComponent).Str("chunk_id", metas[i].ID).Err(err).
				Msg("kb enhance cleanup questions reset failed")
		}
	}
}

// createSummaryChunk 摘要 chunk 创建（31.5t 对齐 WeKnora：台账 chunk_type=
// summary 全列 + 同一 collection 索引 source_type=2（SummarySourceType）；
// Content = "# Summary\n" + 摘要（WK buildSummaryChunkContent——我们无
// profile.Gist 前缀半区，差异登记 spec §26）。
func createSummaryChunk(ctx context.Context, env *pipelineEnv, job *ParseJob, summary string) error {
	metas, err := env.store.Chunk().ListByDoc(job.DocID)
	if err != nil {
		return err
	}
	maxIdx := 0
	firstTextID := ""
	for i := range metas {
		if metas[i].ChunkIndex > maxIdx {
			maxIdx = metas[i].ChunkIndex
		}
		if firstTextID == "" && metas[i].ChunkType == "text" {
			firstTextID = metas[i].ID
		}
	}
	id := uuid.NewString()
	content := "# Summary\n" + strings.TrimSpace(summary)
	meta := &KBChunkMeta{
		ID: id, DocID: job.DocID, KBID: job.KBID,
		ChunkType: "summary", Enabled: true, Revision: 1,
		ContentHash: hashChunkText(content), ChunkIndex: maxIdx + 1,
		ParentChunkID: firstTextID,
		Content:       content, SourceContent: content,
		IndexStatus: "ready",
		CreatedAt:   time.Now().Unix(), UpdatedAt: time.Now().Unix(),
	}
	if err := env.store.Chunk().CreateMeta(meta); err != nil {
		return err
	}
	// 入同一 collection（对齐 WK IndexInfo——摘要块进向量索引）；
	// kbFactory 未装配（单测环境）→ 台账已写，索引跳过
	if env.kbFactory == nil {
		return nil
	}
	idx, err := env.kbFactory.CreateIndexer(ctx, job.KBID)
	if err != nil {
		return err
	}
	cfg := common.IndexConfig{IndexName: "kb_" + job.KBID + "_chunks",
		IndexType: "vector", UseCaptionForImages: false}
	chunk := common.TextChunk{
		ID:    id,
		DocID: job.DocID,
		Metadata: NormalizeVectorMetadata(map[string]any{
			"chunk_id":    id,
			"doc_id":      job.DocID,
			"kb_id":       job.KBID,
			"source_type": "summary",
		}),
	}
	// 摘要块索引文本同拼文档标题（对齐 WK knowledge_process.go:3656——summary
	// 索引 Content=buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())；
	// 与 embedStep embedIndexText 同源，2026-12-21 缺口补齐）
	chunk.Text = embedIndexText(job.docTitle, common.TextChunk{Text: content, Metadata: chunk.Metadata})
	success, err := idx.BuildIndex(ctx, []common.TextChunk{chunk}, cfg, env.embedModel,
		indexer.WithIndexExtra("database_name", "kb_"+job.KBID))
	if err != nil {
		return err
	}
	if !success {
		return fmt.Errorf("summary chunk index build failed")
	}
	// 摘要块晚于 embedStep 创建但同样入向量索引——补 embed 步骤标记
	// （steps_json 只标成功，2026-12-11 用户拍板）
	markChunkStep(env, id, "embed")
	return nil
}
