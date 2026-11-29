package utils

import (
	"context"
	"testing"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

<<<<<<< Updated upstream:internal/common/utils/ctxutil_test.go
=======
// PrivateAgentResources 单个 TeamAgent 的实例级运行时资源。
// 四象限分解的第四象限：每实例独占的资源。
// 与 TeamInfra（进程级共享）不同，每个 TeamAgent 有自己的 harness/worktree/memory 等。
// Python: PrivateAgentResources (openjiuwen/agent_teams/agent/resources.py)
type PrivateAgentResources struct {
	// Harness 底层 DeepAgent 运行时的 Harness
	Harness *agentteams.TeamHarness
	// WorktreeManager Worktree 管理器
	// TODO(#9.66a): WorktreeManager 实现后替换为具体类型
	WorktreeManager any
	// MemoryManager 团队记忆管理器。⤴️ 9.64 回填完成
	MemoryManager *memory.TeamMemoryManager
	// FirstIterGate 首轮迭代门控
	// TODO(#9.68): FirstIterationGate 类型
	FirstIterGate any
	// ModelAllocator 模型分配器（仅 Leader）。⤴️ 9.64 回填完成
	ModelAllocator models.ModelAllocator
}

>>>>>>> Stashed changes:internal/agent_teams/agent/resources.go
// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// TestCanceled 防 D4 回归：只认 context.Canceled，DeadlineExceeded 不算取消。
func TestCanceled(t *testing.T) {
	if Canceled(context.Background()) {
		t.Fatal("未取消的 ctx 不应判定为取消")
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if !Canceled(cancelCtx) {
		t.Fatal("已取消的 ctx 应判定为取消")
	}

	dlCtx, dlCancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer dlCancel()
	<-dlCtx.Done()
	if Canceled(dlCtx) {
		t.Fatal("超时不应被判定为取消（需按错误上报，对齐 Python TimeoutError 属 Exception）")
	}

	if Canceled(context.TODO()) {
		t.Fatal("TODO ctx 不应判定为取消")
	}

	// nil ctx 不得 panic（公共工具函数不要求调用方保证非 nil）
	// 用类型化 nil 变量传参，规避 SA1012 对 nil 字面量的静态检查。
	var nilCtx context.Context
	if Canceled(nilCtx) {
		t.Fatal("nil ctx 应返回 false")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
