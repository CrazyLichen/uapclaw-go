package ttse

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// InduceBatchItem 批量诱导缓冲中的单个任务观察。
// Python: induction.py induce_batch group 元素 dict
type InduceBatchItem struct {
	// TaskID 任务标识
	TaskID string
	// TaskPrompt 任务 query
	TaskPrompt string
	// ConversationSnippet 对话片段
	ConversationSnippet string
	// ToolCallChain 工具调用链
	ToolCallChain string
	// GraderNote 维度分提示
	GraderNote string
	// Outcome success/partial/fail
	Outcome string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// dedupMatchLineRe 匹配去重判定行 `MATCH: <index>` / `MATCH: NONE`。
// Python: induction.py _DEDUP_MATCH_LINE
var dedupMatchLineRe = regexp.MustCompile(`(?i)^MATCH:\s*(\d+|NONE)\s*$`)

// ──────────────────────────── 导出函数 ────────────────────────────

// ParseRules 解析 LLM 输出中的 [FACT]/[TIP] 行。
// Python: induction.py:37-56 parse_rules
func ParseRules(text string) ([]string, []string) {
	facts := []string{}
	tips := []string{}
	if text == "" || strings.ToUpper(strings.TrimSpace(text)) == "NONE" {
		return facts, tips
	}
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		up := strings.ToUpper(s)
		switch {
		case strings.HasPrefix(up, "[FACT]"):
			body := strings.Trim(s[6:], " :")
			if body != "" && strings.ToUpper(body) != "NONE" {
				facts = append(facts, body)
			}
		case strings.HasPrefix(up, "[TIP]"):
			body := strings.Trim(s[5:], " :")
			if body != "" && strings.ToUpper(body) != "NONE" {
				tips = append(tips, body)
			}
		}
	}
	return facts, tips
}

// ParseVerdict 解析 blame 判定行 `VERDICT: <num>|NONE` 为 1-based 索引。
// Python: induction.py:140-155 parse_verdict
func ParseVerdict(text string, n int) *int {
	if text == "" {
		return nil
	}
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToUpper(s), "VERDICT") {
			continue
		}
		payload := s
		if strings.Contains(s, ":") {
			parts := strings.SplitN(s, ":", 2)
			payload = strings.TrimSpace(parts[1])
		}
		if strings.ToUpper(payload) == "" || strings.ToUpper(payload) == "NONE" {
			return nil
		}
		payload = strings.ReplaceAll(payload, ",", " ")
		for _, tok := range strings.Fields(payload) {
			if v, err := strconv.Atoi(tok); err == nil {
				if v >= 1 && v <= n {
					return &v
				}
				return nil
			}
		}
		return nil
	}
	return nil
}

// ParseReason 解析 blame 判定行 `REASON:` 后文本。
// Python: induction.py:158-164 parse_reason
func ParseReason(text string) string {
	if text == "" {
		return ""
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "REASON") {
			if strings.Contains(line, ":") {
				parts := strings.SplitN(line, ":", 2)
				return strings.TrimSpace(parts[1])
			}
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// ParseSynthesis 解析合成结果中的 `[TIP] ...` 行（NONE/无则空串）。
// Python: induction.py:167-177 parse_synthesis
func ParseSynthesis(text string) string {
	if text == "" || strings.ToUpper(strings.TrimSpace(text)) == "NONE" {
		return ""
	}
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToUpper(s), "[TIP]") {
			body := strings.Trim(s[5:], " :")
			if body != "" && strings.ToUpper(body) != "NONE" {
				return body
			}
		}
	}
	return ""
}

// ParseDedupMatch 解析 `MATCH: <index>` / `MATCH: NONE`。
// Python: induction.py:226-241 parse_dedup_match
func ParseDedupMatch(text string, nRules int) *int {
	if nRules <= 0 {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		match := dedupMatchLineRe.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if match == nil {
			continue
		}
		token := match[1]
		if strings.ToUpper(token) == "NONE" {
			return nil
		}
		index, err := strconv.Atoi(token)
		if err != nil {
			return nil
		}
		if index >= 0 && index < nRules {
			return &index
		}
		return nil
	}
	return nil
}

// Induce 从结构化任务证据诱导 FACT/TIP 规则。
// Python: induction.py:59-90 induce
func Induce(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	taskPrompt, conversationSnippet, toolCallChain, capabilities string,
	existingFacts, existingTips []string,
	outcome, graderNote string,
) ([]string, []string, error) {
	bank := ExistingBank{
		Facts: FormatBankSection(existingFacts, BankSectionMaxChars),
		Tips:  FormatBankSection(existingTips, BankSectionMaxChars),
	}
	evidence := InduceTaskEvidence{
		TaskQuery:           taskPrompt,
		ConversationSnippet: conversationSnippet,
		ToolCallChain:       toolCallChain,
		GraderNote:          graderNote,
	}
	user := InducePrompt(evidence, capabilities, bank, outcome)
	out, err := invokeTTSELLM(ctx, llmModel, model, user, policy, 0.3)
	if err != nil {
		return nil, nil, err
	}
	facts, tips := ParseRules(out)
	return facts, tips, nil
}

// InduceBatch 用一次 LLM 调用从整批任务轨迹诱导规则（成本摊销）。
// Python: induction.py:93-130 induce_batch
func InduceBatch(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	group []InduceBatchItem,
	capabilities string,
	existingFacts, existingTips []string,
) ([]string, []string, error) {
	entries := make([]InduceBatchEntry, 0, len(group))
	for _, item := range group {
		outcome := item.Outcome
		if outcome == "" {
			outcome = "success"
		}
		label, ok := OutcomeLabel[outcome]
		if !ok {
			label = OutcomeLabel["success"]
		}
		entries = append(entries, InduceBatchEntry{
			TaskID: item.TaskID,
			Evidence: InduceTaskEvidence{
				TaskQuery:           item.TaskPrompt,
				ConversationSnippet: item.ConversationSnippet,
				ToolCallChain:       item.ToolCallChain,
				GraderNote:          item.GraderNote,
			},
			OutcomeLabel: label,
		})
	}
	user := InduceBatchPrompt(entries, capabilities,
		FormatBankSection(existingFacts, BankSectionMaxChars),
		FormatBankSection(existingTips, BankSectionMaxChars))
	out, err := invokeTTSELLM(ctx, llmModel, model, user, policy, 0.3)
	if err != nil {
		return nil, nil, err
	}
	facts, tips := ParseRules(out)
	return facts, tips, nil
}

// Blame 将失败任务归因到至多一条规则。
// 返回 (1-based 索引|nil, reason, error)。
// Python: induction.py:180-199 blame
func Blame(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	taskPrompt, trajText, rulesNumbered string,
	nRules int,
) (*int, string, error) {
	if rulesNumbered == "" {
		return nil, "no active rules during this task", nil
	}
	prompt := BlameSystem + "\n\n" + BlamePrompt(taskPrompt, trajText, rulesNumbered)
	out, err := invokeTTSELLM(ctx, llmModel, model, prompt, policy, 0.2)
	if err != nil {
		return nil, "", err
	}
	idx := ParseVerdict(out, nRules)
	reason := ParseReason(out)
	if reason == "" {
		reason = "no reason given"
	}
	return idx, reason, nil
}

// Synthesize 为冲突/重复的 retired 规则提出一条消解 TIP。
// Python: induction.py:202-220 synthesize
func Synthesize(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	rulesNumbered, capabilities string,
) (string, error) {
	if rulesNumbered == "" {
		return "", nil
	}
	prompt := SynthSystem + "\n\n" + SynthesizePrompt(rulesNumbered, capabilities)
	out, err := invokeTTSELLM(ctx, llmModel, model, prompt, policy, 0.3)
	if err != nil {
		return "", err
	}
	return ParseSynthesis(out), nil
}

// MatchDuplicateRule 判断新文本与既有规则某条是同义（返回 0-based 索引）。
// Python: induction.py:244-259 match_duplicate_rule
func MatchDuplicateRule(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	kind string,
	existing []string,
	newText string,
) (*int, error) {
	if len(existing) == 0 || strings.TrimSpace(newText) == "" {
		return nil, nil
	}
	lines := make([]string, 0, len(existing))
	for i, text := range existing {
		lines = append(lines, fmt.Sprintf("%d. %s", i, text))
	}
	prompt := DedupJudgePrompt(kind, strings.Join(lines, "\n"), newText)
	out, err := invokeTTSELLM(ctx, llmModel, model, prompt, policy, 0.0)
	if err != nil {
		return nil, err
	}
	return ParseDedupMatch(out, len(existing)), nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// invokeTTSELLM 统一调用 llm_resilience.InvokeTextWithRetry（带温度）。
func invokeTTSELLM(
	ctx context.Context,
	llmModel *llm.Model,
	model, prompt string,
	policy llm_resilience.LLMInvokePolicy,
	temperature float64,
) (string, error) {
	return llm_resilience.InvokeTextWithRetry(
		ctx, llmModel, model, prompt, policy,
		llm_resilience.WithTemperature(temperature),
	)
}

// sprintf 包装 fmt.Sprintf（保留一处便于定位 prompt 拼接）。
func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
