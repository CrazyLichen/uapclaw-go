package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	upath "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// isolateWorkspace 每测试隔离工作区：ResetCache + UAPCLAW_HOME
// （WorkspaceDir 有 sync.Once 缓存，不重置会跨测试污染）。
func isolateWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("UAPCLAW_HOME", dir)
	upath.ResetCache()
	t.Cleanup(upath.ResetCache)
	return dir
}

func setState(t *testing.T, payload map[string]any) string {
	t.Helper()
	dir := isolateWorkspace(t)
	_ = dir
	// workspace.WorkspaceDir 依赖 UAPCLAW_HOME 派生
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	root := filepath.Join(os.TempDir())
	_ = root
	p := StatePath()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, data, 0o644))
	return p
}

func sampleState() map[string]any {
	return map[string]any{
		"version": 1,
		"mcp": map[string]any{
			"mcp-a": map[string]any{"state": "connected", "transport": "stdio"},
			"mcp-b": map[string]any{"state": "connecting"},
			"mcp-c": map[string]any{"state": "registered"},
			"mcp-d": map[string]any{"state": "disconnected"},
		},
		"mounts": map[string]any{},
	}
}

// TestLoadState_默认键与缺失文件
func TestLoadState_默认键与缺失文件(t *testing.T) {
	isolateWorkspace(t)
	state := ReadMcpState()
	assert.Equal(t, 1, state["version"])
	assert.NotNil(t, state["mcp"])
	assert.NotNil(t, state["mounts"])
}

// TestLoadState_BOM容忍与损坏回落
func TestLoadState_BOM容忍与损坏回落(t *testing.T) {
	isolateWorkspace(t)
	p := StatePath()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	// BOM 前缀（PowerShell Set-Content 旧工具形态）
	require.NoError(t, os.WriteFile(p, append([]byte("\xef\xbb\xbf"), []byte(`{"version":1,"mcp":{"x":{"state":"connected"}},"mounts":{}}`)...), 0o644))
	rec := GetMcpRecord("x")
	require.NotNil(t, rec)
	assert.Equal(t, "connected", rec["state"])
	// 损坏 JSON → 空态
	require.NoError(t, os.WriteFile(p, []byte("not json"), 0o644))
	state := ReadMcpState()
	assert.Equal(t, 1, state["version"])
	assert.NotNil(t, state["mcp"])
}

// TestListConnectedMcps_四态过滤
func TestListConnectedMcps_四态过滤(t *testing.T) {
	setState(t, sampleState())
	connected := ListConnectedMcps()
	// connected + connecting，且 name 键回填、按名排序
	names := make([]string, 0, len(connected))
	for _, rec := range connected {
		names = append(names, rec["name"].(string))
	}
	assert.Equal(t, []string{"mcp-a", "mcp-b"}, names)
	assert.Len(t, ListTrulyConnectedMcps(), 1)
	assert.Len(t, ListConnectingMcps(), 1)
	assert.Len(t, ListRegisteredMcps(), 2) // registered + connected
}

// TestListTuiEnabledMcps_enabled开关
func TestListTuiEnabledMcps_enabled开关(t *testing.T) {
	setState(t, map[string]any{"version": 1, "mcp": map[string]any{
		"tui-on":  map[string]any{"state": "connected", "enabled": true},
		"tui-off": map[string]any{"state": "connected", "enabled": false},
	}, "mounts": map[string]any{}})
	enabled := ListTuiEnabledMcps()
	require.Len(t, enabled, 1)
	assert.Equal(t, "tui-on", enabled[0]["name"])
}

// TestConnectedMcpSkillDirs_磁盘存在才返回
func TestConnectedMcpSkillDirs_磁盘存在才返回(t *testing.T) {
	isolateWorkspace(t)
	setState(t, sampleState())
	// 只给 mcp-a 建捆绑目录
	require.NoError(t, os.MkdirAll(filepath.Join(McpRoot(), "skills", "mcp-a"), 0o755))
	dirs := ConnectedMcpSkillDirs()
	require.Len(t, dirs, 1)
	assert.Equal(t, "mcp-a", dirs[0]["name"])
	assert.Equal(t, filepath.Join(McpRoot(), "skills", "mcp-a"), dirs[0]["dir"])
	// 断连（删记录）→ 技能目录不再返回
	state := map[string]any{"version": 1, "mcp": map[string]any{
		"mcp-b": map[string]any{"state": "connecting"},
	}, "mounts": map[string]any{}}
	p := StatePath()
	data, _ := json.Marshal(state)
	require.NoError(t, os.WriteFile(p, data, 0o644))
	assert.Empty(t, ConnectedMcpSkillDirs())
}

// TestSaveState_原子写与读回
func TestSaveState_原子写与读回(t *testing.T) {
	isolateWorkspace(t)
	SaveState(map[string]any{"version": 1, "mcp": map[string]any{
		"w1": map[string]any{"state": "connected"},
	}, "mounts": map[string]any{}})
	rec := GetMcpRecord("w1")
	require.NotNil(t, rec)
	assert.Equal(t, "connected", rec["state"])
	// 无 .tmp 残留
	_, err := os.Stat(StatePath() + ".tmp")
	assert.True(t, os.IsNotExist(err))
}

// ───────────────────────── 写侧（upsert/remove/set_state/record_to_mcp_entry/set_enabled） ─────────────────────────

func TestUpsertMcpRecord_首插默认enabledFalse(t *testing.T) {
	isolateWorkspace(t)
	rec, err := UpsertMcpRecord("my-mcp", map[string]any{
		"transport": "stdio", "command": "/bin/true",
	}, UpsertOptions{State: "registered"})
	require.NoError(t, err)
	require.Equal(t, false, rec["enabled"])
	require.Equal(t, "registered", rec["state"])
	require.Equal(t, "registered", GetMcpRecord("my-mcp")["state"])
}

func TestUpsertMcpRecord_更新保留enabled除非显式传入(t *testing.T) {
	isolateWorkspace(t)
	_, err := UpsertMcpRecord("m", map[string]any{"transport": "stdio", "command": "x"}, UpsertOptions{})
	require.NoError(t, err)
	_, err = UpsertMcpRecord("m", map[string]any{"command": "y"}, UpsertOptions{State: "connected"})
	require.NoError(t, err)
	require.Equal(t, false, GetMcpRecord("m")["enabled"]) // 保留
	_, err = UpsertMcpRecord("m", map[string]any{}, UpsertOptions{State: "connected", Enabled: ptrBool(true)})
	require.NoError(t, err)
	require.Equal(t, true, GetMcpRecord("m")["enabled"])
}

func TestUpsertMcpRecord_空名报错(t *testing.T) {
	isolateWorkspace(t)
	_, err := UpsertMcpRecord("  ", map[string]any{}, UpsertOptions{})
	require.Error(t, err)
}

func TestRemoveMcpRecord_返回被删记录(t *testing.T) {
	isolateWorkspace(t)
	setState(t, sampleState())
	removed := RemoveMcpRecord("mcp-a")
	require.NotNil(t, removed)
	require.Nil(t, GetMcpRecord("mcp-a"))
	require.Nil(t, RemoveMcpRecord("absent"))
	require.Nil(t, RemoveMcpRecord(""))
}

func TestSetMcpState_翻转与缺失报错(t *testing.T) {
	isolateWorkspace(t)
	setState(t, sampleState())
	require.NoError(t, SetMcpState("mcp-c", "connected"))
	require.Equal(t, "connected", GetMcpRecord("mcp-c")["state"])
	require.Error(t, SetMcpState("absent", "connected"))
	require.Error(t, SetMcpState("", "connected"))
}

func TestSetMcpEnabled_翻转保持连接态(t *testing.T) {
	isolateWorkspace(t)
	setState(t, sampleState())
	require.NoError(t, SetMcpEnabled("mcp-a", true))
	require.Equal(t, true, GetMcpRecord("mcp-a")["enabled"])
	require.Equal(t, "connected", GetMcpRecord("mcp-a")["state"])
	require.Error(t, SetMcpEnabled("absent", true))
}

func TestRecordToMcpEntry_无host返回nil_有host携带字段(t *testing.T) {
	require.Nil(t, RecordToMcpEntry("s", map[string]any{"skills": []any{"a"}}))
	entry := RecordToMcpEntry("s", map[string]any{
		"transport": "streamable-http", "url": "http://x", "headers": map[string]any{"A": "b"},
		"timeout_s": 600, "server_id_scope": "mcp:s", "enabled": true, "command": nil,
	})
	require.NotNil(t, entry)
	require.Equal(t, "streamable-http", entry["transport"])
	require.Equal(t, "http://x", entry["url"])
	require.Equal(t, "mcp:s", entry["server_id_scope"])
	require.Equal(t, true, entry["enabled"])
	_, hasCommand := entry["command"] // None 字段不携带
	require.False(t, hasCommand)
}

func ptrBool(v bool) *bool { return &v }
