package rails

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// resilienceTestAbilityManager 只实现 Get 的 AbilityManager 桩（其余方法经嵌入接口占位）。
type resilienceTestAbilityManager struct {
	agentinterfaces.AbilityManagerInterface
	cards map[string]cschema.Ability
}

func (m *resilienceTestAbilityManager) Get(name string) cschema.Ability {
	if m == nil {
		return nil
	}
	return m.cards[name]
}

// resilienceTestAgent 覆写 AbilityManager 返回桩。
type resilienceTestAgent struct {
	*fakeBaseAgent
	mgr agentinterfaces.AbilityManagerInterface
}

func (a *resilienceTestAgent) AbilityManager() agentinterfaces.AbilityManagerInterface {
	return a.mgr
}

// TestToolCallResilienceRail_构造校验 验证 max_attempts 约束与默认值。
func TestToolCallResilienceRail_构造校验(t *testing.T) {
	if _, err := NewToolCallResilienceRail(0); err == nil {
		t.Fatal("max_attempts<1 必须报错")
	}
	rail, err := NewToolCallResilienceRail(3)
	if err != nil {
		t.Fatalf("合法构造失败: %v", err)
	}
	if rail.Priority() != 70 {
		t.Fatalf("priority=%d, want 70", rail.Priority())
	}
	def, err := NewToolCallResilienceRail()
	if err != nil || def.defaultMaxAttempts != 3 {
		t.Fatalf("默认 max_attempts 应为 3，got %+v err=%v", def, err)
	}
}

// TestToolCallResilienceRail_可重试判定与首次ToolResult填充 验证 timeout 标记触发重试且回填失败结果。
func TestToolCallResilienceRail_可重试判定与首次ToolResult填充(t *testing.T) {
	rail, err := NewToolCallResilienceRail(3)
	if err != nil {
		t.Fatal(err)
	}
	inputs := &agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{ID: "call-1", Name: "read_file"},
		ToolName: "read_file",
		ToolArgs: map[string]any{"file_path": "a.md"},
	}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
	cbc.SetInvokeStartTime(time.Now())
	cbc.SetException(fmt.Errorf("request timed out"))
	cbc.AppendRetryRecord(agentinterfaces.RetryRecord{
		AttemptIndex: 0, ExceptionType: "net.Error", ExceptionMessage: "request timed out", Timestamp: time.Now(),
	})
	if err := rail.OnToolException(context.Background(), cbc); err != nil {
		t.Fatalf("OnToolException: %v", err)
	}
	if cbc.ConsumeRetryRequest() == nil {
		t.Fatal("可重试异常在预算内应 request_retry")
	}
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok || result["success"] != false || result["error"] != "request timed out" {
		t.Fatalf("首次失败应填充 ToolResult map，got %#v", inputs.ToolResult)
	}
}

// TestToolCallResilienceRail_不可重试异常不改写 验证参数/权限类错误不请求重试。
func TestToolCallResilienceRail_不可重试异常不改写(t *testing.T) {
	rail, _ := NewToolCallResilienceRail(3)
	cases := []error{
		errors.New("invalid arguments: bad value"),
		&os.PathError{Op: "open", Path: "x", Err: syscall.EACCES},
		&json.UnmarshalTypeError{Value: "string", Type: reflect.TypeOf("")},
	}
	for _, exc := range cases {
		inputs := &agentinterfaces.ToolCallInputs{
			ToolCall: &llmschema.ToolCall{ID: "c2"}, ToolName: "read_file",
		}
		cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
		cbc.SetException(exc)
		_ = rail.OnToolException(context.Background(), cbc)
		if cbc.ConsumeRetryRequest() != nil {
			t.Fatalf("不可重试异常不应请求重试: %v", exc)
		}
		if inputs.ToolResult == nil {
			t.Fatalf("首次失败仍应填充 ToolResult: %v", exc)
		}
	}
}

// TestToolCallResilienceRail_预算耗尽摘要 验证重试耗尽生成 Retry Summary 且不回填重试。
func TestToolCallResilienceRail_预算耗尽摘要(t *testing.T) {
	rail, _ := NewToolCallResilienceRail(2)
	inputs := &agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{ID: "call-3", Name: "fetch"},
		ToolName: "fetch",
	}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
	start := time.Now().Add(-2 * time.Second)
	cbc.SetInvokeStartTime(start)
	cbc.SetRetryAttempt(1)
	cbc.SetException(fmt.Errorf("temporary timeout"))
	cbc.AppendRetryRecord(agentinterfaces.RetryRecord{
		AttemptIndex: 0, ExceptionType: "TimeoutError", ExceptionMessage: "temporary timeout", Timestamp: start,
	})
	cbc.AppendRetryRecord(agentinterfaces.RetryRecord{
		AttemptIndex: 1, ExceptionType: "TimeoutError", ExceptionMessage: "temporary timeout", Timestamp: time.Now(),
	})
	if err := rail.OnToolException(context.Background(), cbc); err != nil {
		t.Fatalf("OnToolException: %v", err)
	}
	if cbc.ConsumeRetryRequest() != nil {
		t.Fatal("预算耗尽不应请求重试")
	}
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok {
		t.Fatalf("ToolResult 类型错误: %#v", inputs.ToolResult)
	}
	summary, _ := result["error"].(string)
	if !strings.Contains(summary, "[Retry Summary] 2 attempt(s) failed") ||
		!strings.Contains(summary, "Attempt 1: TimeoutError - temporary timeout") {
		t.Fatalf("Retry Summary 不符: %q", summary)
	}
	if inputs.ToolMsg == nil || inputs.ToolMsg.ToolCallID != "call-3" {
		t.Fatalf("ToolMsg 应写入且带 tool_call_id: %#v", inputs.ToolMsg)
	}
}

// TestToolCallResilienceRail_非幂等跳过 验证卡片 idempotent=false 永不重试。
func TestToolCallResilienceRail_非幂等跳过(t *testing.T) {
	rail, _ := NewToolCallResilienceRail(3)
	card := tool.NewToolCard("write_file", "write", nil, nil)
	card.Idempotent = false
	mgr := &resilienceTestAbilityManager{
		AbilityManagerInterface: nil,
		cards:                   map[string]cschema.Ability{"write_file": card},
	}
	agent := &resilienceTestAgent{fakeBaseAgent: newFakeBaseAgent(), mgr: mgr}
	inputs := &agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{ID: "call-4", Name: "write_file"},
		ToolName: "write_file",
	}
	cbc := agentinterfaces.NewAgentCallbackContext(agent, inputs, nil)
	cbc.SetException(fmt.Errorf("request timed out"))
	if err := rail.OnToolException(context.Background(), cbc); err != nil {
		t.Fatalf("OnToolException: %v", err)
	}
	if cbc.ConsumeRetryRequest() != nil {
		t.Fatal("非幂等工具不得重试")
	}
	if inputs.ToolResult == nil {
		t.Fatal("首次失败仍应填充 ToolResult")
	}
}

// TestToolCallResilienceRail_BeforeToolCall重置 验证重试计数清零。
func TestToolCallResilienceRail_BeforeToolCall重置(t *testing.T) {
	rail, _ := NewToolCallResilienceRail(3)
	rail.invokeRetryCount = 2
	if err := rail.BeforeToolCall(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if rail.invokeRetryCount != 0 {
		t.Fatalf("invokeRetryCount 未重置: %d", rail.invokeRetryCount)
	}
}
