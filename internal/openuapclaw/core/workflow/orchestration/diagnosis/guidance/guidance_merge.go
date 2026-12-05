package guidance

// ──────────────────────────── 导入 ────────────────────────────

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// freeTextKey 自由文本应答键（runtime 侧 StructuredAskUserPayload/build_inputs
// 契约：裸文本直答包装为 answers{"__free_text__": 文本}）
const freeTextKey = "__free_text__"

// ──────────────────────────── 导出函数 ────────────────────────────

// MergeGuidanceAnswers 引导版归并（spec 31.4 §3；引导阶段组件已就绪，漏斗是
// IntentNode 职责专属物不适用——KBSearchNode 归并自治，本包不 import intent）。
//
// 2026-11-30 审查定稿：
//   - Extras 段**裸文本**（与 IntentNode 兜底段形态一致——Extras 是自然语言袋，
//     不造结构前缀；消费端 BuildQueryText/沉淀文档全按自然语言处理）
//   - 问项溯源**入 History**（31.6：user 事件存归一 label）
//   - 失配（question 不在当前卡）→ 丢弃 + Warn，不产出不计轮数（宁弃勿混）
//
// answers 形态（三种）：
//   - string：裸文本直答（runner custom_input 包装前的原形态）→ 直入 Extras
//   - map 含 freeTextKey：同上
//   - map question→答案（string 或 []any）：按问绑定——选项 value/label 反查
//     label、自由文本原文；列表逗号拼接
//
// 返回 (并入段列表, 是否消费了至少一条)。全部失配 = 未消费，调用方
// GuidanceRounds 不计数、重新挂起（spec §3 失配纪律）。
func MergeGuidanceAnswers(st *diagstate.DiagnosisState, cardQuestions []map[string]any, answers any) ([]string, bool) {
	if st == nil || answers == nil {
		return nil, false
	}
	switch a := answers.(type) {
	case string:
		return mergeFreeText(st, a)
	case map[string]any:
		if raw, has := a[freeTextKey]; has {
			if s, isStr := raw.(string); isStr {
				return mergeFreeText(st, s)
			}
		}
		return mergeBoundAnswers(st, cardQuestions, a)
	default:
		logger.Warn(logComponent).Msg("guidance answers unknown form, dropped")
		return nil, false
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// mergeFreeText 裸文本直答：原文入 Extras + History 溯源（空串不产出）。
// 31.6：Trail 删除，用户应答（归一原文）入 History user 事件——忠实重放。
func mergeFreeText(st *diagstate.DiagnosisState, text string) ([]string, bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, false
	}
	st.Features.Extras = append(st.Features.Extras, s)
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "guidance", Text: s})
	return []string{s}, true
}

// mergeBoundAnswers 按问绑定归并：每条应答匹配当前卡 question（全等或前缀）；
// 失配丢弃。
func mergeBoundAnswers(st *diagstate.DiagnosisState, cardQuestions []map[string]any, answers map[string]any) ([]string, bool) {
	var appended []string
	for q, ans := range answers {
		_, card, matched := matchCardQuestion(q, cardQuestions)
		if !matched {
			logger.Warn(logComponent).Str("question", q).Msg("guidance answer unmatched, dropped")
			continue
		}
		seg := guidanceAnswerSegment(optionLabels(card), ans)
		if seg == "" {
			continue
		}
		st.Features.Extras = append(st.Features.Extras, seg)
		// 31.6：问项溯源入 History user 事件（归一 label；问项 header 经
		// Stage 承载不了——问项归属随 assistant 卡事件在发卡点记录）
		st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "guidance", Text: seg})
		appended = append(appended, seg)
	}
	return appended, len(appended) > 0
}

// matchCardQuestion 应答 question 与当前卡绑定：全等或前缀匹配（前端截断展示
// 容错）。返回 (header, 命中的卡项, 是否绑定)。
func matchCardQuestion(q string, cardQuestions []map[string]any) (string, map[string]any, bool) {
	for _, cq := range cardQuestions {
		card := asString(cq["question"])
		if card == "" {
			continue
		}
		if q == card || strings.HasPrefix(card, strings.TrimSpace(q)) {
			return asString(cq["header"]), cq, true
		}
	}
	return "", nil, false
}

// optionLabels 取卡内 options 的 value/label → label 反查表
func optionLabels(card map[string]any) map[string]string {
	m := map[string]string{}
	opts, ok := card["options"].([]map[string]any)
	if !ok {
		return m
	}
	for _, o := range opts {
		m[asString(o["value"])] = asString(o["label"])
		m[asString(o["label"])] = asString(o["label"])
	}
	return m
}

// guidanceAnswerSegment 单条应答转裸文本段：选项命中 → label；字符串/列表自由
// 文本 → 原文（列表逗号拼接）。空段返回 ""。
func guidanceAnswerSegment(opts map[string]string, ans any) string {
	switch a := ans.(type) {
	case string:
		if s := strings.TrimSpace(a); s != "" {
			return optLabel(opts, s)
		}
	case []any:
		var labels []string
		for _, item := range a {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				labels = append(labels, optLabel(opts, s))
			}
		}
		if len(labels) > 0 {
			return strings.Join(labels, ", ")
		}
	}
	return ""
}

// optLabel 选项反查：answer 是 value/label 之一 → label；否则原样（自由文本）
func optLabel(opts map[string]string, answer string) string {
	if l, ok := opts[answer]; ok && l != "" {
		return l
	}
	return answer
}

// 31.6：traceEntry 随 Trail 删除（History 事件文本不再造"引导[header]"结构前缀）
