//go:build integration

// 31.3 IntentNode 全链集成：真实 Workflow.Invoke 流程验证纯接收节点首跑即就绪
// 与跨节点 io_state 流转。2026-12-06 组件判定退役拍板后重写：intent 不再做
// 组件归属判定、不产出交互卡（挂起/恢复全链覆盖 ⤵ workflow_diagnosis_graph
// 套件 I2-I9——guidance/confirm 真实挂起恢复链）。链路真实面：workflow 图
// 编排 + pregel 引擎 + NodeSession 状态装载 + End 节点 diagnosis_state 流转。
package workflow_diagnosis_intent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	diagnosisintent "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/intent"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
)

// IntentNodeSuite 31.3 全链：Invoke 纯接收就绪 → End 节点流转。
type IntentNodeSuite struct {
	suite.Suite
}

func TestIntentNodeSuite(t *testing.T) {
	suite.Run(t, new(IntentNodeSuite))
}

// newIntentComp 规则路径节点（无视觉——collectFeatures 降级跳过）
func (s *IntentNodeSuite) newIntentComp() *diagnosisintent.IntentNode {
	cfg := diagstate.LoadWorkflowConfig("")
	return diagnosisintent.NewIntentNodeComponent(cfg, nil)
}

// buildWorkflow 装配 start → intent → end（End 引用 intent 产出 diagnosis_state，
// 实证跨节点 io_state 流转）
func (s *IntentNodeSuite) buildWorkflow(comp *diagnosisintent.IntentNode) *workflow.Workflow {
	w := workflow.NewWorkflow(nil)
	w.SetStartComp("start", flow.NewStart(), nil, nil, nil)

	// 起始输入直达：裸 ${field} dict schema（对齐上游 E2E 惯例；裸引用从
	// io_state 顶层解析首轮 CommitUserInputs 平铺入参，31.9 E10 对齐勘误）
	w.AddWorkflowComp("intent", comp, nil, map[string]any{
		"title":       "${title}",
		"description": "${description}",
		"attachments": "${attachments}",
		"problem_id":  "${problem_id}",
	}, nil, nil, nil, nil, 0, -1.0, nil, nil)
	endCfg, err := flow.NewEndConfig("comp_flow:{{final_state}}")
	s.Require().NoError(err)
	end, err := flow.NewEnd(endCfg)
	s.Require().NoError(err)
	w.SetEndComp("end", end, map[string]any{"final_state": "${intent.diagnosis_state}"}, nil, nil, nil, "batch", nil)
	w.AddConnection([]string{"start"}, "intent")
	w.AddConnection([]string{"intent"}, "end")
	return w
}

func (s *IntentNodeSuite) wfInput() map[string]any {
	return map[string]any{
		"title":       "收不到消息",
		"description": "发送消息后无任何响应",
	}
}

// endResponse 提取 End 节点渲染响应（response=模板对 final_state 的 %v 渲染，
// DiagnosisState 指针的字段值以文本形态出现——io_state 跨节点流转标志物）。
func (s *IntentNodeSuite) endResponse(wo *workflowbase.WorkflowOutput) string {
	result, ok := wo.Result.(map[string]any)
	s.Require().True(ok, "End Result 应为 map，got %T", wo.Result)
	resp, ok := result["response"].(string)
	s.Require().True(ok, "response 应为 string: %T", result["response"])
	return resp
}

// TestIntentNode_首跑即就绪_End流转 纯接收契约（2026-12-06 组件判定退役）：
// 无组件归属判定、无交互卡——首跑直接 Completed，diagnosis_state（Symptom/
// 原始输入）经 io_state 流转到 End 真实执行（response 含字段值实证）。
func (s *IntentNodeSuite) TestIntentNode_首跑即就绪_End流转() {
	w := s.buildWorkflow(s.newIntentComp())
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	ctx := context.Background()

	out, err := w.Invoke(ctx, s.wfInput(), sess, nil, nil)
	s.Require().NoError(err)
	wo, ok := out.(*workflowbase.WorkflowOutput)
	s.Require().True(ok)
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, wo.State, "纯接收首跑应直接完成")

	resp := s.endResponse(wo)
	s.Contains(resp, "comp_flow:", "End 模板渲染前缀")
	// Symptom 合成与原始输入随状态链流转到 End（spec §3 第 2 条 + 31.8）
	s.Contains(resp, "收不到消息")
	s.Contains(resp, "发送消息后无任何响应")
}

// TestIntentNode_入参全字段流转 problem_id 经 ${problem_id} 映射入 ProblemInput
// 并随状态链流转到 End（起始输入直达链 + Input 携带的流转实证）。
func (s *IntentNodeSuite) TestIntentNode_入参全字段流转() {
	w := s.buildWorkflow(s.newIntentComp())
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	ctx := context.Background()

	input := s.wfInput()
	input["problem_id"] = "it-intent-flow"
	out, err := w.Invoke(ctx, input, sess, nil, nil)
	s.Require().NoError(err)
	wo := out.(*workflowbase.WorkflowOutput)
	s.Require().Equal(workflowbase.WorkflowExecutionStateCompleted, wo.State)

	resp := s.endResponse(wo)
	s.Contains(resp, "it-intent-flow", "problem_id 应随 ProblemInput 流转到 End")
	s.Contains(resp, "收不到消息")
}
