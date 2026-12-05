package agent

// AgentInputs 装配注册用 inputsSchema（state.Transformer 轨——confirm inputs.go
// 同款多源探测形态；31.6 KReal4 实证：裸 "${diagnosis_state}" 引用不解析节点
// outputs，agent 必须显式探测上游命名空间，否则 History/附件全丢）。
//
// 对应 Python 代码：无（Go 侧 31.6 新增域件）。

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// agentProbeOrder agent 入口源探测序（先深后浅）：
//
//	confirm —— 未解决退回路径（最新状态随 confirm outputs 流转）
//	kbsearch_business —— business 无果/超限放行路径
//	kbsearch_history —— 兜底（history 直达形态预留）
var agentProbeOrder = []string{"confirm", "kbsearch_business", "kbsearch_history"}

// ──────────────────────────── 导出函数 ────────────────────────────

// AgentInputs 多源探测 inputsSchema：取第一个携带 diagnosis_state 的上游节点
// 产出，全量序列化透传（History/附件/结论随链续传——忠实重放数据面）；
// confirm 未解决退回时附加 feedback（用户增量——agent 二轮 SendInput 经 query
// 承载进既有会话，KReal4 用户拍板：实例复用+增量输入）。
func AgentInputs() state.Transformer {
	return func(tr state.ReadableStateLike) map[string]any {
		for _, nodeID := range agentProbeOrder {
			outs, ok := tr.Get(state.StringKey(nodeID)).(map[string]any)
			if !ok {
				continue
			}
			stRaw, ok := outs[diagstate.StateKey()]
			if !ok {
				continue
			}
			// 双形态：内存直传强类型指针；checkpoint JSON 往返退化 map
			//（confirm loadNodeState 同款）
			var st *diagstate.DiagnosisState
			switch v := stRaw.(type) {
			case *diagstate.DiagnosisState:
				st = v
			case map[string]any:
				st = diagstate.FromMap(map[string]any{diagstate.StateKey(): v})
			}
			if st == nil {
				continue
			}
			out := map[string]any{"diagnosis_state": st.Serialize()}
			// confirm 退回增量（未解决补充文本——confirm outputs.feedback）
			if fb, ok := outs["feedback"].(string); ok && fb != "" {
				out["feedback"] = fb
			}
			return out
		}
		return map[string]any{"diagnosis_state": nil}
	}
}
