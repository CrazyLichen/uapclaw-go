package personal_context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPruneEmptyManagedDirectories_剪除(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "空目录"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "空目录", "description.md"), []byte("# 仅导航\n"+managedTopicMarker), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "description.md"), []byte("# Root"), 0o644))
	parents, err := pruneEmptyManagedDirectories(root, true)
	require.NoError(t, err)
	require.Contains(t, parents, root)
	require.False(t, pipelinePathIsDir(filepath.Join(root, "空目录")))
}

func TestRenderContextNavigation_渲染(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "安装"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "安装", "guide.md"), []byte("# 安装指南\n正文"), 0o644))
	changed, err := renderContextNavigation(root, nil, nil, nil, true)
	require.NoError(t, err)
	require.Contains(t, changed, "description.md")
	require.Contains(t, changed, "安装/description.md")
	raw, _ := os.ReadFile(filepath.Join(root, "安装", "description.md"))
	out := string(raw)
	require.Contains(t, out, "## 目录导航")
	require.Contains(t, out, "- [安装指南](guide.md)")
	require.Contains(t, out, "## 目录概览")
	require.Contains(t, out, "内容签名：")
}

func TestRenderContextNavigation_根状态块(t *testing.T) {
	root := t.TempDir()
	// 无子页 → 根导航块写 Context 状态
	changed, err := renderContextNavigation(root, []string{"src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, nil, nil, true)
	require.NoError(t, err)
	require.Contains(t, changed, "description.md")
	raw, _ := os.ReadFile(filepath.Join(root, "description.md"))
	require.Contains(t, string(raw), "## Context 状态")
	require.Contains(t, string(raw), "src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
}

func TestChangedContextPaths_增删改(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("A"), 0o644))
	baseline, err := SnapshotManagedFiles(root)
	require.NoError(t, err)
	// 改 a，删 b（不存在于 baseline 不算），加 c
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("A2"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "c.md"), []byte("C"), 0o644))
	changed, err := changedContextPaths(root, baseline)
	require.NoError(t, err)
	require.Contains(t, changed, "a.md")
	require.Contains(t, changed, "c.md")
}

func TestRewriteContextMarkdownLinks_重链接与代码保护(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "新"), 0o755))
	// Python：classify 目标缺失会上抛 → 测试需让目标存在
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "旧.md"), []byte("# 旧"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "新", "新.md"), []byte("# 新"), 0o644))
	mapping := map[string]string{"旧.md": "新/新.md"}
	markdown := "见 [旧页](<旧.md>) 与 `code [旧页](<旧.md>)`"
	out, rewriteErr := rewriteContextMarkdownLinks(markdown, contextRoot, filepath.Join(root, "source-meta"),
		"其他页.md", "其他页.md", mapping)
	require.NoError(t, rewriteErr)
	// 目标被映射到其他路径 → 重写为相对目的地
	require.Contains(t, out, "[旧页](<新/新.md>)")
	// 行内代码逐字节保留
	require.Contains(t, out, "`code [旧页](<旧.md>)`")
}

func TestRewrittenMarkdownDestination_相对化(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "新"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "旧.md"), []byte("# 旧"), 0o644))
	out, rewriteErr := rewrittenMarkdownDestination("<旧.md>", contextRoot, sourceRoot, "p.md", "新/p.md",
		map[string]string{"旧.md": "新/新.md"})
	require.NoError(t, rewriteErr)
	require.Equal(t, "<新.md>", out) // final_page 与目标同在 新/ 下
}

func TestApplyContextReclustering_端到端(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "旧"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "description.md"), []byte("# Root\n\n- [页](<旧/安装.md>)\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "旧", "安装.md"), []byte("# 安装指南\n正文"), 0o644))
	mapping := map[string]string{"旧/安装.md": "新目录/安装指南.md"}
	changed, err := applyContextReclustering(contextRoot, sourceRoot, mapping, []string{"旧"}, nil)
	require.NoError(t, err)
	require.Contains(t, changed, "旧/安装.md")
	require.Contains(t, changed, "新目录/安装指南.md")
	_, statErr := os.Stat(filepath.Join(contextRoot, "新目录", "安装指南.md"))
	require.NoError(t, statErr)
	_, statErr = os.Stat(filepath.Join(contextRoot, "旧", "安装.md"))
	require.True(t, os.IsNotExist(statErr))
	// 暂存目录清理
	entries, _ := os.ReadDir(filepath.Dir(contextRoot))
	for _, entry := range entries {
		require.NotContains(t, entry.Name(), "personal-context-recluster-")
	}
}

func TestValidateNewContextPathSegmentsList_拒绝(t *testing.T) {
	require.NoError(t, validateNewContextPathSegmentsList([]string{"正常/页面.md"}, nil))
	err := validateNewContextPathSegmentsList([]string{"bad<name/页面.md"}, nil)
	require.Error(t, err)
	require.NoError(t, validateNewContextPathSegmentsList([]string{"旧/已有.md"}, map[string]struct{}{"旧/已有.md": {}}))
}

func TestSplitMarkdownDestination_形态(t *testing.T) {
	destination, suffix, bracketed, ok := splitMarkdownDestination("<a.md> \"标题\"")
	require.True(t, ok)
	require.True(t, bracketed)
	require.Equal(t, "a.md", destination)
	require.Equal(t, " \"标题\"", suffix)
	destination, suffix, bracketed, ok = splitMarkdownDestination("a.md")
	require.True(t, ok)
	require.False(t, bracketed)
	require.Equal(t, "a.md", destination)
	require.Equal(t, "", suffix)
	_, _, _, ok = splitMarkdownDestination("")
	require.False(t, ok)
}

func TestNavigationDirectoriesForChangedPaths_映射(t *testing.T) {
	directories, err := navigationDirectoriesForChangedPaths("/root", map[string]struct{}{"a/b/c.md": {}})
	require.NoError(t, err)
	require.Contains(t, directories, "/root/a/b")
}
