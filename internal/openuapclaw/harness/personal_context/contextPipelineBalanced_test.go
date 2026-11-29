package personal_context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBalancedSafetyChecks 测试摘要/标题/纯文本三重校验边界。
func TestBalancedSafetyChecks(t *testing.T) {
	require.True(t, BalancedSummaryIsSafe("容器编排说明"))
	require.False(t, BalancedSummaryIsSafe(""))
	require.False(t, BalancedSummaryIsSafe("[链接](b.md)"))
	require.False(t, BalancedSummaryIsSafe("<!-- 注释 -->"))
	require.False(t, BalancedSummaryIsSafe("路径 /home/user/x"))
	require.False(t, BalancedDisplayTitleIsSafe(""))
	require.False(t, BalancedDisplayTitleIsSafe("../穿越"))
	require.False(t, BalancedDisplayTitleIsSafe("C:\\盘符"))
	require.True(t, BalancedDisplayTitleIsSafe("部署指南"))
	require.False(t, BalancedPlainTextIsSafe("含 <html>", 100))
	require.False(t, BalancedPlainTextIsSafe("含 https://e.com", 100))
	require.False(t, BalancedPlainTextIsSafe("含 src_0123456789abcdef0123456789abcdef", 100))
	require.True(t, BalancedPlainTextIsSafe("普通中文文本", 100))
}

// TestParseBalancedPageSemantics_校验 测试重复键/索引白名单/关键词约束。
func TestParseBalancedPageSemantics_校验(t *testing.T) {
	// 重复键拒绝
	require.Empty(t, ParseBalancedPageSemantics(`{"items":1,"items":2}`, map[int]struct{}{0: {}}))
	// 正常接受
	valid := `{"items":[{"item_index":0,"summary":"容器编排","keywords":["容器","编排"],"page_title":"容器指南"}]}`
	accepted := ParseBalancedPageSemantics(valid, map[int]struct{}{0: {}})
	require.Len(t, accepted, 1)
	require.Equal(t, "容器指南", accepted[0]["page_title"])
	// 索引不在白名单
	require.Empty(t, ParseBalancedPageSemantics(valid, map[int]struct{}{1: {}}))
	// 关键词全无字母 → 拒绝
	noLetter := `{"items":[{"item_index":0,"summary":"摘要","keywords":["123"],"page_title":"标题"}]}`
	require.Empty(t, ParseBalancedPageSemantics(noLetter, map[int]struct{}{0: {}}))
	// 关键词重复（casefold）→ 拒绝
	duplicated := `{"items":[{"item_index":0,"summary":"摘要","keywords":["Docker","docker"],"page_title":"标题"}]}`
	require.Empty(t, ParseBalancedPageSemantics(duplicated, map[int]struct{}{0: {}}))
}

// TestParseBalancedDirectoryPresentations_重复拒绝 测试重复 directory_id 弹出。
func TestParseBalancedDirectoryPresentations_重复拒绝(t *testing.T) {
	text := `{"items":[` +
		`{"directory_id":"directory-0","directory_title":"部署","directory_description":"部署相关内容说明"},` +
		`{"directory_id":"directory-0","directory_title":"运维","directory_description":"运维相关内容说明"}]}`
	result := ParseBalancedDirectoryPresentations(text, map[string]struct{}{"directory-0": {}})
	require.Empty(t, result)
	single := `{"items":[{"directory_id":"directory-0","directory_title":"部署","directory_description":"部署相关内容说明"}]}`
	result = ParseBalancedDirectoryPresentations(single, map[string]struct{}{"directory-0": {}})
	require.Len(t, result, 1)
}

// TestBalancedDirectoryBatches_分批 测试组大小切分。
func TestBalancedDirectoryBatches_分批(t *testing.T) {
	values := []int{1, 2, 3, 4, 5, 6, 7}
	batches := BalancedDirectoryBatches(values)
	require.Equal(t, [][]int{{1, 2, 3, 4, 5}, {6, 7}}, batches)
}

// TestDirectoryIntro_提取 测试简介块提取与缺省。
func TestDirectoryIntro_提取(t *testing.T) {
	markdown := "# 目录\n\n<!-- personal-context:directory-description:start -->\n## 目录简介\n\n部署知识。\n<!-- personal-context:directory-description:end -->\n"
	require.Equal(t, "部署知识。", DirectoryIntro(markdown))
	require.Equal(t, "", DirectoryIntro("# 无块\n"))
}

// TestWriteDirectoryPresentationText_写回 测试标题替换与签名行写入。
func TestWriteDirectoryPresentationText_写回(t *testing.T) {
	markdown := "# 旧标题\n\n<!-- personal-context:directory-description:start -->\n## 目录简介\n\n旧简介。\n<!-- personal-context:directory-description:end -->\n\n<!-- personal-context:directory-overview:start -->\n## 目录概览\n\n- 页面\n<!-- personal-context:directory-overview:end -->\n"
	updated, err := WriteDirectoryPresentationText(markdown, "新标题", "新简介", "sig-1")
	require.NoError(t, err)
	require.Contains(t, updated, "# 新标题")
	require.Contains(t, updated, "新简介")
	require.Contains(t, updated, "- 呈现版本：1")
	require.Contains(t, updated, "- 呈现签名：sig-1")
}

// TestBalancedDirectoryPresentationSignature_稳定性 测试去协议字段后签名稳定。
func TestBalancedDirectoryPresentationSignature_稳定性(t *testing.T) {
	payloadA := map[string]any{
		"role": "semantic",
		"files": []any{
			map[string]any{"page_id": "page-0", "title": "部署"},
		},
		"subdirectories": []any{},
	}
	payloadB := map[string]any{
		"role": "semantic",
		"files": []any{
			map[string]any{"page_id": "page-9", "title": "部署"},
		},
		"subdirectories": []any{},
	}
	require.Equal(t, BalancedDirectoryPresentationSignature(payloadA), BalancedDirectoryPresentationSignature(payloadB))
	payloadB["role"] = "navigation"
	require.NotEqual(t, BalancedDirectoryPresentationSignature(payloadA), BalancedDirectoryPresentationSignature(payloadB))
}

// TestBalancedSourceLabel_白名单 测试标签白名单化。
func TestBalancedSourceLabel_白名单(t *testing.T) {
	require.Equal(t, "github", BalancedSourceLabel("github"))
	require.Equal(t, "unknown", BalancedSourceLabel("Not Valid!"))
	require.Equal(t, "unknown", BalancedSourceLabel(nil))
}

// TestBalancedDirectoryPayload_构建 测试目录载荷构建。
func TestBalancedDirectoryPayload_构建(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "部署"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "部署", "description.md"),
		[]byte("# 部署\n\n## 目录简介\n\n部署知识。\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "部署", "docker.md"),
		[]byte("# Docker\n\n容器内容。"), 0o644))
	directoryIDs := map[string]string{
		contextRoot:                      "directory-0",
		filepath.Join(contextRoot, "部署"): "directory-1",
	}
	payload := BalancedDirectoryPayload(filepath.Join(contextRoot, "部署"), contextRoot, sourceRoot, directoryIDs)
	require.Equal(t, "directory-1", payload["directory_id"])
	require.Equal(t, "semantic", payload["role"])
	require.Equal(t, "部署", payload["current_title"])
	files := payload["files"].([]any)
	require.Len(t, files, 1)
	require.Equal(t, "Docker", files[0].(map[string]any)["title"])
}

// TestRenameBalancedDirectories_新目录改名 测试仅新目录身份改名。
func TestRenameBalancedDirectories_新目录改名(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "部署"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "部署", "a.md"), []byte("# A\n\n内容。\n"), 0o644))
	require.NoError(t, RenameBalancedDirectories(contextRoot, sourceRoot,
		map[string]string{filepath.Join(contextRoot, "部署"): "Docker 部署指南"},
		map[string]struct{}{}))
	_, statErr := os.Stat(filepath.Join(contextRoot, "Docker 部署指南"))
	require.NoError(t, statErr, "新目录应按标题改名")
	_, statErr = os.Stat(filepath.Join(contextRoot, "Docker 部署指南", "a.md"))
	require.NoError(t, statErr)
}

// TestRenameBalancedDirectories_既有目录不动 测试基线既有目录不重命名。
func TestRenameBalancedDirectories_既有目录不动(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "部署"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "部署", "a.md"), []byte("# A\n\n内容。\n"), 0o644))
	require.NoError(t, RenameBalancedDirectories(contextRoot, sourceRoot,
		map[string]string{filepath.Join(contextRoot, "部署"): "新名字"},
		map[string]struct{}{"部署": {}}))
	_, statErr := os.Stat(filepath.Join(contextRoot, "部署"))
	require.NoError(t, statErr)
}

// TestLoadBalancedJSON_重复键 测试对象重复键拒绝。
func TestLoadBalancedJSON_重复键(t *testing.T) {
	_, err := LoadBalancedJSON(`{"a":1,"a":2}`)
	require.Error(t, err)
	value, err := LoadBalancedJSON(`{"a":{"b":1,"b":2}}`)
	require.Error(t, err)
	require.Nil(t, value)
	value, err = LoadBalancedJSON(`{"a":[1,{"b":2}]}`)
	require.NoError(t, err)
	require.NotNil(t, value)
	_ = value
}
