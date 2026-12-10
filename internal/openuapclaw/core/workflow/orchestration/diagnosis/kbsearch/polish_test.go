package kbsearch

// polish_test.go 整体渲染与固定格式单测（2026-12-18 用户定稿二改：kbsearch 结论
// 由 LLM 整体一次渲染为 "##问题根因/##排查方案" 固定格式（history 一次一个案例
// /business 全命中）；渲染两败确定性降级，任何情况下不回落原文全文）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// renderOK 合法渲染输出样例
const renderOK = "##问题根因\n- 根据历史问题《收不到消息(T-1001)》来看，可能是证书过期\n##排查方案\n- 1. 检查证书有效期\n- 2. 更换证书"

// ──────────────────────────── 整体渲染 ────────────────────────────

// TestRender_整体渲染与缓存 LLM 返回固定格式 → 透传 + 缓存写入；二次调用缓存
// 命中（invoke 计数零增长）
func TestRender_整体渲染与缓存(t *testing.T) {
	calls := 0
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		calls++
		assert.Contains(t, prompt, "工单排查助手")
		assert.Contains(t, prompt, "来源标签：历史问题《收不到消息(T-1001)》")
		return renderOK, nil
	}, newMemPolishCache())
	res := []common.RetrievalResult{{
		DocID: "d1", Text: "案例文本",
		Metadata: map[string]any{"title": "收不到消息", "problem_id": "T-1001"},
	}}
	out, ok := rt.Render(context.Background(), res, "推送收不到", true, "")
	require.True(t, ok)
	assert.Equal(t, renderOK, out)
	n := calls
	out2, ok2 := rt.Render(context.Background(), res, "推送收不到", true, "")
	require.True(t, ok2)
	assert.Equal(t, out, out2)
	assert.Equal(t, n, calls, "二次应走缓存")
}

// TestRender_History一次一个案例 history 喂两条命中 → 提示词只含 Top1 案例块；
// business 喂全部命中
func TestRender_History一次一个案例(t *testing.T) {
	var historyPrompt, bizPrompt string
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "来源标签：历史问题") {
			historyPrompt = prompt
		} else {
			bizPrompt = prompt
		}
		return renderOK, nil
	}, nil)
	res := []common.RetrievalResult{
		{DocID: "d1", Text: "案例一", Metadata: map[string]any{"title": "收不到消息", "problem_id": "T-1001"}},
		{DocID: "d2", Text: "案例二", Metadata: map[string]any{"title": "推送失败", "problem_id": "T-1002"}},
	}
	_, ok := rt.Render(context.Background(), res, "q", true, "")
	require.True(t, ok)
	assert.Contains(t, historyPrompt, "【案例1】")
	assert.NotContains(t, historyPrompt, "【案例2】", "history 一次渲染一个案例")

	bizRes := []common.RetrievalResult{
		{DocID: "d1", Text: "案例一", Metadata: map[string]any{"doc_name": "运维手册"}},
		{DocID: "d2", Text: "案例二", Metadata: map[string]any{"doc_name": "部署指南"}},
	}
	_, ok = rt.Render(context.Background(), bizRes, "q", false, "")
	require.True(t, ok)
	assert.Contains(t, bizPrompt, "【案例1】")
	assert.Contains(t, bizPrompt, "【案例2】", "business 渲染全部命中")
	assert.Contains(t, bizPrompt, "业务文档《运维手册》")
}

// TestRender_根因参考注入 history 结构化根因作为提示注入（呈现与分类同源）
func TestRender_根因参考注入(t *testing.T) {
	var seen string
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		seen = prompt
		return renderOK, nil
	}, nil)
	res := []common.RetrievalResult{{DocID: "d1", Text: "x", Metadata: map[string]any{"title": "t", "problem_id": "P1"}}}
	_, ok := rt.Render(context.Background(), res, "q", true, "TLS 证书过期")
	require.True(t, ok)
	assert.Contains(t, seen, "根因参考（优先采用，不得改写为其他结论）：TLS 证书过期")
}

// TestRender_格式校验失败重试 首次缺分节 → 重试；二次合法 → 成功；恒不合法
// → 两败 ok=false（走确定性拼装兜底）
func TestRender_格式校验失败重试(t *testing.T) {
	calls := 0
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		calls++
		if calls == 1 {
			return "随意一段没有分节的文本", nil
		}
		return renderOK, nil
	}, nil)
	res := []common.RetrievalResult{{DocID: "d1", Text: "x", Metadata: map[string]any{"doc_name": "m"}}}
	out, ok := rt.Render(context.Background(), res, "q", false, "")
	require.True(t, ok)
	assert.Equal(t, renderOK, out)
	require.Equal(t, 2, calls)

	rt2 := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "依旧没有分节", nil
	}, nil)
	_, ok = rt2.Render(context.Background(), res, "q", false, "")
	assert.False(t, ok, "两败应降级")
}

// TestRender_LLM不可用 invoke 报错两败 → ok=false
func TestRender_LLM不可用(t *testing.T) {
	rt := NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "", errors.New("llm down")
	}, nil)
	res := []common.RetrievalResult{{DocID: "d1", Text: "x"}}
	_, ok := rt.Render(context.Background(), res, "q", true, "")
	assert.False(t, ok)
}

// TestRender_NilRuntime nil 运行时 → ok=false（buildProposal 走确定性路径）
func TestRender_NilRuntime(t *testing.T) {
	var rt *PolishRuntime
	_, ok := rt.Render(context.Background(),
		[]common.RetrievalResult{{DocID: "d1", Text: "x"}}, "q", true, "")
	assert.False(t, ok)
}

// ──────────────────────────── 确定性兜底素材 ────────────────────────────

// TestFallbackRootCause_摘要优先 metadata root_cause_brief 优先于首句
func TestFallbackRootCause_摘要优先(t *testing.T) {
	r := common.RetrievalResult{Text: "根因是证书过期。其余内容",
		Metadata: map[string]any{"root_cause_brief": "证书过期"}}
	assert.Equal(t, "证书过期", fallbackRootCause(r))

	r2 := common.RetrievalResult{Text: "根因是证书过期。第二步"}
	assert.Equal(t, "疑似根因是证书过期", fallbackRootCause(r2))

	assert.Equal(t, "疑似案例要点未覆盖", fallbackRootCause(common.RetrievalResult{}))
}

// TestFallbackSteps_分句要点 分句取前 3 条；空文本给查看原文指引
func TestFallbackSteps_分句要点(t *testing.T) {
	steps := fallbackSteps("第一步查日志。第二步查配置；第三步重启！第四步复核")
	assert.Len(t, steps, 3)
	assert.Equal(t, "第一步查日志", steps[0])
	assert.Contains(t, fallbackSteps("")[0], "查看案例原文")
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

// ──────────────────────────── 固定格式兜底组装 ────────────────────────────

// TestAssembleProposal 固定格式兜底：结构化根因优先 + 来源内嵌 + 连续编号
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
	// 结构化根因只覆盖首行（后续行用兜底概括——第二行已断言"配置错误"）
	assert.Equal(t, strings.Index(out, "##排查方案"), strings.LastIndex(out, "##排查方案"), "排查方案节唯一")
}

// TestAssembleProposal_空结构化根因 无候选聚合时回落案例概括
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
