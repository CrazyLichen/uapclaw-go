package diagnosis

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	flow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/intent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/agent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/settle"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDiagnosisWorkflow 构造诊断工作流图（31.9 spec §4.1；可重入：每次调用产
// 全新 Workflow 实例，会话态在 checkpointer 不在图实例——跨 Invoke 恢复由
// 调用方重新构造后 Invoke）。
//
//	// w.AddWorkflowComp(NodeAgent,   /* ⤴️31.6 AgentNode 接回 */ ...)
//	// settle：31.8 SettleNode 已接回（终组件本体；无下游边）
//
// 拓扑（spec §4.2，31.7/31.8 接回）：intent →（主流边）kbsearch_history →（条件边）
// { business | confirm }；kbsearch_business →（条件边）{ agent | confirm }；
// agent →（固定单边）confirm；confirm →（条件边）{ settle | 退回源节点（环）}；
// settle 终组件。
func NewDiagnosisWorkflow(cfg *diagstate.WorkflowConfig,
	historyDeps, businessDeps kbsearch.RetrievalDeps, guidanceRt *guidance.GuidanceRuntime,
	rewrite kbsearch.QueryRewriteFunc, settleDeps *settle.Deps,
	classifier *confirm.IntentClassifier, agentDeps *agent.Deps,
	polishRt *kbsearch.PolishRuntime) (*workflow.Workflow, error) {
	if cfg == nil {
		return nil, fmt.Errorf("diagnosis assembly: workflow config is nil")
	}
	if agentDeps == nil {
		return nil, fmt.Errorf("diagnosis assembly: agent deps nil")
	}
	w := workflow.NewWorkflow(nil) // DBG-REVERT-CHECK

	// 节点注册（真实三节点；vision extractor 本批 nil 降级——31.10 装配侧注入）。
	// start 流式起点中转（恢复重放防应答串扰）+ intent 裸引用 dict schema
	//（对齐上游 E2E 惯例 tests/system_tests/workflow/test_real_workflow.py：
	// 裸 ${field} 从 io_state 顶层解析首轮 CommitUserInputs 平铺入参；
	// 恢复 Invoke 走 InteractiveInput 分支不重写 DEFAULT 键，重放稳定）
	w.SetStartComp("start", flow.NewStart(), nil, nil, nil)
	w.AddWorkflowComp(NodeIntent,
		intent.NewIntentNodeComponent(cfg, nil),
		nil, map[string]any{
			"title":       "${title}",
			"description": "${description}",
			"attachments": "${attachments}",
			"problem_id":  "${problem_id}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// 检索节点 inputs 经 ${src.field} 显式映射承接上游 diagnosis_state
	//（31.5b 起 intent 不再输出 ready 键——下游消费面收敛到 diagnosis_state）——裸 AddConnection 不透传节点 outputs）
	historyNode := kbsearch.NewHistoryKBSearchNode(cfg, historyDeps, guidanceRt, rewrite)
	historyNode.SetPolish(polishRt) // 31.5y 结论润色（nil = 确定性路径零变更）
	w.AddWorkflowComp(NodeKBSearchHistory,
		historyNode,
		nil, map[string]any{
			"diagnosis_state": "${" + NodeIntent + ".diagnosis_state}",
			// 31.7b：confirm 退回重入态显式映射（confirm 未完成时为空——
			// kbsearch loadOrCreateState 按 PhaseBackKb 优先消费；intent 的
			// diagnosis_state 是首轮快照，confirm 并入的 Extras 不经此不可达）
			"confirm_state": "${" + NodeConfirm + ".diagnosis_state}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	businessNode := kbsearch.NewBusinessKBSearchNode(cfg, businessDeps, guidanceRt, rewrite)
	businessNode.SetPolish(polishRt)
	w.AddWorkflowComp(NodeKBSearchBusiness,
		businessNode,
		nil, map[string]any{
			"diagnosis_state": "${" + NodeKBSearchHistory + ".diagnosis_state}",
			"confirm_state":   "${" + NodeConfirm + ".diagnosis_state}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// ConfirmNode 真节点（31.7 接回）：inputsSchema 走 transformer 轨统一取数
	//（ConfirmInputs 深度序探测，非 dict 多键轨——spec 31.7 §2.1 偏差 D-1）；
	// classifier nil 降级（恒兜底 unresolved_supplement），真实模型接线 ⤴️31.12
	w.AddWorkflowComp(NodeConfirm, confirm.NewConfirmNode(cfg, classifier),
		nil, confirm.ConfirmInputs(), nil, nil, nil, nil, 0, -1.0, nil, nil)
	// AgentNode 真节点（31.6 接回）：harness DeepAgent 完整装配注入
	//（BuildAgent/BuildInputs 生产实现在 server 侧 diagnosis_assembly——
	// 依赖注入面与 kbsearch rewrite 同构）；结论经 answer 帧捕获 + confirm
	// 单边出口。
	// inputsSchema 裸 "${diagnosis_state}"：多源入口（business 无果放行 /
	// confirm 未解决退回）——引擎 postInvoke 自动把最新节点 outputs 平铺
	// io_state 顶层（决议 22），裸引用取最新流转值（KReal4 实证缺此映射
	// agent 拿到空 state——History/附件全丢）
	w.AddWorkflowComp(NodeAgent, agent.NewAgentNode(*agentDeps),
		nil, agent.AgentInputs(), nil, nil, nil, nil, 0, -1.0, nil, nil)

	// 终组件：31.8 SettleNode 本体（唯一系统库写入口；表驱动落库见 settle 包）。
	// 经 SetEndComp 注册——End 标记承载流式结束哨兵语义（普通 comp 无终态帧，
	// runner 流式收尾挂死实测）；responseMode=batch → invoke 能力。
	// inputs 经 diagnosis_state 链式承接 confirm 最新态
	//（${confirm.diagnosis_state}；确认解决应答触发——spec 31.8 §5.5）
	w.SetEndComp(NodeSettle, settle.NewSettleNodeComponent(settleDeps),
		map[string]any{"diagnosis_state": "${" + NodeConfirm + ".diagnosis_state}"},
		nil, nil, nil, "batch", nil)

	// 边（spec §4.2）
	w.AddConnection([]string{"start"}, NodeIntent)
	w.AddConnection([]string{NodeIntent}, NodeKBSearchHistory) // 唯一主流边（决议 5）
	w.AddConnection([]string{NodeAgent}, NodeConfirm)          // agent 结论 → confirm（31.6 固定单边）
	w.AddConditionalConnection(NodeKBSearchHistory, NewDiagnosisRouter(NodeKBSearchHistory))
	w.AddConditionalConnection(NodeKBSearchBusiness, NewDiagnosisRouter(NodeKBSearchBusiness))
	// confirm 条件边（31.7）：confirmed→settle / 其余按 ProposalSource 退回源节点
	w.AddConditionalConnection(NodeConfirm, confirm.NewConfirmRouter())
	return w, nil
}
