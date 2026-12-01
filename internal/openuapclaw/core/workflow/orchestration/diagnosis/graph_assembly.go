package diagnosis

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	flow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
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
// 拓扑（spec §4.2）：intent →（主流边）kbsearch_history →（条件边）{
// business | settle 占位 }；kbsearch_business →（条件边）{ settle 占位 }。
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
			"diagnosis_state": "${" + NodeIntent + ".diagnosis_state}",
			"ready":           "${" + NodeIntent + ".ready}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	w.AddWorkflowComp(NodeKBSearchBusiness,
		kbsearch.NewBusinessKBSearchNode(cfg, businessDeps, guidanceRt, rewrite),
		nil, map[string]any{
			"diagnosis_state": "${" + NodeKBSearchHistory + ".diagnosis_state}",
			"ready":           "${" + NodeKBSearchHistory + ".ready}",
		}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// ⤴️31.6 AgentNode 接回点（注释占位，spec 决议 2）
	// w.AddWorkflowComp(NodeAgent, agentNode, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
	// ⤴️31.7 ConfirmNode 接回点（注释占位；接回后 confirm 表项目标换 NodeConfirm）
	// w.AddWorkflowComp(NodeConfirm, confirmNode, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)

	// 终组件：settle 以 batch End 占位（缺位出口直达；31.8 SettleNode 替换组件本体，
	// confirm/agent 真节点入图后经其汇入）
	// 模板引用 proposal 输入变量（End comp outputs = {"response": 方案整段}
	// → 非流式 Invoke Result 平铺 → runner 映射单条 chat.final）
	endCfg, err := flow.NewEndConfig("{{response}}{{biz_response}}")
	if err != nil {
		return nil, fmt.Errorf("diagnosis assembly: end config: %w", err)
	}
	endComp, err := flow.NewEnd(endCfg)
	if err != nil {
		return nil, fmt.Errorf("diagnosis assembly: end comp: %w", err)
	}
	// settle 输入映射：history/business 两侧 proposal 均接入（用户拍板
	// 2026-12-14：缺位期两个 KB 命中产出都要有流出口，31.7 统一改回）。
	// 模板双变量拼接：未命中分支的变量值 nil → 单源跳过（end_comp.go
	// renderStreamLoop None 跳过语义）→ 拼接结果即命中方的 proposal。
	// [31.10 偏差登记 → IMPLEMENTATION_PLAN 31.7] 方案段流出口缺位期由
	// End 占位承载；31.7 ConfirmNode 接回后"先发文本段再发确认卡"由其代理。
	w.SetEndComp(NodeSettle, endComp, map[string]any{
		"response":     "${" + NodeKBSearchHistory + ".proposal}",
		"biz_response": "${" + NodeKBSearchBusiness + ".proposal}",
	}, nil, nil, nil, "batch", nil)

	// 边（spec §4.2）
	w.AddConnection([]string{"start"}, NodeIntent)
	w.AddConnection([]string{NodeIntent}, NodeKBSearchHistory) // 唯一主流边（决议 5）
	w.AddConditionalConnection(NodeKBSearchHistory, NewDiagnosisRouter(NodeKBSearchHistory))
	w.AddConditionalConnection(NodeKBSearchBusiness, NewDiagnosisRouter(NodeKBSearchBusiness))
	return w, nil
}
