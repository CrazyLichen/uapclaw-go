package kbadmin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/extractor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/parser"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ParseJob 单次解析任务执行上下文
type ParseJob struct {
	// TaskID/DocID/KBID 任务与归属标识
	TaskID string
	DocID  string
	KBID   string
	// KBType 库类型（document/graph；MultiKB 不入此链——spec §2）
	KBType string
	// FilePath 落盘文件绝对路径
	FilePath string
	// Config KB config 解析结果
	Config KBConfig
	// Enhance 增强运行时配置（31.5m：KB 级摘除，由文档级覆盖驱动，worker 填入）
	Enhance EnhanceConfig
	// docName 文档名（enhance 问题生成 prompt 用；runOne 从 doc.FileName 填入）
	docName string
	// docTitle 文档标题（索引前缀增强用；runOne/regenerate 从 doc.Title 填入——
	// 空回退 FileName 由消费方 embedIndexText 侧处理）
	docTitle string
	// enhanceInstructions 文档级问题生成自定义指令（31.5m；空 = 无追加）
	enhanceInstructions string
	// CaptionOverride 文档级图像描述覆盖（31.5m；nil = 自动：有可用视觉模型即启用）
	CaptionOverride *DocImageCaptionOverride
	// parents 父块（31.5c：父子分块时落台账不进索引；单级切分为空）
	parents []common.TextChunk

	// docs parsing 中间产物
	docs []reranker.Document
	// chunks chunking 中间产物（embed/triple 步与台账 id 对齐用）
	chunks []common.TextChunk
}

// stageStep 声明式步骤（worker 骨架零类型判断——spec §1 拍板）
type stageStep struct {
	// name 阶段名（stages_json 记录键）
	name string
	// run 步骤执行体
	run func(ctx context.Context, job *ParseJob, env *pipelineEnv) error
}

// pipelineEnv 步骤共享装配环境
type pipelineEnv struct {
	// store kbadmin SQLite 台账
	store *Store
	// kbFactory collection/indexer 构造接线
	kbFactory *RetrievalKBFactory
	// embedModel embedding 客户端（KB config 构造）
	embedModel embedding.BaseEmbedding
	// tripleExtractor graph 类型专用（nil 时 triple 步跳过——UseGraph=false 等价语义）
	tripleExtractor extractor.Extractor
	// sink 进度观察者
	sink *ProgressSink
}

// ──────────────────────────── 常量 ────────────────────────────

// pipelinePlans 类型→步骤计划（spec §2：新增类型 = 加一行声明，worker 零改动）
var pipelinePlans = map[string][]stageStep{
	"document": {
		{name: "parsing", run: parseStep},
		{name: "chunking", run: chunkStep},
		{name: "embedding", run: embedStep},
	},
	"graph": {
		{name: "parsing", run: parseStep},
		{name: "chunking", run: chunkStep},
		{name: "embedding", run: embedStep},
		{name: "triple", run: tripleStep},
	},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// runPipeline 执行骨架：按序执行、每步 ctx 检查、错误即停、每步向 sink 上报
func runPipeline(ctx context.Context, job *ParseJob, steps []stageStep, env *pipelineEnv) error {
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		if env.sink != nil {
			env.sink.OnStageStart(job, step.name)
		}
		if err := step.run(ctx, job, env); err != nil {
			if env.sink != nil {
				env.sink.OnStageError(job, step.name, err)
			}
			return err
		}
		if env.sink != nil {
			env.sink.OnStageEnd(job, step.name)
		}
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseStep parsing：AutoFileParser 按扩展名路由解析（真链复用 13.x 组件；
// 语义对齐 SimpleKB 导入链的解析段）
func parseStep(ctx context.Context, job *ParseJob, env *pipelineEnv) error {
	ap, err := parser.NewAutoFileParser()
	if err != nil {
		return err
	}
	// 30.3：caption 视觉 LLM 装配（无可用模型 → nil，captioner 禁用态软失败）。
	// 31.5m：文档级覆盖——nil CaptionOverride = 自动（有可用视觉模型即启用）；
	// Enabled=false 显式关闭：不装配视觉客户端（captioner/OCR 均禁用）且过滤
	// 图片衍生文档——不产生 caption/OCR/image_vector 空块（31.5m 反馈⑨：
	// 开关语义 = 整单跳过图片描述链，对齐 WeKnora vlm_config.enabled=false）
	var visionClient *llm.Model
	if job.CaptionOverride == nil || job.CaptionOverride.Enabled {
		visionClient = resolveVisionLLM(job.CaptionOverride)
	}
	// 31.5m-ui：描述语言注入缝回收（WithCaptionLanguage → prompt 尾缀；
	// 空 = 默认中文输出，2026-12-10 拍板——parser 层 captionLanguageSuffix 兜底）
	opts := []parser.ParseOption{parser.WithLLMClient(visionClient)}
	if job.CaptionOverride != nil && job.CaptionOverride.Language != "" {
		opts = append(opts, parser.WithCaptionLanguage(job.CaptionOverride.Language))
	}
	docs, err := ap.Process(ctx, job.FilePath, opts...)
	if err != nil {
		return err
	}
	if job.CaptionOverride != nil && !job.CaptionOverride.Enabled {
		kept := make([]reranker.Document, 0, len(docs))
		for _, d := range docs {
			if isImageSourceDoc(d) {
				continue
			}
			kept = append(kept, d)
		}
		docs = kept
	}
	// 文档 ID 统一为 kb_doc.ID（向量库 doc_id 维度对齐；删除/重建以 docID 为粒度）
	for i := range docs {
		docs[i].ID = job.DocID
	}
	job.docs = docs
	return nil
}

// chunkStep chunking：TextChunker 切分 + 中间产物落 kb_chunk_meta
// （台账只存管理字段不存正文——spec §1 拍板；chunk 正文一份在向量库）
func chunkStep(ctx context.Context, job *ParseJob, env *pipelineEnv) error {
	var chunks []common.TextChunk
	var parents []common.TextChunk
	// 31.5l：图片衍生文档（caption/OCR/vector）不进父子切分——WeKnora 三子块
	// 挂宿主 text chunk（ParentChunkID=宿主文档首父块）；非父子模式走单块谓词
	var mainDocs, imageDocs []reranker.Document
	for _, d := range job.docs {
		if isImageSourceDoc(d) {
			imageDocs = append(imageDocs, d)
		} else {
			mainDocs = append(mainDocs, d)
		}
	}
	if job.Config.Chunker.EnableParentChild {
		// 31.5c：父子分块——父块落台账（不进向量），子块进索引
		parents, chunks = SplitDocParentChild(mainDocs, job.Config.Chunker)
		chunks = append(chunks, SplitDocText(imageDocs, job.Config.Chunker)...)
	} else {
		// 31.5b：WeKnora 切分器接线（chunking.Split；文档画像 → Tier 链 → 校验 →
		// 回退），Excel 行列/image 单块保护——与 ChunkService.Preview 共用 SplitDocText
		chunks = SplitDocText(job.docs, job.Config.Chunker)
	}
	// doc_id 兜底（metadata 缺失时按 job 归一）
	for i := range chunks {
		if chunks[i].DocID == "" {
			chunks[i].DocID = job.DocID
		}
	}
	// 31.5c：父块先落 ID 并建链表（子块 ParentChunkID 装配依赖）
	parentIDs := make([]string, len(parents))
	for i := range parents {
		parentIDs[i] = uuid.NewString()
		meta := &KBChunkMeta{ID: parentIDs[i], DocID: job.DocID, KBID: job.KBID,
			ChunkType: "parent_text", Enabled: true, Revision: 1,
			ChunkIndex: i, Content: parents[i].Text}
		// 父块链表（文档级顺序）
		if i > 0 {
			meta.PreChunkID = parentIDs[i-1]
		}
		if i+1 < len(parents) {
			meta.NextChunkID = parentIDs[i+1]
		}
		if err := env.store.Chunk().CreateMeta(meta); err != nil {
			return err
		}
	}
	// 31.5n：image 子 chunk 宿主映射（attachImageHostParents 写入 metadata）
	attachImageHostParents(chunks)
	prevChunkID := ""
	for i := range chunks {
		if chunks[i].ID == "" {
			chunks[i].ID = uuid.NewString()
		}
		// 31.5c：chunk_id 键回填（检索命中 enabled 过滤与父子回捞依赖此键）
		chunks[i].Metadata["chunk_id"] = chunks[i].ID
		// 31.5l：chunk_type 由 source_type metadata 判定（caption/OCR 独立
		// chunk 化后标签机制废止；31.5h 标签扫描随之删除）
		chunkType := "text"
		if st, ok := chunks[i].Metadata["source_type"].(string); ok &&
			(st == "image_caption" || st == "image_ocr" || st == "image_vector") {
			chunkType = st
		}
		meta := &KBChunkMeta{ID: chunks[i].ID, DocID: job.DocID, KBID: job.KBID,
			ChunkType: chunkType, Enabled: true, Revision: 1,
			ChunkIndex: i, LocatorsJSON: marshalLocators(chunks[i].SourceLocators),
			// 31.5r 对齐 WeKnora chunks 全列：正文真相源收敛台账；向量库 payload
			// 收敛为固定键集后，富字段（面包屑/图片/宿主）以此处为准
			Content:       chunks[i].Text,
			SourceContent: chunks[i].Text,
			ContentHash:   hashChunkText(chunks[i].Text),
			IndexStatus:   "ready",
			CreatedAt:     time.Now().Unix(),
			UpdatedAt:     time.Now().Unix()}
		// 面包屑提升为列（向量 metadata 不再持久化，31.5r）
		if hdr, ok := chunks[i].Metadata["context_header"].(string); ok {
			meta.ContextHeader = hdr
		}
		// StartAt/EndAt：CharRange locator 区间（对齐 WeKnora StartAt/EndAt）
		for _, loc := range chunks[i].SourceLocators {
			if loc.Type == sourceloc.LocatorTypeCharRange {
				meta.StartAt, meta.EndAt = loc.CharStart, loc.CharEnd
				break
			}
		}
		// ImageInfo 列（image 子 chunk：path/caption/ocr/page_no 组 JSON，
		// 对齐 WeKnora ImageInfo 结构）
		if chunkType == "image_caption" || chunkType == "image_ocr" {
			meta.ImageInfo = marshalImageInfo(chunks[i].Metadata)
		}
		// 通用 metadata 列（kind 等自由键；对齐 WeKnora Metadata）
		meta.MetadataJSON = marshalChunkMetaJSON(chunks[i].Metadata)
		// 子块 Pre/Next 链（对齐 WeKnora 子块全链——31.5c 时代仅父块建链）
		if i > 0 {
			meta.PreChunkID = prevChunkID
		}
		prevChunkID = chunks[i].ID
		// 父子装配：metadata _parent_index → 父块 ID（-1 = 无宿主父块——
		// 31.5x 归档短案例触发的越界修复：idx<0 不得索引 parentIDs）
		if idx, ok := chunks[i].Metadata["_parent_index"].(int); ok && idx >= 0 && idx < len(parentIDs) {
			meta.ParentChunkID = parentIDs[idx]
		}
		// 31.5n：image 子 chunk 宿主关联——ParentChunkID 取宿主 chunk 的父块
		// （有台账的父块，等价 WeKnora image→text→parent_text 两跳展开结果；
		// WeKnora 存宿主 chunk ID 本体，展开逻辑在 resolveParentChunks 显式
		// 二跳——单跳等价，偏差 spec §18 登记）；kb_host_chunk_id 保存宿主
		// chunk ID 本体（进向量 metadata，检索命中可见）
		if hid, ok := chunks[i].Metadata["kb_host_chunk_id"].(string); ok && hid != "" {
			meta.ParentChunkID = hostParentID(hid, chunks, parentIDs)
		}
		if err := env.store.Chunk().CreateMeta(meta); err != nil {
			return err
		}
	}
	// 31.5n：image 子 chunk 精确挂宿主（WeKnora payload.ChunkID 同语义——
	// 按宿主正文 chunk 的定位锚匹配：pdf 页号/docx 段落号/pptx slide 号）
	attachImageHostParents(chunks)
	// 31.5n 批：image_vector chunk 合成 **移至 embedStep**（31.5n 对齐
	// WeKnora AsImageEmbedder 语义——embedding 模型不支持图片输入时**不建**
	// image_vector chunk，而非降级文本向量；合成需要 embedModel 能力判定）
	// 清理装配辅助键（不进向量 metadata）
	for i := range chunks {
		delete(chunks[i].Metadata, "_parent_index")
		delete(chunks[i].Metadata, "_image_parent_index")
	}
	job.parents = parents
	job.chunks = chunks
	return nil
}

// embedStep embedding：ChromaIndexer.BuildIndex（IndexConfig 构造逐字段对照
// graph_kb.go:110-116；错误码语义对齐 155505/RetrievalKbChunkIndexBuildExecutionError）
func embedStep(ctx context.Context, job *ParseJob, env *pipelineEnv) error {
	idx, err := env.kbFactory.CreateIndexer(ctx, job.KBID)
	if err != nil {
		return err
	}
	indexConfig := common.IndexConfig{
		IndexName:           "kb_" + job.KBID + "_chunks",
		IndexType:           "vector",
		UseCaptionForImages: false,
	}
	// 重解析语义（spec §3）：先删旧 doc 索引再建（幂等；不存在时删除为空操作）。
	// 索引器为工厂缓存单实例（同 client 读一致，dedup 不会误报），错误真实上抛
	if _, derr := idx.DeleteIndex(ctx, job.DocID, "kb_"+job.KBID+"_chunks"); derr != nil {
		logger.Warn(logComponent).Str("doc_id", job.DocID).Err(derr).
			Msg("delete stale doc index before build failed")
	}
	// 31.5l：image 子 chunk 文本为空（captioner 禁用态 + 无多模态 embedder）
	// 时不进文本嵌入索引——空文本必被 embedding 层拒绝（155000），台账保留
	// （kb.chunk.list 可见 image 空块，批 B 多模态模型接入后重解析激活）
	// 2026-12-08 实测修复：正文空/全空白 chunk 由「整文档报错」改为「跳过 + 告警」——
	// 真实文档（POI docx 空段落、arXiv 论文纯图页）必然产生空白块，硬失败会让
	// 整文档无法入库（155000/Failed to build chunk index），与 image 块跳过先例同语义
	embeddable := make([]common.TextChunk, 0, len(job.chunks))
	skippedEmpty := 0
	skippedEmptyText := 0
	for _, c := range job.chunks {
		if strings.TrimSpace(c.Text) == "" {
			skippedEmpty++
			if !isImageSourceChunk(c.Metadata) {
				skippedEmptyText++
			}
			continue
		}
		embeddable = append(embeddable, c)
	}
	if skippedEmpty > 0 {
		logger.Warn(logComponent).Str("doc_id", job.DocID).
			Int("skipped_empty_chunks", skippedEmpty).
			Int("skipped_empty_text_chunks", skippedEmptyText).
			Msg("empty chunks skipped from embedding (blank paragraphs/figure-only pages)")
	}
	// 31.5n：image_vector chunk 合成（WeKnora AsImageEmbedder 对齐）——
	// **仅当 embedding 模型支持图片输入**才建（无多模态 → 不建，非降级）；
	// 每个 caption chunk（文本非空）派生 vector chunk（Content=caption、
	// 同 image_path/宿主/定位）；OCR-only 扫描页无 caption → 不建
	if _, multimodal := env.embedModel.(rembedding.MultimodalEmbedder); multimodal {
		vectorChunks := make([]common.TextChunk, 0)
		for i := range embeddable {
			if st, _ := embeddable[i].Metadata["source_type"].(string); st != "image_caption" {
				continue
			}
			if strings.TrimSpace(embeddable[i].Text) == "" {
				continue
			}
			vc := embeddable[i]
			vc.ID = embeddable[i].ID + "__vec"
			vc.Metadata = make(map[string]any, len(embeddable[i].Metadata)+1)
			for k, v := range embeddable[i].Metadata {
				vc.Metadata[k] = v
			}
			vc.Metadata["source_type"] = "image_vector"
			vectorChunks = append(vectorChunks, vc)
		}
		embeddable = append(embeddable, vectorChunks...)
	}
	// 31.5r：向量 metadata 收敛为对齐键集（WeKnora payload schema——固定
	// 键；扩展键已移台账列，检索富化走批量回查）。索引前缀增强在前：
	// 标题+面包屑拼入 Text（对齐 WeKnora buildKnowledgeIndexContent——
	// 只进向量库 documents，台账已在 chunkStep 落盘，此处改 Text 无台账
	// 副作用；NormalizeVectorMetadata 会删 context_header，必须先拼）
	docTitle := job.docTitle
	if docTitle == "" {
		docTitle = job.docName // 对齐 WK KnowledgeTitle 空回退 KnowledgeFilename
	}
	for i := range embeddable {
		embeddable[i].Text = embedIndexText(docTitle, embeddable[i])
	}
	for i := range embeddable {
		embeddable[i].Metadata = NormalizeVectorMetadata(embeddable[i].Metadata)
	}
	success, err := idx.BuildIndex(ctx, embeddable, indexConfig, env.embedModel,
		indexer.WithIndexExtra("database_name", "kb_"+job.KBID))
	if err != nil {
		return err
	}
	if !success {
		return errors.New("Failed to build chunk index")
	}
	// 步骤标记：入索引的 chunk 记 embed（跳过的空白块不标——2026-12-11 用户拍板，
	// steps_json 只标成功）
	for _, c := range embeddable {
		markChunkStep(env, c.ID, "embed")
	}
	return nil
}

// tripleStep graph 追加步骤：TripleExtractor 抽取 + triple 索引
// （逐行对照 graph_kb.go:126-156：抽取→空集跳过→TriplesToTextChunks→BuildIndex，
// use_caption_for_images 硬编码 true——三元组恒走 text-only 嵌入路径）。
// 31.5u：抽取器推荐装配 WKGraphExtractor（WeKnora graphBuilder 一比一移植——
// entity/relationship 抽取+合并频次+ChunkIDs 多源展开），spec §27
func tripleStep(ctx context.Context, job *ParseJob, env *pipelineEnv) error {
	if env.tripleExtractor == nil {
		// 未装配抽取器 = UseGraph 关闭等价语义：跳过不失败
		logger.Info(logComponent).Str("kb_id", job.KBID).
			Msg("Graph extractor not configured, skipping triple index")
		return nil
	}
	idx, err := env.kbFactory.CreateIndexer(ctx, job.KBID)
	if err != nil {
		return err
	}
	triples, err := env.tripleExtractor.Extract(ctx, job.chunks)
	if err != nil {
		return err
	}
	// 步骤标记：三元组按 (元素, chunk) 对展开（metadata.chunk_id），归集出
	// 成功产出三元组的 chunk 记 triple（无产出/抽取失败 chunk 不标——
	// 2026-12-11 用户拍板 steps_json 只标成功，单块失败不影响整体 completed 语义）
	tripleChunkIDs := make(map[string]bool)
	for _, tr := range triples {
		if cid, _ := tr.Metadata["chunk_id"].(string); cid != "" {
			tripleChunkIDs[cid] = true
		}
	}
	for cid := range tripleChunkIDs {
		markChunkStep(env, cid, "triple")
	}
	if len(triples) > 0 {
		tripleConfig := common.IndexConfig{
			IndexName:           "kb_" + job.KBID + "_triples",
			IndexType:           "vector",
			UseCaptionForImages: true,
		}
		tripleChunks := knowledgebase.TriplesToTextChunks(triples)
		success, err := idx.BuildIndex(ctx, tripleChunks, tripleConfig, env.embedModel,
			indexer.WithIndexExtra("database_name", "kb_"+job.KBID))
		if err != nil {
			return err
		}
		if !success {
			return errors.New("Failed to build triple index")
		}
		logger.Info(logComponent).Int("triple_chunk_count", len(tripleChunks)).
			Msg("Built triple index with triples")
	}
	return nil
}

// marshalImageInfo image 子 chunk 的图片信息 JSON（31.5r 对齐 WeKnora
// ImageInfo：path/caption/ocr/page_no/x0..y1；无键的略过）
func marshalImageInfo(m map[string]any) string {
	info := map[string]any{}
	for k, key := range map[string]string{
		"image_path": "path", "caption": "caption", "ocr_text": "ocr",
		"page_no": "page_no", "x0": "x0", "y0": "y0", "x1": "x1", "y1": "y1",
	} {
		if v, ok := m[k]; ok && v != nil {
			info[key] = v
		}
	}
	if len(info) == 0 {
		return ""
	}
	b, err := json.Marshal(info)
	if err != nil {
		return ""
	}
	return string(b)
}

// marshalChunkMetaJSON 通用 metadata JSON（31.5r 对齐 WeKnora Metadata——
// 排除已提升为列的键与装配辅助键）
func marshalChunkMetaJSON(m map[string]any) string {
	exclude := map[string]bool{
		"chunk_id": true, "doc_id": true, "kb_id": true, "document_id": true,
		"file_name": true, "context_header": true, "kb_host_chunk_id": true,
		"_parent_index": true, "_image_parent_index": true,
		"kb_hybrid_legs": true, "kb_vector_score": true, "kb_sparse_score": true,
	}
	info := map[string]any{}
	for k, v := range m {
		if exclude[k] || v == nil {
			continue
		}
		info[k] = v
	}
	if len(info) == 0 {
		return ""
	}
	b, err := json.Marshal(info)
	if err != nil {
		return ""
	}
	return string(b)
}

// marshalLocators 序列化 chunk 原文定位（30.3）。空/序列化失败落空串
// （台账列可空；失败 Warn 不阻塞——定位属增强数据）。
func marshalLocators(locs []sourceloc.SourceLocator) string {
	if len(locs) == 0 {
		return ""
	}
	b, err := json.Marshal(locs)
	if err != nil {
		logger.Warn(logComponent).Err(err).
			Int("locator_count", len(locs)).
			Msg("marshal source locators failed")
		return ""
	}
	return string(b)
}
