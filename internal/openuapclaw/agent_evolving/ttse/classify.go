package ttse

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 常量 ────────────────────────────

// categoryAssignmentPrompt 新规则类目归属提示词。
// Python: classify.py _ASSIGNMENT_PROMPT
const categoryAssignmentPrompt = `TTSE category assignment pass.

Available groups:
%s

Rules awaiting placement:
%s

Rules:
- every numbered rule must appear once
- only use one of the listed group ids
- choose the best primary business scenario (not the tool/capability named in a TIP)
- if a rule spans multiple groups, prefer the broadest correct home
- if none apply, use ` + "`other`" + `

Respond as JSON:
{
  "assignments": {
    "1": "group-id",
    "2": "group-id"
  }
}
`

// ──────────────────────────── 全局变量 ────────────────────────────

// fencedJSONRe 匹配 Markdown JSON 代码围栏。
// Python: classify.py _extract_json_object 内 regex
var fencedJSONRe = regexp.MustCompile("(?is)```(?:json)?\\s*(\\{.*?\\})\\s*```")

// ──────────────────────────── 导出函数 ────────────────────────────

// ParseAssignments 把 LLM JSON 解析为 (text,rtype,category) 列表。
// 缺失或非法类目回落 other。
// Python: classify.py:84-105 parse_assignments
func ParseAssignments(text string, items []RuleEntry, valid []string) []CategoryAssignment {
	payload := extractJSONObject(text)
	raw := map[string]any{}
	if payload != nil {
		if assignments, ok := payload["assignments"]; ok {
			if m, ok := assignments.(map[string]any); ok {
				raw = m
			}
		} else {
			raw = payload
		}
	}
	byIndex := make(map[int]string, len(raw))
	for key, value := range raw {
		idx, err := strconv.Atoi(strings.TrimSpace(key))
		if err != nil {
			continue
		}
		if value == nil {
			byIndex[idx] = ""
		} else {
			byIndex[idx] = strings.TrimSpace(fmt.Sprint(value))
		}
	}
	out := make([]CategoryAssignment, 0, len(items))
	for i, item := range items {
		cid := byIndex[i+1]
		var category string
		if len(valid) > 0 && valid[0] != "" {
			category = NormalizeCategory(cid, valid...)
		} else {
			category = NormalizeCategory(cid)
		}
		out = append(out, CategoryAssignment{Text: item.Text, RType: item.RType, Category: category})
	}
	return out
}

// ClassifyRules 为新增规则分配闭集类目（best-effort，失败全部归 other）。
// Python: classify.py:108-138 classify_rules
func ClassifyRules(
	ctx context.Context,
	llmModel *llm.Model,
	model string,
	policy llm_resilience.LLMInvokePolicy,
	items []RuleEntry,
	categories []Category,
) []CategoryAssignment {
	pending := make([]RuleEntry, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Text) != "" {
			pending = append(pending, item)
		}
	}
	if len(pending) == 0 {
		return []CategoryAssignment{}
	}
	prompt := formatAssignmentPrompt(pending, categories)
	out, err := invokeTTSELLM(ctx, llmModel, model, prompt, policy, 0.0)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] category assignment failed")
		assignments := make([]CategoryAssignment, 0, len(pending))
		for _, item := range pending {
			assignments = append(assignments, CategoryAssignment{Text: item.Text, RType: item.RType, Category: OtherCategory})
		}
		return assignments
	}
	assigned := ParseAssignments(out, pending, nil)
	logger.Info(logComponent).Int("count", len(assigned)).Msg("[TTSERail] assigned categories for new rule(s)")
	return assigned
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// formatAssignmentPrompt 渲染分类提示词。
// Python: classify.py:123-127 classify_rules prompt 构造
func formatAssignmentPrompt(items []RuleEntry, categories []Category) string {
	lines := make([]string, 0, len(items))
	for i, item := range items {
		tag := "TIP"
		if item.RType == "fact" {
			tag = "FACT"
		}
		lines = append(lines, strconv.Itoa(i+1)+". ["+tag+"] "+item.Text)
	}
	return sprintf(categoryAssignmentPrompt, FormatCategoriesForPrompt(categories), strings.Join(lines, "\n"))
}

// extractJSONObject 从 LLM 文本提取首个 JSON 对象。
// Python: classify.py:64-81 _extract_json_object
func extractJSONObject(text string) map[string]any {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil
	}
	if match := fencedJSONRe.FindStringSubmatch(raw); len(match) > 1 {
		raw = match[1]
	} else {
		start := strings.Index(raw, "{")
		end := strings.LastIndex(raw, "}")
		if start >= 0 && end > start {
			raw = raw[start : end+1]
		}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil
	}
	return payload
}
