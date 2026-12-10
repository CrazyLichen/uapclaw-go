package kbsearch

// polish.go 知识库结论整体渲染（31.5y → 2026-12-18 用户定稿二改）：kbsearch
// 结论不再由代码拼装，history/business 统一由 LLM **整体一次渲染**为固定格式
// （##问题根因/##排查方案，来源标签由代码注入提示词、LLM 原样引用）。
// history 一次渲染一个案例（Top1 直答语义，2026-12-16 定稿）；business 一次
// 渲染全部命中。渲染结果按 `top_doc_id + sha256(query+标签+案例文本+根因参考)`
// 缓存。LLM 两败（重试一次）→ 确定性拼装兜底（buildProposal 侧 polishCases +
// assembleProposal），任何情况下不回落检索原文全文。
// 对应 Python 代码：无（诊断沉淀输出侧新增能力，上游无对应物）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
)

const logComponentPolish = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// polishTemplate 外置渲染提示词模板名（prompts 包 workspace 覆盖优先加载，
// embed 兜底；{question} 问题槽调用期注入实际查询）。
const polishTemplate = "polish_zh.md"

// questionSlot 模板问题槽占位符
const questionSlot = "{question}"

// ──────────────────────────── 结构体 ────────────────────────────

// renderItem 渲染输入单案例（标签+文本）
type renderItem struct {
	docID string
	label string
	text  string
}

// PolishedCase 单案例确定性降级素材（LLM 渲染失败时 assembleProposal 的原料）。
type PolishedCase struct {
	// SourceLabel 来源标签（history: 历史问题《标题(问题ID)》/ business: 业务文档《文档名》）
	SourceLabel string
	// RootCause 根因概括（metadata brief/要点句承载）
	RootCause string
	// Steps 排查动作列表（≤3 条）
	Steps []string
}

// CasePolishCache 渲染缓存（doc_id+hash 键；实现=kbadmin 案例台账 metadata_json
// 自由键——31.5x enrich 自由键通道自动回灌检索面）
type CasePolishCache interface {
	// GetPolish 缓存读取（hash 匹配才返回——文本变更自动失效）
	GetPolish(ctx context.Context, docID, hash string) (string, bool)
	// PutPolish 缓存写入（失败降级不阻断——缓存是优化不是闸门）
	PutPolish(ctx context.Context, docID, hash, text string) error
}

// PolishRuntime 结论渲染运行时（invoke 缝形态与 ExtractRuntime 同款；nil invoke
// = 不可用 → buildProposal 走确定性拼装路径）
type PolishRuntime struct {
	// invoke LLM 调用缝（整体渲染粒度）
	invoke func(ctx context.Context, prompt string) (string, error)
	// cache 渲染缓存（nil = 不缓存——每次重算）
	cache CasePolishCache
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewPolishRuntime 装配构造（guidance/extract 同款 Invoke 形态）。
func NewPolishRuntime(model *llm.Model, cache CasePolishCache) *PolishRuntime {
	if model == nil {
		logger.Warn(logComponentPolish).Msg("polish runtime disabled: model not available")
		return &PolishRuntime{cache: cache}
	}
	return &PolishRuntime{cache: cache, invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg))
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("polish invoke: nil response")
		}
		return resp.Content.Text(), nil
	}}
}

// NewPolishRuntimeWithInvoke 注入缝构造（测试/装配）。
func NewPolishRuntimeWithInvoke(fn func(ctx context.Context, prompt string) (string, error),
	cache CasePolishCache) *PolishRuntime {
	return &PolishRuntime{invoke: fn, cache: cache}
}

// Render 整体渲染主入口（2026-12-18 用户定稿二改）：一次 LLM 调用把命中案例
// 渲染为最终固定格式全文。history 只喂 Top1 案例（一次一个案例）；business 喂
// 全部命中。缓存键 = top_doc_id + sha256(query+根因参考+标签+案例文本)。
// 格式校验（两分节标题+来源引导齐备）失败重试一次；两败返回 ok=false（调用方
// 确定性拼装兜底）。
func (p *PolishRuntime) Render(ctx context.Context, res []common.RetrievalResult,
	query string, history bool, structuredRC string) (string, bool) {
	if p == nil || len(res) == 0 {
		return "", false
	}
	// 案例集：history Top1 单案例；business 全命中（doc_id 去重保序）
	items := make([]renderItem, 0, len(res))
	seen := map[string]bool{}
	for _, r := range res {
		docID := r.DocID
		if docID == "" {
			docID, _ = r.Metadata["doc_id"].(string)
		}
		if docID == "" || seen[docID] {
			continue
		}
		seen[docID] = true
		items = append(items, renderItem{docID: docID, label: sourceLabel(r, docID, history), text: r.Text})
		if history {
			break // Top1 直答语义：history 一次渲染一个案例
		}
	}
	if len(items) == 0 {
		return "", false
	}

	topID := items[0].docID
	hash := polishHash(query + "\x00" + structuredRC + "\x00" + renderFingerprint(items))
	if p.cache != nil {
		if v, hit := p.cache.GetPolish(ctx, topID, hash); hit && validRender(v) {
			return v, true
		}
	}
	if p.invoke == nil {
		return "", false
	}

	prompt := renderPolishPrompt(query) + renderCaseBlocks(items, structuredRC)
	var out string
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := p.invoke(ctx, prompt)
		if err != nil {
			logger.Warn(logComponentPolish).Err(err).
				Str("event_type", "LLM_CALL_ERROR").
				Str("method", "PolishRender").
				Int("attempt", attempt).
				Str("top_doc", topID).
				Msg("polish render invoke failed")
			continue
		}
		if validRender(resp) {
			out = strings.TrimSpace(resp)
			break
		}
		logger.Warn(logComponentPolish).
			Int("attempt", attempt).
			Str("top_doc", topID).
			Msg("polish render output missing required sections, retry")
	}
	if out == "" {
		return "", false
	}
	if p.cache != nil {
		if perr := p.cache.PutPolish(ctx, topID, hash, out); perr != nil {
			logger.Warn(logComponentPolish).Err(perr).
				Str("doc_id", topID).
				Msg("polish cache put failed, skip")
		}
	}
	logger.Info(logComponentPolish).
		Str("top_doc", topID).
		Int("cases", len(items)).
		Msg("polish rendered (whole-proposal)")
	return out, true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// renderFingerprint 渲染指纹素材（标签+文本拼接——query/根因参考另行入键）
func renderFingerprint(items []renderItem) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString(it.label)
		b.WriteString("\x00")
		b.WriteString(it.text)
		b.WriteString("\x00")
	}
	return b.String()
}

// renderCaseBlocks 案例块拼接（每案例带"来源："标签行——LLM 渲染根因行时
// 原样引用；history 结构化根因作为参考提示注入）
func renderCaseBlocks(items []renderItem, structuredRC string) string {
	var b strings.Builder
	if structuredRC != "" {
		fmt.Fprintf(&b, "根因参考（优先采用，不得改写为其他结论）：%s\n\n", structuredRC)
	}
	for i, it := range items {
		fmt.Fprintf(&b, "【案例%d】\n来源标签：%s\n案例文本：\n%s\n\n", i+1, it.label, it.text)
	}
	return b.String()
}

// validRender 渲染结果格式校验（两分节标题齐备且根因行含"根据"来源引导）
func validRender(out string) bool {
	s := strings.TrimSpace(out)
	if s == "" {
		return false
	}
	return strings.Contains(s, "##问题根因") && strings.Contains(s, "##排查方案") &&
		strings.Contains(s, "根据")
}

// sourceLabel 来源标签组装（history: 历史问题《title(problem_id)》；
// business: 业务文档《doc_name》；键缺失逐级降级，最短兜底 doc_id 前 8 位）
func sourceLabel(r common.RetrievalResult, docID string, history bool) string {
	if history {
		title := metaStr(r.Metadata, "title")
		if title == "" {
			title = metaStr(r.Metadata, "doc_name")
		}
		if title == "" {
			title = metaStr(r.Metadata, "file_name")
		}
		ticket := metaStr(r.Metadata, "ticket_no")
		if ticket == "" {
			ticket = metaStr(r.Metadata, "problem_id")
		}
		shortID := docID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		switch {
		case title != "" && ticket != "":
			return fmt.Sprintf("历史问题《%s(%s)》", title, ticket)
		case title != "":
			return fmt.Sprintf("历史问题《%s(%s)》", title, shortID)
		default:
			return fmt.Sprintf("历史问题《%s》", shortID)
		}
	}
	name := metaStr(r.Metadata, "doc_name")
	if name == "" {
		name = metaStr(r.Metadata, "file_name")
	}
	if name == "" {
		name = metaStr(r.Metadata, "title")
	}
	if name == "" {
		name = docID
		if len(name) > 8 {
			name = name[:8]
		}
	}
	return fmt.Sprintf("业务文档《%s》", name)
}

// fallbackRootCause 确定性降级根因（metadata 根因摘要优先，缺省取案例首句加
// "疑似" 前缀——不断言）
func fallbackRootCause(r common.RetrievalResult) string {
	if brief := metaStr(r.Metadata, "root_cause_brief"); brief != "" {
		return brief
	}
	first := firstSentence(r.Text)
	if first == "" {
		return "疑似案例要点未覆盖"
	}
	return "疑似" + truncateRunes(first, 60)
}

// fallbackSteps 确定性降级步骤（案例文本分句取前 3 条要点——保证永远有可
// 执行条目，不回落原文全文）
func fallbackSteps(text string) []string {
	sents := splitSentences(text)
	if len(sents) == 0 {
		return []string{"查看案例原文《" + truncateRunes(text, 40) + "》定位排查要点"}
	}
	if len(sents) > 3 {
		sents = sents[:3]
	}
	return sents
}

// splitSentences 中英文句号/分号/问叹号/换行分句（去空，每条截断 120 字）
func splitSentences(text string) []string {
	var out []string
	for _, s := range strings.FieldsFunc(text, func(r rune) bool {
		return r == '。' || r == '；' || r == ';' || r == '.' || r == '!' || r == '?' ||
			r == '\n' || r == '！' || r == '？'
	}) {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		out = append(out, truncateRunes(s, 120))
	}
	return out
}

// firstSentence 文本首句（splitSentences 首条）
func firstSentence(text string) string {
	s := splitSentences(text)
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// truncateRunes 按字符截断（中文安全）
func truncateRunes(s string, n int) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= n {
		return string(rs)
	}
	return string(rs[:n]) + "…"
}

// renderPolishPrompt 渲染提示词装载（每次调用 Load——workspace 覆盖文件修改
// 无需重启即生效，验证友好；读失败回落 embed 由 loader 承担）。
// {question} 问题槽替换 + 尾部拼接案例块（renderCaseBlocks）。
func renderPolishPrompt(query string) string {
	tpl, err := diagprompts.Load(polishTemplate)
	if err != nil || strings.TrimSpace(tpl) == "" {
		logger.Warn(logComponentPolish).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "RenderPolishPrompt").
			Msg("polish template load failed, fallback builtin")
		tpl = builtinPolishPrompt
	}
	return strings.ReplaceAll(tpl, questionSlot, query)
}

// builtinPolishPrompt embed 加载失败的兜底提示词（与 polish_zh.md 逐字一致）
const builtinPolishPrompt = `你是工单排查助手。基于下面的知识库案例，结合用户问题渲染一版排查结论，供现场人员直接执行。

用户问题：{question}

只输出如下固定格式的 Markdown，不要输出任何其他内容（不要编号、引用标记、前后缀说明或客套语）：
##问题根因
- 根据{来源标签}来看，可能是<一句概括根因；根因不明确时以"疑似"开头，不要断言>
##排查方案
- 1. <可执行排查动作>
- 2. <可执行排查动作>

要求：
1. 根因行"根据……来看"中的来源标签必须原样使用输入给出的"来源标签："行冒号后的内容（如 历史问题《标题(问题ID)》），不得改写、遗漏、加"来源："等前缀或新增案例外引用。
2. 忠于案例原文：只使用案例中出现的事实，不得补充案例外的原因或步骤；案例中与用户问题无关的内容省略，案例未覆盖的点直接省略。
3. 排查动作必须具体可执行：指明检查对象与操作方式，不写"检查配置"这类空泛指令；最多 3 条，每条不超过 50 字。
4. 业务文档类案例（无故障语义）按文档中与用户问题最相关的内容概括，并以"疑似"开头。

历史案例：
`

// polishHash 内容指纹（sha256 前 16 字节 hex——与 embedFingerprint 同款形态）
func polishHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:16])
}
