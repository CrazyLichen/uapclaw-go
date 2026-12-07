package state

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadWorkflowConfig 正常加载（spec 31.3 §5 配置结构）
func TestLoadWorkflowConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, workflowConfigFileName), []byte(
		"guidance_rounds_limit: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadWorkflowConfig(dir)
	if cfg.GuidanceRoundsLimit != 3 {
		t.Fatalf("标量错: %+v", cfg)
	}
}

// TestLoadWorkflowConfig_MissingFile 缺文件全默认值不阻塞启动（spec §5 拍板）
func TestLoadWorkflowConfig_MissingFile(t *testing.T) {
	cfg := LoadWorkflowConfig(t.TempDir())
	if cfg.GuidanceRoundsLimit != 2 {
		t.Fatalf("默认值错: %+v", cfg)
	}
}

// TestLoadWorkflowConfig_BrokenYAML 解析失败回落默认值 + Warn
func TestLoadWorkflowConfig_BrokenYAML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, workflowConfigFileName), []byte("guidance_rounds_limit: [!!!bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadWorkflowConfig(dir)
	if cfg.GuidanceRoundsLimit != 2 {
		t.Fatalf("坏 YAML 应回落默认: %+v", cfg)
	}
}

// TestLoadWorkflowConfig_EmptyDir 空目录参数 → 纯默认
func TestLoadWorkflowConfig_EmptyDir(t *testing.T) {
	cfg := LoadWorkflowConfig("")
	if cfg.GuidanceRoundsLimit != 2 {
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
