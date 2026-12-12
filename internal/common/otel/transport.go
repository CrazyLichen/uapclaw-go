package otel

import (
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	autoprop "go.opentelemetry.io/contrib/propagators/autoprop"
	"go.opentelemetry.io/otel"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// WrapTransport 包装出站 transport：埋点就绪时注入 otelhttp 传播 traceparent
// （W3C Trace Context），否则原样返回。构造期收敛的统一入口（偏差 D-1）。
// Python: patch httpx/requests/aiohttp instrumentor 的 Go 等价形态。
func WrapTransport(rt http.RoundTripper) http.RoundTripper {
	if !Instrumented() {
		return rt
	}
	base := rt
	if base == nil {
		base = http.DefaultTransport
	}
	return otelhttp.NewTransport(base)
}

// NewHTTPClient 构造出站 HTTP 客户端，Transport 经 WrapTransport 包装。
// timeout<=0 时使用系统默认（不设 Timeout 字段）。
func NewHTTPClient(timeout time.Duration) *http.Client {
	c := &http.Client{Transport: WrapTransport(http.DefaultTransport)}
	if timeout > 0 {
		c.Timeout = timeout
	}
	return c
}

// HTTPHandler 包装入站 handler：埋点就绪时经 otelhttp 提取 W3C traceparent
// 续调用方 trace（偏差 D-2：显式包装替代 patch FastAPI.__init__），否则直通。
// 包装 handler 首次就绪请求时懒构造（once 闭包局部，互不串台），
// 兼容"server 先启动、观测后初始化"的时序。
func HTTPHandler(h http.Handler, operation string) http.Handler {
	var (
		once    sync.Once
		wrapped http.Handler
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Instrumented() {
			once.Do(func() {
				wrapped = otelhttp.NewHandler(h, operation)
			})
			wrapped.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ensureW3CPropagator 设置全局传播器，对齐 Python opentelemetry 库默认语义。
// Python: 库出厂默认 tracecontext,baggage 组合；Go otel 默认 noop 须显式设置。
// autoprop 行为一比一对齐 Python：读 OTEL_PROPAGATORS env 选择传播器组合，
// env 未设时回落 tracecontext,baggage（与 Python 库默认一致）。
func ensureW3CPropagator() {
	otel.SetTextMapPropagator(autoprop.NewTextMapPropagator())
}
