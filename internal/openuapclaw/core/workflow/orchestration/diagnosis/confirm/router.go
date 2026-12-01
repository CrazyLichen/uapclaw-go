package confirm

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// 表项目标节点 id（graph_router.go NodeXxx 同值；本包本地常量避免成环）
const (
	NodeSettle           = "settle"
	NodeKBSearchHistory  = "kbsearch_history"
	NodeKBSearchBusiness = "kbsearch_business"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ConfirmRouter confirm 条件边路由（两行表，spec 31.7 §4）：
//
//	confirmed → settle
//	其余（未解决/补充语义）→ 按 back_source（ProposalSource）退回来源节点
//
// 不感知 scope 状态机、无轮数闸门（用户拍板）；未知来源降级 settle 宁降级
// 不误路由（DiagnosisRouter 既有惯例）。
type ConfirmRouter struct {
	// session 工作流会话（SetSession 捕获，Select 读 outputs）
	session session.InnerSession
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewConfirmRouter 构造（表内 agent 目标 ⤴️31.6 接回时补——本批未知来源降级 settle）。
func NewConfirmRouter() *ConfirmRouter { return &ConfirmRouter{} }

// SetSession 注入工作流会话（branchRouterLike 结构面，构图期调用）。
func (r *ConfirmRouter) SetSession(sess session.InnerSession) error {
	if sess == nil {
		return fmt.Errorf("confirm router: session is nil")
	}
	r.session = sess
	return nil
}

// AllTargets 目标全集（branchRouterLike 结构面）。
func (r *ConfirmRouter) AllTargets() map[string]struct{} {
	return map[string]struct{}{
		NodeSettle:           {},
		NodeKBSearchHistory:  {},
		NodeKBSearchBusiness: {},
	}
}

// Select 条件路由（graph.Router = pregel.Selector）：读 confirm outputs 的
// action 两分；back 按 back_source 查退回表；未知来源 Warn + settle 降级。
func (r *ConfirmRouter) Select(_ context.Context, _ any) ([]string, error) {
	wfState, ok := r.session.State().(state.WorkflowState)
	if !ok {
		return nil, fmt.Errorf("confirm router: session state is not WorkflowState")
	}
	outs, _ := wfState.GetOutputs(NodeID).(map[string]any)
	action, _ := outs["action"].(string)
	switch action {
	case ActionOutSettle:
		return []string{NodeSettle}, nil
	case ActionOutBack:
		backSource, _ := outs["back_source"].(string)
		switch diagstate.DiagnosisScope(backSource) {
		case diagstate.ScopeHistory:
			return []string{NodeKBSearchHistory}, nil
		case diagstate.ScopeBusiness:
			return []string{NodeKBSearchBusiness}, nil
		case diagstate.ScopeAgent:
			// agent 节点 ⤴️31.6 接回；本批缺位降级 settle（宁降级不误路由）
			logger.Warn(logComponentConfirm).
				Str("back_source", backSource).
				Msg("confirm router: agent back-target not assembled, fall through to settle")
			return []string{NodeSettle}, nil
		default:
			logger.Warn(logComponentConfirm).
				Str("back_source", backSource).
				Msg("confirm router: unknown back source, fall through to settle")
			return []string{NodeSettle}, nil
		}
	default:
		logger.Warn(logComponentConfirm).
			Str("action", action).
			Msg("confirm router: unknown action, fall through to settle")
		return []string{NodeSettle}, nil
	}
}

var _ graph.Router = (*ConfirmRouter)(nil)
