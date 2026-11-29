package personal_context

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 造一棵含正常页与待整理页的 Context 树。
func buildReclusterFixture(t *testing.T) (string, string, string) {
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "旧目录"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "待整理", "GitHub", "2026年11月"), 0o755))
	require.NoError(t, os.MkdirAll(sourceRoot, 0o755))
	// 正常页
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "旧目录", "安装.md"),
		[]byte("# 安装指南\n\n安装步骤。\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "旧目录", "安装2.md"),
		[]byte("# 安装指南补充\n\n安装配置。\n"), 0o644))
	// 待整理页（带标记）
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("部署手册内容"),
		OriginalRef: "https://e.com/deploy", Metadata: map[string]any{}}
	_, err := UpsertSourceMetadata(sourceRoot, item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)
	return root, contextRoot, sourceRoot
}

func TestContextRebuildRoots_变更牵连(t *testing.T) {
	_, contextRoot, sourceRoot := buildReclusterFixture(t)
	// 超容量目录入选
	roots, err := contextRebuildRoots(contextRoot, map[string]struct{}{"无/关.md": {}}, 0, 20, sourceRoot, nil)
	require.NoError(t, err)
	require.NotEmpty(t, roots)
	// 根目录直属普通页计数为 0（页在子目录），Python 语义：超限的是子目录
	require.Equal(t, filepath.Join(contextRoot, "旧目录"), roots[0])
	// 容量充足且无变更 → 空集（根直属页计数为 0，Python 语义不入选）
	roots, err = contextRebuildRoots(contextRoot, map[string]struct{}{}, 20, 20, sourceRoot, nil)
	require.NoError(t, err)
	require.Empty(t, roots)
}

func TestRelativePathIsWithin_判定(t *testing.T) {
	require.True(t, relativePathIsWithin("a/b/c.md", "a/b"))
	require.True(t, relativePathIsWithin("a/b", "a/b"))
	require.False(t, relativePathIsWithin("a/x.md", "a/b"))
	require.False(t, relativePathIsWithin("ab/c.md", "a"))
}

func TestReclusterDescriptionMapping_空目录迁移(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "旧目录"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "旧目录", "description.md"), []byte("# 旧目录\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "旧目录", "a.md"), []byte("A"), 0o644))
	mapping := map[string]string{"旧目录/a.md": "新目录/a.md"}
	result := reclusterDescriptionMapping(root, mapping)
	require.Contains(t, result, "旧目录/description.md")
	require.Equal(t, "新目录/description.md", result["旧目录/description.md"])
	// 目录仍有留存页 → 不迁移
	mapping2 := map[string]string{"旧目录/a.md": "新目录/a.md"}
	// 增加留存页（不在 mapping 中）
	require.NoError(t, os.WriteFile(filepath.Join(root, "旧目录", "留.md"), []byte("留"), 0o644))
	result2 := reclusterDescriptionMapping(root, mapping2)
	require.NotContains(t, result2, "旧目录/description.md")
}

func TestUnmanagedDescriptionBody_剥离(t *testing.T) {
	md := "# 标题\n\n" + rootNavigationStart + "\n导航\n" + rootNavigationEnd + "\n\n保留正文\n"
	require.Equal(t, "保留正文", unmanagedDescriptionBody(md))
	require.Equal(t, "", unmanagedDescriptionBody("# 仅导航\n"+managedTopicMarker))
}

func TestProgramOnlyNavigationDescription_判定(t *testing.T) {
	require.True(t, programOnlyNavigationDescription("# 仅导航\n"+managedTopicMarker))
	require.False(t, programOnlyNavigationDescription("# 仅导航\n"+managedTopicMarker+"\n额外"))
	require.False(t, programOnlyNavigationDescription("纯正文"))
}

func TestPlanContextReclustering_正常森林(t *testing.T) {
	_, contextRoot, sourceRoot := buildReclusterFixture(t)
	baseline := map[string]string{}
	mapping, roots, roles, reasons, err := planContextReclustering(
		contextRoot, sourceRoot, []string{"旧目录"}, baseline, 20, 20, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"旧目录"}, roots)
	require.NotEmpty(t, roles)
	// 正常页不产生回落原因
	require.Empty(t, reasons)
	_ = mapping
}

func TestPlanContextReclustering_待整理页回落路由(t *testing.T) {
	_, contextRoot, sourceRoot := buildReclusterFixture(t)
	// 在待整理树里放一个带源标记的页 → partition=normal + current fallback → 升级全根
	markerPage := filepath.Join(contextRoot, "待整理", "GitHub", "2026年11月", "部署.md")
	item := &RawChangeItem{LogicalID: "x", RevisionID: "r", Content: ptrString("部署手册内容"),
		OriginalRef: "https://e.com/deploy", Metadata: map[string]any{}}
	sourceID, err := UpsertSourceMetadata(filepath.Dir(markerPage), item, "github", "svc", "2026-11-28T00:00:00Z")
	require.NoError(t, err)
	_ = sourceID
	// 页内嵌标记（指向 source-meta 真实源）
	// 注：页在待整理树下无 source-meta 对应 → 标记页 partition 由内容决定
	require.NoError(t, os.WriteFile(markerPage, []byte("# 部署\n\n部署内容"), 0o644))
	baseline := map[string]string{}
	mapping, roots, _, reasons, err := planContextReclustering(
		contextRoot, sourceRoot, []string{contextRoot}, baseline, 20, 20, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"."}, roots, "升级到 Context 根")
	require.Empty(t, reasons)
	_ = mapping
}

func TestPageSourceDistribution_可达源分布(t *testing.T) {
	root, contextRoot, sourceRoot := buildReclusterFixture(t)
	_ = root
	dist := pageSourceDistribution(contextRoot, "", sourceRoot, "旧目录/安装.md", nil)
	// 无标记页 → 空分布
	require.Empty(t, dist)
}

func TestHierarchyNodeIsCoherent_判定(t *testing.T) {
	node := hierarchyNode{
		Children: []hierarchyNode{
			{Vector: map[string]float64{"a": 1}, Source: SourceDistribution{}},
			{Vector: map[string]float64{"a": 1}, Source: SourceDistribution{}},
		},
	}
	require.True(t, hierarchyNodeIsCoherent(node, false, 0))
	// 2 个同向 + 8 个正交 → 平均余弦 1/36 < 0.06 → 不内聚
	for index := 0; index < 8; index++ {
		node.Children = append(node.Children, hierarchyNode{
			Vector: map[string]float64{fmt.Sprintf("o%d", index): 1}})
	}
	require.False(t, hierarchyNodeIsCoherent(node, false, 0))
}

func TestBuildHierarchicalClusterTree_根数钳制(t *testing.T) {
	vectors := oneWordVectors("p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8")
	// maxRoot=1 → 层级分组到 1 个根（maxSubdirectories=1 会使 Python 同款分组不收敛，
	// 与上游一致不设防；测试用合法参数 2）
	clusters, roots, err := BuildHierarchicalClusterTree(vectors, 3, 2, 1, true, nil, nil, false, 0, nil)
	require.NoError(t, err)
	require.Len(t, roots, 1)
	require.NotEmpty(t, clusters)
}

func TestSemanticClusterName_代表页(t *testing.T) {
	vectors := oneWordVectors("a", "b")
	records := map[string]SemanticRecord{
		"a": {Title: "安装指南", Preview: "安装"},
		"b": {Title: "部署手册", Preview: "部署"},
	}
	name, err := semanticClusterName([]string{"a", "b"}, records, vectors)
	require.NoError(t, err)
	require.NotEqual(t, "", name)
}

func TestUniqueReclusterDirectoryName_唯一化(t *testing.T) {
	used := map[string]struct{}{}
	first, err := uniqueReclusterDirectoryName("主题", []string{"p1", "p2"}, used)
	require.NoError(t, err)
	second, err := uniqueReclusterDirectoryName("主题", []string{"p3", "p4"}, used)
	require.NoError(t, err)
	require.NotEqual(t, strings.ToLower(first), strings.ToLower(second))
}

func TestOldDirectoryLabel_回落(t *testing.T) {
	root := t.TempDir()
	label, err := oldDirectoryLabel(root)
	require.NoError(t, err)
	require.NotEqual(t, "", label)
}
