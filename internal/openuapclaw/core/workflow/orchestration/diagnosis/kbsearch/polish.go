package kbsearch

// polish.go 历史案例结论润色（31.5y）：query 经 {question} 槽注入 + 多条案例
// 结构化润色（LLM 输出 JSON：root_cause + steps[]；2026-12-18 用户定稿——kbsearch
// 结论统一代码层组装为 "##问题根因/##排查方案" 固定格式，润色只负责内容提炼，
// 失败降级为确定性分句拼装，任何情况下不再回落检索原文全文）。
// 单案例润色结果按 `doc_id + sha256(question+案例文本)` 缓存（重放幂等）。
// Solution 字段承载组装后的全文，结构化根因字段仍由 kbsearch_node 候选聚合承担。
// 对应 Python 代码：无（诊断沉淀输出侧新增能力，上游无对应物）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
// embed 兜底；{question} 问题槽调用期注入实际查询——内置默认含槽位，
// 覆盖版提示词同样可用该槽）。
const polishTemplate = "polish_zh.md"

// questionSlot 模板问题槽占位符
const questionSlot = "{question}"

// ──────────────────────────── 结构体 ────────────────────────────

// PolishedCase 单案例结构化润色结果（buildProposal 组装固定格式的原料）。
type PolishedCase struct {
	// SourceLabel 来源标签（history: 历史问题《标题(问题ID)》/ business: 业务文档《文档名》）
	SourceLabel string
	// RootCause 根因概括（LLM 产出；确定性降级时由 metadata brief/要点句承载）
	RootCause string
	// Steps 排查动作列表（≤3 条）
	Steps []string
}

// polishedPayload LLM JSON 输出载体
type polishedPayload struct {
	RootCause string   `json:"root_cause"`
	Steps     []string `json:"steps"`
}

// CasePolishCache 润色缓存（doc_id+hash 键；实现=kbadmin 案例台账 metadata_json
// 自由键——31.5x enrich 自由键通道自动回灌检索面）
type CasePolishCache interface {
	// GetPolish 缓存读取（hash 匹配才返回——文本变更自动失效）
	GetPolish(ctx context.Context, docID, hash string) (string, bool)
	// PutPolish 缓存写入（失败降级不阻断——缓存是优化不是闸门）
	PutPolish(ctx context.Context, docID, hash, text string) error
}

// PolishRuntime 润色运行时（invoke 缝形态与 ExtractRuntime 同款；nil invoke =
// 不可用 → buildProposal 走确定性拼装路径）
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

// Merge 多案例结构化润色主入口：逐案例按"用户问题+案例文本"润色为 JSON
// （缓存优先，解析失败重试一次）→ 返回带来源标签的结构化结果。任一案例润色
// 两败 → 该案例确定性降级（分句要点，不回落原文全文）；输入空 → ok=false。
func (p *PolishRuntime) Merge(ctx context.Context, res []common.RetrievalResult,
	query string, history bool) ([]PolishedCase, bool) {
	if p == nil || len(res) == 0 {
		return nil, false
	}
	out := make([]PolishedCase, 0, len(res))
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
		pc := PolishedCase{SourceLabel: sourceLabel(r, docID, history)}
		if payload, cached := p.polishOne(ctx, docID, r.Text, query); payload != nil {
			pc.RootCause = strings.TrimSpace(payload.RootCause)
			pc.Steps = cleanSteps(payload.Steps)
			if cached {
				logger.Debug(logComponentPolish).Str("doc_id", docID).Msg("polish cache hit")
			}
		} else {
			// 润色两败：确定性降级（分句要点）——绝不回落原文全文
			pc.RootCause = fallbackRootCause(r)
			pc.Steps = fallbackSteps(r.Text)
			logger.Warn(logComponentPolish).
				Str("doc_id", docID).
				Msg("polish degraded to deterministic fallback")
		}
		out = append(out, pc)
	}
	if len(out) == 0 {
		return nil, false
	}
	logger.Info(logComponentPolish).
		Int("cases", len(out)).
		Msg("polish merged (structured)")
	return out, true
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

// ──────────────────────────── 非导出函数 ────────────────────────────

// polishOne 单案例结构化润色（缓存优先；hash=用户问题+案例文本 sha256——润色
// 输出依赖问题，query 变更自动失效）。LLM 输出 JSON 解析失败重试一次；两败
// 返回 nil（调用方确定性降级）。旧版自由文本缓存解析失败按未命中处理。
func (p *PolishRuntime) polishOne(ctx context.Context, docID, text, query string) (*polishedPayload, bool) {
	hash := polishHash(query + "\x00" + text)
	if p.cache != nil {
		if v, hit := p.cache.GetPolish(ctx, docID, hash); hit && v != "" {
			if payload := parsePolished(v); payload != nil {
				return payload, true
			}
		}
	}
	if p.invoke == nil {
		return nil, false
	}
	prompt := renderPolishPrompt(query) + text
	for attempt := 0; attempt < 2; attempt++ {
		out, err := p.invoke(ctx, prompt)
		if err != nil {
			logger.Warn(logComponentPolish).Err(err).
				Str("event_type", "LLM_CALL_ERROR").
				Str("method", "PolishOne").
				Int("attempt", attempt).
				Str("doc_id", docID).
				Msg("polish invoke failed")
			continue
		}
		if payload := parsePolished(out); payload != nil {
			if p.cache != nil {
				if raw, merr := json.Marshal(payload); merr == nil {
					if perr := p.cache.PutPolish(ctx, docID, hash, string(raw)); perr != nil {
						logger.Warn(logComponentPolish).Err(perr).
							Str("doc_id", docID).
							Msg("polish cache put failed, skip")
					}
				}
			}
			return payload, false
		}
		logger.Warn(logComponentPolish).
			Int("attempt", attempt).
			Str("doc_id", docID).
			Msg("polish output not valid JSON, retry")
	}
	return nil, false
}

// parsePolished LLM 输出 → JSON 载体（容错 ```json 围栏与前后杂文——提取首个
// { 到最后一个 } 平衡段；root_cause 与 steps 全空视为无效）
func parsePolished(out string) *polishedPayload {
	s := strings.TrimSpace(out)
	if s == "" {
		return nil
	}
	// 剥 ```json 围栏（模型常见包裹形态）
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		if i := strings.LastIndex(s, "```"); i >= 0 {
			s = s[:i]
		}
		s = strings.TrimSpace(s)
	}
	if !strings.HasPrefix(s, "{") {
		// 提取首个 { 到最后一个 } 的平衡段（前后杂文容错）
		l := strings.Index(s, "{")
		r := strings.LastIndex(s, "}")
		if l < 0 || r <= l {
			return nil
		}
		s = s[l : r+1]
	}
	var p polishedPayload
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		return nil
	}
	if strings.TrimSpace(p.RootCause) == "" && len(cleanSteps(p.Steps)) == 0 {
		return nil
	}
	return &p
}

// cleanSteps 步骤清洗（去空/去首尾空白/截断 120 字防御超长）
func cleanSteps(steps []string) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if len(s) > 120 {
			s = s[:120]
		}
		out = append(out, s)
	}
	return out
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

// renderPolishPrompt 润色提示词渲染（每次调用 Load——workspace 覆盖文件修改
// 无需重启即生效，验证友好；读失败回落 embed 由 loader 承担）。
// {question} 问题槽替换（内置排查建议模板无此槽则原样返回）+ 尾部拼接案例
// 文本。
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
const builtinPolishPrompt = `你是工单排查助手。基于下面的历史案例，结合用户问题提炼排查要点，供现场人员直接执行。

用户问题：{question}

只输出一个 JSON 对象，不要输出任何其他内容（不要编号、引用标记、前后缀说明或客套语）：
{"root_cause": "<一句概括根因；根因不明确时以'疑似'开头，不要断言>", "steps": ["<可执行排查动作1>", "<可执行排查动作2>"]}

要求：
1. 忠于案例原文：只使用案例中出现的事实，不得补充案例外的原因或步骤；案例中与用户问题无关的内容省略，案例未覆盖的点直接省略。
2. 根因概括自案例"根因→排查步骤→解决方案"链条；业务文档类案例（无故障语义）按文档中与用户问题最相关的内容概括，并以"疑似"开头。
3. 动作必须具体可执行：指明检查对象与操作方式，不写"检查配置"这类空泛指令；steps 最多 3 条，每条不超过 50 字。

历史案例：
`

// polishHash 内容指纹（sha256 前 16 字节 hex——与 embedFingerprint 同款形态）
func polishHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:16])
}
