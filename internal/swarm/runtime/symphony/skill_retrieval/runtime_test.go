package skillretrieval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/discovery"
)

// TestStartBuildEmptyInventory 空清单拒绝
func TestStartBuildEmptyInventory(t *testing.T) {
	rt, err := NewSkillTaxonomyRuntime(func() []discovery.SkillRecord { return nil },
		t.TempDir(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	result := rt.StartBuild(false)
	if result["success"] != false {
		t.Fatal("空清单应失败")
	}
	errPayload := result["error"].(map[string]any)
	if errPayload["code"] != "empty_inventory" {
		t.Fatalf("错误码漂移: %v", errPayload)
	}
}

// TestStartBuildWithRecords 记录投影与状态机
func TestStartBuildWithRecords(t *testing.T) {
	skillsDir := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(skillsDir, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: " + name + "\ndescription: Skill " + name + "\n---\nbody"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	provider := func() []discovery.SkillRecord {
		inventory, scanErr := discovery.ScanSkillDirectories([]string{skillsDir}, nil, nil)
		if scanErr != nil {
			return nil
		}
		return inventory.Items
	}
	root := t.TempDir()
	rt, err := NewSkillTaxonomyRuntime(provider, root, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	result := rt.StartBuild(false)
	// 无 LLM → 回退树构建（strict_failure=false 默认）
	if result["success"] != true {
		t.Fatalf("回退构建应成功: %v", result)
	}
	// 异步构建完成等待（TempDir 清理竞争防护）
	for i := 0; i < 500; i++ {
		st := rt.Status("")
		if st["status"] != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 状态查询
	status := rt.Status("")
	if status["status"] == "" {
		t.Fatal("状态空")
	}
	// 记录投影：metadata source/version/author
	records := rt.indexedRecords()
	if len(records) == 0 || records[0].Metadata["source"] == nil {
		t.Fatalf("投影漂移: %+v", records)
	}
}

// TestBuildConfigFields 字段白名单装配
func TestBuildConfigFields(t *testing.T) {
	rt, _ := NewSkillTaxonomyRuntime(nil, t.TempDir(), map[string]any{
		"symphony": map[string]any{"skill_retrieval": map[string]any{
			"build": map[string]any{"max_depth": 3, "unknown_field": "x"},
		}},
	})
	cfg := rt.buildConfig()
	if cfg.MaxDepth != 3 {
		t.Fatalf("深度漂移: %d", cfg.MaxDepth)
	}
	if cfg.PreservePreviousIndexOnFailure != true {
		t.Fatal("失败保护恒真")
	}
	// 未知字段白名单剔除（不 panic 即可）
}

// TestLLMConfigFromRaw raw 四键
func TestLLMConfigFromRaw(t *testing.T) {
	rt, _ := NewSkillTaxonomyRuntime(nil, t.TempDir(), map[string]any{
		"symphony": map[string]any{"skill_retrieval": map[string]any{
			"llm": map[string]any{"model": "m1", "api_key": "k1", "base_url": "u1", "seed": 7},
		}},
	})
	cfg := rt.llmConfig()
	if cfg.Model != "m1" || cfg.APIKey != "k1" || cfg.BaseURL != "u1" {
		t.Fatalf("raw 漂移: %+v", cfg)
	}
	if cfg.Seed == nil || *cfg.Seed != 7 {
		t.Fatal("seed 漂移")
	}
	// 缺失 → 缺省模型回退（无配置 → 空三元组）
	rt2, _ := NewSkillTaxonomyRuntime(nil, t.TempDir(), map[string]any{})
	cfg2 := rt2.llmConfig()
	if cfg2.Model != "" {
		t.Fatalf("无配置应空回退: %s", cfg2.Model)
	}
}

// TestStatusMessageFromToolkit 状态消息透传（字符串形态核对）
func TestStatusMessageFromToolkit(t *testing.T) {
	rt, _ := NewSkillTaxonomyRuntime(func() []discovery.SkillRecord { return nil },
		t.TempDir(), nil)
	status := rt.Status("")
	if !strings.Contains(strings.ToLower(status["index_dir"].(string)), "index") {
		t.Fatalf("index_dir 漂移: %v", status["index_dir"])
	}
}
