package equipment

// plugin_resolve.go 插件包目录解析与安装状态查询（RSI 显式 package_id 选择消费）。
// 对应 Python：jiuwenswarm/server/runtime/extension_package_manager.py
//   - read_plugin_marketplace_entries (:1191-1194)
//   - is_plugin_allowed (:4707-4712)
//   - resolve_plugin_dir (:1611-1618)

// ──────────────────────────── 导出函数 ────────────────────────────

// ReadPluginMarketplaceEntries 读插件安装状态表。
// Python: read_plugin_marketplace_entries。
func ReadPluginMarketplaceEntries() []map[string]any {
	return readMarketplaceEntries(equipmentMarketplacePath(pluginPackagesKind, ""))
}

// IsPluginAllowed 插件是否已安装（legacy enabled 字段忽略）。
// Python: is_plugin_allowed (:4707-4712)。
func IsPluginAllowed(packageID string) bool {
	for _, entry := range ReadPluginMarketplaceEntries() {
		if id, _ := entry["id"].(string); id == packageID {
			installed, _ := entry["installed"].(bool)
			return installed
		}
	}
	return false
}

// ResolvePluginDir 解析已安装插件包目录（local/built_in 双目录）。
// Python: resolve_plugin_dir (:1611-1618)。
func ResolvePluginDir(name string) (string, error) {
	return resolvePackageDir(name, equipmentKindRoot(pluginPackagesKind, ""), "plugin", "plugin")
}
