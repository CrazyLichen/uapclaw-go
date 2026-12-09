package settle

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Deps 归档执行依赖（构造期注入具体类型，真实链纪律——禁窄替身承载能力面；
// Lookup/Neighbor/Extract 走函数/运行时注入缝，对齐 HitCountProvider 惯例）。
type Deps struct {
	// KB settle 专用写入实例（extractor=nil，决议 10；绕护栏直调，决议 1）——
	// 31.5x 起 AddDocuments 案例归档退役，本实例只承担 AddTripleIndex 边落库
	// （indexManager/embedModel 注入保留，chunker 注入删除）
	KB *knowledgebase.GraphKnowledgeBase
	// Archive 案例文本归档执行（31.5x：kbadmin.Domain.ArchiveCaseDoc 闭包绑定
	// 历史库 KBID——案例文本统一走 kbadmin pipeline 台账/父子切分/富化键集；
	// 31.5y：extraDocs=图片附件 caption 形态文档；2026-12-17 修复：返回双 ID
	// ——parentChunkID 父块（问题提取关联）/anchorChunkID 首子块（边 chunk_id
	// 锚定，与 KB tripleStep"边锚源子块"契约统一——父块不进索引锚不中）；
	// nil = 装配缺位 → 案例文档跳过（边照常落库，缺位语义与 deps/KB nil 同构）
	Archive func(ctx context.Context, docID string, caseDoc reranker.Document,
		extraDocs []reranker.Document) (parentChunkID, anchorChunkID string, err error)
	// ArchiveQuestions 案例检索问题两步落库（31.5y：QuestionsJSON 追加 + gq
	// 向量行——kbadmin.Domain.ArchiveCaseQuestions 闭包）；nil 跳过
	ArchiveQuestions func(ctx context.Context, docID, chunkID, docName string, questions []string) error
	// Lookup 边级字段查询（装配层闭包：caption embedding+过滤+端点等值校验）
	Lookup EdgeLookup
	// SymptomNeighbor 表象实体近邻（归类边 subject 侧比对）
	SymptomNeighbor EntityNeighbor
	// RootCauseNeighbor 根因实体近邻（归类边 object 侧比对）
	RootCauseNeighbor EntityNeighbor
	// Extract 摘要五项抽取运行时（nil = 未装配 → 降级归档路径）
	Extract *ExtractRuntime
	// EntityUpsert 实体池写入（归档增强：实体名单独嵌入入 entities 池，
	// 归一比对维度=实体 vs 实体——消除整条边 caption 对单实体比对的稀释；
	// nil 跳过——实体池不写则归一近邻永远空，行为退回旧形态）
	EntityUpsert func(ctx context.Context, kind, name string) error
	// EvolveFn 演进信号注入（handleEvolutionFromSignals 桥接；nil 跳过）
	EvolveFn func(ctx context.Context, st *diagstate.DiagnosisState)
	// Now settled_at 时钟（测试注入；nil 用 time.Now）
	Now func() time.Time
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Archive 按落库动作表执行（spec 31.8 §5.3 ②-⑥；节点体零路径分支——查表分流）。
func Archive(ctx context.Context, d *Deps, st *diagstate.DiagnosisState) error {
	// 缺位装配防御（deps/KB nil = 图装配未注入沉淀依赖——测试/缺位期形态）：
	// 沉淀跳过不报错（终态照常，缺位语义与 agent 节点缺位同构）
	if d == nil || d.KB == nil {
		logger.Warn(logComponentSettle).Msg("settle skip: deps/kb nil (assembly not injected)")
		_ = st
		return nil
	}
	if st == nil {
		return fmt.Errorf("settle archive: state nil")
	}
	cited := len(st.Conclusion.Citations) > 0
	act := LookupAction(st.Conclusion.SourceScope, cited)
	entry := EntryOf(act)
	// 防御：无结论不沉淀（agent 缺位直达 settle 时 Conclusion 空——"确认解决
	// 即沉淀"语义要求存在被确认的结论；空结论归档会产生垃圾案例）
	if entry.action != actHitCount && st.Conclusion.Solution == "" {
		logger.Warn(logComponentSettle).
			Str("scope", string(st.Conclusion.SourceScope)).
			Msg("settle skip: no conclusion to archive (agent pending integration)")
		return nil
	}
	logger.Info(logComponentSettle).
		Str("action", string(act)).
		Str("scope", string(st.Conclusion.SourceScope)).
		Msg("settle archive by action table")
	switch entry.action {
	case actHitCount:
		// 历史库命中：边级 hit_count 增量（append-only 聚合，偏差 5）；
		// 案例文档 metadata.hit_count bump ⤴️kbadmin 台账批（spec §7 偏差 5）
		return bumpCitationEdges(ctx, d, st)
	default:
		return archiveNewCase(ctx, d, st, entry)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// bumpCitationEdges 命中路径：对每个引用案例的既有边做 hit_count 增量副本
// （偏差 5；Lookup 缺失/失败时降级跳过——增量是优化不是闸门）
func bumpCitationEdges(ctx context.Context, d *Deps, st *diagstate.DiagnosisState) error {
	bumped := 0
	for _, docID := range st.Conclusion.Citations {
		if d.Lookup == nil {
			break // 未装配边查询 → 命中路径只记 trail（闭环不阻塞）
		}
		edges, err := d.Lookup(ctx, map[string]string{"doc_id": docID})
		if err != nil {
			logger.Warn(logComponentSettle).Err(err).
				Str("case_doc", docID).
				Msg("settle bump: citation edge lookup failed, skip")
			continue
		}
		for _, tr := range edges {
			copy := cloneTriple(tr)
			// 命中回查副本：doc_id=被引用案例（级联归位）；chunk_id 保留原边
			// 锚（annotateEdge 第三参空=不覆写——该案例的边本就锚它自己的子块）
			annotateEdge(&copy, docID, "")
			copy.Metadata["hit_count"] = 1 // 新副本按单次命中计数；聚合求和=原值+1
			// 31.5x 对齐（S1/S2 回归修复）：边副本落库走 AddTripleIndex——
			// appendEdgeChunk/AddDocuments 在 31.5x 退役 chunker 注入后必然
			// 报 "chunker is required"（bump=0，与 archiveNewCase.ToBump 同款形态）
			if err := d.KB.AddTripleIndex(ctx, []common.Triple{copy}); err != nil {
				logger.Warn(logComponentSettle).Err(err).
					Str("case_doc", docID).
					Msg("settle bump copy failed, skip")
				continue
			}
			bumped++
		}
	}
	logger.Info(logComponentSettle).
		Int("docs", len(st.Conclusion.Citations)).
		Int("edges_bumped", bumped).
		Msg("settle hit_count bumped")
	return nil
}

// archiveNewCase 新案例归档（spec §5.3 ③-⑤）：抽取→归一去重→案例文档→边落库→演进信号
func archiveNewCase(ctx context.Context, d *Deps, st *diagstate.DiagnosisState,
	entry settleEntry) error {
	caseDocID := uuid.NewString()
	caseText := BuildCaseText(st)

	// ③摘要五项抽取（一次 LLM 调用；失败降级——案例本体不丢，spec §5.4）
	var ext *ExtractOut
	if entry.extract && d.Extract != nil {
		var err error
		ext, err = d.Extract.ExtractFive(ctx, caseText, st.Conclusion)
		if err != nil {
			logger.Warn(logComponentSettle).Err(err).
				Str("case_doc", caseDocID).
				Msg("settle extract failed, degrade to no-brief archive")
			ext = nil
		}
	}

	// ④归一+边级去重（决议 7/9；抽取降级时以状态内确定性字段合成抽取形态）
	dedupIn := ext
	if dedupIn == nil {
		dedupIn = degradeExtractOut(st)
	}
	// ③b steps 确定性兜底（2026-12-16 真模型实证：deepseek 偶发省略 steps 键；
	// 排查步骤主料本就来自结论——Troubleshooting/Solution 分句合成，不依赖
	// LLM 输出完整性；抽取成功与降级两路统一兜底）
	if len(dedupIn.Steps) == 0 {
		dedupIn.Steps = deriveSteps(st.Conclusion)
	}
	var dr *DedupResult
	if d.Lookup != nil {
		var err error
		dr, err = NormalizeAndDedup(ctx, dedupIn, d.SymptomNeighbor, d.RootCauseNeighbor, d.Lookup)
		if err != nil {
			logger.Warn(logComponentSettle).Err(err).
				Str("case_doc", caseDocID).
				Msg("settle dedup failed, degrade to direct insert")
			dr = &DedupResult{ToInsert: dedupIn.Triples}
		}
	} else {
		dr = &DedupResult{ToInsert: dedupIn.Triples}
	}

	// ⑤b 附件拆分（31.5y）：图片附件 → caption 形态文档（pipeline 图片链
	// 自动生效：isImageSourceDoc 单块保护 + image_path 台账自由键）；其余附件
	// 进 caseText 附件清单段（可追溯）。D-31.5y-2：caption 文本 = 文件名+表象行
	// （settle 侧无 vision 装配）
	caseDocs, attachSection := attachmentDocs(st)
	if attachSection != "" {
		caseText += "\n\n" + attachSection
	}
	// ⑤案例文档（chunks collection）+ 边（triples collection）双写。
	// 31.5x：案例文本统一走 kbadmin 同步归档入口（台账行 + 父子切分 + 富化
	// 键集继承——旧 AddDocuments 旧链退役，规则 8）；Archive 缺位 → 案例文档
	// 跳过并 Warn（边照常落库，缺位语义同构）
	caseDoc := reranker.Document{ID: caseDocID, Text: caseText, Metadata: map[string]any{
		"problem_id":       st.Input.ProblemID,
		"component":        dedupIn.Component,
		"title":            st.Input.Title,
		"hit_count":        1,
		"settled_at":       nowUnix(d),
		"symptom_brief":    briefOr(dedupIn.SymptomBrief, st.Features.Symptom),
		"root_cause_brief": briefOr(dedupIn.RootCauseBrief, st.Conclusion.RootCause),
		"discriminative":   dedupIn.Steps,
		"source_scope":     string(st.Conclusion.SourceScope),
	}}
	parentChunkID, anchorChunkID := "", ""
	if d.Archive == nil {
		logger.Warn(logComponentSettle).
			Str("case_doc", caseDocID).
			Msg("settle archive: case doc sink not injected (assembly missing), skip case doc")
	} else {
		parentID, anchorID, aerr := d.Archive(ctx, caseDocID, caseDoc, caseDocs)
		if aerr != nil {
			return fmt.Errorf("settle archive: archive case doc: %w", aerr)
		}
		parentChunkID, anchorChunkID = parentID, anchorID
	}
	// 边锚定保底（2026-12-17 修复：锚=首子块；切分产物空等异常形态回退
	// caseDocID 并 Warn——锚不中但边不丢，级联删由 doc_id 承担）
	if anchorChunkID == "" {
		logger.Warn(logComponentSettle).
			Str("case_doc", caseDocID).
			Msg("settle archive: anchor chunk id empty, edge falls back to case doc id")
		anchorChunkID = caseDocID
	}
	// ⑤c 检索问题落库（31.5y：QuestionsJSON 追加 + gq 向量行，关联父块；
	// Archive 缺位（无父块）或问题空 → 跳过）
	if d.ArchiveQuestions != nil && parentChunkID != "" && len(dedupIn.Questions) > 0 {
		if qerr := d.ArchiveQuestions(ctx, caseDocID, parentChunkID, fmt.Sprint(caseDoc.Metadata["title"]), dedupIn.Questions); qerr != nil {
			// 问题落库失败降级：案例照常归档（Warn 带上下文——边/tail 不受影响）
			logger.Warn(logComponentSettle).Err(qerr).
				Str("case_doc", caseDocID).
				Str("parent_chunk_id", parentChunkID).
				Msg("settle questions archive failed, case archived without gq")
		}
	}
	// 新边：metadata 全套（doc_id=案例 doc id——DeleteDocuments 级联删边；
	// chunk_id=首子块——图扩锚定，2026-12-17 修复）
	inserts := make([]common.Triple, 0, len(dr.ToInsert))
	for _, tr := range dr.ToInsert {
		copy := cloneTriple(tr)
		annotateEdge(&copy, caseDocID, anchorChunkID)
		inserts = append(inserts, copy)
	}
	if len(inserts) > 0 {
		if err := d.KB.AddTripleIndex(ctx, inserts); err != nil {
			// triples 落库失败降级：案例照常归档（spec §5.4），Warn 带上下文
			logger.Warn(logComponentSettle).Err(err).
				Str("case_doc", caseDocID).
				Int("edge_count", len(inserts)).
				Msg("settle triples build failed, case archived without edges")
		}
	}
	// 归档增强：归一后实体入实体池（归一比对维度修正——ToInsert 新边端点
	// 才入池；ToBump 命中说明实体已在池）。失败降级：归档主链不受影响
	if d.EntityUpsert != nil {
		for _, up := range []struct{ kind, name string }{
			{"symptom", dr.Symptom},
			{"root_cause", dr.RootCause},
		} {
			if up.name == "" {
				continue
			}
			if err := d.EntityUpsert(ctx, up.kind, up.name); err != nil {
				logger.Warn(logComponentSettle).Err(err).
					Str("case_doc", caseDocID).
					Str("entity_kind", up.kind).
					Msg("settle entity upsert failed, pool entry skipped")
			}
		}
	}
	// bump 边（append-only 副本，偏差 5）：doc_id 覆写为新案例（级联归新案例），
	// chunk_id 锚新案例首子块（与 inserts 同语义——副本记录"新案例再次证实"）
	bumped := 0
	for _, tr := range dr.ToBump {
		copy := cloneTriple(tr)
		annotateEdge(&copy, caseDocID, anchorChunkID)
		copy.Metadata["hit_count"] = 1 // 新副本按单次命中计数；聚合求和=原值+1
		if err := d.KB.AddTripleIndex(ctx, []common.Triple{copy}); err != nil {
			logger.Warn(logComponentSettle).Err(err).
				Str("case_doc", caseDocID).
				Msg("settle bump copy failed, skip")
			continue
		}
		bumped++
	}

	// ⑥演进信号（表项字段触发；仅 agent 路径）
	if entry.evolution && d.EvolveFn != nil {
		d.EvolveFn(ctx, st)
	}
	logger.Info(logComponentSettle).
		Str("case_doc", caseDocID).
		Int("edges_new", len(inserts)).
		Int("edges_bump", bumped).
		Bool("degraded", ext == nil).
		Msg("settle case archived")
	return nil
}

// ──────────────────────────── 非导出辅助 ────────────────────────────

// deriveSteps 排查步骤确定性合成（结论 Troubleshooting/Solution 按分句切，
// ≤3 条；steps 主料=结论，LLM 偶发省略不致 metadata.discriminative 落空）。
func deriveSteps(c diagstate.DiagnosisConclusion) []string {
	raw := strings.TrimSpace(c.Troubleshooting + "；" + c.Solution)
	if raw == "；" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '；' || r == '。' || r == '\n' || r == ';'
	})
	out := make([]string, 0, 3)
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
			if len(out) == 3 {
				break
			}
		}
	}
	return out
}

// degradeExtractOut 抽取降级形态：以状态内确定性字段合成（无 LLM 也能归一/落边/出问题素材——
// 边端点用原始表象/根因，归一近邻查询仍可聚合）。组件键 2026-12-06 收窄后
// 仅 LLM 抽取路径可产（降级路径无来源，Component 恒空）。
func degradeExtractOut(st *diagstate.DiagnosisState) *ExtractOut {
	out := &ExtractOut{
		SymptomBrief:   st.Features.Symptom,
		RootCauseBrief: st.Conclusion.RootCause,
	}
	// 31.5y：降级路径问题确定性兜底（抽取失败/无 LLM 时 gq 素材不落空——
	// 表象短句本身就是天然检索问法）
	if sb := out.SymptomBrief; sb != "" {
		out.Questions = []string{sb + " 如何排查处理"}
	}
	if st.Conclusion.RootCause != "" && st.Conclusion.Solution != "" {
		out.Triples = append(out.Triples, edgeTriple(st.Features.Symptom, "归类", st.Conclusion.RootCause))
	}
	return out
}

// edgeTriple 边快捷构造（Metadata 非 nil 契约）
func edgeTriple(s, p, o string) common.Triple {
	return common.Triple{Subject: s, Predicate: p, Object: o, Metadata: map[string]any{}}
}

// annotateEdge 边 metadata 全套（spec §6：doc_id/hit_count/类型枚举/problem_id；
// doc_id=案例 doc id——DeleteDocuments(docID) 级联删边。2026-12-17 修复：
// ①chunk_id=anchorChunkID（首子块——图扩锚定契约，与 KB tripleStep 边锚源
// 子块统一；anchorChunkID 空=命中回查副本场景，保留原边 chunk_id 不覆写）；
// ②case_doc_id 别名键退役（与 doc_id 全等，Lookup 过滤统一走 doc_id——规则 8）
func annotateEdge(tr *common.Triple, caseDocID, anchorChunkID string) {
	if tr.Metadata == nil {
		tr.Metadata = map[string]any{}
	}
	tr.Metadata["doc_id"] = caseDocID
	tr.Metadata["hit_count"] = 1
	if anchorChunkID != "" {
		tr.Metadata["chunk_id"] = anchorChunkID
	}
	// 平铺端点/谓词字段（Lookup 字段过滤键依赖——向量 store metadata 过滤消费）
	tr.Metadata["subject"] = tr.Subject
	tr.Metadata["predicate"] = tr.Predicate
	tr.Metadata["object"] = tr.Object
	switch tr.Predicate {
	case "归类":
		tr.Metadata["subject_type"], tr.Metadata["object_type"] = "表象", "根因类别"
	case "方案":
		tr.Metadata["subject_type"], tr.Metadata["object_type"] = "根因类别", "方案"
	case "影响":
		tr.Metadata["subject_type"], tr.Metadata["object_type"] = "根因类别", "组件"
	}
}

// nowUnix settled_at（时钟注入）
func nowUnix(d *Deps) int64 {
	if d.Now != nil {
		return d.Now().Unix()
	}
	return time.Now().Unix()
}

// firstNonEmpty 首个非空串
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// briefOr 摘要回退（抽取降级时用确定性字段兜底）
func briefOr(brief, fallback string) string {
	if brief != "" {
		return brief
	}
	return fallback
}

// cloneTriple 边副本（Metadata 深拷贝——annotateEdge 覆写不污染源）
func cloneTriple(tr common.Triple) common.Triple {
	c := common.Triple{Subject: tr.Subject, Predicate: tr.Predicate, Object: tr.Object,
		Metadata: make(map[string]any, len(tr.Metadata)+2)}
	for k, v := range tr.Metadata {
		c.Metadata[k] = v
	}
	return c
}

// attachmentDocs 输入附件拆分（31.5y）：image 附件 → caption 形态文档
// （source_type=image_caption + image_path——kbadmin pipeline 图片链自动生效；
// D-31.5y-2：caption 文本 = 文件名+表象行，settle 侧无 vision 装配）；
// 其余附件（document）返回清单段文本（caseText 可追溯）。图片不可读（落盘
// 文件缺失）降级跳过单条。
func attachmentDocs(st *diagstate.DiagnosisState) (docs []reranker.Document, listSection string) {
	var docLines []string
	for _, a := range st.Input.Attachments {
		switch a.Kind {
		case "image":
			data, err := os.ReadFile(a.Path)
			if err != nil {
				logger.Warn(logComponentSettle).Err(err).
					Str("path", a.Path).
					Msg("settle attachment image unreadable, skip")
				continue
			}
			_ = data
			caption := a.Filename
			if sb := st.Features.Symptom; sb != "" {
				caption += "：" + sb
			}
			docs = append(docs, reranker.Document{
				ID:   uuid.NewString(),
				Text: caption,
				Metadata: map[string]any{
					"source_type": "image_caption",
					"image_path":  a.Path,
					"title":       a.Filename,
					"mime_type":   a.MimeType,
				},
			})
		default:
			docLines = append(docLines, "- "+a.Kind+"："+a.Filename)
		}
	}
	if len(docLines) > 0 {
		listSection = "附件清单：\n" + strings.Join(docLines, "\n")
	}
	return docs, listSection
}
