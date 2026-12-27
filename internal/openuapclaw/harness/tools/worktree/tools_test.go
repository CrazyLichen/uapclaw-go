package worktree

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
)

// TestGenerateRandomSlug 测试随机 slug 格式
func TestGenerateRandomSlug(t *testing.T) {
	slug := generateRandomSlug()

	// 格式：<adj>-<noun>-<4hex>
	parts := strings.Split(slug, "-")
	if len(parts) != 3 {
		t.Errorf("随机 slug 应有 3 部分，实际: %d (%q)", len(parts), slug)
	}
	if len(parts[2]) != 4 {
		t.Errorf("hex 后缀应为 4 字符，实际: %d (%q)", len(parts[2]), parts[2])
	}

	// 验证 slug 合法
	if err := ValidateSlug(slug); err != nil {
		t.Errorf("随机 slug 应通过校验: %v", err)
	}
}

// TestEnterWorktreeTool_Invoke_已在Worktree 测试重复进入
func TestEnterWorktreeTool_Invoke_已在Worktree(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &fakeBackend{})

	// 使用 manager 内部的 sessionState 注入 ctx，确保 Invoke 检测到已有 session
	ctx := WithWorktreeSessionState(context.Background(), InitWorktreeSessionState())

	// 设置已有 session
	SetCurrentSession(ctx, &WorktreeSession{WorktreeName: "existing"})

	enterTool := &EnterWorktreeTool{
		worktreeToolBase: worktreeToolBase{manager: mgr},
	}

	result, err := enterTool.Invoke(ctx, map[string]any{}, nil)
	_ = err // 工具层错误通过 result 返回
	if result == nil {
		t.Fatal("结果不应为 nil")
	}
	errVal, ok := result["error"]
	if !ok {
		t.Error("已在 worktree 时应返回 error 字段")
	} else {
		if result["success"] != false {
			t.Errorf("失败应返回 success=false，实际 %v", result["success"])
		}
		if !strings.Contains(errVal.(string), "Already in worktree") {
			t.Errorf("错误信息应包含 'Already in worktree'，实际: %s", errVal)
		}
	}
}

// TestExitWorktreeTool_Invoke_无Session 测试无 session 退出
func TestExitWorktreeTool_Invoke_无Session(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &fakeBackend{})
	ctx := WithWorktreeSessionState(context.Background(), InitWorktreeSessionState())

	exitTool := &ExitWorktreeTool{
		worktreeToolBase: worktreeToolBase{manager: mgr},
	}

	result, _ := exitTool.Invoke(ctx, map[string]any{"action": "keep"}, nil)
	if result == nil {
		t.Fatal("结果不应为 nil")
	}
	if _, ok := result["error"]; !ok {
		t.Error("无 session 时应返回 error 字段")
	}
}

// TestExitWorktreeTool_Invoke_无效Action 测试无效 action
func TestExitWorktreeTool_Invoke_无效Action(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &fakeBackend{})
	ctx := WithWorktreeSessionState(context.Background(), InitWorktreeSessionState())
	SetCurrentSession(ctx, &WorktreeSession{WorktreeName: "test"})

	exitTool := &ExitWorktreeTool{
		worktreeToolBase: worktreeToolBase{manager: mgr},
	}

	result, _ := exitTool.Invoke(ctx, map[string]any{"action": "invalid"}, nil)
	if _, ok := result["error"]; !ok {
		t.Error("无效 action 应返回 error")
	}
}

// TestEnterWorktreeTool_Invoke_Enter失败 测试 Enter 失败场景
func TestEnterWorktreeTool_Invoke_Enter失败(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &failingBackend{})
	ctx := WithWorktreeSessionState(context.Background(), InitWorktreeSessionState())

	enterTool := &EnterWorktreeTool{
		worktreeToolBase: worktreeToolBase{manager: mgr},
	}

	result, _ := enterTool.Invoke(ctx, map[string]any{"name": "test-slug"}, nil)
	if result == nil {
		t.Fatal("结果不应为 nil")
	}
	if _, ok := result["error"]; !ok {
		t.Error("Enter 失败应返回 error")
	}
}

// failingBackend 总是返回错误的假后端
type failingBackend struct{}

func (f *failingBackend) Create(_ context.Context, _, _, _ string) (*WorktreeCreateResult, error) {
	return nil, fmt.Errorf("模拟失败")
}
func (f *failingBackend) Remove(_ context.Context, _, _ string, _ bool) bool { return false }
func (f *failingBackend) Exists(_ context.Context, _ string) bool            { return false }

// TestExitWorktreeTool_Invoke_Keep 测试 keep 退出
func TestExitWorktreeTool_Invoke_Keep(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &fakeBackend{})
	ctx := WithWorktreeSessionState(context.Background(), InitWorktreeSessionState())
	SetCurrentSession(ctx, &WorktreeSession{
		OriginalCWD:    "/home/user/project",
		WorktreePath:   "/tmp/worktree-test",
		WorktreeName:   "test",
		WorktreeBranch: "worktree-test",
	})

	exitTool := &ExitWorktreeTool{
		worktreeToolBase: worktreeToolBase{manager: mgr},
	}

	result, _ := exitTool.Invoke(ctx, map[string]any{"action": "keep"}, nil)
	if result == nil {
		t.Fatal("结果不应为 nil")
	}
	if result["success"] != true {
		t.Errorf("成功应返回 success=true，实际 %v", result["success"])
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		t.Fatalf("成功结果应包含 data map，实际 %#v", result)
	}
	if data["action"] != "keep" {
		t.Errorf("action 期望 keep，实际 %v", data["action"])
	}
	if data["worktree_name"] != "test" {
		t.Errorf("worktree_name 期望 test，实际 %v", data["worktree_name"])
	}
}

// TestWorktreeToolBase_StreamNotSupported 测试流式不支持
func TestWorktreeToolBase_StreamNotSupported(t *testing.T) {
	cfg := NewWorktreeConfig()
	mgr := NewWorktreeManager(cfg, &fakeBackend{})
	base := &worktreeToolBase{
		card:    tool.NewToolCard("test", "test", nil, nil),
		manager: mgr,
	}

	_, err := base.Stream(context.Background(), nil)
	if err == nil {
		t.Error("Stream 应返回 ErrStreamNotSupported")
	}
}

// TestRandomSlug_唯一性 测试随机 slug 不重复
func TestRandomSlug_唯一性(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 100; i++ {
		slug := generateRandomSlug()
		if seen[slug] {
			t.Errorf("随机 slug 重复: %s", slug)
		}
		seen[slug] = true
	}
}

func TestRandomInt_无越界(t *testing.T) {
	for _, n := range []int{1, 2, 3, 5, 7, 100} {
		for i := 0; i < 300; i++ {
			v := randomInt(n)
			if v < 0 || v >= n {
				t.Fatalf("randomInt(%d) = %d 越界", n, v)
			}
		}
	}
	if randomInt(0) != 0 {
		t.Error("randomInt(0) 应为 0")
	}
}

func TestEnterWorktreeTool_Invoke_成功返回ToolOutput信封(t *testing.T) {
	repo := t.TempDir()
	initGitRepoAt(t, repo)
	workspace := t.TempDir()
	slug := "tool-ok"
	target := WorktreePathFor(workspace, slug)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	backend := &recordingBackend{createResult: &WorktreeCreateResult{
		WorktreePath: target, WorktreeBranch: WorktreeBranchName(slug),
	}}
	mgr := NewWorktreeManager(NewWorktreeConfig(), backend)
	state := InitWorktreeSessionState()
	ctx := WithWorktreeSessionState(worktreeCtx(t, repo, workspace), state)
	enterTool := &EnterWorktreeTool{worktreeToolBase: worktreeToolBase{manager: mgr}}

	result, err := enterTool.Invoke(ctx, map[string]any{"name": slug})
	if err != nil {
		t.Fatalf("Invoke 返回 err: %v", err)
	}
	if result["success"] != true {
		t.Fatalf("成功应返回 success=true，实际 %#v", result)
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		t.Fatalf("成功结果应包含 data map，实际 %#v", result)
	}
	if data["worktree_path"] != target || data["worktree_branch"] != WorktreeBranchName(slug) {
		t.Fatalf("data 字段不符: %#v", data)
	}
	if GetCurrentSession(ctx) == nil {
		t.Fatal("Enter 后 ctx 中应可见 session（唯一状态源）")
	}
}
