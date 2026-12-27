package personal_context

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	harnesstools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools"
)

func TestRenderGrepAndMoveOutputBranches(t *testing.T) {
	require.Equal(t, "(empty result)", renderGrepOutput(harnesstools.ToolOutput{Success: true}))
	require.Equal(t, "bad", renderGrepOutput(harnesstools.ToolOutput{Success: false, Error: "bad"}))
	require.Equal(t, "(empty failure)", renderGrepOutput(harnesstools.ToolOutput{Success: false}))
	require.Equal(t, "line", renderGrepOutput(harnesstools.ToolOutput{
		Success: true, Data: map[string]any{"stdout": "line"},
	}))
	require.Equal(t, "No matches found.", renderGrepOutput(harnesstools.ToolOutput{
		Success: true, Data: map[string]any{"stdout": ""},
	}))
	truncated := renderGrepOutput(harnesstools.ToolOutput{
		Success: true, Data: map[string]any{"stdout": "x", "appliedLimit": 2},
	})
	require.Contains(t, truncated, "(Results truncated to 2 entries; pass offset to see more.)")
	failed := renderGrepOutput(harnesstools.ToolOutput{
		Success: false, Error: "err", Data: map[string]any{"stdout": "partial", "appliedLimit": 1, "exit_code": 2},
	})
	require.Contains(t, failed, "err")
	require.Contains(t, failed, "partial")
	failedNoErr := renderGrepOutput(harnesstools.ToolOutput{
		Success: false, Data: map[string]any{"stdout": "", "exit_code": 2},
	})
	require.Equal(t, "Search failed with exit code 2.", failedNoErr)

	require.Equal(t, "Moved file context/A/p.md to context/B/p.md; links were not rewritten.",
		renderMovePathOutput(harnesstools.ToolOutput{Success: true, Data: map[string]any{
			"kind": "file", "source_path": "A/p.md", "destination_path": "B/p.md",
		}}))
	require.Equal(t, "boom", renderMovePathOutput(harnesstools.ToolOutput{Success: false, Error: "boom"}))
	require.Equal(t, "(empty failure)", renderMovePathOutput(harnesstools.ToolOutput{Success: false}))
}

func TestParsingAndLineHelpers(t *testing.T) {
	require.Nil(t, pythonSplitLines(""))
	require.Equal(t, []string{"a", "b"}, pythonSplitLines("a\nb"))
	require.Equal(t, []string{"a", "b", "c"}, pythonSplitLines("a\r\nb\rc"))
	require.Equal(t, []string{"a"}, pythonSplitLines("a\n"))
	require.Equal(t, []string{"a", "b", "c", "d", "e", "f", "g", "h"}, pythonSplitLines("a\vb\fc\x1cd\x1de\x1ef\u0085g\u2028h"))

	require.Equal(t, 5, boundedInt(nil, 5, 10))
	require.Equal(t, 3, boundedInt(3, 5, 10))
	require.Equal(t, 0, boundedInt(-1, 5, 10))
	require.Equal(t, 10, boundedInt(99, 5, 10))
	require.Equal(t, 4, boundedInt(int64(4), 5, 10))
	require.Equal(t, 2, boundedInt(float64(2), 5, 10))
	require.Equal(t, 5, boundedInt(float64(2.5), 5, 10))
	require.Equal(t, 7, boundedInt(" 7 ", 5, 10))
	require.Equal(t, 5, boundedInt("", 5, 10))
	require.Equal(t, 5, boundedInt("bad", 5, 10))

	require.True(t, asBool(nil, true))
	require.False(t, asBool(nil, false))
	require.False(t, asBool(false, true))
	require.True(t, asBool(" YES ", false))
	for _, raw := range []string{"1", "true", "yes", "on"} {
		require.True(t, asBool(raw, false))
	}
	require.False(t, asBool("off", true))

	require.False(t, pythonTruthy(nil))
	require.True(t, pythonTruthy(true))
	require.False(t, pythonTruthy(false))
	require.False(t, pythonTruthy(0))
	require.True(t, pythonTruthy(1))
	require.True(t, pythonTruthy(int64(2)))
	require.True(t, pythonTruthy(float64(1.5)))
	require.False(t, pythonTruthy(""))
	require.True(t, pythonTruthy("x"))
	require.False(t, pythonTruthy([]any{}))
	require.True(t, pythonTruthy([]any{1}))
	require.False(t, pythonTruthy([]string{}))
	require.True(t, pythonTruthy([]string{"x"}))
	require.True(t, pythonTruthy(map[string]any{"x": 1}))

	require.Equal(t, []string{"a", "b"}, stringSliceValue([]string{"a", "b"}))
	require.Equal(t, []string{"a", "2"}, stringSliceValue([]any{"a", 2}))
	require.Empty(t, stringSliceValue(1))

	mapped, ok := toStringMap(map[string]string{"a": "b"})
	require.True(t, ok)
	require.Equal(t, "b", mapped["a"])
	mapped, ok = toStringMap(map[string]any{"a": "b"})
	require.True(t, ok)
	require.Equal(t, "b", mapped["a"])
	_, ok = toStringMap(map[string]any{"a": 1})
	require.False(t, ok)
	_, ok = toStringMap("nope")
	require.False(t, ok)
}

func TestFnmatchToRegexpBranches(t *testing.T) {
	cases := []struct {
		pattern string
		match   string
		noMatch string
	}{
		{"*.md", "a/b.md", "a/b.txt"},
		{"a?c", "abc", "ac"},
		{"[ab]x", "ax", "cx"},
		{"[!a]x", "bx", "ax"},
		{"[a-c]x", "bx", "dx"},
		{"foo[", "foo[", "foo"},
		{"foo]", "foo]", "foo"},
	}
	for _, tc := range cases {
		re, err := fnmatchToRegexp(tc.pattern)
		require.NoError(t, err, tc.pattern)
		require.True(t, re.MatchString(tc.match), "%s should match %s", tc.pattern, tc.match)
		require.False(t, re.MatchString(tc.noMatch), "%s should not match %s", tc.pattern, tc.noMatch)
	}
	require.True(t, matchesGlob("/tmp/a", "/tmp", nil))
	require.False(t, matchesGlob("/tmp/a/x.txt", "/tmp", []string{"*.md", "*.ps"}))
	require.True(t, matchesGlob("/tmp/a/x.md", "/tmp", []string{"*.md"}))
}

func TestAssertMarkdownMoveTreeBranches(t *testing.T) {
	root := t.TempDir()
	fileMD := filepath.Join(root, "a.md")
	fileTXT := filepath.Join(root, "a.txt")
	require.NoError(t, os.WriteFile(fileMD, []byte("# a"), 0o644))
	require.NoError(t, os.WriteFile(fileTXT, []byte("x"), 0o644))

	kind, err := assertMarkdownMoveTree(fileMD)
	require.NoError(t, err)
	require.Equal(t, "file", kind)
	_, err = assertMarkdownMoveTree(fileTXT)
	require.Error(t, err)
	_, err = assertMarkdownMoveTree(filepath.Join(root, "missing.md"))
	require.Error(t, err)

	dir := filepath.Join(root, "tree")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.md"), []byte("# a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "b.md"), []byte("# b"), 0o644))
	kind, err = assertMarkdownMoveTree(dir)
	require.NoError(t, err)
	require.Equal(t, "directory", kind)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.txt"), []byte("x"), 0o644))
	_, err = assertMarkdownMoveTree(dir)
	require.Error(t, err)

	link := filepath.Join(root, "link.md")
	require.NoError(t, os.Symlink(fileMD, link))
	_, err = assertMarkdownMoveTree(link)
	require.Error(t, err)
	require.Contains(t, err.Error(), "link or reparse point")

	require.NoError(t, os.Remove(filepath.Join(dir, "bad.txt")))
	require.NoError(t, os.Symlink(fileMD, filepath.Join(dir, "sub", "link.md")))
	_, err = assertMarkdownMoveTree(dir)
	require.Error(t, err)
}

func TestMoveContextPathMoreBranches(t *testing.T) {
	sandbox := t.TempDir()
	ctxRoot := filepath.Join(sandbox, "context")
	require.NoError(t, os.MkdirAll(filepath.Join(ctxRoot, "A", "sub"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(ctxRoot, "B"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "description.md"), []byte("# root\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "A", "p.md"), []byte("# p\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "A", "sub", "q.md"), []byte("# q\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctxRoot, "A", "note.txt"), []byte("x"), 0o644))

	fail := func(inputs map[string]any, contains string) {
		t.Helper()
		out := moveContextPath(sandbox, inputs)
		require.False(t, out.Success)
		if contains != "" {
			require.Contains(t, out.Error, contains)
		}
	}
	fail(map[string]any{"source_path": "missing.md", "destination_path": "B/m.md"}, "")
	fail(map[string]any{"source_path": "description.md", "destination_path": "B/description.md"}, "root description.md")
	fail(map[string]any{"source_path": "A/p.md", "destination_path": "X/p.md"}, "parent")
	fail(map[string]any{"source_path": "A/p.md", "destination_path": "A/p.txt"}, "Markdown file stem")
	fail(map[string]any{"source_path": "A/sub", "destination_path": "A/sub/nested"}, "own subtree")
	fail(map[string]any{"source_path": "A/note.txt", "destination_path": "B/note.txt"}, "")
	fail(map[string]any{"source_path": "A", "destination_path": "B/A"}, "only directories and Markdown")
	fail(map[string]any{"source_path": "A/p.md", "destination_path": "root.md"}, "ordinary Markdown")

	// 目录成功移动
	out := moveContextPath(sandbox, map[string]any{"source_path": "A/sub", "destination_path": "B/sub"})
	require.True(t, out.Success)
	require.Equal(t, "directory", out.Data["kind"])
	_, err := os.Stat(filepath.Join(ctxRoot, "B", "sub", "q.md"))
	require.NoError(t, err)

	// context 根为链接
	linkSandbox := t.TempDir()
	realCtx := filepath.Join(linkSandbox, "real")
	require.NoError(t, os.MkdirAll(realCtx, 0o755))
	require.NoError(t, os.Symlink(realCtx, filepath.Join(linkSandbox, "context")))
	out = moveContextPath(linkSandbox, map[string]any{"source_path": "a.md", "destination_path": "b.md"})
	require.False(t, out.Success)
	require.Contains(t, out.Error, "candidate Context root")

	// sandbox 不存在
	out = moveContextPath(filepath.Join(sandbox, "missing"), map[string]any{"source_path": "a.md", "destination_path": "b.md"})
	require.False(t, out.Success)
}

func TestReadTextAndSearchEdgeBranches(t *testing.T) {
	sandbox := t.TempDir()
	ctx := filepath.Join(sandbox, "context")
	require.NoError(t, os.MkdirAll(filepath.Join(ctx, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, ".git", "ignored.md"), []byte("needle\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "bom.md"), []byte("\xEF\xBB\xBFneedle\nline2\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "nul.md"), []byte("needle\x00rest"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "bad.md"), []byte{0xff, 0xfe, 'n'}, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "other.txt"), []byte("alpha\nbeta\nneedle three\nalpha five\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "multi.md"), []byte("foo\nbar\n"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(ctx, "other.txt"), filepath.Join(ctx, "link.txt")))
	require.NoError(t, os.Symlink(ctx, filepath.Join(ctx, "linkdir")))

	require.NotNil(t, readText(filepath.Join(ctx, "bom.md")))
	require.Nil(t, readText(filepath.Join(ctx, "nul.md")))
	require.Nil(t, readText(filepath.Join(ctx, "bad.md")))
	require.Nil(t, readText(filepath.Join(ctx, "missing.md")))

	big := filepath.Join(ctx, "big.txt")
	f, err := os.Create(big)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(maxFileBytes+1))
	require.NoError(t, f.Close())
	require.Nil(t, readText(big))

	// 缺路径 / 搜索路径非字符串与不存在
	out := searchBounded(sandbox, map[string]any{"pattern": "needle", "path": "missing"})
	require.False(t, out.Success)
	out = searchBounded(sandbox, map[string]any{"pattern": "needle", "path": 123})
	require.False(t, out.Success)
	// 目录搜索覆盖 VCS 跳过、链接跳过、BOM/二进制跳过、offset 应用
	out = searchBounded(sandbox, map[string]any{
		"pattern": "needle", "glob": "*.{md,txt}", "path": "context", "offset": 1, "head_limit": 2,
	})
	require.True(t, out.Success)
	require.Equal(t, 1, out.Data["appliedOffset"])
	content, _ := out.Data["content"].(string)
	require.NotContains(t, content, ".git")
	// 单文件搜索、-B/-A 与不显示行号
	require.True(t, searchBounded(sandbox, map[string]any{
		"pattern": "needle", "path": filepath.Join(ctx, "other.txt"),
	}).Success)
	ctxOut := searchBounded(sandbox, map[string]any{
		"pattern": "needle", "path": "context/other.txt", "-B": 1, "-A": 1, "-n": false,
	})
	require.True(t, ctxOut.Success)
	require.Contains(t, ctxOut.Data["content"], "context/other.txt:alpha")
	// 多行与 ignore_case 非 -i
	require.True(t, searchBounded(sandbox, map[string]any{
		"pattern": "foo\\s+bar", "multiline": true, "path": "context", "ignore_case": true,
	}).Success)
	// 无命中
	noHit := searchBounded(sandbox, map[string]any{"pattern": "no-such-text", "path": "context"})
	require.True(t, noHit.Success)
	require.Equal(t, 1, noHit.Data["exit_code"])
	// 非字符串 pattern
	require.True(t, searchBounded(sandbox, map[string]any{"pattern": 123, "path": "context"}).Data != nil)

	// walkSearchFiles emit=false 提前停止
	count := 0
	err = walkSearchFiles(ctx, sandbox, nil, func(string) bool {
		count++
		return false
	})
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// resolveSearchPath 默认路径 / 越界 / 非字符串
	resolved, err := resolveSearchPath(sandbox, nil)
	require.NoError(t, err)
	require.NotEmpty(t, resolved)
	_, err = resolveSearchPath(sandbox, "..")
	require.Error(t, err)
	_, err = resolveSearchPath(sandbox, 42)
	require.Error(t, err)
}

func TestReclusterAndWrappedToolsMoreBranches(t *testing.T) {
	// recluster 参数与异常分支
	active := makeReclusterContextTool(
		func(_ context.Context, scopePaths []string, groupNames []string) (map[string]any, error) {
			if len(groupNames) > 0 && groupNames[0] == "boom" {
				return nil, errors.New(strings.Repeat("x", 400))
			}
			return map[string]any{
				"mapping":       map[string]any{"A/p": "B/p"},
				"unassigned":    []any{"A/q", 7},
				"over_capacity": []any{"G"},
			}, nil
		},
		func(_ context.Context, mapping map[string]string, scopePaths []string) (map[string]struct{}, error) {
			if mapping["bad"] == "bad" {
				return nil, errors.New("apply failed")
			}
			return map[string]struct{}{mapping["A/p"]: {}}, nil
		},
	)
	invoke := func(inputs map[string]any) map[string]any {
		res, err := active.Invoke(context.Background(), inputs)
		require.NoError(t, err)
		return res
	}
	// []string 分支
	planned := invoke(map[string]any{"scope_paths": []string{"A"}, "group_names": []string{"G"}})
	require.Equal(t, true, planned["success"])
	data := planned["data"].(map[string]any)
	require.Equal(t, 1, data["entry_count"])
	require.Equal(t, "planned", data["phase"])
	// 空 mapping -> 引导分支
	empty := makeReclusterContextTool(
		func(context.Context, []string, []string) (map[string]any, error) {
			return map[string]any{"mapping": map[string]string{}}, nil
		},
		func(context.Context, map[string]string, []string) (map[string]struct{}, error) {
			return nil, nil
		},
	)
	emptyRes, err := empty.Invoke(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.Contains(t, emptyRes["data"].(map[string]any)["guidance"], "无需调整")
	// group_names 非法/plan 错误/apply 错误/mapping 非对象
	require.Equal(t, false, invoke(map[string]any{"group_names": "bad"})["success"])
	require.Equal(t, false, invoke(map[string]any{"group_names": []any{"x", 1}})["success"])
	planErr := invoke(map[string]any{"group_names": []any{"boom"}})
	require.Equal(t, false, planErr["success"])
	require.LessOrEqual(t, len([]rune(planErr["error"].(string))), 300)
	applyErr := invoke(map[string]any{"mapping": map[string]any{"bad": "bad"}})
	require.Equal(t, false, applyErr["success"])
	require.Equal(t, false, invoke(map[string]any{"mapping": []any{1}})["success"])
	// map[string]string 分支
	applied := invoke(map[string]any{"mapping": map[string]string{"A/p": "B/p"}})
	require.Equal(t, true, applied["success"])
	// 超 2000 条上限
	large := map[string]any{}
	for i := 0; i < reclusterMaxMap+1; i++ {
		large["p"+string(rune(i))] = "x"
	}
	require.Equal(t, false, invoke(map[string]any{"mapping": large})["success"])

	// 包装工具：只给 plan 不注册 recluster；Stream/Timeout；写/编辑非法路径
	op := sys_operation.NewLocalSysOperation(nil)
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	onlyPlan := MakePersonalContextFileTools(op, sandbox, func(context.Context, []string, []string) (map[string]any, error) {
		return map[string]any{}, nil
	}, nil)
	require.Len(t, onlyPlan, 7)
	all := MakePersonalContextFileTools(op, sandbox, func(context.Context, []string, []string) (map[string]any, error) {
		return map[string]any{"mapping": map[string]string{}}, nil
	}, func(context.Context, map[string]string, []string) (map[string]struct{}, error) {
		return map[string]struct{}{}, nil
	})
	for _, tl := range all {
		_, streamErr := tl.Stream(context.Background(), map[string]any{})
		require.Error(t, streamErr)
	}
	writeRes, err := all[1].Invoke(context.Background(), map[string]any{"file_path": "context/root.md", "content": "x"})
	require.NoError(t, err)
	require.Equal(t, false, writeRes["success"])
	editRes, err := all[2].Invoke(context.Background(), map[string]any{"file_path": "context/root.md"})
	require.NoError(t, err)
	require.Equal(t, false, editRes["success"])
	// grep 工具包装与 move_path 包装
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "a.md"), []byte("needle\n"), 0o644))
	grepRes, err := all[5].Invoke(context.Background(), map[string]any{"pattern": "needle", "path": "context"})
	require.NoError(t, err)
	require.Equal(t, true, grepRes["success"])
	require.NotEmpty(t, grepRes["__mapped_content"])
	moveRes, err := all[6].Invoke(context.Background(), map[string]any{"source_path": "missing.md", "destination_path": "b.md"})
	require.NoError(t, err)
	require.Equal(t, false, moveRes["success"])
}

func TestDirectorySnapshotMoreBranches(t *testing.T) {
	sandbox := t.TempDir()
	ctx := filepath.Join(sandbox, "context")
	require.NoError(t, os.MkdirAll(ctx, 0o755))
	// 5 上限：4 目录 + 4 页 = near_limit
	for i := 0; i < 4; i++ {
		require.NoError(t, os.Mkdir(filepath.Join(ctx, "d"+string(rune('a'+i))), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(ctx, "p"+string(rune('a'+i))+".md"), []byte("# p\n"), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "plain.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(ctx, "plain.txt"), filepath.Join(ctx, "lnk")))
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "description.md"), []byte("# root\n"), 0o644))
	near := directorySnapshot(sandbox, ctx, 5, 5)
	require.Equal(t, "near_limit", near["page_capacity_state"])
	require.Equal(t, "near_limit", near["subdirectory_capacity_state"])
	require.Contains(t, near["guidance"], "根目录的子目录数接近上限")
	require.Equal(t, 7, near["direct_file_count"], "普通文件+链接都计入 direct_files")

	// 5 页 + 5 目录 = full
	require.NoError(t, os.WriteFile(filepath.Join(ctx, "pe.md"), []byte("# p\n"), 0o644))
	require.NoError(t, os.Mkdir(filepath.Join(ctx, "de"), 0o755))
	full := directorySnapshot(sandbox, ctx, 5, 5)
	require.Equal(t, "full", full["page_capacity_state"])
	require.Equal(t, "full", full["subdirectory_capacity_state"])
	require.Contains(t, full["guidance"], "根目录的子目录数已达到上限")

	// 业务目录 near/full 页面引导
	sub := filepath.Join(ctx, "dchild")
	require.NoError(t, os.Mkdir(sub, 0o755))
	for i := 0; i < 4; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(sub, "q"+string(rune('a'+i))+".md"), []byte("# q\n"), 0o644))
	}
	nearSub := directorySnapshot(sandbox, sub, 5, 5)
	require.Contains(t, nearSub["guidance"], "该目录接近建议上限")
	require.NoError(t, os.WriteFile(filepath.Join(sub, "qe.md"), []byte("# q\n"), 0o644))
	fullSub := directorySnapshot(sandbox, sub, 5, 5)
	require.Contains(t, fullSub["guidance"], "该目录已达到建议上限")

	// 沙箱不存在 / 路径越界 / 链接 / 非目录
	missing := directorySnapshot(filepath.Join(sandbox, "nope"), ctx, 5, 5)
	require.Equal(t, true, missing["stats_unavailable"])
	outside := directorySnapshot(sandbox, t.TempDir(), 5, 5)
	require.Equal(t, true, outside["stats_unavailable"])
	linkDir := filepath.Join(sandbox, "linkctx")
	require.NoError(t, os.Symlink(ctx, linkDir))
	linked := directorySnapshot(sandbox, linkDir, 5, 5)
	require.Equal(t, true, linked["stats_unavailable"])
	fileTarget := directorySnapshot(sandbox, filepath.Join(ctx, "plain.txt"), 5, 5)
	require.Equal(t, true, fileTarget["stats_unavailable"])
}

func TestNewContextPathErrorMoreBranches(t *testing.T) {
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context", "A"), 0o755))
	require.Empty(t, newContextPathError(sandbox, 123, "file"))
	require.Empty(t, newContextPathError(sandbox, "   ", "file"))
	require.Empty(t, newContextPathError(sandbox, "context\\a.md", "file"))
	require.Empty(t, newContextPathError(sandbox, "context", "file"))
	require.Empty(t, newContextPathError(sandbox, "context/A/x.md", "file"))
	require.Empty(t, newContextPathError(sandbox, filepath.Join(sandbox, "context", "A", "y.md"), "file"))
	longDir := "context/" + strings.Repeat("目", 21) + "/x.md"
	require.Contains(t, newContextPathError(sandbox, longDir, "file"), "candidate Context directory name")
	dirLong := "context/" + strings.Repeat("目", 21)
	require.Contains(t, newContextPathError(sandbox, dirLong, "directory"), "candidate Context directory name")
	require.Empty(t, newContextPathError(sandbox, "context/新目录", "directory"))
	require.Empty(t, newContextPathError(sandbox, "context/说明/description.md", "file"))
	// path 为 .. 或越界
	require.Empty(t, newContextPathError(sandbox, "../x.md", "file"))
	require.Empty(t, newContextPathError(sandbox, "context/A/../x.md", "file"))
	// 根为软链时仍有基本余额
	require.False(t, fileToolsPathIsLinkOrReparse(filepath.Join(sandbox, "context")))
}
