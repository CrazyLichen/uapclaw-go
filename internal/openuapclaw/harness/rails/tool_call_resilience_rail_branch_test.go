package rails

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/ability"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

type timeoutLikeError struct{}

func (timeoutLikeError) Error() string   { return "x" }
func (timeoutLikeError) Timeout() bool   { return true }
func (timeoutLikeError) Temporary() bool { return true }

type servertimeouterror struct{}

func (servertimeouterror) Error() string { return "x" }

func TestToolCallResilienceRail_GetCallbacksAndSafeCasts(t *testing.T) {
	rail, err := NewToolCallResilienceRail(3)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := rail.GetCallbacks()
	before := callbacks[agentinterfaces.CallbackBeforeToolCall]
	onExc := callbacks[agentinterfaces.CallbackOnToolException]
	if before == nil || onExc == nil {
		t.Fatal("应注册 before_tool_call 与 on_tool_exception 回调")
	}
	// 非预期回调载荷安全返回
	if err := before(context.Background(), "wrong-type"); err != nil {
		t.Fatalf("before 非预期载荷应忽略: %v", err)
	}
	if err := onExc(context.Background(), nil); err != nil {
		t.Fatalf("on_exception 非预期载荷应忽略: %v", err)
	}

	inputs := &agentinterfaces.ToolCallInputs{ToolCall: &llmschema.ToolCall{ID: "c1"}, ToolName: "read_file"}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
	rail.invokeRetryCount = 2
	if err := callbacks[agentinterfaces.CallbackBeforeToolCall](context.Background(), cbc); err != nil {
		t.Fatal(err)
	}
	if rail.invokeRetryCount != 0 {
		t.Fatalf("BeforeToolCall 应清零: %d", rail.invokeRetryCount)
	}
	cbc.SetException(errors.New("request timed out"))
	if err := callbacks[agentinterfaces.CallbackOnToolException](context.Background(), cbc); err != nil {
		t.Fatal(err)
	}
	if cbc.ConsumeRetryRequest() == nil {
		t.Fatal("超时异常应请求重试")
	}
}

func TestToolCallResilienceRail_ErrorTypeBranches(t *testing.T) {
	rail, _ := NewToolCallResilienceRail(2)
	if _, err := NewToolCallResilienceRail(1, 2); err == nil {
		t.Fatal("多参数构造应报错")
	}
	if toolResilienceExceptionTypeName(nil) != "" {
		t.Fatal("nil 异常类型名应为空")
	}

	// 可重试类型快速路径（timeout/deadline/connection/os）
	retryable := []error{
		context.DeadlineExceeded,
		os.ErrDeadlineExceeded,
		syscall.ETIMEDOUT,
		syscall.ECONNRESET,
		syscall.EPIPE,
		syscall.ECONNABORTED,
		io.ErrUnexpectedEOF,
		timeoutLikeError{},
		&net.OpError{Op: "dial", Net: "tcp", Err: timeoutLikeError{}},
		servertimeouterror{},
	}
	for _, exc := range retryable {
		if !isRetryableToolException(exc) {
			t.Fatalf("应判可重试: %T %v", exc, exc)
		}
	}
	if isRetryableToolException(nil) {
		t.Fatal("nil 异常不可重试")
	}

	// 不可重试的路径/参数/JSON 错误
	nonRetryable := []error{
		os.ErrPermission,
		os.ErrNotExist,
		syscall.EISDIR,
		syscall.EINVAL,
		&os.PathError{Op: "open", Err: syscall.EPERM},
		&os.PathError{Op: "open", Err: syscall.ENOENT},
		&os.PathError{Op: "open", Err: syscall.EISDIR},
		&strconv.NumError{Func: "Atoi", Num: "x", Err: strconv.ErrSyntax},
		&json.SyntaxError{},
	}
	for _, exc := range nonRetryable {
		if isRetryableToolException(exc) {
			t.Fatalf("不应判可重试: %T %v", exc, exc)
		}
	}

	// toolNameFromContext 异常分支与 OnToolException 非输入分支
	if toolNameFromContext(nil) != "" {
		t.Fatal("nil cbc 工具名应为空")
	}
	if toolNameFromContext(agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)) != "" {
		t.Fatal("非 ToolCallInputs 工具名应为空")
	}
	if err := rail.OnToolException(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := rail.OnToolException(context.Background(),
		agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)); err != nil {
		t.Fatal(err)
	}

	// AbilityExecutionError 的 tool_message 文本提取
	abilityErr := &ability.AbilityExecutionError{
		BaseError:   exception.NewBaseError(exception.StatusToolExecutionError, exception.WithMsg("outer")),
		ToolMessage: llmschema.NewToolMessage("call-a", "tool message: request timed out"),
	}
	inputs := &agentinterfaces.ToolCallInputs{ToolName: "read_file", ToolCall: &llmschema.ToolCall{ID: "call-a"}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
	cbc.SetException(abilityErr)
	if err := rail.OnToolException(context.Background(), cbc); err != nil {
		t.Fatal(err)
	}
	res := inputs.ToolResult.(map[string]any)
	if res["error"] != "tool message: request timed out" {
		t.Fatalf("应提取 tool_message 文本: %#v", res)
	}

	// 预算耗尽但无重试历史 -> 直接返回
	budget := 2
	cbc2 := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ToolCallInputs{ToolName: "read_file"}, nil)
	cbc2.SetRetryAttempt(budget)
	cbc2.SetException(errors.New("request timed out"))
	if err := rail.OnToolException(context.Background(), cbc2); err != nil {
		t.Fatal(err)
	}

	// 预算耗尽且有历史但 ToolCall 为 nil -> toolCallID 空
	cbc3 := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ToolCallInputs{
		ToolName: "read_file",
	}, nil)
	cbc3.SetRetryAttempt(budget)
	cbc3.SetException(errors.New("request timed out"))
	cbc3.AppendRetryRecord(agentinterfaces.RetryRecord{
		AttemptIndex: 0, ExceptionType: "TimeoutError", ExceptionMessage: "timeout", Timestamp: time.Now(),
	})
	if err := rail.OnToolException(context.Background(), cbc3); err != nil {
		t.Fatal(err)
	}

	// isNonIdempotent 的各提前返回分支
	if rail.isNonIdempotent(nil, "read_file") {
		t.Fatal("nil cbc 应返回 false")
	}
	if rail.isNonIdempotent(agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ToolCallInputs{}, nil), "read_file") {
		t.Fatal("无 agent 应返回 false")
	}
	if rail.isNonIdempotent(agentinterfaces.NewAgentCallbackContext(&fakeBaseAgent{}, &agentinterfaces.ToolCallInputs{}, nil), "read_file") {
		t.Fatal("无 ability manager 应返回 false")
	}
	card := tool.NewToolCard("idem", "idem", nil, nil)
	card.Idempotent = true
	mgr := &resilienceTestAbilityManager{cards: map[string]cschema.Ability{"read_file": card}}
	agent := &resilienceTestAgent{fakeBaseAgent: newFakeBaseAgent(), mgr: mgr}
	if rail.isNonIdempotent(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ToolCallInputs{}, nil), "read_file") {
		t.Fatal("idempotent=true 应可重试")
	}
}
