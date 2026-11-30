package guidance

// ──────────────────────────── 导入 ────────────────────────────

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// MergeGuidanceAnswers 引导版归并（spec 31.4 §3；引导阶段组件已就绪，漏斗是
// IntentNode 职责专属物不适用——KBSearchNode 归并自治，本包不 import intent）：
// 每条应答按 question 绑定到当前卡；绑定命中：
//   - 答案为选项 value/label → "header: label" 段入 Extras
//   - 答案为自由文本 → 原文段入 Extras（就是"对判别问题的回答换了种表达"）
//
// 绑定未命中（失配）→ 丢弃 + Warn，不产出（宁弃勿混——错误绑定会把无关应答
// 并入特征污染检索）。
// 返回 (并入段列表, 是否消费了至少一条)。全部失配 = 未消费，调用方 GuidanceRounds
// 不计数、重新挂起（spec §3 失配纪律）。
// answers 形态 = ExtractUserAnswer 上游的 answers dict（question 文本 → string 或 []any）。
func MergeGuidanceAnswers(st *diagnosis.DiagnosisState, cardQuestions []map[string]any, answers map[string]any) ([]string, bool) {
	if st == nil || len(answers) == 0 {
		return nil, false
	}
	var appended []string
	for q, ans := range answers {
		header, card, matched := matchCardQuestion(q, cardQuestions)
		if !matched {
			logger.Warn(logComponent).Str("question", q).Msg("guidance answer unmatched, dropped")
			continue
		}
		seg := guidanceAnswerSegment(header, optionLabels(card), ans)
		if seg == "" {
			continue
		}
		st.Features.Extras = append(st.Features.Extras, seg)
		appended = append(appended, seg)
	}
	return appended, len(appended) > 0
}

// ──────────────────────────── 非导出函数 ────────────────────────────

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

// guidanceAnswerSegment 单条应答转特征段：选项命中 → "header: label"；
// 字符串/列表自由文本 → 原文（列表逗号拼接）。空段返回 ""。
func guidanceAnswerSegment(header string, opts map[string]string, ans any) string {
	switch a := ans.(type) {
	case string:
		if s := strings.TrimSpace(a); s != "" {
			return withHeader(header, optLabel(opts, s))
		}
	case []any:
		var labels []string
		for _, item := range a {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				labels = append(labels, optLabel(opts, s))
			}
		}
		if len(labels) > 0 {
			return withHeader(header, strings.Join(labels, ", "))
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

// withHeader 拼段（header 空则裸文本）
func withHeader(header, text string) string {
	if header == "" {
		return text
	}
	return header + ": " + text
}
