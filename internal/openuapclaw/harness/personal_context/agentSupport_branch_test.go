package personal_context

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor/compressor"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	harnessrails "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
	harnesstools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools"
)

func TestClassifyInvokeFailure_AllBranches(t *testing.T) {
	repairable, finalErr := classifyInvokeFailure(nil)
	require.False(t, repairable)
	require.NoError(t, finalErr)

	repairable, finalErr = classifyInvokeFailure(context.Canceled)
	require.False(t, repairable)
	require.ErrorIs(t, finalErr, context.Canceled)

	repairable, finalErr = classifyInvokeFailure(context.DeadlineExceeded)
	require.False(t, repairable)
	require.ErrorIs(t, finalErr, context.DeadlineExceeded)

	// 普通错误（Python RuntimeError 等价分支）可修复
	repairable, finalErr = classifyInvokeFailure(errors.New("adapter runtime failure"))
	require.True(t, repairable)
	require.NoError(t, finalErr)

	// OSError 因果链不可修复
	osErr := &os.PathError{Op: "open", Path: "/x", Err: os.ErrPermission}
	repairable, finalErr = classifyInvokeFailure(osErr)
	require.False(t, repairable)
	require.Error(t, finalErr)
	var baseErr *exception.BaseError
	require.ErrorAs(t, finalErr, &baseErr)
	require.Equal(t, false, errorDetails(finalErr)["fallback_allowed"])

	// 可修复 BaseError
	repairable, finalErr = classifyInvokeFailure(agentError("repairable"))
	require.True(t, repairable)
	require.NoError(t, finalErr)

	// 不可修复 BaseError
	nonRepairable := agentError("no fallback", false)
	repairable, finalErr = classifyInvokeFailure(nonRepairable)
	require.False(t, repairable)
	require.ErrorIs(t, finalErr, nonRepairable)

	// 包装后的 BaseError 仍按 BaseError 分类
	wrapped := errors.Join(errors.New("outer"), agentError("repairable"))
	repairable, finalErr = classifyInvokeFailure(wrapped)
	require.True(t, repairable)
	require.NoError(t, finalErr)
}

func TestAgentErrorWithCauseAndDetailsHelpers(t *testing.T) {
	plain := agentErrorWithCause("", nil)
	require.Contains(t, plain.Error(), "PersonalContext agent execution failed")
	require.Equal(t, true, errorDetails(plain)["fallback_allowed"])

	cause := errors.New("inner cause")
	withCause := agentErrorWithCause("boom", cause, false)
	var baseErr *exception.BaseError
	require.ErrorAs(t, withCause, &baseErr)
	require.Equal(t, cause, baseErr.Cause())
	require.Equal(t, false, errorDetails(withCause)["fallback_allowed"])
	require.Equal(t, "- a ; - b", validationErrorDetailLast([]string{"a", "b"}))
	require.Equal(t, "- output failed validation", validationErrorDetailLast(nil))
}

func TestToolArgsAndResultMappingBranches(t *testing.T) {
	require.Nil(t, toolArgsMapping(nil))
	require.Nil(t, toolArgsMapping(42))
	require.Nil(t, toolArgsMapping("{bad"))
	require.Nil(t, toolArgsMapping("[1,2]"))
	got := toolArgsMapping(map[string]any{"a": 1})
	require.Equal(t, 1, got["a"])
	got = toolArgsMapping(map[string]string{"a": "b"})
	require.Equal(t, "b", got["a"])
	got = toolArgsMapping(`{"a":"b"}`)
	require.Equal(t, "b", got["a"])

	_, ok := toolResultAsMap(nil)
	require.False(t, ok)
	_, ok = toolResultAsMap("x")
	require.False(t, ok)
	_, ok = toolResultAsMap(map[string]any{"success": true})
	require.True(t, ok)
	_, ok = toolResultAsMap(harnesstools.ToolOutput{Success: true, Data: map[string]any{"k": "v"}})
	require.True(t, ok)
	val := &harnesstools.ToolOutput{Success: true}
	_, ok = toolResultAsMap(val)
	require.True(t, ok)
	var nilOut *harnesstools.ToolOutput
	_, ok = toolResultAsMap(nilOut)
	require.False(t, ok)

	// args 从 ToolCall.Arguments JSON 回退
	args := toolArgsMapping(`{"path":"context/A"}`)
	require.Equal(t, "context/A", args["path"])
}

func TestResultHelpersBranches(t *testing.T) {
	require.Equal(t, "", resultFinishReason(nil))
	require.Equal(t, "length", resultFinishReason(&llmschema.AssistantMessage{FinishReason: "length"}))
	require.Equal(t, "max_tokens", resultFinishReason(llmschema.AssistantMessage{FinishReason: "max_tokens"}))
	require.Equal(t, "stop", resultFinishReason(map[string]any{"finish_reason": "stop"}))
	require.Equal(t, "", resultFinishReason(map[string]any{"finish_reason": 1}))
	require.True(t, isLengthLimitedResult(map[string]any{"finish_reason": "length"}))
	require.True(t, isLengthLimitedResult(&llmschema.AssistantMessage{FinishReason: "MAX_TOKENS"}))
	require.False(t, isLengthLimitedResult(map[string]any{"finish_reason": "stop"}))

	// resultText 各形态
	require.Equal(t, "abc", mustResultText(t, "  abc  "))
	require.Equal(t, "msg", mustResultText(t, llmschema.NewAssistantMessage("msg")))
	require.Equal(t, "val", mustResultText(t, *llmschema.NewAssistantMessage("val")))
	require.Equal(t, "c", mustResultText(t, map[string]any{"content": "c"}))
	require.Equal(t, "r", mustResultText(t, map[string]any{"result": "r"}))
	require.Equal(t, "f", mustResultText(t, struct{ Output string }{Output: "f"}))
	require.Equal(t, "pf", mustResultText(t, &struct{ Content string }{Content: "pf"}))
	_, err := resultText(nil)
	require.Error(t, err)
	_, err = resultText(struct{ Other string }{Other: "x"})
	require.Error(t, err)

	// isOSErrorCandidate 分支
	require.False(t, isOSErrorCandidate(nil))
	require.True(t, isOSErrorCandidate(os.ErrPermission))
	require.False(t, isOSErrorCandidate(errors.New("plain")))
	require.True(t, isOSErrorCandidate(&os.LinkError{Op: "link", Old: "a", New: "b", Err: errors.New("x")}))
	require.True(t, isOSErrorCandidate(&os.SyscallError{Syscall: "open", Err: errors.New("x")}))
	require.False(t, isOSErrorCandidate(context.Canceled))
}

func mustResultText(t *testing.T, value any) string {
	t.Helper()
	text, err := resultText(value)
	require.NoError(t, err)
	return text
}

func TestMessageHelpersAndReminderBranches(t *testing.T) {
	require.NoError(t, ValidatePersonalContextMessages(nil))
	err := ValidatePersonalContextMessages([]llmschema.BaseMessage{
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: ""}})),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty or duplicated")
	err = ValidatePersonalContextMessages([]llmschema.BaseMessage{
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1"}})),
		llmschema.NewToolMessage("", "ok"),
	})
	require.Error(t, err)
	err = ValidatePersonalContextMessages([]llmschema.BaseMessage{
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1"}})),
		llmschema.NewToolMessage("c2", "ok"),
	})
	require.Error(t, err)

	_, err = TrimPersonalContextMessages([]llmschema.BaseMessage{llmschema.NewToolMessage("orphan", "x")}, 3)
	require.Error(t, err)
	all, err := TrimPersonalContextMessages([]llmschema.BaseMessage{llmschema.NewUserMessage("q")}, 10)
	require.NoError(t, err)
	require.Len(t, all, 1)

	cur, ok := currentUserQuery(nil)
	require.False(t, ok)
	require.Empty(t, cur)
	cur, ok = currentUserQuery([]llmschema.BaseMessage{llmschema.NewUserMessage("  ")})
	require.False(t, ok)
	require.Empty(t, cur)
	value, err := currentUserQueryValue([]llmschema.BaseMessage{llmschema.NewAssistantMessage("a")})
	require.NoError(t, err)
	require.Equal(t, "[assistant]\na", value)
	_, err = currentUserQueryValue(nil)
	require.Error(t, err)

	// validationErrors 非字符串/总长度上限/控制字符
	require.Equal(t, []string{"42"}, validationErrors(42))
	longErr := strings.Repeat("x", maxValidationErrorChars)
	require.Len(t, validationErrors([]string{longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr, longErr}), 13)

	// reminder 推送失败与空上下文
	state := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)
	for i := 0; i < 20; i++ {
		afterReactIterationReminder(cbc, state)
	}
	require.Equal(t, 20, state.turnCount)
	afterReactIterationReminder(nil, state)
}

func TestCallbackDirectoryAndSnapshotBranches(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "A"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "B"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "A", "p.md"), []byte("# p\n"), 0o644))

	_, ok := callbackDirectory(filepath.Join(sandbox, "missing"), "context/A", false)
	require.False(t, ok)
	_, ok = callbackDirectory(sandbox, 123, false)
	require.False(t, ok)
	_, ok = callbackDirectory(sandbox, "../outside", false)
	require.False(t, ok)
	dir, ok := callbackDirectory(sandbox, ".", false)
	require.True(t, ok)
	require.NotEmpty(t, dir)
	_, ok = callbackDirectory(sandbox, "context/A/p.md", true)
	require.True(t, ok)

	state := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	call := func(inputs *agentinterfaces.ToolCallInputs, args map[string]any) {
		if inputs != nil {
			inputs.ToolArgs = args
		}
		cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
		afterToolCallDirectorySnapshot(cbc, state, sandbox, 20, 20)
	}
	// 非 ToolCallInputs
	afterToolCallDirectorySnapshot(agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil), state, sandbox, 20, 20)
	// ToolResult 非法
	call(&agentinterfaces.ToolCallInputs{ToolName: "list_files", ToolResult: "bad"}, map[string]any{"path": "context/A"})
	// success=true 但 data 缺失
	call(&agentinterfaces.ToolCallInputs{ToolName: "list_files", ToolResult: map[string]any{"success": true},
		ToolMsg: llmschema.NewToolMessage("c", "ok")}, map[string]any{"path": "context/A"})
	// ToolMsg nil
	call(&agentinterfaces.ToolCallInputs{ToolName: "list_files", ToolResult: map[string]any{"success": true, "data": map[string]any{}}}, map[string]any{"path": "context/A"})
	// args 为 nil，且 ToolCall 为空 -> return
	call(&agentinterfaces.ToolCallInputs{ToolName: "list_files", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: llmschema.NewToolMessage("c", "ok")}, nil)
	// ToolCall.Arguments 回退
	msg := llmschema.NewToolMessage("c", "ok")
	call(&agentinterfaces.ToolCallInputs{ToolName: "list_files",
		ToolCall:   &llmschema.ToolCall{ID: "c", Name: "list_files", Arguments: `{"path":"context/A"}`},
		ToolResult: map[string]any{"success": true, "data": map[string]any{}}, ToolMsg: msg}, nil)
	require.Contains(t, msg.Content.Text(), "[directory_snapshot]")
	// 未知工具
	call(&agentinterfaces.ToolCallInputs{ToolName: "other", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: llmschema.NewToolMessage("c", "ok")}, map[string]any{"path": "context/A"})
	// move_path source/dest 非字符串
	call(&agentinterfaces.ToolCallInputs{ToolName: "move_path", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: llmschema.NewToolMessage("c", "ok")}, map[string]any{"source_path": 1, "destination_path": 2})
	// move_path 成功且目录越界 -> directories 为空
	call(&agentinterfaces.ToolCallInputs{ToolName: "move_path", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: llmschema.NewToolMessage("c", "ok")}, map[string]any{"source_path": "../outside.md", "destination_path": "A/q.md"})
	// write_file 路径父目录 -> 已见目录重复不附加
	first := llmschema.NewToolMessage("c1", "ok")
	call(&agentinterfaces.ToolCallInputs{ToolName: "write_file", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: first}, map[string]any{"file_path": "context/B/new.md"})
	require.Contains(t, first.Content.Text(), "[directory_snapshot]")
	second := llmschema.NewToolMessage("c2", "ok")
	call(&agentinterfaces.ToolCallInputs{ToolName: "write_file", ToolResult: map[string]any{"success": true, "data": map[string]any{}},
		ToolMsg: second}, map[string]any{"file_path": "context/B/new2.md"})
	require.NotContains(t, second.Content.Text(), "[directory_snapshot]")
}

type branchFakeModelContext struct {
	ceiface.ModelContext
	processors       []ceiface.ContextProcessor
	messages         []llmschema.BaseMessage
	messagesErr      error
	getMessagesCalls int
	failMessagesCall int
	messagesAfter    []llmschema.BaseMessage
	compressResult   *ceiface.CompressContextResult
	compressErr      error
	lastOpts         *ceiface.CompressContextOptions
}

func (f *branchFakeModelContext) Processors() []ceiface.ContextProcessor { return f.processors }
func (f *branchFakeModelContext) GetMessages(_ int, _ bool) ([]llmschema.BaseMessage, error) {
	f.getMessagesCalls++
	if f.messagesErr != nil {
		return nil, f.messagesErr
	}
	if f.failMessagesCall > 0 && f.getMessagesCalls == f.failMessagesCall {
		return nil, errors.New("read fail after compress")
	}
	return f.messages, nil
}
func (f *branchFakeModelContext) CompressContext(_ context.Context, opts ...ceiface.CompressContextOption) (*ceiface.CompressContextResult, error) {
	f.lastOpts = ceiface.NewCompressContextOptions(opts...)
	if f.compressErr != nil {
		return nil, f.compressErr
	}
	if f.messagesAfter != nil {
		f.messages = f.messagesAfter
	}
	return f.compressResult, nil
}

func TestAfterReactIterationCompressionBranches(t *testing.T) {
	cfg := compressor.NewRoundLevelCompressorConfig()
	cfg.TriggerContextRatio = 0.01
	processor, err := compressor.NewRoundLevelCompressor(cfg, compressor.WithRoundLevelModel(&llm.Model{}))
	require.NoError(t, err)

	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)
	state := &agentCallbackState{seenDirectories: map[string]struct{}{}, lastModelInputTokens: 95_000}

	// ModelContext 为 nil
	cbc.SetModelContext(nil)
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// 不实现 Processors 的上下文 -> remember 返回 nil
	cbc.SetModelContext(&struct{ ceiface.ModelContext }{})
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// GetMessages 错误
	mc := &branchFakeModelContext{processors: []ceiface.ContextProcessor{processor}, messagesErr: errors.New("read fail")}
	cbc.SetModelContext(mc)
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// 消息校验失败（孤儿 tool 消息）
	mc.messagesErr = nil
	mc.messages = []llmschema.BaseMessage{llmschema.NewToolMessage("orphan", "x")}
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// CompressContext 报错
	mc.messages = []llmschema.BaseMessage{llmschema.NewUserMessage("q")}
	mc.compressErr = errors.New("compress fail")
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// compressed 且更新后的消息非法 / 读取失败
	mc.compressErr = nil
	mc.compressResult = &ceiface.CompressContextResult{Result: "compressed"}
	mc.messages = []llmschema.BaseMessage{llmschema.NewUserMessage("q")}
	mc.messagesAfter = []llmschema.BaseMessage{llmschema.NewToolMessage("orphan", "x")}
	state.lastModelInputTokens = 95_000
	afterReactIterationContextCompression(context.Background(), cbc, state)
	require.Equal(t, 0, state.lastModelInputTokens)
	mc.messagesAfter = nil

	// D-13：透传 lastModelTools 与 compression_trigger
	state.lastModelTools = []cschema.ToolInfoInterface{cschema.NewToolInfo("toolA", "desc", map[string]any{})}
	state.lastModelInputTokens = 95_000
	mc.messages = []llmschema.BaseMessage{llmschema.NewUserMessage("q")}
	afterReactIterationContextCompression(context.Background(), cbc, state)
	require.NotNil(t, mc.lastOpts)
	require.Len(t, mc.lastOpts.Tools, 1)
	require.Equal(t, "toolA", mc.lastOpts.Tools[0].GetName())
	require.Equal(t, "personal_context_complete_react_iteration", mc.lastOpts.CompressionTrigger)

	// compressed 但压缩后 GetMessages 读取失败
	mc.messagesErr = nil
	mc.getMessagesCalls = 0
	mc.failMessagesCall = 2
	state.lastModelInputTokens = 95_000
	afterReactIterationContextCompression(context.Background(), cbc, state)
	require.Equal(t, 0, state.lastModelInputTokens)
	mc.failMessagesCall = 0

	// compressor 切换会恢复旧压缩器禁用状态
	state2 := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	mc.messagesErr = nil
	mc.processors = []ceiface.ContextProcessor{processor}
	_ = rememberContextCompressor(cbc, state2)
	require.Same(t, processor, state2.compressor)
	state2.addCompressionDisabled = true
	other, err := compressor.NewRoundLevelCompressor(cfg, compressor.WithRoundLevelModel(&llm.Model{}))
	require.NoError(t, err)
	mc.processors = []ceiface.ContextProcessor{other}
	next := rememberContextCompressor(cbc, state2)
	require.Same(t, other, next)
	require.False(t, state2.addCompressionDisabled)
	restoreAddCompression(state2)
	require.Nil(t, rememberContextCompressor(nil, state2))
}

func TestSandboxAndContextHelpersBranches(t *testing.T) {
	// 非目录源导致 snapshot 失败
	file := filepath.Join(t.TempDir(), "file.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	_, err := snapshotSandbox(file)
	require.Error(t, err)
	_, err = snapshotSandbox(filepath.Join(t.TempDir(), "missing"))
	require.Error(t, err)
	err = restoreSandbox(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "base"))
	require.Error(t, err)
	err = copyTreeContents(filepath.Join(t.TempDir(), "missing"), t.TempDir())
	require.Error(t, err)

	// copyTreeContents 的分支：文件/目录/软链
	src := t.TempDir()
	dst := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "f.md"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.md"), []byte("a"), 0o644))
	require.NoError(t, os.Symlink("a.md", filepath.Join(src, "link.md")))
	require.NoError(t, copyTreeContents(src, dst))
	_, err = os.Lstat(filepath.Join(dst, "link.md"))
	require.NoError(t, err)

	// ensureSandbox NUL 与普通文件
	_, err = ensureSandbox("bad\x00path")
	require.Error(t, err)
	_, err = ensureSandbox(file)
	require.Error(t, err)

	// 上下文播种/读取 nil agent 分支
	seeded, err := seedAgentContext(context.Background(), nil, nil, "sid", nil)
	require.False(t, seeded)
	require.NoError(t, err)
	_, err = currentAgentContext(context.Background(), nil, "sid")
	require.Error(t, err)
	unregisterAgentCallbacks(nil, nil, nil)
	clearAgentSession(context.Background(), nil, nil, "")

	// 长度受限回退分支
	require.False(t, discardLengthLimitedTail(context.Background(), nil, "", nil))
	require.False(t, discardLengthLimitedTail(context.Background(), nil, "sid", map[string]any{"finish_reason": "length"}))
	require.True(t, isLengthLimitedResultFor(context.Background(), nil, "", map[string]any{"finish_reason": "length"}))
	require.False(t, isLengthLimitedResultFor(context.Background(), nil, "", map[string]any{"finish_reason": "stop"}))

	// 句柄/延迟信息
	require.NotNil(t, argWithDefault(map[string]any{"a": 1}, "a", 2))
	require.Equal(t, 2, argWithDefault(map[string]any{}, "a", 2))
	require.Equal(t, "", toolCallID(nil))
	require.Equal(t, "c", toolCallID(&llmschema.ToolCall{ID: " c "}))
}

func TestRunPersonalContextAgentErrorBranches(t *testing.T) {
	// 无效 sandbox
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	_, err := runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{SandboxPath: file})
	require.Error(t, err)

	// 缺少模型配置 -> buildAgentRuntime 失败
	sandbox := t.TempDir()
	_, err = runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		SandboxPath:    sandbox,
		Messages:       []llmschema.BaseMessage{llmschema.NewUserMessage("q")},
		ValidateResult: func(string, string) []string { return nil },
	})
	require.Error(t, err)

	// 有效模型配置但 messages 为空 -> currentUserQueryValue 失败并清理
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		return fakeChatCompletionText("unused")
	})
	client, request := fakeModelConfigs(server)
	_, err = runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		ModelClient:                   client,
		ModelRequest:                  request,
		SandboxPath:                   sandbox,
		Messages:                      nil,
		ValidateResult:                func(string, string) []string { return nil },
		MaxPagesPerDirectory:          20,
		MaxSubdirectoriesPerDirectory: 20,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent input is empty")

	// 纯 JSON 参数验证：resultText/query 辅助保持可用
	require.Equal(t, `{"a":"b"}`, strings.TrimSpace(marshalJSONNoEscape(map[string]string{"a": "b"})))
}

func TestMakeAgent_RailsIncludeToolCallResilienceRail(t *testing.T) {
	sandbox := t.TempDir()
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		return fakeChatCompletionText("unused")
	})
	client, request := fakeModelConfigs(server)
	model, err := llm.NewModel(client, request)
	require.NoError(t, err)
	rail, err := makeContextProcessorRail(client, request)
	require.NoError(t, err)
	agent, railsList, err := makeAgent(context.Background(), model, sandbox, rail, 20, 20, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, agent)
	require.Len(t, railsList, 3, "ContextProcessorRail + SecurityRail + ToolCallResilienceRail")
	foundToolResilience := false
	for _, item := range railsList {
		if _, ok := item.(*harnessrails.ToolCallResilienceRail); ok {
			foundToolResilience = true
		}
	}
	require.True(t, foundToolResilience, "装配必须包含 ToolCallResilienceRail")
}
