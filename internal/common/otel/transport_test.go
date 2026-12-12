package otel

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestWrapTransport_未启用时原样返回 验证埋点未就绪时零开销直通
func TestWrapTransport_未启用时原样返回(t *testing.T) {
	resetForTest(t)
	rt := http.RoundTripper(http.DefaultTransport)
	if WrapTransport(rt) != rt {
		t.Fatal("埋点未就绪时 WrapTransport 必须原样返回同一实例")
	}
}

// TestWrapTransport_启用后返回包装实例 验证就绪后注入 otelhttp transport
func TestWrapTransport_启用后返回包装实例(t *testing.T) {
	resetForTest(t)
	if !EnsureGlobalHTTPInstrumentation(func() *sdktrace.TracerProvider {
		return sdktrace.NewTracerProvider()
	}) {
		t.Fatal("预置 provider 失败")
	}
	rt := http.RoundTripper(http.DefaultTransport)
	if WrapTransport(rt) == rt {
		t.Fatal("就绪后应返回包装后的 transport")
	}
}

// TestNewHTTPClient_超时与Transport设置 验证工厂 client 字段
func TestNewHTTPClient_超时与Transport设置(t *testing.T) {
	resetForTest(t)
	c := NewHTTPClient(5_000_000_000)
	if c.Timeout != 5_000_000_000 {
		t.Fatal("超时未设置")
	}
	if c.Transport == nil {
		t.Fatal("Transport 必须非 nil（经 WrapTransport）")
	}
}

// TestHTTPHandler_启用后入站请求续同一trace 验证入站提取 traceparent 归同一 trace
func TestHTTPHandler_启用后入站请求续同一trace(t *testing.T) {
	resetForTest(t)
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	otel.SetTracerProvider(tp)
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("全局 SDK provider 已设，ensure 应成功")
	}

	var gotTraceID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spanCtx := trace.SpanContextFromContext(r.Context())
		gotTraceID = spanCtx.TraceID().String()
	})
	srv := httptest.NewServer(HTTPHandler(inner, "test-gateway"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("traceparent", "00-11111111111111111111111111111111-2222222222222222-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotTraceID != "11111111111111111111111111111111" {
		t.Fatalf("入站未续调用方 trace: got %s", gotTraceID)
	}
	if len(exp.Ended()) == 0 {
		t.Fatal("未产生服务端 span")
	}
}

// TestHTTPHandler_未启用时直通 验证未就绪时直通原始 handler
func TestHTTPHandler_未启用时直通(t *testing.T) {
	resetForTest(t)
	called := false
	h := HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}), "test-gateway")
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !called {
		t.Fatal("未启用时应直通原始 handler")
	}
}

// TestHTTPHandler_就绪前启动服务后初始化观测 兼容"server 先启动、观测后初始化"时序
func TestHTTPHandler_就绪前启动服务后初始化观测(t *testing.T) {
	resetForTest(t)
	var gotTraceID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spanCtx := trace.SpanContextFromContext(r.Context())
		gotTraceID = spanCtx.TraceID().String()
	})
	srv := httptest.NewServer(HTTPHandler(inner, "test-gateway"))
	defer srv.Close()

	// 先发一次（未就绪，应直通，无 trace 上下文）
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 再初始化观测后发带 traceparent 的请求
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	if !EnsureGlobalHTTPInstrumentation(nil) {
		t.Fatal("ensure 应成功")
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("traceparent", "00-33333333333333333333333333333333-2222222222222222-01")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if gotTraceID != "33333333333333333333333333333333" {
		t.Fatalf("观测后初始化应生效: got %s", gotTraceID)
	}
}
