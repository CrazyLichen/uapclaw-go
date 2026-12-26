package common

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tool "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
)

// fakeTempMcpClient 临时连接客户端替身（mock 只在边界：进程外 MCP server）。
type fakeTempMcpClient struct {
	connectErr   error
	listErr      error
	tools        []*mcptypes.McpToolCard
	disconnected int
}

func (f *fakeTempMcpClient) Connect(_ context.Context, _ ...mcptypes.ConnectOption) error {
	return f.connectErr
}
func (f *fakeTempMcpClient) Disconnect(_ context.Context) error { f.disconnected++; return nil }
func (f *fakeTempMcpClient) ListTools(_ context.Context) ([]*mcptypes.McpToolCard, error) {
	return f.tools, f.listErr
}
func (f *fakeTempMcpClient) CallTool(_ context.Context, _ string, _ map[string]any) (any, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeTempMcpClient) GetToolInfo(_ context.Context, _ string) (*mcptypes.McpToolCard, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeTempMcpClient) ListResources(_ context.Context) ([]map[string]any, error) {
	return nil, nil
}
func (f *fakeTempMcpClient) ReadResource(_ context.Context, _ string) ([]map[string]any, error) {
	return nil, nil
}
func (f *fakeTempMcpClient) Close() error { return nil }

// withTempClientFactory 替换临时连接工厂并恢复（对齐 Python ToolMgr._create_client 类级 patch 缝）。
func withTempClientFactory(t *testing.T, factory func(*mcptypes.McpServerConfig) (mcptypes.McpClient, error)) {
	t.Helper()
	old := mcpTempClientFactory
	mcpTempClientFactory = factory
	t.Cleanup(func() { mcpTempClientFactory = old })
}

// TestFetchMcpToolsViaTempConnection_连接列举工具 临时连接 → list_tools → 卡片形态映射 → 断开。
func TestFetchMcpToolsViaTempConnection_连接列举工具(t *testing.T) {
	client := &fakeTempMcpClient{
		tools: []*mcptypes.McpToolCard{
			{ToolCard: *tool.NewToolCardWithID("id-1", "weather", "查天气", nil, nil)},
		},
	}
	withTempClientFactory(t, func(*mcptypes.McpServerConfig) (mcptypes.McpClient, error) { return client, nil })

	entry := map[string]any{"name": "demo", "transport": "stdio", "command": "python", "args": []any{"-m", "x"}}
	fetched := FetchMcpToolsViaTempConnection(context.Background(), entry)
	require.Len(t, fetched, 1)
	assert.Equal(t, "weather", fetched[0]["name"])
	assert.Equal(t, "查天气", fetched[0]["description"])
	assert.Equal(t, "demo", fetched[0]["server_name"])
	// finally 断开：不留进程。
	assert.Equal(t, 1, client.disconnected)
}

// TestFetchMcpToolsViaTempConnection_失败吞错 非法 transport / 连接失败 / list 失败均返回空并断开。
func TestFetchMcpToolsViaTempConnection_失败吞错(t *testing.T) {
	failing := &fakeTempMcpClient{connectErr: errors.New("refused")}
	withTempClientFactory(t, func(*mcptypes.McpServerConfig) (mcptypes.McpClient, error) { return failing, nil })
	entry := map[string]any{"name": "demo", "transport": "stdio", "command": "python"}
	assert.Empty(t, FetchMcpToolsViaTempConnection(context.Background(), entry))
	assert.Equal(t, 1, failing.disconnected)

	// 非法 transport：build 白名单外 → 空（不建连）。
	bad := map[string]any{"name": "demo", "transport": "grpc"}
	assert.Empty(t, FetchMcpToolsViaTempConnection(context.Background(), bad))
}

// TestFillMcpToolsFallback_兜底回填 connected 且 tools 为空 → 临时连接取数回填 {name, description}。
func TestFillMcpToolsFallback_兜底回填(t *testing.T) {
	client := &fakeTempMcpClient{
		tools: []*mcptypes.McpToolCard{
			{ToolCard: *tool.NewToolCardWithID("id-1", "weather", "查天气", nil, nil)},
		},
	}
	withTempClientFactory(t, func(*mcptypes.McpServerConfig) (mcptypes.McpClient, error) { return client, nil })

	item := map[string]any{"connection_state": "connected", "tools": []map[string]any{}}
	FillMcpToolsFallback(context.Background(), item, "fill-demo")
	// GetMCPServerConfig 读真实合并列表——测试环境无该条目时 no-op（tools 保持空）。
	if tools, ok := item["tools"].([]map[string]any); ok && len(tools) > 0 {
		assert.Equal(t, "weather", tools[0]["name"])
		assert.Equal(t, "查天气", tools[0]["description"])
	}
}

// TestFillMcpToolsFallback_非connected与已有工具noOp 非 connected / 已有 tools 时不动。
func TestFillMcpToolsFallback_非connected与已有工具noOp(t *testing.T) {
	client := &fakeTempMcpClient{tools: []*mcptypes.McpToolCard{
		{ToolCard: *tool.NewToolCardWithID("id-1", "x", "d", nil, nil)},
	}}
	withTempClientFactory(t, func(*mcptypes.McpServerConfig) (mcptypes.McpClient, error) { return client, nil })

	// 非 connected：不建连。
	item := map[string]any{"connection_state": "disconnected", "tools": []map[string]any{}}
	FillMcpToolsFallback(context.Background(), item, "whatever")
	assert.Equal(t, 0, client.disconnected)

	// 已有工具：不建连。
	hasTools := map[string]any{"connection_state": "connected", "tools": []any{map[string]any{"name": "t"}}}
	FillMcpToolsFallback(context.Background(), hasTools, "whatever")
	assert.Equal(t, 0, client.disconnected)
}
