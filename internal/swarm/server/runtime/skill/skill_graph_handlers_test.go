package skill

import (
	"context"
	"testing"
	"time"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

func newGraphTestSkillManager(t *testing.T, enabled, flowEnabled bool) (*SkillManager, *swruntimesymphony.SwarmSymphonyService) {
	t.Helper()
	root := t.TempDir()
	raw := map[string]any{
		"enabled": enabled,
		"paths": map[string]any{
			"skills_root": root + "/skills",
			"graph_dir":   root + "/graph",
		},
	}
	if flowEnabled {
		raw["evolution"] = map[string]any{"flow": map[string]any{"enabled": true}}
	}
	cfg := swarmcommon.SymphonyConfigFromDict(raw)
	svc := swruntimesymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	sm := NewSkillManager(root)
	sm.SetSymphonyService(svc)
	return sm, svc
}

func TestSymphonyGraphHandlers_委派服务(t *testing.T) {
	ctx := context.Background()
	sm, svc := newGraphTestSkillManager(t, true, false)
	t.Cleanup(func() { _ = svc.Close() })

	status, err := sm.HandleSkillsGraphStatus(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("graph status 失败: %v", err)
	}
	if _, ok := status["build_progress"]; !ok {
		t.Errorf("status 应含 build_progress: %v", status)
	}

	graph, err := sm.HandleSkillsGraphGet(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("graph get 失败: %v", err)
	}
	if graph["success"] != false {
		t.Errorf("空图谱 get 应 success=false: %v", graph)
	}

	cancel, err := sm.HandleSkillsGraphCancel(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("graph cancel 失败: %v", err)
	}
	if cancel["build_status"] != "idle" {
		t.Errorf("空构建 cancel 后 build_status=%v，want idle", cancel["build_status"])
	}

	list, err := sm.HandleSkillsExperienceList(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("experience list 失败: %v", err)
	}
	if list["success"] != true || list["enabled"] != false {
		t.Errorf("flow 关闭时 list=%v", list)
	}

	bad, err := sm.HandleSkillsExperienceRequest(ctx, map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1, "unexpected": true,
	})
	if err != nil {
		t.Fatalf("experience request bad params 失败: %v", err)
	}
	if bad["reason"] != "invalid_parameters" {
		t.Errorf("未知参数应 reason=invalid_parameters: %v", bad)
	}

	req, err := sm.HandleSkillsExperienceRequest(ctx, map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1,
	})
	if err != nil {
		t.Fatalf("experience request 失败: %v", err)
	}
	if req["reason"] != "flow_disabled" {
		t.Errorf("flow 关闭时 request=%v", req)
	}
}

func TestSymphonyGraphHandlers_未注入服务(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	result, err := sm.HandleSkillsGraphStatus(context.Background(), nil)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if result["success"] != false {
		t.Errorf("未注入服务应 success=false: %v", result)
	}
}

func TestHandleSkillsGraphBuild_委派后台构建(t *testing.T) {
	ctx := context.Background()
	sm, svc := newGraphTestSkillManager(t, true, false)
	result, err := sm.HandleSkillsGraphBuild(ctx, map[string]any{"force": "yes"})
	if err != nil {
		t.Fatalf("graph build 失败: %v", err)
	}
	if result["success"] != true || result["background"] != true {
		t.Errorf("build 应答=%v", result)
	}
	// 等待后台构建落盘终态后再清理 TempDir（避免目录删除与构建写日志竞态）。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, statusErr := svc.GraphStatus(ctx)
		if statusErr == nil {
			if progress, ok := status["build_progress"].(map[string]any); ok {
				if state, _ := progress["status"].(string); state != "running" && state != "idle" {
					break
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = svc.CancelBuild(ctx)
	_ = svc.Close()
}
