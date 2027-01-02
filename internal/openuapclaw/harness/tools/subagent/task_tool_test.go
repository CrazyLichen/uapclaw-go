package subagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// taskToolParentAgent TaskTool 测试用父代理替身。
type taskToolParentAgent struct {
	fakeDeepAgentProvider
	// createdSubagent CreateSubagent 返回的子代理
	createdSubagent interfaces.DeepAgentInterface
	// createErr CreateSubagent 返回的错误
	createErr error
	// createTypes 记录创建时的子代理类型
	createTypes []string
	// createSubSessionIDs 记录创建时的子会话标识
	createSubSessionIDs []string
}

// taskToolStreamingSubagent 支持 Stream 的测试子代理替身。
type taskToolStreamingSubagent struct {
	fakeDeepAgentProvider
	// card 子代理卡片
	card *agentschema.AgentCard
	// streamChunks 预设的流块
	streamChunks []stream.Schema
	// streamErr Stream 创建时返回的错误
	streamErr error
	// invokeResult Invoke 返回的结果
	invokeResult map[string]any
	// invokeErr Invoke 返回的错误
	invokeErr error
	// streamCalls Stream 调用次数
	streamCalls int
	// invokeCalls Invoke 调用次数
	invokeCalls int
	// lastStreamInputs 最近一次 Stream 入参
	lastStreamInputs map[string]any
	// lastStreamOpts 最近一次 Stream 选项
	lastStreamOpts []agentinterfaces.AgentOption
	// lastInvokeInputs 最近一次 Invoke 入参
	lastInvokeInputs map[string]any
	// lastInvokeOpts 最近一次 Invoke 选项
	lastInvokeOpts []agentinterfaces.AgentOption
	// prepareCalls PrepareTaskResources 调用次数
	prepareCalls int
	// prepareErr PrepareTaskResources 返回的错误
	prepareErr error
	// cleanupCalls CleanupTaskResources 调用次数
	cleanupCalls int
}

// taskToolInvokeOnlySubagent 仅实现 Invoke、不支持 Stream 的测试子代理替身。
type taskToolInvokeOnlySubagent struct {
	fakeDeepAgentProvider
	// card 子代理卡片
	card *agentschema.AgentCard
	// invokeResult Invoke 返回的结果
	invokeResult map[string]any
	// invokeErr Invoke 返回的错误
	invokeErr error
	// invokeFunc 自定义 Invoke 行为（优先于 invokeResult/invokeErr）
	invokeFunc func(ctx context.Context) (map[string]any, error)
	// invokeCalls Invoke 调用次数
	invokeCalls int
	// lastInputs 最近一次 Invoke 入参
	lastInputs map[string]any
	// lastOpts 最近一次 Invoke 选项
	lastOpts []agentinterfaces.AgentOption
	// prepareCalls PrepareTaskResources 调用次数
	prepareCalls int
	// prepareErr PrepareTaskResources 返回的错误
	prepareErr error
	// cleanupCalls CleanupTaskResources 调用次数
	cleanupCalls int
}

// fakeTaskToolChunkForwarder 测试用流块转发器。
type fakeTaskToolChunkForwarder struct {
	// forwarded 已转发的流块
	forwarded []stream.Schema
	// flushCalls Flush 调用次数
	flushCalls int
}

// fakeTaskToolEventHook 测试用同步 TaskTool 事件钩子。
type fakeTaskToolEventHook struct {
	// calls Invoke 调用次数
	calls int
	// requests 收到的请求
	requests []TaskToolEventRequest
	// forwarder 传给 run 的转发器
	forwarder TaskToolChunkForwarder
	// ran run 调用次数
	ran int
	// lastResult run 返回的结果
	lastResult map[string]any
	// lastErr run 返回的错误
	lastErr error
}

// taskToolDeadlineSession 可注入外层期限状态的会话替身。
type taskToolDeadlineSession struct {
	fakeHandlerSess
	// deadline 任意 GetState 返回值
	deadline any
}

// taskToolMapSchema 非 OutputSchema 的流块（走 ToMap 兜底）。
type taskToolMapSchema struct {
	// chunkType 流块类型
	chunkType string
	// payload 流块载荷
	payload any
}

// ──────────────────────────── 常量 ────────────────────────────

// 编译期断言：TaskTool 实现 tool.Tool。
var _ tool.Tool = (*TaskTool)(nil)

// ──────────────────────────── 测试 ────────────────────────────

// TestBuildSubSessionID 校验 sticky、随机与显式 resume 的子会话 ID 规则。
func TestBuildSubSessionID(t *testing.T) {
	t.Run("verification_agent 粘性确定性 ID", func(t *testing.T) {
		got, err := buildSubSessionID("sess-456", "verification_agent", "")
		if err != nil {
			t.Fatalf("不应返回错误: %v", err)
		}
		if got != "sess-456_sub_verification_agent" {
			t.Fatalf("got=%q", got)
		}
	})

	t.Run("browser_agent 非粘性带随机后缀", func(t *testing.T) {
		got, err := buildSubSessionID("sess-123", "browser_agent", "")
		if err != nil {
			t.Fatalf("不应返回错误: %v", err)
		}
		prefix := "sess-123_sub_browser_agent_"
		if !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+8 {
			t.Fatalf("got=%q，期望前缀 %q 且 8 位后缀", got, prefix)
		}
	})

	t.Run("其他类型带随机后缀", func(t *testing.T) {
		got, err := buildSubSessionID("sess-789", "explore", "")
		if err != nil {
			t.Fatalf("不应返回错误: %v", err)
		}
		prefix := "sess-789_sub_explore_"
		if !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+8 {
			t.Fatalf("got=%q，期望前缀 %q 且 8 位后缀", got, prefix)
		}
	})

	t.Run("显式 resume 合法", func(t *testing.T) {
		got, err := buildSubSessionID("sess", "browser_agent", "sess_sub_browser_agent_abc12345")
		if err != nil {
			t.Fatalf("不应返回错误: %v", err)
		}
		if got != "sess_sub_browser_agent_abc12345" {
			t.Fatalf("got=%q", got)
		}
		got, err = buildSubSessionID("sess", "cua_agent", "sess_sub_cua_agent_deadbeef")
		if err != nil || got != "sess_sub_cua_agent_deadbeef" {
			t.Fatalf("got=%q err=%v", got, err)
		}
	})

	t.Run("显式 resume 非法", func(t *testing.T) {
		if _, err := buildSubSessionID("sess", "code", "sess_sub_code_abc"); err == nil ||
			err.Error() != "resume_task_id is not valid for this parent task" {
			t.Fatalf("err=%v", err)
		}
		if _, err := buildSubSessionID("sess", "browser_agent", "other_sub_browser_agent_abc"); err == nil ||
			err.Error() != "resume_task_id is not valid for this parent task" {
			t.Fatalf("err=%v", err)
		}
	})
}

// TestBuildSubSessionID_随机后缀不重复 校验随机后缀不重复。
func TestBuildSubSessionID_随机后缀不重复(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 50; i++ {
		id, err := buildSubSessionID("sess", "explore", "")
		if err != nil {
			t.Fatalf("不应返回错误: %v", err)
		}
		seen[id] = struct{}{}
	}
	if len(seen) < 10 {
		t.Errorf("50 次生成仅有 %d 个不同值", len(seen))
	}
}

// TestResolveSubagentTaskTimeoutS 校验环境变量覆盖与非法值回退默认。
func TestResolveSubagentTaskTimeoutS(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want float64
	}{
		{name: "未设置取默认", env: "", want: DefaultSubagentTaskTimeoutS},
		{name: "空白取默认", env: "   ", want: DefaultSubagentTaskTimeoutS},
		{name: "合法整数", env: "123", want: 123},
		{name: "合法小数", env: "1800.5", want: 1800.5},
		{name: "非数字回退", env: "abc", want: DefaultSubagentTaskTimeoutS},
		{name: "零回退", env: "0", want: DefaultSubagentTaskTimeoutS},
		{name: "负数回退", env: "-5", want: DefaultSubagentTaskTimeoutS},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(SubagentTaskTimeoutEnv, tc.env)
			if got := ResolveSubagentTaskTimeoutS(); got != tc.want {
				t.Fatalf("got=%v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestNewTaskTool 测试创建 TaskTool 实例与卡片超时属性。
func TestNewTaskTool(t *testing.T) {
	t.Setenv(SubagentTaskTimeoutEnv, "")
	agent := &taskToolParentAgent{}
	toolInstance := NewTaskTool(agent, "explore", "cn", "test-agent-id", nil)
	if toolInstance == nil {
		t.Fatal("NewTaskTool 不应返回 nil")
	}
	card := toolInstance.Card()
	if card.Name != "task_tool" {
		t.Fatalf("name=%q", card.Name)
	}
	if card.ID != "TaskTool_test-agent-id" {
		t.Fatalf("id=%q", card.ID)
	}
	resilience, ok := card.Properties["resilience"].(map[string]any)
	if !ok {
		t.Fatalf("resilience=%#v", card.Properties["resilience"])
	}
	if got := resilience["timeout_s"]; got != DefaultSubagentTaskTimeoutS {
		t.Fatalf("timeout_s=%#v，期望 %v", got, DefaultSubagentTaskTimeoutS)
	}
}

// TestNewTaskTool_卡片超时读取环境变量 校验环境变量覆盖卡片超时。
func TestNewTaskTool_卡片超时读取环境变量(t *testing.T) {
	t.Setenv(SubagentTaskTimeoutEnv, "1800")
	toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "en", "a1", nil)
	resilience, _ := toolInstance.Card().Properties["resilience"].(map[string]any)
	if got := resilience["timeout_s"]; got != 1800.0 {
		t.Fatalf("timeout_s=%#v", got)
	}
}

// TestTaskTool_基类方法 校验 Stream 不支持与 GetCallTimeout 沿用默认。
func TestTaskTool_基类方法(t *testing.T) {
	toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "cn", "a1", nil)
	if _, err := toolInstance.Stream(context.Background(), nil); err == nil {
		t.Fatal("期望 Stream 返回错误")
	} else {
		var baseErr *exception.BaseError
		if !errors.As(err, &baseErr) || baseErr.Status() != exception.StatusToolStreamNotSupported {
			t.Fatalf("err=%v", err)
		}
	}
	if got := toolInstance.GetCallTimeout(nil, 42); got != 42 {
		t.Fatalf("timeout=%v", got)
	}
}

// TestTaskTool_Invoke_会话与入参校验 校验会话校验优先于入参解析与必填错误文案。
func TestTaskTool_Invoke_会话与入参校验(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}
	toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "cn", "a1", nil)

	_, err := toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type":    "code",
		"task_description": "run task",
	})
	assertTaskToolError(t, err, "TaskTool requires a valid session in kwargs")

	_, err = toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type": "code",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "Both 'subagent_type' and 'task' are required")

	_, err = toolInstance.Invoke(context.Background(), map[string]any{
		"task_description": "run task",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "Both 'subagent_type' and 'task' are required")

	_, err = toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type":    "",
		"task_description": "run task",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "Both 'subagent_type' and 'task' are required")

	_, err = toolInstance.Invoke(context.Background(), nil, tool.WithToolSession(session))
	assertTaskToolError(t, err, "Invalid inputs type: <nil>")

	// 会话校验在入参校验之前
	_, err = toolInstance.Invoke(context.Background(), nil)
	assertTaskToolError(t, err, "TaskTool requires a valid session in kwargs")
}

// TestTaskTool_Invoke_允许类型 校验允许类型集合拒绝、空集合语义与动态设置。
func TestTaskTool_Invoke_允许类型(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}

	t.Run("非空集合拒绝未授权类型", func(t *testing.T) {
		parent := &taskToolParentAgent{}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", []string{"browser_agent"})
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent type 'code' is not available through task_tool")
		if len(parent.createTypes) != 0 {
			t.Fatalf("拒绝前不应创建子代理: %v", parent.createTypes)
		}
	})

	t.Run("nil 集合允许全部并忽略空白项", func(t *testing.T) {
		sub := &taskToolInvokeOnlySubagent{invokeResult: map[string]any{"output": "ok"}}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if len(parent.createTypes) != 1 || parent.createTypes[0] != "code" {
			t.Fatalf("created=%v", parent.createTypes)
		}

		toolInstance.SetAllowedSubagentTypes([]string{"  code ", "", "  "})
		sub.invokeCalls = 0
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("空白清理后应允许 code: %v", err)
		}
	})

	t.Run("空非 nil 集合拒绝全部", func(t *testing.T) {
		toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "cn", "a1", []string{})
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent type 'code' is not available through task_tool")
	})

	t.Run("类型空白裁剪后匹配", func(t *testing.T) {
		sub := &taskToolInvokeOnlySubagent{invokeResult: map[string]any{"output": "ok"}}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", []string{"code"})
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "  code  ",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if len(parent.createTypes) != 1 || parent.createTypes[0] != "code" {
			t.Fatalf("created=%v", parent.createTypes)
		}
	})
}

// TestTaskTool_Invoke_恢复参数校验 校验 resume_task_id 支持范围与前缀校验。
func TestTaskTool_Invoke_恢复参数校验(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}
	toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "cn", "a1", nil)

	_, err := toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type":    "code",
		"task_description": "run task",
		"resume_task_id":   "parent_session_sub_code_x",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "'resume_task_id' is supported only for ['browser_agent', 'cua_agent']")

	sub := &taskToolInvokeOnlySubagent{invokeResult: map[string]any{"output": "ok"}}
	parent := &taskToolParentAgent{createdSubagent: sub}
	toolInstance = NewTaskTool(parent, "code", "cn", "a1", nil)
	_, err = toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type":    "cua_agent",
		"task_description": "run task",
		"resume_task_id":   "bad_prefix",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "resume_task_id is not valid for this parent task")
	if len(parent.createTypes) != 0 {
		t.Fatalf("非法 resume 不应创建子代理: %v", parent.createTypes)
	}
}

// TestTaskTool_Invoke_可观测流 校验优先走 Stream、结果字段与脱敏日志数据。
func TestTaskTool_Invoke_可观测流(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}

	t.Run("llm_output 与 answer 只返回终态答案", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "intermediate"}},
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "final", "result_type": "answer"}},
			},
		}
		sub.card.ID = "sub_id"
		sub.card.Name = "test_agent"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)

		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if result["success"] != true {
			t.Fatalf("success=%#v", result["success"])
		}
		if result["__mapped_content"] != "final" {
			t.Fatalf("mapped=%#v", result["__mapped_content"])
		}
		data, _ := result["data"].(map[string]any)
		if data["output"] != "final" || data["agent_id"] != "sub_id" ||
			data["subagent_type"] != "code" {
			t.Fatalf("data=%#v", data)
		}
		subSessionID, _ := data["sub_session_id"].(string)
		if !strings.HasPrefix(subSessionID, "parent_session_sub_code_") {
			t.Fatalf("sub_session_id=%q", subSessionID)
		}
		if sub.streamCalls != 1 || sub.invokeCalls != 0 {
			t.Fatalf("stream=%d invoke=%d", sub.streamCalls, sub.invokeCalls)
		}
		if sub.lastStreamInputs["query"] != "run task" ||
			sub.lastStreamInputs["conversation_id"] != subSessionID {
			t.Fatalf("inputs=%#v", sub.lastStreamInputs)
		}
		if _, hasParent := sub.lastStreamInputs["parent_session_id"]; hasParent {
			t.Fatalf("affinity 关闭时不应带 parent_session_id: %#v", sub.lastStreamInputs)
		}
		if len(sub.lastStreamOpts) != 0 {
			t.Fatalf("无子会话时不应传 WithSession: %d", len(sub.lastStreamOpts))
		}
		if sub.prepareCalls != 1 || sub.cleanupCalls != 1 {
			t.Fatalf("prepare=%d cleanup=%d", sub.prepareCalls, sub.cleanupCalls)
		}
	})

	t.Run("指针流块与 llm_output 拼接兜底", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				&stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "part-1"}},
				&stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "part-2"}},
				&stream.OutputSchema{Type: "other", Payload: map[string]any{"ignored": true}},
			},
		}
		sub.card.ID = "ptr_id"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		data := result["data"].(map[string]any)
		if data["output"] != "part-1part-2" || result["__mapped_content"] != "part-1part-2" {
			t.Fatalf("data=%#v mapped=%#v", data, result["__mapped_content"])
		}
	})

	t.Run("answer 的 content 回填 output 且空输出兜底文案", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"content": "from content"}},
			},
		}
		sub.card.ID = "content_id"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if result["__mapped_content"] != "from content" {
			t.Fatalf("mapped=%#v", result["__mapped_content"])
		}

		emptySub := &taskToolStreamingSubagent{card: &agentschema.AgentCard{}}
		emptySub.card.ID = "empty_id"
		parent = &taskToolParentAgent{createdSubagent: emptySub}
		toolInstance = NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err = toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if result["__mapped_content"] != "Subagent finished without output." {
			t.Fatalf("mapped=%#v", result["__mapped_content"])
		}
	})

	t.Run("answer 带 authoritative_browser_result 的错误语义不报错", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{
					Type: "answer",
					Payload: map[string]any{
						"output":                       "browser failed",
						"result_type":                  "error",
						"authoritative_browser_result": map[string]any{"status": "failed"},
					},
				},
			},
		}
		sub.card.ID = "browser_id"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		data := result["data"].(map[string]any)
		if data["output"] != "browser failed" {
			t.Fatalf("data=%#v", data)
		}
	})
}

// TestTaskTool_Invoke_流错误与失败语义 校验流内错误、流异常与 Invoke 回落。
func TestTaskTool_Invoke_流错误与失败语义(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}

	t.Run("answer result_type=error 无浏览器结果 → TOOL_TASK_TOOL_INVOKED", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "stream failed", "result_type": "error"}},
			},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent code execution failed: [182505] task tool invoked failed, error='stream failed'")
		if sub.cleanupCalls != 1 {
			t.Fatalf("cleanup=%d", sub.cleanupCalls)
		}
	})

	t.Run("answer result_type=error 且 output 为空 → subagent failed", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"result_type": "error"}},
			},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent code execution failed: [182505] task tool invoked failed, error='subagent failed'")
	})

	t.Run("Stream 创建错误 → 执行失败文案", func(t *testing.T) {
		streamErr := errors.New("stream boom")
		sub := &taskToolStreamingSubagent{card: &agentschema.AgentCard{}, streamErr: streamErr}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent code execution failed: stream boom")
		if !errors.Is(err, streamErr) {
			t.Fatalf("应保留 cause: %v", err)
		}
		if sub.cleanupCalls != 1 {
			t.Fatalf("cleanup=%d", sub.cleanupCalls)
		}
	})

	t.Run("仅 Invoke 的子代理回落 Invoke", func(t *testing.T) {
		sub := &taskToolInvokeOnlySubagent{
			card:         &agentschema.AgentCard{},
			invokeResult: map[string]any{"output": "done"},
		}
		sub.card.ID = "test_id"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		data := result["data"].(map[string]any)
		if data["output"] != "done" || data["agent_id"] != "test_id" || result["__mapped_content"] != "done" {
			t.Fatalf("result=%#v", result)
		}
		if sub.invokeCalls != 1 || sub.lastInputs["query"] != "run task" {
			t.Fatalf("invoke=%d inputs=%#v", sub.invokeCalls, sub.lastInputs)
		}
		if sub.prepareCalls != 1 || sub.cleanupCalls != 1 {
			t.Fatalf("prepare=%d cleanup=%d", sub.prepareCalls, sub.cleanupCalls)
		}
	})

	t.Run("Invoke 错误 → 执行失败文案", func(t *testing.T) {
		invokeErr := errors.New("assert.AnError")
		sub := &taskToolInvokeOnlySubagent{card: &agentschema.AgentCard{}, invokeErr: invokeErr}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent code execution failed: assert.AnError")
		if !errors.Is(err, invokeErr) {
			t.Fatalf("应保留 cause: %v", err)
		}
		if sub.cleanupCalls != 1 {
			t.Fatalf("cleanup=%d", sub.cleanupCalls)
		}
	})

	t.Run("prepare_task_resources 失败 → 执行失败且仍清理", func(t *testing.T) {
		prepErr := errors.New("prepare failed")
		sub := &taskToolInvokeOnlySubagent{card: &agentschema.AgentCard{}, prepareErr: prepErr}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		assertTaskToolError(t, err, "Subagent code execution failed: prepare failed")
		if !errors.Is(err, prepErr) {
			t.Fatalf("应保留 cause: %v", err)
		}
		if sub.cleanupCalls != 1 || sub.invokeCalls != 0 {
			t.Fatalf("cleanup=%d invoke=%d", sub.cleanupCalls, sub.invokeCalls)
		}
	})
}

// TestTaskTool_Invoke_创建失败 校验创建失败文案与 TOOL_TASK_TOOL_INVOKED。
func TestTaskTool_Invoke_创建失败(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}
	createErr := errors.New("no such agent")
	parent := &taskToolParentAgent{createErr: createErr}
	toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
	_, err := toolInstance.Invoke(context.Background(), map[string]any{
		"subagent_type":    "code",
		"task_description": "run task",
	}, tool.WithToolSession(session))
	assertTaskToolError(t, err, "Subagent code creation failed: no such agent")
	if !errors.Is(err, createErr) {
		t.Fatalf("应保留 cause: %v", err)
	}
	if len(parent.createTypes) != 1 || parent.createTypes[0] != "code" {
		t.Fatalf("created=%v", parent.createTypes)
	}
	if !strings.HasPrefix(parent.createSubSessionIDs[0], "parent_session_sub_code_") {
		t.Fatalf("subSessionID=%q", parent.createSubSessionIDs[0])
	}
}

// TestTaskTool_Invoke_外层期限 校验父会话状态中的外层期限触发超时与清理。
func TestTaskTool_Invoke_外层期限(t *testing.T) {
	t.Run("期限已过立即超时", func(t *testing.T) {
		session := &taskToolDeadlineSession{
			fakeHandlerSess: fakeHandlerSess{sessionID: "parent_session"},
			deadline:        float64(time.Now().UnixNano())/1e9 - 1,
		}
		sub := &taskToolInvokeOnlySubagent{
			card: &agentschema.AgentCard{},
			invokeFunc: func(ctx context.Context) (map[string]any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		_, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v，期望 DeadlineExceeded", err)
		}
		if sub.cleanupCalls != 1 {
			t.Fatalf("cleanup=%d", sub.cleanupCalls)
		}
	})

	t.Run("非法或非正期限忽略", func(t *testing.T) {
		for _, deadline := range []any{nil, "abc", float64(0), float64(-1), int(0)} {
			session := &taskToolDeadlineSession{
				fakeHandlerSess: fakeHandlerSess{sessionID: "parent_session"},
				deadline:        deadline,
			}
			sub := &taskToolInvokeOnlySubagent{
				card:         &agentschema.AgentCard{},
				invokeResult: map[string]any{"output": "ok"},
			}
			parent := &taskToolParentAgent{createdSubagent: sub}
			toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
			if _, err := toolInstance.Invoke(context.Background(), map[string]any{
				"subagent_type":    "code",
				"task_description": "run task",
			}, tool.WithToolSession(session)); err != nil {
				t.Fatalf("deadline=%#v 不应报错: %v", deadline, err)
			}
		}
	})

	t.Run("正值 int 期限生效", func(t *testing.T) {
		session := &taskToolDeadlineSession{
			fakeHandlerSess: fakeHandlerSess{sessionID: "parent_session"},
			deadline:        int(time.Now().Unix()) + 60,
		}
		sub := &taskToolInvokeOnlySubagent{
			card:         &agentschema.AgentCard{},
			invokeResult: map[string]any{"output": "ok"},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
	})
}

// TestTaskTool_Invoke_事件钩子 校验钩子入参、流块转发与无流子代理路径。
func TestTaskTool_Invoke_事件钩子(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}

	t.Run("钩子包装流式子代理并转发全部流块", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "thinking"}},
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "final"}},
			},
		}
		sub.card.ID = "hook_sub_id"
		sub.card.Name = "Explore Agent"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		forwarder := &fakeTaskToolChunkForwarder{}
		hook := &fakeTaskToolEventHook{forwarder: forwarder}
		SetTaskToolEventHook(hook)
		t.Cleanup(func() { SetTaskToolEventHook(nil) })

		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run hook task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if result["__mapped_content"] != "final" {
			t.Fatalf("result=%#v", result)
		}
		if hook.calls != 1 || hook.ran != 1 {
			t.Fatalf("calls=%d ran=%d", hook.calls, hook.ran)
		}
		req := hook.requests[0]
		if req.ParentSession != session {
			t.Fatalf("ParentSession 不匹配")
		}
		if req.ParentSessionID != "parent_session" || req.NormalizedType != "code" ||
			req.TaskDescription != "run hook task" || req.DisplayName != "Explore Agent" {
			t.Fatalf("req=%#v", req)
		}
		data := result["data"].(map[string]any)
		if req.SubSessionID != data["sub_session_id"] {
			t.Fatalf("SubSessionID=%q data=%#v", req.SubSessionID, data)
		}
		if req.Subagent != sub || req.TaskTool != toolInstance {
			t.Fatalf("Subagent/TaskTool 不匹配")
		}
		if len(forwarder.forwarded) != 2 || forwarder.flushCalls != 1 {
			t.Fatalf("forwarded=%d flush=%d", len(forwarder.forwarded), forwarder.flushCalls)
		}
	})

	t.Run("仅 Invoke 子代理仍有钩子但不转发流块", func(t *testing.T) {
		sub := &taskToolInvokeOnlySubagent{
			card:         &agentschema.AgentCard{},
			invokeResult: map[string]any{"output": "done"},
		}
		sub.card.ID = "invoke_only"
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		forwarder := &fakeTaskToolChunkForwarder{}
		hook := &fakeTaskToolEventHook{forwarder: forwarder}
		SetTaskToolEventHook(hook)
		t.Cleanup(func() { SetTaskToolEventHook(nil) })

		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run hook task",
		}, tool.WithToolSession(session))
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if result["__mapped_content"] != "done" {
			t.Fatalf("result=%#v", result)
		}
		if hook.calls != 1 || hook.ran != 1 {
			t.Fatalf("calls=%d ran=%d", hook.calls, hook.ran)
		}
		if len(forwarder.forwarded) != 0 || forwarder.flushCalls != 0 {
			t.Fatalf("forwarded=%d flush=%d", len(forwarder.forwarded), forwarder.flushCalls)
		}
		if hook.requests[0].DisplayName != "code" {
			t.Fatalf("DisplayName=%q", hook.requests[0].DisplayName)
		}
	})

	t.Run("钩子报错原样返回且清理执行", func(t *testing.T) {
		hook := &fakeTaskToolEventHook{}
		SetTaskToolEventHook(hook)
		t.Cleanup(func() { SetTaskToolEventHook(nil) })
		sub := &taskToolStreamingSubagent{
			card:         &agentschema.AgentCard{},
			streamChunks: []stream.Schema{stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "x"}}},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if hook.lastErr != nil || hook.lastResult == nil {
			t.Fatalf("lastErr=%v lastResult=%#v", hook.lastErr, hook.lastResult)
		}
	})

	t.Run("nil 钩子直通且 typed nil 视为未安装", func(t *testing.T) {
		SetTaskToolEventHook(nil)
		SetTaskToolEventHook((*fakeTaskToolEventHook)(nil))
		t.Cleanup(func() { SetTaskToolEventHook(nil) })
		sub := &taskToolInvokeOnlySubagent{
			card:         &agentschema.AgentCard{},
			invokeResult: map[string]any{"output": "direct"},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
		result, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session))
		if err != nil || result["__mapped_content"] != "direct" {
			t.Fatalf("result=%#v err=%v", result, err)
		}
	})
}

// TestTaskTool_辅助函数 校验摘要、渲染、流块解析与输入构造等边界。
func TestTaskTool_辅助函数(t *testing.T) {
	t.Run("summarizeTaskDescription", func(t *testing.T) {
		empty := summarizeTaskDescription(nil)
		if empty["redacted"] != true || empty["length"] != 0 || empty["sha256_12"] != "" {
			t.Fatalf("empty=%#v", empty)
		}
		text := "中文任务abc😀"
		got := summarizeTaskDescription(text)
		sum := sha256.Sum256([]byte(text))
		wantHash := hex.EncodeToString(sum[:])[:12]
		if got["length"] != len([]rune(text)) || got["sha256_12"] != wantHash {
			t.Fatalf("got=%#v wantHash=%s", got, wantHash)
		}
		if num := summarizeTaskDescription(42); num["length"] != 2 {
			t.Fatalf("num=%#v", num)
		}
	})

	t.Run("renderTaskPayloadText 与 renderTaskOutputText", func(t *testing.T) {
		if got := renderTaskPayloadText(nil); got != "" {
			t.Fatalf("nil=%q", got)
		}
		if got := renderTaskPayloadText(map[string]any{"content": "hello"}); got != "hello" {
			t.Fatalf("content=%q", got)
		}
		if got := renderTaskPayloadText(map[string]any{"content": nil}); got != "" {
			t.Fatalf("nil content=%q", got)
		}
		if got := renderTaskPayloadText(map[string]any{"a": 1, "b": "中文"}); got != `{"a": 1, "b": "中文"}` {
			t.Fatalf("json=%q", got)
		}
		if got := renderTaskOutputText(""); got != "Subagent finished without output." {
			t.Fatalf("empty output=%q", got)
		}
		if got := renderTaskOutputText("ok"); got != "ok" {
			t.Fatalf("ok output=%q", got)
		}
	})

	t.Run("buildSubagentInputs", func(t *testing.T) {
		base := buildSubagentInputs("task", "sub", "parent", "inv-1", false)
		if base["query"] != "task" || base["conversation_id"] != "sub" {
			t.Fatalf("base=%#v", base)
		}
		if _, ok := base["parent_session_id"]; ok {
			t.Fatalf("不应含 parent_session_id: %#v", base)
		}
		aff := buildSubagentInputs("task", "sub", "cache-parent", "inv-1", true)
		if aff["parent_session_id"] != "cache-parent" || aff["delegation_id"] != "sub" ||
			aff["parent_invocation_id"] != "inv-1" {
			t.Fatalf("aff=%#v", aff)
		}
		affNoInv := buildSubagentInputs("task", "sub", "cache-parent", "", true)
		if _, ok := affNoInv["parent_invocation_id"]; ok {
			t.Fatalf("空 invocation 不应写入: %#v", affNoInv)
		}
	})

	t.Run("extractStreamChunk 兜底与 nil", func(t *testing.T) {
		if _, _, ok := extractStreamChunk(nil); ok {
			t.Fatal("nil chunk 不应解析成功")
		}
		if _, _, ok := extractStreamChunk((*stream.OutputSchema)(nil)); ok {
			t.Fatal("nil 指针不应解析成功")
		}
		chunkType, payload, ok := extractStreamChunk(&taskToolMapSchema{
			chunkType: "answer",
			payload:   map[string]any{"output": "fallback"},
		})
		if !ok || chunkType != "answer" || payload["output"] != "fallback" {
			t.Fatalf("type=%q payload=%#v ok=%v", chunkType, payload, ok)
		}
		if _, _, ok := extractStreamChunk(&taskToolMapSchema{
			chunkType: "answer",
			payload:   "not-a-map",
		}); ok {
			t.Fatal("非 map payload 不应解析成功")
		}
	})

	t.Run("taskToolDisplayName 与 subject 展示名", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{card: &agentschema.AgentCard{}}
		sub.card.Name = "Named"
		if got := taskToolDisplayName(sub, "code"); got != "Named" {
			t.Fatalf("name=%q", got)
		}
		sub.card.Name = ""
		if got := taskToolSubjectDisplayName(sub, "code"); got != "code" {
			t.Fatalf("subject=%q", got)
		}
		if got := taskToolDisplayName(sub, "code"); got != "code" {
			t.Fatalf("display=%q", got)
		}
		if got := taskToolDisplayName(nil, ""); got != "subagent" {
			t.Fatalf("fallback=%q", got)
		}
	})

	t.Run("readOuterDeadline", func(t *testing.T) {
		if _, ok := readOuterDeadline(&fakeHandlerSess{sessionID: "s"}); ok {
			t.Fatal("nil 状态不应命中")
		}
		cases := []struct {
			value any
			ok    bool
			want  float64
		}{
			{value: float64(123.5), ok: true, want: 123.5},
			{value: float32(12.5), ok: true, want: 12.5},
			{value: int64(99), ok: true, want: 99},
			{value: int32(88), ok: true, want: 88},
			{value: int(77), ok: true, want: 77},
			{value: float64(0), ok: false},
			{value: float64(-1), ok: false},
			{value: "abc", ok: false},
		}
		for _, tc := range cases {
			session := &taskToolDeadlineSession{
				fakeHandlerSess: fakeHandlerSess{sessionID: "s"},
				deadline:        tc.value,
			}
			got, ok := readOuterDeadline(session)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Fatalf("value=%#v got=%v ok=%v", tc.value, got, ok)
			}
		}
	})

	t.Run("formatPythonStringList", func(t *testing.T) {
		if got := formatPythonStringList([]string{"browser_agent", "cua_agent"}); got != "['browser_agent', 'cua_agent']" {
			t.Fatalf("got=%q", got)
		}
	})

	t.Run("taskToolInvokedError 与 executionFailed", func(t *testing.T) {
		err := taskToolInvokedError("reason-x", nil)
		if err.Status() != exception.StatusToolTaskToolInvoked || err.Params()["reason"] != "reason-x" {
			t.Fatalf("err=%#v", err)
		}
		cause := errors.New("cause-y")
		err = taskToolExecutionFailed("code", cause)
		if err.Params()["reason"] != "Subagent code execution failed: cause-y" || !errors.Is(err, cause) {
			t.Fatalf("err=%#v", err)
		}
	})

	t.Run("extractTaskToolSession", func(t *testing.T) {
		session := &fakeHandlerSess{sessionID: "sess-x"}
		if got := extractTaskToolSession([]tool.ToolOption{tool.WithToolSession(session)}); got != session {
			t.Fatalf("session=%#v", got)
		}
		if got := extractTaskToolSession(nil); got != nil {
			t.Fatalf("nil opts=%#v", got)
		}
	})

	t.Run("isAllowedSubagentType 无锁并发读安全", func(t *testing.T) {
		toolInstance := NewTaskTool(&taskToolParentAgent{}, "code", "cn", "a1", nil)
		if !toolInstance.isAllowedSubagentType("anything") {
			t.Fatal("nil 集合应允许全部")
		}
		toolInstance.SetAllowedSubagentTypes([]string{"code"})
		if toolInstance.isAllowedSubagentType("other") {
			t.Fatal("应拒绝 other")
		}
	})
}

// ──────────────────────────── 辅助方法 ────────────────────────────

// assertTaskToolError 校验 TOOL_TASK_TOOL_INVOKED 错误与 reason。
func assertTaskToolError(t *testing.T, err error, wantReason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误 %q，实际 nil", wantReason)
	}
	var baseErr *exception.BaseError
	if !errors.As(err, &baseErr) {
		t.Fatalf("错误类型=%T，期望 *exception.BaseError: %v", err, err)
	}
	if baseErr.Status() != exception.StatusToolTaskToolInvoked {
		t.Fatalf("状态码=%v，期望 %v", baseErr.Status(), exception.StatusToolTaskToolInvoked)
	}
	if got, _ := baseErr.Params()["reason"].(string); got != wantReason {
		t.Fatalf("reason=%q，期望 %q", got, wantReason)
	}
}

// ──────────────────────────── 接口实现 ────────────────────────────

// CreateSubagent 记录参数并返回预设子代理。
func (p *taskToolParentAgent) CreateSubagent(
	_ context.Context,
	subagentType, subSessionID string,
) (interfaces.DeepAgentInterface, error) {
	p.createTypes = append(p.createTypes, subagentType)
	p.createSubSessionIDs = append(p.createSubSessionIDs, subSessionID)
	return p.createdSubagent, p.createErr
}

// Card 返回子代理卡片。
func (f *taskToolStreamingSubagent) Card() *agentschema.AgentCard { return f.card }

// Invoke 记录并返回预设结果。
func (f *taskToolStreamingSubagent) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...agentinterfaces.AgentOption,
) (map[string]any, error) {
	f.invokeCalls++
	f.lastInvokeInputs = inputs
	f.lastInvokeOpts = opts
	return f.invokeResult, f.invokeErr
}

// Stream 返回预设流块通道。
func (f *taskToolStreamingSubagent) Stream(
	ctx context.Context,
	inputs map[string]any,
	opts ...agentinterfaces.AgentOption,
) (<-chan stream.Schema, error) {
	f.streamCalls++
	f.lastStreamInputs = inputs
	f.lastStreamOpts = opts
	if f.streamErr != nil {
		return nil, f.streamErr
	}
	channel := make(chan stream.Schema, len(f.streamChunks))
	for _, chunk := range f.streamChunks {
		channel <- chunk
	}
	close(channel)
	return channel, nil
}

// PrepareTaskResources 记录任务资源准备调用。
func (f *taskToolStreamingSubagent) PrepareTaskResources(context.Context) error {
	f.prepareCalls++
	return f.prepareErr
}

// CleanupTaskResources 记录任务资源清理调用。
func (f *taskToolStreamingSubagent) CleanupTaskResources(context.Context) error {
	f.cleanupCalls++
	return nil
}

// Card 返回子代理卡片。
func (f *taskToolInvokeOnlySubagent) Card() *agentschema.AgentCard { return f.card }

// Invoke 记录并返回预设结果（支持自定义阻塞行为）。
func (f *taskToolInvokeOnlySubagent) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...agentinterfaces.AgentOption,
) (map[string]any, error) {
	f.invokeCalls++
	f.lastInputs = inputs
	f.lastOpts = opts
	if f.invokeFunc != nil {
		return f.invokeFunc(ctx)
	}
	return f.invokeResult, f.invokeErr
}

// PrepareTaskResources 记录任务资源准备调用。
func (f *taskToolInvokeOnlySubagent) PrepareTaskResources(context.Context) error {
	f.prepareCalls++
	return f.prepareErr
}

// CleanupTaskResources 记录任务资源清理调用。
func (f *taskToolInvokeOnlySubagent) CleanupTaskResources(context.Context) error {
	f.cleanupCalls++
	return nil
}

// ForwardChunk 记录转发的流块。
func (f *fakeTaskToolChunkForwarder) ForwardChunk(_ context.Context, chunk stream.Schema) error {
	f.forwarded = append(f.forwarded, chunk)
	return nil
}

// Flush 记录清刷调用。
func (f *fakeTaskToolChunkForwarder) Flush(context.Context) { f.flushCalls++ }

// Invoke 记录请求并执行 run。
func (h *fakeTaskToolEventHook) Invoke(
	ctx context.Context,
	req TaskToolEventRequest,
	run func(TaskToolChunkForwarder) (map[string]any, error),
) (map[string]any, error) {
	h.calls++
	h.requests = append(h.requests, req)
	result, err := run(h.forwarder)
	h.ran++
	h.lastResult = result
	h.lastErr = err
	return result, err
}

// GetState 返回注入的任意期限值。
func (s *taskToolDeadlineSession) GetState(_ state.StateKey) (any, error) {
	return s.deadline, nil
}

// SchemaType 返回数据类型标识。
func (s *taskToolMapSchema) SchemaType() string { return s.chunkType }

// Validate 校验流块字段。
func (s *taskToolMapSchema) Validate() error { return nil }

// ToMap 返回 type/payload 形态 map。
func (s *taskToolMapSchema) ToMap() map[string]any {
	return map[string]any{"type": s.chunkType, "payload": s.payload}
}

// 编译期断言：测试替身实现所需接口。
var (
	_ interfaces.DeepAgentInterface   = (*taskToolStreamingSubagent)(nil)
	_ interfaces.DeepAgentInterface   = (*taskToolInvokeOnlySubagent)(nil)
	_ sessioninterfaces.SessionFacade = (*taskToolDeadlineSession)(nil)
)

// taskToolRecordingSpan 观测根 span 测试替身（仅 IsRecording 为 true）。
type taskToolRecordingSpan struct {
	trace.Span
}

// IsRecording 返回 true。
func (*taskToolRecordingSpan) IsRecording() bool { return true }

// taskToolObservabilityParent 带自定义观测端口的父代理替身。
type taskToolObservabilityParent struct {
	*taskToolParentAgent
	port subagent_runtime.ObservabilityPort
}

// SubagentObservabilityPort 返回注入的观测端口。
func (p *taskToolObservabilityParent) SubagentObservabilityPort() subagent_runtime.ObservabilityPort {
	return p.port
}

// TestNewTaskTool_默认观测端口来自父代理 校验未显式传参时从父代理读取观测端口。
func TestNewTaskTool_默认观测端口来自父代理(t *testing.T) {
	port := subagent_runtime.ObservabilityPort{
		GetRootSpan:           func(string) trace.Span { return nil },
		RegisterRunRootSpan:   func(trace.Span, string) {},
		UnregisterRunRootSpan: func(trace.Span, string) {},
	}
	parent := &taskToolObservabilityParent{taskToolParentAgent: &taskToolParentAgent{}, port: port}
	toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil)
	if toolInstance.observability.GetRootSpan == nil || toolInstance.observability.RegisterRunRootSpan == nil ||
		toolInstance.observability.UnregisterRunRootSpan == nil {
		t.Fatalf("默认观测端口未从父代理读取: %+v", toolInstance.observability)
	}
}

// TestTaskTool_观测根span别名绑定与注销 校验父运行根 span 注册到子会话并在 finally 注销。
// Python: TaskTool._invoke_created_subagent (task_tool.py:1018-1031, 1168-1173)
func TestTaskTool_观测根span别名绑定与注销(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_session"}

	makePort := func(span trace.Span, log *[]string) subagent_runtime.ObservabilityPort {
		return subagent_runtime.ObservabilityPort{
			GetRootSpan: func(parentSessionID string) trace.Span {
				*log = append(*log, "get:"+parentSessionID)
				return span
			},
			RegisterRunRootSpan: func(root trace.Span, subSessionID string) {
				*log = append(*log, "register")
			},
			UnregisterRunRootSpan: func(root trace.Span, subSessionID string) {
				*log = append(*log, "unregister")
			},
		}
	}

	t.Run("成功路径绑定并注销", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "ok", "result_type": "answer"}},
			},
		}
		span := &taskToolRecordingSpan{}
		var log []string
		port := makePort(span, &log)
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil, port)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		want := []string{"get:parent_session", "register", "unregister"}
		if strings.Join(log, ",") != strings.Join(want, ",") {
			t.Fatalf("端口调用序列=%v，期望 %v", log, want)
		}
	})

	t.Run("失败路径仍注销", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card:    &agentschema.AgentCard{},
			streamErr: errors.New("stream boom"),
		}
		span := &taskToolRecordingSpan{}
		var log []string
		port := makePort(span, &log)
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil, port)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err == nil {
			t.Fatal("流错误应返回失败")
		}
		if strings.Join(log, ",") != "get:parent_session,register,unregister" {
			t.Fatalf("端口调用序列=%v", log)
		}
	})

	t.Run("非可记录span不绑定", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "ok", "result_type": "answer"}},
			},
		}
		var log []string
		port := makePort(trace.SpanFromContext(context.Background()), &log)
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil, port)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if strings.Join(log, ",") != "get:parent_session" {
			t.Fatalf("非可记录 span 不应绑定: %v", log)
		}
	})

	t.Run("注册panic降级", func(t *testing.T) {
		sub := &taskToolStreamingSubagent{
			card: &agentschema.AgentCard{},
			streamChunks: []stream.Schema{
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "ok", "result_type": "answer"}},
			},
		}
		span := &taskToolRecordingSpan{}
		port := subagent_runtime.ObservabilityPort{
			GetRootSpan:         func(string) trace.Span { return span },
			RegisterRunRootSpan: func(trace.Span, string) { panic("register boom") },
			UnregisterRunRootSpan: func(trace.Span, string) {
				t.Error("注册 panic 后不应注销")
			},
		}
		parent := &taskToolParentAgent{createdSubagent: sub}
		toolInstance := NewTaskTool(parent, "code", "cn", "a1", nil, port)
		if _, err := toolInstance.Invoke(context.Background(), map[string]any{
			"subagent_type":    "code",
			"task_description": "run task",
		}, tool.WithToolSession(session)); err != nil {
			t.Fatalf("注册 panic 应降级: %v", err)
		}
	})
}
