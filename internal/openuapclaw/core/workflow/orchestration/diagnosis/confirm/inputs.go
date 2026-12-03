package confirm

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// NodeID 装配注册的节点 id（与 graph_router.go NodeConfirm 同值；本包本地
	// 常量避免反向 import diagnosis 根包成环）
	NodeID = "confirm"
)

// scopeNodeID scope → 产出节点 id（深度序探测与退回寻址共用）
var scopeNodeID = map[diagstate.DiagnosisScope]string{
	diagstate.ScopeAgent:    "agent",
	diagstate.ScopeBusiness: "kbsearch_business",
	diagstate.ScopeHistory:  "kbsearch_history",
}

// probeOrder 深度优先序（单调链只进不退：深层非空 ⟺ scope 已推进，浅层为
// 陈旧值天然落选——spec 31.7 §2.1）
var probeOrder = []diagstate.DiagnosisScope{
	diagstate.ScopeAgent, diagstate.ScopeBusiness, diagstate.ScopeHistory,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ProbeProposal 统一取数纯函数：按深度优先序探测三上游命名空间，取第一个
// diagnosis_state.Conclusion.Solution 非空的节点产出（31.8 决议 14：结构化结论
// 载体替代 Proposal 字符串）。返回 (solution, proposalSource, found)；
// 全空 = 缺位（调用方按防御分支处置）。
//
// 键形态（真实链校准实证）：io_state 顶层键=节点 id，值为双层嵌套
// {nodeID: outputs}（SetOutputs UpdateByID(nodeID, {nodeID: data})，
// workflow_commit_state.go:62-71）。
func ProbeProposal(tr state.ReadableStateLike) (string, diagstate.DiagnosisScope, bool) {
	for _, src := range probeOrder {
		st := loadNodeState(tr, src)
		if st != nil && st.Conclusion.Solution != "" {
			return st.Conclusion.Solution, src, true
		}
	}
	return "", "", false
}

// ConfirmInputs 装配注册用 inputsSchema（state.Transformer 轨，非 dict 多键轨
// ——spec 31.7 §2.1 偏差 D-1）。返回统一形态 inputs map：
//
//	{"proposal": string, "proposal_source": string, "ready": bool}
//
// 缺位时 ready=false 透传，节点体按防御分支处置。
func ConfirmInputs() state.Transformer {
	return func(tr state.ReadableStateLike) map[string]any {
		proposal, src, ok := ProbeProposal(tr)
		return map[string]any{
			"proposal":        proposal,
			"proposal_source": string(src),
			"ready":           ok,
		}
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadNodeState 读单节点命名空间的 diagnosis_state。
// 键形态（真实链校准实证 TestConfirmInputs_RealChain）：engine 在 transformer
// 视图里对 Get(nodeID) 直接返回节点 outputs 单层平铺（{diagnosis_state: {...}}），
// 无 SetOutputs 落库期的双层嵌套——引擎 preInvoke 取数链已解包。
func loadNodeState(tr state.ReadableStateLike, src diagstate.DiagnosisScope) *diagstate.DiagnosisState {
	nodeID := scopeNodeID[src]
	if nodeID == "" {
		return nil
	}
	outs, ok := tr.Get(state.StringKey(nodeID)).(map[string]any)
	if !ok {
		return nil
	}
	stRaw, ok := outs[diagstate.StateKey()]
	if !ok {
		return nil
	}
	// 双形态：内存直传为强类型指针（进程内 io_state 深拷贝保留结构体）；
	// checkpoint JSON 往返后退化为 map（Serialize 惯例，diagnosis_state.go 注记）
	if stPtr, ok := stRaw.(*diagstate.DiagnosisState); ok {
		return stPtr
	}
	stMap, ok := stRaw.(map[string]any)
	if !ok {
		return nil
	}
	return diagstate.FromMap(stMap)
}
