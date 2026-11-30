package diagnosis

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadWorkflowConfig 正常加载（spec 31.3 §5 配置结构）
func TestLoadWorkflowConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, workflowConfigFileName), []byte(
		"guidance_rounds_limit: 3\nfunnel:\n  match_threshold: 0.85\n  match_margin: 0.08\ncomponents:\n  - name: 推送服务\n    aliases: [\"push\"]\n    description: 推送下发\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadWorkflowConfig(dir)
	if cfg.GuidanceRoundsLimit != 3 || cfg.Funnel.MatchThreshold != 0.85 || cfg.Funnel.MatchMargin != 0.08 {
		t.Fatalf("标量错: %+v", cfg)
	}
	if len(cfg.Components) != 1 || cfg.Components[0].Name != "推送服务" || len(cfg.Components[0].Aliases) != 1 || cfg.Components[0].Description != "推送下发" {
		t.Fatalf("清单错: %+v", cfg.Components)
	}
}

// TestLoadWorkflowConfig_MissingFile 缺文件全默认值不阻塞启动（spec §5 拍板）
func TestLoadWorkflowConfig_MissingFile(t *testing.T) {
	cfg := LoadWorkflowConfig(t.TempDir())
	if cfg.GuidanceRoundsLimit != 2 || cfg.Funnel.MatchThreshold != 0.80 || cfg.Funnel.MatchMargin != 0.10 || len(cfg.Components) != 0 {
		t.Fatalf("默认值错: %+v", cfg)
	}
}

// TestLoadWorkflowConfig_BrokenYAML 解析失败回落默认值 + Warn
func TestLoadWorkflowConfig_BrokenYAML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, workflowConfigFileName), []byte("components: [!!!bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadWorkflowConfig(dir)
	if cfg.GuidanceRoundsLimit != 2 || cfg.Funnel.MatchThreshold != 0.80 {
		t.Fatalf("坏 YAML 应回落默认: %+v", cfg)
	}
}

// TestLoadWorkflowConfig_EmptyDir 空目录参数 → 纯默认
func TestLoadWorkflowConfig_EmptyDir(t *testing.T) {
	cfg := LoadWorkflowConfig("")
	if cfg.GuidanceRoundsLimit != 2 || len(cfg.Components) != 0 {
		t.Fatalf("空目录默认错: %+v", cfg)
	}
}

// TestConfigDir 环境变量优先，缺省回落 ~/.uapclaw（permissions 域惯例）
func TestConfigDir(t *testing.T) {
	t.Setenv("UAPCLAW_CONFIG_DIR", "/tmp/custom-cfg")
	if got := ConfigDir(); got != "/tmp/custom-cfg" {
		t.Fatalf("env 优先: %q", got)
	}
	t.Setenv("UAPCLAW_CONFIG_DIR", "")
	if got := ConfigDir(); filepath.Base(got) != ".uapclaw" {
		t.Fatalf("缺省应回落 .uapclaw: %q", got)
	}
}
