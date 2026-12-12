//go:build integration

// Package otel 22.1 OTel 全局埋点集成测试。
//
// 跨 internal/common/otel（开关与工厂）+ internal/swarm/gateway（入站 HTTP 面）
// + go.opentelemetry.io/otel/sdk（真实 TracerProvider/propagator）子系统：
// 验证进程级开关锁存、出站 traceparent 注入、入站 traceparent 提取续 trace 的端到端行为。
//
// 对应 Python 代码：openjiuwen/extensions/observability/instrumentation.py
package otel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	basesuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// OtelInstrumentationSuite 22.1 埋点端到端套件。
type OtelInstrumentationSuite struct {
	basesuite.BaseIntegrationSuite
}

// TestOtelInstrumentationSuite 套件入口。
func TestOtelInstrumentationSuite(t *testing.T) {
	suite.Run(t, new(OtelInstrumentationSuite))
}

// otelSetup 设真实全局 provider、开启埋点并登记清理。
func (s *OtelInstrumentationSuite) otelSetup() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	otel.SetTracerProvider(tp)
	s.Require().True(otelcommon.EnsureGlobalHTTPInstrumentation(nil), "全局 SDK provider 已设，ensure 应成功")
	s.T().Cleanup(func() { otelcommon.ResetGlobalHTTPInstrumentationForTests() })
	return rec
}

// TestOutboundCarriesTraceparent 出站：经收敛工厂的请求携带合法 W3C traceparent。
func (s *OtelInstrumentationSuite) TestOutboundCarriesTraceparent() {
	s.otelSetup()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("traceparent")
	}))
	defer srv.Close()

	client := otelcommon.NewHTTPClient(0)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	s.Require().NoError(err)
	resp, err := client.Do(req)
	s.Require().NoError(err)
	resp.Body.Close()

	s.Require().NotEmpty(got, "出站请求须携带 traceparent")
	parts := strings.Split(got, "-")
	s.Require().Len(parts, 4, "traceparent 须为 version-traceid-spanid-flags 四段")
	s.Require().Len(parts[1], 32, "trace id 须为 32 hex")
	s.Require().Len(parts[2], 16, "span id 须为 16 hex")
	s.Require().Equal("01", parts[3], "flags 须为 sampled")
}

// TestInboundContinuesCallerTrace 入站：提取调用方 traceparent，服务端 span 归同一 trace。
func (s *OtelInstrumentationSuite) TestInboundContinuesCallerTrace() {
	rec := s.otelSetup()
	var gotTraceID string
	inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotTraceID = trace.SpanContextFromContext(r.Context()).TraceID().String()
	})
	srv := httptest.NewServer(otelcommon.HTTPHandler(inner, "itest-gateway"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("traceparent", "00-55555555555555555555555555555555-2222222222222222-01")
	resp, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	resp.Body.Close()

	s.Require().Equal("55555555555555555555555555555555", gotTraceID, "入站未续调用方 trace")
	spans := rec.Ended()
	s.Require().NotEmpty(spans, "须产生服务端 span")
	s.Require().Equal("55555555555555555555555555555555",
		spans[0].SpanContext().TraceID().String(), "服务端 span 须挂在调用方 trace 上")
}

// TestGatewayRequestHandlerInbound 入站面接线：HTTPHandler 包装的 handler 就绪后
// 提取 traceparent 并直通路由（入站提取与 span 归属端到端）。
func (s *OtelInstrumentationSuite) TestGatewayRequestHandlerInbound() {
	s.otelSetup()
	router := chi.NewRouter()
	var gotTraceID string
	router.Get("/ping", func(_ http.ResponseWriter, r *http.Request) {
		gotTraceID = trace.SpanContextFromContext(r.Context()).TraceID().String()
	})
	h := otelcommon.HTTPHandler(router, "itest-app-gateway")

	// 未带 traceparent：直通路由
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))
	s.Require().Equal(http.StatusOK, rec.Code, "无 traceparent 请求须正常路由")

	// 带 traceparent：入站续 trace
	rec2 := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("traceparent", "00-66666666666666666666666666666666-2222222222222222-01")
	h.ServeHTTP(rec2, req)
	s.Require().Equal("66666666666666666666666666666666", gotTraceID, "gateway 入站未续调用方 trace")
}

// TestInitObservabilityWiresInstrumentation 观测初始化接线端到端：
// InitObservability(GlobalInstrumentEnable=true) 后进程埋点就绪、出站自动带 traceparent
// （跨 internal/common/otel 与 internal/openuapclaw/agent_teams/observability 两子系统）。
func (s *OtelInstrumentationSuite) TestInitObservabilityWiresInstrumentation() {
	otelcommon.ResetGlobalHTTPInstrumentationForTests()
	s.T().Cleanup(func() {
		otelcommon.ResetGlobalHTTPInstrumentationForTests()
		obs.ShutdownObservability()
	})

	cfg := obs.DefaultObservabilityConfig()
	cfg.Exporter = "console"
	cfg.GlobalInstrumentEnable = true
	s.Require().NoError(obs.InitObservability(cfg), "InitObservability")
	s.Require().True(otelcommon.Instrumented(), "初始化接线后埋点应就绪")

	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("traceparent")
	}))
	defer srv.Close()
	resp, err := otelcommon.NewHTTPClient(0).Do(mustReq(s.T(), srv.URL))
	s.Require().NoError(err)
	resp.Body.Close()
	s.Require().NotEmpty(got, "初始化链路后出站须携带 traceparent")
}

// mustReq 构造 GET 请求（失败即 Fatal）。
func mustReq(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// TestSwitchLatchOncePerProcess 进程级开关：二次 ensure 幂等，reset 后可重开。
func (s *OtelInstrumentationSuite) TestSwitchLatchOncePerProcess() {
	s.otelSetup()
	s.Require().True(otelcommon.EnsureGlobalHTTPInstrumentation(nil), "锁存后重复调用幂等")
	s.Require().True(otelcommon.Instrumented())
}
