package server

import (
	"context"
	"testing"

	"encoding/json"
	upath "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"

	"github.com/stretchr/testify/require"
	mcpruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
)

// newMcpTestServer 带工作区隔离的测试 AgentServer。
func newMcpTestServer(t *testing.T) *AgentServer {
	t.Helper()
	t.Setenv("UAPCLAW_HOME", t.TempDir())
	upath.ResetCache()
	t.Cleanup(upath.ResetCache)
	s := newTestAgentServer()
	// fake live 联动钩子（真实钩子由 NewAgentServer 装配；替身覆盖走成功路径）
	SetMcpAgentHooks(McpAgentHooks{
		ApplyMcpChange:      func(name, action string) error { return nil },
		ClearMcpCredentials: func(name string) {},
		SyncMcpCredentials:  func() {},
		RefreshSkillRails:   func() {},
	})
	t.Cleanup(func() { mcpAgentHooks = McpAgentHooks{} })
	return s
}

func mcpReq(t *testing.T, s *AgentServer, method schema.ReqMethod, params map[string]any) *schema.AgentResponse {
	t.Helper()
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	req := schema.NewAgentRequest("test-req", "web", method, raw)
	resp, err := s.HandleMcpRequest(context.Background(), req)
	require.NoError(t, err)
	return resp
}

func TestHandleMcp_RegisterCustomListShow(t *testing.T) {
	s := newMcpTestServer(t)
	resp := mcpReq(t, s, schema.ReqMethodMcpRegisterCustom, map[string]any{
		"name": "my-mcp", "transport": "stdio", "command": "true",
	})
	require.True(t, resp.OK)
	require.Equal(t, "registered", resp.Payload["type"])

	resp = mcpReq(t, s, schema.ReqMethodMcpList, map[string]any{"filter": "local"})
	require.True(t, resp.OK)
	items := resp.Payload["items"].([]map[string]any)
	require.Len(t, items, 1)
	require.Equal(t, "my-mcp", items[0]["name"])
	require.Equal(t, "customize", items[0]["source"])

	resp = mcpReq(t, s, schema.ReqMethodMcpShow, map[string]any{"name": "my-mcp"})
	require.True(t, resp.OK)
	require.Equal(t, "detail", resp.Payload["type"])
	item := resp.Payload["item"].(map[string]any)
	require.Equal(t, "stdio", item["transport"])
	// show 缺名 → bad_request
	resp = mcpReq(t, s, schema.ReqMethodMcpShow, map[string]any{})
	require.False(t, resp.OK)
	require.Equal(t, "MCP_BAD_REQUEST", resp.Payload["code"])
	// 不存在的 → MCP_NOT_FOUND
	resp = mcpReq(t, s, schema.ReqMethodMcpShow, map[string]any{"name": "absent"})
	require.False(t, resp.OK)
	require.Equal(t, "MCP_NOT_FOUND", resp.Payload["code"])
}

func TestHandleMcp_ConnectProbe失败回滚(t *testing.T) {
	s := newMcpTestServer(t)
	_ = mcpReq(t, s, schema.ReqMethodMcpRegisterCustom, map[string]any{
		"name": "bad-mcp", "transport": "stdio", "command": "/nonexistent-binary-x",
	})
	resp := mcpReq(t, s, schema.ReqMethodMcpConnect, map[string]any{"name": "bad-mcp"})
	require.False(t, resp.OK)
	require.Equal(t, "connect_failed", resp.Payload["type"])
	require.Equal(t, "MCP_UNREACHABLE", resp.Payload["code"])
	// 探活失败回滚 → state 回 registered
	require.Equal(t, "registered", mcpruntime.GetMcpRecord("bad-mcp")["state"])
}

func TestHandleMcp_SaveCredentialsAndDisconnectDelete(t *testing.T) {
	s := newMcpTestServer(t)
	_ = mcpReq(t, s, schema.ReqMethodMcpRegisterCustom, map[string]any{
		"name": "m1", "transport": "sse", "url": "https://api.example.com/${TOKEN}",
	})
	resp := mcpReq(t, s, schema.ReqMethodMcpSaveCredentials, map[string]any{
		"name": "m1", "tokens": map[string]any{"TOKEN": "v1"},
	})
	require.True(t, resp.OK)
	require.Equal(t, []string{"TOKEN"}, resp.Payload["saved_keys"])

	resp = mcpReq(t, s, schema.ReqMethodMcpDisconnect, map[string]any{"name": "m1"})
	require.True(t, resp.OK, "disconnect payload: %v", resp.Payload)
	require.Equal(t, "disconnected", resp.Payload["type"])
	require.Equal(t, true, resp.Payload["applied"])

	resp = mcpReq(t, s, schema.ReqMethodMcpDeleteCustom, map[string]any{"name": "m1"})
	require.True(t, resp.OK)
	require.Equal(t, "deleted", resp.Payload["type"])
	// 再删 → MCP_NOT_FOUND
	resp = mcpReq(t, s, schema.ReqMethodMcpDeleteCustom, map[string]any{"name": "m1"})
	require.False(t, resp.OK)
	require.Equal(t, "MCP_NOT_FOUND", resp.Payload["code"])
}

func TestHandleMcp_CancelConnect幂等(t *testing.T) {
	s := newMcpTestServer(t)
	resp := mcpReq(t, s, schema.ReqMethodMcpCancelConnect, map[string]any{"name": "no-such"})
	require.True(t, resp.OK)
	require.Equal(t, "cancelled", resp.Payload["type"])
}
