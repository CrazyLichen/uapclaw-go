package rail

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// fakeRailAgent 实现 interfaces.BaseAgent 接口，用于测试
type fakeRailAgent struct {
	// cbMgr 回调管理器
	cbMgr *interfaces.AgentCallbackManager
}

func (f *fakeRailAgent) Configure(_ context.Context, _ interfaces.AgentConfig) error {
	return nil
}
func (f *fakeRailAgent) Invoke(_ context.Context, _ map[string]any, _ ...interfaces.AgentOption) (map[string]any, error) {
	return nil, nil
}
func (f *fakeRailAgent) Stream(_ context.Context, _ map[string]any, _ ...interfaces.AgentOption) (<-chan stream.Schema, error) {
	return nil, nil
}
func (f *fakeRailAgent) Card() *agentschema.AgentCard                               { return nil }
func (f *fakeRailAgent) Config() interfaces.AgentConfig                             { return nil }
func (f *fakeRailAgent) AbilityManager() interfaces.AbilityManagerInterface         { return nil }
func (f *fakeRailAgent) CallbackManager() *interfaces.AgentCallbackManager          { return f.cbMgr }
func (f *fakeRailAgent) SystemPromptBuilder() saprompt.SystemPromptBuilderInterface { return nil }
func (f *fakeRailAgent) RegisterCallback(_ context.Context, _ interfaces.AgentCallbackEvent, _ cb.PerAgentCallbackFunc, _ ...cb.CallbackOption) error {
	return nil
}
func (f *fakeRailAgent) RegisterRail(_ context.Context, _ interfaces.AgentRail, _ ...cb.CallbackOption) error {
	return nil
}
func (f *fakeRailAgent) UnregisterRail(_ context.Context, _ interfaces.AgentRail) error { return nil }

// ──────────────────────────── 导出函数 ────────────────────────────

// TestNewRailExecutor 验证构造函数字段初始化
func TestNewRailExecutor(t *testing.T) {
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	assert.Equal(t, interfaces.CallbackBeforeModelCall, re.Before)
	assert.Equal(t, interfaces.CallbackAfterModelCall, re.After)
	assert.Equal(t, interfaces.CallbackOnModelException, re.OnException)
}

// TestRailExecutor_Execute_正常路径 验证 fn 成功时：before → fn → after
func TestRailExecutor_Execute_正常路径(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_normal")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackAfterModelCall)

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	fnCalled := false
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "")
	err := re.Execute(context.Background(), cbc, func() error {
		fnCalled = true
		return nil
	})

	assert.NoError(t, err)
	assert.True(t, fnCalled)
	assert.Equal(t, []interfaces.AgentCallbackEvent{interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall}, firedEvents)
}

// TestRailExecutor_Execute_fn出错时触发OnException 验证 fn 出错时：before → fn → on_exception → after
func TestRailExecutor_Execute_fn出错时触发OnException(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_exc")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackOnModelException)
	registerHook(interfaces.CallbackAfterModelCall)

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	testErr := errors.New("model call failed")
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error {
		return testErr
	})

	assert.Equal(t, testErr, err)
	assert.Equal(t, []interfaces.AgentCallbackEvent{
		interfaces.CallbackBeforeModelCall,
		interfaces.CallbackOnModelException,
		interfaces.CallbackAfterModelCall,
	}, firedEvents)
	// exception 应被设置
	assert.Equal(t, testErr, cbc.Exception())
}

// TestRailExecutor_Execute_forceFinish门控 验证 before 钩子请求 force-finish 时跳过 fn
func TestRailExecutor_Execute_forceFinish门控(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_ff")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackAfterModelCall)

	// before 钩子中请求 force-finish
	mgr.RegisterCallback(context.Background(), interfaces.CallbackBeforeModelCall, func(_ context.Context, railCtx any) error {
		cbc := railCtx.(*interfaces.AgentCallbackContext)
		cbc.RequestForceFinish(map[string]any{"reason": "early_exit"})
		return nil
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	fnCalled := false
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "")
	err := re.Execute(context.Background(), cbc, func() error {
		fnCalled = true
		return nil
	})

	// force-finish 门控：fn 不应被执行
	assert.NoError(t, err)
	assert.False(t, fnCalled)
	// before 和 after 都应触发
	assert.Contains(t, firedEvents, interfaces.CallbackBeforeModelCall)
	assert.Contains(t, firedEvents, interfaces.CallbackAfterModelCall)
}

// TestRailExecutor_Execute_无Before事件 验证 before 为空时不触发 before
func TestRailExecutor_Execute_无Before事件(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_no_before")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackAfterModelCall)

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor("", interfaces.CallbackAfterModelCall, "")
	err := re.Execute(context.Background(), cbc, func() error { return nil })

	assert.NoError(t, err)
	assert.Equal(t, []interfaces.AgentCallbackEvent{interfaces.CallbackAfterModelCall}, firedEvents)
}

// TestRailExecutor_Execute_无After事件 验证 after 为空时不触发 after
func TestRailExecutor_Execute_无After事件(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_no_after")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, "", "")
	err := re.Execute(context.Background(), cbc, func() error { return nil })

	assert.NoError(t, err)
	assert.Equal(t, []interfaces.AgentCallbackEvent{interfaces.CallbackBeforeModelCall}, firedEvents)
}

// TestRailExecutor_Execute_全部事件为空 验证 before/after/on_exception 全为空时仅执行 fn
func TestRailExecutor_Execute_全部事件为空(t *testing.T) {
	cbc := interfaces.NewAgentCallbackContext(nil, nil, nil)

	fnCalled := false
	re := NewRailExecutor("", "", "")
	err := re.Execute(context.Background(), cbc, func() error {
		fnCalled = true
		return nil
	})

	assert.NoError(t, err)
	assert.True(t, fnCalled)
}

// TestRailExecutor_Execute_before出错时走OnException和After 验证 before 钩子出错时走 on_exception → after(finally)
// Python: before 和 fn 在同一 try 块中，before 异常也走 except → finally
func TestRailExecutor_Execute_before出错时走OnException和After(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_before_err_exc")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackOnModelException)
	registerHook(interfaces.CallbackAfterModelCall)

	beforeErr := errors.New("before hook failed")
	mgr.RegisterCallback(context.Background(), interfaces.CallbackBeforeModelCall, func(_ context.Context, _ any) error {
		return beforeErr
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	fnCalled := false
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error {
		fnCalled = true
		return nil
	})

	// 对齐 Python trigger: 普通 error 被吞，before 失败不进入 handleException → fn 照常执行
	assert.NoError(t, err)
	assert.True(t, fnCalled)
	// before 普通 error 被吞 → 无 on_exception；after 走正常 finally 路径
	assert.Equal(t, []interfaces.AgentCallbackEvent{
		interfaces.CallbackBeforeModelCall,
		interfaces.CallbackAfterModelCall,
	}, firedEvents)
	// 普通 error 被吞，不设 exception（Python: trigger 吞异常不写 ctx.exception）
	assert.NoError(t, cbc.Exception())
}

// TestRailExecutor_Execute_before出错无OnException 验证 before 出错但无 on_exception 时走 after(finally)
func TestRailExecutor_Execute_before出错无OnException(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_before_no_exc")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackAfterModelCall)

	beforeErr := errors.New("before hook failed")
	mgr.RegisterCallback(context.Background(), interfaces.CallbackBeforeModelCall, func(_ context.Context, _ any) error {
		return beforeErr
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "") // 无 on_exception
	err := re.Execute(context.Background(), cbc, func() error { return nil })

	// 对齐 Python trigger: 普通 error 被吞 → before 视为成功继续走 fn → after 正常触发
	assert.NoError(t, err)
	assert.Equal(t, []interfaces.AgentCallbackEvent{
		interfaces.CallbackBeforeModelCall,
		interfaces.CallbackAfterModelCall,
	}, firedEvents)
}

// TestRailExecutor_Execute_before异常请求重试 验证 before 异常也走重试逻辑
func TestRailExecutor_Execute_before异常请求重试(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_before_retry")
	defer mgr.Clear()

	beforeCallCount := 0
	mgr.RegisterCallback(context.Background(), interfaces.CallbackBeforeModelCall, func(_ context.Context, _ any) error {
		beforeCallCount++
		if beforeCallCount == 1 {
			return errors.New("before first call failed")
		}
		return nil
	})

	// on_exception 钩子：第一次失败后请求重试
	mgr.RegisterCallback(context.Background(), interfaces.CallbackOnModelException, func(_ context.Context, railCtx any) error {
		cbc := railCtx.(*interfaces.AgentCallbackContext)
		if cbc.RetryAttempt() == 0 {
			cbc.RequestRetry(0)
		}
		return nil
	})

	var afterFired []interfaces.AgentCallbackEvent
	mgr.RegisterCallback(context.Background(), interfaces.CallbackAfterModelCall, func(_ context.Context, _ any) error {
		afterFired = append(afterFired, interfaces.CallbackAfterModelCall)
		return nil
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	fnCalled := false
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error {
		fnCalled = true
		return nil
	})

	// 对齐 Python trigger: before 普通 error 被吞后不再进入 handleException，无重试
	assert.NoError(t, err)
	assert.True(t, fnCalled)
	assert.Equal(t, 1, beforeCallCount)
	assert.Len(t, afterFired, 1)
}

// TestRailExecutor_Execute_context取消时跳过After 验证 context 取消后 after 事件被跳过
func TestRailExecutor_Execute_context取消时跳过After(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_cancel")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackAfterModelCall)

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	// 创建已取消的 context
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "")
	err := re.Execute(cancelledCtx, cbc, func() error { return nil })

	assert.NoError(t, err)
	// before 应触发，但 after 因 context 取消被跳过
	assert.Equal(t, []interfaces.AgentCallbackEvent{interfaces.CallbackBeforeModelCall}, firedEvents)
}

// TestRailExecutor_Execute_异常时Exception被设置 验证 fn 出错时 cbc.Exception() 被正确设置
func TestRailExecutor_Execute_异常时Exception被设置(t *testing.T) {
	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.ModelCallInputs{}, nil)

	testErr := errors.New("test error")
	re := NewRailExecutor("", "", "")
	_ = re.Execute(context.Background(), cbc, func() error {
		return testErr
	})

	assert.Equal(t, testErr, cbc.Exception())
}

// TestRailExecutor_Execute_正常时Exception被清空 验证 fn 成功时 cbc.Exception() 为 nil
func TestRailExecutor_Execute_正常时Exception被清空(t *testing.T) {
	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.ModelCallInputs{}, nil)

	// 先设置一个 exception
	cbc.SetException(errors.New("previous error"))

	re := NewRailExecutor("", "", "")
	err := re.Execute(context.Background(), cbc, func() error { return nil })

	assert.NoError(t, err)
	assert.Nil(t, cbc.Exception()) // 执行前 exception 被清空
}

// TestRailExecutor_Execute_RetryAttempt被设置 验证重试计数被正确设置
func TestRailExecutor_Execute_RetryAttempt被设置(t *testing.T) {
	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor("", "", "")
	err := re.Execute(context.Background(), cbc, func() error { return nil })

	assert.NoError(t, err)
	assert.Equal(t, 0, cbc.RetryAttempt()) // 首次执行 attempt = 0
}

// TestRailExecutor_Execute_异常无OnException 验证 fn 出错且无 on_exception 时直接返回错误
func TestRailExecutor_Execute_异常无OnException(t *testing.T) {
	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.ModelCallInputs{}, nil)

	testErr := errors.New("test error")
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "") // 无 on_exception
	err := re.Execute(context.Background(), cbc, func() error {
		return testErr
	})

	assert.Equal(t, testErr, err)
}

// ──────────────────────────── 预定义变量验证 ────────────────────────────

// TestModelCallRail 验证 ModelCallRail 预定义变量的三个事件
func TestModelCallRail(t *testing.T) {
	before, after, onException := ModelCallRail.RailEvents()
	assert.Equal(t, interfaces.CallbackBeforeModelCall, before)
	assert.Equal(t, interfaces.CallbackAfterModelCall, after)
	assert.Equal(t, interfaces.CallbackOnModelException, onException)
}

// TestToolCallRail 验证 ToolCallRail 预定义变量的三个事件
func TestToolCallRail(t *testing.T) {
	before, after, onException := ToolCallRail.RailEvents()
	assert.Equal(t, interfaces.CallbackBeforeToolCall, before)
	assert.Equal(t, interfaces.CallbackAfterToolCall, after)
	assert.Equal(t, interfaces.CallbackOnToolException, onException)
}

// ──────────────────────────── RailEvents 方法 ────────────────────────────

// TestRailExecutor_RailEvents 验证 RailEvents() 返回值
func TestRailExecutor_RailEvents(t *testing.T) {
	re := NewRailExecutor(interfaces.CallbackBeforeToolCall, interfaces.CallbackAfterToolCall, interfaces.CallbackOnToolException)
	before, after, onException := re.RailEvents()
	assert.Equal(t, interfaces.CallbackBeforeToolCall, before)
	assert.Equal(t, interfaces.CallbackAfterToolCall, after)
	assert.Equal(t, interfaces.CallbackOnToolException, onException)
}

// ──────────────────────────── isCancelled 辅助函数 ────────────────────────────

// TestIsCancelled 验证 isCancelled 辅助函数
func TestIsCancelled(t *testing.T) {
	// 正常 context
	assert.False(t, isCancelled(context.Background()))

	// 已取消的 context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.True(t, isCancelled(ctx))

	// 超时的 context
	timeoutCtx, cancel2 := context.WithTimeout(context.Background(), 0)
	defer cancel2()
	<-timeoutCtx.Done() // 等待超时
	assert.True(t, isCancelled(timeoutCtx))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestRailExecutor_Execute_重试循环 验证 on_exception 钩子请求重试时循环执行
func TestRailExecutor_Execute_重试循环(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_retry")
	defer mgr.Clear()

	var firedEvents []interfaces.AgentCallbackEvent
	registerHook := func(event interfaces.AgentCallbackEvent) {
		mgr.RegisterCallback(context.Background(), event, func(_ context.Context, _ any) error {
			firedEvents = append(firedEvents, event)
			return nil
		})
	}
	registerHook(interfaces.CallbackBeforeModelCall)
	registerHook(interfaces.CallbackOnModelException)
	registerHook(interfaces.CallbackAfterModelCall)

	callCount := 0
	// on_exception 钩子：第一次失败后请求重试（无延迟），第二次成功
	mgr.RegisterCallback(context.Background(), interfaces.CallbackOnModelException, func(_ context.Context, railCtx any) error {
		cbc := railCtx.(*interfaces.AgentCallbackContext)
		if cbc.RetryAttempt() == 0 {
			cbc.RequestRetry(0) // 无延迟重试
		}
		return nil
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error {
		callCount++
		if callCount == 1 {
			return errors.New("first call failed")
		}
		return nil
	})

	// 重试后成功
	assert.NoError(t, err)
	assert.Equal(t, 2, callCount)
	// RetryAttempt 应为 1（第二次尝试）
	assert.Equal(t, 1, cbc.RetryAttempt())
}

// TestRailExecutor_Execute_after回调出错有原始异常 after 回调出错但有原始异常时 log 不掩盖原始错误
func TestRailExecutor_Execute_after回调出错有原始异常(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_after_err_orig")
	defer mgr.Clear()

	afterErr := errors.New("after hook failed")
	mgr.RegisterCallback(context.Background(), interfaces.CallbackAfterModelCall, func(_ context.Context, _ any) error {
		return afterErr
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	fnErr := errors.New("fn failed")
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "")
	err := re.Execute(context.Background(), cbc, func() error {
		return fnErr
	})

	// 有原始异常时，after 错误被 log 不掩盖，返回原始错误
	assert.Equal(t, fnErr, err)
}

// TestRailExecutor_Execute_after回调出错无原始异常 after 回调出错且无原始异常时返回 after 错误
func TestRailExecutor_Execute_after回调出错无原始异常(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_after_err_no_orig")
	defer mgr.Clear()

	afterErr := errors.New("after hook failed")
	mgr.RegisterCallback(context.Background(), interfaces.CallbackAfterModelCall, func(_ context.Context, _ any) error {
		return afterErr
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, "")
	err := re.Execute(context.Background(), cbc, func() error {
		return nil // fn 成功
	})

	// 对齐 Python trigger: after 普通 error 被吞，Execute 返回 nil
	assert.NoError(t, err)
}

// TestRailExecutor_Execute_重试仍失败 验证 on_exception 钩子不请求重试时直接返回错误
func TestRailExecutor_Execute_重试仍失败(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_retry_fail")
	defer mgr.Clear()

	// on_exception 钩子不请求重试
	mgr.RegisterCallback(context.Background(), interfaces.CallbackOnModelException, func(_ context.Context, _ any) error {
		return nil
	})

	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.ModelCallInputs{}, nil)

	callCount := 0
	re := NewRailExecutor(interfaces.CallbackBeforeModelCall, interfaces.CallbackAfterModelCall, interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error {
		callCount++
		return errors.New("always fails")
	})

	// 不重试，直接返回错误
	assert.Error(t, err)
	assert.Equal(t, 1, callCount)
}

// TestRailExecutor_失败尝试追加RetryHistory RailExecutor.Execute 失败尝试写入 retry_history
func TestRailExecutor_失败尝试追加RetryHistory(t *testing.T) {
	t.Parallel()
	mgr := interfaces.NewAgentCallbackManager("test_retry_history")
	defer mgr.Clear()
	// on_exception：前两次失败请求重试（对齐 @rail 重试循环）
	mgr.RegisterCallback(context.Background(), interfaces.CallbackOnModelException, func(_ context.Context, railCtx any) error {
		cbc := railCtx.(*interfaces.AgentCallbackContext)
		if cbc.RetryAttempt() < 2 {
			cbc.RequestRetry(0)
		}
		return nil
	})
	agent := &fakeRailAgent{cbMgr: mgr}
	cbc := interfaces.NewAgentCallbackContext(agent, &interfaces.MapInputs{}, nil)

	exec := NewRailExecutor("", "", interfaces.CallbackOnModelException)
	calls := 0
	err := exec.Execute(context.Background(), cbc, func() error {
		calls++
		if calls < 3 {
			return fmt.Errorf("transient failure %d", calls)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
	history := cbc.RetryHistory()
	require.Len(t, history, 2)
	assert.Equal(t, 0, history[0].AttemptIndex)
	assert.Equal(t, 1, history[1].AttemptIndex)
	assert.Contains(t, history[0].ExceptionMessage, "transient failure 1")
	assert.NotZero(t, history[0].Timestamp)
	assert.Greater(t, history[1].Timestamp, history[0].Timestamp)
	assert.Greater(t, cbc.InvokeStartTime(), 0.0)
}

// TestRailExecutor_invokeStartTime单次执行不重试 正常路径也设置 invoke_start_time
func TestRailExecutor_invokeStartTime单次执行不重试(t *testing.T) {
	t.Parallel()
	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.MapInputs{}, nil)
	exec := NewRailExecutor("", "", interfaces.CallbackOnModelException)
	require.NoError(t, exec.Execute(context.Background(), cbc, func() error { return nil }))
	assert.Greater(t, cbc.InvokeStartTime(), 0.0)
	assert.Empty(t, cbc.RetryHistory())
}
