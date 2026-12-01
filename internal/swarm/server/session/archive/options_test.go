package archive

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
)

// Session option 路径单测（对齐 Python _session 的 project_id /
// preloaded_meta 参数，批量清点快照免重复读盘）。

// TestSession_WithProjectID显式项目跳过推导 显式 project_id 生效：
// 项目锁/父操作检查按显式项目走，而非元数据推导的 default。
func TestSession_WithProjectID显式项目跳过推导(t *testing.T) {
	setupRoot(t)
	// 会话元数据无 project_id → 推导为 default；但批量方声明归属 pX。
	makeSession(t, "opt_a", map[string]any{"session_id": "opt_a"})
	service := NewService(&stubRuntime{}, "owner-opt")
	defer service.Close()

	// pX 上有未完成 operation → 显式路径应被父操作检查拦下
	if _, err := lifecycle.Begin("project", "pX", "archive", true); err != nil {
		t.Fatalf("造项目 operation 失败: %v", err)
	}
	_, err := service.Session(context.Background(), "opt_a", "archive", "ch-1", "",
		WithProjectID("pX"))
	if lcErr, ok := err.(*lifecycle.LifecycleError); !ok || lcErr.Code != "OPERATION_IN_PROGRESS" {
		t.Errorf("显式 pX 有未完成 operation，应报 OPERATION_IN_PROGRESS，实际 %v", err)
	}
	// 同一会话不带 option：锁走 default，操作正常受理
	if _, err := service.Session(context.Background(), "opt_a", "archive", "ch-1", ""); err != nil {
		t.Fatalf("default 路径不应被 pX 的 operation 拦截: %v", err)
	}
}

// TestSession_WithPreloadedMeta免读盘 preloaded meta 生效：
// 目录元数据缺失时以快照为准（cron 判定走快照）。
func TestSession_WithPreloadedMeta免读盘(t *testing.T) {
	setupRoot(t)
	// 目录在但 metadata.json 缺失（RawMetadata 失败 → 空表）
	makeSession(t, "opt_b", nil)
	service := NewService(&stubRuntime{}, "owner-opt2")
	defer service.Close()

	// 快照声明 cron_id → archive 应被 FORBIDDEN 拦下（cron 会话不可单独归档）
	_, err := service.Session(context.Background(), "opt_b", "archive", "ch-1", "",
		WithPreloadedMeta(map[string]any{"session_id": "opt_b", "cron_id": "z9"}))
	if lcErr, ok := err.(*lifecycle.LifecycleError); !ok || lcErr.Code != "FORBIDDEN" {
		t.Errorf("快照声明 cron_id 应触发 FORBIDDEN，实际 %v", err)
	}
}
