package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	coresession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation/cwd"
)

// TestWorktreeRail_New 测试创建
func TestWorktreeRail_New(t *testing.T) {
	rail := NewWorktreeRail()
	if rail == nil {
		t.Fatal("NewWorktreeRail 不应返回 nil")
	}
	if rail.Priority() != 100 {
		t.Errorf("Priority 期望 100，实际 %d", rail.Priority())
	}
}

// TestWorktreeRail_NewWithOptions 测试带选项创建
func TestWorktreeRail_NewWithOptions(t *testing.T) {
	handler := func(_ context.Context, _ WorktreeEvent) error { return nil }
	cfg := NewWorktreeConfig()
	cfg.Enabled = true
	rail := NewWorktreeRail(
		WithWorktreeRailConfig(cfg),
		WithWorktreeRailEventHandler(handler),
	)
	if rail.userConfig.Enabled != true {
		t.Error("config 应设置 Enabled=true")
	}
	if rail.eventHandler == nil {
		t.Error("eventHandler 应设置")
	}
}

// TestWorktreeRail_BeforeInvoke_无Session 测试无 session 恢复
func TestWorktreeRail_BeforeInvoke_无Session(t *testing.T) {
	rail := NewWorktreeRail()
	wtState := InitWorktreeSessionState()
	ctx := WithWorktreeSessionState(context.Background(), wtState)

	err := rail.BeforeInvoke(ctx, nil)
	if err != nil {
		t.Errorf("BeforeInvoke(nil cbc) 不应返回错误: %v", err)
	}
}

// TestWorktreeRail_AfterInvoke_无Session 测试无 session 持久化
func TestWorktreeRail_AfterInvoke_无Session(t *testing.T) {
	rail := NewWorktreeRail()
	wtState := InitWorktreeSessionState()
	ctx := WithWorktreeSessionState(context.Background(), wtState)

	err := rail.AfterInvoke(ctx, nil)
	if err != nil {
		t.Errorf("AfterInvoke(nil cbc) 不应返回错误: %v", err)
	}
}

// TestDetectSetup_Python 测试 pyproject.toml 检测
func TestDetectSetup_Python(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[project]"), 0o644)
	commands := detectSetup(dir)
	if len(commands) != 1 || commands[0] != "uv sync --quiet" {
		t.Errorf("Python 项目应返回 'uv sync --quiet'，实际: %v", commands)
	}
}

// TestDetectSetup_Node 测试 package.json 检测
func TestDetectSetup_Node(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0o644)
	commands := detectSetup(dir)
	if len(commands) != 1 || commands[0] != "npm install --silent" {
		t.Errorf("Node 项目应返回 'npm install --silent'，实际: %v", commands)
	}
}

// TestDetectSetup_Unknown 测试未知项目
func TestDetectSetup_Unknown(t *testing.T) {
	dir := t.TempDir()
	commands := detectSetup(dir)
	if len(commands) != 0 {
		t.Errorf("未知项目应返回空命令，实际: %v", commands)
	}
}

// TestDiffSummaryRail_Remove 测试 action=remove 时跳过
func TestDiffSummaryRail_Remove(t *testing.T) {
	rail := &DiffSummaryRail{}
	ctx := context.Background()
	session := &WorktreeSession{
		WorktreePath:       "/tmp/test",
		OriginalHeadCommit: "abc123",
	}

	result, err := rail.BeforeWorktreeExit(ctx, nil, session, "remove")
	if err != nil {
		t.Errorf("BeforeWorktreeExit 不应返回错误: %v", err)
	}
	// action=remove 时应返回 nil（不干预）
	if result != nil {
		t.Errorf("action=remove 时应返回 nil，实际: %v", result)
	}
}

// TestWithWorktreeRailLifecycleRails 验证 WithWorktreeRailLifecycleRails 选项。
func TestWithWorktreeRailLifecycleRails(t *testing.T) {
	rail1 := &DiffSummaryRail{}
	rail2 := &DiffSummaryRail{}
	opt := WithWorktreeRailLifecycleRails(rail1, rail2)
	cfg := &worktreeRailOptions{}
	opt(cfg)
	assert.Len(t, cfg.lifecycleRails, 2)
}

// TestWithCommands 验证 WithCommands 选项。
func TestWithCommands(t *testing.T) {
	opt := WithCommands("npm install", "npm run build")
	r := &AutoSetupRail{}
	opt(r)
	assert.Equal(t, []string{"npm install", "npm run build"}, r.commands)
}

// TestWorktreeRail_BeforeInvoke_CwdState缺失返回AbortError 验证 EV-S-10：
// 会话已恢复但 ctx 缺 CwdState 时不能静默跳过——记 Error 并返回 AbortError 中断调用。
func TestWorktreeRail_BeforeInvoke_CwdState缺失返回AbortError(t *testing.T) {
	rail := NewWorktreeRail()
	sess := coresession.NewSession(coresession.WithSessionID("wt-rail-sess"))
	sess.UpdateState(map[string]any{
		sessionStateKey: map[string]any{
			"worktree_path":   "/tmp/wt-demo",
			"worktree_name":   "demo",
			"worktree_branch": "wt/demo",
		},
	})
	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, sess)

	err := rail.BeforeInvoke(context.Background(), cbc)
	if err == nil {
		t.Fatal("CwdState 缺失时应返回 error")
	}
	var abortErr *cb.AbortError
	if !errors.As(err, &abortErr) {
		t.Fatalf("CwdState 缺失应返回 AbortError 以中断 invoke，实际 %v", err)
	}
}

// TestWorktreeRail_BeforeInvoke_有CwdState正常恢复 验证 CwdState 存在时恢复 CWD 且不报错。
func TestWorktreeRail_BeforeInvoke_有CwdState正常恢复(t *testing.T) {
	rail := NewWorktreeRail()
	sess := coresession.NewSession(coresession.WithSessionID("wt-rail-sess-2"))
	sess.UpdateState(map[string]any{
		sessionStateKey: map[string]any{
			"worktree_path":   "/tmp/wt-demo",
			"worktree_name":   "demo",
			"worktree_branch": "wt/demo",
		},
	})
	cwdState := cwd.InitCwd(t.TempDir())
	ctx := cwd.WithCwdState(context.Background(), cwdState)
	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, sess)

	if err := rail.BeforeInvoke(ctx, cbc); err != nil {
		t.Fatalf("CwdState 存在时不应报错: %v", err)
	}
	if got, _ := cwd.GetCwd(ctx); got != "/tmp/wt-demo" {
		t.Errorf("CWD 应恢复到 worktree_path，实际 %q", got)
	}
}
