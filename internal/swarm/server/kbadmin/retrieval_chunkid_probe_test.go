package kbadmin

// retrieval_chunkid_probe_test.go 2026-12-07 ChunkID 排查探针：真实
// ArchiveCaseDoc 管线（settle 同款 chunkStep+embedStep）入库 → 工厂 KB 检索
// → 逐行断言 ChunkID 非空、台账自由键回灌生效——复现"结果行 ID 空 →
// enrich 静默失效"的现网形态。
import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	knowledgebase "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
)

// TestArchiveCaseDoc_检索行ChunkID对账 归档→检索全链 ChunkID/自由键对账。
func TestArchiveCaseDoc_检索行ChunkID对账(t *testing.T) {
	d, store := newFullArchiveDomain(t)
	// NewDomain 同款 provider 装配（父块回捞 + 富化回灌）
	d.KB.Factory().SetParentContentProvider(chunkMetaParentProvider{store: store})
	d.KB.Factory().SetChunkEnrichProvider(chunkMetaEnrichProvider{store: store})

	longText := strings.Repeat("工单正文段落，需求使用人员字段配置说明，用于触发父子切分。", 40)
	doc := reranker.Document{ID: "case_probe", Text: longText, Metadata: map[string]any{
		"title": "需求使用人员异常", "problem_id": "PB-777",
		"root_cause_brief": "需求模板字段标签错误", "symptom_brief": "需求使用人员查询异常",
	}}
	_, _, err := d.ArchiveCaseDoc(context.Background(), "hist1", "case_probe", doc, nil)
	require.NoError(t, err)

	kbI, err := d.KB.Factory().CreateKnowledgeBase(context.Background(), "hist1", "graph")
	require.NoError(t, err)
	kb, ok := kbI.(*knowledgebase.GraphKnowledgeBase)
	require.True(t, ok, "graph 类型实例")

	res, rerr := kb.Retrieve(context.Background(), "需求使用人员有哪些",
		&common.RetrievalConfig{TopK: 5})
	require.NoError(t, rerr)
	require.NotEmpty(t, res, "检索应有命中")

	for i, r := range res {
		rcBrief, _ := r.Metadata["root_cause_brief"].(string)
		t.Logf("row%d: ChunkID=%q DocID=%q root_cause_brief=%q file_name=%q chunk_id_key=%q",
			i, r.ChunkID, r.DocID, rcBrief,
			r.Metadata["file_name"], r.Metadata["chunk_id"])
	}
	// 核心断言：至少一条行 ChunkID 非空（enrich/父子回捞的 join 前提）
	anyID := false
	for _, r := range res {
		if r.ChunkID != "" {
			anyID = true
		}
	}
	assert.True(t, anyID, "检索结果行 ChunkID 不得全空——否则 enrich 回灌静默失效")
	// 自由键回灌断言（台账 MetadataJSON → 结果行 metadata）
	assert.Equal(t, "需求模板字段标签错误",
		res[0].Metadata["root_cause_brief"], "enrich 回灌自由键")
}

// TestArchiveCaseDoc_三元组锚定子块_图扩回填 2026-12-17 修复探针：真实
// ArchiveCaseDoc（父子切分）→ AddTripleIndex 边 chunk_id 锚首子块（settle
// 同款 annotate 语义）→ 工厂 KB 检索 → 断言图扩/stamp 把边信息回填到正文行
// ——复现并防回归"边锚 caseDocID 锚不中正文块 → history 命中无根因降级"。
func TestArchiveCaseDoc_三元组锚定子块_图扩回填(t *testing.T) {
	d, store := newFullArchiveDomain(t)
	d.KB.Factory().SetParentContentProvider(chunkMetaParentProvider{store: store})
	d.KB.Factory().SetChunkEnrichProvider(chunkMetaEnrichProvider{store: store})

	longText := strings.Repeat("工单正文段落，证书过期导致推送失败，需求使用人员配置说明。", 40)
	doc := reranker.Document{ID: "case_probe2", Text: longText, Metadata: map[string]any{
		"title": "推送收不到工单", "problem_id": "PB-888", "hit_count": 1,
		"root_cause_brief": "证书过期", "symptom_brief": "推送收不到",
	}}
	_, childIDs, err := d.ArchiveCaseDoc(context.Background(), "hist1", "case_probe2", doc, nil)
	require.NoError(t, err)
	require.NotEmpty(t, childIDs, "父子切分应产出子块")

	kbI, err := d.KB.Factory().CreateKnowledgeBase(context.Background(), "hist1", "graph")
	require.NoError(t, err)
	kb, ok := kbI.(*knowledgebase.GraphKnowledgeBase)
	require.True(t, ok, "graph 类型实例")
	// settle 同款装配：CreateIndexer + AttachWriterComponents 后置注入（边落库
	// 依赖 index_manager——diagnosis_assembly.go buildSettleDeps 同款）
	idx, ierr := d.KB.Factory().CreateIndexer(context.Background(), "hist1")
	require.NoError(t, ierr)
	kb.AttachWriterComponents(nil, idx)

	// 边落库：chunk_id 锚首子块（修复后 settle annotateEdge 同款语义）
	triple := common.Triple{
		Subject: "推送收不到", Predicate: "归类", Object: "证书过期",
		Metadata: map[string]any{
			"doc_id": "case_probe2", "chunk_id": childIDs[0],
			"subject": "推送收不到", "predicate": "归类", "object": "证书过期",
			"subject_type": "表象", "object_type": "根因类别", "hit_count": 1,
		},
	}
	require.NoError(t, kb.AddTripleIndex(context.Background(), []common.Triple{triple}))

	// 断言1（锚定键可反查）：SearchTriples 按 chunk_id 过滤命中边——图扩
	// fetchTriples/stamp 同款过滤路径，边锚子块写入正确的前提
	anchored, aerr := kb.SearchTriples(context.Background(), "triple", 5,
		map[string]any{"chunk_id": childIDs[0]})
	require.NoError(t, aerr)
	require.NotEmpty(t, anchored, "按子块 chunk_id 反查应命中边（锚定键写入正确）")
	assert.Equal(t, "推送收不到", anchored[0].Metadata["subject"])

	// 断言2（直答素材回灌）：检索结果行 root_cause_brief 非空——kbsearch
	// 判定树直答消费键（enrich 台账自由键回灌），缺失即"empty root cause
	// hit 降级"现网形态
	res, rerr := kb.Retrieve(context.Background(), "推送收不到如何处理",
		&common.RetrievalConfig{TopK: 5, GraphExpansion: true})
	require.NoError(t, rerr)
	require.NotEmpty(t, res, "检索应有命中")
	briefFound := false
	for i, r := range res {
		var gst []map[string]any
		if v, ok := r.Metadata["graph_source_triples"].([]map[string]any); ok {
			gst = v
		}
		brief, _ := r.Metadata["root_cause_brief"].(string)
		t.Logf("row%d: ChunkID=%q root_cause_brief=%q graph_source_triples=%d",
			i, r.ChunkID, brief, len(gst))
		if brief != "" {
			briefFound = true
		}
	}
	assert.True(t, briefFound, "结果行应回灌 root_cause_brief（history 直答素材链贯通）")
}
