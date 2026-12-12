package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func newTestRegistry(t *testing.T) *Registry {
	t.Helper()
	t.Setenv("UAPCLAW_HOME", t.TempDir())
	return &Registry{Credentials: NewCredentialStore(workspaceDirForTest())}
}

func workspaceDirForTest() string { return McpRoot() }

func TestRegisterCustomMcp_落盘与列表可见(t *testing.T) {
	reg := newTestRegistry(t)
	entry, err := reg.RegisterCustomMcp("my-mcp", map[string]any{
		"transport": "stdio", "command": "true",
	})
	require.NoError(t, err)
	require.Equal(t, "stdio", entry["transport"])
	require.Equal(t, "mcp:my-mcp", entry["server_id_scope"])
	require.Equal(t, false, entry["was_connected"])

	local := reg.ListMarketplaceMcps("local")
	require.Len(t, local, 1)
	require.Equal(t, "my-mcp", local[0]["name"])
	require.Equal(t, "customize", local[0]["source"])
	require.Equal(t, "disconnected", local[0]["connection_state"])
	// b-inst-1：无预置包目录，builtin 恒空
	require.Empty(t, reg.ListMarketplaceMcps("builtin"))
}

func TestRegisterCustomMcp_命令含参数自动拆分(t *testing.T) {
	reg := newTestRegistry(t)
	entry, err := reg.RegisterCustomMcp("m2", map[string]any{
		"transport": "stdio", "command": "npx -y bing-cn-mcp",
	})
	require.NoError(t, err)
	require.Equal(t, "npx", entry["command"])
	require.Equal(t, []any{"-y", "bing-cn-mcp"}, entry["args"])
}

func TestRegisterCustomMcp_远端与http归一(t *testing.T) {
	reg := newTestRegistry(t)
	entry, err := reg.RegisterCustomMcp("m3", map[string]any{
		"transport": "http", "url": "https://x.example.com",
	})
	require.NoError(t, err)
	require.Equal(t, "streamable-http", entry["transport"])
	require.Equal(t, "https://x.example.com", entry["url"])
}

func TestRegisterCustomMcp_校验失败(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("", map[string]any{})
	require.Error(t, err)
	_, err = reg.RegisterCustomMcp("m", map[string]any{"transport": "bogus"})
	require.Error(t, err)
	_, err = reg.RegisterCustomMcp("m", map[string]any{"transport": "stdio"})
	require.Error(t, err) // stdio 缺 command
	_, err = reg.RegisterCustomMcp("m", map[string]any{"transport": "sse"})
	require.Error(t, err) // remote 缺 url
}

func TestConnectMcp_自定义MCP落connecting(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m4", map[string]any{"transport": "stdio", "command": "true"})
	require.NoError(t, err)
	entry, err := reg.ConnectMcp("m4")
	require.NoError(t, err)
	require.Equal(t, "m4", entry["name"])
	require.Equal(t, false, entry["auth_required"])
	require.Equal(t, "connecting", GetMcpRecord("m4")["state"])
	// 未注册过的直接连接 → not found
	_, err = reg.ConnectMcp("absent")
	require.Error(t, err)
}

func TestDisconnectMcp_自定义回registered并清凭证(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m5", map[string]any{"transport": "stdio", "command": "true"})
	require.NoError(t, err)
	_, _ = reg.ConnectMcp("m5")
	reg.Credentials.SaveToken("m5", "K", "v")
	resp, err := reg.DisconnectMcp("m5")
	require.NoError(t, err)
	require.Equal(t, true, resp["removed"])
	require.Equal(t, "registered", GetMcpRecord("m5")["state"])
	require.Empty(t, reg.Credentials.GetAll("m5")) // 断联清 token
	// 未存在的
	resp, err = reg.DisconnectMcp("absent")
	require.NoError(t, err)
	require.Equal(t, false, resp["removed"])
}

func TestRollbackFailedConnect_自定义回registered(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m6", map[string]any{"transport": "stdio", "command": "true"})
	require.NoError(t, err)
	_, _ = reg.ConnectMcp("m6")
	reg.RollbackFailedConnect("m6")
	require.Equal(t, "registered", GetMcpRecord("m6")["state"])
}

func TestDeleteCustomMcp_彻底删除与保护(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m7", map[string]any{"transport": "stdio", "command": "true"})
	require.NoError(t, err)
	_, _ = reg.ConnectMcp("m7")                        // connecting（handler 装配前状态）
	require.NoError(t, SetMcpState("m7", "connected")) // 模拟 handler 翻态
	resp, err := reg.DeleteCustomMcp("m7")
	require.NoError(t, err)
	require.Equal(t, true, resp["removed"])
	require.Equal(t, true, resp["was_connected"])
	require.Nil(t, GetMcpRecord("m7"))
	// 未注册的删除报 KeyError 等价
	_, err = reg.DeleteCustomMcp("absent")
	require.Error(t, err)
}

func TestSaveMcpCredentials_写入与空校验(t *testing.T) {
	reg := newTestRegistry(t)
	resp, err := reg.SaveMcpCredentials("m8", map[string]any{"TOKEN": "v1"})
	require.NoError(t, err)
	require.Equal(t, []string{"TOKEN"}, resp["saved_keys"])
	require.Equal(t, "v1", mustToken(t, reg.Credentials, "m8", "TOKEN"))
	_, err = reg.SaveMcpCredentials("m8", map[string]any{})
	require.Error(t, err)
	_, err = reg.SaveMcpCredentials("", map[string]any{"A": "b"})
	require.Error(t, err)
}

func TestCancelConnect_标记与回滚connecting(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m9", map[string]any{"transport": "stdio", "command": "true"})
	require.NoError(t, err)
	_, _ = reg.ConnectMcp("m9") // connecting
	resp, err := reg.CancelConnect("m9")
	require.NoError(t, err)
	require.Equal(t, "cancelled", resp["type"])
	require.True(t, reg.WasConnectCancelled("m9"))
	require.Equal(t, "registered", GetMcpRecord("m9")["state"]) // 回滚
	reg.ClearConnectCancel("m9")
	require.False(t, reg.WasConnectCancelled("m9"))
}

func TestEntryMissingTokens_差集(t *testing.T) {
	reg := newTestRegistry(t)
	reg.Credentials.SaveToken("m10", "KNOWN", "v")
	missing := reg.entryMissingTokens(map[string]any{
		"name": "m10",
		"env":  map[string]any{"A": "${KNOWN}", "B": "${MISSING}"},
	})
	require.Equal(t, map[string]bool{"MISSING": true}, missing)
}

func TestGetMcp_自定义详情回填编辑字段(t *testing.T) {
	reg := newTestRegistry(t)
	_, err := reg.RegisterCustomMcp("m11", map[string]any{
		"transport": "stdio", "command": "true", "env": map[string]any{"K": "${SECRET}"},
	})
	require.NoError(t, err)
	detail := reg.GetMcp("m11")
	require.NotNil(t, detail)
	require.Equal(t, "customize", detail["source"])
	require.Equal(t, "stdio", detail["transport"])
	require.Equal(t, "true", detail["command"])
	require.Nil(t, reg.GetMcp("absent"))
	require.Nil(t, reg.GetMcp(""))
}

func TestIsStaleMarketplaceRecord_无包目录判据(t *testing.T) {
	t.Setenv("UAPCLAW_HOME", t.TempDir())
	// 无包目录 → 非遗留 builtin 且非 cli/skill-only 类型 → 不算 stale
	require.False(t, isStaleMarketplaceRecord("m12", map[string]any{"integration_type": "remote-mcp"}))
	// 遗留 builtin id → stale
	require.True(t, isStaleMarketplaceRecord("dingtalk", nil))
	// cli 类型 → stale
	require.True(t, isStaleMarketplaceRecord("some-cli", map[string]any{"integration_type": "cli"}))
	require.False(t, isStaleMarketplaceRecord("", nil))
}

func TestMaskMcpSpec_敏感键打码(t *testing.T) {
	masked := maskMcpSpec(map[string]any{
		"env":     map[string]any{"K": "v"},
		"headers": map[string]any{"A": "b"},
		"command": "true",
	})
	require.Equal(t, map[string]any{"K": "***"}, masked["env"])
	require.Equal(t, map[string]any{"A": "***"}, masked["headers"])
	require.Equal(t, "true", masked["command"])
}

func TestNormalizeTransport_映射表(t *testing.T) {
	require.Equal(t, "sse", normalizeTransport("SSE", map[string]any{}))
	require.Equal(t, "stdio", normalizeTransport("stdio", map[string]any{}))
	require.Equal(t, "streamable-http", normalizeTransport("streamableHttp", map[string]any{}))
	require.Equal(t, "streamable-http", normalizeTransport("http", map[string]any{}))
	require.Equal(t, "stdio", normalizeTransport("", map[string]any{"command": "x"}))
	require.Equal(t, "streamable-http", normalizeTransport("", map[string]any{}))
}
