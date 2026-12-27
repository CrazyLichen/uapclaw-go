package ttse

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/skill_call"
)

// ──────────────────────────── 结构体 ────────────────────────────

// InduceEvidence 诱导/归因使用的有界结构化证据。
// Python: induce_context.py InduceEvidence dataclass
type InduceEvidence struct {
	// TaskQuery 任务目标（用户 query）
	TaskQuery string
	// ConversationSnippet 对话摘要片段
	ConversationSnippet string
	// ToolCallChain 结构化工具调用链
	ToolCallChain string
	// GraderNote 维度评分提示（可选）
	GraderNote string
	// EvidenceText 拼接并截断后的完整证据文本
	EvidenceText string
}

// ──────────────────────────── 常量 ────────────────────────────

// BankSectionMaxChars 现有 bank 文本送入 prompt 的字符预算。
// Python: induce_context.py BANK_SECTION_MAX_CHARS
const BankSectionMaxChars = 4000

// ──────────────────────────── 全局变量 ────────────────────────────

// chainPlaceholders 空工具链占位文本集合（视为空证据）。
// Python: induce_context.py _CHAIN_PLACEHOLDERS
var chainPlaceholders = map[string]bool{
	"(无执行轨迹)":                                   true,
	"(No execution trace)":                      true,
	"(无工具调用轨迹；参见对话历史)":                          true,
	"(No tool calls; see conversation history)": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsEmpty 判断证据是否为空（snippet 空且 chain 为空/占位）。
// Python: induce_context.py InduceEvidence.is_empty
func (e *InduceEvidence) IsEmpty() bool {
	if e == nil {
		return true
	}
	snippet := strings.TrimSpace(e.ConversationSnippet)
	chain := strings.TrimSpace(e.ToolCallChain)
	chainEmpty := chain == "" || chainPlaceholders[chain]
	return snippet == "" && chainEmpty
}

// FormatBankSection 将规则列表拼接为 `- rule` 行，超 maxChars 时按整行截断。
// Python: induce_context.py:45-62 format_bank_section
func FormatBankSection(rules []string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	lines := make([]string, 0, len(rules))
	used := 0
	for _, rule := range rules {
		text := strings.TrimSpace(rule)
		if text == "" {
			continue
		}
		line := "- " + text
		extra := runeLen(line)
		if len(lines) > 0 {
			extra++ // 与上一行之间的换行
		}
		if used+extra > maxChars {
			break
		}
		lines = append(lines, line)
		used += extra
	}
	return strings.Join(lines, "\n")
}

// BuildInduceEvidence 从消息组装诱导证据（对齐 SkillEvolution 证据布局）。
// Python: induce_context.py:108-135 build_induce_evidence
func BuildInduceEvidence(
	messages []map[string]any,
	taskQuery string,
	dimScores map[string]any,
	overall *float64,
	trajCharBudget int,
	language string,
) *InduceEvidence {
	msgList := messages
	if msgList == nil {
		msgList = []map[string]any{}
	}
	snippet := skill_call.BuildConversationSnippet(msgList, 30, 300, language)
	chain := skill_call.BuildToolCallChain(msgList, language)
	graderNote := buildGraderNote(dimScores, overall)
	evidenceText := composeEvidenceText(taskQuery, snippet, chain, graderNote, trajCharBudget)
	return &InduceEvidence{
		TaskQuery:           taskQuery,
		ConversationSnippet: snippet,
		ToolCallChain:       chain,
		GraderNote:          graderNote,
		EvidenceText:        evidenceText,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildGraderNote 将维度分与总分格式化为 grader 提示行。
// Python: induce_context.py:65-81 _build_grader_note
func buildGraderNote(dimScores map[string]any, overall *float64) string {
	if len(dimScores) == 0 {
		return ""
	}
	keys := make([]string, 0, len(dimScores))
	for key := range dimScores {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(dimScores)+1)
	for _, key := range keys {
		value := dimScores[key]
		if value == nil {
			continue
		}
		if f, ok := toFloat64(value); ok {
			parts = append(parts, fmt.Sprintf("%s=%.2f", key, f))
		}
	}
	if overall != nil {
		parts = append(parts, fmt.Sprintf("overall=%.2f", *overall))
	}
	if len(parts) == 0 {
		return ""
	}
	return "[GRADER SCORES 0-1 per dimension, lower = weaker] " + strings.Join(parts, " ") +
		" — account for BOTH high dimensions (what worked) and low " +
		"dimensions (what was weak / should improve) when extracting rules."
}

// composeEvidenceText 拼接证据块并按预算截断。
// Python: induce_context.py:84-105 _compose_evidence_text
func composeEvidenceText(taskQuery, conversationSnippet, toolCallChain, graderNote string, trajCharBudget int) string {
	var parts []string
	if graderNote != "" {
		parts = append(parts, graderNote)
	}
	if taskQuery != "" {
		parts = append(parts, "User query (task):\n"+taskQuery)
	}
	if strings.TrimSpace(conversationSnippet) != "" {
		parts = append(parts, "Conversation snippet:\n"+conversationSnippet)
	}
	chain := strings.TrimSpace(toolCallChain)
	if chain != "" && !chainPlaceholders[chain] {
		parts = append(parts, "Tool call chain:\n"+toolCallChain)
	}
	text := strings.Join(parts, "\n\n")
	if trajCharBudget > 0 && runeLen(text) > trajCharBudget {
		return truncateRunes(text, trajCharBudget)
	}
	return text
}

// toFloat64 把配置/维度分中的数值转为 float64。
func toFloat64(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint64:
		return float64(v), true
	default:
		return 0, false
	}
}
