// fetchRetry.go —— PersonalContext provider 读取的有界重试助手。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/retry.py（一比一移植）。
package personal_context

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// httpStatusError 带 HTTP 状态码的传输错误（aiohttp.ClientResponseError 等价物）。
type httpStatusError struct {
	// status HTTP 状态码
	status int
	// err 原始错误
	err error
}

func (e *httpStatusError) Error() string { return e.err.Error() }

// RetryReadOptions 一次 provider 读取的重试参数。
type RetryReadOptions struct {
	// Provider provider 标签（日志前安全化）
	Provider string
	// OperationName 操作标签（日志前安全化）
	OperationName string
	// Classify 瞬态分类函数（返回 nil 表示不可重试，立即上抛）
	Classify func(error) string
}

// ──────────────────────────── 常量 ────────────────────────────

// retryMaxAttempts 最大尝试次数。Python: retry.py:16 _MAX_ATTEMPTS
const retryMaxAttempts = 3

// retryMaxJitterSeconds 抖动上限。Python: retry.py:18 _MAX_JITTER_SECONDS
const retryMaxJitterSeconds = 250 * time.Millisecond

// retryFileChangedErrno 并发修改错误的 errno。Python: retry.py:19 _FILE_CHANGED_ERRNO（ESTALE，缺省 116）
const retryFileChangedErrno = syscall.ESTALE

// ──────────────────────────── 全局变量 ────────────────────────────

// retryBaseDelaysSeconds 前两次失败后的基础退避秒数。Python: retry.py:17 _BASE_DELAYS_SECONDS
var retryBaseDelaysSeconds = [2]time.Duration{time.Second, 2 * time.Second}

// retrySafeLabelPattern 安全标签正则。Python: retry.py:20 _SAFE_LABEL
var retrySafeLabelPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// retryReasonKinds 可重试原因全集。Python: retry.py:21-34 _REASON_KINDS
var retryReasonKinds = map[string]bool{
	"connection":     true,
	"timeout":        true,
	"http_408":       true,
	"http_429":       true,
	"http_5xx":       true,
	"cli_transient":  true,
	"file_busy":      true,
	"file_changed":   true,
	"empty_response": true,
	"invalid_json":   true,
}

// connectionErrnoSet 连接类瞬态 errno 集合（aiohttp.ClientConnectionError 等价面）。
var connectionErrnoSet = map[syscall.Errno]bool{
	syscall.ECONNREFUSED:  true,
	syscall.ECONNRESET:    true,
	syscall.ECONNABORTED:  true,
	syscall.EHOSTUNREACH:  true,
	syscall.ENETUNREACH:   true,
	syscall.ENETRESET:     true,
	syscall.ENOTCONN:      true,
	syscall.EPIPE:         true,
	syscall.ENETDOWN:      true,
	syscall.EADDRNOTAVAIL: true,
}

// retrySleep 睡眠函数缝（asyncio.sleep 等价；测试注入即时返回）。
var retrySleep = func(delay time.Duration) { time.Sleep(delay) }

// ──────────────────────────── 导出函数 ────────────────────────────

// RootProviderError 返回最深一层的 provider 错误但不暴露其消息内容。
// Python: retry.py:49-60 root_provider_error（__cause__ 链下钻 + 防环）
func RootProviderError(err error) error {
	current := err
	seen := map[error]bool{}
	for !seen[current] {
		seen[current] = true
		unwrapped := errors.Unwrap(current)
		if unwrapped == nil {
			break
		}
		current = unwrapped
	}
	return current
}

// RetryReasonFromHTTPStatus 返回单个 HTTP 状态码对应的安全重试原因。
// Python: retry.py:63-71 retry_reason_from_http_status
func RetryReasonFromHTTPStatus(status int) string {
	if status == 408 {
		return "http_408"
	}
	if status == 429 {
		return "http_429"
	}
	if status >= 500 && status <= 599 {
		return "http_5xx"
	}
	return ""
}

// ClassifyTransportError 归类可重试的传输失败但不暴露其细节。
// Python: retry.py:74-84 classify_transport_error
// aiohttp 分类 → Go 等价：net.Error 超时 / httpStatusError 状态 / 连接类 errno。
func ClassifyTransportError(err error) string {
	root := RootProviderError(err)
	var netErr net.Error
	if errors.As(root, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	if errors.Is(root, context.DeadlineExceeded) {
		return "timeout"
	}
	var statusErr *httpStatusError
	if errors.As(root, &statusErr) {
		return RetryReasonFromHTTPStatus(statusErr.status)
	}
	var errno syscall.Errno
	if errors.As(root, &errno) && connectionErrnoSet[errno] {
		return "connection"
	}
	return ""
}

// ClassifyFileError 仅归类瞬态的文件共享与并发修改失败。
// Python: retry.py:87-99 classify_file_error
func ClassifyFileError(err error) string {
	root := RootProviderError(err)
	var errno syscall.Errno
	if !errors.As(root, &errno) {
		return ""
	}
	if errno == retryFileChangedErrno {
		return "file_changed"
	}
	// Python: getattr(root, "winerror", None) in {32, 33}（Windows 共享冲突/锁定）
	if winerrorFileBusy(errno) {
		return "file_busy"
	}
	if errno == syscall.EAGAIN || errno == syscall.EBUSY || errno == syscall.ETXTBSY {
		return "file_busy"
	}
	return ""
}

// ClassifyPayloadError 归类空载荷或暂时不可解码的载荷。
// Python: retry.py:102-109 classify_payload_error
func ClassifyPayloadError(err error) string {
	root := RootProviderError(err)
	if errors.Is(root, io.EOF) {
		return "empty_response"
	}
	var syntaxErr *json.SyntaxError
	if errors.As(root, &syntaxErr) {
		return "invalid_json"
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(root, &typeErr) {
		return "invalid_json"
	}
	// JSON 语法接口兜底（覆盖 Syntax() 形态的解码错误）
	var syntaxIface interface{ Syntax() bool }
	if errors.As(root, &syntaxIface) {
		return "invalid_json"
	}
	return ""
}

// IsCandidateReadError 仅归类 provider 已收口到单个候选读取的错误。
// Python: retry.py:112-127 is_candidate_read_error
func IsCandidateReadError(err error) bool {
	root := RootProviderError(err)
	var statusErr *httpStatusError
	if errors.As(root, &statusErr) {
		if statusErr.status == 401 || statusErr.status == 403 {
			return false
		}
		return statusErr.status == 404 || statusErr.status == 408 ||
			statusErr.status == 410 || statusErr.status == 429 ||
			(statusErr.status >= 500 && statusErr.status <= 599)
	}
	var netErr net.Error
	if errors.As(root, &netErr) && netErr.Timeout() {
		return true
	}
	if errors.Is(root, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(root, io.EOF) {
		return true
	}
	var syntaxErr *json.SyntaxError
	if errors.As(root, &syntaxErr) {
		return true
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(root, &typeErr) {
		return true
	}
	var numErr *strconv.NumError
	if errors.As(root, &numErr) {
		return true
	}
	return false
}

// RetryProviderRead 以固定的 PersonalContext 重试预算运行一次 provider 读取。
// Python: retry.py:161-197 retry_provider_read（泛型化：async def + Awaitable → 回调 + T 返回）
func RetryProviderRead[T any](operation func() (T, error), opts RetryReadOptions) (T, error) {
	var zero T
	lastReason := ""
	for attempt := 1; attempt <= retryMaxAttempts; attempt++ {
		result, err := operation()
		if err != nil {
			reason := opts.Classify(err)
			if !retryReasonKinds[reason] {
				return zero, err
			}
			lastReason = reason
			if attempt == retryMaxAttempts {
				emitRetryEvent(opts.Provider, opts.OperationName, attempt, reason, "exhausted")
				return zero, err
			}
			emitRetryEvent(opts.Provider, opts.OperationName, attempt, reason, "retrying")
			retrySleep(retryBaseDelaysSeconds[attempt-1] + jitterSeconds())
			continue
		}
		if lastReason != "" {
			emitRetryEvent(opts.Provider, opts.OperationName, attempt, lastReason, "recovered")
		}
		return result, nil
	}
	// Python: raise AssertionError("retry loop is unreachable")
	panic("retry loop is unreachable")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// jitterSeconds 随机抖动时长。Python: retry.py:45-46 _jitter_seconds
func jitterSeconds() time.Duration {
	return time.Duration(rand.Float64() * float64(retryMaxJitterSeconds))
}

// retrySafeLabelFor 日志标签白名单化。Python: retry.py:130-132 _safe_label
func retrySafeLabelFor(value string) string {
	if retrySafeLabelPattern.MatchString(value) {
		return value
	}
	return "invalid"
}

// emitRetryEvent 记录 provider 读取重试事件（恢复=Info，其余=Warn）。
// Python: retry.py:134-158 _emit_retry_event（logging extra → 结构化字段，规则 3.3）
func emitRetryEvent(provider, operation string, attempt int, reason, outcome string) {
	event := logger.Info(logger.ComponentAgentCore)
	if outcome != "recovered" {
		event = logger.Warn(logger.ComponentAgentCore)
	}
	event.
		Str("provider", retrySafeLabelFor(provider)).
		Str("operation", retrySafeLabelFor(operation)).
		Int("attempt", attempt).
		Int("max_attempts", retryMaxAttempts).
		Str("reason_kind", reason).
		Str("outcome", outcome).
		Msg("personal_context_provider_read_retry")
}
