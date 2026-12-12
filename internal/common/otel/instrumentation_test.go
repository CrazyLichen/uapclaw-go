package otel

import (
	"testing"

	"go.opentelemetry.io/otel"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// resetForTest 重置锁存与 env，保证用例隔离
func resetForTest(t *testing.T) {
	t.Helper()
	t.Setenv(EnvFlag, "")
	ResetGlobalHTTPInstrumentationForTests()
	t.Cleanup(func() {
		ResetGlobalHTTPInstrumentationForTests()
		otel.SetTracerProvider(nooptrace.NewTracerProvider())
	})
}

// TestResolveGlobalInstrumentFlag_环境变量优先 验证 env 覆盖 config 值
func TestResolveGlobalInstrumentFlag_环境变量优先(t *testing.T) {
	t.Setenv(EnvFlag, "0")
	if ResolveGlobalInstrumentFlag(true) {
		t.Fatal("env=0 应覆盖 config=true 返回 false")
	}
	t.Setenv(EnvFlag, "TRUE")
	if !ResolveGlobalInstrumentFlag(false) {
		t.Fatal("env=TRUE 应命中 truthy 闭集返回 true")
	}
}

// TestResolveGlobalInstrumentFlag_空值回落config 验证空白 env 与未设 env 回落 config
func TestResolveGlobalInstrumentFlag_空值回落config(t *testing.T) {
	t.Setenv(EnvFlag, "  ")
	if !ResolveGlobalInstrumentFlag(true) {
		t.Fatal("env 空白应回落 config=true")
	}
	t.Setenv(EnvFlag, "")
	if ResolveGlobalInstrumentFlag(false) {
		t.Fatal("env 未设应回落 config=false")
	}
}

// TestEnsureGlobalHTTPInstrumentation_无全局SDKProvider且无工厂时拒绝 验证降级路径
func TestEnsureGlobalHTTPInstrumentation_无全局SDKProvider且无工厂时拒绝(t *testing.T) {
	resetForTest(t)
	otel.SetTracerProvider(nooptrace.NewTracerProvider()) // 非 SDK provider，等价 Python 无全局 TracerProvider
	if EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("无 provider 无 factory 应返回 false")
	}
	if Instrumented() {
		t.Fatal("失败路径不应置位 instrumented")
	}
}

// TestEnsureGlobalHTTPInstrumentation_工厂建Provider后置位 验证工厂路径与锁存幂等
func TestEnsureGlobalHTTPInstrumentation_工厂建Provider后置位(t *testing.T) {
	resetForTest(t)
	ok := EnsureGlobalHTTPInstrumentation(func() *sdktrace.TracerProvider {
		return sdktrace.NewTracerProvider()
	})
	if !ok {
		t.Fatal("工厂路径应返回 true")
	}
	if !Instrumented() {
		t.Fatal("成功后应置位")
	}
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("锁存后重复调用应直接返回 true")
	}
}

// TestEnsureGlobalHTTPInstrumentation_已有全局SDKProvider直接置位 验证 provider 前置已满足时免工厂
func TestEnsureGlobalHTTPInstrumentation_已有全局SDKProvider直接置位(t *testing.T) {
	resetForTest(t)
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("已有全局 SDK provider 应直接置位")
	}
}

// TestResetGlobalHTTPInstrumentationForTests_重置后可重新ensure 验证测试复位语义
func TestResetGlobalHTTPInstrumentationForTests_重置后可重新ensure(t *testing.T) {
	resetForTest(t)
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("首次 ensure 应成功")
	}
	ResetGlobalHTTPInstrumentationForTests()
	if Instrumented() {
		t.Fatal("reset 后应清除锁存")
	}
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("reset 后应可重新 ensure")
	}
}
