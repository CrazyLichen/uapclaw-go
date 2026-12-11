package knowledgebase

// result_dedupe_test.go 基础去重/近重复合并单测（31.5t/31.5n；31.5w 随编排层迁入）。

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestMergePartialOverlaps_子串包含 短文本为长文本字面子串 → 分低者删。
func TestMergePartialOverlaps_子串包含(t *testing.T) {
	results := []common.RetrievalResult{
		{Text: "退款需在 7 天内申请，逾期不受理", Score: 0.9},
		{Text: "退款需在 7 天内申请，逾期不受理，需提供订单号", Score: 0.8},
	}
	got := MergePartialOverlaps(results)
	// WK victim 语义：分数高者胜（0.9 短文本保留；同分才删短保长）
	if len(got) != 1 {
		t.Fatalf("应保留 1 条（子串包含合并）: %d", len(got))
	}
	if got[0].Score != 0.9 {
		t.Fatalf("分数高者应保留: %+v", got)
	}
}

// TestMergePartialOverlaps_分数优先 短文本分数更高 → 删长保短。
func TestMergePartialOverlaps_分数优先(t *testing.T) {
	results := []common.RetrievalResult{
		{Text: "退款需在 7 天内申请", Score: 0.9},
		{Text: "退款需在 7 天内申请，逾期不受理", Score: 0.5},
	}
	got := MergePartialOverlaps(results)
	if len(got) != 1 || got[0].Score != 0.9 {
		t.Fatalf("分数高者应保留: %+v", got)
	}
}

// TestMergePartialOverlaps_独立结论保留 重叠高但短文本独有词占比 >2% → 保留。
func TestMergePartialOverlaps_独立结论保留(t *testing.T) {
	// a 非 b 字面子串（重叠高但各自有独立结论——独有词占比 >2% 保护）
	a := "申请退款的入口在订单详情页右上角按钮处"
	b := "退款的申请流程是先在订单页提交申请，并附上发票扫描件与物流单号，审核周期五个工作日，超时需联系客服热线处理"
	got := MergePartialOverlaps([]common.RetrievalResult{{Text: a, Score: 0.9}, {Text: b, Score: 0.8}})
	if len(got) != 2 {
		t.Fatalf("独有词超阈不应合并: %d", len(got))
	}
}

// TestMergePartialOverlaps_规模比保护 两侧 token 数比 >3 → 保留（防父块包含子块）。
func TestMergePartialOverlaps_规模比保护(t *testing.T) {
	// 短文本非长文本字面子串（措辞不同），但 token 几乎全包含——规模比 >3 保护
	short := "要点采集器部署"
	var long strings.Builder
	long.WriteString("采集器部署要点与注意事项。")
	for i := 0; i < 30; i++ {
		long.WriteString("每台主机需要安装采集器客户端并配置上报地址，启动后自动注册。")
	}
	got := MergePartialOverlaps([]common.RetrievalResult{{Text: short, Score: 0.9}, {Text: long.String(), Score: 0.8}})
	if len(got) != 2 {
		t.Fatalf("规模比超限不应合并: %d", len(got))
	}
}

// TestTokenizeSimple_中文单字 中文按单字粒度、英文按词。
func TestTokenizeSimple_中文单字(t *testing.T) {
	toks := tokenizeSimple("退款 refund")
	if _, ok := toks["退"]; !ok {
		t.Fatalf("中文单字应入集: %v", toks)
	}
	if _, ok := toks["refund"]; !ok {
		t.Fatalf("英文词应入集: %v", toks)
	}
}

// TestDedupeResults 基础去重（31.5n：WeKnora Step2/8 对齐——同 chunk_id/同文本
// 保留首个。2026-12-10：gq 独立视图退役——gq 行在 mergeGeneratedQuestions
// 归并为正文行后进本函数，同 chunk_id 的 gq 残留行照常按 ID/签名去重）。
func TestDedupeResults(t *testing.T) {
	results := []common.RetrievalResult{
		{Text: "正文A", Metadata: map[string]any{"chunk_id": "c1"}},
		{Text: "正文A", Metadata: map[string]any{"chunk_id": "c2"}}, // 同文本
		{Text: "正文B", Metadata: map[string]any{"chunk_id": "c1"}}, // 同 ID
		{Text: "正文C", Metadata: map[string]any{"chunk_id": "c3"}},
	}
	got := DedupeResults(results)
	if len(got) != 2 {
		t.Fatalf("去重后应 2 条，实际 %d", len(got))
	}
	if got[0].Text != "正文A" || got[1].Text != "正文C" {
		t.Fatalf("应保留首个: %+v", got)
	}
}

// TestMergeGeneratedQuestions_gq换回正文 gq 归并（2026-12-10）：同 chunk 的
// gq 行与正文行合并单行、Score 取 max、问题串捕获；useGQ=false 过滤；
// gq 自形行保留 doc_id 等元数据。
func TestMergeGeneratedQuestions_gq换回正文(t *testing.T) {
	true_ := true
	// ①同 chunk 合并：gq 行 + hybrid 正文行 → 单行双标记（Annot 正交并存）
	in := []common.RetrievalResult{
		{ChunkID: "c1", DocID: "d1", Score: 0.9, Text: "正文A",
			Annot: &common.RetrievalAnnotations{Legs: "vector", VectorScore: 0.9}},
		{ChunkID: "c1-gq1", DocID: "d1", Score: 0.95, Text: "doc\n怎么申请退款",
			Metadata: map[string]any{"kind": "generated_question", "chunk_id": "c1", "doc_id": "d1"}},
	}
	got := mergeGeneratedQuestions(in, true_)
	if len(got) != 1 {
		t.Fatalf("同 chunk 应合并单行，实际 %d", len(got))
	}
	if got[0].Score != 0.95 || got[0].Text != "正文A" {
		t.Fatalf("Score 取 max、Text 保留正文: %+v", got[0])
	}
	if got[0].Annot == nil || !got[0].Annot.GQHit {
		t.Fatalf("应带问题增强标记: %+v", got[0].Annot)
	}
	if got[0].Annot.Legs != "vector" {
		t.Fatalf("hybrid 标记并存: %+v", got[0].Annot)
	}
	// 2026-12-10：问题文本去 docName 前缀（stripDocNamePrefix——展示层只要问题）
	if qs := got[0].Annot.GQQuestions; len(qs) != 1 || qs[0] != "怎么申请退款" {
		t.Fatalf("问题串捕获: %+v", got[0].Annot.GQQuestions)
	}

	// ②gq 自形行：无正文命中 → 保留问题文本占位（enrich 换回正文），
	// kind 键移除、doc_id 保留
	in2 := []common.RetrievalResult{
		{ChunkID: "c1-gq1", DocID: "d1", Score: 0.8, Text: "怎么申请退款",
			Metadata: map[string]any{"kind": "generated_question", "chunk_id": "c1", "doc_id": "d1"}},
	}
	got2 := mergeGeneratedQuestions(in2, true_)
	if len(got2) != 1 {
		t.Fatalf("gq 自形应单行，实际 %d", len(got2))
	}
	if got2[0].ChunkID != "c1" || got2[0].Text != "怎么申请退款" || got2[0].DocID != "d1" {
		t.Fatalf("自形行字段: %+v", got2[0])
	}
	if _, ok := got2[0].Metadata["kind"]; ok {
		t.Fatalf("kind 键应移除: %+v", got2[0].Metadata)
	}

	// ③useGQ=false：gq 行过滤，正文行保留（独立输入——用例①会原地写标记）
	in3 := []common.RetrievalResult{
		{ChunkID: "c1", DocID: "d1", Score: 0.9, Text: "正文A",
			Annot: &common.RetrievalAnnotations{Legs: "vector"}},
		{ChunkID: "c1-gq1", DocID: "d1", Score: 0.95, Text: "doc\n怎么申请退款",
			Metadata: map[string]any{"kind": "generated_question", "chunk_id": "c1"}},
	}
	got3 := mergeGeneratedQuestions(in3, false)
	if len(got3) != 1 || got3[0].Text != "正文A" {
		t.Fatalf("关闭开关应过滤 gq 行: %+v", got3)
	}
	if got3[0].Annot != nil && got3[0].Annot.GQHit {
		t.Fatalf("过滤路径不应带 gq 标记: %+v", got3[0].Annot)
	}
}

// TestFilterTopKStage_折叠与截断 同父多子命中折叠占一槽 + RerankTopK 截断。
func TestFilterTopKStage_折叠与截断(t *testing.T) {
	results := []common.RetrievalResult{
		{ChunkID: "c1", DocID: "d1", Score: 0.9, Text: "父文本A", Metadata: map[string]any{"parent_chunk_id": "p1"}},
		{ChunkID: "c2", DocID: "d1", Score: 0.85, Text: "父文本A", Metadata: map[string]any{"parent_chunk_id": "p1"}},
		{ChunkID: "c3", DocID: "d2", Score: 0.8, Text: "父文本B", Metadata: map[string]any{"parent_chunk_id": "p2"}},
		{ChunkID: "c4", DocID: "d3", Score: 0.7, Text: "独立命中", Metadata: map[string]any{"chunk_id": "c4"}},
	}
	cfg := &common.RetrievalConfig{RerankTopK: 2}
	got := FilterTopKStage(cfg, results)
	if len(got) != 2 {
		t.Fatalf("RerankTopK=2 应截到 2 条: %d", len(got))
	}
	// p1 组折叠为 1 槽（组分=最高子块 0.9），p2 组 0.8 占第二槽；c4 (0.7) 被截掉
	if got[0].ChunkID != "c1" || got[0].Score != 0.9 {
		t.Fatalf("p1 组代表应为最高分子块且继承组分: %+v", got[0])
	}
	if subs, _ := got[0].Metadata["sub_chunk_ids"].([]string); len(subs) != 1 || subs[0] != "c2" {
		t.Fatalf("组内兄弟子块应记 sub_chunk_ids: %+v", got[0].Metadata)
	}
	if got[1].ChunkID != "c3" || got[1].Score != 0.8 {
		t.Fatalf("p2 组应占第二槽: %+v", got[1])
	}
}

// TestFilterTopKStage_零值不截断 RerankTopK=0 保持原样。
func TestFilterTopKStage_零值不截断(t *testing.T) {
	results := []common.RetrievalResult{
		{ChunkID: "c1", Score: 0.9}, {ChunkID: "c2", Score: 0.8}, {ChunkID: "c3", Score: 0.7},
	}
	got := FilterTopKStage(&common.RetrievalConfig{}, results)
	if len(got) != 3 {
		t.Fatalf("RerankTopK=0 不截断: %d", len(got))
	}
}

// TestFilterTopKStage_折叠后槽位小于TopK 折叠使槽位数小于 RerankTopK 时
// 不得越界切片（2026-12-07 panic 回归：6 命中同父折叠 1 槽 < TopK=10）。
func TestFilterTopKStage_折叠后槽位小于TopK(t *testing.T) {
	results := make([]common.RetrievalResult, 0, 12)
	for i := 0; i < 12; i++ {
		results = append(results, common.RetrievalResult{
			ChunkID: fmt.Sprintf("c%d", i), DocID: "d1", Score: 0.9 - float64(i)*0.01,
			Text: "同父文本", Metadata: map[string]any{"parent_chunk_id": "p1"},
		})
	}
	cfg := &common.RetrievalConfig{RerankTopK: 10}
	got := FilterTopKStage(cfg, results)
	if len(got) != 1 {
		t.Fatalf("折叠后应剩 1 槽: %d", len(got))
	}
}

// TestSortResultsDeterministically 同分 tie-break 确定性。
func TestSortResultsDeterministically(t *testing.T) {
	results := []common.RetrievalResult{
		{ChunkID: "c2", DocID: "d1", Score: 0.9},
		{ChunkID: "c1", DocID: "d1", Score: 0.9},
		{ChunkID: "c9", DocID: "d0", Score: 0.9},
	}
	SortResultsDeterministically(results)
	if results[0].DocID != "d0" || results[1].ChunkID != "c1" || results[2].ChunkID != "c2" {
		t.Fatalf("确定性排序结果不符: %+v", results)
	}
}

// TestMergePartialOverlaps_图扩展标记继承 被合并删除的低分行带图扩展徽标/溯源时，
// 保留行必须继承（2026-12-07 用户确认语义：合并不丢召回来源信息）。
func TestMergePartialOverlaps_图扩展标记继承(t *testing.T) {
	long := common.RetrievalResult{
		Text: "进纸电机绕组短路会导致连续卡纸，同时可能伴随搓纸轮停转", Score: 0.9,
		Metadata: map[string]any{"chunk_id": "c1"},
	}
	short := common.RetrievalResult{
		Text: "进纸电机绕组短路会导致连续卡纸", Score: 0.5,
		Metadata: map[string]any{"chunk_id": "c2"},
		Annot: &common.RetrievalAnnotations{GraphExpanded: true,
			GraphSourceTriples: []common.GraphTriple{{Subject: "短路", Predicate: "导致", Object: "卡纸"}}},
	}
	out := MergePartialOverlaps([]common.RetrievalResult{long, short})
	require.Len(t, out, 1, "近重复合并保留高分长文本")
	assert.Equal(t, "c1", out[0].Metadata["chunk_id"])
	require.NotNil(t, out[0].Annot, "徽标应从被删行继承")
	assert.Equal(t, true, out[0].Annot.GraphExpanded)
	require.Len(t, out[0].Annot.GraphSourceTriples, 1, "溯源三元组应继承")
	assert.Equal(t, "短路", out[0].Annot.GraphSourceTriples[0].Subject)
}

// TestCollapseParentSlots_图扩展标记继承 同父块槽折叠时代表行必须继承组内
// 图扩展标记（代表取最高分行，未必是图扩展行）。
func TestCollapseParentSlots_图扩展标记继承(t *testing.T) {
	results := []common.RetrievalResult{
		{Text: "高分正文行", Score: 0.9, ChunkID: "child-a",
			Metadata: map[string]any{"chunk_id": "child-a", "parent_chunk_id": "p1"}},
		{Text: "低分图扩展行", Score: 0.5, ChunkID: "child-b",
			Metadata: map[string]any{"chunk_id": "child-b", "parent_chunk_id": "p1"},
			Annot: &common.RetrievalAnnotations{GraphExpanded: true,
				GraphSourceTriples: []common.GraphTriple{{Subject: "激光器", Predicate: "导致", Object: "全白"}}}},
	}
	out := CollapseParentSlots(results)
	require.Len(t, out, 1, "同父块折叠为一槽")
	assert.Equal(t, "高分正文行", out[0].Text, "代表取最高分行")
	require.NotNil(t, out[0].Annot, "代表应继承组内图扩展徽标")
	assert.Equal(t, true, out[0].Annot.GraphExpanded)
	require.Len(t, out[0].Annot.GraphSourceTriples, 1)
	assert.Equal(t, "激光器", out[0].Annot.GraphSourceTriples[0].Subject)
}
