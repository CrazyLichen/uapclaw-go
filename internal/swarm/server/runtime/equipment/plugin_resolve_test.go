package equipment

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPluginResolve_安装状态与目录解析 对齐 Python is_plugin_allowed /
// resolve_plugin_dir。
func TestPluginResolve_安装状态与目录解析(t *testing.T) {
	newPackageDirsEnv(t)
	localRoot := equipmentLocalRoot(pluginPackagesKind, "")
	pluginDir := filepath.Join(localRoot, "my-plugin")
	writeManifestMap(t, pluginDir, map[string]any{"name": "my-plugin", "package_type": "plugin"})
	marketplace := equipmentMarketplacePath(pluginPackagesKind, "")
	if err := writeMarketplaceEntries(marketplace, []map[string]any{
		{"id": "my-plugin", "installed": true},
		{"id": "disabled-plugin", "installed": false},
	}); err != nil {
		t.Fatal(err)
	}

	if !IsPluginAllowed("my-plugin") {
		t.Fatal("已安装插件应被允许")
	}
	if IsPluginAllowed("disabled-plugin") || IsPluginAllowed("missing") {
		t.Fatal("未安装/未登记插件不应被允许")
	}
	got, err := ResolvePluginDir("my-plugin")
	if err != nil || got != pluginDir {
		t.Fatalf("插件目录解析失败: got=%q err=%v", got, err)
	}
	if _, err := ResolvePluginDir("missing"); err == nil {
		t.Fatal("未安装插件解析应失败")
	}
	// 清空 manifest 应报 manifest 缺失错误。
	if err := os.Remove(filepath.Join(pluginDir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePluginDir("my-plugin"); err == nil {
		t.Fatal("缺 manifest 应拒绝")
	}
}
