// Gateway → AgentServer 一元请求超时策略。
// Python: gateway/routing/agent_request_timeout.py
package routing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentRequestTimeoutError Gateway 等待 AgentServer 一元请求超时。
// Python: class AgentRequestTimeoutError(TimeoutError)（agent_request_timeout.py:68）
type AgentRequestTimeoutError struct {
	// Message 错误文案（空时回退 AGENT_SERVER_TIMEOUT_ERROR）
	Message string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// AgentServerTimeoutCode 超时错误码（Python AGENT_SERVER_TIMEOUT_CODE）
	AgentServerTimeoutCode = "AGENT_SERVER_TIMEOUT"
	// AgentServerTimeoutError 超时错误文案（Python AGENT_SERVER_TIMEOUT_ERROR）
	AgentServerTimeoutError = "AgentServer request timed out"

	// tuiChannelID TUI 通道标识
	tuiChannelID = "tui"
	// tuiMaxUnaryTimeoutSeconds TUI 一元请求最大等待秒数
	tuiMaxUnaryTimeoutSeconds = 55.0
	// tuiDefaultUnaryTimeoutSeconds TUI 一元请求默认等待秒数
	tuiDefaultUnaryTimeoutSeconds = 25.0
	// tuiClientTimeoutGraceSeconds 客户端 timeout_ms 预留宽限秒数
	tuiClientTimeoutGraceSeconds = 5.0
	// tuiSnapshotExtendedGraceSeconds 快照类 RPC 预留宽限秒数
	tuiSnapshotExtendedGraceSeconds = 2.0
	// tuiExtendedUnaryMethodCommandWorkflows 快照类扩展方法
	tuiExtendedUnaryMethodCommandWorkflows = "command.workflows"
	// tuiTimeoutEnvName TUI 默认超时环境变量名
	tuiTimeoutEnvName = "GATEWAY_TUI_UNARY_TIMEOUT_SECONDS"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// tuiExtendedUnaryMethodPrefixes 启用 55s 窗口的扩展方法前缀。
// Python: _TUI_EXTENDED_UNARY_METHOD_PREFIXES
var tuiExtendedUnaryMethodPrefixes = []string{
	"permissions.tools.",
	"permissions.rules.",
}

// tuiUnaryTimeoutExemptMethods 豁免 TUI 一元上限的长生命周期方法。
// Python: _TUI_UNARY_TIMEOUT_EXEMPT_METHODS
var tuiUnaryTimeoutExemptMethods = map[string]bool{
	"chat.swarmflow_reply":  true,
	"schedule.run":          true,
	"schedule.check_config": true,
	"harmonyos.dev_init":    true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Error 实现 error 接口。
func (e *AgentRequestTimeoutError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	return AgentServerTimeoutError
}

// CoerceClientTimeoutMs 解析客户端提供的 timeout_ms；无效返回 0（等价 Python None）。
// Python: coerce_client_timeout_ms
func CoerceClientTimeoutMs(value any) int {
	switch v := value.(type) {
	case bool:
		return 0
	case int:
		if v > 0 {
			return v
		}
		return 0
	case int64:
		if v > 0 {
			return int(v)
		}
		return 0
	case float64:
		if v == math.Trunc(v) && !math.IsNaN(v) && !math.IsInf(v, 0) {
			if n := int(v); n > 0 {
				return n
			}
		}
		return 0
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return 0
		}
		for _, r := range text {
			if r < '0' || r > '9' {
				return 0
			}
		}
		n, err := strconv.Atoi(text)
		if err != nil || n <= 0 {
			return 0
		}
		return n
	default:
		return 0
	}
}

// ResolveAgentRequestTimeoutSeconds 返回 Gateway 侧等待上限；0 表示交给客户端默认超时。
// Python: resolve_agent_request_timeout_seconds
func ResolveAgentRequestTimeoutSeconds(channelID, method string, isStream bool, clientTimeoutMs any) float64 {
	if isStream || channelID != tuiChannelID {
		return 0
	}
	if tuiUnaryTimeoutExemptMethods[method] {
		return 0
	}
	if parsed := CoerceClientTimeoutMs(clientTimeoutMs); parsed > 0 {
		clientSeconds := float64(parsed) / 1000.0
		grace := tuiClientTimeoutGraceSeconds
		if method == tuiExtendedUnaryMethodCommandWorkflows {
			grace = tuiSnapshotExtendedGraceSeconds
		}
		timeout := clientSeconds - grace
		if timeout < 1.0 {
			timeout = 1.0
		}
		if timeout > tuiMaxUnaryTimeoutSeconds {
			timeout = tuiMaxUnaryTimeoutSeconds
		}
		return timeout
	}
	for _, prefix := range tuiExtendedUnaryMethodPrefixes {
		if strings.HasPrefix(method, prefix) {
			return tuiMaxUnaryTimeoutSeconds
		}
	}
	if method == tuiExtendedUnaryMethodCommandWorkflows {
		return tuiMaxUnaryTimeoutSeconds
	}
	return defaultTUITimeoutSeconds()
}

// RequestTimeoutFromEnvelope 从信封读取 Web/TUI 通道携带的 timeout_ms 并解析等待上限。
// Python: request_timeout_from_envelope
func RequestTimeoutFromEnvelope(env *e2a.E2AEnvelope) float64 {
	if env == nil {
		return 0
	}
	var clientTimeoutMs any
	if env.ChannelContext != nil {
		if v, exists := env.ChannelContext["client_timeout_ms"]; exists {
			clientTimeoutMs = v
		} else if meta, ok := env.ChannelContext["metadata"].(map[string]any); ok {
			clientTimeoutMs = meta["client_timeout_ms"]
		}
	}
	return ResolveAgentRequestTimeoutSeconds(env.Channel, env.Method, env.IsStream, clientTimeoutMs)
}

// SendAgentRequestWithTimeout 在可选超时窗口内发送一元 E2A 请求。
// timeoutSeconds==0 时按信封解析（TUI 通道有上限，其余走 AgentClient 默认 600s）。
// Python: send_agent_request_with_timeout
func SendAgentRequestWithTimeout(
	agentClient *AgentClient,
	env *e2a.E2AEnvelope,
	label string,
	timeoutSeconds float64,
) (*schema.AgentResponse, error) {
	timeout := timeoutSeconds
	if timeout <= 0 {
		timeout = RequestTimeoutFromEnvelope(env)
	}
	if timeout <= 0 {
		return agentClient.SendRequest(context.Background(), env)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout*float64(time.Second)))
	defer cancel()
	resp, err := agentClient.SendRequest(ctx, env)
	if err != nil {
		var timeoutErr *AgentRequestTimeoutError
		if errors.As(err, &timeoutErr) || errors.Is(err, context.DeadlineExceeded) {
			logger.Warn(logComponent).
				Str("label", label).
				Str("request_id", envelopeRequestID(env)).
				Str("method", envelopeMethod(env)).
				Str("channel", envelopeChannel(env)).
				Str("timeout_seconds", fmt.Sprintf("%v", timeout)).
				Msg("AgentServer unary request timed out")
			return nil, &AgentRequestTimeoutError{}
		}
		return nil, err
	}
	return resp, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// defaultTUITimeoutSeconds 读取环境变量中的 TUI 默认超时。
// Python: _load_default_tui_timeout_seconds（模块导入期校验非法值抛 ValueError）；
// 偏差登记：Go 侧非法值降级为默认 25s 并记录警告，不阻塞进程启动。
func defaultTUITimeoutSeconds() float64 {
	raw := strings.TrimSpace(os.Getenv(tuiTimeoutEnvName))
	if raw == "" {
		return tuiDefaultUnaryTimeoutSeconds
	}
	timeout, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(timeout) || math.IsInf(timeout, 0) ||
		timeout < 1 || timeout > tuiMaxUnaryTimeoutSeconds {
		logger.Warn(logComponent).
			Str("env", tuiTimeoutEnvName).
			Str("value", raw).
			Msg("invalid TUI unary timeout env; using default")
		return tuiDefaultUnaryTimeoutSeconds
	}
	return timeout
}

// envelopeRequestID 读取信封 request_id（日志用）。
func envelopeRequestID(env *e2a.E2AEnvelope) string {
	if env == nil {
		return ""
	}
	return env.RequestID
}

// envelopeMethod 读取信封 method（日志用）。
func envelopeMethod(env *e2a.E2AEnvelope) string {
	if env == nil {
		return ""
	}
	return env.Method
}

// envelopeChannel 读取信封 channel（日志用）。
func envelopeChannel(env *e2a.E2AEnvelope) string {
	if env == nil {
		return ""
	}
	return env.Channel
}
