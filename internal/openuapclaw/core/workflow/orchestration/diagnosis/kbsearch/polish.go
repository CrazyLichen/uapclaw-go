package kbsearch

// polish.go 命中文档问答润色（31.5y）：多条命中逐条按"用户问题+案例文本"润色
// 为界面 QA 同风格作答（提示词外置 prompts/polish_zh.md，workspace 覆盖目录
// 同名替换）；合并编号与引用由代码层生成映射（不存在集合外引用）。单案例润色
// 结果按 `doc_id + sha256(question+案例文本)` 缓存（重放幂等——同问题同案例不
// 重复 LLM）。LLM 不可用/降级失败 → 回落原文整段文本（既有确定性路径零行为
// 变更）。Solution 字段承载，不新增结论字段。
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

// polishTemplate 外置润色提示词模板名（prompts 包 workspace 覆盖优先加载，
// embed 兜底；{question} 问题槽调用期拼接，界面 QA 渲染同形态）。
const polishTemplate = "polish_zh.md"

// questionSlot 模板问题槽占位符
const questionSlot = "{question}"

// ──────────────────────────── 结构体 ────────────────────────────

// CasePolishCache 润色缓存（doc_id+hash 键；实现=kbadmin 案例台账 metadata_json
// 自由键——31.5x enrich 自由键通道自动回灌检索面）
type CasePolishCache interface {
	// GetPolish 缓存读取（hash 匹配才返回——文本变更自动失效）
	GetPolish(ctx context.Context, docID, hash string) (string, bool)
	// PutPolish 缓存写入（失败降级不阻断——缓存是优化不是闸门）
	PutPolish(ctx context.Context, docID, hash, text string) error
}

// PolishRuntime 润色运行时（invoke 缝形态与 ExtractRuntime 同款；nil invoke =
// 不可用 → buildProposal 走既有确定性路径）
type PolishRuntime struct {
	// invoke LLM 调用缝（单案例粒度）
	invoke func(ctx context.Context, prompt string) (string, error)
	// cache 润色缓存（nil = 不缓存——每次重算）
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

// Merge 多案例合并润色（31.5y 润色主入口）：逐案例按"用户问题+案例文本"润色
// （缓存优先）→ 编号合并（[n] 头部由代码层生成，优先文档名 metadata，降级
// doc_id——集合外引用不可能出现）。任一案例润色失败降级用原文；整体失败/输入
// 空 → ok=false（调用方回落确定性 proposal）。
func (p *PolishRuntime) Merge(ctx context.Context, res []common.RetrievalResult, query string) (string, bool) {
	if p == nil || p.invoke == nil || len(res) == 0 {
		return "", false
	}
	type item struct {
		docID  string
		text   string
		header string
	}
	items := make([]item, 0, len(res))
	seen := map[string]bool{}
	for _, r := range res {
		docID := r.DocID
		if docID == "" {
			docID, _ = r.Metadata["doc_id"].(string)
		}
		if docID == "" || seen[docID] {
			continue // 无主键/重复案例跳过（编号必须稳定映射 doc_id）
		}
		seen[docID] = true
		// header 优先文档名 metadata（工单系统展示具体文档而非内部 id），
		// title 次之；docID 截断仅作最后兜底（[:8] 无守卫会对短 docID panic
		// ——J3 集成种子 doc-m1 实证，2026-12-06 修）
		header, _ := r.Metadata["doc_name"].(string)
		if header == "" {
			header, _ = r.Metadata["title"].(string)
		}
		if header == "" {
			header = docID
			if len(docID) > 8 {
				header = docID[:8]
			}
		}
		items = append(items, item{docID: docID, text: r.Text, header: header})
	}
	if len(items) == 0 {
		return "", false
	}

	var b strings.Builder
	ok := 0
	for i, it := range items {
		seg, cached := p.polishOne(ctx, it.docID, it.text, query)
		if seg == "" {
			seg = strings.TrimSpace(it.text) // 润色失败降级原文（截断由调用方语义承载）
		} else {
			ok++
		}
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d. [%s] %s", i+1, it.header, seg)
		_ = cached
	}
	_ = ok
	logger.Info(logComponentPolish).
		Int("cases", len(items)).
		Int("polished", ok).
		Msg("polish merged")
	return b.String(), true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// polishOne 单案例润色（缓存优先；hash=用户问题+案例文本 sha256——润色输出
// 依赖问题，query 变更自动失效）
func (p *PolishRuntime) polishOne(ctx context.Context, docID, text, query string) (seg string, cached bool) {
	hash := polishHash(query + "\x00" + text)
	if p.cache != nil {
		if v, hit := p.cache.GetPolish(ctx, docID, hash); hit && v != "" {
			return v, true
		}
	}
	out, err := p.invoke(ctx, renderPolishPrompt(query)+text)
	if err != nil {
		logger.Warn(logComponentPolish).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "PolishOne").
			Str("doc_id", docID).
			Msg("polish invoke failed, fallback raw text")
		return "", false
	}
	seg = strings.TrimSpace(out)
	if seg == "" {
		return "", false
	}
	if p.cache != nil {
		if perr := p.cache.PutPolish(ctx, docID, hash, seg); perr != nil {
			logger.Warn(logComponentPolish).Err(perr).
				Str("doc_id", docID).
				Msg("polish cache put failed, skip")
		}
	}
	return seg, false
}

// renderPolishPrompt 润色提示词渲染（每次调用 Load——workspace 覆盖文件修改
// 无需重启即生效，验证友好；读失败回落 embed 由 loader 承担）。
// {question} 问题槽 + 尾部拼接案例文本（模板以"知识库文档："锚结尾）。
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
const builtinPolishPrompt = `你是工单智能问答助手。请根据下面的知识库文档内容，准确回答用户的问题。

要求：
1. 只依据文档内容作答：文档中没有的信息不得编造；文档未覆盖的点明确说明"文档未提及"。
2. 回答结构固定三段，用分号连接不换行：结论 → 依据（用"文档指出/文档写明"引出原文关键句）→ 补充说明（文档没有就省略）。
3. 语言简明，总长不超过 200 字；不输出编号、引用标记、前后缀说明或客套语。
4. 若文档内容与问题无关，直接输出"知识库中未找到与该问题相关的信息"。

用户问题：{question}

知识库文档：
`

// polishHash 内容指纹（sha256 前 16 字节 hex——与 embedFingerprint 同款形态）
func polishHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:16])
}
