package personal_context

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor/compressor"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

func TestValidatePersonalContextMessages_分组闭合(t *testing.T) {
	valid := []llmschema.BaseMessage{
		llmschema.NewUserMessage("q"),
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1", Name: "read_file"}})),
		llmschema.NewToolMessage("c1", "ok"),
	}
	require.NoError(t, ValidatePersonalContextMessages(valid))

	unclosed := []llmschema.BaseMessage{
		llmschema.NewUserMessage("q"),
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1", Name: "read_file"}})),
	}
	err := ValidatePersonalContextMessages(unclosed)
	require.Error(t, err)
	require.Contains(t, err.Error(), "tool call group is not closed")

	orphan := []llmschema.BaseMessage{llmschema.NewToolMessage("other", "ok")}
	err = ValidatePersonalContextMessages(orphan)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orphaned")

	dup := []llmschema.BaseMessage{
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1"}, {ID: "c1"}})),
	}
	err = ValidatePersonalContextMessages(dup)
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty or duplicated")

	nonContiguous := []llmschema.BaseMessage{
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1"}})),
		llmschema.NewUserMessage("interrupt"),
		llmschema.NewToolMessage("c1", "ok"),
	}
	err = ValidatePersonalContextMessages(nonContiguous)
	require.Error(t, err)
}

func TestTrimPersonalContextMessages_按组裁剪(t *testing.T) {
	messages := []llmschema.BaseMessage{
		llmschema.NewUserMessage("u1"),
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c1"}})),
		llmschema.NewToolMessage("c1", "t1"),
		llmschema.NewUserMessage("u2"),
		llmschema.NewAssistantMessage("", llmschema.WithToolCalls([]*llmschema.ToolCall{{ID: "c2"}})),
		llmschema.NewToolMessage("c2", "t2"),
	}
	got, err := TrimPersonalContextMessages(messages, 2)
	require.NoError(t, err)
	require.Len(t, got, 2, "最新完整工具组（assistant+tool）按预算整组保留")
	require.NoError(t, ValidatePersonalContextMessages(got))
	got0, err := TrimPersonalContextMessages(messages, 0)
	require.NoError(t, err)
	require.Empty(t, got0)
}

func TestValidationErrors_脱敏与上限(t *testing.T) {
	errs := validationErrors([]string{
		"failed at https://u:p@h/x?token=abc /home/u/secret C:\\Users\\a\\b " + strings.Repeat("x", 600),
		"traceback: boom",
		"   ",
		"raw body: secret-value",
		"api_key=sk-1234567890",
	})
	require.Len(t, errs, 4)
	require.Contains(t, errs[0], "[REDACTED]@")
	require.Contains(t, errs[0], "[PATH_REDACTED]")
	require.NotContains(t, errs[0], "secret")
	require.LessOrEqual(t, len([]rune(errs[0])), 512)
	require.Equal(t, "validator reported an internal validation failure", errs[1])
	require.Contains(t, errs[2], "[REDACTED]")
	require.NotContains(t, errs[2], "secret-value")
	require.NotContains(t, errs[3], "1234567890")
	// 空输入返回空切片
	require.Empty(t, validationErrors(nil))
	// 条数上限
	var many []string
	for i := 0; i < 30; i++ {
		many = append(many, fmt.Sprintf("error-%d", i))
	}
	limited := validationErrors(many)
	require.Len(t, limited, 20)
}

func TestResultText_QueryAndRepairTexts(t *testing.T) {
	text, err := resultText(map[string]any{"output": "  done  "})
	require.NoError(t, err)
	require.Equal(t, "done", text)
	_, err = resultText("   ")
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty output")
	_, err = resultText(map[string]any{"output": strings.Repeat("a", maxModelOutputChars+1)})
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds the configured size limit")

	query, err := queryFromMessages([]llmschema.BaseMessage{llmschema.NewUserMessage("直接查询")})
	require.NoError(t, err)
	require.Equal(t, "直接查询", query)
	messages := []llmschema.BaseMessage{
		llmschema.NewUserMessage("q"),
		llmschema.NewAssistantMessage("a"),
	}
	query, err = queryFromMessages(messages)
	require.NoError(t, err)
	require.Contains(t, query, "[user]\nq")
	require.Contains(t, query, "[assistant]\na")
	_, err = queryFromMessages([]llmschema.BaseMessage{llmschema.NewAssistantMessage("   ")})
	require.Error(t, err)

	cur, ok := currentUserQuery([]llmschema.BaseMessage{llmschema.NewAssistantMessage("a")})
	require.False(t, ok)
	require.Empty(t, cur)
	cur, ok = currentUserQuery([]llmschema.BaseMessage{llmschema.NewUserMessage("问题")})
	require.True(t, ok)
	require.Equal(t, "问题", cur)

	repair := repairMessage([]string{"bad page"})
	require.Contains(t, repair.GetContent().Text(), "上一次输出未通过验证")
	require.Contains(t, repair.GetContent().Text(), "- bad page")
	redo := cleanRedoQuery("原始任务文本", []string{"bad page"})
	require.Contains(t, redo, "请从全新的 sandbox 重新完成原始任务")
	require.Contains(t, redo, "原始任务文本")
}

func TestAgentError_DetailsAndRepairableClassification(t *testing.T) {
	defaultErr := agentError("")
	code := errorStatusCode(defaultErr)
	require.Equal(t, 154004, code)
	details := errorDetails(defaultErr)
	require.Equal(t, true, details["fallback_allowed"])

	noFallback := agentError("no fallback", false)
	require.Equal(t, false, errorDetails(noFallback)["fallback_allowed"])
	require.False(t, isRepairableInvokeError(noFallback))

	// 可修复：154004 + fallback_allowed true
	require.True(t, isRepairableInvokeError(agentError("repairable")))
	// OS 错误因果链：不可修复
	wrapped := wrapErrorWithOSCause(agentError("io failed"))
	require.False(t, isRepairableInvokeError(wrapped))
	// 非 BaseError 不可修复
	require.False(t, isRepairableInvokeError(errors.New("plain")))
	require.False(t, isRepairableInvokeError(context.Canceled))
}

func errorStatusCode(err error) int {
	type statusCoder interface{ Code() int }
	if coder, ok := err.(statusCoder); ok {
		return coder.Code()
	}
	return -1
}

func errorDetails(err error) map[string]any {
	type detailer interface{ Details() any }
	if d, ok := err.(detailer); ok {
		if mapping, ok := d.Details().(map[string]any); ok {
			return mapping
		}
	}
	return map[string]any{}
}

func wrapErrorWithOSCause(err error) error {
	return fmt.Errorf("outer: %w", &os.PathError{Op: "open", Path: "/x", Err: err})
}

func TestEnsureSandbox_校验(t *testing.T) {
	dir := t.TempDir()
	resolved, err := ensureSandbox(dir)
	require.NoError(t, err)
	require.NotEmpty(t, resolved)

	_, err = ensureSandbox(filepath.Join(dir, "missing"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "existing directory")

	target := filepath.Join(dir, "real")
	require.NoError(t, os.MkdirAll(target, 0o755))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(target, link))
	_, err = ensureSandbox(link)
	require.Error(t, err)
	require.Contains(t, err.Error(), "existing directory")
}

func TestSnapshotRestoreSandbox(t *testing.T) {
	parent := t.TempDir()
	sandbox := filepath.Join(parent, "sandbox")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "keep.md"), []byte("keep"), 0o444))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "extra.md"), []byte("orig"), 0o644))
	require.NoError(t, os.Symlink("context/keep.md", filepath.Join(sandbox, "link.md")))

	baseline, err := snapshotSandbox(sandbox)
	require.NoError(t, err)
	defer func() { _ = removeTree(baseline) }()

	// 改坏 sandbox：修改、增加、删除
	_ = os.Chmod(filepath.Join(sandbox, "context", "keep.md"), 0o644)
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "keep.md"), []byte("changed"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "new.md"), []byte("new"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(sandbox, "extra.md")))

	require.NoError(t, restoreSandbox(sandbox, baseline))
	raw, err := os.ReadFile(filepath.Join(sandbox, "context", "keep.md"))
	require.NoError(t, err)
	require.Equal(t, "keep", string(raw))
	raw, err = os.ReadFile(filepath.Join(sandbox, "extra.md"))
	require.NoError(t, err)
	require.Equal(t, "orig", string(raw))
	_, err = os.Stat(filepath.Join(sandbox, "new.md"))
	require.True(t, os.IsNotExist(err))
	linkTarget, err := os.Readlink(filepath.Join(sandbox, "link.md"))
	require.NoError(t, err)
	require.Equal(t, "context/keep.md", linkTarget)
}

// fakeAgentModelContext 仅实现回调所需方法的 ModelContext 桩。
type fakeAgentModelContext struct {
	ceiface.ModelContext
	processors []ceiface.ContextProcessor
	messages   []llmschema.BaseMessage
	compressOK bool
}

func (f *fakeAgentModelContext) Processors() []ceiface.ContextProcessor { return f.processors }
func (f *fakeAgentModelContext) GetMessages(_ int, _ bool) ([]llmschema.BaseMessage, error) {
	return f.messages, nil
}
func (f *fakeAgentModelContext) CompressContext(_ context.Context, _ ...ceiface.CompressContextOption) (*ceiface.CompressContextResult, error) {
	if f.compressOK {
		return &ceiface.CompressContextResult{Result: "compressed"}, nil
	}
	return &ceiface.CompressContextResult{Result: "noop"}, nil
}

func TestCompressionCallbacks_状态机与90k触发(t *testing.T) {
	cfg := compressor.NewRoundLevelCompressorConfig()
	cfg.TriggerContextRatio = 0.01
	processor, err := compressor.NewRoundLevelCompressor(cfg, compressor.WithRoundLevelModel(&llm.Model{}))
	require.NoError(t, err)
	fakeCtx := &fakeAgentModelContext{processors: []ceiface.ContextProcessor{processor}, compressOK: true}
	state := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ModelCallInputs{
		Response: llmschema.NewAssistantMessage("ok", llmschema.WithAssistantUsageMetadata(&llmschema.UsageMetadata{InputTokens: 95_000})),
	}, nil)
	cbc.SetModelContext(fakeCtx)
	afterModelCallContextCompression(cbc, state)
	require.NotNil(t, state.compressor)
	require.True(t, processor.TriggerAddMessagesDisabled(), "AfterModelCall 应临时禁用")
	require.Equal(t, 95_000, state.lastModelInputTokens)
	require.True(t, state.addCompressionDisabled)

	// BeforeModelCall 恢复
	beforeModelCallContextCompression(cbc, state)
	require.False(t, processor.TriggerAddMessagesDisabled())
	require.False(t, state.addCompressionDisabled)

	// 低于阈值不压缩
	state.lastModelInputTokens = 100
	fakeCtx.compressOK = false
	afterReactIterationContextCompression(context.Background(), cbc, state)

	// 高于阈值触发压缩并清零
	state.lastModelInputTokens = 95_000
	fakeCtx.compressOK = true
	fakeCtx.messages = []llmschema.BaseMessage{llmschema.NewUserMessage("q")}
	afterReactIterationContextCompression(context.Background(), cbc, state)
	require.Equal(t, 0, state.lastModelInputTokens)
}

func TestReminderCallback_20轮触发steering(t *testing.T) {
	state := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)
	ch := make(chan string, 4)
	cbc.BindSteeringQueue(ch)
	for i := 0; i < 20; i++ {
		afterReactIterationReminder(cbc, state)
	}
	require.Equal(t, 20, state.turnCount)
	select {
	case msg := <-ch:
		require.Contains(t, msg, "You have executed 20 ReAct turns")
	default:
		t.Fatal("20 轮应推送 steering 提醒")
	}
	for i := 0; i < 20; i++ {
		afterReactIterationReminder(cbc, state)
	}
	select {
	case msg := <-ch:
		require.Contains(t, msg, "You have executed 40 ReAct turns")
	default:
		t.Fatal("40 轮应推送 steering 提醒")
	}
}

func TestAfterToolCallDirectorySnapshot_Lifecycle(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "A"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "A", "p.md"), []byte("# p\n"), 0o644))
	state := &agentCallbackState{seenDirectories: map[string]struct{}{}}
	call := func(toolName string, args map[string]any, result map[string]any) *llmschema.ToolMessage {
		inputs := &agentinterfaces.ToolCallInputs{
			ToolCall:   &llmschema.ToolCall{ID: "c1", Name: toolName},
			ToolName:   toolName,
			ToolArgs:   args,
			ToolResult: result,
			ToolMsg:    llmschema.NewToolMessage("c1", "ok"),
		}
		cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
		afterToolCallDirectorySnapshot(cbc, state, sandbox, 20, 20)
		return inputs.ToolMsg
	}
	// 失败结果不改写
	failedMsg := call("list_files", map[string]any{"path": "context/A"}, map[string]any{"success": false, "error": "x"})
	require.Equal(t, "ok", failedMsg.Content.Text())
	// list_files 成功附加 directory_snapshot（always attach）
	msg := call("list_files", map[string]any{"path": "context/A"}, map[string]any{"success": true, "data": map[string]any{}})
	require.Contains(t, msg.Content.Text(), "[directory_snapshot]")
	require.Contains(t, msg.Content.Text(), `"ordinary_markdown_count":1`)
	// read_file 首次附加，重复同目录不重复附加
	msgRead := call("read_file", map[string]any{"file_path": "context/A/p.md"}, map[string]any{"success": true, "data": map[string]any{}})
	require.NotContains(t, msgRead.Content.Text(), "[directory_snapshot]")
	msgList2 := call("list_files", map[string]any{"path": "context/A"}, map[string]any{"success": true, "data": map[string]any{}})
	require.Contains(t, msgList2.Content.Text(), "[directory_snapshot]")
	// move_path 双目录快照
	msgMove := call("move_path", map[string]any{"source_path": "A/p.md", "destination_path": "B/p.md"}, map[string]any{"success": true, "data": map[string]any{}})
	require.Contains(t, msgMove.Content.Text(), "[directory_snapshots]")
}

func TestMakeSysOperation_WorkConfig(t *testing.T) {
	op := makeSysOperation("/tmp/sandbox-test")
	require.NotNil(t, op)
	require.NotNil(t, op.Card())
	require.Equal(t, []string{"/tmp/sandbox-test"}, op.Card().WorkConfig.SandboxRoot)
	require.True(t, op.Card().WorkConfig.RestrictToSandbox)
	require.Contains(t, op.Card().ID, "personal-context-agent-sys-")
}

func TestMakeContextProcessorRail_别名压缩器(t *testing.T) {
	rail, err := makeContextProcessorRail(&llmschema.ModelClientConfig{ClientProvider: "test"}, &llmschema.ModelRequestConfig{ModelName: "gpt-4"})
	require.NoError(t, err)
	require.NotNil(t, rail)
	// 再次调用不冲突
	rail2, err := makeContextProcessorRail(&llmschema.ModelClientConfig{ClientProvider: "test"}, &llmschema.ModelRequestConfig{ModelName: "gpt-4"})
	require.NoError(t, err)
	require.NotNil(t, rail2)
}
