package symphony

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// buildChainFixture httptest fake 端点 + 两技能目录 + 注入配置（批二集成先例同款）。
func buildChainFixture(t *testing.T) (*SwarmSymphonyService, string, string, *LLMConfig) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 首调（probe）：任意文本即通过；matcher 阶段响应 forward 匹配
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"matches\":[{\"id\":\"beta\",\"direction\":\"forward\",\"confidence\":0.9,\"reason\":\"r\"}]}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	skillsRoot := filepath.Join(root, "skills")
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(skillsRoot, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: D\n---\nbody"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	graphDir := filepath.Join(root, "graph")
	raw := map[string]any{
		"paths":         map[string]any{"skills_root": skillsRoot, "graph_dir": graphDir},
		"orchestration": map[string]any{"mode": "fast", "top_k": 3, "max_depth": 4, "min_edge_confidence": 0.5},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default":          true,
			"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": server.URL},
			"model_config_obj":    map[string]any{"model_name": "fake-model"},
		}}},
	}
	var prev func() (map[string]any, error)
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return raw, nil })
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(prev) })
	config := swarmcommon.SymphonyConfigFromDict(raw)
	svc := NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	llmConfig := &LLMConfig{
		Model:             "fake-model",
		ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": server.URL},
		ModelConfigObj:    map[string]any{"model_name": "fake-model"},
	}
	return svc, skillsRoot, graphDir, llmConfig
}

func TestBuildGraph全链_真链(t *testing.T) {
	svc, _, graphDir, _ := buildChainFixture(t)
	payload := svc.RefreshGraph(context.Background(), true, nil, nil)
	if payload["success"] != true {
		t.Fatalf("构建失败: %v", payload)
	}
	// 副产物：graph.json/current.json/llm_token_usage.json 落盘
	if _, err := os.Stat(filepath.Join(graphDir, "current.json")); err != nil {
		t.Fatal("current.json 应存在")
	}
}

func TestRefreshGraph双启_运行中载荷(t *testing.T) {
	svc, _, graphDir, _ := buildChainFixture(t)
	first := svc.StartRefreshGraph(context.Background(), true)
	if first["build_status"] != "running" {
		t.Fatalf("first = %v", first)
	}
	svc.CancelBuild(context.Background())
	// 等待后台构建落盘终态并释放 activeBuildID，避免 TempDir 清理与后台写日志竞态。
	// 并行跑全部包时机器可能高负载，期限放宽到 30s，失败输出当前状态便于定位。
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		svc.buildGuard.Lock()
		active := svc.activeBuildID
		svc.buildGuard.Unlock()
		status, _ := BuildProgress(ReadBuildLog(graphDir, 80))["status"].(string)
		terminal := status == "success" || status == "error" || status == "cancelled"
		if active == "" && terminal {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("后台构建未在期限内完成，无法安全清理 TempDir（activeBuildID=%q status=%q）",
		svc.activeBuildID, BuildProgress(ReadBuildLog(graphDir, 80))["status"])
}

func TestPlan全链_委派(t *testing.T) {
	svc, _, _, _ := buildChainFixture(t)
	payload := svc.Plan(context.Background(), "produce a report", "fast", nil, nil, nil)
	// 未构建 → needs_build → refresh 全链 → plan（响应循环末位 = ready 计划）
	if payload["success"] != true {
		t.Fatalf("plan = %v", payload)
	}
	plannedGraph := payload["planned_graph"].(map[string]any)
	if plannedGraph["graph"].(map[string]any)["type"] != "planned_graph" {
		t.Fatalf("planned_graph = %v", plannedGraph)
	}
	if _, has := payload["graph_build"]; !has {
		t.Fatal("应带 graph_build")
	}
}

func TestRuntimeFor_缓存与重建(t *testing.T) {
	svc, _, _, _ := buildChainFixture(t)
	r1, err := svc.runtimeFor(swarmcommon.DefaultSymphonyConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := svc.runtimeFor(swarmcommon.DefaultSymphonyConfig(), nil)
	if err != nil || r1 != r2 {
		t.Fatalf("同键应复用: %v", err)
	}
	// transient llm_config → 独立 runtime
	cfg := &LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"}, ModelConfigObj: map[string]any{"model_name": "m"}}
	r3, err := svc.runtimeFor(swarmcommon.DefaultSymphonyConfig(), cfg)
	if err != nil || r3 == r1 {
		t.Fatal("transient 应新建")
	}
}
