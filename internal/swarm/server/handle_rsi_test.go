package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rsi"
)

// TestRsiHarnessRefsProvider_内置基线兜底 无 active/已装 Harness 时回退到
// 内置 native Agent 基线（对齐 Python _rsi_harness_refs_provider 尾部）。
func TestRsiHarnessRefsProvider_内置基线兜底(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RSI_HARNESS_ROOT", "")
	path, err := rsiHarnessRefsProvider(map[string]any{})
	if err != nil {
		t.Fatalf("refs provider 失败: %v", err)
	}
	if path == "" {
		t.Fatal("应回退到内置基线，不应为空")
	}
	if !strings.HasPrefix(path, filepath.Join(home, ".uapclawswarm", "rsi", "harness")) {
		t.Fatalf("基线路径落点漂移: %s", path)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("基线文件不存在: %v", statErr)
	}
}

// TestRsiHarnessRefsProvider_显式插件未安装 返回 INVALID_HARNESS（非静默回退）。
func TestRsiHarnessRefsProvider_显式插件未安装(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, err := rsiHarnessRefsProvider(map[string]any{"package_id": "plugin-not-installed"})
	if err == nil {
		t.Fatal("未安装插件应拒绝")
	}
	rsiErr, ok := err.(*rsi.RsiError)
	if !ok || rsiErr.Code != "INVALID_HARNESS" ||
		!strings.Contains(rsiErr.Message, "Plugin is not installed") {
		t.Fatalf("错误语义漂移: %v", err)
	}
}
