package personal_context

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
)

func TestNewContextPathError_契约分支(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NotEmpty(t, newContextPathError(sandbox, "context/new.md", "file"))
	require.Empty(t, newContextPathError(sandbox, "context/description.md", "file"))
	require.Empty(t, newContextPathError(sandbox, "context/主题/说明.md", "file"))
	// 含 .. 的相对路径不是“新建 Context 路径”候选，跳过契约校验（安全边界交给路径解析与文件工具）
	require.Empty(t, newContextPathError(sandbox, "context/../escape.md", "file"))
	longName := "context/" + strings.Repeat("长", 21) + ".md"
	require.NotEmpty(t, newContextPathError(sandbox, longName, "file"))
	require.Empty(t, newContextPathError(sandbox, "outside.md", "file"))
	// 已存在路径放行（不校验新路径契约）
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "A"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "A", "x.md"), []byte("# x\n"), 0o644))
	require.Empty(t, newContextPathError(sandbox, "context/A/x.md", "file"))
}

func TestDirectorySnapshot_容量状态与失败降级(t *testing.T) {
	sandbox := t.TempDir()
	dir := filepath.Join(sandbox, "context", "A")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "description.md"), []byte("# A\n"), 0o644))
	for i := 0; i < 20; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "p"+string(rune('a'+i))+".md"), []byte("# p\n"), 0o644))
	}
	snap := directorySnapshot(sandbox, dir, DefaultMaxPagesPerDirectory, DefaultMaxSubdirectoriesPerDirectory)
	require.Equal(t, 20, snap["ordinary_markdown_count"])
	require.Equal(t, "full", snap["page_capacity_state"])
	require.Equal(t, 0, snap["remaining_page_capacity"])
	require.NotEmpty(t, snap["guidance"])

	// 根目录 guidance
	rootSnap := directorySnapshot(sandbox, filepath.Join(sandbox, "context"), DefaultMaxPagesPerDirectory, DefaultMaxSubdirectoriesPerDirectory)
	require.Contains(t, rootSnap["guidance"], "这里只能保留 description.md 和目录。")

	// 不存在目录降级
	missing := directorySnapshot(sandbox, filepath.Join(sandbox, "context", "missing"), 20, 20)
	require.Equal(t, true, missing["stats_unavailable"])
	require.Contains(t, missing["guidance"], "目录统计暂不可用")
}

func TestSearchBounded_输出模式与限制(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "a.md"), []byte("alpha\nbeta\nalpha2\n"), 0o644))
	out := searchBounded(sandbox, map[string]any{"pattern": "alpha", "output_mode": "content", "path": "context"})
	require.True(t, out.Success)
	require.Equal(t, 2, out.Data["numLines"])
	require.Contains(t, out.Data["content"], "context/a.md:1:alpha")
	require.Contains(t, out.Data["content"], "context/a.md:3:alpha2")

	count := searchBounded(sandbox, map[string]any{"pattern": "alpha", "output_mode": "count", "path": "context"})
	require.True(t, count.Success)
	require.Equal(t, 2, count.Data["numMatches"])

	files := searchBounded(sandbox, map[string]any{"pattern": "alpha", "output_mode": "files_with_matches", "path": "context"})
	require.True(t, files.Success)
	require.Equal(t, []string{"context/a.md"}, files.Data["filenames"])

	bad := searchBounded(sandbox, map[string]any{"pattern": "alpha", "output_mode": "bogus"})
	require.False(t, bad.Success)
	require.Contains(t, bad.Error, "output_mode must be one of")

	missingPattern := searchBounded(sandbox, map[string]any{})
	require.False(t, missingPattern.Success)
	require.Equal(t, "pattern is required", missingPattern.Error)

	// context 行与 head_limit/offset（移除 a.md 以隔离 b.md 命中）
	require.NoError(t, os.Remove(filepath.Join(sandbox, "context", "a.md")))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "b.md"),
		[]byte("one\ntwo\nthree\nfour\nalpha five\nsix\n"), 0o644))
	ctxOut := searchBounded(sandbox, map[string]any{
		"pattern": "alpha", "output_mode": "content", "path": "context",
		"context": 1, "head_limit": 2, "offset": 0,
	})
	require.True(t, ctxOut.Success)
	require.Equal(t, 2, ctxOut.Data["appliedLimit"])
	require.Contains(t, ctxOut.Data["content"], "b.md-4-four")
	require.Contains(t, ctxOut.Data["content"], "b.md:5:alpha five")

	// glob / type
	gl := searchBounded(sandbox, map[string]any{"pattern": "alpha", "glob": "*.md", "path": "context"})
	require.True(t, gl.Success)
	ty := searchBounded(sandbox, map[string]any{"pattern": "alpha", "type": "markdown", "path": "context"})
	require.True(t, ty.Success)
	badType := searchBounded(sandbox, map[string]any{"pattern": "alpha", "type": "nope", "path": "context"})
	require.False(t, badType.Success)
	require.Contains(t, badType.Error, "unsupported grep type filter")
	// 越界路径拒绝
	escape := searchBounded(sandbox, map[string]any{"pattern": "alpha", "path": ".."})
	require.False(t, escape.Success)
	// 多行 + 忽略大小写
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "c.md"), []byte("foo\nbar\n"), 0o644))
	ml := searchBounded(sandbox, map[string]any{"pattern": `foo\s+bar`, "multiline": true, "path": "context"})
	require.True(t, ml.Success)
	require.Equal(t, 1, ml.Data["numLines"], "content 输出按命中行渲染，多行模式匹配行号以 match 起始行计")
	ic := searchBounded(sandbox, map[string]any{"pattern": "FOO", "-i": true, "path": "context"})
	require.True(t, ic.Success)
	require.NotEqual(t, 0, ic.Data["numLines"])
}

func TestMoveContextPath_校验与移动(t *testing.T) {
	sandbox := t.TempDir()
	ctxRoot := filepath.Join(sandbox, "context")
	require.NoError(t, os.MkdirAll(filepath.Join(ctxRoot, "A"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "A", "p.md"), []byte("# p\n"), 0o644))
	ok := moveContextPath(sandbox, map[string]any{"source_path": "A/p.md", "destination_path": "B/p.md"})
	require.False(t, ok.Success, "目标父目录不存在拒绝")
	require.NoError(t, os.MkdirAll(filepath.Join(ctxRoot, "B"), 0o755))
	ok = moveContextPath(sandbox, map[string]any{"source_path": "A/p.md", "destination_path": "B/p.md"})
	require.True(t, ok.Success)
	require.Equal(t, "B/p.md", ok.Data["destination_path"])
	require.Equal(t, "file", ok.Data["kind"])
	bad := moveContextPath(sandbox, map[string]any{"source_path": "description.md", "destination_path": "B/description.md"})
	require.False(t, bad.Success)
	// 非 md 文件拒绝
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "B", "x.txt"), []byte("x"), 0o644))
	nonMd := moveContextPath(sandbox, map[string]any{"source_path": "B/x.txt", "destination_path": "B/y.txt"})
	require.False(t, nonMd.Success)
	// 目标已存在拒绝
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "B", "q.md"), []byte("# q\n"), 0o644))
	exists := moveContextPath(sandbox, map[string]any{"source_path": "B/q.md", "destination_path": "B/q.md"})
	require.False(t, exists.Success)
}

func TestExpandBracesAndGlobPatterns(t *testing.T) {
	require.ElementsMatch(t, []string{"a1.md", "a2.md"}, expandBraces("a{1,2}.md"))
	require.ElementsMatch(t, []string{"a.md", "b.md"}, expandBraces("{a,b}.md"))
	patterns, err := globPatterns("*.md,*.txt", nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"*.md", "*.txt"}, patterns)
	patterns2, err := globPatterns("", "yaml")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"*.yaml", "*.yml"}, patterns2)
	_, err = globPatterns("", "unknown")
	require.Error(t, err)
}

func TestReclusterContextTool_参数校验与planApply(t *testing.T) {
	planCalled := false
	applyCalled := false
	activeTool := makeReclusterContextTool(
		func(_ context.Context, scopePaths []string, groupNames []string) (map[string]any, error) {
			planCalled = true
			return map[string]any{
				"mapping":       map[string]string{"A/p1.md": "A/安全/p1.md"},
				"unassigned":    []string{"A/p2.md"},
				"over_capacity": []string{"A/安全 projects 21 ordinary pages (limit 20 pages / 20 subdirectories)"},
			}, nil
		},
		func(_ context.Context, mapping map[string]string, scopePaths []string) (map[string]struct{}, error) {
			applyCalled = true
			return map[string]struct{}{mapping["A/p1.md"]: {}}, nil
		},
	)
	invoke := func(inputs map[string]any) map[string]any {
		result, err := activeTool.Invoke(context.Background(), inputs)
		require.NoError(t, err)
		return result
	}
	// 非法 scope_paths
	badScope := invoke(map[string]any{"scope_paths": "not-a-list"})
	require.Equal(t, false, badScope["success"])
	require.Contains(t, badScope["error"], "scope_paths must be a list")
	emptyScope := invoke(map[string]any{"scope_paths": []any{}})
	require.Equal(t, false, emptyScope["success"])
	emptyItems := invoke(map[string]any{"scope_paths": []any{"", "  "}})
	require.Equal(t, false, emptyItems["success"])
	require.Contains(t, emptyItems["error"], "at least one directory")
	badGroup := invoke(map[string]any{"group_names": []any{""}})
	require.Equal(t, false, badGroup["success"])
	require.Contains(t, badGroup["error"], "group_names must be a list")
	badMapping := invoke(map[string]any{"mapping": map[string]any{}})
	require.Equal(t, false, badMapping["success"])
	require.Contains(t, badMapping["error"], "mapping must be a non-empty")
	badMappingTypes := invoke(map[string]any{"mapping": map[string]any{"a": 1}})
	require.Equal(t, false, badMappingTypes["success"])
	require.Contains(t, badMappingTypes["error"], "mapping keys and values must all be strings")
	// 规划
	planned := invoke(map[string]any{"scope_paths": []any{"A"}})
	require.True(t, planCalled)
	require.Equal(t, true, planned["success"])
	data, ok := planned["data"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "planned", data["phase"])
	require.Equal(t, 1, data["entry_count"])
	require.Contains(t, data["guidance"], "unassigned 中的条目")
	require.Contains(t, data["guidance"], "over_capacity_groups 中的组")
	// 应用
	applied := invoke(map[string]any{"scope_paths": []any{"A"}, "mapping": map[string]any{"A/p1.md": "A/安全/p1.md"}})
	require.True(t, applyCalled)
	require.Equal(t, true, applied["success"])
	applyData := applied["data"].(map[string]any)
	require.Equal(t, "applied", applyData["phase"])
	require.Equal(t, 1, applyData["changed_count"])
}

func TestMakePersonalContextFileTools_工具集数量(t *testing.T) {
	sandbox := t.TempDir()
	op := sys_operation.NewLocalSysOperation(nil)
	toolsWithout := MakePersonalContextFileTools(op, sandbox, nil, nil)
	require.Len(t, toolsWithout, 7)
	plan := func(context.Context, []string, []string) (map[string]any, error) {
		return map[string]any{"mapping": map[string]string{}}, nil
	}
	apply := func(context.Context, map[string]string, []string) (map[string]struct{}, error) {
		return map[string]struct{}{}, nil
	}
	toolsWith := MakePersonalContextFileTools(op, sandbox, plan, apply)
	require.Len(t, toolsWith, 8)
	require.Equal(t, "recluster_context", toolsWith[len(toolsWith)-1].Card().Name)
	require.False(t, toolsWith[len(toolsWith)-1].Card().Idempotent)
	require.False(t, toolsWith[len(toolsWith)-1].Card().IsParallelSafe())
	// grep 卡片 parallel_safe=true
	grepCard := toolsWithout[5].Card()
	require.Equal(t, "grep", grepCard.Name)
	require.True(t, grepCard.IsParallelSafe())
	_ = tool.ErrStreamNotSupported
}
