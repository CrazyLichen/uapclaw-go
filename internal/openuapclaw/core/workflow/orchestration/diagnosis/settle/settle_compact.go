package settle

import (
	"strings"

	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// maxMessagesInBody 正文 Messages 选摘上限（确定性规则，决议 15——防量稀释）
const maxMessagesInBody = 2

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildCaseText 沉淀正文组装（spec 31.8 §5.3①）：四段章节标签，与
// BuildQueryText 共用同一套常量——查询侧"错误码：xxx"与库内同标签向量对称。
// MachineFindings 确定性选摘（决议 15，无黑盒无 LLM）：
//
//	ErrorCodes    全进（判别信号，量小）
//	StackSnippets 全进排查段（根因信号）
//	Messages      取最新 2 条（防量稀释）
//	UIState       仅 ErrorCodes 为空时进（降级补充信号）
//	Sources       恒走 metadata，不进向量正文
//
// 内部定位过程凭据不进正文（决议 5：内部定位过程；排查方法由结论 Troubleshooting 承载）。
func BuildCaseText(st *diagstate.DiagnosisState) string {
	if st == nil {
		return ""
	}
	var parts []string
	add := func(label, s string) {
		// 空节跳过：值为空不产标签行（"根因：" 裸标签是垃圾段——31.3 同语义）
		if t := strings.TrimSpace(s); t != "" {
			parts = append(parts, label+t)
		}
	}
	// 表象段：Symptom + 机器池选摘（Extras 与 Messages 同节补充特征）
	add(diagstate.SectionSymptom, st.Features.Symptom)
	add(diagstate.SectionErrorCodes, strings.Join(st.MachineFindings.ErrorCodes, " "))
	msgs := st.MachineFindings.Messages
	if len(msgs) > maxMessagesInBody {
		msgs = msgs[len(msgs)-maxMessagesInBody:] // 最新 2 条
	}
	supplements := append(append([]string{}, st.Features.Extras...), msgs...)
	add(diagstate.SectionExtras, strings.Join(supplements, " "))
	if strings.TrimSpace(st.MachineFindings.UIState) != "" && len(st.MachineFindings.ErrorCodes) == 0 {
		add(diagstate.SectionUIState, st.MachineFindings.UIState)
	}
	add(diagstate.SectionStack, strings.Join(st.MachineFindings.StackSnippets, " "))
	// 结论三段（DiagnosisConclusion 结构化载体）
	c := st.Conclusion
	add(diagstate.SectionTrouble, c.Troubleshooting)
	add(diagstate.SectionRootCause, c.RootCause)
	add(diagstate.SectionSolution, c.Solution)
	return strings.Join(parts, "\n")
}
