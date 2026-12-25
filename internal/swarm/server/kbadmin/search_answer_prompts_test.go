package kbadmin

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// TestNormalizeSearchAnswer 确定性归一化：①裸文本参考资料节（2026-12-26
// 用户实测样本）→ `### 参考资料` + `- [n]` 列表；②已合规答案原样返回；
// ③无参考资料节不虚构
func TestNormalizeSearchAnswer(t *testing.T) {
	// 用户实测样本：裸标题 + `[1] 标题` 条目 + \r\n
	got := NormalizeSearchAnswer("需求使用人员\r\n根据提供的《需求定义模板》文档，该需求的使用人员为：\r\n运维人员、民警等\r\n参考资料\r\n[1] 需求定义模板.md")
	want := "需求使用人员\n根据提供的《需求定义模板》文档，该需求的使用人员为：\n运维人员、民警等\n### 参考资料\n- [1] 需求定义模板.md"
	require.Equal(t, want, got)

	// 变体：带 # 标题 + 编号条目 + 尾部空白
	got = NormalizeSearchAnswer("## 根因\nxxx\n\n## 参考资料\n1. 手册A\n2、手册B\n  ")
	want = "## 根因\nxxx\n\n### 参考资料\n- [1] 手册A\n- [2] 手册B"
	require.Equal(t, want, got)

	// 已合规：原样返回（含前导 "- " 的合规行不二次改写）
	compliant := "答案\n### 参考资料\n- [1] 手册A"
	require.Equal(t, compliant, NormalizeSearchAnswer(compliant))

	// 无参考资料节：仅 \r\n 归一 + trim，不虚构结构
	plain := NormalizeSearchAnswer("  正文第一行\n正文第二行\n\n")
	require.Equal(t, "正文第一行\n正文第二行", plain)
}

// TestPrepareAnswerMessagesWithModelContext 终态装配对齐 WK references.go:16-110：
// ①system 含 ProtocolPrompt（source handling 协议）；②user 为 ModelToolResult
// JSON（display_type=search_results，行含 knowledge_title/content）；③chunk_id
// 编码为 chunk://N 句柄；④无占位符残留；⑤旧 [ref-N] 锚点已删（规则 8）
func TestPrepareAnswerMessagesWithModelContext(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 30, 0, 0, time.Local)
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", ChunkID: "ck-1", FileName: "esa9100.pdf", Text: "正文一"},
	}
	system, user, reg, err := PrepareAnswerMessagesWithModelContext(hits, "kb1", "ESA9100 有哪些要求", now)
	require.NoError(t, err)
	require.NotNil(t, reg)
	require.NotContains(t, system, "{{")
	require.NotContains(t, user, "{{")
	// ProtocolPrompt 注入（source handling 协议 + <ref/> 引用语法）
	require.Contains(t, system, "chunk://")
	require.Contains(t, system, `<ref id="`)
	// 格式强制段（2026-12-20 批 D-KB-T-8：LightRAG 路线——MUST Markdown +
	// 固定参考资料节；拼接顺序 base → format → protocol）
	require.Contains(t, system, "MUST use Markdown formatting")
	require.Contains(t, system, "### 参考资料")
	require.Contains(t, system, "- [n] 文档标题")
	// 终态 = ModelToolResult 渲染（采样：WK sources.ModelOutput 对
	// search_results 行的忠实形态为 <retrieval type="knowledge" mode="semantic">
	// XML 树，document/chunk 节点带句柄；中间态 <context id>/<documents> 被整体替换）
	require.Contains(t, user, `<retrieval type="knowledge" mode="semantic">`)
	require.Contains(t, user, `title="ESA9100手册"`)
	require.Contains(t, user, `<chunk id="chunk://1" index="0" view="full" type="text">`)
	require.Contains(t, user, `<content>正文一</content>`)
	require.Contains(t, user, `kb="kb://1"`)
	require.NotContains(t, user, "<context id=")
	require.NotContains(t, user, "[ref-")
	// 时间与查询渲染
	require.Contains(t, user, "2026-12-30 10:30:00")
	require.Contains(t, user, "ESA9100 有哪些要求")
}

// TestBuildDocumentHeader 对齐 WeKnora into_chat_message.go:292-345：
// DocID 去重 / Title 空回退 FileName / 双空跳过 / html 转义 / 空集返回空串
func TestBuildDocumentHeader(t *testing.T) {
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", Summary: "设备规程", Text: "a"},
		{DocID: "d1", Text: "b"},                           // 同文档第二命中 → 去重
		{DocID: "d2", FileName: "fallback.pdf", Text: "c"}, // Title 空 → FileName
		{DocID: "", Text: "d"},                             // 无 DocID → 跳过
		{DocID: "d3", Text: "e"},                           // Title/FileName 双空 → 跳过
	}
	got := buildDocumentHeader(hits)
	want := "<documents>\n" +
		"<document>\n" +
		"<title>ESA9100手册</title>\n" +
		"<description>设备规程</description>\n" +
		"</document>\n" +
		"<document>\n" +
		"<title>fallback.pdf</title>\n" +
		"</document>\n" +
		"</documents>"
	require.Equal(t, want, got)
	require.Empty(t, buildDocumentHeader(nil))
	// html 转义（对齐 WK html.EscapeString）
	esc := buildDocumentHeader([]SearchHit{{DocID: "d", DocTitle: "a<b&c"}})
	require.Contains(t, esc, "a&lt;b&amp;c")
}

// TestBuildSearchAnswerContext_contextID 装配顺序对齐 into_chat_message.go:159-186
// else 分支：docHeader 前置 + <context id="N"> 逐条 "\n" 分隔；序号与
// SearchAnswerRef.Ref 共用 i+1（前端 ref 徽标跳转映射不变）
func TestBuildSearchAnswerContext(t *testing.T) {
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", Text: "正文一"},
		{DocID: "d1", Text: "正文二"},
	}
	got := BuildSearchAnswerContext(hits)
	want := "<documents>\n<document>\n<title>ESA9100手册</title>\n</document>\n</documents>\n" +
		"<context id=\"1\">正文一</context>\n" +
		"<context id=\"2\">正文二</context>"
	require.Equal(t, want, got)
	// 旧 [ref-N] 拼法已删除（规则 8 锚点）
	require.NotContains(t, got, "[ref-")
	// 无 DocID 命中：无 documents 头，纯 <context id> 序列
	plain := BuildSearchAnswerContext([]SearchHit{{Text: "甲"}, {Text: "乙"}})
	require.Equal(t, "<context id=\"1\">甲</context>\n<context id=\"2\">乙</context>", plain)
}

// TestEffectiveRerankOverride 开关与覆盖段合成优先级
func TestEffectiveRerankOverride(t *testing.T) {
	full := &RerankConfig{APIKey: "k", BaseURL: "u", Model: "m"}
	f := false
	tr := true
	// false 显式关闭优先于三键覆盖
	got := effectiveRerankOverride(SearchTestRequest{Rerank: full, RerankEnabled: &f})
	require.Equal(t, RerankConfig{}, *got)
	// true 时走既有覆盖
	got = effectiveRerankOverride(SearchTestRequest{Rerank: full, RerankEnabled: &tr})
	require.Equal(t, *full, *got)
	// 均未传 = nil 回落
	require.Nil(t, effectiveRerankOverride(SearchTestRequest{}))
}

// TestSearchTest_答案渲染 with_answer=true → answer/answer_refs 对齐（MockLLM 经 enhanceLLMHook）
func TestSearchTest_答案渲染(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) { return "根据资料回答", nil }), "fallback"
	}
	defer func() { enhanceLLMHook = old }()

	hits, answer, refs, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	require.Equal(t, "根据资料回答", answer)
	require.Len(t, refs, len(hits))
	require.Equal(t, 1, refs[0].Ref)
	require.Equal(t, "sc1", refs[0].ChunkID)
}

// TestSearchTest_答案渲染_零结果不调LLM 0 命中 → answer 为空、不报错
func TestSearchTest_答案渲染_零结果不调LLM(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", false)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) { return "不该被调", nil }), "fallback"
	}
	defer func() { enhanceLLMHook = old }()

	hits, answer, refs, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.NoError(t, err)
	require.Empty(t, hits)
	require.Empty(t, answer)
	require.Empty(t, refs)
}

// TestSearchTest_答案渲染_LLM未装配 无默认模型 → 显式报错不静默
func TestSearchTest_答案渲染_LLM未装配(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "none" }
	defer func() { enhanceLLMHook = old }()

	_, _, _, err := collectStreamAnswer(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3, WithAnswer: true})
	require.ErrorContains(t, err, "LLM 未装配")
}

// collectStreamAnswer 答案流式测试助手：StreamTest 收集 hits 事件 + answer_delta
// 拼接 + done 携带的 refs（原同步 generateAnswer 断言口径等价迁移）
func collectStreamAnswer(t *testing.T, svc *SearchService, req SearchTestRequest) ([]SearchHit, string, []SearchAnswerRef, error) {
	t.Helper()
	var hits []SearchHit
	var answer string
	var refs []SearchAnswerRef
	err := svc.StreamTest(context.Background(), req, "test-sid", func(ev SearchEvent) {
		switch ev.Phase {
		case "hits":
			hits = ev.Hits
		case "answer_delta":
			answer += ev.Delta
		case "done":
			refs = ev.Refs
		}
	})
	return hits, answer, refs, err
}
