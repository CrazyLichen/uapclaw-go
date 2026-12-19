package orchestration

// language.go 用户可见编排输出的语言助手（一比一对齐 language.py）。

import "strings"

// ──────────────────────────── 常量 ────────────────────────────

// DefaultOrchestrationLanguage 默认编排语言（对齐 language.py:7）。
const DefaultOrchestrationLanguage = "cn"

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveOrchestrationLanguage 归一到 Symphony cn|en 契约（对齐 language.py:11；
// zh→cn，非法回 cn）。
func ResolveOrchestrationLanguage(value string) string {
	raw := strings.ToLower(strings.TrimSpace(value))
	if raw == "zh" {
		raw = "cn"
	}
	if raw != "cn" && raw != "en" {
		return DefaultOrchestrationLanguage
	}
	return raw
}

// PlannerLanguageInstruction 构造共享的 LLM 输出语言指令（对齐 language.py:22；
// 文案逐字）。
func PlannerLanguageInstruction(language string) string {
	normalized := ResolveOrchestrationLanguage(language)
	target := "English"
	if normalized == "cn" {
		target = "Simplified Chinese"
	}
	return "Write all user-visible natural-language fields in " + target + ". " +
		"Keep Skill IDs, original Skill names, status values, enum values, and " +
		"structured field names exactly as provided; do not translate them."
}

// DefaultPlanTitle 本地化展示兜底标题（对齐 language.py:34）。
func DefaultPlanTitle(language string) string {
	if ResolveOrchestrationLanguage(language) == "en" {
		return "Symphony plan"
	}
	return "Symphony 编排计划"
}

// DefaultFastNoPlanTitle 本地化 fast 规划器无计划标题（对齐 language.py:42）。
func DefaultFastNoPlanTitle(language string) string {
	if ResolveOrchestrationLanguage(language) == "en" {
		return "No Symphony fast plan"
	}
	return "未生成 Symphony 快速编排计划"
}

// DefaultBeamPlanTitle 本地化 Beam 规划器兜底标题（对齐 language.py:50）。
func DefaultBeamPlanTitle(language string) string {
	if ResolveOrchestrationLanguage(language) == "en" {
		return "Symphony beam plan"
	}
	return "Symphony 束搜索编排计划"
}
