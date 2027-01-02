// Gateway → AgentServer 统一薄代理（E2A 转发）。
// Python: gateway/routing/e2a_proxy.py
package routing

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ProxyChannel 代理回写目标（Python proxy_unary_request 的 channel 形参 duck typing）。
// WebChannel 通过导出 SendResponse 满足该接口（ws 传 *gitWSConn / wsSender 等连接对象）。
type ProxyChannel interface {
	// ChannelID 返回通道标识（信封 channel 字段）
	ChannelID() string
	// SendResponse 向指定连接回写 res 帧（对齐 Python channel.send_response）
	SendResponse(ws any, reqID string, ok bool, payload map[string]any, errMsg, code string)
}

// ProxyUnaryRequestOptions ProxyUnaryRequest 参数（对齐 Python proxy_unary_request 关键字参数）。
type ProxyUnaryRequestOptions struct {
	// Channel 回写目标
	Channel ProxyChannel
	// AgentClient AgentServer 客户端（nil 视为不可达）
	AgentClient *AgentClient
	// WS 目标连接（回写帧）
	WS any
	// ReqID 外部请求 id
	ReqID string
	// Params 请求参数
	Params map[string]any
	// SessionID 会话 id（空串等价 Python None）
	SessionID string
	// UserID 用户 id（空串等价 Python None）
	UserID string
	// ReqMethod 需求方法名（如 project.git.discard_turn_changes）
	ReqMethod string
	// Label 日志标签（空时用 DefaultProxyLabel）
	Label string
	// TimeoutSeconds 显式超时秒数（0 走超时策略）
	TimeoutSeconds float64
	// ExtraParams 追加到请求 params 的字段
	ExtraParams map[string]any
	// DropParams 从请求 params 剔除的字段
	DropParams []string
	// OnDone 收到 AgentServer 响应后的网关侧维护回调
	OnDone func(ok bool, payload map[string]any)
	// PreserveErrorPayload 失败时原样回写 payload（Git 结构化错误用）
	PreserveErrorPayload bool
	// DefaultErrorCode AgentServer 失败响应未带 code 时的默认错误码（空时 BAD_REQUEST）
	DefaultErrorCode string
	// Metadata 路由元数据（Python apply_routing_metadata 结果；nil 表示不携带）
	Metadata map[string]any
}

// FetchAgentUnaryOptions FetchAgentUnary 参数（对齐 Python fetch_agent_unary 关键字参数）。
type FetchAgentUnaryOptions struct {
	// AgentClient AgentServer 客户端
	AgentClient *AgentClient
	// ReqMethod 需求方法名
	ReqMethod string
	// Params 请求参数
	Params map[string]any
	// SessionID 会话 id
	SessionID string
	// UserID 用户 id
	UserID string
	// ChannelID 通道标识
	ChannelID string
	// Label 日志标签（空时用 DefaultProxyLabel）
	Label string
	// TimeoutSeconds 显式超时秒数（0 走超时策略）
	TimeoutSeconds float64
	// Metadata 路由元数据
	Metadata map[string]any
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ServiceUnavailableCode 目标 AgentServer 不可达/请求失败时的外部协议错误码
	ServiceUnavailableCode = "SERVICE_UNAVAILABLE"
	// DefaultProxyLabel 默认代理日志标签
	DefaultProxyLabel = "agent-proxy"
	// defaultProxyErrorCode 失败回包缺省错误码
	defaultProxyErrorCode = "BAD_REQUEST"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewFetchRequestID 生成 Gateway 侧主动发起的 E2A request_id（fetch- 前缀）。
// 时间戳前缀便于日志排序，8 位随机量保证进程内唯一。
// Python: _new_fetch_request_id
func NewFetchRequestID() string {
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	return fmt.Sprintf("fetch-%d-%s", time.Now().UnixNano(), hex.EncodeToString(suffix))
}

// ProxyUnaryRequest 向目标 AgentServer 发起一次 unary E2A 请求并按原外部协议返回。
// 返回 true 表示已向通道回写响应（调用方无需再写）。
// Python: proxy_unary_request
func ProxyUnaryRequest(opts ProxyUnaryRequestOptions) bool {
	label := opts.Label
	if label == "" {
		label = DefaultProxyLabel
	}
	defaultCode := opts.DefaultErrorCode
	if defaultCode == "" {
		defaultCode = defaultProxyErrorCode
	}
	if opts.AgentClient == nil || !opts.AgentClient.ServerReady() {
		opts.Channel.SendResponse(opts.WS, opts.ReqID, false, nil, "AgentServer is unavailable", ServiceUnavailableCode)
		return true
	}

	proxyParams := make(map[string]any, len(opts.Params))
	for k, v := range opts.Params {
		proxyParams[k] = v
	}
	for _, key := range opts.DropParams {
		delete(proxyParams, key)
	}
	for k, v := range opts.ExtraParams {
		proxyParams[k] = v
	}
	if opts.UserID != "" {
		delete(proxyParams, "user_id")
	}

	envOpts := []e2a.AgentFieldOption{
		e2a.WithFieldChannelID(opts.Channel.ChannelID()),
		e2a.WithFieldReqMethod(opts.ReqMethod),
		e2a.WithFieldParams(proxyParams),
		e2a.WithFieldIsStream(false),
		e2a.WithFieldTimestamp(float64(time.Now().UnixNano()) / 1e9),
	}
	if opts.SessionID != "" {
		envOpts = append(envOpts, e2a.WithFieldSessionID(opts.SessionID))
	}
	if opts.UserID != "" {
		envOpts = append(envOpts, e2a.WithFieldUserID(opts.UserID))
	}
	if opts.Metadata != nil {
		envOpts = append(envOpts, e2a.WithFieldMetadata(opts.Metadata))
	}
	env := e2a.E2AFromAgentFields(opts.ReqID, envOpts...)

	resp, err := SendAgentRequestWithTimeout(opts.AgentClient, env, label+" "+opts.ReqMethod, opts.TimeoutSeconds)
	if err != nil {
		var timeoutErr *AgentRequestTimeoutError
		if errors.As(err, &timeoutErr) {
			opts.Channel.SendResponse(opts.WS, opts.ReqID, false, nil, AgentServerTimeoutError, AgentServerTimeoutCode)
			return true
		}
		logger.Warn(logComponent).
			Str("label", label).
			Str("method", opts.ReqMethod).
			Str("request_id", opts.ReqID).
			Err(err).
			Msg("proxy forward failed")
		opts.Channel.SendResponse(opts.WS, opts.ReqID, false, nil, err.Error(), ServiceUnavailableCode)
		return true
	}

	payload := map[string]any{}
	respOK := false
	if resp != nil {
		respOK = resp.OK
		for k, v := range resp.Payload {
			payload[k] = v
		}
	}
	if opts.OnDone != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Warn(logComponent).
						Str("label", label).
						Str("method", opts.ReqMethod).
						Str("panic", fmt.Sprintf("%v", r)).
						Msg("proxy done callback failed")
				}
			}()
			opts.OnDone(respOK, payload)
		}()
	}
	if respOK {
		opts.Channel.SendResponse(opts.WS, opts.ReqID, true, payload, "", "")
		return true
	}
	errMsg := fmt.Sprintf("%s failed", opts.ReqMethod)
	if raw, exists := payload["error"]; exists && proxyTruthy(raw) {
		errMsg = proxyStr(raw)
	}
	code := defaultCode
	if raw, exists := payload["code"]; exists && proxyTruthy(raw) {
		code = proxyStr(raw)
	}
	var outPayload map[string]any
	if opts.PreserveErrorPayload {
		outPayload = payload
	}
	opts.Channel.SendResponse(opts.WS, opts.ReqID, false, outPayload, errMsg, code)
	return true
}

// FetchAgentUnary 向目标 AgentServer 发起一次 unary E2A 请求并返回 (ok, payload)。
// 不回写通道响应；失败返回 {error, code}（payload 带整数 status 时一并转发）。
// Python: fetch_agent_unary
func FetchAgentUnary(opts FetchAgentUnaryOptions) (bool, map[string]any) {
	label := opts.Label
	if label == "" {
		label = DefaultProxyLabel
	}
	if opts.AgentClient == nil || !opts.AgentClient.ServerReady() {
		return false, map[string]any{
			"error": "AgentServer is unavailable",
			"code":  ServiceUnavailableCode,
		}
	}

	var response *schema.AgentResponse
	// request_id 撞号时请求尚未发出，换号重试一次安全（Python 同款循环）。
	for attempt := 0; attempt <= 1; attempt++ {
		env := buildFetchEnvelope(opts, NewFetchRequestID())
		resp, err := SendAgentRequestWithTimeout(opts.AgentClient, env, label+" "+opts.ReqMethod, opts.TimeoutSeconds)
		if err != nil {
			var timeoutErr *AgentRequestTimeoutError
			if errors.As(err, &timeoutErr) {
				return false, map[string]any{
					"error": AgentServerTimeoutError,
					"code":  AgentServerTimeoutCode,
				}
			}
			var dupErr *DuplicateRequestIdError
			if errors.As(err, &dupErr) {
				if attempt == 0 {
					logger.Warn(logComponent).
						Str("label", label).
						Str("method", opts.ReqMethod).
						Str("request_id", dupErr.RequestID).
						Msg("request_id collision, retrying with new id")
					continue
				}
				logger.Error(logComponent).
					Str("label", label).
					Str("method", opts.ReqMethod).
					Str("request_id", dupErr.RequestID).
					Msg("request_id collision again, giving up")
				return false, map[string]any{
					"error": dupErr.Error(),
					"code":  ServiceUnavailableCode,
				}
			}
			logger.Warn(logComponent).
				Str("label", label).
				Str("method", opts.ReqMethod).
				Str("request_id", env.RequestID).
				Err(err).
				Msg("fetch forward failed")
			return false, map[string]any{
				"error": err.Error(),
				"code":  ServiceUnavailableCode,
			}
		}
		response = resp
		break
	}
	if response == nil {
		return false, map[string]any{
			"error": "AgentServer is unavailable",
			"code":  ServiceUnavailableCode,
		}
	}

	payload := map[string]any{}
	for k, v := range response.Payload {
		payload[k] = v
	}
	if !response.OK {
		forwarded := map[string]any{
			"error": fmt.Sprintf("%s failed", opts.ReqMethod),
			"code":  defaultProxyErrorCode,
		}
		if raw, exists := payload["error"]; exists && proxyTruthy(raw) {
			forwarded["error"] = proxyStr(raw)
		}
		if raw, exists := payload["code"]; exists && proxyTruthy(raw) {
			forwarded["code"] = proxyStr(raw)
		}
		if reported, exists := payload["status"]; exists {
			switch v := reported.(type) {
			case int:
				forwarded["status"] = v
			case int64:
				forwarded["status"] = v
			case float64:
				if !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v) {
					forwarded["status"] = int(v)
				}
			}
		}
		return false, forwarded
	}
	return true, payload
}

// FetchGitDiffStatus 经 E2A 获取项目 Git diff 状态。
// /ws/git 首次快照与 GitDiffWatcherRegistry 轮询共用同一请求构造。
// Python: fetch_git_diff_status
func FetchGitDiffStatus(
	agentClient *AgentClient,
	projectID string,
	sessionID string,
	includeFiles bool,
	includeHunks bool,
	hunkPaths []string,
	userID string,
	channelID string,
) (bool, map[string]any) {
	params := map[string]any{
		"project_id":    projectID,
		"include_files": includeFiles,
		"include_hunks": includeHunks,
	}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	if len(hunkPaths) > 0 {
		params["hunk_paths"] = append([]string(nil), hunkPaths...)
	}
	return FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: agentClient,
		ReqMethod:   "project.git.diff_status",
		Params:      params,
		SessionID:   sessionID,
		UserID:      userID,
		ChannelID:   channelID,
		Label:       "git-watch",
	})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildFetchEnvelope 构造 fetch 请求信封。
func buildFetchEnvelope(opts FetchAgentUnaryOptions, requestID string) *e2a.E2AEnvelope {
	params := make(map[string]any, len(opts.Params))
	for k, v := range opts.Params {
		params[k] = v
	}
	envOpts := []e2a.AgentFieldOption{
		e2a.WithFieldChannelID(opts.ChannelID),
		e2a.WithFieldReqMethod(opts.ReqMethod),
		e2a.WithFieldParams(params),
		e2a.WithFieldIsStream(false),
		e2a.WithFieldTimestamp(float64(time.Now().UnixNano()) / 1e9),
	}
	if opts.SessionID != "" {
		envOpts = append(envOpts, e2a.WithFieldSessionID(opts.SessionID))
	}
	if opts.UserID != "" {
		envOpts = append(envOpts, e2a.WithFieldUserID(opts.UserID))
	}
	if opts.Metadata != nil {
		envOpts = append(envOpts, e2a.WithFieldMetadata(opts.Metadata))
	}
	return e2a.E2AFromAgentFields(requestID, envOpts...)
}

// proxyTruthy 按 Python 真值判定（None/False/0/空串/空容器为假）。
func proxyTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case int:
		return val != 0
	case int64:
		return val != 0
	case float64:
		return val != 0
	case string:
		return val != ""
	case []any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return true
	}
}

// proxyStr 按 Python str() 读取字符串值（字符串原样，其余 fmt.Sprintf）。
func proxyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if b, ok := v.(bool); ok {
		if b {
			return "True"
		}
		return "False"
	}
	return fmt.Sprintf("%v", v)
}
