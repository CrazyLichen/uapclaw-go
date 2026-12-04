package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
)

// ──────────────────────────── pending 存取 ────────────────────────────

// newRunnerTestSession 真实 session（禁替身——pending 存取走真实 session state 链）。
func newRunnerTestSession() *session.Session {
	return session.NewSession(session.WithEnvs(map[string]any{}))
}

// TestDiagnosisPending_SaveLoadClear 三态往返（类型断言命中路径）。
func TestDiagnosisPending_SaveLoadClear(t *testing.T) {
	r := &DiagnosisRunner{}
	sess := newRunnerTestSession()

	p := &diagstate.DiagnosisPendingState{
		InteractionPayload: map[string]any{"request_id": "r-9", "questions": []any{"q"}},
		ComponentID:        "kbsearch_history",
		InteractionType:    "chat.ask_user_question",
	}
	r.saveDiagnosisPending(sess, p)

	got := r.loadDiagnosisPending(sess)
	require.NotNil(t, got)
	assert.Equal(t, "kbsearch_history", got.ComponentID)
	assert.Equal(t, "chat.ask_user_question", got.InteractionType)
	assert.Equal(t, "r-9", got.InteractionPayload["request_id"])

	r.clearDiagnosisPending(sess)
	assert.Nil(t, r.loadDiagnosisPending(sess))
}

// TestDiagnosisPending_Load降级JSON重建 checkpoint 持久化往返把强类型指针降级为
// map（react 桥 loadInterruptionState 同款已知问题）——Load 走 JSON 重建路径。
func TestDiagnosisPending_Load降级JSON重建(t *testing.T) {
	r := &DiagnosisRunner{}
	sess := newRunnerTestSession()

	// 手动存降级形态（map 而非指针，模拟 checkpoint 往返后）
	sess.UpdateState(map[string]any{diagstate.DiagnosisPendingKey: map[string]any{
		"interaction_payload": map[string]any{"request_id": "r-x"},
		"component_id":        "confirm_node",
		"interaction_type":    "chat.ask_user_question",
	}})
	got := r.loadDiagnosisPending(sess)
	require.NotNil(t, got, "降级 map 应经 JSON 重建恢复")
	assert.Equal(t, "confirm_node", got.ComponentID)
}

// TestDiagnosisPending_Load无态 无 pending → nil。
func TestDiagnosisPending_Load无态(t *testing.T) {
	r := &DiagnosisRunner{}
	sess := newRunnerTestSession()
	assert.Nil(t, r.loadDiagnosisPending(sess))
}

// TestDiagnosisPending_键不撞react桥 诊断专用键与 react InterruptionKey 不同名。
func TestDiagnosisPending_键不撞react桥(t *testing.T) {
	r := &DiagnosisRunner{}
	sess := newRunnerTestSession()
	r.saveDiagnosisPending(sess, &diagstate.DiagnosisPendingState{
		ComponentID: "c1", InteractionType: "chat.ask_user_question",
		InteractionPayload: map[string]any{"request_id": "r"},
	})
	// react 桥键无值（诊断键不污染 react 桥空间）
	v, _ := sess.GetState(state.StringKey("interruption_state"))
	assert.Nil(t, v)
}

// ──────────────────────────── chunk 流→E2A 映射 ────────────────────────────

// TestConsumeStream_全协议映射 31.6：delta/answer/tool/reasoning 透传，
// answer → chat.final（ParseStreamChunk 同款映射）；EndNodeStream 特判已删。
func TestConsumeStream_全协议映射(t *testing.T) {
	chunks := []any{
		stream.OutputSchema{Type: "content_chunk", Payload: map[string]any{"content": "排查"}},
		stream.OutputSchema{Type: "tool_call", Payload: map[string]any{"tool_call": map[string]any{"name": "read_file"}}},
		stream.OutputSchema{Type: "llm_reasoning", Payload: map[string]any{"content": "思考"}},
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "命中方案：更换 TLS 证书并重启推送服务", "result_type": "answer"}},
		stream.TraceSchema{Type: "trace", Payload: "mid"}, // trace 吞掉
	}
	evs := consumeWorkflowChunkStream(chunks)
	require.Len(t, evs, 4)
	assert.Equal(t, "chat.delta", evs[0].EventType)
	assert.Equal(t, "排查", evs[0].Payload["content"])
	assert.Equal(t, "chat.tool_call", evs[1].EventType)
	assert.Equal(t, "chat.reasoning", evs[2].EventType)
	assert.Equal(t, "chat.final", evs[3].EventType)
	assert.Equal(t, "命中方案：更换 TLS 证书并重启推送服务", evs[3].Payload["content"])
}

// TestConsumeStream_每段一条final 31.6：两节点各一条 answer 帧 → 恰好两条 final；
// 中间 trace/空帧不外发。
func TestConsumeStream_每段一条final(t *testing.T) {
	chunks := []any{
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "方案A", "result_type": "answer"}},
		stream.TraceSchema{Type: "trace", Payload: "mid"},
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "方案B", "result_type": "answer"}},
	}
	evs := consumeWorkflowChunkStream(chunks)
	finals := 0
	for _, ev := range evs {
		if ev.EventType == "chat.final" {
			finals++
		}
	}
	assert.Equal(t, 2, finals, "每段恰好一条 final，trace 不外发")
}

// TestConsumeStream_interaction分发 __interaction__ 帧 → 通用转换链
// （ConvertInteractionsToAskUserQuestion）按类型映射 ask_user 卡。
func TestConsumeStream_interaction分发(t *testing.T) {
	io := interaction.InteractionOutput{
		ID: "kbsearch_history",
		Value: map[string]any{"request_id": "r-1", "questions": []map[string]any{
			{"question": "偶发还是必现？", "options": []map[string]any{
				{"label": "偶发", "value": "偶发"}, {"label": "必现", "value": "必现"},
			}, "multi_select": false, "header": "频率"},
		}},
	}
	chunks := []any{
		stream.OutputSchema{Type: interaction.InteractionType, Payload: io},
	}
	evs := consumeWorkflowChunkStream(chunks)
	require.Len(t, evs, 1)
	assert.Equal(t, "chat.ask_user_question", evs[0].EventType)
	assert.Equal(t, "kbsearch_history", evs[0].Payload["request_id"], "转换链 request_id 取交互 ID（组件寻址锚点）")
	require.NotEmpty(t, evs[0].Payload["questions"])
}

// TestConsumeStream_未知交互类型error 诊断图不该产生的交互形态（无交互 ID——
// 转换链无法寻址归属）→ chat.error。注：转换链对一切带 ID 的交互均能降级出
// ask_user 卡（结构化/plain/permission 三轮），不触发 error——这是既有通用
// 语义，诊断侧沿用。
func TestConsumeStream_未知交互类型error(t *testing.T) {
	io := interaction.InteractionOutput{ID: "", Value: map[string]any{"foo": "bar"}}
	chunks := []any{stream.OutputSchema{Type: interaction.InteractionType, Payload: io}}
	evs := consumeWorkflowChunkStream(chunks)
	require.Len(t, evs, 1)
	assert.Equal(t, "chat.error", evs[0].EventType)
}

// TestConsumeStream_顺序_文本段先于卡 交互帧先发已提交文本段再发卡。
func TestConsumeStream_顺序_文本段先于卡(t *testing.T) {
	io := interaction.InteractionOutput{
		ID:    "kb",
		Value: map[string]any{"request_id": "r-2", "questions": []map[string]any{{"question": "q"}}},
	}
	chunks := []any{
		// 31.6：文本段=ConfirmNode answer 帧（EndNodeStream 特判已删）
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "检索结果段", "result_type": "answer"}},
		stream.OutputSchema{Type: interaction.InteractionType, Payload: io},
	}
	evs := consumeWorkflowChunkStream(chunks)
	require.Len(t, evs, 2)
	assert.Equal(t, "chat.final", evs[0].EventType, "已提交文本段先发")
	assert.Equal(t, "chat.ask_user_question", evs[1].EventType, "卡后发")
}

// ──────────────────────────── 31.7 confirm 拦截与拆除 ────────────────────────────

// confirmInteractFrame confirm 挂起交互帧（confirm_node.go InteractWithResult 产出形态）
func confirmInteractFrame() stream.OutputSchema {
	return stream.OutputSchema{
		Type:  interaction.InteractionType,
		Index: 0,
		Payload: interaction.InteractionOutput{ID: "confirm",
			Value: map[string]any{"component": "diagnosis_confirm",
				"questions": []map[string]any{{"question": "问题解决了吗？", "type": "plain"}}}},
	}
}

// TestConsumeWorkflowOutput_ConfirmIntercepted 工单模式拦截：结论段 chat.final
// 外发、diagnosis_confirm 交互帧吞掉（spec 31.7 §3）。
func TestConsumeWorkflowOutput_ConfirmIntercepted(t *testing.T) {
	r := &DiagnosisRunner{}
	out := &workflowbase.WorkflowOutput{
		Result: []stream.Schema{
			// 31.6：结论段 = ConfirmNode answer 帧（EndNodeStream 特判已删）
			stream.OutputSchema{Type: "answer", Index: 0,
				Payload: map[string]any{"output": "方案A全文", "result_type": "answer"}},
			confirmInteractFrame(),
		},
		State: workflowbase.WorkflowExecutionStateInputRequired,
	}
	events := r.ConsumeWorkflowOutput(out)
	require.Len(t, events, 1)
	assert.Equal(t, "chat.final", events[0].EventType)
	assert.Equal(t, "方案A全文", events[0].Payload["content"])
}

// TestExtractPending_ConfirmFrame confirm 帧的 pending 提取：ComponentID 切至
// confirm 节点（寻址锚点，spec 31.7 §7）。
func TestExtractPending_ConfirmFrame(t *testing.T) {
	r := &DiagnosisRunner{}
	out := &workflowbase.WorkflowOutput{
		Result: []stream.Schema{confirmInteractFrame()},
		State:  workflowbase.WorkflowExecutionStateInputRequired,
	}
	p := r.extractPending(out)
	require.NotNil(t, p)
	assert.Equal(t, "confirm", p.ComponentID)
}

// TestConsumeWorkflowOutput_CompletedNoText 终态 map 形态不再外发文本（map 平铺
// 分支拆除——spec 31.7 §8 拆除 3，防 confirm 结论重复 chat.final）。
func TestConsumeWorkflowOutput_CompletedNoText(t *testing.T) {
	r := &DiagnosisRunner{}
	out := &workflowbase.WorkflowOutput{
		Result: map[string]any{"response": "残留方案段"},
		State:  workflowbase.WorkflowExecutionStateCompleted,
	}
	assert.Empty(t, r.ConsumeWorkflowOutput(out))
}
