package kbadmin

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestUpsertSystemKBs_首次创建 系统库首次启动幂等创建（spec §2.1 参数逐项断言）
func TestUpsertSystemKBs_首次创建(t *testing.T) {
	d := newTestDomain(t)
	require.NoError(t, d.UpsertSystemKBs(t.Context()))

	biz, err := d.KB.Get(SystemBusinessKBID)
	require.NoError(t, err)
	hist, err := d.KB.Get(SystemHistoryKBID)
	require.NoError(t, err)

	for _, tc := range []struct {
		kb                       *KBInfo
		readonly, sealed, pinned bool
		typ                      string
	}{
		{biz, true, false, true, "document"},
		{hist, true, true, true, "document"},
	} {
		require.Equal(t, tc.typ, tc.kb.Type)
		require.True(t, tc.kb.Pinned)
		require.Equal(t, tc.readonly, tc.kb.Readonly)
		require.Equal(t, tc.sealed, tc.kb.Sealed)
	}

	// 参数锁死断言（spec §2.1 差异表；31.5m：retrieval/enhance 段已从库配置摘除）
	cBiz := ParseKBConfig(biz.ConfigJSON)
	require.Equal(t, "auto", cBiz.Chunker.Type) // 31.5b：业务库切分策略 auto
	// 2026-12-19 用户拍板：全部库默认 base chunk 对齐 WeKnora 512/80
	require.Equal(t, 512, cBiz.Chunker.ChunkSize)
	require.Equal(t, 80, cBiz.Chunker.ChunkOverlap)
	// 2026-12-10 用户拍板：业务库开父子分块（父块缺省 4096 对齐 WeKnora）
	require.True(t, cBiz.Chunker.EnableParentChild)
	require.Equal(t, 4096, cBiz.Chunker.ParentChunkSize)
	// 2026-12-14 用户拍板：业务库问题生成与图片描述默认关闭（对齐 WeKnora
	// question_generation_config/image_processing_config 默认关）
	require.False(t, cBiz.Enhance.Enabled)
	require.NotNil(t, cBiz.ImageCaption)
	require.False(t, cBiz.ImageCaption.Enabled)

	cHist := ParseKBConfig(hist.ConfigJSON)
	// 31.5x：历史库父子切分定稿——父块 4096（原 4000/0 整单不切的全文语义
	// 由父块回捞承接）；2026-12-19 拍板 overlap 对齐 WeKnora 80
	require.Equal(t, 512, cHist.Chunker.ChunkSize)
	require.Equal(t, 80, cHist.Chunker.ChunkOverlap)
	require.True(t, cHist.Chunker.EnableParentChild)
	require.Equal(t, 4096, cHist.Chunker.ParentChunkSize)
	// 2026-12-10 恢复库级增强：历史库归档统一走 enhance 问题生成
	require.True(t, cHist.Enhance.Enabled)
	require.Equal(t, 3, cHist.Enhance.QuestionCount)
	// 2026-12-29 拍板：图像描述解析默认显式关——历史库段缺省同样落默认关
	// （nil=自动语义已退役）
	require.NotNil(t, cHist.ImageCaption)
	require.False(t, cHist.ImageCaption.Enabled)
}

// TestUpsertSystemKBs_幂等指纹一致 已存在且 embedding 指纹一致 → 跳过（不重建）
func TestUpsertSystemKBs_幂等指纹一致(t *testing.T) {
	d := newTestDomain(t)
	require.NoError(t, d.UpsertSystemKBs(t.Context()))
	kb, _ := d.KB.Get(SystemHistoryKBID)
	before := kb.UpdatedAt

	// 再跑一遍：指纹一致 → 不触碰记录
	require.NoError(t, d.UpsertSystemKBs(t.Context()))
	kb2, _ := d.KB.Get(SystemHistoryKBID)
	require.Equal(t, before, kb2.UpdatedAt)
}

// TestUpsertSystemKBs_chunker指纹不一致触发重建 chunker 段变化（2026-12-19 新增
// 指纹维度）→ 同样触发 config 回写 + 全量重解析，存量系统库随 seed 升级
func TestUpsertSystemKBs_chunker指纹不一致触发重建(t *testing.T) {
	d := newTestDomain(t)
	require.NoError(t, d.UpsertSystemKBs(t.Context()))

	// 模拟旧 seed 存量库：业务库 chunker 段停留在 500/50（无父子）
	kb, _ := d.KB.Get(SystemBusinessKBID)
	kb.ConfigJSON = `{"chunker":{"type":"auto","chunk_size":500,"chunk_overlap":50},"embedding":{},"enhance":{"enabled":false},"image_caption":{"enabled":false}}`
	_, err := d.KB.Update(kb)
	require.NoError(t, err)

	require.NoError(t, d.UpsertSystemKBs(t.Context()))
	kb2, _ := d.KB.Get(SystemBusinessKBID)
	c := ParseKBConfig(kb2.ConfigJSON)
	require.Equal(t, 512, c.Chunker.ChunkSize)
	require.Equal(t, 80, c.Chunker.ChunkOverlap)
	require.True(t, c.Chunker.EnableParentChild)
	require.Equal(t, 4096, c.Chunker.ParentChunkSize)
}

// TestUpsertSystemKBs_指纹不一致触发重建 embedding 指纹变化 → 触发全量重解析路径
func TestUpsertSystemKBs_指纹不一致触发重建(t *testing.T) {
	d := newTestDomain(t)
	require.NoError(t, d.UpsertSystemKBs(t.Context()))

	// 模拟部署期 embedding 配置变更：篡改库内 config_json 的 embedding 段
	kb, _ := d.KB.Get(SystemHistoryKBID)
	kb.ConfigJSON = `{"embedding":{"api_key":"old","base_url":"http://old-embed:9999","model_name":"old-model"},"retrieval":{"index_type":"hybrid","use_graph":true},"chunker":{"type":"text","chunk_size":4000,"chunk_overlap":0},"enhance":{"enabled":false}}`
	_, err := d.KB.Update(kb)
	require.NoError(t, err)

	// UpsertSystemKBs 检测指纹不一致 → 改写 config_json 为系统默认并 RefreshConfig
	require.NoError(t, d.UpsertSystemKBs(t.Context()))
	kb2, _ := d.KB.Get(SystemHistoryKBID)
	c := ParseKBConfig(kb2.ConfigJSON)
	// 空库场景下 embedding 段回落全局（测试环境全局段为空 → 空串即回写完成）
	ge := config.GetGlobalEmbed()
	require.Equal(t, ge.Model, c.Embedding.ModelName)
	require.Equal(t, ge.BaseURL, c.Embedding.BaseURL)
}

// TestEmbedFingerprint 指纹对 model+base_url 敏感、对 api_key 不敏感
// （换 key 不重建——向量语义空间只由模型与维度决定）
func TestEmbedFingerprint(t *testing.T) {
	a := common.RerankEndpoint{BaseURL: "http://e:1", Model: "bge-m3", APIKey: "k1"}
	b := common.RerankEndpoint{BaseURL: "http://e:1", Model: "bge-m3", APIKey: "k2"}
	c := common.RerankEndpoint{BaseURL: "http://e:2", Model: "bge-m3", APIKey: "k1"}
	require.Equal(t, embedFingerprint(a.Model, a.BaseURL), embedFingerprint(b.Model, b.BaseURL))
	require.NotEqual(t, embedFingerprint(a.Model, a.BaseURL), embedFingerprint(c.Model, c.BaseURL))
}
