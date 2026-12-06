package diagnosis

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisRouter 诊断图条件边路由（31.9 spec §4.2；branchRouterLike 结构面
// SetSession/AllTargets/Select 三方法——构图期经 AddConditionalConnection 注入
// 工作流会话，Select 读源节点 outputs["action"] 查表，state 恒 nil 不读，
// 8.19 BranchRouter 同款先例）。缺位动作表项目标 = settle 终组件占位（边界出口，
// spec 决议 2：不报错不伪造节点行为；节点接回后表项换真节点 id 零改边）。
type DiagnosisRouter struct {
	// src 源节点 id（读其 outputs）
	src string
	// targets action → 目标节点表；缺位动作表项值为 ""（END）
	targets map[string]string
	// session 构图期注入的工作流会话（读节点 outputs 用）
	session session.InnerSession
	// unserviced 缺位动作集（表项目标为终组件占位；Select 时记 Info）
	unserviced map[string]bool
}

// ──────────────────────────── 常量 ────────────────────────────

// 诊断图节点 id（引擎寻址层 UserInputs[nodeID] 的 key，与挂起帧
// InteractionOutput.ID 一致；装配与路由两侧共用）。
const (
	// DiagnosisWorkflowID 诊断工作流稳定卡 ID（31.10 实证：图侧 checkpoint
	// 以 (sessionID, workflowID) 寻址——uuid 卡 ID 随重建实例漂移会令
	// 跨 Invoke 恢复失败；可重入语义依赖此稳定 ID）
	DiagnosisWorkflowID = "problem_diagnosis_workflow"
	// NodeIntent 就绪判定节点
	NodeIntent = "intent"
	// NodeKBSearchHistory 历史知识库检索节点
	NodeKBSearchHistory = "kbsearch_history"
	// NodeKBSearchBusiness 业务知识库检索节点
	NodeKBSearchBusiness = "kbsearch_business"
	// NodeAgent 诊断 Agent 节点（31.6 接回）
	NodeAgent = "agent"
	// NodeConfirm 确认节点（⤴️31.7 缺位）
	NodeConfirm = "confirm"
	// NodeSettle 沉淀节点（⤴️31.8；本批以 flow.End 占位承载终组件）
	NodeSettle = "settle"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDiagnosisRouter 构造源节点路由器（history 源含 upgrade_business→business
// 表项；business 源无升级项）。缺位动作（confirm/agent 系）表项目标 = settle
// 终组件占位（flow.End no-op）——引擎层条件边空目标会报 112104，边界出口以
// 「直达终组件」承载（spec 决议 2 落地形态；31.6/31.7 接回时表项换真节点 id，
// 零改边）。
func NewDiagnosisRouter(src string) *DiagnosisRouter {
	targets := map[string]string{
		kbsearch.ActionOutConfirm: NodeConfirm, // confirm 真节点（31.7 接回）
		kbsearch.ActionOutAgent:   NodeAgent,   // agent 真节点（31.6 接回）
	}
	unserviced := map[string]bool{}
	if src == NodeKBSearchHistory {
		targets[kbsearch.ActionOutUpgradeBusiness] = NodeKBSearchBusiness
	}
	return &DiagnosisRouter{src: src, targets: targets, unserviced: unserviced}
}

// SetSession 注入工作流会话（branchRouterLike 结构面，构图期调用）。
func (r *DiagnosisRouter) SetSession(sess session.InnerSession) error {
	if sess == nil {
		return fmt.Errorf("diagnosis router: session is nil")
	}
	r.session = sess
	return nil
}

// AllTargets 目标全集（branchRouterLike 结构面；缺位表项目标非空参与登记，
// Select 层负责产出空消息实现边界出口）。
func (r *DiagnosisRouter) AllTargets() map[string]struct{} {
	out := map[string]struct{}{}
	for _, t := range r.targets {
		if t != "" {
			out[t] = struct{}{}
		}
	}
	return out
}

// Select 条件路由（graph.Router = pregel.Selector）：读源节点 outputs 的
// action 查表；表项目标为缺位节点（未装配）时返回空目标 = 图边界出口 END
// 并记 Info；表外 action 记 Warn 后同样按缺位处理（宁降级不误路由）。
func (r *DiagnosisRouter) Select(_ context.Context, _ any) ([]string, error) {
	wfState, ok := r.session.State().(state.WorkflowState)
	if !ok {
		return nil, fmt.Errorf("diagnosis router: session state is not WorkflowState")
	}
	outs, _ := wfState.GetOutputs(r.src).(map[string]any)
	action, _ := outs["action"].(string)
	target, known := r.targets[action]
	if !known {
		logger.Warn(logger.ComponentAgentCore).
			Str("src", r.src).
			Str("action", action).
			Msg("diagnosis router: unknown action, fall through to end comp")
		return []string{NodeSettle}, nil
	}
	if r.unserviced[action] {
		logger.Info(logger.ComponentAgentCore).
			Str("src", r.src).
			Str("action", action).
			Str("target", target).
			Msg("diagnosis router: unserviced exit (node not assembled yet)")
	}
	logger.Info(logger.ComponentAgentCore).
		Str("src", r.src).
		Str("action", action).
		Str("target", target).
		Msg("diagnosis router: route decided")
	return []string{target}, nil
}
