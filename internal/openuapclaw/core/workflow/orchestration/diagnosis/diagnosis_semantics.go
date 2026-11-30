package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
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

// ──────────────────────────── 导出函数（追加段） ────────────────────────────

// WorkflowInputsPassThrough 起始输入透传 Transformer（用户拍板 2026-11-30：
// 免逐字段 ${} 映射——工作流初始输入由 CommitUserInputs 平铺写入 io_state，
// 本 Transformer 经 GetState 全量快照透传给节点，起始输入直达第一节点）。
// 作为 inputsSchema 传入 AddWorkflowComp（引擎 preInvoke 的 Transformer 轨），
// 31.9 装配所有 diagnosis 节点统一一行接线。
func WorkflowInputsPassThrough() state.Transformer {
	return func(r state.ReadableStateLike) map[string]any {
		// 生产 readable 为 io_state 全量快照载体（InMemory/Persistence 均带
		// GetState）；仅暴露 Get/GetByPrefix 的窄实现回落空（无直读面）
		if s, ok := r.(interface{ GetState() map[string]any }); ok {
			return s.GetState()
		}
		logger.Warn(logComponent).Msg("pass-through transformer: readable has no GetState, returning empty")
		return map[string]any{}
	}
}

// ──────────────────────────── 导出函数（31.4 改写触发段） ────────────────────────────

// ShouldRewrite 改写触发判别（CRAG 式结果侧规则，纯函数零副作用，spec 31.4 §4.1）：
//   - 单向 → 永不触发
//   - 闩锁已置 → 除单向恒触发（防抖动，一次 corrective 动作后持续走改写路径）
//   - 无命中 → Extras 非空才触发（数据量判据：组件应答进 Component、表象在
//     Symptom 均已体现于 QueryText，不算增量；Extras 空=纯原始输入，重写只是
//     复述无料可融——决议 G-31-4-5）
//   - 多向 → Extras 非空 且 rounds ≥ limit-1（引导已投入但收敛不动）才触发
//
// GuidanceRounds 只做轮数总闸，不兼职判据（rounds>0 可能来自零补充的
// IntentNode 轮次，会误触发）。
func ShouldRewrite(st *DiagnosisState, dir DiagnosisDirection, limit int, mode RewriteMode) bool {
	if st == nil || dir == DirectionSingle {
		return false
	}
	if mode == RewriteModeOff {
		return false
	}
	if mode == RewriteModeOn {
		return true
	}
	if st.RewriteLatched {
		return true
	}
	hasSupplement := len(st.Features.Extras) > 0
	switch dir {
	case DirectionNone:
		return hasSupplement
	case DirectionMulti:
		return hasSupplement && st.GuidanceRounds >= limit-1
	}
	return false
}

// LatchRewrite 闩锁置位（触发改写时调用；进图状态随 checkpointer 持久）
func LatchRewrite(st *DiagnosisState) {
	if st != nil {
		st.RewriteLatched = true
	}
}
