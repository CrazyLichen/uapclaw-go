package kbsearch

// polish_test.go 结构化润色与固定格式组装单测（2026-12-18 用户定稿：kbsearch
// 结论统一 "##问题根因/##排查方案" 格式；润色 LLM 输出 JSON，两败确定性降级，
// 任何情况下不回落原文全文）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 结构化润色 ────────────────────────────

// TestParsePolished JSON 解析（裸 JSON / 围栏包裹 / 前后杂文 / 全空无效）
func TestParsePolished(t *testing.T) {
	p := parsePolished(`{"root_cause": "证书过期", "steps": ["检查证书有效期", "更换证书"]}`)
	require.NotNil(t, p)
	assert.Equal(t, "证书过期", p.RootCause)
	assert.Len(t, p.Steps, 2)

	// ```json 围栏
	p = parsePolished("```json\n{\"root_cause\": \"疑似限流\", \"steps\": [\"查网关日志\"]}\n```")
	require.NotNil(t, p)
	assert.Equal(t, "疑似限流", p.RootCause)

	// 前后杂文
	p = parsePolished("好的，以下是结果：\n{\"root_cause\": \"x\", \"steps\": [\"y\"]}\n完毕")
	require.NotNil(t, p)

	// 全空无效
	assert.Nil(t, parsePolished(`{"root_cause": "", "steps": []}`))
	assert.Nil(t, parsePolished("不是 JSON"))
	assert.Nil(t, parsePolished(""))
}

// TestMerge_结构化润色与缓存 LLM 返回 JSON → 结构化结果 + 缓存写入；
// 二次调用缓存命中（invoke 计数不再增长）
func TestMerge_结构化润色与缓存(t *testing.T) {
	calls := 0
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		calls++
		return `{"root_cause": "证书过期", "steps": ["检查证书", "更换证书"]}`, nil
	}, newMemPolishCache())
	res := []common.RetrievalResult{{
		DocID: "d1", Text: "案例文本",
		Metadata: map[string]any{"title": "收不到消息", "problem_id": "T-1001"},
	}}
	cases, ok := rt.Merge(context.Background(), res, "推送收不到", true)
	require.True(t, ok)
	require.Len(t, cases, 1)
	assert.Equal(t, "历史问题《收不到消息(T-1001)》", cases[0].SourceLabel)
	assert.Equal(t, "证书过期", cases[0].RootCause)
	assert.Equal(t, []string{"检查证书", "更换证书"}, cases[0].Steps)
	n := calls
	_, ok = rt.Merge(context.Background(), res, "推送收不到", true)
	require.True(t, ok)
	assert.Equal(t, n, calls, "二次应走缓存")
}

// TestMerge_两败确定性降级 LLM 恒失败 → 分句要点兜底，不回落原文全文
func TestMerge_两败确定性降级(t *testing.T) {
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "", errors.New("llm down")
	}, nil)
	res := []common.RetrievalResult{{
		DocID: "d1",
		Text:  "根因是证书过期。第一步检查有效期；第二步更换证书！第三步重启网关",
		Metadata: map[string]any{"root_cause_brief": "证书过期"},
	}}
	cases, ok := rt.Merge(context.Background(), res, "q", false)
	require.True(t, ok)
	require.Len(t, cases, 1)
	assert.Equal(t, "证书过期", cases[0].RootCause)
	require.NotEmpty(t, cases[0].Steps)
	for _, s := range cases[0].Steps {
		assert.NotContains(t, s, "\n")
	}
	// 降级步骤为分句要点而非整段原文
	assert.LessOrEqual(t, len(cases[0].Steps), 3)
}

// TestMerge_NilRuntime nil 运行时 → ok=false（buildProposal 走确定性路径）
func TestMerge_NilRuntime(t *testing.T) {
	var rt *PolishRuntime
	_, ok := rt.Merge(context.Background(),
		[]common.RetrievalResult{{DocID: "d1", Text: "x"}}, "q", true)
	assert.False(t, ok)
}

// ──────────────────────────── 来源标签 ────────────────────────────

// TestSourceLabel history/business 两形态 + 缺键降级
func TestSourceLabel(t *testing.T) {
	h := common.RetrievalResult{DocID: "abcdefghij", Metadata: map[string]any{
		"title": "收不到消息", "ticket_no": "T-1001"}}
	assert.Equal(t, "历史问题《收不到消息(T-1001)》", sourceLabel(h, "abcdefghij", true))

	// 无 ticket_no 降级 doc_id 前 8 位
	h2 := common.RetrievalResult{DocID: "abcdefghij", Metadata: map[string]any{"title": "推送失败"}}
	assert.Equal(t, "历史问题《推送失败(abcdefgh)》", sourceLabel(h2, "abcdefghij", true))

	b := common.RetrievalResult{DocID: "d2", Metadata: map[string]any{"doc_name": "运维手册"}}
	assert.Equal(t, "业务文档《运维手册》", sourceLabel(b, "d2", false))

	// 全缺 → doc_id 兜底
	assert.Equal(t, "业务文档《d3》", sourceLabel(common.RetrievalResult{DocID: "d3"}, "d3", false))
}

// ──────────────────────────── 固定格式组装 ────────────────────────────

// TestAssembleProposal 固定格式：结构化根因优先 + 来源内嵌 + 连续编号
func TestAssembleProposal(t *testing.T) {
	cases := []PolishedCase{
		{SourceLabel: "历史问题《收不到消息(T-1001)》", RootCause: "润色概括", Steps: []string{"查日志"}},
		{SourceLabel: "历史问题《推送失败(T-1002)》", RootCause: "配置错误", Steps: []string{"查配置", "重连"}},
	}
	out := assembleProposal(cases, "TLS 证书过期")
	assert.Contains(t, out, "##问题根因")
	assert.Contains(t, out, "- 根据历史问题《收不到消息(T-1001)》来看，可能是TLS 证书过期")
	assert.Contains(t, out, "- 根据历史问题《推送失败(T-1002)》来看，可能是配置错误")
	assert.Contains(t, out, "##排查方案")
	assert.Contains(t, out, "- 1. 查日志")
	assert.Contains(t, out, "- 2. 查配置")
	assert.Contains(t, out, "- 3. 重连")
	// 结构化根因只覆盖首行（后续行用润色概括——第二行已断言"配置错误"）
	assert.Equal(t, strings.Index(out, "##排查方案"), strings.LastIndex(out, "##排查方案"), "排查方案节唯一")
}

// TestAssembleProposal_空结构化根因 history 无候选聚合时回落润色概括
func TestAssembleProposal_空结构化根因(t *testing.T) {
	out := assembleProposal([]PolishedCase{
		{SourceLabel: "业务文档《运维手册》", RootCause: "疑似参数配置不当", Steps: []string{"核对参数"}},
	}, "")
	assert.Contains(t, out, "- 根据业务文档《运维手册》来看，可能是疑似参数配置不当")
}

// TestAssembleProposal_空案例 空集 → 空串
func TestAssembleProposal_空案例(t *testing.T) {
	assert.Empty(t, assembleProposal(nil, "rc"))
}

// ──────────────────────────── 测试基建 ────────────────────────────

// memPolishCache 进程内缓存替身（仅键值存取——测试边界替身）
type memPolishCache struct{ m map[string]string }

func newMemPolishCache() *memPolishCache { return &memPolishCache{m: map[string]string{}} }

func (c *memPolishCache) GetPolish(ctx context.Context, docID, hash string) (string, bool) {
	v, ok := c.m[docID+"\x00"+hash]
	return v, ok
}

func (c *memPolishCache) PutPolish(ctx context.Context, docID, hash, text string) error {
	c.m[docID+"\x00"+hash] = text
	return nil
}
