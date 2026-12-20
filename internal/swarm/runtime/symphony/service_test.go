package symphony

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// waitForBuildIdle 轮询至后台构建终态（防 TempDir 清理与 goroutine 写盘竞态）。
func waitForBuildIdle(svc *SwarmSymphonyService, graphDir string) {
	for i := 0; i < 200; i++ {
		payload := BuildLogPayload(graphDir, 5)
		if progress, isMap := payload["build_progress"].(map[string]any); isMap && progress["status"] == "running" {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return
	}
}

// service_test.go SwarmSymphonyService 主体测试（Task 8）。

func TestServiceGraphNeedsBuild(t *testing.T) {
	if !GraphNeedsBuild(map[string]any{"success": true, "exists": false, "stale": false}) {
		t.Fatal("不存在应需构建")
	}
	if !GraphNeedsBuild(map[string]any{"success": true, "exists": true, "stale": true}) {
		t.Fatal("stale 应需构建")
	}
	if GraphNeedsBuild(map[string]any{"success": true, "exists": true, "stale": false}) {
		t.Fatal("fresh 不需构建")
	}
	if !GraphNeedsBuild(map[string]any{"success": false}) {
		t.Fatal("失败状态需构建")
	}
}

func TestServicePlan_空Query与坏Mode(t *testing.T) {
	svc := NewSwarmSymphonyService()
	if payload := svc.Plan(context.Background(), "  ", "", nil, nil, nil); payload["success"] != false || payload["detail"] != "query is required" {
		t.Fatalf("空 query = %v", payload)
	}
	// 坏 mode：config 加载后 OrchestrationConfigFromSwarm 报错
	payload := svc.Plan(context.Background(), "q", "invalid-mode", nil, nil, nil)
	if payload["success"] != false || payload["detail"] == "" {
		t.Fatalf("坏 mode = %v", payload)
	}
}

func TestServicePlan_未构建触发Refresh链(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	// 空根：graph_status success（missing）→ needs_build → refresh（probe 无模型 → 失败）
	payload := svc.Plan(context.Background(), "q", "", nil, nil, nil)
	if payload["success"] != false {
		t.Fatalf("payload = %v", payload)
	}
	// 失败链带 graph_status/graph_build 诊断
	if payload["graph_status"] == nil {
		t.Fatal("应带 graph_status")
	}
}

func TestServiceGraph_空根形态(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	payload := svc.Graph(context.Background())
	if payload["success"] != false {
		t.Fatalf("空根 = %v", payload)
	}
	if payload["detail"] != "技能总谱不存在或不完整，请先构建总谱。" {
		t.Fatalf("detail = %v", payload["detail"])
	}
}

func TestServiceCancelBuild_空根Idle(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	payload := svc.CancelBuild(context.Background())
	if payload["success"] != false || payload["build_status"] != "idle" {
		t.Fatalf("payload = %v", payload)
	}
}

func TestServiceStartRefreshGraph_空根启动(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	// 全局 loader 注入临时配置（后台 goroutine 读 configProvider——跨测试污染防护）
	var prev func() (map[string]any, error)
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": map[string]any{"enabled": false}}, nil
	})
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(prev) })
	payload := svc.StartRefreshGraph(context.Background(), false)
	// 后台启动（build 会因无模型失败，但启动载荷应 running）
	if payload["success"] != true || payload["build_status"] != "running" {
		t.Fatalf("payload = %v", payload)
	}
	// 与后台 goroutine 清理存在时序竞态——取消仅保证不 panic（断言见 CancelBuild 独立用例）
	_ = svc.CancelBuild(context.Background())
	waitForBuildIdle(svc, payload["graph_dir"].(string))
}

func TestWebGraphPayload_禁用投影与ref改写(t *testing.T) {
	artifact := map[string]any{
		"config": map[string]any{"min_edge_confidence": 0.7},
		"capabilities": []any{
			map[string]any{"id": "a", "name": "Alpha", "capability_type": "skill"},
			map[string]any{"id": "b", "name": "Beta", "type": "tool"},
		},
		"nodes": []any{
			map[string]any{"id": "a", "label": "A"},
			map[string]any{"id": "c", "label": "C"},
		},
		"edges": []any{
			map[string]any{"source": "skill:a", "target": "skill:b", "confidence": 0.9},
			map[string]any{"source": "skill:b", "target": "skill:ghost", "confidence": 0.5},
		},
		"diagnostics": []any{map[string]any{"code": "x"}},
	}
	payload := WebGraphPayload(artifact, "/tmp/g", 0.6, []string{"alpha"}, "/tmp/skills")
	if payload["success"] != true {
		t.Fatal("success")
	}
	if payload["orchestration_min_edge_confidence"] != 0.6 {
		t.Fatalf("min_edge = %v", payload["orchestration_min_edge_confidence"])
	}
	skills := payload["skills"].([]map[string]any)
	// Alpha 按 name 归一命中禁用 → 剔除；b 保留
	if len(skills) != 1 || skills[0]["id"] != "b" {
		t.Fatalf("skills = %v", skills)
	}
	if skills[0]["type"] != "tool" {
		t.Fatalf("type 补齐 = %v", skills[0])
	}
	graph := payload["graph"].(map[string]any)
	nodes := graph["nodes"].([]map[string]any)
	// a 节点保留（disabled 按 capabilities 剔除节点）……Python 语义：node.id=a → capabilityID a ∈ disabled_ids → 剔除
	// c 保留（不在 refs → 原样）
	if len(nodes) != 1 || nodes[0]["id"] != "c" {
		t.Fatalf("nodes = %v", nodes)
	}
	edges := graph["edges"].([]map[string]any)
	// a∈disabled → 第一条边剔除；b→ghost：b 的 ref=capability:b、ghost 原样
	if len(edges) != 1 || edges[0]["source"] != "capability:b" {
		t.Fatalf("edges = %v", edges)
	}
	if graph["pack_nodes"].([]map[string]any) == nil || graph["pack_edges"].([]map[string]any) == nil {
		t.Fatal("pack 空数组承载")
	}
}

func TestGraphScopeID_品牌前缀(t *testing.T) {
	scope := GraphScopeID("/tmp/graph")
	if len(scope) != len("uapclawswarm-")+20 {
		t.Fatalf("scope = %q", scope)
	}
	if scope == GraphScopeID("/tmp/other") {
		t.Fatal("不同路径应不同 scope")
	}
}

func TestLLMConfigFromDefaultModel_无配置报错(t *testing.T) {
	if _, err := LLMConfigFromDefaultModel(); err == nil || !strings.Contains(err.Error(), "No JiuwenSwarm default model") {
		t.Fatalf("err = %v", err)
	}
}

// withTempConfig 测试配置注入（TempDir 路径——禁止向源码树写构建副产物）。
func withTempConfig(t *testing.T, svc *SwarmSymphonyService) {
	t.Helper()
	root := t.TempDir()
	config := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"paths": map[string]any{"skills_root": filepath.Join(root, "skills"), "graph_dir": filepath.Join(root, "graph")},
	})
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		return config, nil
	}
}
