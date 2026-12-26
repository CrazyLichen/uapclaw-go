package personal_context

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"
)

// disableRetrySleep 关闭重试退避睡眠（Python _sleep 打桩同款测试缝，非生产行为）。
func disableRetrySleep(t *testing.T) {
	t.Helper()
	origin := retrySleep
	retrySleep = func(time.Duration) {}
	t.Cleanup(func() { retrySleep = origin })
}

// ──────────────────────────── 根因穿透 ────────────────────────────

// TestRootProviderError_穿透因果链 测试 RootProviderError 返回最深一层 error。
func TestRootProviderError_穿透因果链(t *testing.T) {
	deepest := errors.New("deepest")
	root := fmt.Errorf("root cause: %w", deepest)
	wrapped := fmt.Errorf("outer: %w", root)
	if got := RootProviderError(wrapped); got != deepest {
		t.Fatalf("期望最深 error，got %v", got)
	}
	if got := RootProviderError(deepest); got != deepest {
		t.Fatalf("单层 error 原样返回，got %v", got)
	}
}

// ──────────────────────────── HTTP 状态分类 ────────────────────────────

// TestRetryReasonFromHTTPStatus_分类 测试各状态码归类。
func TestRetryReasonFromHTTPStatus_分类(t *testing.T) {
	cases := map[int]string{
		408: "http_408",
		429: "http_429",
		500: "http_5xx",
		503: "http_5xx",
		599: "http_5xx",
		404: "",
		401: "",
		200: "",
	}
	for status, want := range cases {
		if got := RetryReasonFromHTTPStatus(status); got != want {
			t.Fatalf("status=%d got %q want %q", status, got, want)
		}
	}
}

// ──────────────────────────── 传输错误分类 ────────────────────────────

// TestClassifyTransportError_分类 测试超时/连接/HTTP 三类归因。
func TestClassifyTransportError_分类(t *testing.T) {
	// timeout：根因是超时错误
	if got := ClassifyTransportError(fmt.Errorf("wrap: %w", errTimeoutStub())); got != "timeout" {
		t.Fatalf("超时归因: got %q", got)
	}
	// HTTP 状态
	if got := ClassifyTransportError(&httpStatusError{status: 429, err: errors.New("too many")}); got != "http_429" {
		t.Fatalf("HTTP 归因: got %q", got)
	}
	// 连接类
	if got := ClassifyTransportError(fmt.Errorf("dial: %w", syscall.ECONNREFUSED)); got != "connection" {
		t.Fatalf("连接归因: got %q", got)
	}
	// 其他 → nil
	if got := ClassifyTransportError(errors.New("plain")); got != "" {
		t.Fatalf("普通错误不可重试: got %q", got)
	}
}

// ──────────────────────────── 文件错误分类 ────────────────────────────

// TestClassifyFileError_仅瞬态 测试 ESTALE/file_busy 与不可重试分界。
func TestClassifyFileError_仅瞬态(t *testing.T) {
	if got := ClassifyFileError(fmt.Errorf("io: %w", syscall.ESTALE)); got != "file_changed" {
		t.Fatalf("ESTALE: got %q", got)
	}
	if got := ClassifyFileError(fmt.Errorf("io: %w", syscall.EAGAIN)); got != "file_busy" {
		t.Fatalf("EAGAIN: got %q", got)
	}
	if got := ClassifyFileError(fmt.Errorf("io: %w", syscall.EBUSY)); got != "file_busy" {
		t.Fatalf("EBUSY: got %q", got)
	}
	if got := ClassifyFileError(errors.New("permission denied")); got != "" {
		t.Fatalf("普通错误: got %q", got)
	}
	if got := ClassifyFileError(fmt.Errorf("io: %w", syscall.ENOENT)); got != "" {
		t.Fatalf("ENOENT 不可重试: got %q", got)
	}
}

// ──────────────────────────── 载荷错误分类 ────────────────────────────

// TestClassifyPayloadError_分类 测试空响应/坏 JSON 归因。
func TestClassifyPayloadError_分类(t *testing.T) {
	if got := ClassifyPayloadError(fmt.Errorf("wrap: %w", io.EOF)); got != "empty_response" {
		t.Fatalf("EOF: got %q", got)
	}
	if got := ClassifyPayloadError(fmt.Errorf("wrap: %w", &syntaxErrStub{})); got != "invalid_json" {
		t.Fatalf("坏 JSON: got %q", got)
	}
	if got := ClassifyPayloadError(errors.New("plain")); got != "" {
		t.Fatalf("普通错误: got %q", got)
	}
}

// ──────────────────────────── 候选读取错误 ────────────────────────────

// TestIsCandidateReadError_分界 测试 401/403 不重试与瞬态码重试。
func TestIsCandidateReadError_分界(t *testing.T) {
	if IsCandidateReadError(&httpStatusError{status: 401, err: errors.New("auth")}) {
		t.Fatal("401 不应重试")
	}
	if IsCandidateReadError(&httpStatusError{status: 403, err: errors.New("forbid")}) {
		t.Fatal("403 不应重试")
	}
	for _, status := range []int{404, 408, 410, 429, 500, 599} {
		if !IsCandidateReadError(&httpStatusError{status: status, err: errors.New("x")}) {
			t.Fatalf("%d 应可重试", status)
		}
	}
	if !IsCandidateReadError(fmt.Errorf("wrap: %w", io.EOF)) {
		t.Fatal("EOF 应可重试")
	}
	if IsCandidateReadError(errors.New("plain")) {
		t.Fatal("普通错误不应重试")
	}
}

// ──────────────────────────── 重试预算 ────────────────────────────

// TestRetryProviderRead_重试后恢复 测试三次预算内恢复并记录 recovered 事件。
func TestRetryProviderRead_重试后恢复(t *testing.T) {
	disableRetrySleep(t)
	attempts := 0
	got, err := RetryProviderRead(func() (int, error) {
		attempts++
		if attempts < 3 {
			return 0, fmt.Errorf("dial: %w", syscall.ECONNREFUSED)
		}
		return 42, nil
	}, RetryReadOptions{Provider: "local_files", OperationName: "directory_scan", Classify: ClassifyTransportError})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if attempts != 3 || got != 42 {
		t.Fatalf("attempts=%d got=%d", attempts, got)
	}
}

// TestRetryProviderRead_耗尽 测试三次全败后以最后原因耗尽。
func TestRetryProviderRead_耗尽(t *testing.T) {
	disableRetrySleep(t)
	attempts := 0
	_, err := RetryProviderRead(func() (int, error) {
		attempts++
		return 0, fmt.Errorf("io: %w", syscall.EBUSY)
	}, RetryReadOptions{Provider: "local_files", OperationName: "file_read", Classify: ClassifyFileError})
	if err == nil {
		t.Fatal("耗尽应返回错误")
	}
	if attempts != retryMaxAttempts {
		t.Fatalf("attempts=%d", attempts)
	}
}

// TestRetryProviderRead_不可重试立即抛 测试分类 nil 不重试。
func TestRetryProviderRead_不可重试立即抛(t *testing.T) {
	disableRetrySleep(t)
	attempts := 0
	_, _ = RetryProviderRead(func() (int, error) {
		attempts++
		return 0, errors.New("permission denied")
	}, RetryReadOptions{Provider: "p", OperationName: "op", Classify: ClassifyFileError})
	if attempts != 1 {
		t.Fatalf("不可重试错误不应重试: attempts=%d", attempts)
	}
}

// ──────────────────────────── 安全标签 ────────────────────────────

// TestRetrySafeLabelFor_非法回退 测试标签白名单。
func TestRetrySafeLabelFor_非法回退(t *testing.T) {
	if got := retrySafeLabelFor("local_files"); got != "local_files" {
		t.Fatalf("合法标签: %q", got)
	}
	if got := retrySafeLabelFor("Bad Label!"); got != "invalid" {
		t.Fatalf("非法标签应回退 invalid: %q", got)
	}
	if got := retrySafeLabelFor(strings.Repeat("a", 65)); got != "invalid" {
		t.Fatalf("超长标签应回退 invalid: %q", got)
	}
}

// ──────────────────────────── 测试桩 ────────────────────────────

// errTimeoutStub 超时错误桩。
func errTimeoutStub() error { return stubTimeoutErr{} }

// stubTimeoutErr 满足 net.Error 接口的超时错误桩。
type stubTimeoutErr struct{}

func (stubTimeoutErr) Error() string   { return "i/o timeout" }
func (stubTimeoutErr) Timeout() bool   { return true }
func (stubTimeoutErr) Temporary() bool { return true }

// syntaxErrStub JSON 语法错误桩。
type syntaxErrStub struct{}

func (syntaxErrStub) Error() string { return "invalid character 'x'" }
func (syntaxErrStub) Syntax() bool  { return true }
