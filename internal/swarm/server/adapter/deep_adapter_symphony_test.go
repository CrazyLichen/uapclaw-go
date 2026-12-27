package adapter

import (
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// TestCreateSymphonyTools_启用三工具且Stateless 验证 Python
// interface_deep.py:12471-12492 的 mark_stateless 语义与三工具卡。
func TestCreateSymphonyTools_启用三工具且Stateless(t *testing.T) {
	d := NewDeepAdapter()
	tools := d.createSymphonyTools(map[string]any{
		"symphony": map[string]any{"enabled": true},
	})
	if len(tools) != 3 {
		t.Fatalf("应返回三工具，实际 %d", len(tools))
	}
	want := map[string]bool{
		"symphony_read_graph": true, "symphony_refresh_graph": true, "symphony_compose_graph": true,
	}
	for _, tl := range tools {
		card := tl.Card()
		if card == nil {
			t.Fatal("工具卡不应为 nil")
		}
		if !want[card.Name] {
			t.Fatalf("未知工具名 %q", card.Name)
		}
		if !card.Stateless {
			t.Fatalf("工具 %q 应标记 Stateless（共享单例）", card.Name)
		}
		if card.ID != card.Name {
			t.Fatalf("工具 %q ID 应等于名称，实际 %q", card.Name, card.ID)
		}
	}
	if got := d.createSymphonyTools(map[string]any{"symphony": map[string]any{"enabled": false}}); len(got) != 0 {
		t.Fatalf("禁用时应为空，实际 %d", len(got))
	}
}

// TestSyncSymphonyToolsForRuntime_开关增删 验证 reload 同步注册与移除。
func TestSyncSymphonyToolsForRuntime_开关增删(t *testing.T) {
	d := NewDeepAdapter()
	rm := runner.GetResourceMgr()
	names := []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"}
	t.Cleanup(func() {
		if rm != nil {
			_, _ = rm.RemoveTool(names)
		}
	})
	if rm != nil {
		_, _ = rm.RemoveTool(names)
	}

	d.syncSymphonyToolsForRuntime(map[string]any{"symphony": map[string]any{"enabled": true}})
	if !d.symphonyToolsRegistered || len(d.symphonyTools) != 3 {
		t.Fatalf("启用后应注册三工具: registered=%v tools=%d", d.symphonyToolsRegistered, len(d.symphonyTools))
	}
	if rm != nil {
		for _, name := range names {
			got, err := rm.GetTool([]string{name})
			if err != nil || len(got) != 1 {
				t.Fatalf("ResourceMgr 应注册 %q: got=%d err=%v", name, len(got), err)
			}
		}
	}

	d.syncSymphonyToolsForRuntime(map[string]any{"symphony": map[string]any{"enabled": false}})
	if d.symphonyToolsRegistered || len(d.symphonyTools) != 0 {
		t.Fatalf("禁用后应移除: registered=%v tools=%d", d.symphonyToolsRegistered, len(d.symphonyTools))
	}
	// Symphony 工具卡声明 stateless（共享单例）：对齐 Python unregister_tool 语义，
	// 禁用组时只从 AbilityManager 摘卡，进程级 ResourceMgr 共享条目保留。
	if rm != nil {
		for _, name := range names {
			got, _ := rm.GetTool([]string{name})
			if len(got) != 1 {
				t.Fatalf("共享工具 %q 的 ResourceMgr 条目应保留，实际 %d", name, len(got))
			}
		}
	}
}

// TestGetToolCards_冷启动含Symphony 验证 getToolCards 冷启动步骤注册三工具。
func TestGetToolCards_冷启动含Symphony(t *testing.T) {
	d := NewDeepAdapter()
	d.setConfigSnapshots(map[string]any{}, map[string]any{
		"symphony": map[string]any{"enabled": true},
	})
	rm := runner.GetResourceMgr()
	names := []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"}
	t.Cleanup(func() {
		if rm != nil {
			_, _ = rm.RemoveTool(names)
		}
	})
	if rm != nil {
		_, _ = rm.RemoveTool(names)
	}
	cards := d.getToolCards("agent-symphony-test")
	seen := map[string]bool{}
	for _, card := range cards {
		if card != nil && card.Stateless && card.ID == card.Name {
			seen[card.Name] = true
		}
	}
	for _, name := range names {
		if !seen[name] {
			t.Fatalf("getToolCards 缺少 Stateless Symphony 工具 %q", name)
		}
	}
}

// TestBuildSymphonyGraphEvolutionRail_门控 验证 enabled + flow.enabled 双开关。
func TestBuildSymphonyGraphEvolutionRail_门控(t *testing.T) {
	d := NewDeepAdapter()
	d.setConfigSnapshots(map[string]any{}, map[string]any{
		"symphony": map[string]any{"enabled": false},
	})
	if rail := d.buildSymphonyGraphEvolutionRail(); rail != nil {
		t.Fatal("symphony 关闭时不应构造演进 rail")
	}
	d.setConfigSnapshots(map[string]any{}, map[string]any{
		"symphony": map[string]any{
			"enabled":   true,
			"evolution": map[string]any{"flow": map[string]any{"enabled": false}},
		},
	})
	if rail := d.buildSymphonyGraphEvolutionRail(); rail != nil {
		t.Fatal("flow 关闭时不应构造演进 rail")
	}
}

// TestBuildSymphonyOrchestrationRail_可构造 验证编排 rail 构造及配置回调。
func TestBuildSymphonyOrchestrationRail_可构造(t *testing.T) {
	d := NewDeepAdapter()
	cfg := map[string]any{"symphony": map[string]any{"enabled": true}}
	d.setConfigSnapshots(cfg, cfg)
	rail := d.buildSymphonyOrchestrationRail(cfg)
	if rail == nil {
		t.Fatal("编排 rail 不应为 nil")
	}
}

// withSymphonyTestModelConfig 注入含默认模型的全局配置读取缝（RuntimeFor 需要）。
func withSymphonyTestModelConfig(t *testing.T) {
	t.Helper()
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"models": map[string]any{"defaults": []any{
			map[string]any{
				"is_default": true,
				"model_client_config": map[string]any{
					"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://127.0.0.1:1",
				},
				"model_config_obj": map[string]any{"model_name": "fake-model"},
			},
		}}}, nil
	})
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })
}

// TestBuildAgentRails_挂载Symphony两rail 验证 skill rail 后顺序挂载。
func TestBuildAgentRails_挂载Symphony两rail(t *testing.T) {
	withSymphonyTestModelConfig(t)
	prev := swarmtools.GetSwarmSymphonyService()
	t.Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })

	root := t.TempDir()
	scfg := swarmcommon.DefaultSymphonyConfig()
	scfg.Enabled = true
	scfg.Paths.GraphDir = root + "/graph"
	scfg.Paths.SkillsRoot = root + "/skills"
	scfg.Evolution.Flow.Enabled = true
	svc := swarmsymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return scfg, nil }
	t.Cleanup(func() { _ = svc.Close() })
	swarmtools.SetSwarmSymphonyService(svc)

	d := NewDeepAdapter()
	cfgBase := map[string]any{
		"symphony": map[string]any{
			"enabled":   true,
			"paths":     map[string]any{"skills_root": scfg.Paths.SkillsRoot, "graph_dir": scfg.Paths.GraphDir},
			"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
		},
	}
	d.setConfigSnapshots(map[string]any{}, cfgBase)
	railsList := d.buildAgentRails(map[string]any{}, cfgBase, "agent.work.plan")
	if d.symphonyOrchestrationRail == nil {
		t.Fatal("buildAgentRails 应挂载 SymphonyOrchestrationRail")
	}
	if d.symphonyGraphEvolutionRail == nil {
		t.Fatal("buildAgentRails 应挂载 SymphonyGraphEvolutionRail")
	}
	found := map[string]bool{}
	for _, r := range railsList {
		switch r.(type) {
		case *symphonyrails.SymphonyOrchestrationRail:
			found["orch"] = true
		case *evolution.SymphonyGraphEvolutionRail:
			found["evo"] = true
		}
	}
	if !found["orch"] || !found["evo"] {
		t.Fatalf("railsList 缺少 Symphony rail: %v", found)
	}
}

// TestWithSymphonyRequestModel_注入extra并保留既有键 对齐 Python
// interface_deep.py:8808-8832 的 run.context.extra 置 ref 语义。
func TestWithSymphonyRequestModel_注入extra并保留既有键(t *testing.T) {
	d := NewDeepAdapter()
	inputs := map[string]any{
		"query": "hello",
		"run": map[string]any{
			"context": map[string]any{
				"extra": map[string]any{"existing": "keep"},
			},
		},
	}
	out := d.withSymphonyRequestModel(inputs, &corellm.Model{})
	run, ok := out["run"].(map[string]any)
	if !ok {
		t.Fatalf("run 应为 map: %v", out["run"])
	}
	if run["kind"] != "normal" {
		t.Fatalf("缺省 kind 应为 normal，实际 %v", run["kind"])
	}
	ctxMap, _ := run["context"].(map[string]any)
	extra, _ := ctxMap["extra"].(map[string]any)
	if extra["existing"] != "keep" {
		t.Fatalf("既有 extra 键被丢失: %v", extra)
	}
	ref, _ := extra[swarmtools.SymphonyRequestLLMRefExtraKey].(string)
	if ref == "" {
		t.Fatalf("应写入非密模型引用，extra=%v", extra)
	}
	// 不原地修改原输入
	origRun := inputs["run"].(map[string]any)
	origCtx := origRun["context"].(map[string]any)
	origExtra := origCtx["extra"].(map[string]any)
	if _, exists := origExtra[swarmtools.SymphonyRequestLLMRefExtraKey]; exists {
		t.Fatal("不应原地修改调用方 inputs")
	}
}
