package personal_context

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 造一棵带遗留 sources/ 包装树的 Context（一条源 + 根散页 + description）。
func buildLayoutFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "sources", "svc"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	item := &RawChangeItem{LogicalID: "a", RevisionID: "r1", Content: ptrString("# 部署\n\n部署步骤。"),
		OriginalRef: "https://e.com/a", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(sourceRoot, item, "local_files", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)
	require.NotEmpty(t, sourceID)
	legacyMarkdown := "# 部署手册\n\n## 摘要\n\n部署步骤。\n\n## 正文\n\n[原文](../../../source-meta/" + sourceID + ".md)\n"
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "sources", "svc", sourceID[4:]+".md"),
		[]byte(legacyMarkdown), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "散页.md"), []byte("# 散页\n\n正文。\n"), 0o644))
	return contextRoot, sourceRoot
}

// TestNormalizeContextCandidate_遗留迁移 测试遗留 sources 树迁移 + 根散页语义归档。
func TestNormalizeContextCandidate_遗留迁移(t *testing.T) {
	contextRoot, sourceRoot := buildLayoutFixture(t)
	runTime := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	baseline, baselinePaths, err := normalizeContextCandidate(context.Background(), contextRoot, sourceRoot, runTime, 0, false, 0, false, nil)
	require.NoError(t, err)
	require.NotEmpty(t, baseline)
	// 遗留页迁走
	_, statErr := os.Stat(filepath.Join(contextRoot, "sources"))
	require.True(t, os.IsNotExist(statErr))
	// 迁移后页带受管源标记
	require.NoError(t, filepath.Walk(contextRoot, func(p string, info os.FileInfo, walkErr error) error {
		require.NoError(t, walkErr)
		return nil
	}))
	foundMarker := false
	migratedPath := ""
	require.NoError(t, filepath.Walk(contextRoot, func(p string, info os.FileInfo, walkErr error) error {
		require.NoError(t, walkErr)
		if info.IsDir() || filepath.Ext(p) != ".md" {
			return nil
		}
		raw, readErr := os.ReadFile(p)
		require.NoError(t, readErr)
		if len(managedSourceMarkerPattern.FindAllStringSubmatch(string(raw), -1)) == 1 {
			foundMarker = true
			migratedPath = p
		}
		return nil
	}))
	require.True(t, foundMarker, "迁移页应带受管源标记")
	// baseline_paths: 新路径 → 旧路径 映射存在
	relative, relErr := filepath.Rel(contextRoot, migratedPath)
	require.NoError(t, relErr)
	oldMapped, ok := baselinePaths[filepath.ToSlash(relative)]
	require.True(t, ok)
	require.Contains(t, oldMapped, "sources/")
}

// TestNormalizeContextCandidate_无映射快照直通 测试空映射 + 保留根 description 直通。
func TestNormalizeContextCandidate_无映射快照直通(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "description.md"), []byte("# 根\n\n总览。\n"), 0o644))
	baseline, baselinePaths, err := normalizeContextCandidate(context.Background(), contextRoot, sourceRoot,
		time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC), 0, false, 0, false, nil)
	require.NoError(t, err)
	require.NotEmpty(t, baseline)
	for relative := range baseline {
		require.Equal(t, relative, baselinePaths[relative])
	}
}

// TestVirtualCapacityDirectory_年月分卷 测试容量超限分卷与分组。
func TestVirtualCapacityDirectory_年月分卷(t *testing.T) {
	runTime := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	// 未超限 → 原目录
	dir := virtualCapacityDirectory("/r/base", map[string]int{"/r/base": 3}, runTime, 20, true)
	require.Equal(t, "/r/base", dir)
	// 超限 → 年月子目录
	dir = virtualCapacityDirectory("/r/base", map[string]int{"/r/base": 20}, runTime, 20, true)
	require.Equal(t, "/r/base/2026年11月", dir)
	// 年月也超限 → 第2组
	dir = virtualCapacityDirectory("/r/base", map[string]int{"/r/base": 20, "/r/base/2026年11月": 20}, runTime, 20, true)
	require.Equal(t, "/r/base/2026年11月/第2组", dir)
	// 年月目录本身超限 → 第N组
	dir = virtualCapacityDirectory("/r/2026年11月", map[string]int{"/r/2026年11月": 20}, runTime, 20, true)
	require.Equal(t, "/r/2026年11月/第2组", dir)
}

// TestNormalizationPagePath_占用回落 测试种子后缀逐级回落。
func TestNormalizationPagePath_占用回落(t *testing.T) {
	occupied := map[string]struct{}{}
	first, err := normalizationPagePath("/r", "/r/dir", "部署指南", "abcdef1234567890", occupied)
	require.NoError(t, err)
	require.Equal(t, "/r/dir/部署指南.md", first)
	second, err := normalizationPagePath("/r", "/r/dir", "部署指南", "abcdef1234567890", occupied)
	require.NoError(t, err)
	require.Equal(t, "/r/dir/部署指南-abcdef12.md", second)
}

// TestQueueItemCompletion_畸形事件 测试完成通道提取。
func TestQueueItemCompletion_畸形事件(t *testing.T) {
	require.Nil(t, QueueItemCompletion(nil))
	require.Nil(t, QueueItemCompletion("plain"))
	item := &PipelineQueueItem{Tag: "batch", Done: make(chan error, 1)}
	require.Equal(t, item.Done, QueueItemCompletion(item))
}

// TestRequestCooperativeThreadCancel_置位 测试注册表取消调用。
func TestRequestCooperativeThreadCancel_置位(t *testing.T) {
	item := &PipelineQueueItem{Tag: "batch"}
	cancelled := false
	cooperativeThreadCancellations.Lock()
	cooperativeThreadCancellations.entries[item] = func() { cancelled = true }
	cooperativeThreadCancellations.Unlock()
	RequestCooperativeThreadCancel(item)
	require.True(t, cancelled)
	// 未注册项不 panic
	RequestCooperativeThreadCancel(&PipelineQueueItem{Tag: "batch"})
}

// TestRefreshRelatedDocuments_受管块重算 测试相关文档块按页语义刷新。
func TestRefreshRelatedDocuments_受管块重算(t *testing.T) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	require.NoError(t, os.MkdirAll(contextRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "docker.md"),
		[]byte("# Docker 指南\n\n容器编排说明。"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "docker2.md"),
		[]byte("# Docker 补充\n\n容器网络配置。"), 0o644))
	_, err := refreshRelatedDocuments(contextRoot)
	require.NoError(t, err)
}
