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
		Enhance: EnhanceConfig{}, // 案例不走 enhance（语义由 settle 抽取运行时承担，D-31.5x-1）
		docs:    docs,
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
	logger.Info(logComponent).
		Str("kb_id", kbID).Str("doc_id", docID).
		Int("chunk_count", len(job.chunks)).
		Int("parents", len(parentIDs)).Int("children", len(childIDs)).
		Msg("archive_case_doc completed")
	return parentIDs, childIDs, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ArchiveCaseQuestions 案例检索问题两步落库（31.5y）：①问题串追加正文/父块
// 台账行 QuestionsJSON（enrich 富化/rerank passage 消费；regenerate.go:88-92
// 同款 UpdateMeta 追加）②gq 向量行 buildQuestionIndex（chunkID-gqN，
// chunk_id 指向关联 chunk——裁决：整单提取的问题关联父块）。
// 无独立 gq 台账行（gq 是纯向量行，问题串挂正文 chunk 行——用户拍板口径）。
func (d *Domain) ArchiveCaseQuestions(ctx context.Context, kbID, chunkID,
	docID, docName string, questions []string) error {
	if chunkID == "" || len(questions) == 0 {
		return nil
	}
	// ①台账半边：QuestionsJSON 追加（幂等——同串不重复落）
	meta, gerr := d.Search.store.Chunk().GetMeta(chunkID)
	if gerr != nil {
		return fmt.Errorf("archive_case_questions: chunk 行回查失败: %w", gerr)
	}
	existing, _ := jsonUnmarshalStrings(meta.QuestionsJSON)
	merged := append(existing, questions...) //nolint:gocritic // append 复用既有切片语义安全（existing 来自新解析）
	meta.QuestionsJSON = mustJSONString(dedupeStrings(merged))
	if uerr := d.Search.store.Chunk().UpdateMeta(meta); uerr != nil {
		return fmt.Errorf("archive_case_questions: QuestionsJSON 写入失败: %w", uerr)
	}
	// ②向量半边：gq 向量行（buildQuestionIndex 复用——enhance 链同款）
	cfgGot, regOK := d.KB.Factory().Config(kbID)
	if !regOK {
		info, gerr := d.Search.store.KB().Get(kbID)
		if gerr != nil {
			return fmt.Errorf("archive_case_questions: kb config 回查失败: %w", gerr)
		}
		cfgGot = ParseKBConfig(info.ConfigJSON)
	}
	embedModel, embErr := kbEmbedFactory(cfgGot)
	if embErr != nil {
		return fmt.Errorf("archive_case_questions: embedding 装配失败: %w", embErr)
	}
	env := &pipelineEnv{store: d.Search.store, kbFactory: d.KB.Factory(), embedModel: embedModel}
	job := &ParseJob{DocID: docID, KBID: kbID, docName: docName, Config: cfgGot}
	for seq, q := range questions {
		if qerr := buildQuestionIndex(ctx, env, job, chunkID, q, seq+1); qerr != nil {
			return fmt.Errorf("archive_case_questions: gq 向量行写入失败: %w", qerr)
		}
	}
	logger.Info(logComponent).
		Str("kb_id", kbID).Str("doc_id", docID).Str("chunk_id", chunkID).
		Int("questions", len(questions)).
		Msg("archive_case_questions completed")
	return nil
}

// dedupeStrings 保序去重（QuestionsJSON 追加幂等辅助）
func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// jsonUnmarshalStrings QuestionsJSON 列安全解析（坏 JSON/空 → nil）
func jsonUnmarshalStrings(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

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
