package kbsearch

import (
	"encoding/json"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// kbsearchLoopState 节点私有循环态（spec 31.8 §3.3：不进共享 DiagnosisState——
// 仅 kbsearch 自身挂起恢复循环与 confirm 退回重入消费；JSON 往返纪律同款：
// comp state 经 checkpointer 后强类型退化为 map，存 Serialize 纯数据 map）。
type kbsearchLoopState struct {
	// RewrittenCore 改写后核心段（A1 拆字段：改写只触"表象+补充特征"，固定段
	// 每次从 MachineFindings 现拼；仅改写触发后非空——31.5b 精化改写范围）
	RewrittenCore string `json:"rewritten_core,omitempty"`
	// RecallCandidates 本轮召回候选（节点内挂起恢复循环消费，不跨节点）
	RecallCandidates []diagstate.RootCauseCandidate `json:"recall_candidates,omitempty"`
	// ProposedByScope 已提出方案的 doc_id 分桶（confirm 退回重入去重记忆）
	ProposedByScope map[string][]string `json:"proposed_by_scope,omitempty"`
	// ProposedDigest 已提出结论记录（confirm 退回重入感知键——首跑为空，
	// 有记录即退回重跑；31.8 决议 14：ConfirmAnswer 撤出共享 state）
	ProposedDigest bool `json:"proposed_digest,omitempty"`
	// SentRootCauses 已发过排查步骤卡的根因（31.5b 决议 1：逐根因确认循环防重）
	SentRootCauses []string `json:"sent_root_causes,omitempty"`
	// SentSymptoms 已弹过的表象选项（31.5b 决议 1：表象选择卡防重弹）
	SentSymptoms []string `json:"sent_symptoms,omitempty"`
	// LastCard 挂起卡快照（Phase=card_pending 时恢复重放复用此卡幂等重挂——
	// 跳过检索与 LLM 生成；消费成功后 Phase 清回，下次发卡覆盖）
	LastCard map[string]any `json:"last_card,omitempty"`
	// LastCardRoot 挂起卡对应根因（消费后归并/提交定位）
	LastCardRoot string `json:"last_card_root,omitempty"`
	// LastRes 表象卡挂起时的检索结果快照（锁定表象后从快照取该表象根因集
	// 走单表象流程——重放/恢复跳过检索）
	LastRes []common.RetrievalResult `json:"last_res,omitempty"`
	// ExtrasDigest 提案时刻的 Extras 指纹（spec 31.7b 决议 5：confirm 重入比对——
	// 未变=无新增补充走缓存快道；已变=真补充走重检索）
	ExtrasDigest string `json:"extras_digest,omitempty"`
	// LastConclusion 已提交结论缓存（spec 31.7b 决议 6：重放快道幂等重提交——
	// 零检索零改写零 LLM；两处提案点登记；重放出口须整结论复原，confirm/
	// settle 以 Conclusion 为消费载体）
	LastConclusion diagstate.DiagnosisConclusion `json:"last_conclusion,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Serialize 循环态序列化为纯数据 map（JSON 往返纪律，questioner 同款）。
func (l *kbsearchLoopState) Serialize() map[string]any {
	data, err := json.Marshal(l)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// ──────────────────────────── 常量 ────────────────────────────
// loopStateKey kbsearch 节点私有循环态键（comp state 命名空间，与 diagnosis_state 分立）
const loopStateKey = "kbsearch_loop_state"

// ──────────────────────────── 导出函数 ────────────────────────────
// FromLoopMap 从 comp state map 还原；形态不符返回零值态（调用方按新循环处理）。
func FromLoopMap(m map[string]any) *kbsearchLoopState {
	if m == nil {
		return &kbsearchLoopState{}
	}
	if inner, ok := m[loopStateKey].(map[string]any); ok {
		m = inner
	}
	l := &kbsearchLoopState{}
	data, err := json.Marshal(m)
	if err != nil {
		return l
	}
	_ = json.Unmarshal(data, l)
	return l
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// loadLoopState 读 comp state（缺失→零值态；键经 state.StringKey 包装）
func loadLoopState(sess *session.NodeSessionFacade) *kbsearchLoopState {
	if v, err := sess.GetState(state.StringKey(loopStateKey)); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			return FromLoopMap(m)
		}
	}
	return &kbsearchLoopState{}
}

// saveLoopState 写 comp state（挂起恢复可见；UpdateState 键=明文路径，
// GetState 经 state.StringKey 寻址——saveState 既有惯例同款）
func saveLoopState(sess *session.NodeSessionFacade, l *kbsearchLoopState) {
	sess.UpdateState(map[string]any{loopStateKey: l.Serialize()})
}

// extrasDigest Extras 指纹（spec 31.7b 决议 5：单分隔符拼接——判"有无新增"
// 足够，不需要哈希）
func extrasDigest(st *diagstate.DiagnosisState) string {
	if st == nil {
		return ""
	}
	return strings.Join(st.Features.Extras, "\x1f")
}

// composeQuery 现拼检索查询（31.8 决议 12/13：State 不携带查询，节点按章节
// 标签规则自拼——核心段优先取改写产物 RewrittenCore，否则 Symptom+Extras
// 标签段；固定段（错误码/堆栈/界面状态）每次从 MachineFindings 现拼，永不进改写）
func composeQuery(st *diagstate.DiagnosisState, loop *kbsearchLoopState) string {
	var parts []string
	add := func(s string) {
		if t := strings.TrimSpace(s); t != "" {
			parts = append(parts, t)
		}
	}
	// 核心段：改写产物优先，否则确定性合成
	if core := strings.TrimSpace(loop.RewrittenCore); core != "" {
		add(core)
	} else if st != nil {
		add(diagstate.SectionSymptom + st.Features.Symptom)
		add(diagstate.SectionExtras + strings.Join(st.Features.Extras, " "))
	}
	// 固定段：机器池事实（永不改写；空段不拼接——2026-12-06 用户拍板 2：
	// 值为空时不再产出"错误码："这类空标签段）
	if st != nil {
		if len(st.MachineFindings.ErrorCodes) > 0 {
			add(diagstate.SectionErrorCodes + strings.Join(st.MachineFindings.ErrorCodes, " "))
		}
		if len(st.MachineFindings.StackSnippets) > 0 {
			add(diagstate.SectionStack + strings.Join(st.MachineFindings.StackSnippets, " "))
		}
		if strings.TrimSpace(st.MachineFindings.UIState) != "" {
			add(diagstate.SectionUIState + st.MachineFindings.UIState)
		}
	}
	return strings.Join(parts, "\n")
}
