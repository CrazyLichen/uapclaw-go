package common

import (
	"path/filepath"
	"testing"
)

func TestSymphonyConfigFromDict_默认(t *testing.T) {
	config := SymphonyConfigFromDict(map[string]any{})
	if config.Enabled {
		t.Fatal("默认 disabled")
	}
	if config.Build.BatchSize != 12 || config.Build.RequireConsensus {
		t.Fatalf("build 默认: %+v", config.Build)
	}
	if config.Orchestration.Mode != "fast" || config.Orchestration.TopK != 3 {
		t.Fatalf("orchestration 默认: %+v", config.Orchestration)
	}
	if config.Evolution.Flow.MinSuccesses != 3 || config.Evolution.Flow.MinPackSuccessRate != 0.8 {
		t.Fatalf("flow 默认: %+v", config.Evolution.Flow)
	}
	// 路径回落 workspace
	if config.Paths.SkillsRoot == "" || !filepath.IsAbs(config.Paths.SkillsRoot) {
		t.Fatalf("skills_root = %q", config.Paths.SkillsRoot)
	}
	if filepath.Base(filepath.Dir(config.Paths.GraphDir)) != "symphony" {
		t.Fatalf("graph_dir = %q", config.Paths.GraphDir)
	}
}

func TestSymphonyConfigFromDict_覆盖与钳制(t *testing.T) {
	config := SymphonyConfigFromDict(map[string]any{
		"enabled":       true,
		"paths":         map[string]any{"skills_root": "/tmp/skills"},
		"build":         map[string]any{"workers": 0, "batch_size": 24, "min_edge_confidence": 1.7, "require_consensus": "yes"},
		"evolution":     map[string]any{"flow": map[string]any{"enabled": true, "min_successes": 2, "min_pack_success_rate": -0.5}},
		"orchestration": map[string]any{"mode": "beam", "top_k": 7, "max_depth": 2, "min_edge_confidence": "0.9"},
	})
	if !config.Enabled || !config.Build.RequireConsensus {
		t.Fatalf("开关: %+v", config)
	}
	if config.Build.Workers != 1 {
		t.Fatalf("workers 钳 1: %d", config.Build.Workers)
	}
	if config.Build.BatchSize != 24 || config.Build.MinEdgeConfidence != 1 {
		t.Fatalf("build: %+v", config.Build)
	}
	if !config.Evolution.Flow.Enabled || config.Evolution.Flow.MinSuccesses != 2 || config.Evolution.Flow.MinPackSuccessRate != 0 {
		t.Fatalf("flow: %+v", config.Evolution.Flow)
	}
	if config.Orchestration.Mode != "beam" || config.Orchestration.TopK != 7 || config.Orchestration.MaxDepth != 2 || config.Orchestration.MinEdgeConfidence != 0.9 {
		t.Fatalf("orchestration: %+v", config.Orchestration)
	}
	if config.Paths.SkillsRoot != "/tmp/skills" && filepath.Base(config.Paths.SkillsRoot) != "skills" {
		t.Fatalf("skills_root = %q", config.Paths.SkillsRoot)
	}
}

func TestOrchestrationMode_非法panic(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("非法 mode 应 panic（Python raise ValueError）")
		}
	}()
	OrchestrationMode("invalid", "fast")
}

func TestEvolutionFlowEnabled_兼容旧形态(t *testing.T) {
	// 新形态：flow.enabled
	if !EvolutionFlowEnabled(map[string]any{"evolution": map[string]any{"flow": map[string]any{"enabled": true}}}) {
		t.Fatal("flow.enabled 命中")
	}
	// 旧形态：仅 evolution.enabled
	if !EvolutionFlowEnabled(map[string]any{"evolution": map[string]any{"enabled": true}}) {
		t.Fatal("旧形态命中")
	}
	// 结构体形态
	if !EvolutionFlowEnabled(&SymphonyConfig{Evolution: SymphonyEvolutionConfig{Flow: SymphonyFlowDistillConfig{Enabled: true}}}) {
		t.Fatal("结构体命中")
	}
	// flow.enabled=false 显式关（不被旧形态 fallback 覆盖）
	if EvolutionFlowEnabled(map[string]any{"evolution": map[string]any{"flow": map[string]any{"enabled": false}, "enabled": true}}) {
		t.Fatal("显式 false 不应被 fallback 覆盖")
	}
}

func TestResolveConfigPath_expanduser(t *testing.T) {
	if got := ResolveConfigPath("~/skills-x", "/tmp/def"); !filepath.IsAbs(got) || filepath.Base(got) != "skills-x" {
		t.Fatalf("expanduser 应展开为绝对路径: %q", got)
	}
	if got := ResolveConfigPath(nil, filepath.Join(t.TempDir(), "def")); filepath.Base(got) != "def" {
		t.Fatalf("默认 = %q", got)
	}
}

func TestOptionalBodyLimit(t *testing.T) {
	if OptionalBodyLimit(nil, nil) != nil {
		t.Fatal("nil → default")
	}
	if OptionalBodyLimit(0, nil) != nil {
		t.Fatal("≤0 → nil")
	}
	if v := OptionalBodyLimit(100, nil); v == nil || *v != 100 {
		t.Fatalf("正数 = %v", v)
	}
	if v := OptionalNonNegativeInt("5", nil); v == nil || *v != 5 {
		t.Fatalf("optional int = %v", v)
	}
	if v := OptionalNonNegativeInt(-3, nil); v == nil || *v != 0 {
		t.Fatalf("负数钳 0 = %v", v)
	}
}
