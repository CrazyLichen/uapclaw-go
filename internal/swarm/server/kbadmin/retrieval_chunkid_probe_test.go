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

	knowledgebase "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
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
