package state

// ──────────────────────────── 导入 ────────────────────────────

import (
	"strings"
	"unicode"
)

// ──────────────────────────── 常量（31.8 §4 追加段） ────────────────────────────

// 章节标签常量（spec 31.8 §4）：检索查询（BuildQueryText）与 SettleNode 沉淀
// 正文共用同一套——查询侧"错误码：xxx"与库内同标签向量对称，检索命中率提升；
// 节序由使用方拼接序保证，空节跳过。
const (
	// SectionSymptom 表象节标签
	SectionSymptom = "表象："
	// SectionErrorCodes 错误码节标签
	SectionErrorCodes = "错误码："
	// SectionStack 堆栈信息节标签
	SectionStack = "堆栈信息："
	// SectionUIState 界面状态节标签
	SectionUIState = "界面状态："
	// SectionExtras 补充特征节标签
	SectionExtras = "补充特征："
	// SectionTrouble 排查方法节标签（沉淀正文）
	SectionTrouble = "排查方法："
	// SectionRootCause 根因节标签（沉淀正文）
	SectionRootCause = "根因："
	// SectionSolution 方案节标签（沉淀正文）
	SectionSolution = "方案："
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

// BuildQueryText 检索查询合成（31.8 决议 12 标签版：五节固定序+章节标签，空节
// 跳过——查询侧标签与库内沉淀正文同源，向量语义对称；附件元信息段删除，图片
// 内容已入机器池章节、文件名无判别价值）。31.5b 将迁 kbsearch 现拼（A1 拆字段），
// 本函数保持纯函数形态。
func BuildQueryText(st *DiagnosisState) string {
	var parts []string
	add := func(label, s string) {
		if t := strings.TrimSpace(s); t != "" {
			parts = append(parts, label+t)
		}
	}
	if st != nil {
		add(SectionSymptom, st.Features.Symptom)
		add(SectionErrorCodes, strings.Join(st.MachineFindings.ErrorCodes, " "))
		add(SectionStack, strings.Join(st.MachineFindings.StackSnippets, " "))
		add(SectionUIState, st.MachineFindings.UIState)
		add(SectionExtras, strings.Join(st.Features.Extras, " "))
	}
	return strings.Join(parts, "\n")
}

// IsReady 就绪判定（零生成式，spec §3 第 5 条）：表象+组件均非空即就绪。
// 现状下 title/description 必填（ProblemInput.Validate）使 Symptom 恒非空，
// 实际差异点只有组件；判定按通用两条件实现，不为"表象恒非空"写死假设。
func IsReady(st *DiagnosisState) bool {
	return st != nil && strings.TrimSpace(st.Features.Symptom) != "" && strings.TrimSpace(st.Features.Component) != ""
}

// ──────────────────────────── 枚举（追加段） ────────────────────────────

// DiagnosisDirection 检索方向判定结果（判方向纯函数的输出形态枚举 ⤴️31.2/31.5；
// 本批先定义枚举供改写触发消费，判方向函数本体随 31.5 KBSearchNode 落地）
type DiagnosisDirection string

const (
	// DirectionSingle 单向高置信（提交方案）
	DirectionSingle DiagnosisDirection = "single"
	// DirectionMulti 多向（判别式引导）
	DirectionMulti DiagnosisDirection = "multi"
	// DirectionNone 无命中（scope 升级或改写）
	DirectionNone DiagnosisDirection = "none"
)

// ──────────────────────────── 导出函数（31.4 改写触发段） ────────────────────────────

// LatchRewrite / ShouldRewrite 已删除（2026-12-06 用户拍板 4：改写只保留两个
// 触发点——kbsearch 节点首轮检索前与 confirm 重入；无命中/多向超限不再改写
// 重查，ShouldRewrite 与 RewriteLatched 闩锁随之无调用方，规则 8 同改动删除）
