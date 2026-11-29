package personal_context

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// TestAgentReference_脱敏 测试 URL 保留 host、本地路径隐去。
func TestAgentReference_脱敏(t *testing.T) {
	require.Equal(t, "https://example.com/docs/a", AgentReference("https://user:pass@example.com/docs/a"))
	require.Equal(t, "<local source path withheld; use the supplied content>", AgentReference("/home/u/secret.md"))
	require.Equal(t, "<local source path withheld; use the supplied content>", AgentReference("file:///tmp/a.md"))
	require.Equal(t, "相对.md", AgentReference("相对.md"))
	require.Equal(t, 42, AgentReference(42))
}

// TestAgentMetadata_递归脱敏 测试键过滤与递归。
func TestAgentMetadata_递归脱敏(t *testing.T) {
	result := AgentMetadata(map[string]any{
		"title":   "文档",
		"api_key": "abc",
		"url":     "https://u:p@e.com/x",
		"nested":  map[string]any{"password": "x", "keep": 1},
	})
	typed := result.(map[string]any)
	require.Contains(t, typed, "title")
	require.NotContains(t, typed, "api_key")
	nested := typed["nested"].(map[string]any)
	require.NotContains(t, nested, "password")
	require.Contains(t, nested, "keep")
	require.Equal(t, "https://e.com/x", typed["url"])
}

// TestModelResultText_边界 测试空输出与上限。
func TestModelResultText_边界(t *testing.T) {
	_, err := modelResultText(&schema.AssistantMessage{})
	require.Error(t, err)
	message := &schema.AssistantMessage{}
	message.Content = schema.NewTextContent("  正文  ")
	text, err := modelResultText(message)
	require.NoError(t, err)
	require.Equal(t, "正文", text)
	text, err = modelResultText("直接文本")
	require.NoError(t, err)
	require.Equal(t, "直接文本", text)
}

// TestProfileFallbackAllowed_禁区 测试禁区状态码与文件错误。
func TestProfileFallbackAllowed_禁区(t *testing.T) {
	require.False(t, ProfileFallbackAllowed(exception.BuildError(exception.StatusDeepagentRuntimeError)))
	require.False(t, ProfileFallbackAllowed(exception.BuildError(StatusCodeContextProactiveConfigInvalid)))
	require.True(t, ProfileFallbackAllowed(exception.BuildError(StatusCodeContextProactivePipelineExecutionError)))
}

// TestTopLevelHeadingCount_围栏 测试围栏内 H1 不计数。
func TestTopLevelHeadingCount_围栏(t *testing.T) {
	require.Equal(t, 1, topLevelHeadingCount("# 标题\n\n正文\n```md\n# 代码内\n```\n"))
	require.Equal(t, 2, topLevelHeadingCount("# A\n\n# B\n"))
	require.Equal(t, 0, topLevelHeadingCount("```bash\n# 注释\n```"))
}

// TestLoadAgentJSON_包装容忍 测试围栏/前缀容忍与失败。
func TestLoadAgentJSON_包装容忍(t *testing.T) {
	value, err := loadAgentJSON("```json\n{\"a\":1}\n```", "失败")
	require.NoError(t, err)
	require.Equal(t, float64(1), value["a"])
	value, err = loadAgentJSON("说明文字 {\"b\":2} 结尾", "失败")
	require.NoError(t, err)
	require.Equal(t, float64(2), value["b"])
	_, err = loadAgentJSON("完全不是 JSON", "失败")
	require.Error(t, err)
}

// TestBoundedValidationErrors_脱敏 测试路径与诊断脱敏。
func TestBoundedValidationErrors_脱敏(t *testing.T) {
	base := exception.BuildError(StatusCodeContextProactivePipelineExecutionError)
	bounded := boundedValidationErrors(fmt.Errorf("%s 页面缺失 /home/user/secret/project.md", base.Message()))
	require.Len(t, bounded, 1)
	require.NotContains(t, bounded[0], "/home/user")
}

// TestCountPublishedNodes_移动不计新增 测试移动/编辑/新增统计。
func TestCountPublishedNodes_移动不计新增(t *testing.T) {
	before := map[string][2]string{
		"a.md": {"10", "hash-a"},
		"b.md": {"10", "hash-b"},
	}
	// a.md 移动到 c/a.md（指纹不变），b.md 编辑（指纹变），新页 d.md
	after := map[string][2]string{
		"c/a.md": {"10", "hash-a"},
		"b.md":   {"20", "hash-b2"},
		"d.md":   {"5", "hash-d"},
	}
	result := countPublishedNodes(before, after, map[string]string{"a.md": "c/a.md"})
	require.Equal(t, 1, result["created_node_count"])
	require.Equal(t, 1, result["updated_node_count"])
	require.Equal(t, false, result["no_new_content"])
	// 空改动
	empty := countPublishedNodes(before, before, nil)
	require.Equal(t, 0, empty["created_node_count"])
	require.Equal(t, 0, empty["updated_node_count"])
	require.Equal(t, true, empty["no_new_content"])
}

// TestMakeTreeReadOnly_输入冻结 测试写位移除与还原。
func TestMakeTreeReadOnly_输入冻结(t *testing.T) {
	root := t.TempDir()
	page := filepath.Join(root, "inputs", "a.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(page), 0o755))
	require.NoError(t, os.WriteFile(page, []byte("内容"), 0o644))
	require.NoError(t, makeTreeReadOnly(filepath.Join(root, "inputs")))
	info, err := os.Stat(page)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o444), info.Mode().Perm())
	// 还原写位供 TempDir 清理
	require.NoError(t, os.Chmod(page, 0o644))
	require.NoError(t, os.Chmod(filepath.Dir(page), 0o755))
}

// TestValidateUnchangedTree_篡改拒绝 测试输入树被改后报错。
func TestValidateUnchangedTree_篡改拒绝(t *testing.T) {
	root := t.TempDir()
	inputs := filepath.Join(root, "inputs")
	page := filepath.Join(inputs, "a.md")
	require.NoError(t, os.MkdirAll(inputs, 0o755))
	require.NoError(t, os.WriteFile(page, []byte("原文"), 0o644))
	baseline, err := SnapshotManagedFiles(inputs)
	require.NoError(t, err)
	require.NoError(t, ValidateUnchangedTree(inputs, baseline, "inputs"))
	require.NoError(t, os.WriteFile(page, []byte("被改"), 0o644))
	require.Error(t, ValidateUnchangedTree(inputs, baseline, "inputs"))
}

// TestSnapshotContextNodes_重定位指纹 测试链接重基后指纹差异。
func TestSnapshotContextNodes_重定位指纹(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(root, 0o755))
	page := filepath.Join(root, "a.md")
	require.NoError(t, os.WriteFile(page, []byte("# A\n\n[链接](b.md)\n"), 0o644))
	nodes, err := snapshotContextNodes(root, nil)
	require.NoError(t, err)
	require.Contains(t, nodes, "a.md")
	relocated, err := snapshotContextNodes(root, map[string]string{"b.md": "c/b.md"})
	require.NoError(t, err)
	require.NotEqual(t, nodes["a.md"][1], relocated["a.md"][1], "重定位应改变指纹")
}
