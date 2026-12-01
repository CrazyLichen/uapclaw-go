package diagnosis

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	flow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/intent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDiagnosisWorkflow 构造诊断工作流图（31.9 spec §4.1；可重入：每次调用产
// 全新 Workflow 实例，会话态在 checkpointer 不在图实例——跨 Invoke 恢复由
// 调用方重新构造后 Invoke）。缺位节点注释占位（spec 决议 1）：
//
//	// w.AddWorkflowComp(NodeAgent,   /* ⤴️31.6 AgentNode 接回 */ ...)
//	// w.AddWorkflowComp(NodeConfirm, /* ⤴️31.7 ConfirmNode 接回 */ ...)
//	// settle 以 flow.End 占位承载终组件（31.8 SettleNode 实施时替换组件本体）
//
// 拓扑（spec §4.2，31.7 接回）：intent →（主流边）kbsearch_history →（条件边）
// { business | confirm }；kbsearch_business →（条件边）{ confirm | settle 占位 }；
// confirm →（条件边）{ settle | 退回源节点（环）}。
func NewDiagnosisWorkflow(cfg *diagstate.WorkflowConfig, funnel *intent.FunnelRuntime,
	historyDeps, businessDeps kbsearch.RetrievalDeps, guidanceRt *guidance.GuidanceRuntime,
	rewrite kbsearch.QueryRewriteFunc) (*workflow.Workflow, error) {
	if cfg == nil {
		return nil, fmt.Errorf("diagnosis assembly: workflow config is nil")
	}
	w := workflow.NewWorkflow(nil) // DBG-REVERT-CHECK

	// 节点注册（真实三节点；vision extractor 本批 nil 降级——31.10 装配侧注入）。
	// start 流式起点中转（恢复重放防应答串扰）+ intent 裸引用 dict schema
	//（对齐上游 E2E 惯例 tests/system_tests/workflow/test_real_workflow.py：
	// 裸 ${field} 从 io_state 顶层解析首轮 CommitUserInputs 平铺入参；
	// 恢复 Invoke 走 InteractiveInput 分支不重写 DEFAULT 键，重放稳定）
	w.SetStartComp("start", flow.NewStart(), nil, nil, nil)
	w.AddWorkflowComp(NodeIntent,
		intent.NewIntentNodeComponent(cfg, nil, funnel),
		nil, map[string]any{
			"title":       "${title}",
			"description": "${description}",
			"attachments": "${attachments}",
			"problem_id":  "${problem_id}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// 检索节点 inputs 经 ${src.field} 显式映射承接上游 diagnosis_state
	//（intent 套件 End 节点 ${intent.ready} 同款——裸 AddConnection 不透传节点 outputs）
	w.AddWorkflowComp(NodeKBSearchHistory,
		kbsearch.NewHistoryKBSearchNode(cfg, historyDeps, guidanceRt, rewrite),
		nil, map[string]any{
			"diagnosis_state":  "${" + NodeIntent + ".diagnosis_state}",
			"ready":            "${" + NodeIntent + ".ready}",
			"confirm_feedback": "${" + NodeConfirm + ".feedback}", // 31.7：confirm 未解决退回（首跑 nil）
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	w.AddWorkflowComp(NodeKBSearchBusiness,
		kbsearch.NewBusinessKBSearchNode(cfg, businessDeps, guidanceRt, rewrite),
		nil, map[string]any{
			"diagnosis_state":  "${" + NodeKBSearchHistory + ".diagnosis_state}",
			"ready":            "${" + NodeKBSearchHistory + ".ready}",
			"confirm_feedback": "${" + NodeConfirm + ".feedback}", // 31.7：confirm 未解决退回（首跑 nil）
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// ConfirmNode 真节点（31.7 接回）：inputsSchema 走 transformer 轨统一取数
	//（ConfirmInputs 深度序探测，非 dict 多键轨——spec 31.7 §2.1 偏差 D-1）；
	// classifier nil 降级（恒兜底 unresolved_supplement），真实模型接线 ⤴️31.12
	w.AddWorkflowComp(NodeConfirm, confirm.NewConfirmNode(cfg, nil),
		nil, confirm.ConfirmInputs(), nil, nil, nil, nil, 0, -1.0, nil, nil)
	// ⤴️31.6 AgentNode 接回点（注释占位，spec 决议 2）
	// w.AddWorkflowComp(NodeAgent, agentNode, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)

	// 终组件：settle 以 batch End 占位（缺位出口直达；31.8 SettleNode 替换组件本体，
	// confirm/agent 真节点入图后经其汇入）
	// 模板引用 proposal 输入变量（End comp outputs = {"response": 方案整段}
	// → 非流式 Invoke Result 平铺 → runner 映射单条 chat.final）
	// settle End 占位（31.7 接回更新）：方案段流出口已由 ConfirmNode WriteStream
	// 代理（spec 31.7 §8 拆除 1/2）——占位模板置空、inputs 置 nil，终态返回
	// 不再携带文本（防 confirm 结论重复外发）；31.8 SettleNode 实施时替换本体。
	// 模板保留 {{response}} 变量引用但 inputs 置 nil——End 校验拒绝空模板
	//（100010），无映射变量渲染为空（renderStreamLoop None 跳过语义），终态零文本
	endCfg, err := flow.NewEndConfig("{{response}}")
	if err != nil {
		return nil, fmt.Errorf("diagnosis assembly: end config: %w", err)
	}
	endComp, err := flow.NewEnd(endCfg)
	if err != nil {
		return nil, fmt.Errorf("diagnosis assembly: end comp: %w", err)
	}
	w.SetEndComp(NodeSettle, endComp, nil, nil, nil, nil, "batch", nil)

	// 边（spec §4.2）
	w.AddConnection([]string{"start"}, NodeIntent)
	w.AddConnection([]string{NodeIntent}, NodeKBSearchHistory) // 唯一主流边（决议 5）
	w.AddConditionalConnection(NodeKBSearchHistory, NewDiagnosisRouter(NodeKBSearchHistory))
	w.AddConditionalConnection(NodeKBSearchBusiness, NewDiagnosisRouter(NodeKBSearchBusiness))
	// confirm 条件边（31.7）：confirmed→settle / 其余按 ProposalSource 退回源节点
	w.AddConditionalConnection(NodeConfirm, confirm.NewConfirmRouter())
	return w, nil
}
