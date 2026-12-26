package personal_context

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// TestValidatePersonalContextMessages_分支 消息校验（悬空/重复/拆分组）
func TestValidatePersonalContextMessages_分支(t *testing.T) {
	// 正常：assistant(tool_calls) + tool
	ok := []llmschema.BaseMessage{
		newAssistantWithCalls("call-1"),
		llmschema.NewToolMessage("call-1", "结果"),
	}
	assert.NoError(t, ValidatePersonalContextMessages(ok))
	// 悬空 tool 结果
	orphan := []llmschema.BaseMessage{llmschema.NewToolMessage("call-9", "结果")}
	err := ValidatePersonalContextMessages(orphan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "orphaned")
	// 组未闭合
	openGroup := []llmschema.BaseMessage{newAssistantWithCalls("call-1")}
	err = ValidatePersonalContextMessages(openGroup)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not closed")
	// 拆分组：两个 assistant 之间夹 tool
	split := []llmschema.BaseMessage{
		newAssistantWithCalls("call-1"),
		llmschema.NewToolMessage("call-1", "结果"),
		newAssistantWithCalls("call-2"),
		llmschema.NewToolMessage("call-2", "结果"),
	}
	assert.NoError(t, ValidatePersonalContextMessages(split))
	// 重复 call id
	dup := []llmschema.BaseMessage{
		newAssistantWithCalls("call-1", "call-1"),
		llmschema.NewToolMessage("call-1", "结果"),
	}
	err = ValidatePersonalContextMessages(dup)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicated")
}

// newAssistantWithCalls 构造带 tool_calls 的 assistant 消息。
func newAssistantWithCalls(ids ...string) *llmschema.AssistantMessage {
	calls := make([]*llmschema.ToolCall, 0, len(ids))
	for _, id := range ids {
		calls = append(calls, &llmschema.ToolCall{ID: id, Name: "read_file"})
	}
	msg := llmschema.NewAssistantMessage("")
	msg.ToolCalls = calls
	return msg
}

// TestTrimPersonalContextMessages_组预算 trim 按完整 tool-call 组保留最新预算内消息
func TestTrimPersonalContextMessages_组预算(t *testing.T) {
	messages := []llmschema.BaseMessage{
		llmschema.NewUserMessage("原始请求"),
		newAssistantWithCalls("call-1"),
		llmschema.NewToolMessage("call-1", "结果"),
		newAssistantWithCalls("call-2"),
		llmschema.NewToolMessage("call-2", "结果"),
	}
	// 预算 2：保留最后一组（assistant+tool）
	trimmed := TrimPersonalContextMessages(messages, 2)
	require.Len(t, trimmed, 2)
	assert.NoError(t, ValidatePersonalContextMessages(trimmed))
	// 预算 0
	assert.Empty(t, TrimPersonalContextMessages(messages, 0))
}

// TestValidationErrors_脱敏 校验错误脱敏/截断/上限
func TestValidationErrors_脱敏(t *testing.T) {
	errors := validationErrors([]any{
		"token=abcdef123456 at https://user:pass@example.com/path?token=secret",
		"bearer sk-abcdefgh12345678",
		"/home/secret-user/path/file.md",
		strings.Repeat("traceback in full", 50),
	})
	require.NotEmpty(t, errors)
	for _, e := range errors {
		assert.NotContains(t, e, "abcdef123456")
		assert.NotContains(t, e, "secret-user")
	}
	// traceback 折叠
	assert.Contains(t, errors[len(errors)-1], "internal validation failure")
	// 上限 20 条
	many := make([]any, 30)
	for i := range many {
		many[i] = "错误条目"
	}
	assert.Len(t, validationErrors(many), maxAgentValidationErrors)
}

// TestRepairAndRedoMessage_文案 repair/clean redo 文案逐字符对齐
func TestRepairAndRedoMessage_文案(t *testing.T) {
	repair := repairMessage([]string{"缺少链接"})
	content := repair.GetContent().Text()
	assert.Contains(t, content, "上一次输出未通过验证")
	assert.Contains(t, content, "- 缺少链接")
	assert.Contains(t, content, "不要解释修复过程")
	redo := cleanRedoQuery("原始任务内容", []string{"缺少链接"})
	assert.Contains(t, redo, "请从全新的 sandbox 重新完成原始任务")
	assert.Contains(t, redo, "原始任务内容")
	assert.Contains(t, redo, "最近一次验证错误")
}

// TestResultText_错误分支 结果文本提取与错误分支
func TestResultText_错误分支(t *testing.T) {
	text, err := resultText(map[string]any{"output": "  完成  "})
	require.NoError(t, err)
	assert.Equal(t, "完成", text)
	_, err = resultText(map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty output")
	_, err = resultText(map[string]any{"output": strings.Repeat("x", 2_000_001)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "size limit")
}

// TestEnsureSandbox_校验 sandbox 路径校验
func TestEnsureSandbox_校验(t *testing.T) {
	root := t.TempDir()
	resolved, err := ensureSandbox(root)
	require.NoError(t, err)
	assert.Equal(t, root, resolved)
	// 不存在
	_, err = ensureSandbox(filepath.Join(root, "missing"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "existing directory")
	// 文件而非目录
	file := filepath.Join(root, "f.md")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	_, err = ensureSandbox(file)
	require.Error(t, err)
}

// TestQueryFromMessages_适配 query 适配与当前用户查询
func TestQueryFromMessages_适配(t *testing.T) {
	// 单条 UserMessage 直取
	query, err := queryFromMessages([]llmschema.BaseMessage{llmschema.NewUserMessage("单条请求")})
	require.NoError(t, err)
	assert.Equal(t, "单条请求", query)
	// 多条带角色前缀
	query, err = queryFromMessages([]llmschema.BaseMessage{
		llmschema.NewUserMessage("第一条"),
		llmschema.NewUserMessage("第二条"),
	})
	require.NoError(t, err)
	assert.Contains(t, query, "[user]")
	// 空 → 错误
	_, err = queryFromMessages(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
	// 当前用户查询
	assert.Equal(t, "最新", currentUserQuery([]llmschema.BaseMessage{llmschema.NewUserMessage("旧"), llmschema.NewUserMessage("最新")}))
	assert.Empty(t, currentUserQuery(nil))
}

// TestSnapshotRestore_基线 快照/恢复/清理
func TestSnapshotRestore_基线(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "a"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "a", "p.md"), []byte("v1"), 0o644))
	baseline, err := snapshotSandbox(sandbox)
	require.NoError(t, err)
	defer agentRemoveTree(baseline, true)
	// 破坏 sandbox
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "a", "p.md"), []byte("v2"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "a", "extra.md"), []byte("x"), 0o644))
	require.NoError(t, restoreSandbox(sandbox, baseline))
	raw, err := os.ReadFile(filepath.Join(sandbox, "context", "a", "p.md"))
	require.NoError(t, err)
	assert.Equal(t, "v1", string(raw))
	_, err = os.Stat(filepath.Join(sandbox, "context", "a", "extra.md"))
	assert.True(t, os.IsNotExist(err))
}

// TestIsRepairableInvokeError_分类 可修复错误分类（OSError 因果链/白名单/fallback）
func TestIsRepairableInvokeError_分类(t *testing.T) {
	// 白名单状态码可修复
	repairable := agentError("调用失败", true)
	assert.True(t, isRepairableInvokeError(repairable))
	// fallback_allowed=false 不可修复
	noFallback := agentError("失败", false)
	assert.False(t, isRepairableInvokeError(noFallback))
	// 非 BaseError 不可修复（由 invokeAndValidate 兜底分类）
	assert.False(t, isRepairableInvokeError(assert.AnError))
}

// TestMessageGroups_切分 messageGroups 组切分
func TestMessageGroups_切分(t *testing.T) {
	messages := []llmschema.BaseMessage{
		llmschema.NewUserMessage("q"),
		newAssistantWithCalls("c1", "c2"),
		llmschema.NewToolMessage("c1", "r1"),
		llmschema.NewToolMessage("c2", "r2"),
		llmschema.NewUserMessage("end"),
	}
	groups := messageGroups(messages)
	require.Len(t, groups, 3)
	assert.Len(t, groups[1], 3) // assistant + 2 tools
}
