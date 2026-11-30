package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"strings"
	"unicode"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeText 格式级归一化：TrimSpace + 连续空白折叠为单空格 + 去零宽字符
// （\u200b-\u200f、\ufeff）。只做格式级，不做内容级改写/纠错/摘要——那属于内容
// 提取，违背"表象零提取"决议（spec 31.3 §3 第 1 条，2026-11-29 拍板）。
func NormalizeText(s string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range s {
		if r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u200e' || r == '\u200f' || r == '\ufeff' {
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteRune(' ')
			}
			prevSpace = true
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// BuildQueryText 检索查询合成（title-boost 序，spec §3 第 6 条）：
// Symptom（=title+description，title 锚前定主题重心）→ ErrorCodes →
// StackSnippets → UIState → Extras → 附件元信息；空段跳过（不产
// "组件： 空"类垃圾段）；换行拼接。title 同时独立用于历史库 metadata.title
// （不进向量）——由 SettleNode/沉淀侧消费，本函数只管检索查询。
func BuildQueryText(st *DiagnosisState, attachments []ProblemAttachment) string {
	var parts []string
	add := func(s string) {
		if t := strings.TrimSpace(s); t != "" {
			parts = append(parts, t)
		}
	}
	if st != nil {
		add(st.Features.Symptom)
		add(strings.Join(st.MachineFindings.ErrorCodes, " "))
		add(strings.Join(st.MachineFindings.StackSnippets, " "))
		add(st.MachineFindings.UIState)
		add(strings.Join(st.Features.Extras, " "))
	}
	var meta []string
	for _, a := range attachments {
		meta = append(meta, a.Filename+"("+a.MimeType+")")
	}
	if len(meta) > 0 {
		add("附件: " + strings.Join(meta, ", "))
	}
	return strings.Join(parts, "\n")
}

// IsReady 就绪判定（零生成式，spec §3 第 5 条）：表象+组件均非空即就绪。
// 现状下 title/description 必填（ProblemInput.Validate）使 Symptom 恒非空，
// 实际差异点只有组件；判定按通用两条件实现，不为"表象恒非空"写死假设。
func IsReady(st *DiagnosisState) bool {
	return st != nil && strings.TrimSpace(st.Features.Symptom) != "" && strings.TrimSpace(st.Features.Component) != ""
}
