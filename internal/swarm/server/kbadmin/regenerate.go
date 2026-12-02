package kbadmin

// 30.6c 补做链：regenerateSummary / generateQuestions（复用 30.4 enhance 链
// 的 LLM 装配、prompt 与写库半边；与解析期 enhance 的差异仅在于数据源从
// ParseJob 中间产物改为向量库回查）。

import (
	"context"
	"fmt"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
)

// RegenerateSummary 单文档摘要/标签重生成（kb.doc.regenerate_summary）：
// 向量库回查 chunk 正文 → enhanceSummaryAndTags 同款链 → 落 kb_doc 三态字段。
func (s *DocService) RegenerateSummary(ctx context.Context, docID string) (*KBDoc, error) {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return nil, err
	}
	if s.kbFactory == nil {
		return nil, fmt.Errorf("regenerate summary: kbFactory 未接线")
	}
	// 31.5b：config 登记是进程内存态（建库/改配置时登记），域重建/服务重启后
	// 直接重生成会未登记——从台账 config_json 懒登记（RefreshConfig 仅登记 config，
	// 不触发 store 构造，与检索测试入口同策略）
	cfg, ok := s.kbFactory.Config(doc.KBID)
	if !ok {
		kb, gerr := s.store.KB().Get(doc.KBID)
		if gerr != nil {
			return nil, gerr
		}
		cfg = s.kbFactory.RefreshConfig(doc.KBID, kb.ConfigJSON)
	}
	client, match := enhanceLLMHook(cfg.Enhance.Model)
	if client == nil {
		return nil, fmt.Errorf("regenerate summary: enhance LLM 未装配（模型 %q 未命中）", cfg.Enhance.Model)
	}
	chunks, err := s.docChunks(ctx, doc.KBID, docID)
	if err != nil {
		return nil, err
	}
	job := &ParseJob{DocID: docID, KBID: doc.KBID, Config: cfg, docName: doc.FileName, chunks: chunks}
	summary, tagsJSON, err := enhanceSummaryAndTags(ctx, client, job)
	if err != nil {
		return nil, err
	}
	doc.Summary, doc.TagsJSON = summary, tagsJSON
	doc.SummaryState, doc.TagsState = enhanceStateSucceeded, enhanceStateSucceeded
	doc.UpdatedAt = time.Now().Unix()
	if err := s.store.Doc().Update(doc); err != nil {
		return nil, err
	}
	_ = match
	return doc, nil
}

// GenerateQuestions 单 chunk 问题重生成（kb.chunk.generate_questions）：
// enhanceQuestions 的单 chunk 版——LLM 生成 → questions_json 落台账 →
// 同 collection 独立向量条目（buildQuestionIndex 同款）。
func (s *ChunkService) GenerateQuestions(ctx context.Context, chunkID string) (*KBChunkMeta, error) {
	meta, err := s.store.Chunk().GetMeta(chunkID)
	if err != nil {
		return nil, err
	}
	// 31.5b：同 RegenerateSummary——未登记时从台账 config_json 懒登记
	cfg, ok := s.kbFactory.Config(meta.KBID)
	if !ok {
		kb, gerr := s.store.KB().Get(meta.KBID)
		if gerr != nil {
			return nil, gerr
		}
		cfg = s.kbFactory.RefreshConfig(meta.KBID, kb.ConfigJSON)
	}
	client, _ := enhanceLLMHook(cfg.Enhance.Model)
	if client == nil {
		return nil, fmt.Errorf("generate questions: enhance LLM 未装配（模型 %q 未命中）", cfg.Enhance.Model)
	}
	editor, emb, err := s.chunkEditor(ctx, meta.KBID)
	if err != nil {
		return nil, err
	}
	ch, err := editor.GetChunk(ctx, chunkIndexName(meta.KBID), chunkID)
	if err != nil {
		return nil, err
	}
	doc, err := s.store.Doc().Get(meta.DocID)
	if err != nil {
		return nil, err
	}
	prompt := RenderQuestionsPrompt(cfg.Enhance.QuestionCount, "中文", doc.FileName, ch.Text, "")
	resp, err := invokeText(ctx, client, prompt)
	if err != nil {
		return nil, err
	}
	qs := splitQuestionLines(resp, cfg.Enhance.QuestionCount)
	// 台账半边
	meta.QuestionsJSON = mustJSONString(qs)
	if err := s.store.Chunk().UpdateMeta(meta); err != nil {
		return nil, err
	}
	// 向量半边（buildQuestionIndex 同款；env 按需组装）
	env := &pipelineEnv{store: s.store, kbFactory: s.kbFactory, embedModel: emb}
	job := &ParseJob{DocID: meta.DocID, KBID: meta.KBID, Config: cfg, docName: doc.FileName}
	for seq, q := range qs {
		if err := buildQuestionIndex(ctx, env, job, chunkID, q, seq+1); err != nil {
			return nil, err
		}
	}
	return meta, nil
}

// docChunks 向量库回查文档全部 chunk 正文（补做链数据源）
func (s *DocService) docChunks(ctx context.Context, kbID, docID string) ([]common.TextChunk, error) {
	metas, err := s.store.Chunk().ListByDoc(docID)
	if err != nil {
		return nil, err
	}
	idx, err := s.kbFactory.CreateIndexer(ctx, kbID)
	if err != nil {
		return nil, err
	}
	editor, ok := idx.(indexer.ChunkEditor)
	if !ok {
		return nil, fmt.Errorf("%w: indexer %T", indexer.ErrChunkOpUnsupported, idx)
	}
	out := make([]common.TextChunk, 0, len(metas))
	for i := range metas {
		ch, err := editor.GetChunk(ctx, chunkIndexName(kbID), metas[i].ID)
		if err != nil {
			continue // 缺席块跳过（软失败）
		}
		out = append(out, *ch)
	}
	return out, nil
}
