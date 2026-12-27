package symphony

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// TestParseRecipeReference 一比一断言（对齐 experience.py:61-73 与其单测语义）。
func TestParseRecipeReference(t *testing.T) {
	cases := []struct {
		name       string
		recipeID   any
		rawVersion any
		wantID     string
		wantVer    int
		wantErr    string
	}{
		{"合法int版本", "recipe-a", 3, "recipe-a", 3, ""},
		{"合法字符串版本", "recipe-a", "2", "recipe-a", 2, ""},
		{"id空白strip", "  recipe-b  ", 1, "recipe-b", 1, ""},
		{"bool版本拒绝", "r", true, "", 0, "invalid_recipe_version"},
		{"float版本拒绝", "r", 1.5, "", 0, "invalid_recipe_version"},
		// Go JSON 数字统一 float64：整值 float64 承载 Python int 整数（D-16.11-1）
		{"float整值版本接受", "recipe-a", float64(2), "recipe-a", 2, ""},
		{"map版本拒绝", "r", map[string]any{}, "", 0, "invalid_recipe_version"},
		{"非数字串拒绝", "r", "abc", "", 0, "invalid_recipe_version"},
		{"version零拒绝", "r", 0, "", 0, "invalid_recipe"},
		{"负版本拒绝", "r", -1, "", 0, "invalid_recipe"},
		{"负版本字符串拒绝", "r", "-1", "", 0, "invalid_recipe"},
		{"空id拒绝", "", 1, "", 0, "invalid_recipe"},
		{"nil id拒绝", nil, 1, "", 0, "invalid_recipe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, version, err := ParseRecipeReference(tc.recipeID, tc.rawVersion)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if id != tc.wantID || version != tc.wantVer {
				t.Fatalf("got (%q,%d), want (%q,%d)", id, version, tc.wantID, tc.wantVer)
			}
		})
	}
}

// withSymphonyModelConfig 注入含默认模型的全局配置读取缝（RuntimeFor 需要）。
func withSymphonyModelConfig(t *testing.T) {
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

// TestBuildGraphEvolutionRail_构建成功 真实 SwarmSymphonyService + 隔离图目录。
func TestBuildGraphEvolutionRail_构建成功(t *testing.T) {
	withSymphonyModelConfig(t)
	root := t.TempDir()
	cfg := swarmcommon.DefaultSymphonyConfig()
	cfg.Enabled = true
	cfg.Paths.SkillsRoot = filepath.Join(root, "skills")
	cfg.Paths.GraphDir = filepath.Join(root, "graph")
	cfg.Evolution.Flow.Enabled = true

	svc := NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	t.Cleanup(func() { _ = svc.Close() })

	rail, err := BuildGraphEvolutionRail(context.Background(), GraphEvolutionRailParams{
		Service:     svc,
		GraphDir:    cfg.Paths.GraphDir,
		CaptureMode: "agent",
		ChannelID:   func() string { return "web" },
	})
	if err != nil {
		t.Fatalf("BuildGraphEvolutionRail 失败: %v", err)
	}
	if rail == nil {
		t.Fatal("rail 不应为 nil")
	}
}

// TestBuildGraphEvolutionRail_运行时失败传播 配置加载失败应返回 error。
func TestBuildGraphEvolutionRail_运行时失败传播(t *testing.T) {
	withSymphonyModelConfig(t)
	svc := NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		return nil, errors.New("boom")
	}
	t.Cleanup(func() { _ = svc.Close() })

	rail, err := BuildGraphEvolutionRail(context.Background(), GraphEvolutionRailParams{
		Service:     svc,
		GraphDir:    t.TempDir(),
		CaptureMode: "agent",
	})
	if err == nil || rail != nil {
		t.Fatalf("期望 error 且 rail nil，实际 rail=%v err=%v", rail, err)
	}
}
