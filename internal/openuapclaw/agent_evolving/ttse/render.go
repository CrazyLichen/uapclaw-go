package ttse

import (
	"fmt"
	"sort"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RuleRecord 渲染输入规则记录（Python render.py RuleRecord dict）。
// Python: render.py:15-16
type RuleRecord struct {
	// Text 规则正文
	Text string
	// Count 出现次数（用于降序排序）
	Count int
}

// RuleEntry 编号规则条目 (text, rtype)。
// Python: render.py Sequence[Tuple[str, str]]
type RuleEntry struct {
	// Text 规则正文
	Text string
	// RType 规则类型 fact/tip
	RType string
}

// ──────────────────────────── 常量 ────────────────────────────

// QueryGuidanceCN 中文 query 改写引导。
// Python: render.py:112-115 QUERY_GUIDANCE_CN
const QueryGuidanceCN = "把用户问题改写成检索 query：抽出关键词拼在一起，不要整句粘贴原文。" +
	"例：`write_file matplotlib 中文折线图 Open-Meteo Windows`。"

// QueryGuidanceEN 英文 query 改写引导。
// Python: render.py:116-119 QUERY_GUIDANCE_EN
const QueryGuidanceEN = "Rewrite the user request into query by joining keywords; do not paste the full message. " +
	"Example: `write_file matplotlib Chinese line chart Open-Meteo Windows`."

// DiskCatalogGuidanceCN 中文经验目录使用引导。
// Python: render.py:121-127 DISK_CATALOG_GUIDANCE_CN
const DiskCatalogGuidanceCN = "## 经验目录\n\n" +
	"末尾附件是按类目统计的经验目录，不是 FACT/TIP 正文。闲聊可忽略。\n" +
	"非闲聊且附件中有与当前任务相关的类时，动手前用 `ttse_consult` 取回该类经验再规划；没有相关类或附件为 `(empty)` 时直接执行。\n" +
	"经验是历史启发式，与当前工具证据冲突时以当前证据为准。\n"

// DiskCatalogGuidanceEN 英文经验目录使用引导。
// Python: render.py:129-135 DISK_CATALOG_GUIDANCE_EN
const DiskCatalogGuidanceEN = "## Experience catalog\n\n" +
	"The trailing attachment is the category listing and counts, not FACT/TIP bodies. Ignore it for chitchat.\n" +
	"On a non-trivial task, if a listed category applies, call `ttse_consult` before acting and plan from the returned experience. If none apply or the attachment is `(empty)`, proceed.\n" +
	"These are historical heuristics; if they conflict with current tool evidence, trust the current evidence.\n"

// DiskCatalogGuidance 兼容别名（英文）。
// Python: render.py:138 DISK_CATALOG_GUIDANCE
const DiskCatalogGuidance = DiskCatalogGuidanceEN

// ──────────────────────────── 导出函数 ────────────────────────────

// RenderFactsMD 将 FACT 列表渲染为 Markdown 节。
// Python: render.py:33-48 render_facts_md
func RenderFactsMD(facts []RuleRecord, retrieved bool) string {
	use := coerceRules(facts)
	if len(use) == 0 {
		return ""
	}
	var lines []string
	if retrieved {
		lines = []string{"# FACT", ""}
	} else {
		lines = []string{
			"# Environment Facts",
			"",
			"Confirmed observations about what the environment is like, learned from prior tasks. Treat as true.",
			"",
		}
	}
	for i, fact := range use {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, fact.Text))
	}
	return strings.Join(lines, "\n") + "\n"
}

// RenderTipsMD 将 TIP 列表渲染为 Markdown 节。
// Python: render.py:51-82 render_tips_md
func RenderTipsMD(tips []RuleRecord, retrieved bool, capabilitiesMD string) string {
	use := coerceRules(tips)
	if retrieved {
		if len(use) == 0 {
			return ""
		}
		lines := []string{"# TIP", ""}
		for i, tip := range use {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, tip.Text))
		}
		return strings.Join(lines, "\n") + "\n"
	}
	lines := []string{
		"# Task Tactics",
		"",
		"Conditional tactics learned from prior tasks. When a condition matches your task, follow the action.",
		"Each tactic names a capability - a skill (load its SKILL.md with the read tool when the description" +
			" matches) or a basic tool (always available).",
		"",
	}
	if capabilitiesMD != "" {
		lines = append(lines, "## Available capabilities", "", capabilitiesMD, "")
	}
	if len(use) == 0 {
		lines = append(lines, "## Tactics", "", "(No tactics learned yet.)")
	} else {
		lines = append(lines, "## Tactics", "")
		for i, tip := range use {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, tip.Text))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// BuildSectionText 合并 FACT/TIP 渲染结果（空库返回空串）。
// Python: render.py:85-100 build_section_text
func BuildSectionText(facts, tips []RuleRecord, retrieved bool, capabilitiesMD string) string {
	var parts []string
	if factsMD := RenderFactsMD(facts, retrieved); factsMD != "" {
		parts = append(parts, factsMD)
	}
	if tipsMD := RenderTipsMD(tips, retrieved, capabilitiesMD); tipsMD != "" {
		parts = append(parts, tipsMD)
	}
	return strings.Join(parts, "\n\n")
}

// RulesNumbered 将 FACT/TIP 扁平列表编号（供 blame/synthesize 提示词）。
// Python: render.py:103-109 rules_numbered
func RulesNumbered(flat []RuleEntry) string {
	lines := make([]string, 0, len(flat))
	for i, item := range flat {
		lines = append(lines, fmt.Sprintf("%d. [%s] %s", i+1, strings.ToUpper(item.RType), item.Text))
	}
	return strings.Join(lines, "\n")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// coerceRules 过滤空文本并拷贝（Python _coerce；支持传入字符串的情况由调用方构造 RuleRecord）。
func coerceRules(rules []RuleRecord) []RuleRecord {
	out := make([]RuleRecord, 0, len(rules))
	for _, rule := range rules {
		if rule.Text == "" {
			continue
		}
		count := rule.Count
		out = append(out, RuleRecord{Text: rule.Text, Count: count})
	}
	// 排序稳定，与 Python sorted(rules, key=lambda x: -x.get("count", 1)) 一致；
	// Go 使用稳定排序以保持同 count 原序。
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}
