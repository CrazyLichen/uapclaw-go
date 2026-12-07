package kbsearch

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestRenderCitations 引用溯源渲染（spec §4：历史工单/业务文档两形态 + 降级）
func TestRenderCitations(t *testing.T) {
	hist := []common.RetrievalResult{
		{DocID: "d1", Metadata: map[string]any{
			"ticket_no": "T-1001", "title": "收不到消息-证书过期"}},
		{DocID: "d2", Metadata: map[string]any{"ticket_no": "T-1002"}}, // 无 title → 降级
	}
	biz := []common.RetrievalResult{
		{DocID: "d3", Metadata: map[string]any{
			"doc_name": "推送服务手册", "section_path": "3.2 重连机制"}},
		{DocID: "d4", Metadata: map[string]any{"doc_name": "网关手册"}}, // 无小节 → 只出文档行
	}
	s := RenderCitations(hist, biz)
	require.Contains(t, s, "[历史工单 T-1001] 收不到消息-证书过期")
	require.Contains(t, s, "[历史工单 T-1002]") // 降级行仍在
	require.Contains(t, s, "[业务文档 推送服务手册] 3.2 重连机制")
	require.Contains(t, s, "[业务文档 网关手册]")
	require.True(t, strings.HasPrefix(s, "参考来源："))
}

// TestRenderCitations_空候选 双向全空 → 空串（不出现空"参考来源"节）
func TestRenderCitations_空候选(t *testing.T) {
	require.Empty(t, RenderCitations(nil, nil))
	require.Empty(t, RenderCitations([]common.RetrievalResult{{DocID: "x"}}, nil)) // 无 metadata 也无编号 → 无可渲染行
}

// TestRenderCitations_富化键回落 富化双键名回落（2026-12-07）：历史 problem_id
// 兜底 ticket_no（settle 案例台账自由键）、业务 file_name 兜底 doc_name
// （chunkMetaEnrichProvider 键）——键名对齐前两路恒空实证。
func TestRenderCitations_富化键回落(t *testing.T) {
	hist := []common.RetrievalResult{
		{DocID: "d1", Metadata: map[string]any{"problem_id": "PB-001", "title": "需求模板字段标签错误"}},
	}
	biz := []common.RetrievalResult{
		{DocID: "d2", Metadata: map[string]any{"file_name": "运维手册.pdf"}},
	}
	out := RenderCitations(hist, biz)
	assert.Contains(t, out, "[历史工单 PB-001] 需求模板字段标签错误")
	assert.Contains(t, out, "[业务文档 运维手册.pdf]")
}
