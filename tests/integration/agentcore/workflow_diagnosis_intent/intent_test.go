//go:build integration

// 31.3 IntentNode 全链集成：真实 Workflow.Invoke 流程验证中断可感知与恢复可重放
// （用户要求 2026-11-30）。纯规则路径（无 LLM 网络边界——视觉/漏斗③为降级跳过），
// 链路真实面：workflow 图编排 + pregel 引擎 + NodeSession/interaction 挂起 +
// checkpointer 恢复路由 + io_state 跨节点流转。
package workflow_diagnosis_intent

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	diagnosisintent "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/intent"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
)

// IntentNodeSuite 31.3 全链：Invoke 挂起 → InteractiveInput 恢复 → 下游流转。
type IntentNodeSuite struct {
	suite.Suite
}

func TestIntentNodeSuite(t *testing.T) {
	suite.Run(t, new(IntentNodeSuite))
}

// newIntentComp 规则路径节点（无视觉无漏斗——漏斗①别名匹配可用）
func (s *IntentNodeSuite) newIntentComp() *diagnosisintent.IntentNode {
	cfg := diagstate.LoadWorkflowConfig("")
	cfg.Components = []diagstate.ComponentConfig{
		{Name: "推送服务", Aliases: []string{"push"}, Description: "推送下发"},
		{Name: "消息服务", Description: "即时消息"},
	}
	return diagnosisintent.NewIntentNodeComponent(cfg, nil, nil)
}

// buildWorkflow 装配 start → intent → end（End 引用 intent 产出 diagnosis_state，
// 实证跨节点 io_state 流转；31.5b 决议 6：ready 键删除，流转实证以 state 内
// Features.Component 值为标志物）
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

// interactionFrame 提取 INTERACTION 帧载荷（questioner 套件同款）
func (s *IntentNodeSuite) interactionFrame(wo *workflowbase.WorkflowOutput) interaction.InteractionOutput {
	chunks, ok := wo.Result.([]stream.Schema)
	s.Require().True(ok, "Result 应为 Schema 列表，got %T", wo.Result)
	for _, c := range chunks {
		if sc, isSchema := c.(stream.OutputSchema); isSchema && sc.Type == interaction.InteractionType {
			if io, isIO := sc.Payload.(interaction.InteractionOutput); isIO {
				return io
			}
		}
	}
	s.Require().Fail("Result 应含 INTERACTION 帧: %v", wo.Result)
	return interaction.InteractionOutput{}
}

func (s *IntentNodeSuite) wfInput() map[string]any {
	return map[string]any{
		"title":       "收不到消息",
		"description": "发送消息后无任何响应",
	}
}

// TestIntentNode_中断恢复端到端_文本直答 首跑挂起（卡形态契约断言）→
// string 形态 InteractiveInput 恢复（漏斗①别名命中）→ 就绪 → End 节点流转。
func (s *IntentNodeSuite) TestIntentNode_中断恢复端到端_文本直答() {
	w := s.buildWorkflow(s.newIntentComp())
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	ctx := context.Background()

	// ---- 首跑：缺组件 → INPUT_REQUIRED ----
	out, err := w.Invoke(ctx, s.wfInput(), sess, nil, nil)
	s.Require().NoError(err)
	wo, ok := out.(*workflowbase.WorkflowOutput)
	s.Require().True(ok)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, wo.State)

	// 卡形态契约：questions[0].options 为 [{label, description}] map（converter
	// 契约 helpers.go:282-291——字符串选项会被丢弃）；Other 由 converter 内建
	io := s.interactionFrame(wo)
	card, ok := io.Value.(map[string]any)
	s.Require().True(ok, "卡应为 map: %T", io.Value)
	qs := card["questions"].([]map[string]any)
	s.Require().Len(qs, 1)
	opts := qs[0]["options"].([]map[string]any)
	s.Require().Len(opts, 2)
	s.Equal("推送服务", opts[0]["label"])
	s.Equal("推送下发", opts[0]["description"])
	s.Equal("消息服务", opts[1]["label"])
	s.NotContains(qs[0], "custom_input", "custom_input 非 converter 契约字段")

	// ---- 恢复：string 形态应答（文本直答链，漏斗①别名命中）----
	ii, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	s.Require().NoError(ii.Update("intent", "push"))
	out2, err := w.Invoke(ctx, ii, sess, nil, nil)
	s.Require().NoError(err)
	wo2, ok := out2.(*workflowbase.WorkflowOutput)
	s.Require().True(ok)
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, wo2.State, "恢复后应完成")
	// 下游 End 真实执行：组件值经 diagnosis_state io_state 流转到 End（跨节点流转实证）
	s.Contains(fmt.Sprintf("%v", wo2.Result), "推送服务")
}

// TestIntentNode_中断恢复端到端_点卡Map 点卡 map 形态恢复（runtime
// buildInteractiveInputFromAnswers 产出形态）→ 同链就绪。
func (s *IntentNodeSuite) TestIntentNode_中断恢复端到端_点卡Map() {
	w := s.buildWorkflow(s.newIntentComp())
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	ctx := context.Background()

	out, err := w.Invoke(ctx, s.wfInput(), sess, nil, nil)
	s.Require().NoError(err)
	wo := out.(*workflowbase.WorkflowOutput)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, wo.State)

	// 点卡应答：answers dict（questionText → 选项），Update 按节点 ID 寻址
	ii, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	s.Require().NoError(ii.Update("intent", map[string]any{
		"answers": map[string]any{
			"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务",
		},
	}))
	out2, err := w.Invoke(ctx, ii, sess, nil, nil)
	s.Require().NoError(err)
	wo2 := out2.(*workflowbase.WorkflowOutput)
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, wo2.State)
	s.Contains(fmt.Sprintf("%v", wo2.Result), "推送服务")
}

// TestIntentNode_恢复自由文本再挂起 文本直答不命中组件 → 并入 Extras →
// 再挂起（rounds 累加）→ 超限放行（ready=false 仍流转到 End）。
func (s *IntentNodeSuite) TestIntentNode_恢复自由文本再挂起与超限放行() {
	w := s.buildWorkflow(s.newIntentComp())
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	ctx := context.Background()

	// 首跑挂起
	out, err := w.Invoke(ctx, s.wfInput(), sess, nil, nil)
	s.Require().NoError(err)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.(*workflowbase.WorkflowOutput).State)

	// 第 1 恢复：自由文本 → Extras → 再挂起
	ii, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	s.Require().NoError(ii.Update("intent", "高峰期才出现"))
	out2, err := w.Invoke(ctx, ii, sess, nil, nil)
	s.Require().NoError(err)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.(*workflowbase.WorkflowOutput).State)

	// 第 2 恢复：仍自由文本 → 超限（默认 2 轮）→ 放行（组件未归属）→ End 流转
	ii2, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	s.Require().NoError(ii2.Update("intent", "每次都超时"))
	out3, err := w.Invoke(ctx, ii2, sess, nil, nil)
	s.Require().NoError(err)
	wo3 := out3.(*workflowbase.WorkflowOutput)
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, wo3.State, "超限应放行完成")
	// 31.5b 决议 6：ready 键删除——超限放行的实证=组件未归属（state 无"推送服务"）
	s.NotContains(fmt.Sprintf("%v", wo3.Result), "推送服务")
}
