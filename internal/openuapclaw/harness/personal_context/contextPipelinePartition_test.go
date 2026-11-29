package personal_context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContextPageIdentity_标记优先与内容哈希(t *testing.T) {
	root := t.TempDir()
	marked := filepath.Join(root, "a.md")
	require.NoError(t, os.WriteFile(marked,
		[]byte("正文\n<!-- personal-context-managed-source: src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -->\n"), 0o644))
	identity, err := contextPageIdentity(marked)
	require.NoError(t, err)
	require.Equal(t, "src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", identity)

	plain := filepath.Join(root, "b.md")
	require.NoError(t, os.WriteFile(plain, []byte("# 页\n内容"), 0o644))
	identity2, err := contextPageIdentity(plain)
	require.NoError(t, err)
	require.Regexp(t, `^page_[0-9a-f]{32}$`, identity2)
}

func TestContextPagePathsByIdentity_重复身份后缀(t *testing.T) {
	root := t.TempDir()
	// 两页内容一致 → 相同身份 → 加摘要后缀
	require.NoError(t, os.WriteFile(filepath.Join(root, "x.md"), []byte("相同"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "y.md"), []byte("相同"), 0o644))
	paths, err := contextPagePathsByIdentity(root)
	require.NoError(t, err)
	require.Len(t, paths, 2)
	ids := map[string]struct{}{}
	for _, relative := range paths {
		ids[relative] = struct{}{}
	}
	require.Contains(t, ids, "x.md")
	require.Contains(t, ids, "y.md")
}

func TestRulesSourcePage_组装(t *testing.T) {
	document := map[string]any{"title": "标题", "markdown": "正文 <!-- personal-context-managed-source 逃逸"}
	out := RulesSourcePage(document, "src_0123456789abcdef0123456789abcdef", "", false, "", false)
	require.Contains(t, out, "# 标题")
	require.Contains(t, out, "<!-- personal-context-managed-source: src_0123456789abcdef0123456789abcdef -->")
	require.Contains(t, out, "&lt;!-- personal-context-managed-source")
	require.Contains(t, out, "## 摘要")
	require.Contains(t, out, "## 正文")
}

func TestClassifyReferenceTarget_三类(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "b.md"), []byte("B"), 0o644))
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("c"),
		OriginalRef: "https://e.com/x", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(sourceRoot, item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)

	// context 内目标
	kind, target, classErr := classifyReferenceTarget("b.md", "a.md", contextRoot, contextRoot, sourceRoot)
	require.NoError(t, classErr)
	require.Equal(t, "context", kind)
	require.Equal(t, "b.md", target)

	// source 目标
	kind, target, classErr = classifyReferenceTarget("../source-meta/"+sourceID+".md", "a.md", contextRoot, contextRoot, sourceRoot)
	require.NoError(t, classErr)
	require.Equal(t, "source", kind)
	require.Equal(t, sourceID, target)

	// URI → 跳过
	kind, _, classErr = classifyReferenceTarget("https://e.com/x.md", "a.md", contextRoot, contextRoot, sourceRoot)
	require.NoError(t, classErr)
	require.Equal(t, "", kind)

	// 非 .md → 跳过
	kind, _, classErr = classifyReferenceTarget("b.txt", "a.md", contextRoot, contextRoot, sourceRoot)
	require.NoError(t, classErr)
	require.Equal(t, "", kind)

	// 越界 → 报错
	_, _, classErr = classifyReferenceTarget("../outside.md", "a.md", contextRoot, contextRoot, sourceRoot)
	require.ErrorContains(t, classErr, "leaves the allowed roots")
}

func TestSourceIDsReachableFromPage_标记与链接遍历(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("c"),
		OriginalRef: "https://e.com/x", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(sourceRoot, item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)

	// a.md 无标记但链接到 b.md；b.md 有标记
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "a.md"), []byte("见 [b](b.md)"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "b.md"),
		[]byte("<!-- personal-context-managed-source: "+sourceID+" -->"), 0o644))
	sources, reachErr := SourceIDsReachableFromPage(contextRoot, "", sourceRoot, "a.md", nil)
	require.NoError(t, reachErr)
	require.Contains(t, sources, sourceID)
}

func TestPageSemanticPartition_正常与回落(t *testing.T) {
	loader := func() ([]map[string]string, error) { return nil, nil }
	// H1 可读
	partition, label, reason, err := pageSemanticPartition("# 安装指南\n\n正文", loader)
	require.NoError(t, err)
	require.Equal(t, "normal", partition)
	require.Equal(t, "安装指南", label)
	require.Equal(t, "", reason)

	// 纯数字 H1 + 无元数据 → 回落
	partition, label, reason, err = pageSemanticPartition("# 12345\n\n...", loader)
	require.NoError(t, err)
	require.Equal(t, "fallback", partition)
	require.Equal(t, "", label)
	require.NotEqual(t, "", reason)

	// 空白 → no_readable
	partition, _, reason, err = pageSemanticPartition("#（没有可用的确定性预览。）", loader)
	require.NoError(t, err)
	require.Equal(t, "fallback", partition)
	require.NotEqual(t, "", reason)
}

func TestContextPagePartition_基线保护(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	page := filepath.Join(contextRoot, "p.md")
	require.NoError(t, os.WriteFile(page, []byte("# 安装指南\n正文"), 0o644))
	// 基线 normal → 恒 normal
	partition, label, _, err := contextPagePartition(page, contextRoot, "", sourceRoot, "旧路径.md", true, nil)
	require.NoError(t, err)
	require.Equal(t, "normal", partition)
	require.Equal(t, "安装指南", label)
	// 基线 fallback 且不允许晋升 → fallback
	partition, _, fallbackReason, err := contextPagePartition(page, contextRoot, "", sourceRoot, "待整理/GitHub/2026年11月/p.md", false, nil)
	require.NoError(t, err)
	require.Equal(t, "fallback", partition)
	require.NotEqual(t, "", fallbackReason)
}

func TestFallbackRouteFromMetadata_路由(t *testing.T) {
	metadata := []map[string]string{{
		"provider": "github", "first_seen": "2026-11-28T00:00:00Z",
	}}
	route, err := fallbackRouteFromMetadata(metadata, "")
	require.NoError(t, err)
	require.Equal(t, "待整理/GitHub/2026年11月", route)

	// 双 provider → 混合来源
	metadata = append(metadata, map[string]string{"provider": "local_files", "first_seen": "2026-11-01T00:00:00Z"})
	route, err = fallbackRouteFromMetadata(metadata, "")
	require.NoError(t, err)
	require.Equal(t, "待整理/混合来源/2026年11月", route)

	// 无时间 → 报错
	_, err = fallbackRouteFromMetadata([]map[string]string{{"provider": "github"}}, "")
	require.ErrorContains(t, err, "no stable first-entry time")

	// 前次路径携带月份
	route, err = fallbackRouteFromMetadata([]map[string]string{{"provider": "github"}}, "待整理/GitHub/2026年10月/p.md")
	require.NoError(t, err)
	require.Equal(t, "待整理/GitHub/2026年10月", route)
}

func TestSourceFallbackDirectory_路由与容量(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("c"),
		OriginalRef: "https://e.com/x", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(sourceRoot, item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)
	dir, err := sourceFallbackDirectory(contextRoot, sourceRoot, sourceID, 20, true, 20, true)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(contextRoot, "待整理", "GitHub", "2026年11月"), dir)
}

func TestValidateContextPartitionIntegrity_违规(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "待整理"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	// 空回落树 → 违约
	err := validateContextPartitionIntegrity(contextRoot, "", sourceRoot, "", nil, false, nil)
	require.ErrorContains(t, err, "empty_fallback_tree")
}

func TestBalancedCleanText_脱敏(t *testing.T) {
	text := balancedCleanText("token=abc123 与 https://e.com/x 与 /usr/local/bin 与 src_0123456789abcdef0123456789abcdef")
	require.Contains(t, text, "token=[REDACTED]")
	require.NotContains(t, text, "https://e.com")
	require.NotContains(t, text, "/usr/local/bin")
	require.Contains(t, text, "[SOURCE]")
}

func TestReadableTopicIdentity_泛名与可读(t *testing.T) {
	require.Equal(t, "安装指南", readableTopicIdentity("安装指南"))
	require.Equal(t, "", readableTopicIdentity("内容"))
	require.Equal(t, "", readableTopicIdentity("12345"))
	require.Equal(t, "a1", readableTopicIdentity("a1"))
}

func TestSemanticTopicIdentity_链(t *testing.T) {
	require.Equal(t, "安装指南", semanticTopicIdentity("内容", []string{"安装指南"}, ""))
	require.Equal(t, "首句", semanticTopicIdentity("内容", []string{}, "首句。部署手册。")) // Python 取首个可读句
}

func TestValidateReferenceGraph_链接契约(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("c"),
		OriginalRef: "https://e.com/x", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(sourceRoot, item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)
	token := "[[ref:1]]"
	// 根描述页链接子页 + 短引用
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "description.md"),
		[]byte("# Root\n\n- [子页](<a.md>)\n来源：["+token+"]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "a.md"),
		[]byte("# 子页\n来源：["+token+"]\n"), 0o644))
	require.NoError(t, ValidateReferenceGraph(contextRoot, contextRoot, sourceRoot,
		map[string]string{"[[ref:1]]": sourceID}, false))

	// 缺子页链接 → 报错
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "description.md"), []byte("# Root\n"), 0o644))
	graphErr := ValidateReferenceGraph(contextRoot, contextRoot, sourceRoot,
		map[string]string{"[[ref:1]]": sourceID}, false)
	require.ErrorContains(t, graphErr, "does not link every direct child")
}

func TestInertReferenceToken_判定(t *testing.T) {
	require.True(t, inertReferenceTokenPresent("见 [ref:1] 文本"))
	require.False(t, inertReferenceTokenPresent("见 [[ref:1]] 文本"))
	require.False(t, inertReferenceTokenPresent("见 [ref:1](x.md)"))
}

func TestUniqueSemanticPagePath_冲突回落(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "标题.md"), []byte("x"), 0o644))
	path, err := uniqueSemanticPagePath(dir, "标题", "src_0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	require.NotEqual(t, filepath.Join(dir, "标题.md"), path)
}

func TestReclusterNavigationName_与旧目录标签(t *testing.T) {
	// old_directory_label
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "安装"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "安装", "description.md"), []byte("# 安装指南\n"), 0o644))
	label, err := oldDirectoryLabel(filepath.Join(root, "安装"))
	require.NoError(t, err)
	require.Equal(t, "安装指南", label)
}
