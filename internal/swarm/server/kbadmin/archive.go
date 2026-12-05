package kbadmin

// archive.go 同步归档入口（31.5x 对齐批 2）：诊断 settle 案例文本统一走
// kbadmin pipeline 的 chunkStep + embedStep（台账行 + 向量索引 + 富化键集
// 全链继承），parsing 跳过（案例文本程序合成非文件）；triple 边由 settle
// AddTripleIndex 独立落（"归类"谓词边是 settle 特有语义，不入本入口）。
// 对应 Python 代码：无（诊断沉淀域新增能力，上游无对应物）。

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ArchiveCaseDoc 同步归档案例文档（settle 链专用）：kb_doc 行前置补建（缺失
// 时 FileName 取 metadata title——enrich 富化 FileName 与删除级联依赖）→
// 台账旧 chunk 行清空（幂等重归档）→ chunkStep（台账行/父子切分）→
// embedStep（向量索引，embedStep 首步自删旧 doc 索引）。错误上抛——
// 降级纪律（案例本体不丢）由调用方 settle 持有。
func (d *Domain) ArchiveCaseDoc(ctx context.Context, kbID, docID string, doc reranker.Document) error {
	if docID != "" {
		doc.ID = docID
	}
	if doc.ID == "" {
		return fmt.Errorf("archive_case_doc: doc_id 缺失")
	}
	kb, err := d.Search.kbType(ctx, kbID)
	if err != nil {
		return fmt.Errorf("archive_case_doc: kb 查询失败: %w", err)
	}
	// config 懒登记（域重建/服务重启后直接归档 → factory 未登记，同 SearchService 口径）
	cfg, regOK := d.KB.Factory().Config(kbID)
	if !regOK {
		info, gerr := d.Search.store.KB().Get(kbID)
		if gerr != nil {
			return fmt.Errorf("archive_case_doc: kb config 回查失败: %w", gerr)
		}
		if cerr := d.KB.Factory().CreateCollection(ctx, kbID, info.ConfigJSON); cerr != nil {
			return fmt.Errorf("archive_case_doc: collection 登记失败: %w", cerr)
		}
		cfg = ParseKBConfig(info.ConfigJSON)
	}
	embedModel, embErr := kbEmbedFactory(cfg) // 装配缝（chunk_service.go:53 同源——单测替换面）
	if embErr != nil {
		return fmt.Errorf("archive_case_doc: embedding 装配失败: %w", embErr)
	}
	// kb_doc 行前置补建（幂等：已存在跳过——正常库删除级联保证不会残留）
	title, _ := doc.Metadata["title"].(string)
	if err := d.Search.store.Doc().EnsureArchived(docID, kbID, title, len(doc.Metadata)); err != nil {
		return fmt.Errorf("archive_case_doc: kb_doc 行补建失败: %w", err)
	}
	// 台账旧 chunk 行清空（幂等重归档；向量库旧索引由 embedStep 删除步承担）
	if err := d.Search.store.Chunk().DeleteByDoc(docID); err != nil {
		return fmt.Errorf("archive_case_doc: 旧 chunk 台账清理失败: %w", err)
	}
	job := &ParseJob{
		KBID:    kbID,
		DocID:   docID,
		KBType:  kb,
		Config:  cfg,
		Enhance: EnhanceConfig{}, // 案例不走 enhance（语义由 settle 抽取运行时承担，D-31.5x-1）
		docs:    []reranker.Document{doc},
	}
	env := &pipelineEnv{store: d.Search.store, kbFactory: d.KB.Factory(), embedModel: embedModel}
	// 同步执行 chunkStep + embedStep（pipelinePlans 不取——graph 库 triple 步
	// 是 settle 职责；parsing 步跳过——D-31.5x-1）
	for _, step := range []stageStep{{name: "chunking", run: chunkStep}, {name: "embedding", run: embedStep}} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step.run(ctx, job, env); err != nil {
			logger.Error(logComponent).Err(err).
				Str("kb_id", kbID).Str("doc_id", docID).
				Str("stage", step.name).
				Msg("archive_case_doc stage failed")
			return fmt.Errorf("archive_case_doc: %s: %w", step.name, err)
		}
	}
	logger.Info(logComponent).
		Str("kb_id", kbID).Str("doc_id", docID).
		Int("chunk_count", len(job.chunks)).
		Msg("archive_case_doc completed")
	return nil
}
