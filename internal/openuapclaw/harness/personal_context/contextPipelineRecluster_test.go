package personal_context

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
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

// ──────────────────────────── agent recluster 符号单测（24.3c，Python :5617-6241） ────────────────────────────

// newAgentReclusterTree 构造带若干页面的 context 树。
func newAgentReclusterTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	contextRoot := filepath.Join(root, "context")
	for _, dir := range []string{"alpha", "beta"} {
		require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, dir), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(contextRoot, dir, "description.md"), []byte("# 导航"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(contextRoot, dir, "机器学习.md"), []byte("# 机器学习\n深度学习页面"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(contextRoot, dir, "深度学习.md"), []byte("# 深度学习\n神经网络"), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "散页.md"), []byte("# 散页"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "description.md"), []byte("# 根"), 0o644))
	return contextRoot
}

// TestAgentReclusterScopeRoots_校验 scope 校验/嵌套去重/空目录拒绝
func TestAgentReclusterScopeRoots_校验(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	// "." 与显式路径等价
	roots, err := agentReclusterScopeRoots(contextRoot, []string{".", "alpha"})
	require.NoError(t, err)
	// "." 根即 contextRoot；alpha 嵌套于其中被丢弃
	require.Len(t, roots, 1)
	// 越界
	_, err = agentReclusterScopeRoots(contextRoot, []string{"../../etc"})
	require.Error(t, err)
	// 非目录
	_, err = agentReclusterScopeRoots(contextRoot, []string{"散页.md"})
	require.Error(t, err)
	// 空目录
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "empty"), 0o755))
	_, err = agentReclusterScopeRoots(contextRoot, []string{"empty"})
	require.Error(t, err)
	// 嵌套去重：alpha 下的非空子目录 scope 被丢弃
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "alpha", "child"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "alpha", "child", "子页.md"), []byte("# 子页"), 0o644))
	roots, err = agentReclusterScopeRoots(contextRoot, []string{"alpha", "alpha/child"})
	require.NoError(t, err)
	require.Len(t, roots, 1)
}

// TestAgentReclusterItems_收集 items 收集（普通页/整目录/staying）
func TestAgentReclusterItems_收集(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	roots, err := agentReclusterScopeRoots(contextRoot, []string{"."})
	require.NoError(t, err)
	items, err := agentReclusterItems(contextRoot, roots)
	require.NoError(t, err)
	item := items[contextRoot]
	require.Len(t, item.Directories, 2) // alpha/beta 各持普通页
	require.Len(t, item.Pages, 1)      // 散页.md
	require.Len(t, item.Staying, 0)
	// description.md 不是页面条目；reserved 目录进 staying
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "sources"), 0o755))
	items, err = agentReclusterItems(contextRoot, roots)
	require.NoError(t, err)
	_, staying := items[contextRoot].Staying["sources"]
	assert.True(t, staying)
}

// TestPlanAgentReclusterMapping_集成 plan/apply 端到端（稀疏 fallback）
func TestPlanAgentReclusterMapping_集成(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	roots, err := agentReclusterScopeRoots(contextRoot, []string{"."})
	require.NoError(t, err)
	itemsByRoot, err := agentReclusterItems(contextRoot, roots)
	require.NoError(t, err)
	recordsByID := map[string]SemanticRecord{}
	kindByID := map[string]string{}
	relativeByID := map[string]string{}
	for _, root := range roots {
		item := itemsByRoot[root]
		for _, directory := range item.Directories {
			relative, record := agentReclusterDirectoryRecord(contextRoot, directory)
			recordsByID["dir:"+relative] = record
			kindByID["dir:"+relative] = "directory"
			relativeByID["dir:"+relative] = relative
		}
		for _, page := range item.Pages {
			relative, record := contextPageSemanticRecord(contextRoot, page, nil)
			recordsByID["page:"+relative] = record
			kindByID["page:"+relative] = "page"
			relativeByID["page:"+relative] = relative
		}
	}
	mapping, err := planAgentReclusterMapping(contextRoot, roots, itemsByRoot, recordsByID,
		kindByID, relativeByID, nil, 20, 20)
	require.NoError(t, err)
	// 至少提出一次移动（alpha/beta 同主题会被聚为一组或保留）
	for oldRel, newRel := range mapping {
		assert.NotEqual(t, oldRel, newRel)
		assert.True(t, strings.HasSuffix(newRel, ".md") || !strings.HasSuffix(oldRel, ".md"))
	}

	// 端到端 apply：预检 + 展开 + 应用（mapping 允许为空 → changed 为空）
	changed, applyErr := agentReclusterApply(t.Context(), contextRoot, mapping, []string{"."}, filepath.Join(filepath.Dir(contextRoot), ".personal_context"), nil)
	require.NoError(t, applyErr)
	assert.NotEmpty(t, changed)
}

// TestAssignAgentReclusterGroups_分组 group_names 分组（pinned/unassigned/over_capacity）
func TestAssignAgentReclusterGroups_分组(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	roots, err := agentReclusterScopeRoots(contextRoot, []string{"."})
	require.NoError(t, err)
	itemsByRoot, err := agentReclusterItems(contextRoot, roots)
	require.NoError(t, err)
	recordsByID := map[string]SemanticRecord{}
	kindByID := map[string]string{}
	relativeByID := map[string]string{}
	for _, root := range roots {
		item := itemsByRoot[root]
		for _, directory := range item.Directories {
			relative, record := agentReclusterDirectoryRecord(contextRoot, directory)
			recordsByID["dir:"+relative] = record
			kindByID["dir:"+relative] = "directory"
			relativeByID["dir:"+relative] = relative
		}
		for _, page := range item.Pages {
			relative, record := contextPageSemanticRecord(contextRoot, page, nil)
			recordsByID["page:"+relative] = record
			kindByID["page:"+relative] = "page"
			relativeByID["page:"+relative] = relative
		}
	}
	// 钉住 alpha：alpha 目录原地不动，beta 移入 alpha，散页按亲和落组
	mapping, unassigned, overCapacity, err := assignAgentReclusterGroups(contextRoot, roots, itemsByRoot,
		recordsByID, []string{"alpha"}, 1, 20)
	require.NoError(t, err)
	// alpha 目录被钉住（无移动其自身的条目）
	_, moved := mapping["alpha"]
	assert.False(t, moved)
	// beta 目录移入 alpha 组
	assert.Equal(t, "alpha/beta", mapping["beta"])
	assert.Contains(t, unassigned, "散页.md")
	// alpha 钉住组预计 2 页 > 1 页上限 → over_capacity 报告
	assert.NotEmpty(t, overCapacity)
	assert.Contains(t, overCapacity[0], "2 ordinary pages")
	// 空组名列表 → 全部原样
	mapping2, u2, o2, err := assignAgentReclusterGroups(contextRoot, roots, itemsByRoot, recordsByID, nil, 20, 20)
	require.NoError(t, err)
	assert.Empty(t, mapping2)
	assert.Empty(t, u2)
	assert.Empty(t, o2)
	// 无关组名 gamma：全部条目低于亲和下限 → unassigned 全量、无移动、无超容
	_, unassigned3, overCapacity3, err := assignAgentReclusterGroups(contextRoot, roots, itemsByRoot, recordsByID, []string{"gamma"}, 0, 0)
	require.NoError(t, err)
	assert.NotEmpty(t, unassigned3)
	assert.Empty(t, overCapacity3)
}

// TestPreflightAgentReclusterMapping_拒绝分支 preflight 全拒绝分支
func TestPreflightAgentReclusterMapping_拒绝分支(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	roots, err := agentReclusterScopeRoots(contextRoot, []string{"."})
	require.NoError(t, err)

	// 空映射
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{}, roots)
	require.Error(t, err)
	// description.md 禁动
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha/机器学习.md": "alpha/x.md", "description.md": "a.md"}, roots)
	require.Error(t, err)
	// 页面/目录互换
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha/机器学习.md": "alpha/sub"}, roots)
	require.Error(t, err)
	// 页面放 context 根
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha/机器学习.md": "top.md"}, roots)
	require.Error(t, err)
	// 目录移入自身
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha": "alpha/sub"}, roots)
	require.Error(t, err)
	// 越出 scope
	_, scopeErr := agentReclusterScopeRoots(contextRoot, []string{"alpha"})
	require.NoError(t, scopeErr)
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"beta/深度学习.md": "beta/y.md"}, []string{filepath.Join(contextRoot, "alpha")})
	require.Error(t, err)
	// 目录移到新父（合法：两段目标）
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha": "regroup/alpha"}, roots)
	require.NoError(t, err)
	// 页面目标在被移目录内 → 拒绝
	err = preflightAgentReclusterMapping(contextRoot, map[string]string{"alpha": "regroup/alpha", "散页.md": "alpha/散页.md"}, roots)
	require.Error(t, err)
}

// TestExpandAgentReclusterMapping_目录展开 expand 目录展开与页保持
func TestExpandAgentReclusterMapping_目录展开(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	expanded := expandAgentReclusterMapping(contextRoot, map[string]string{"alpha": "gamma"})
	require.Len(t, expanded, 2) // 机器学习.md + 深度学习.md（description.md 不在 expanded）
	assert.Equal(t, "gamma/机器学习.md", expanded["alpha/机器学习.md"])
	assert.Equal(t, "gamma/深度学习.md", expanded["alpha/深度学习.md"])
	// 页面条目原样
	expanded = expandAgentReclusterMapping(contextRoot, map[string]string{"散页.md": "alpha/散页.md"})
	require.Len(t, expanded, 1)
	assert.Equal(t, "alpha/散页.md", expanded["散页.md"])
}

// TestAgentReclusterPlan_委托 带组名与不带组名的顶层委托
func TestAgentReclusterPlan_委托(t *testing.T) {
	contextRoot := newAgentReclusterTree(t)
	// 不带组名（稀疏 fallback）
	result, err := agentReclusterPlan(t.Context(), contextRoot, []string{"alpha", "beta"}, nil, 20, 20, nil)
	require.NoError(t, err)
	assert.Contains(t, result, "mapping")
	// 带组名
	result, err = agentReclusterPlan(t.Context(), contextRoot, []string{"alpha", "beta"}, nil, 20, 20, []string{"主题组"})
	require.NoError(t, err)
	assert.Contains(t, result, "unassigned")
	// 条目过少：构造单条目 scope（一个目录一页）
	require.NoError(t, os.MkdirAll(filepath.Join(contextRoot, "solo"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextRoot, "solo", "唯一.md"), []byte("# 唯一"), 0o644))
	result, err = agentReclusterPlan(t.Context(), contextRoot, []string{"solo"}, nil, 20, 20, nil)
	require.NoError(t, err)
	assert.Empty(t, result["mapping"])
}
