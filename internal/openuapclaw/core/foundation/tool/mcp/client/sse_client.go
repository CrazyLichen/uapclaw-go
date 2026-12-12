package client

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sync"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	mcptransport "github.com/mark3labs/mcp-go/client/transport"
	mcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/auth"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SseClient SSE (Server-Sent Events) 传输的 MCP 客户端。
// 内部组合 mcp-go 的 SSE 客户端，实现 McpClient 接口。
// Python: openjiuwen/core/foundation/tool/mcp/client/sse_client.py (SseClient)
type SseClient struct {
	// config MCP 服务器配置
	config *types.McpServerConfig
	// serverName 服务器名称
	serverName string
	// mu 保护 isConnected 与 client 字段：重连会在并发调用期间改写这两个字段
	mu sync.RWMutex
	// isConnected 连接状态
	isConnected bool
	// mcpClient mcp-go 的 SSE 客户端
	mcpClient *mcpclient.Client
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// mcpProtocolVersion MCP 协议版本
	mcpProtocolVersion = "2025-03-26"
	// mcpClientName MCP 客户端名称
	mcpClientName = "uapclaw-go"
	// mcpClientVersion MCP 客户端版本
	mcpClientVersion = "1.0.0"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期检查：SseClient 实现 McpClient 接口
// _ 编译时验证 SseClient 满足 McpClient 接口
var _ types.McpClient = (*SseClient)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSseClient 创建 SSE 客户端。
func NewSseClient(config *types.McpServerConfig) *SseClient {
	return &SseClient{
		config:     config,
		serverName: config.ServerName,
	}
}

// Connect 建立 SSE 连接，启动传输并初始化会话。
func (c *SseClient) Connect(ctx context.Context, opts ...types.ConnectOption) error {
	connectOpts := types.NewConnectOptions(opts...)

	// 如果设置了超时，创建带超时的 context
	if connectOpts.Timeout > 0 && connectOpts.Timeout != types.NoTimeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(connectOpts.Timeout*float64(time.Second)))
		defer cancel()
	}

	// 构建传输选项
	var transportOpts []mcptransport.ClientOption
	if len(c.config.AuthHeaders) > 0 {
		transportOpts = append(transportOpts, mcptransport.WithHeaders(c.config.AuthHeaders))
	}

	// 触发 TOOL_AUTH 回调获取认证信息（3.11 回填）
	results := callback.GetCallbackFramework().TriggerTool(ctx, &callback.ToolCallEventData{
		Event:    callback.ToolAuth,
		ToolName: c.serverName,
		ToolID:   c.config.ServerID,
		Extra: map[string]any{
			"auth_config": &auth.ToolAuthConfig{
				AuthType: auth.AuthTypeHeaderAndQuery,
				Config: map[string]any{
					"auth_headers":      c.config.AuthHeaders,
					"auth_query_params": c.config.AuthQueryParams,
				},
				ToolType: c.serverName,
				ToolID:   c.config.ServerID,
			},
		},
	})

	// 从 results 中提取 *auth.ToolAuthResult → auth_provider 和 tls_config
	// 对照 Python: 逆序遍历，取最后一个 Success=true 的结果
	var provider *auth.HeaderQueryProvider
	var tlsConfig *tls.Config
	var authSuccessCount int
	var authFailCount int
	for i := len(results) - 1; i >= 0; i-- {
		authResult, ok := results[i].(*auth.ToolAuthResult)
		if !ok {
			continue
		}
		if !authResult.Success {
			authFailCount++
			continue
		}
		authSuccessCount++
		if p, ok := authResult.AuthData["auth_provider"].(*auth.HeaderQueryProvider); ok && provider == nil {
			provider = p
		}
		if tc, ok := authResult.AuthData["tls_config"].(*tls.Config); ok && tc != nil && tlsConfig == nil {
			tlsConfig = tc
		}
	}
	// 所有认证结果均失败时记录 Warn 日志
	if authSuccessCount == 0 && authFailCount > 0 {
		logger.Warn(logComponent).
			Str("server_name", c.serverName).
			Int("auth_fail_count", authFailCount).
			Msg("SSE client all auth attempts failed, connecting without auth")
	}

	// 判断是否需要构建自定义 HTTP 客户端（TLS 配置和超时合并到同一个客户端）
	hasTimeout := connectOpts.Timeout > 0 && connectOpts.Timeout != types.NoTimeout
	if tlsConfig != nil {
		// 有 TLS 配置，构建自定义 HTTP 客户端
		httpClient := &http.Client{
			// 22.1 出站埋点：transport 经 otel 收敛工厂包装（traceparent 传播）
			Transport: otelcommon.WrapTransport(&http.Transport{
				TLSClientConfig: tlsConfig,
			}),
		}
		if hasTimeout {
			// 同时有超时，设置到 HTTP 客户端
			httpClient.Timeout = time.Duration(connectOpts.Timeout * float64(time.Second))
		}
		transportOpts = append(transportOpts, mcptransport.WithHTTPClient(httpClient))
		// TLS 场景下也传递 endpoint/response timeout，让传输层内部超时逻辑生效
		if hasTimeout {
			timeoutDur := time.Duration(connectOpts.Timeout * float64(time.Second))
			transportOpts = append(transportOpts, mcptransport.WithEndpointTimeout(timeoutDur))
			transportOpts = append(transportOpts, mcptransport.WithResponseTimeout(timeoutDur))
		}
	} else if hasTimeout {
		// 仅超时，无 TLS，使用 endpoint/response timeout 传递到传输层
		timeoutDur := time.Duration(connectOpts.Timeout * float64(time.Second))
		transportOpts = append(transportOpts, mcptransport.WithEndpointTimeout(timeoutDur))
		transportOpts = append(transportOpts, mcptransport.WithResponseTimeout(timeoutDur))
	}

	// 将 provider 的 headers 合并到 config.AuthHeaders，一次性传入 transport 选项
	if provider != nil && len(provider.Headers) > 0 {
		mergedHeaders := make(map[string]string)
		for k, v := range c.config.AuthHeaders {
			mergedHeaders[k] = v
		}
		for k, v := range provider.Headers {
			mergedHeaders[k] = v
		}
		transportOpts = append(transportOpts, mcptransport.WithHeaders(mergedHeaders))
	}

	// 将 provider 的 QueryParams 合并到 ServerPath URL 中
	// 对照 Python: AuthHeaderAndQueryProvider.async_auth_flow 中 copy_merge_params
	effectivePath := c.config.ServerPath
	if provider != nil && len(provider.QueryParams) > 0 {
		mergedQueryParams := make(map[string]string)
		for k, v := range c.config.AuthQueryParams {
			mergedQueryParams[k] = v
		}
		for k, v := range provider.QueryParams {
			mergedQueryParams[k] = v
		}
		var mergeErr error
		effectivePath, mergeErr = mergeQueryParams(effectivePath, mergedQueryParams)
		if mergeErr != nil {
			return exception.BuildError(
				exception.StatusToolMcpExecutionError,
				exception.WithParam("method", "Connect"),
				exception.WithParam("reason", fmt.Sprintf("合并查询参数失败: %v", mergeErr)),
				exception.WithParam("card", c.serverName),
			)
		}
		logger.Debug(logComponent).
			Str("server_name", c.serverName).
			Int("query_param_count", len(mergedQueryParams)).
			Msg("SSE client injecting auth query params")
	}

	// 创建 SSE 客户端
	client, err := mcpclient.NewSSEMCPClient(effectivePath, transportOpts...)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_path", c.config.ServerPath).
			Str("server_name", c.serverName).
			Msg("failed to create SSE client")
		return exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "Connect"),
			exception.WithParam("reason", fmt.Sprintf("创建 SSE 客户端失败: %v", err)),
			exception.WithParam("card", c.serverName),
		)
	}

	// 启动传输
	if err := client.Start(ctx); err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_path", c.config.ServerPath).
			Str("server_name", c.serverName).
			Msg("SSE client failed to start")
		// 启动失败时关闭底层连接，防止资源泄漏
		_ = client.Close()
		return exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "Connect"),
			exception.WithParam("reason", fmt.Sprintf("启动 SSE 连接失败: %v", err)),
			exception.WithParam("card", c.serverName),
		)
	}

	// 初始化会话
	initReq := mcp.InitializeRequest{
		Params: mcp.InitializeParams{
			ProtocolVersion: mcpProtocolVersion,
			ClientInfo: mcp.Implementation{
				Name:    mcpClientName,
				Version: mcpClientVersion,
			},
		},
	}
	if _, err := client.Initialize(ctx, initReq); err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_path", c.config.ServerPath).
			Str("server_name", c.serverName).
			Msg("SSE client failed to initialize session")
		// 初始化失败时关闭连接
		_ = client.Close()
		return exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "Connect"),
			exception.WithParam("reason", fmt.Sprintf("初始化会话失败: %v", err)),
			exception.WithParam("card", c.serverName),
		)
	}

	c.mcpClient = client
	c.mu.Lock()
	c.isConnected = true
	c.mu.Unlock()

	logger.Info(logComponent).
		Str("server_path", c.config.ServerPath).
		Str("server_name", c.serverName).
		Msg("SSE client connected")

	return nil
}

// Disconnect 断开 SSE 连接。
func (c *SseClient) Disconnect(_ context.Context) error {
	if !c.connected() {
		return nil
	}
	if c.mcpClient != nil {
		if err := c.mcpClient.Close(); err != nil {
			logger.Error(logComponent).
				Err(err).
				Str("server_name", c.serverName).
				Msg("SSE client failed to disconnect")
			return err
		}
	}
	c.mu.Lock()
	c.isConnected = false
	c.mu.Unlock()
	c.mcpClient = nil
	logger.Info(logComponent).
		Str("server_name", c.serverName).
		Msg("SSE client disconnected")
	return nil
}

// doListTools 列出服务器提供的工具。
func (c *SseClient) doListTools(ctx context.Context) ([]*types.McpToolCard, error) {
	if !c.connected() {
		return nil, exception.BuildError(
			exception.StatusToolMcpNotConnected,
			exception.WithParam("server_name", c.serverName),
		)
	}

	resp, err := c.mcpClient.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_name", c.serverName).
			Msg("SSE client failed to list tools")
		return nil, exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "ListTools"),
			exception.WithParam("reason", err.Error()),
			exception.WithParam("card", c.serverName),
		)
	}

	tools := make([]*types.McpToolCard, 0, len(resp.Tools))
	for _, t := range resp.Tools {
		tools = append(tools, types.NewMcpToolCard(
			t.Name,
			t.Description,
			c.serverName,
			jsonSchemaToParams(t.InputSchema),
			types.WithMcpToolCardServerID(c.config.ServerID),
		))
	}
	return tools, nil
}

// doCallTool 调用指定工具。
func (c *SseClient) doCallTool(ctx context.Context, toolName string, arguments map[string]any) (any, error) {
	if !c.connected() {
		return nil, exception.BuildError(
			exception.StatusToolMcpNotConnected,
			exception.WithParam("server_name", c.serverName),
		)
	}

	resp, err := c.mcpClient.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      toolName,
			Arguments: arguments,
		},
	})
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_name", c.serverName).
			Str("tool_name", toolName).
			Msg("SSE client failed to call tool")
		return nil, exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "CallTool"),
			exception.WithParam("reason", err.Error()),
			exception.WithParam("card", toolName),
		)
	}

	return callToolResultToMap(resp), nil
}

// doGetToolInfo 获取指定工具信息。
func (c *SseClient) doGetToolInfo(ctx context.Context, toolName string) (*types.McpToolCard, error) {
	if !c.connected() {
		return nil, exception.BuildError(
			exception.StatusToolMcpNotConnected,
			exception.WithParam("server_name", c.serverName),
		)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}

	for _, t := range tools {
		if t.Name == toolName {
			return t, nil
		}
	}

	return nil, exception.BuildError(
		exception.StatusToolMcpExecutionError,
		exception.WithParam("method", "GetToolInfo"),
		exception.WithParam("reason", fmt.Sprintf("工具 %s 不存在", toolName)),
		exception.WithParam("card", toolName),
	)
}

// doListResources 列出服务器提供的资源。
func (c *SseClient) doListResources(ctx context.Context) ([]map[string]any, error) {
	if !c.connected() {
		return nil, exception.BuildError(
			exception.StatusToolMcpNotConnected,
			exception.WithParam("server_name", c.serverName),
		)
	}

	resp, err := c.mcpClient.ListResources(ctx, mcp.ListResourcesRequest{})
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_name", c.serverName).
			Msg("SSE client failed to list resources")
		return nil, exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "ListResources"),
			exception.WithParam("reason", err.Error()),
			exception.WithParam("card", c.serverName),
		)
	}

	result := make([]map[string]any, 0, len(resp.Resources))
	for _, r := range resp.Resources {
		result = append(result, resourceToMap(r))
	}
	return result, nil
}

// doReadResource 读取指定资源。
func (c *SseClient) doReadResource(ctx context.Context, uri string) ([]map[string]any, error) {
	if !c.connected() {
		return nil, exception.BuildError(
			exception.StatusToolMcpNotConnected,
			exception.WithParam("server_name", c.serverName),
		)
	}

	resp, err := c.mcpClient.ReadResource(ctx, mcp.ReadResourceRequest{
		Params: mcp.ReadResourceParams{
			URI: uri,
		},
	})
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("server_name", c.serverName).
			Str("uri", uri).
			Msg("SSE client failed to read resource")
		return nil, exception.BuildError(
			exception.StatusToolMcpExecutionError,
			exception.WithParam("method", "ReadResource"),
			exception.WithParam("reason", err.Error()),
			exception.WithParam("card", c.serverName),
		)
	}

	return readResourceResultToMap(resp), nil
}

// Close 关闭客户端（等价于 Disconnect）。
func (c *SseClient) Close() error {
	return c.Disconnect(context.Background())
}

// connected 返回当前连接状态（并发安全）。
// 重连会在调用进行中改写 isConnected，直接读字段会与写入构成数据竞争。
func (c *SseClient) connected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isConnected
}

// ListTools 调用 MCP 服务，传输故障时重连并重试。
// Python: @with_reconnect 装饰 listtools
func (c *SseClient) ListTools(ctx context.Context) ([]*types.McpToolCard, error) {
	return withReconnect(ctx, c, 0, "ListTools", func() ([]*types.McpToolCard, error) {
		return c.doListTools(ctx)
	})
}

// CallTool 调用 MCP 服务，传输故障时重连并重试。
// Python: @with_reconnect 装饰 calltool
func (c *SseClient) CallTool(ctx context.Context, toolName string, arguments map[string]any) (any, error) {
	return withReconnect(ctx, c, 0, "CallTool", func() (any, error) {
		return c.doCallTool(ctx, toolName, arguments)
	})
}

// GetToolInfo 调用 MCP 服务，传输故障时重连并重试。
// Python: @with_reconnect 装饰 gettoolinfo
func (c *SseClient) GetToolInfo(ctx context.Context, toolName string) (*types.McpToolCard, error) {
	return withReconnect(ctx, c, 0, "GetToolInfo", func() (*types.McpToolCard, error) {
		return c.doGetToolInfo(ctx, toolName)
	})
}

// ListResources 调用 MCP 服务，传输故障时重连并重试。
// Python: @with_reconnect 装饰 listresources
func (c *SseClient) ListResources(ctx context.Context) ([]map[string]any, error) {
	return withReconnect(ctx, c, 0, "ListResources", func() ([]map[string]any, error) {
		return c.doListResources(ctx)
	})
}

// ReadResource 调用 MCP 服务，传输故障时重连并重试。
// Python: @with_reconnect 装饰 readresource
func (c *SseClient) ReadResource(ctx context.Context, uri string) ([]map[string]any, error) {
	return withReconnect(ctx, c, 0, "ReadResource", func() ([]map[string]any, error) {
		return c.doReadResource(ctx, uri)
	})
}
