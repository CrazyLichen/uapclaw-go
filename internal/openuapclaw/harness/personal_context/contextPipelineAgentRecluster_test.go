package personal_context

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeReclusterFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
}

func TestAgentReclusterScopeRoots_校验与嵌套去重(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":       "# root\n",
		"A/description.md":     "# A\n",
		"A/p1.md":              "# p1\n",
		"A/sub/description.md": "# sub\n",
		"A/sub/p2.md":          "# p2\n",
		"empty/description.md": "# empty\n",
	})
	roots, err := agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"A", "A/sub"})
	require.NoError(t, err)
	require.Len(t, roots, 1)
	require.Equal(t, filepath.Join(root, "context", "A"), roots[0])
	_, err = agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"../escape"})
	require.Error(t, err)
	_, err = agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"NOPE"})
	require.Error(t, err)
}

func TestAgentReclusterScopeRoots_空目录拒绝(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "context", "empty"), 0o755))
	_, err := agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"empty"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty directory")
}

func TestAgentReclusterItems_收集分类(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":          "# root\n",
		"A/description.md":        "# A\n",
		"A/p1.md":                 "# p1\n",
		"空目录/description.md":      "# empty\n",
		"sources/description.md":  "# sources\n",
		"sources/p.md":            "# src\n",
		"rootpage.md":             "# root page\n",
		"A/subdir/description.md": "# sub\n",
		"A/subdir/p2.md":          "# p2\n",
	})
	scopes, err := agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"."})
	require.NoError(t, err)
	items, err := agentReclusterItems(filepath.Join(root, "context"), scopes)
	require.NoError(t, err)
	item := items[filepath.Join(root, "context")]
	require.Len(t, item.Directories, 1, "只有 A 目录含普通页")
	require.Equal(t, filepath.Join(root, "context", "A"), item.Directories[0])
	require.Len(t, item.Pages, 1)
	require.Equal(t, filepath.Join(root, "context", "rootpage.md"), item.Pages[0])
	require.Contains(t, item.Staying, "空目录")
	require.Contains(t, item.Staying, "sources")
}

func TestAssignAgentReclusterGroups_分组与over_capacity(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":   "# root\n",
		"A/description.md": "# A\n",
		"A/零信任.md":         "# 零信任网关部署\n\n证书轮换与网关。\n",
		"A/证书.md":          "# 证书轮换\n\n零信任网关证书。\n",
		"A/烹饪.md":          "# 烹饪\n\n菜谱步骤。\n",
	})
	scopes, err := agentReclusterScopeRoots(filepath.Join(root, "context"), []string{"A"})
	require.NoError(t, err)
	items, err := agentReclusterItems(filepath.Join(root, "context"), scopes)
	require.NoError(t, err)
	records := map[string]SemanticRecord{}
	kindByID := map[string]string{}
	relativeByID := map[string]string{}
	rootID := filepath.Clean(scopes[0])
	for _, page := range items[rootID].Pages {
		rel, rec := contextPageSemanticRecord(filepath.Join(root, "context"), page, nil)
		id := "page:" + rel
		records[id] = rec
		kindByID[id] = "page"
		relativeByID[id] = rel
	}
	// 每个分组容量 1，触发 over_capacity
	mapping, unassigned, overCapacity, err := assignAgentReclusterGroups(filepath.Join(root, "context"), scopes, items, records,
		[]string{"零信任网关"}, 1, 20)
	require.NoError(t, err)
	require.NotEmpty(t, mapping)
	require.NotNil(t, unassigned)
	require.NotEmpty(t, overCapacity)
	// 高相关两页都应进安全分组，无关页 unassigned
	require.Contains(t, mapping, "A/零信任.md")
	require.Contains(t, mapping, "A/证书.md")
	require.NotContains(t, mapping, "A/烹饪.md")
	require.Contains(t, unassigned, "A/烹饪.md")
}

func TestAgentReclusterPlan_无分组自动聚类与空scope(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":   "# root\n",
		"A/description.md": "# A\n",
		"A/零信任.md":         "# 零信任网关部署\n\n证书轮换与网关。\n",
		"A/证书.md":          "# 证书轮换\n\n零信任网关证书。\n",
		"B/description.md": "# B\n",
		"B/烹饪.md":          "# 烹饪\n\n菜谱。\n",
	})
	res, err := agentReclusterPlan(context.Background(), filepath.Join(root, "context"), []string{"A"}, nil, 20, 20, nil)
	require.NoError(t, err)
	require.NotNil(t, res["mapping"])
	// 少于 2 项的 scope 返回空
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"C/description.md": "# C\n",
		"C/only.md":        "# 唯一\n",
	})
	resSingle, err := agentReclusterPlan(context.Background(), filepath.Join(root, "context"), []string{"C"}, nil, 20, 20, nil)
	require.NoError(t, err)
	mapping, _ := resSingle["mapping"].(map[string]string)
	require.Empty(t, mapping)
}

func TestAgentReclusterPlanApply_分组plan与apply落盘(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":   "# root\n",
		"A/description.md": "# A\n",
		"A/零信任.md":         "# 零信任网关部署\n\n证书轮换与网关。\n",
		"A/证书.md":          "# 证书轮换\n\n零信任网关证书。\n",
		"A/烹饪.md":          "# 烹饪\n\n菜谱步骤。\n",
	})
	planRes, err := agentReclusterPlan(context.Background(), filepath.Join(root, "context"), []string{"A"}, nil, 20, 20, []string{"零信任网关"})
	require.NoError(t, err)
	require.NotNil(t, planRes["mapping"])
	mapping, ok := planRes["mapping"].(map[string]string)
	require.True(t, ok)
	require.NotEmpty(t, mapping)
	changed, err := agentReclusterApply(context.Background(), filepath.Join(root, "context"), mapping, []string{"A"}, filepath.Join(root, "workspace", "source-meta"), nil)
	require.NoError(t, err)
	require.NotEmpty(t, changed)
	_, err = os.Stat(filepath.Join(root, "context", "A", "零信任网关", "零信任.md"))
	require.NoError(t, err)
}

func TestPreflightAgentReclusterMapping_拒绝分支(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":   "# root\n",
		"A/description.md": "# A\n",
		"A/p1.md":          "# p1\n",
	})
	ctxRoot := filepath.Join(root, "context")
	scope := []string{filepath.Join(ctxRoot, "A")}
	err := preflightAgentReclusterMapping(ctxRoot, map[string]string{}, scope)
	require.Error(t, err, "空 mapping 拒绝")
	err = preflightAgentReclusterMapping(ctxRoot, map[string]string{"description.md": "A/x.md"}, scope)
	require.Error(t, err, "description.md 禁动")
	err = preflightAgentReclusterMapping(ctxRoot, map[string]string{"A/p1.md": "p2.md"}, scope)
	require.Error(t, err, "普通页不得放 context/ 根")
	err = preflightAgentReclusterMapping(ctxRoot, map[string]string{"A/p1.md": "B/same.md", "A/description.md": "B/d.md"}, scope)
	require.Error(t, err)
	err = preflightAgentReclusterMapping(ctxRoot, map[string]string{"A": "B/A"}, scope)
	require.Error(t, err, "scope 根目录自身不可移动（不在 scope.parents 内）")
	// 合法整目录映射
	require.NoError(t, preflightAgentReclusterMapping(ctxRoot, map[string]string{"A": "B/A"}, []string{ctxRoot}))
}

func TestExpandAgentReclusterMapping_目录展开(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":       "# root\n",
		"A/description.md":     "# A\n",
		"A/p1.md":              "# p1\n",
		"A/sub/description.md": "# sub\n",
		"A/sub/p2.md":          "# p2\n",
		"A/notmarkdown.txt":    "x\n",
	})
	expanded, err := expandAgentReclusterMapping(filepath.Join(root, "context"), map[string]string{"A": "B/A"})
	require.NoError(t, err)
	require.Equal(t, "B/A/p1.md", expanded["A/p1.md"])
	require.Equal(t, "B/A/sub/p2.md", expanded["A/sub/p2.md"])
	require.NotContains(t, expanded, "A/description.md")
	require.NotContains(t, expanded, "A/notmarkdown.txt")
}

func TestAgentReclusterTreeTargets_冲突后缀与不自嵌套(t *testing.T) {
	root := t.TempDir()
	writeReclusterFixture(t, filepath.Join(root, "context"), map[string]string{
		"description.md":     "# root\n",
		"主题A/description.md": "# 主题A\n",
		"主题A/安全.md":          "# 安全策略\n\n零信任网关。\n",
		"主题B/description.md": "# 主题B\n",
		"主题B/安全.md":          "# 安全审计\n\n日志审计。\n",
	})
	res, err := agentReclusterPlan(context.Background(), filepath.Join(root, "context"), []string{"."}, nil, 20, 20, nil)
	require.NoError(t, err)
	require.NotNil(t, res["mapping"])
}

// TestRewriteContextMarkdownLinks_相对链接重写 验证非尖括号相对链接也会按映射重写。
func TestRewriteContextMarkdownLinks_相对链接重写(t *testing.T) {
	root := t.TempDir()
	ctxRoot := filepath.Join(root, "context")
	sourceRoot := filepath.Join(root, "source-meta")
	writeReclusterFixture(t, ctxRoot, map[string]string{
		"description.md":    "# PersonalContext\n\n- [归档](归档/description.md)\n",
		"归档/description.md": "# 归档\n",
	})
	out, err := rewriteContextMarkdownLinks("# PersonalContext\n\n- [归档](归档/description.md)\n",
		ctxRoot, sourceRoot, "description.md", "description.md",
		map[string]string{"归档/description.md": "迁移/归档/description.md"})
	require.NoError(t, err)
	require.Contains(t, out, "(迁移/归档/description.md)")
}
