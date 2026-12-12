package otel

import (
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

const logComponent = logger.ComponentCommon

// ──────────────────────────── 常量 ────────────────────────────

// EnvFlag 开关环境变量（覆盖 config 值，最高优先级）。
// Python: ENV_FLAG = "OPENJIUWEN_OTEL_GLOBAL_INSTRUMENT_ENABLE"（spec 偏差 D-3 改前缀）
const EnvFlag = "OPENUAPCLAW_OTEL_GLOBAL_INSTRUMENT_ENABLE"

// truthySet env 值真值闭集。
// Python: _TRUTHY = {"1", "true", "yes", "on"}
var truthySet = map[string]bool{"1": true, "true": true, "yes": true, "on": true}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// instrumentedMu 保护 instrumented 的锁存（Python: _lock）
	instrumentedMu sync.Mutex
	// instrumented 进程级一次性锁存（Python: _instrumented）
	instrumented bool
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveGlobalInstrumentFlag 合并 env 开关与配置值（env 优先）。
// Python: resolve_global_instrument_flag（instrumentation.py:63-69）
func ResolveGlobalInstrumentFlag(configValue bool) bool {
	raw := strings.TrimSpace(os.Getenv(EnvFlag))
	if raw != "" {
		return truthySet[strings.ToLower(raw)]
	}
	return configValue
}

// EnsureGlobalHTTPInstrumentation 进程级一次性启用埋点，先保证全局 SDK provider。
// 返回埋点是否（或已经）就绪。
// Python: ensure_global_http_instrumentation（instrumentation.py:72-100）+
// _ensure_sdk_provider（:103-123）。Go 无 patch 步骤（偏差 D-1），就绪即置位，
// 由 transport.go 的工厂在构造期查询就绪态。
func EnsureGlobalHTTPInstrumentation(providerFactory func() *sdktrace.TracerProvider) bool {
	instrumentedMu.Lock()
	defer instrumentedMu.Unlock()
	if instrumented {
		return true
	}
	if !ensureSDKProvider(providerFactory) {
		return false
	}
	// Python otel 默认 W3C 传播器；Go 默认 noop，须显式设置 traceparent 才能注入/提取
	ensureW3CPropagator()
	instrumented = true
	logger.Info(logComponent).Msg("otel: 全局 HTTP 埋点已启用")
	return true
}

// Instrumented 返回埋点是否已就绪（工厂构造期查询用）。
func Instrumented() bool {
	instrumentedMu.Lock()
	defer instrumentedMu.Unlock()
	return instrumented
}

// ResetGlobalHTTPInstrumentationForTests 重置锁存（仅测试隔离用）。
// Python: reset_global_http_instrumentation_for_tests（instrumentation.py:190）
func ResetGlobalHTTPInstrumentationForTests() {
	instrumentedMu.Lock()
	defer instrumentedMu.Unlock()
	instrumented = false
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ensureSDKProvider 保证全局 SDK TracerProvider 存在；无 factory 则拒绝。
// Python: _ensure_sdk_provider（instrumentation.py:103-123）
func ensureSDKProvider(providerFactory func() *sdktrace.TracerProvider) bool {
	current := otel.GetTracerProvider()
	if _, ok := current.(*sdktrace.TracerProvider); ok {
		return true
	}
	if providerFactory == nil {
		logger.Warn(logComponent).
			Msg("otel: 全局 HTTP 埋点跳过 - 无全局 SDK TracerProvider（需先启用观测或提供 provider 工厂）")
		return false
	}
	provider := providerFactory()
	if provider == nil {
		logger.Warn(logComponent).Msg("otel: 全局 HTTP 埋点 provider 工厂返回空")
		return false
	}
	otel.SetTracerProvider(provider)
	return true
}
