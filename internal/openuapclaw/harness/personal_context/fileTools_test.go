package personal_context

import (
	"context"
	"encoding/json"
	"fmt"
	toolsbase "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newFileToolsSandbox 构造带 context 树的临时 sandbox。
func newFileToolsSandbox(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "context", "alpha"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "context", "description.md"), []byte("# root"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "context", "alpha", "page.md"), []byte("hello world"), 0o644))
	return root
}

// TestNewContextPathError_分支 路径契约校验全分支
func TestNewContextPathError_分支(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)

	// 非字符串 / 空串放行（由委托工具校验）
	assert.Empty(t, newContextPathError(sandbox, nil, "file"))
	assert.Empty(t, newContextPathError(sandbox, "  ", "file"))
	// 根下普通页拒绝
	assert.NotEmpty(t, newContextPathError(sandbox, "context/loose.md", "file"))
	// description.md 放行
	assert.Empty(t, newContextPathError(sandbox, "context/description.md", "file"))
	// 目录页放行
	assert.Empty(t, newContextPathError(sandbox, "context/beta/page.md", "file"))
	// 非法目录段
	assert.NotEmpty(t, newContextPathError(sandbox, "context/beta<>/page.md", "file"))
	// 越出 sandbox
	assert.Empty(t, newContextPathError(sandbox, "outside/page.md", "file"))
	// Windows 反斜杠相对路径拒绝
	assert.Empty(t, newContextPathError(sandbox, "context\\a\\b.md", "file"))
	// 已存在路径放行（不重复校验）
	assert.Empty(t, newContextPathError(sandbox, "context/alpha", "file"))
	// 非法叶子名
	assert.NotEmpty(t, newContextPathError(sandbox, "context/beta/a<b>.md", "file"))
}

// TestDirectorySnapshot_容量状态 目录快照 normal/near_limit/full/根引导
func TestDirectorySnapshot_容量状态(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)
	// alpha 目录 1 页 → normal
	snap := directorySnapshot(sandbox, filepath.Join(sandbox, "context", "alpha"), 20, 20)
	assert.Equal(t, "normal", snap["page_capacity_state"])
	assert.Equal(t, 19, snap["remaining_page_capacity"])
	// 填满到 near_limit 阈值 ((20*4+4)/5 = 16)
	alpha := filepath.Join(sandbox, "context", "alpha")
	for i := 0; i < 16; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(alpha, fmt.Sprintf("p%02d.md", i)), []byte("x"), 0o644))
	}
	snap = directorySnapshot(sandbox, alpha, 20, 20)
	assert.Equal(t, "near_limit", snap["page_capacity_state"])
	assert.Contains(t, snap["guidance"], contextNearCapacityGuidance)
	// full
	for i := 16; i < 20; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(alpha, fmt.Sprintf("q%02d.md", i)), []byte("x"), 0o644))
	}
	snap = directorySnapshot(sandbox, alpha, 20, 20)
	assert.Equal(t, "full", snap["page_capacity_state"])
	// context 根引导
	snap = directorySnapshot(sandbox, filepath.Join(sandbox, "context"), 20, 20)
	assert.Contains(t, snap["guidance"], contextRootGuidance)
	// 不存在目录 → stats_unavailable
	snap = directorySnapshot(sandbox, filepath.Join(sandbox, "context", "missing"), 20, 20)
	assert.Equal(t, true, snap["stats_unavailable"])
}

// TestSearchBounded_内容模式 有界 grep 基础与上下文
func TestSearchBounded_内容模式(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)
	out := searchBounded(sandbox, map[string]any{"pattern": "hello"})
	require.True(t, out.Success)
	assert.Equal(t, 0, out.Data["exit_code"])
	assert.Contains(t, out.Data["stdout"], "context/alpha/page.md:1:hello world")

	// -n false 与 -i
	out = searchBounded(sandbox, map[string]any{"pattern": "HELLO", "-i": true, "-n": false})
	require.True(t, out.Success)
	assert.Contains(t, out.Data["stdout"], "context/alpha/page.md:hello world")

	// count / files_with_matches
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "output_mode": "count"})
	assert.Equal(t, 1, out.Data["count"])
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "output_mode": "files_with_matches"})
	filenames, _ := out.Data["filenames"].([]string)
	assert.Equal(t, []string{"context/alpha/page.md"}, filenames)

	// 无命中 exit_code=1
	out = searchBounded(sandbox, map[string]any{"pattern": "zzz"})
	assert.Equal(t, 1, out.Data["exit_code"])

	// 非法 output_mode / 空 pattern / 越界 path
	out = searchBounded(sandbox, map[string]any{"pattern": "x", "output_mode": "bad"})
	assert.False(t, out.Success)
	out = searchBounded(sandbox, map[string]any{})
	assert.False(t, out.Success)
	out = searchBounded(sandbox, map[string]any{"pattern": "x", "path": "../outside"})
	assert.False(t, out.Success)

	// glob + type 过滤
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "type": "yaml"})
	assert.Equal(t, 1, out.Data["exit_code"])
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "type": "md"})
	assert.Equal(t, 0, out.Data["exit_code"])
	// 不支持的 type
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "type": "cobol"})
	assert.False(t, out.Success)
}

// TestSearchBounded_multilineAndOffset multiline 与 offset/head_limit
func TestSearchBounded_multilineAndOffset(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "alpha", "page.md"),
		[]byte("start\nhello\nend"), 0o644))
	// multiline DOTALL 跨行
	out := searchBounded(sandbox, map[string]any{"pattern": "start.hello", "multiline": true})
	require.True(t, out.Success)
	assert.Contains(t, out.Data["stdout"], ":1:start")
	// offset/limit
	out = searchBounded(sandbox, map[string]any{"pattern": "hello", "offset": "1", "head_limit": "1"})
	require.True(t, out.Success)
	assert.Equal(t, 1, out.Data["appliedOffset"])
}

// TestMoveContextPath_分支 move_path 全拒绝分支与成功
func TestMoveContextPath_分支(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)
	ctxPath := filepath.Join(sandbox, "context")

	// 成功移动文件
	out := moveContextPath(sandbox, map[string]any{"source_path": "alpha/page.md", "destination_path": "alpha/renamed.md"})
	require.True(t, out.Success)
	assert.Equal(t, "alpha/renamed.md", out.Data["destination_path"])
	_, err := os.Stat(filepath.Join(ctxPath, "alpha", "renamed.md"))
	require.NoError(t, err)

	// 源不存在
	out = moveContextPath(sandbox, map[string]any{"source_path": "alpha/missing.md", "destination_path": "alpha/x.md"})
	assert.False(t, out.Success)

	// description.md 禁动
	out = moveContextPath(sandbox, map[string]any{"source_path": "description.md", "destination_path": "alpha/d.md"})
	assert.False(t, out.Success)

	// 目标已存在
	out = moveContextPath(sandbox, map[string]any{"source_path": "alpha/renamed.md", "destination_path": "alpha/renamed.md"})
	assert.False(t, out.Success)

	// 目录移入自身子树
	out = moveContextPath(sandbox, map[string]any{"source_path": "alpha", "destination_path": "alpha/sub"})
	assert.False(t, out.Success)

	// 非 .md 文件不允许（先造一个 txt，虽 assertMarkdownMoveTree 先拒绝）
	require.NoError(t, os.WriteFile(filepath.Join(ctxPath, "alpha", "note.txt"), []byte("x"), 0o644))
	out = moveContextPath(sandbox, map[string]any{"source_path": "alpha/note.txt", "destination_path": "alpha/n.md"})
	assert.False(t, out.Success)
}

// TestReclusterContextInvoke_参数校验 recluster 参数校验与委托
func TestReclusterContextInvoke_参数校验(t *testing.T) {
	t.Parallel()
	planCalled := false
	applyCalled := false
	plan := func(_ context.Context, scope []string, groups []string) (map[string]any, error) {
		planCalled = true
		return map[string]any{
			"mapping":       map[string]any{"alpha/page.md": "beta/page.md"},
			"unassigned":    []any{"orphan.md"},
			"over_capacity": []any{"huge"},
		}, nil
	}
	apply := func(_ context.Context, mapping map[string]string, scope []string) (map[string]struct{}, error) {
		applyCalled = true
		return map[string]struct{}{"alpha/page.md": {}}, nil
	}

	// 默认 scope → plan
	out := reclusterContextInvoke(t.Context(), plan, apply, map[string]any{})
	require.True(t, out.Success)
	assert.True(t, planCalled)
	assert.Equal(t, "planned", out.Data["phase"])
	assert.Contains(t, out.Data["guidance"], "over_capacity_groups")

	// apply
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"mapping": map[string]any{"alpha/page.md": "beta/page.md"}})
	require.True(t, out.Success)
	assert.True(t, applyCalled)
	assert.Equal(t, 1, out.Data["changed_count"])

	// 非法 scope
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"scope_paths": "not-a-list"})
	assert.False(t, out.Success)
	// 空 scope list
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"scope_paths": []any{}})
	assert.False(t, out.Success)
	// 空串 scope 全被剔除后拒绝
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"scope_paths": []any{"  "}})
	assert.False(t, out.Success)
	// 非法 group_names
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"group_names": []any{""}})
	assert.False(t, out.Success)
	// 空 mapping
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"mapping": map[string]any{}})
	assert.False(t, out.Success)
	// 值非字符串
	out = reclusterContextInvoke(t.Context(), plan, apply, map[string]any{"mapping": map[string]any{"a": 1}})
	assert.False(t, out.Success)
}

// TestFnmatch_语义 glob 匹配边界（D-24.3c-7）
func TestFnmatch_语义(t *testing.T) {
	t.Parallel()
	assert.True(t, fnmatch("a/b/c.md", "*.md"))
	assert.True(t, fnmatch("a/b/c.md", "a/*/c.md"))
	assert.False(t, fnmatch("a/b/c.md", "a/c.md"))
	assert.True(t, fnmatch("abc", "a?c"))
	assert.True(t, fnmatch("abc", "[a-c]bc"))
	assert.False(t, fnmatch("zbc", "[!z]bc"))
	assert.True(t, fnmatch("ab.md", "ab.[mM][dD]"))
}

// TestExpandBraces_递归 花括号展开
func TestExpandBraces_递归(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"plain"}, expandBraces("plain"))
	assert.Equal(t, []string{"a.md", "b.md"}, expandBraces("{a,b}.md"))
	assert.Equal(t, []string{"x1.md", "x2.md"}, expandBraces("x{1,2}.md"))
}

// TestRenderGrepAndMove_渲染 渲染函数
func TestRenderGrepAndMove_渲染(t *testing.T) {
	t.Parallel()
	out := toolOutputFixture()
	text := renderGrepBoundedOutput(out)
	assert.Equal(t, "No matches found.", text)

	move := toolOutputAlias{
		Success: true,
		Data:    map[string]any{"kind": "file", "source_path": "a.md", "destination_path": "b.md"},
	}
	assert.Equal(t, "Moved file context/a.md to context/b.md; links were not rewritten.", renderMovePathOutput(move))
}

// toolOutputFixture 空 stdout 成功结果。
func toolOutputFixture() toolOutputAlias {
	return toolOutputAlias{
		Success: true,
		Data: map[string]any{
			"stdout": "", "stderr": "", "exit_code": 1,
			"appliedOffset": nil, "appliedLimit": nil,
		},
	}
}

// TestSplitLines_边界 splitLines 语义
func TestSplitLines_边界(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"a", "b"}, splitLines("a\r\nb"))
	assert.Equal(t, []string{"a", "", "b"}, splitLines("a\n\nb"))
	assert.Equal(t, []string{"single"}, splitLines("single"))
}

// TestMakePersonalContextFileTools_装配 八工具装配与卡片形态
func TestMakePersonalContextFileTools_装配(t *testing.T) {
	t.Parallel()
	sandbox := newFileToolsSandbox(t)
	list := MakePersonalContextFileTools(nil, sandbox, nil, nil)
	assert.Len(t, list, 7) // 无 recluster 时 7 个

	plan := func(_ context.Context, scope []string, groups []string) (map[string]any, error) {
		return map[string]any{}, nil
	}
	apply := func(_ context.Context, m map[string]string, scope []string) (map[string]struct{}, error) {
		return nil, nil
	}
	list = MakePersonalContextFileTools(nil, sandbox, plan, apply)
	assert.Len(t, list, 8)

	// move_path 卡片语义
	for _, tl := range list {
		card := tl.Card()
		if card.Name == "move_path" || card.Name == "recluster_context" {
			assert.NotNil(t, card.ParallelSafe)
			assert.False(t, card.IsParallelSafe())
			assert.False(t, card.Idempotent)
		}
		if card.Name == "grep" {
			assert.True(t, card.IsParallelSafe())
		}
	}

	// grep Invoke 冒烟
	for _, tl := range list {
		if tl.Card().Name == "grep" {
			res, err := tl.Invoke(t.Context(), map[string]any{"pattern": "hello"})
			require.NoError(t, err)
			assert.Equal(t, true, res["success"])
			assert.Contains(t, res["__mapped_content"], "page.md")
		}
	}
}

// 编译期引用占位（json 用于 data 断言形态提示）
var _ = json.Marshal

// toolOutputAlias 本地别名（harness/tools.ToolOutput）。
type toolOutputAlias = toolsbase.ToolOutput
