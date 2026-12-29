package evolution

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// rail_scope_test.go 订阅窗口机械测试（对齐 evolution_rail.py 语义）。

// newScopeTestRail 构造完成一次 BeforeInvoke 的 rail。
func newScopeTestRail(t *testing.T, sessionID string) *EvolutionRail {
	t.Helper()
	rail := NewEvolutionRail(noOpExtension{})
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: sessionID})
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	require.NotNil(t, rail.currentCapture)
	require.NotNil(t, rail.currentCapture.subscription)
	return rail
}

// pushTestSpan 经真实 otel provider 推送一个 canonical span（processor OnEnd
// → 订阅 pending），22.8 采集面回收后的统一测试注入面（builder 已删除）。
// 注意：不 Shutdown provider——sdk Shutdown 会调用 processor.Shutdown 清空
// 全部订阅（含 rail 的活跃订阅）。
func pushTestSpan(t *testing.T, rail *EvolutionRail, name string, attrs map[string]string) {
	t.Helper()
	proc, ok := rail.scopeProcessor().(*trajectory.TrajectorySpanProcessor)
	require.True(t, ok)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(proc))
	opts := make([]trace.SpanStartOption, 0, len(attrs))
	for k, v := range attrs {
		opts = append(opts, trace.WithAttributes(attribute.String(k, v)))
	}
	_, span := tp.Tracer("evolution-test").Start(context.Background(), name, opts...)
	span.End()
	_ = tp
}

// recordToolSpan 经 processor 推送一个工具 span 并 drain 合并进窗口
// （等价真实 AfterToolCall 钩子全链：订阅路由 + drain + merge）。
func recordToolSpan(t *testing.T, rail *EvolutionRail, toolName string) {
	t.Helper()
	pushTestSpan(t, rail, "execute_tool "+toolName, map[string]string{
		"gen_ai.operation.name":   "execute_tool",
		"gen_ai.tool.name":        toolName,
		"gen_ai.tool.call.id":     "",
		"gen_ai.tool.call.result": `"ok"`,
	})
	_, _, issues, err := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, err)
	assert.Nil(t, issues)
}

// TestScopeWindow_跨钩子增量合并 多个钩子的 span 合并进同一窗口。
// Python: _merge_clean_increment。
func TestScopeWindow_跨钩子增量合并(t *testing.T) {
	rail := newScopeTestRail(t, "sess-scope")
	recordToolSpan(t, rail, "write_file")
	recordToolSpan(t, rail, "read_file")

	capture := rail.currentCapture
	require.NotNil(t, capture)
	window, err := rail.projectScopeWindow(capture)
	require.NoError(t, err)
	require.NotNil(t, window)
	spans := trajectory.IterSpans(window)
	assert.Len(t, spans, 2)
	// 规范元数据信封：session/来源。
	if window.SessionID() == nil || *window.SessionID() != "sess-scope" {
		t.Fatalf("window session = %v", window.SessionID())
	}
	assert.Equal(t, "online", window.ResourceAttributes()[trajectory.TrajectorySource])
}

// TestScopeWindow_游标幂等 同一 span 不重复并入窗口。
func TestScopeWindow_游标幂等(t *testing.T) {
	rail := newScopeTestRail(t, "sess-scope")
	recordToolSpan(t, rail, "write_file")
	// 二次 drain（无新 span）不改变窗口（2026-11-21 审计：collect+merge 拆分）。
	_, _, _, err := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, err)
	window, err := rail.projectScopeWindow(rail.currentCapture)
	require.NoError(t, err)
	assert.Len(t, trajectory.IterSpans(window), 1)
}

// TestScopeWindow_收口后保留 AfterInvoke 后窗口保留。
// Python: after_invoke finally 仅退订（窗口保留）。
func TestScopeWindow_收口后保留(t *testing.T) {
	rail := newScopeTestRail(t, "sess-scope")
	recordToolSpan(t, rail, "write_file")
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-scope"})
	require.NoError(t, rail.AfterInvoke(context.Background(), cbc))

	assert.True(t, rail.currentCapture == nil)
	window, err := rail.GetTrajectory("sess-scope", "", "")
	require.NoError(t, err)
	require.NotNil(t, window)
	assert.Len(t, trajectory.IterSpans(window), 1)
}

// TestGetTrajectory_团队与成员互斥报错 同传报错。
// Python: get_trajectory ValueError。
func TestGetTrajectory_团队与成员互斥报错(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	_, err := rail.GetTrajectory("sess", "m1", "team1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "member_id must be omitted")
}

// TestGetTrajectory_无窗口返回nil 未采集的 scope 返回 nil。
func TestGetTrajectory_无窗口返回nil(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	traj, err := rail.GetTrajectory("sess-none", "", "")
	require.NoError(t, err)
	assert.Nil(t, traj)
}

// TestGetTrajectory_元数据信封 窗口携带规范资源元数据。
func TestGetTrajectory_元数据信封(t *testing.T) {
	rail := newScopeTestRail(t, "sess-meta")
	recordToolSpan(t, rail, "write_file")

	traj, err := rail.GetTrajectory("sess-meta", "", "")
	require.NoError(t, err)
	require.NotNil(t, traj)
	attrs := traj.ResourceAttributes()
	assert.Equal(t, "sess-meta", attrs[trajectory.SessionID])
	assert.Equal(t, "online", attrs[trajectory.TrajectorySource])
	assert.NotEmpty(t, attrs[trajectory.TrajectoryID])
}

// TestScopeWindow_裁剪上限 maxTrajectorySteps 作用到窗口。
func TestScopeWindow_裁剪上限(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{}, WithMaxTrajectorySteps(2))
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-trim"})
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	recordToolSpan(t, rail, "t1")
	t.Logf("DBG after t1: window=%d", func() int {
		w, _ := rail.projectScopeWindow(rail.currentCapture)
		if w == nil {
			return -1
		}
		return len(trajectory.IterSpans(w))
	}())
	recordToolSpan(t, rail, "t2")

	recordToolSpan(t, rail, "t3")

	window, err := rail.projectScopeWindow(rail.currentCapture)
	require.NoError(t, err)
	require.NotNil(t, window)
	assert.Len(t, trajectory.IterSpans(window), 2)
}

// TestDemand_并发同实例 并发获取 demand 单例（对齐 demand.py 单锁语义）。
func TestDemand_并发同实例(t *testing.T) {
	// demand 包的并发语义在 observability/demand 包测试覆盖；此处冒烟
	// rail 侧 processor 缝的线程安全（并发 mergeScopeIncrement）。
	rail := newScopeTestRail(t, "sess-conc")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recordToolSpan(t, rail, "tool")
			_, _, _, _ = rail.drainForHook(rail.currentCapture, "", true)
		}()
	}
	wg.Wait()
	window, err := rail.projectScopeWindow(rail.currentCapture)
	require.NoError(t, err)
	require.NotNil(t, window)
	// 游标保证无重复：8 span 全部入窗。
	assert.Len(t, trajectory.IterSpans(window), 8)
}

// TestScopeProcessor_Demand懒构造 rail 经 demand 懒构造取得进程级 processor。
func TestScopeProcessor_Demand懒构造(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	assert.False(t, rail.scopeProcessor() == nil)
}

// TestSharedRail_并发会话采集隔离 共享 rail 两个会话并发 invoke 时，
// 回调按 cbc 的 invoke 采集标记/会话定位各自的 capture 与 scope 窗口，
// 一个会话收口不影响另一会话（对齐 Python _resolve_capture / ContextVar 隔离）。
func TestSharedRail_并发会话采集隔离(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	ctx := context.Background()
	cbcA := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{ConversationID: "sess-a"},
		&fakeSessionFacade{sessionID: "sess-a"})
	cbcB := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{ConversationID: "sess-b"},
		&fakeSessionFacade{sessionID: "sess-b"})

	require.NoError(t, rail.BeforeInvoke(ctx, cbcA))
	require.NoError(t, rail.BeforeInvoke(ctx, cbcB))
	captureA := rail.captureForCallback(cbcA)
	captureB := rail.captureForCallback(cbcB)
	require.NotNil(t, captureA)
	require.NotNil(t, captureB)
	assert.NotSame(t, captureA, captureB)
	assert.Equal(t, "sess-a", captureA.sessionID)
	assert.Equal(t, "sess-b", captureB.sessionID)

	trajA, err := trajectory.NewTestTrajectory("sess-a", map[string]any{},
		[]trajectory.TestStep{{Kind: "tool", ToolName: "tool-a", CallResult: "ok"}})
	require.NoError(t, err)
	trajB, err := trajectory.NewTestTrajectory("sess-b", map[string]any{},
		[]trajectory.TestStep{{Kind: "tool", ToolName: "tool-b", CallResult: "ok"}})
	require.NoError(t, err)
	require.NoError(t, func() error {
		_, err := rail.mergeIncrement(captureA, trajA)
		return err
	}())
	require.NoError(t, func() error {
		_, err := rail.mergeIncrement(captureB, trajB)
		return err
	}())

	windowA, err := rail.GetTrajectory("sess-a", "", "")
	require.NoError(t, err)
	require.NotNil(t, windowA)
	windowB, err := rail.GetTrajectory("sess-b", "", "")
	require.NoError(t, err)
	require.NotNil(t, windowB)
	assert.Len(t, trajectory.IterSpans(windowA), 1)
	assert.Len(t, trajectory.IterSpans(windowB), 1)

	// 会话 A 收口只释放 A 的采集，B 仍可解析且窗口不受影响。
	require.NoError(t, rail.AfterInvoke(ctx, cbcA))
	assert.Nil(t, rail.captureForCallback(cbcA))
	assert.Same(t, captureB, rail.captureForCallback(cbcB))
	windowB, err = rail.GetTrajectory("sess-b", "", "")
	require.NoError(t, err)
	require.NotNil(t, windowB)
	assert.Len(t, trajectory.IterSpans(windowB), 1)

	require.NoError(t, rail.AfterInvoke(ctx, cbcB))
	assert.Nil(t, rail.currentCaptureSnapshot())
}

// TestSharedRail_并发多会话无串位 多会话并发 BeforeInvoke/合并/读取/收口
// 不交叉污染（-race 下同时覆盖 activeCaptures/currentCapture/scopeWindows 锁）。
func TestSharedRail_并发多会话无串位(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	const sessions = 8
	ctx := context.Background()
	var started sync.WaitGroup
	started.Add(sessions)
	errCh := make(chan error, sessions)
	var wg sync.WaitGroup
	for i := 0; i < sessions; i++ {
		sid := fmt.Sprintf("sess-conc-%d", i)
		wg.Add(1)
		go func(idx int, sessionID string) {
			defer wg.Done()
			cbc := agentinterfaces.NewAgentCallbackContext(nil,
				&agentinterfaces.InvokeInputs{ConversationID: sessionID},
				&fakeSessionFacade{sessionID: sessionID})
			if err := rail.BeforeInvoke(ctx, cbc); err != nil {
				started.Done()
				errCh <- err
				return
			}
			started.Done()
			started.Wait()
			capture := rail.captureForCallback(cbc)
			if capture == nil || capture.sessionID != sessionID {
				errCh <- fmt.Errorf("session %s resolved wrong capture: %+v", sessionID, capture)
				return
			}
			traj, err := trajectory.NewTestTrajectory(sessionID, map[string]any{},
				[]trajectory.TestStep{{Kind: "tool", ToolName: "tool-" + sessionID, CallResult: "ok"}})
			if err != nil {
				errCh <- err
				return
			}
			if _, err := rail.mergeIncrement(capture, traj); err != nil {
				errCh <- err
				return
			}
			window, err := rail.GetTrajectory(sessionID, "", "")
			if err != nil || window == nil || len(trajectory.IterSpans(window)) != 1 {
				errCh <- fmt.Errorf("session %s window isolation failed err=%v window=%v", sessionID, err, window)
				return
			}
			rail.EmitHostEvent(&stream.OutputSchema{Type: "test", Index: 0, Payload: map[string]any{"session": sessionID}})
			if err := rail.AfterInvoke(ctx, cbc); err != nil {
				errCh <- err
				return
			}
		}(i, sid)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}
	_ = rail.DrainPendingHostEvents(false, nil)
}

// TestScopeWindow_ResetCurrentScope 验证 TTSERail 每轮边界重置当前 scope 窗口且不误清其他 scope。
func TestScopeWindow_ResetCurrentScope(t *testing.T) {
	rail := newScopeTestRail(t, "sess-reset")
	recordToolSpan(t, rail, "write_file")
	capture := rail.currentCapture
	require.NotNil(t, capture)
	window, err := rail.projectScopeWindow(capture)
	require.NoError(t, err)
	require.NotNil(t, window)
	require.Len(t, trajectory.IterSpans(window), 1)

	otherTraj, err := trajectory.NewTestTrajectory("sess-other", map[string]any{},
		[]trajectory.TestStep{{Kind: "tool", ToolName: "read_file", CallResult: "ok"}})
	require.NoError(t, err)
	rail.InjectAgentScopeTrajectoryForTest("sess-other", otherTraj)

	rail.resetCurrentScope()
	window, err = rail.projectScopeWindow(capture)
	require.NoError(t, err)
	if window != nil && len(trajectory.IterSpans(window)) != 0 {
		t.Fatalf("resetCurrentScope 后当前窗口应清空, spans=%d", len(trajectory.IterSpans(window)))
	}
	other, err := rail.GetTrajectory("sess-other", "", "")
	require.NoError(t, err)
	require.NotNil(t, other, "其他 scope 窗口不应被误清")
	assert.Len(t, trajectory.IterSpans(other), 1)

	nilRail := NewEvolutionRail(noOpExtension{})
	nilRail.resetCurrentScope()
}
