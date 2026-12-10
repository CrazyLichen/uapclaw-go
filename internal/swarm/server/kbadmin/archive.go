package kbadmin

// archive.go 同步归档入口（31.5x 对齐批 2）：诊断 settle 案例文本统一走
// kbadmin pipeline 的 chunkStep + embedStep（台账行 + 向量索引 + 富化键集
// 全链继承），parsing 跳过（案例文本程序合成非文件）；triple 边由 settle
// AddTripleIndex 独立落（"归类"谓词边是 settle 特有语义，不入本入口）。
// 对应 Python 代码：无（诊断沉淀域新增能力，上游无对应物）。

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ArchiveCaseDoc 同步归档案例文档（settle 链专用）：kb_doc 行前置补建（缺失
// 时 FileName 取 metadata title——enrich 富化 FileName 与删除级联依赖）→
// 台账旧 chunk 行清空（幂等重归档）→ chunkStep（台账行/父子切分/图片子块链）→
// embedStep（向量索引，embedStep 首步自删旧 doc 索引）。extraDocs=案例附加
// 文档（31.5y 图片附件 caption 形态等）。返回台账切分产物 ID 分类
// （parentIDs 父块/childIDs 正文子块——31.5y 问题提取关联父块用）。
// 错误上抛——降级纪律（案例本体不丢）由调用方 settle 持有。
func (d *Domain) ArchiveCaseDoc(ctx context.Context, kbID, docID string,
	caseDoc reranker.Document, extraDocs []reranker.Document,
) (parentIDs, childIDs []string, err error) {
	if docID != "" {
		caseDoc.ID = docID
	}
	if caseDoc.ID == "" {
		return nil, nil, fmt.Errorf("archive_case_doc: doc_id 缺失")
	}
	docs := append([]reranker.Document{caseDoc}, extraDocs...)
	kb, err := d.Search.kbType(ctx, kbID)
	if err != nil {
		return nil, nil, fmt.Errorf("archive_case_doc: kb 查询失败: %w", err)
	}
	// config 懒登记（域重建/服务重启后直接归档 → factory 未登记，同 SearchService 口径）
	cfg, regOK := d.KB.Factory().Config(kbID)
	if !regOK {
		info, gerr := d.Search.store.KB().Get(kbID)
		if gerr != nil {
			return nil, nil, fmt.Errorf("archive_case_doc: kb config 回查失败: %w", gerr)
		}
		if cerr := d.KB.Factory().CreateCollection(ctx, kbID, info.ConfigJSON); cerr != nil {
			return nil, nil, fmt.Errorf("archive_case_doc: collection 登记失败: %w", cerr)
		}
		cfg = ParseKBConfig(info.ConfigJSON)
	}
	embedModel, embErr := kbEmbedFactory(cfg) // 装配缝（chunk_service.go:53 同源——单测替换面）
	if embErr != nil {
		return nil, nil, fmt.Errorf("archive_case_doc: embedding 装配失败: %w", embErr)
	}
	// kb_doc 行前置补建（幂等：已存在跳过——正常库删除级联保证不会残留）
	title, _ := caseDoc.Metadata["title"].(string)
	if err := d.Search.store.Doc().EnsureArchived(docID, kbID, title, len(caseDoc.Metadata)); err != nil {
		return nil, nil, fmt.Errorf("archive_case_doc: kb_doc 行补建失败: %w", err)
	}
	// 台账旧 chunk 行清空（幂等重归档；向量库旧索引由 embedStep 删除步承担）
	if err := d.Search.store.Chunk().DeleteByDoc(docID); err != nil {
		return nil, nil, fmt.Errorf("archive_case_doc: 旧 chunk 台账清理失败: %w", err)
	}
	job := &ParseJob{
		KBID:    kbID,
		DocID:   docID,
		KBType:  kb,
		Config:  cfg,
		Enhance: cfg.Enhance, // 2026-12-10 统一增强流程：案例问题生成消费库级配置
		docs:    docs,
	}
	if title != "" {
		job.docName = title // gq 行文本拼标题前缀（questionEntry 语义）
	}
	env := &pipelineEnv{store: d.Search.store, kbFactory: d.KB.Factory(), embedModel: embedModel}
	// 同步执行 chunkStep + embedStep（pipelinePlans 不取——graph 库 triple 步
	// 是 settle 职责；parsing 步跳过——D-31.5x-1）
	for _, step := range []stageStep{{name: "chunking", run: chunkStep}, {name: "embedding", run: embedStep}} {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := step.run(ctx, job, env); err != nil {
			logger.Error(logComponent).Err(err).
				Str("kb_id", kbID).Str("doc_id", docID).
				Str("stage", step.name).
				Msg("archive_case_doc stage failed")
			return nil, nil, fmt.Errorf("archive_case_doc: %s: %w", step.name, err)
		}
	}
	// 切分产物 ID 分类（31.5y 问题提取关联父块：gq chunk_id 指向 parent_text）
	metas, merr := d.Search.store.Chunk().ListByDoc(docID)
	if merr != nil {
		return nil, nil, fmt.Errorf("archive_case_doc: 台账回读失败: %w", merr)
	}
	for i := range metas {
		if metas[i].ChunkType == "parent_text" {
			parentIDs = append(parentIDs, metas[i].ID)
		} else {
			childIDs = append(childIDs, metas[i].ID)
		}
	}
	// 无父子短案例：关联锚回退首个 text 子块（31.5y 裁决——问题提取仍可落）
	if len(parentIDs) == 0 && len(childIDs) > 0 {
		parentIDs = childIDs[:1]
	}
	// 案例问题生成（2026-12-10 用户拍板：统一走增强流程，替代 settle 抽取
	// 顺带产出）——一次 LLM 调用覆盖全案例正文，问题向量行锚首子块
	//（与原 settle anchorID 语义一致；锚父块会破坏 RRF 合并/rerank/父块槽位
	// 折叠，论证见 2026-12-10 对话）。软失败：问题生成失败不阻断归档主链
	if cfg.Enhance.Enabled && len(childIDs) > 0 {
		d.archiveCaseQuestions(ctx, env, job, cfg, title, caseDoc.Text, childIDs[0])
	}
	logger.Info(logComponent).
		Str("kb_id", kbID).Str("doc_id", docID).
		Int("chunk_count", len(job.chunks)).
		Int("parents", len(parentIDs)).Int("children", len(childIDs)).
		Msg("archive_case_doc completed")
	return parentIDs, childIDs, nil
}

// archiveCaseQuestions 案例问题生成（统一增强流程）：单次 LLM 调用对案例
// 全文产出问题列表 → QuestionsJSON 落锚点子块台账行 + gq 向量行逐条落
// buildQuestionIndex（enhance.go 同款写入器）。LLM 未装配/调用失败软降级
// （Warn + 不阻断归档；对齐 enhanceQuestions 子项独立成败纪律）。
func (d *Domain) archiveCaseQuestions(ctx context.Context, env *pipelineEnv, job *ParseJob,
	cfg KBConfig, docName, caseText, anchorChunkID string) {
	client, match := enhanceLLMHook(cfg.Enhance.Model)
	if client == nil {
		logger.Warn(logComponent).
			Str("model", cfg.Enhance.Model).
			Msg("archive_case_questions: enhance LLM 未装配，问题生成跳过")
		return
	}
	qc := cfg.Enhance.QuestionCount
	if qc <= 0 {
		qc = defaultQuestionCount
	}
	if qc > defaultQuestionCountMax {
		qc = defaultQuestionCountMax
	}
	prompt := RenderQuestionsPrompt(qc, "中文", docName, caseText, "", "")
	resp, err := invokeTextHook(ctx, client, prompt)
	if err != nil {
		logger.Warn(logComponent).Str("doc_id", job.DocID).Err(err).
			Msg("archive_case_questions: question generation failed")
		return
	}
	qs := splitQuestionLines(resp, qc)
	writeChunkQuestions(env, anchorChunkID, qs)
	for seq, q := range qs {
		if berr := buildQuestionIndex(ctx, env, job, anchorChunkID, q, seq+1); berr != nil {
			logger.Warn(logComponent).Str("doc_id", job.DocID).
				Str("chunk_id", anchorChunkID).Str("question", q).Int("seq", seq+1).
				Err(berr).
				Msg("archive_case_questions: gq vector row build failed")
		}
	}
	logger.Info(logComponent).
		Str("doc_id", job.DocID).Str("chunk_id", anchorChunkID).
		Int("questions", len(qs)).Str("match", match).
		Msg("archive_case_questions completed")
}

// ──────────────────────────── 导出函数 ────────────────────────────

// GetCasePolish 案例润色缓存读取（31.5y：案例首个台账行 metadata_json 自由键
// polish/polish_hash——hash 匹配才有效，文本变更自动失效）。
func (d *Domain) GetCasePolish(ctx context.Context, docID string) (text, hash string, ok bool) {
	metas, err := d.Search.store.Chunk().ListByDoc(docID)
	if err != nil || len(metas) == 0 {
		return "", "", false
	}
	meta := metas[0]
	if meta.MetadataJSON == "" {
		return "", "", false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(meta.MetadataJSON), &m); err != nil {
		return "", "", false
	}
	t, _ := m["polish"].(string)
	h, _ := m["polish_hash"].(string)
	if t == "" || h == "" {
		return "", "", false
	}
	return t, h, true
}

// SetCasePolish 案例润色缓存写入（同上自由键；失败由调用方降级——缓存是优化
// 不是闸门）。
func (d *Domain) SetCasePolish(ctx context.Context, docID, hash, text string) error {
	metas, err := d.Search.store.Chunk().ListByDoc(docID)
	if err != nil || len(metas) == 0 {
		return fmt.Errorf("set_case_polish: doc %s 无台账行", docID)
	}
	meta := metas[0]
	m := map[string]any{} // ListByDoc 返回值拷贝——UpdateMeta 需指针
	if meta.MetadataJSON != "" {
		_ = json.Unmarshal([]byte(meta.MetadataJSON), &m)
	}
	m["polish"] = text
	m["polish_hash"] = hash
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	meta.MetadataJSON = string(b)
	return d.Search.store.Chunk().UpdateMeta(&meta)
}
