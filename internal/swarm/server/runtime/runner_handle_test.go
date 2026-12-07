package runtime

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
)

// ──────────────────────────── 测试替身（注入缝） ────────────────────────────

// fakeWorkflowFactory Invoke 脚本化替身（LLM/图执行边界替身，真实链纪律允许）：
// 按脚本顺序返回预置 WorkflowOutput。
type fakeWorkflowFactory struct {
	outputs []*workflowbase.WorkflowOutput
	calls   int
	lastIn  any
	lastSes any
}

func (f *fakeWorkflowFactory) Invoke(ctx context.Context, inputs any,
	sess sessioninterfaces.SessionFacade, _ any, _ map[string]any) (any, error) {
	f.lastIn = inputs
	f.lastSes = sess
	if f.calls >= len(f.outputs) {
		return nil, errors.New("fake: 脚本耗尽")
	}
	out := f.outputs[f.calls]
	f.calls++
	return out, nil
}

// wfOf fake 工厂产 WorkflowInvoker（Invoke 缝替身只落注入缝）。
func wfOf(ff *fakeWorkflowFactory) WorkflowInvoker { return ff }

// recordingSink 记录下行事件（断言用）。
type recordingSink struct {
	events  []map[string]any
	history []map[string]any
}

func (s *recordingSink) WriteChunk(_, _ string, payload map[string]any, _ int, _ bool) bool {
	s.events = append(s.events, payload)
	return true
}
func (s *recordingSink) AppendHistory(sessionID string, record map[string]any) {
	// 真实 sink 语义镜像：历史记录携带会话寻址（AppendHistoryRecord 归一化）
	rec := map[string]any{"session_id": sessionID}
	for k, v := range record {
		rec[k] = v
	}
	s.history = append(s.history, rec)
}

// pendingOut 构造挂起输出（intent 卡 ask_user 交互帧）。
func pendingOut(reqID string) *workflowbase.WorkflowOutput {
	return &workflowbase.WorkflowOutput{
		State: workflowbase.WorkflowExecutionStateInputRequired,
		Result: []stream.Schema{stream.OutputSchema{
			Type: interaction.InteractionType,
			Payload: interaction.InteractionOutput{
				// 真实链契约：converter request_id = 交互 ID = 节点 executable ID
				//（pending.ComponentID 寻址锚点，与卡 ID 同源）
				ID:    "intent_node",
				Value: map[string]any{"request_id": "intent_node", "questions": []map[string]any{{"question": "q", "header": "h"}}},
			},
		}},
	}
}

// ──────────────────────────── 用例 ────────────────────────────

// TestHandleSend_首提 空库无 pending → ProblemInput 平铺 Invoke → 挂起
// → pending Save + ask_user 卡下行。
func TestHandleSend_首提(t *testing.T) {
	ff := &fakeWorkflowFactory{outputs: []*workflowbase.WorkflowOutput{pendingOut("r-1")}}
	r := &DiagnosisRunner{assemble: func() (WorkflowInvoker, error) { return wfOf(ff), nil }}
	sess := newRunnerTestSession()
	sink := &recordingSink{}
	r.sink = sink

	err := r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"title": "收不到消息", "query": "发送后无响应"})
	require.NoError(t, err)

	// Invoke 输入 = ProblemInput 平铺
	in, ok := ff.lastIn.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "收不到消息", in["title"])

	// ask_user 卡下行
	require.Len(t, sink.events, 1)
	assert.Equal(t, "chat.ask_user_question", sink.events[0]["event_type"])

	// pending 落 session state
	p := r.loadDiagnosisPending(sess)
	require.NotNil(t, p)
	assert.Equal(t, "intent_node", p.ComponentID)
}

// TestHandleSend_pending优先 [2026-12-16 方案A] pending 活跃时带 title 的载荷
// 不再拦截，一律并入特征恢复：query 优先、空则回落 title。
func TestHandleSend_pending优先(t *testing.T) {
	ff := &fakeWorkflowFactory{outputs: []*workflowbase.WorkflowOutput{
		pendingOut("r-1"), pendingOut("r-2"), pendingOut("r-3"),
	}}
	r := &DiagnosisRunner{assemble: func() (WorkflowInvoker, error) { return wfOf(ff), nil }}
	sess := newRunnerTestSession()
	sink := &recordingSink{}
	r.sink = sink

	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"title": "新问题", "query": "d"}))
	require.Equal(t, 1, ff.calls)

	// 带 title 的首提形态载荷 → 并入特征恢复（query 优先），Invoke 次数递增
	require.NoError(t, r.HandleSend(context.Background(), "req2", "ch", "sess-1", sess,
		map[string]any{"title": "再来一单", "query": "x"}))
	require.Equal(t, 2, ff.calls, "pending 优先：不再拦截，恢复续跑")
	ii, ok := ff.lastIn.(*interaction.InteractiveInput)
	require.True(t, ok)
	assert.Equal(t, "x", ii.UserInputs["intent_node"])

	// 仅 title 无 query → 恢复文本回落 title
	require.NoError(t, r.HandleSend(context.Background(), "req3", "ch", "sess-1", sess,
		map[string]any{"title": "只带标题"}))
	require.Equal(t, 3, ff.calls)
	ii, ok = ff.lastIn.(*interaction.InteractiveInput)
	require.True(t, ok)
	assert.Equal(t, "只带标题", ii.UserInputs["intent_node"])
}

// TestHandleSend_点卡恢复 answers 命中 pending → UserInputs 绑定组件恢复 →
// 续跑段 + 终态 Clear。
func TestHandleSend_点卡恢复(t *testing.T) {
	finalOut := &workflowbase.WorkflowOutput{
		State: workflowbase.WorkflowExecutionStateCompleted,
		Result: []stream.Schema{stream.OutputSchema{
			Type: "answer", Payload: map[string]any{"output": "确认收到，问题已解决", "result_type": "answer"},
		}},
	}
	ff := &fakeWorkflowFactory{outputs: []*workflowbase.WorkflowOutput{pendingOut("r-1"), finalOut}}
	r := &DiagnosisRunner{assemble: func() (WorkflowInvoker, error) { return wfOf(ff), nil }}
	sess := newRunnerTestSession()
	sink := &recordingSink{}
	r.sink = sink

	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"title": "t", "query": "d"}))
	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{
			"answers": []any{map[string]any{
				"question": "频率", "selected_options": []any{"偶发"},
			}},
			"source": "ask_user_interrupt", "request_id": "intent_node",
		}))

	// 恢复输入 = 主链归一化产物：UserInputs[交互ID] = {"answers": {...}} 包裹
	// （buildInteractiveInputFromAnswers AskUserRail 分支；形态①②包裹统一）
	ii, ok := ff.lastIn.(*interaction.InteractiveInput)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"answers": map[string]any{"频率": "偶发"}},
		ii.UserInputs["intent_node"])

	// 终态段下行 + pending 清除
	assert.Equal(t, "chat.final", sink.events[len(sink.events)-1]["event_type"])
	assert.Nil(t, r.loadDiagnosisPending(sess))
}

// TestHandleSend_裸文本恢复 无 pending 裸文本 → "没有进行中的诊断"提示；
// 有 pending 裸文本 → RawInputs 形态恢复（特征并入由图内归并）。
func TestHandleSend_裸文本恢复(t *testing.T) {
	suppOut := pendingOut("r-2")
	ff := &fakeWorkflowFactory{outputs: []*workflowbase.WorkflowOutput{pendingOut("r-1"), suppOut}}
	r := &DiagnosisRunner{assemble: func() (WorkflowInvoker, error) { return wfOf(ff), nil }}
	sess := newRunnerTestSession()
	sink := &recordingSink{}
	r.sink = sink

	// 无 pending 裸文本 → 提示帧
	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"query": "随便聊聊"}))
	last := sink.events[len(sink.events)-1]
	assert.Equal(t, "chat.error", last["event_type"])
	assert.Contains(t, fmt.Sprint(last["message"]), "没有进行中的诊断")

	// 首提挂起后裸文本 → UserInputs 绑定（react 同款：pending 可寻址，
	// 队列元素 string 由节点侧 string 分支消费）
	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"title": "t", "query": "d"}))
	require.NoError(t, r.HandleSend(context.Background(), "req", "ch", "sess-1", sess,
		map[string]any{"query": "补充特征：偶发"}))
	ii, ok := ff.lastIn.(*interaction.InteractiveInput)
	require.True(t, ok)
	assert.Equal(t, "补充特征：偶发", ii.UserInputs["intent_node"])
}

// TestHandleSend_首提校验失败 title 缺失 → chat.error，不 Invoke。
func TestHandleSend_首提校验失败(t *testing.T) {
	ff := &fakeWorkflowFactory{}
	r := &DiagnosisRunner{assemble: func() (WorkflowInvoker, error) { return wfOf(ff), nil }}
	sink := &recordingSink{}
	r.sink = sink
	err := r.HandleSend(context.Background(), "req", "ch", "sess-2", newRunnerTestSession(),
		map[string]any{"query": "只有描述没标题"})
	require.NoError(t, err)
	assert.Equal(t, 0, ff.calls)
	assert.Equal(t, "chat.error", sink.events[0]["event_type"])
}
