package settle

import (
	"context"
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// ActionOutSettleDone 沉淀完成出口动作（终组件无下游边；outputs 供 runner/测试断言）
const ActionOutSettleDone = "settle_done"

// ──────────────────────────── 结构体 ────────────────────────────

// SettleNode 沉淀节点（spec 31.8 §5；确认解决应答触发，唯一系统库写入口）。
// 节点体零 if/else 路径分支——落库动作全部由 settle_table 查表 + Deps.Archive
// 执行；abandon 不进本节点（router 层职责）。
type SettleNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	// deps 归档执行依赖（专用写入实例+注入缝；构造期注入具体类型）
	deps *Deps
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSettleNodeComponent 构造组件（InvokeFn 槽承载 Execute——8.17 基座同款；
// deps 允许含 nil 注入缝：Extract nil=降级、EvolveFn nil=跳过）。
func NewSettleNodeComponent(deps *Deps) *SettleNode {
	n := &SettleNode{deps: deps}
	n.InvokeFn = func(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade,
		_ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// Execute 节点执行体：状态装载（comp state 优先——kbsearch loadOrCreateState
// 同款纪律）→ Deps.Archive（查表落库）→ 返回 settle_done。
func (n *SettleNode) Execute(ctx context.Context, inputs map[string]any,
	sess *session.NodeSessionFacade) (map[string]any, error) {
	st := loadSettleState(sess, inputs)
	logger.Info(logComponentSettle).
		Str("session_id", sess.GetSessionID()).
		Str("node_id", sess.GetComponentID()).
		Str("source_scope", string(st.Conclusion.SourceScope)).
		Int("citations", len(st.Conclusion.Citations)).
		Int("guidance_rounds", st.GuidanceRounds).
		Msg("settle node entered: archive diagnosis case")
	if err := Archive(ctx, n.deps, st); err != nil {
		return nil, err
	}
	saveSettleState(sess, st)
	logger.Info(logComponentSettle).
		Str("session_id", sess.GetSessionID()).
		Str("source_scope", string(st.Conclusion.SourceScope)).
		Msg("settle node finished: diagnosis case archived")
	return map[string]any{"action": ActionOutSettleDone, "diagnosis_state": st}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadSettleState 状态装载：comp state 优先（挂起恢复重放防陈旧快照——kbsearch
// 同款）；缺失 → inputs["diagnosis_state"] 映射透传回落 → 空态防御。
func loadSettleState(sess *session.NodeSessionFacade, inputs map[string]any) *diagstate.DiagnosisState {
	if v, err := sess.GetState(state.StringKey(diagstate.StateKey())); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			if st := diagstate.FromMap(m); st != nil {
				return st
			}
		}
	}
	if raw, ok := inputs["diagnosis_state"]; ok && raw != nil {
		data, err := json.Marshal(raw)
		if err == nil {
			st := &diagstate.DiagnosisState{}
			if err := json.Unmarshal(data, st); err == nil {
				return st
			}
		}
	}
	return &diagstate.DiagnosisState{}
}

// saveSettleState 写 comp state（Serialize 纯数据 map，questioner 同款纪律）
func saveSettleState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
}
