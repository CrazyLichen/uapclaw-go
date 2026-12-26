package rail

import (
	"context"
	"errors"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// TestRailExecutor_重试历史与起始时间 验证失败尝试被记录且 on_exception 可请求重试。
func TestRailExecutor_重试历史与起始时间(t *testing.T) {
	mgr := interfaces.NewAgentCallbackManager("test_retry_history")
	defer mgr.Clear()
	cbc := interfaces.NewAgentCallbackContext(&fakeRailAgent{cbMgr: mgr}, &interfaces.ModelCallInputs{}, nil)

	attempts := 0
	mgr.RegisterCallback(context.Background(), interfaces.CallbackOnModelException,
		func(_ context.Context, railCtx any) error {
			attempts++
			if attempts == 1 {
				railCtx.(*interfaces.AgentCallbackContext).RequestRetry(0)
			}
			return nil
		})

	testErr := errors.New("boom")
	re := NewRailExecutor("", "", interfaces.CallbackOnModelException)
	err := re.Execute(context.Background(), cbc, func() error { return testErr })
	if !errors.Is(err, testErr) {
		t.Fatalf("期望返回原错误，got %v", err)
	}
	history := cbc.RetryHistory()
	if len(history) != 2 {
		t.Fatalf("重试历史应有 2 条，got %d", len(history))
	}
	if history[0].AttemptIndex != 0 || history[1].AttemptIndex != 1 {
		t.Fatalf("AttemptIndex 不符: %+v", history)
	}
	if history[0].ExceptionType == "" || history[0].ExceptionMessage != "boom" {
		t.Fatalf("异常记录不符: %+v", history[0])
	}
	if cbc.InvokeStartTime().IsZero() {
		t.Fatal("InvokeStartTime 应被 Execute 设置")
	}
	if history[1].Timestamp.Before(cbc.InvokeStartTime()) {
		t.Fatal("失败时间不得早于 invoke 起始时间")
	}
}
