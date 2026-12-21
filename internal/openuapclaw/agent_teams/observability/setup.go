package observability

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/semconv/v1.4.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/messager"
	exporters "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/exporters"
	langfuseproj "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/langfuseproj"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EventListenerRegistrar 事件监听注册接口，打破 observability → agent 循环依赖。
// TeamAgent 隐式实现此接口，AttachToTeamAgent / DetachFromTeamAgent 通过接口操作。
// Python: TeamAgent.add_event_listener / remove_event_listener
type EventListenerRegistrar interface {
	// AddEventListener 添加事件监听器，返回可移除的句柄
	AddEventListener(handler messager.MessagerHandler) *messager.EventListenerHandle
	// RemoveEventListener 移除事件监听器
	RemoveEventListener(handle *messager.EventListenerHandle)
}

// observabilityOptions 可观测性初始化选项。
type observabilityOptions struct {
	// spanExporterOverride span 导出器覆盖（测试用）
	spanExporterOverride sdktrace.SpanExporter
	// additionalSpanProcessors 附加挂载的 SpanProcessor（provider 构造时挂入）。
	// Python: init_observability(config, additional_span_processors=(...))——
	// demand.py:158 各 runtime 初始化时传入 (get_trajectory_span_processor(), ...)。
	// 由调用方（harness/observability 或 team 侧 ensure）显式传入，
	// 本包不得 import demand（demand→trajectory→本包构成环）。
	additionalSpanProcessors []sdktrace.SpanProcessor
}

// ──────────────────────────── 枚举 ────────────────────────────
// ObservabilityOption InitObservability 的函数选项。
type ObservabilityOption func(*observabilityOptions)

// ──────────────────────────── 常量 ────────────────────────────
const (
	// namespace 注册回调时使用的命名空间（用于注销）
	// Python: _NAMESPACE = "agent_teams.observability"
	namespace = "agent_teams.observability"
	// callbackTracerName Callback 层 tracer 名称
	// Python: _CALLBACK_TRACER_NAME
	callbackTracerName = "uapclaw.agent_teams.observability"
	// monitorTracerName Monitor 层 tracer 名称
	// Python: _MONITOR_TRACER_NAME
	monitorTracerName = "uapclaw.agent_teams.observability.monitor"
	// compressionTracerName 压缩观测桥 tracer 名
	// Python: provider.get_tracer("uapclaw.extensions.observability.context")
	compressionTracerName = "uapclaw.extensions.observability.context"
)

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// provider 全局 TracerProvider（由 InitObservability 设置）
	// Python: _provider: Optional[TracerProvider] = None
	provider trace.TracerProvider
	// callbackHandler 全局 OtelCallbackHandler（由 InitObservability 设置）
	// Python: _callback_handler: Optional[OtelCallbackHandler] = None
	callbackHandler *OtelCallbackHandler
	// monitorHandler 全局 OtelTeamMonitorHandler（由 InitObservability 设置）
	// Python: _monitor_handler: Optional[OtelTeamMonitorHandler] = None
	monitorHandler *OtelTeamMonitorHandler
	// compressionBridge 全局压缩观测桥（由 InitObservability 设置）
	// Python: runtime._context_compression_handler
	compressionBridge *ContextCompressionObservabilityBridge
	// monitorHandle AttachToTeamAgent 注册的事件监听句柄，用于 DetachFromTeamAgent 移除
	monitorHandle *messager.EventListenerHandle
	// registeredUnsubs 本次注册的注销动作清单，ShutdownObservability 逐条执行
	// Python: _registered: list[tuple[event, callback]]
	registeredUnsubs []func()
	// activeConfig 当前生效的可观测性配置（由 InitObservability 设置）
	// Python: extensions/observability/setup.py 的模块级 config（get_config() 返回值）
	activeConfig *ObservabilityConfig
)

// demandMu provider/配置访问锁（extensions demand 层查询用）。
var demandMu sync.Mutex

// ──────────────────────────── 导出函数 ────────────────────────────
// WithAdditionalSpanProcessors 附加挂载的 SpanProcessor 选项。
// Python: init_observability(config, additional_span_processors=(...))（demand.py:158 传入）。
// 调用方须传 demand.GetTrajectorySpanProcessor()（trajectory processor 单例）；
// 本包 import demand 会构成环（demand→trajectory→本包），故由调用方显式传入。
// 挂载前经 newSafeProcessor 包装并对齐 Python 的 same-instance 去重。
func WithAdditionalSpanProcessors(processors ...sdktrace.SpanProcessor) ObservabilityOption {
	return func(o *observabilityOptions) {
		o.additionalSpanProcessors = append(o.additionalSpanProcessors, processors...)
	}
}

// WithSpanExporterOverride 设置 span 导出器覆盖（测试用）。
// Python: init_observability(config, span_exporter_override=...)
func WithSpanExporterOverride(exporter sdktrace.SpanExporter) ObservabilityOption {
	return func(o *observabilityOptions) {
		o.spanExporterOverride = exporter
	}
}

// InitObservability 初始化 TracerProvider 并注册回调处理器。
// Python: init_observability(config, span_exporter_override=...)
func InitObservability(config *ObservabilityConfig, opts ...ObservabilityOption) error {
	o := &observabilityOptions{}
	for _, opt := range opts {
		opt(o)
	}

	// Python: if not config.enabled: return
	if !config.Enabled {
		logger.Info(logComponent).Msg("observabilitydisabled")
		return nil
	}
	activeConfig = config

	// Python: if _provider is not None: warning; return
	if provider != nil {
		logger.Warn(logComponent).Msg("observability initialized, skipped")
		return nil
	}

	// Python: resource = Resource.create({"service.name": config.service_name})
	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceNameKey.String(config.ServiceName)),
	)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to create OTel resource, using defaults")
		res = resource.Default()
	}

	// Python: sampler = ParentBased(root=TraceIdRatioBased(config.sample_rate))
	sampler := sdktrace.ParentBased(
		sdktrace.TraceIDRatioBased(config.SampleRate),
	)

	// Python: runtime.py:153-155 TracerProvider(resource=..., sampler=...,
	// span_limits=SpanLimits(max_attributes=config.max_attributes))——只覆写
	// 属性数上限，其余 span limits 取 SDK 默认。
	// 注意：WithRawSpanLimits 不做 ≤0 归一（0 会变成"属性全丢"而非默认值），
	// MaxAttributes ≤0（未配置/不限制）时保留 NewSpanLimits 的 SDK 默认，
	// 与旧 WithSpanLimits 的归一语义一致（WithRawSpanLimits 迁移 7376df3bb
	// 曾在此处引入属性全丢回归，CI 实证 llm span DroppedAttributes=10 →
	// 轨迹回放恒空）。
	spanLimits := sdktrace.NewSpanLimits()
	if config.MaxAttributes > 0 {
		spanLimits.AttributeCountLimit = config.MaxAttributes
	}
	tpOpts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
		sdktrace.WithRawSpanLimits(spanLimits),
	}

	// 构建导出器
	exporter, err := buildExporter(config, o.spanExporterOverride)
	if err != nil {
		return fmt.Errorf("构建 OTel 导出器失败: %w", err)
	}

	// Python: SimpleSpanProcessor 用于测试/Console，BatchSpanProcessor 用于生产
	if o.spanExporterOverride != nil || isConsoleExporter(config) {
		tpOpts = append(tpOpts, sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(exporter)))
	} else {
		tpOpts = append(tpOpts, sdktrace.WithSpanProcessor(sdktrace.NewBatchSpanProcessor(exporter)))
	}

	// Python: runtime.py:156 provider.add_span_processor(tracker)——ActiveSpanTracker
	// 随 provider 恒挂载（活动 span 跟踪，安全网 flush 依赖）。
	// Go 侧单例：先建/复用 tracker 再进 tpOpts（附加 processors 之前）。
	if activeSpanTracker == nil {
		activeSpanTracker = NewActiveSpanTracker()
	}
	tpOpts = append(tpOpts, sdktrace.WithSpanProcessor(activeSpanTracker))

	// Python: demand.py:158 把 (get_trajectory_span_processor(), get_span_record_processor())
	// 作为 additional_span_processors 传入，经 runtime._register_span_processors →
	// add_span_processor(SafeSpanProcessor(processor)) 挂进 provider；
	// existing is processor 同实例去重对齐 runtime.py:225-228。
	// Go: trajectory processor 在 demand 子包（引父包会环，Python 同包单例的
	// Go 等价拆分）；span record processor 单例在本包（GetSpanRecordProcessor）。
	additionalProcessors := append([]sdktrace.SpanProcessor{}, o.additionalSpanProcessors...)
	additionalProcessors = append(additionalProcessors, GetSpanRecordProcessor())
	mounted := map[sdktrace.SpanProcessor]bool{}
	for _, proc := range additionalProcessors {
		if proc == nil || mounted[proc] {
			continue
		}
		mounted[proc] = true
		tpOpts = append(tpOpts, sdktrace.WithSpanProcessor(newSafeProcessor(proc)))
	}

	tp := sdktrace.NewTracerProvider(tpOpts...)
	provider = tp

	// Python: 尝试设置全局 TracerProvider
	otel.SetTracerProvider(tp)

	// HTTP 埋点（traceparent 传播）须在全局 provider 设定之后：工厂在构造期
	// 绑定进程全局 provider。Python: runtime.py:195 resolve + ensure。
	if otelcommon.ResolveGlobalInstrumentFlag(config.GlobalInstrumentEnable) {
		otelcommon.EnsureGlobalHTTPInstrumentation(nil)
	}

	// Python: _callback_handler = OtelCallbackHandler(config, tracer=...)
	callbackHandler = NewOtelCallbackHandler(config, tp.Tracer(callbackTracerName))
	// Python: _monitor_handler = OtelTeamMonitorHandler(config, tracer=...)
	monitorHandler = NewOtelTeamMonitorHandler(config, tp.Tracer(monitorTracerName))
	// Python: context_compression_handler = ContextCompressionObservabilityBridge(
	//     tracer=provider.get_tracer("uapclaw.extensions.observability.context"),
	//     window_messages=callback_handler.context_window_messages)
	compressionBridge = NewContextCompressionObservabilityBridge(
		tp.Tracer(compressionTracerName), callbackHandler.ContextWindowMessages)

	// Python: _register_callbacks(_callback_pairs(callback_handler, context_compression_handler))
	wireCallbackHandlers(callbackHandler)

	logger.Info(logComponent).Str("service_name", config.ServiceName).
		Str("exporter", config.Exporter).
		Float64("sample_rate", config.SampleRate).
		Msg("observability initialized")

	return nil
}

// ShutdownObservability 注销回调、flush span、重置全局状态。
// Python: shutdown_observability()
func ShutdownObservability() {
	// M-23: 逐个注销自己注册的回调，对齐 Python 的
	// `for event, cb in _registered: framework.unregister_sync(event, cb)`。
	// 不使用 UnregisterNamespace——那会清空整个命名空间，误杀他人注册的回调。
	for _, off := range registeredUnsubs {
		off()
	}
	registeredUnsubs = nil

	// 退出前收口仍未结束的 team/task span。
	// Python 无对应实现（直接丢弃 handler，未 End 的 span 被 SDK 静默丢弃）；
	// Go 侧加固：必须在 tp.Shutdown 之前 End，否则 span 来不及进入导出队列。
	// Python: 无（Go 侧加固）
	if monitorHandler != nil {
		monitorHandler.CloseAllSpans()
	}

	// Python: if _provider is not None: _provider.shutdown()
	if tp, ok := provider.(*sdktrace.TracerProvider); ok && tp != nil {
		if err := tp.Shutdown(context.Background()); err != nil {
			logger.Warn(logComponent).Err(err).Msg("OTel provider  close failed")
		}
	}

	// Python: reset_all() — 重置所有活跃 OtelSpanState，确保测试隔离
	ResetAllSpanStates()

	provider = nil
	callbackHandler = nil
	compressionBridge = nil
	monitorHandler = nil
	monitorHandle = nil
	activeConfig = nil

	logger.Info(logComponent).Msg("observability closed")
}

// GetTracer 返回绑定到当前可观测性 provider 的 tracer。
// Python: get_tracer(name)
//
// 如果 InitObservability 尚未调用，回退到全局 TracerProvider。
func GetTracer(name string) trace.Tracer {
	if provider != nil {
		return provider.Tracer(name)
	}
	return otel.GetTracerProvider().Tracer(name)
}

// AttachToTeamAgent 在 TeamAgent 上注册 Monitor handler。
// Python: attach_to_team_agent(team_agent)
func AttachToTeamAgent(teamAgent EventListenerRegistrar) {
	if monitorHandler == nil {
		logger.Warn(logComponent).Msg("attach_to_team_agent called before init_observability")
		return
	}
	// Python: team_agent.add_event_listener(_monitor_handler)
	// OtelTeamMonitorHandler.HandleEvent 签名与 MessagerHandler 兼容
	handler := messager.MessagerHandler(monitorHandler.HandleEvent)
	monitorHandle = teamAgent.AddEventListener(handler)
	logger.Info(logComponent).Msg("attach_to_team_agent registered monitor handler")
}

// DetachFromTeamAgent 反向操作 attach_to_team_agent。
// Python: detach_from_team_agent(team_agent)
func DetachFromTeamAgent(teamAgent EventListenerRegistrar) {
	if monitorHandler == nil {
		return
	}
	// Python: team_agent.remove_event_listener(_monitor_handler)
	if monitorHandle != nil {
		teamAgent.RemoveEventListener(monitorHandle)
		monitorHandle = nil
		logger.Info(logComponent).Msg("detach_from_team_agent removed monitor handler")
	} else {
		logger.Warn(logComponent).Msg("detach_from_team_agent: no registered monitor handle")
	}
}

// ParseOTLPEndpoint 将 endpoint 拆为 host:port / URL 路径 / 是否明文。
// 背景：默认配置是 "http://localhost:4317"（完整 URL，对齐 Python），
// 而 Go 的 otlp exporter（v1.20）WithEndpoint 只接受 host:port。
// 无 scheme 时按明文处理（对齐 Python grpc 分支的 insecure=True 默认）。
func ParseOTLPEndpoint(endpoint string) (hostPort, urlPath string, insecure bool) {
	raw := strings.TrimSpace(endpoint)
	insecure = true
	if idx := strings.Index(raw, "://"); idx >= 0 {
		scheme := strings.ToLower(raw[:idx])
		raw = raw[idx+3:]
		insecure = scheme != "https"
	}
	if idx := strings.Index(raw, "/"); idx >= 0 {
		urlPath = raw[idx:]
		raw = raw[:idx]
	}
	return raw, urlPath, insecure
}

// IsObservabilityInitialized 报告可观测性运行时是否已初始化。
// Python: extensions/observability/setup.py is_initialized()（⤴️15.11/22.1 最小面）
func IsObservabilityInitialized() bool {
	return provider != nil && activeConfig != nil
}

// GetObservabilityConfig 返回当前生效的可观测性配置，未初始化返回 nil。
// Python: extensions/observability/setup.py get_config()（⤴️15.11/22.1 最小面）
func GetObservabilityConfig() *ObservabilityConfig {
	return activeConfig
}

// IsInitialized 共享 provider 是否已初始化。
func IsInitialized() bool {
	return ProviderInitialized()
}

// GetConfig 当前生效的共享观测配置。
func GetConfig() *ObservabilityConfig {
	return ActiveConfig()
}

// ProviderInitialized 共享 provider 是否已初始化（extensions demand 层查询用）。
func ProviderInitialized() bool {
	demandMu.Lock()
	defer demandMu.Unlock()
	return provider != nil
}

// ActiveConfig 当前生效的共享观测配置（extensions demand 层读取用）。
func ActiveConfig() *ObservabilityConfig {
	demandMu.Lock()
	defer demandMu.Unlock()
	return activeConfig
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// wireCallbackHandlers 注册 10 个回调到 CallbackFramework。
// Python: _wire_callback_handlers(handler)
func wireCallbackHandlers(handler *OtelCallbackHandler) {
	fw := getCallbackFramework()
	if fw == nil {
		logger.Warn(logComponent).Msg("CallbackFramework unavailable, skipping callback registration")
		return
	}
	ns := cb.WithNamespace(namespace)
	// M-23: 注册与注销在同一行上下文，避免"注册了忘注销"或"注销多了"的漂移。
	track := func(off func()) { registeredUnsubs = append(registeredUnsubs, off) }

	// Python runtime.py:292-321 _callback_pairs 的注册表（21 对）。

	// LLM 回调
	// Python: LLMCallEvents.LLM_INVOKE_INPUT → handler.on_llm_invoke_input
	fw.OnLLM(cb.LLMInvokeInput, handler.OnLLMInvokeInput, ns)
	track(func() { fw.OffLLM(cb.LLMInvokeInput, handler.OnLLMInvokeInput) })
	// Python: LLM_INVOKE_INPUT / LLM_STREAM_INPUT → context_compression_handler.on_llm_request_input
	if compressionBridge != nil {
		fw.OnLLM(cb.LLMInvokeInput, compressionBridge.OnLLMRequestInput, ns)
		track(func() { fw.OffLLM(cb.LLMInvokeInput, compressionBridge.OnLLMRequestInput) })
	}
	fw.OnLLM(cb.LLMStreamInput, handler.OnLLMStreamInput, ns)
	track(func() { fw.OffLLM(cb.LLMStreamInput, handler.OnLLMStreamInput) })
	if compressionBridge != nil {
		fw.OnLLM(cb.LLMStreamInput, compressionBridge.OnLLMRequestInput, ns)
		track(func() { fw.OffLLM(cb.LLMStreamInput, compressionBridge.OnLLMRequestInput) })
	}
	// Python: LLM_INPUT → handler.on_llm_input
	fw.OnLLM(cb.LLMInput, handler.OnLLMInput, ns)
	track(func() { fw.OffLLM(cb.LLMInput, handler.OnLLMInput) })
	// Python: LLM_RESPONSE_STARTED → handler.on_llm_response_started
	fw.OnLLM(cb.LLMResponseStarted, handler.OnLLMResponseStarted, ns)
	track(func() { fw.OffLLM(cb.LLMResponseStarted, handler.OnLLMResponseStarted) })
	// Python: LLM_ROUTE / LLM_ROUTE_ATTEMPT → handler.on_llm_route。
	// Go 侧两个事件经 intellirouter 桥以 TriggerCustom（事件字符串键）分发，
	// 与 Python 的 LLM 事件注册表不同通道——经 OnCustom 注册（偏差登记 spec §4）。
	fw.OnCustom(string(cb.LLMRoute), handler.OnLLMRoute, ns)
	track(func() { fw.OffCustom(string(cb.LLMRoute), handler.OnLLMRoute) })
	fw.OnCustom(string(cb.LLMRouteAttempt), handler.OnLLMRoute, ns)
	track(func() { fw.OffCustom(string(cb.LLMRouteAttempt), handler.OnLLMRoute) })
	fw.OnLLM(cb.LLMStreamOutput, handler.OnLLMStreamOutput, ns)
	track(func() { fw.OffLLM(cb.LLMStreamOutput, handler.OnLLMStreamOutput) })
	// Python: LLM_STREAM_COMPLETED → handler.on_llm_stream_completed
	fw.OnLLM(cb.LLMStreamCompleted, handler.OnLLMStreamCompleted, ns)
	track(func() { fw.OffLLM(cb.LLMStreamCompleted, handler.OnLLMStreamCompleted) })
	fw.OnLLM(cb.LLMInvokeOutput, handler.OnLLMInvokeOutput, ns)
	track(func() { fw.OffLLM(cb.LLMInvokeOutput, handler.OnLLMInvokeOutput) })
	// Python: LLM_OUTPUT → handler.on_llm_output
	fw.OnLLM(cb.LLMOutput, handler.OnLLMOutput, ns)
	track(func() { fw.OffLLM(cb.LLMOutput, handler.OnLLMOutput) })
	fw.OnLLM(cb.LLMCallError, handler.OnLLMCallError, ns)
	track(func() { fw.OffLLM(cb.LLMCallError, handler.OnLLMCallError) })

	// Tool 回调（3 个）
	// Python: ToolCallEvents.TOOL_CALL_STARTED → handler.on_tool_call_started
	fw.OnTool(cb.ToolCallStarted, handler.OnToolCallStarted, ns)
	track(func() { fw.OffTool(cb.ToolCallStarted, handler.OnToolCallStarted) })
	fw.OnTool(cb.ToolCallFinished, handler.OnToolCallFinished, ns)
	track(func() { fw.OffTool(cb.ToolCallFinished, handler.OnToolCallFinished) })
	fw.OnTool(cb.ToolCallError, handler.OnToolCallError, ns)
	track(func() { fw.OffTool(cb.ToolCallError, handler.OnToolCallError) })

	// Agent 回调（4 个）
	// Python: AgentEvents.AGENT_INVOKE_INPUT → handler.on_agent_invoke_input
	fw.OnGlobalAgent(cb.GlobalAgentInvokeInput, handler.OnAgentInvokeInput, ns)
	track(func() { fw.OffGlobalAgent(cb.GlobalAgentInvokeInput, handler.OnAgentInvokeInput) })
	fw.OnGlobalAgent(cb.GlobalAgentInvokeOutput, handler.OnAgentInvokeOutput, ns)
	track(func() { fw.OffGlobalAgent(cb.GlobalAgentInvokeOutput, handler.OnAgentInvokeOutput) })
	// Python: AGENT_STREAM_INPUT / AGENT_STREAM_OUTPUT → 同 invoke 路径委托
	fw.OnGlobalAgent(cb.GlobalAgentStreamInput, handler.OnAgentStreamInput, ns)
	track(func() { fw.OffGlobalAgent(cb.GlobalAgentStreamInput, handler.OnAgentStreamInput) })
	fw.OnGlobalAgent(cb.GlobalAgentStreamOutput, handler.OnAgentStreamOutput, ns)
	track(func() { fw.OffGlobalAgent(cb.GlobalAgentStreamOutput, handler.OnAgentStreamOutput) })

	// Context 回调
	// Python: ContextEvents.CONTEXT_COMPRESSION_STATE → context_compression_handler.on_context_compression_state
	if compressionBridge != nil {
		fw.OnContext(cb.ContextCompressionStateEvent, compressionBridge.OnContextCompressionState, ns)
		track(func() { fw.OffContext(cb.ContextCompressionStateEvent, compressionBridge.OnContextCompressionState) })
	}
}

// buildExporter 构建 span 导出器。
// Python: _build_exporter(config) / runtime.py:build_span_exporter（五分支闭集）
func buildExporter(config *ObservabilityConfig, override sdktrace.SpanExporter) (sdktrace.SpanExporter, error) {
	if override != nil {
		return override, nil
	}
	switch config.Exporter {
	case "console":
		// Python: ConsoleSpanExporter()
		return stdouttrace.New(stdouttrace.WithWriter(os.Stdout))
	case "file":
		// Python: file exporter 是 Langfuse 的文件 WAL（runtime.py:410）——
		// 经同一投影包裹 TraceFileExporter，落盘行与 langfuse exporter 实发 payload 一致。
		adapterCfg := &langfuseproj.ExporterConfig{
			IngestionVersion:       config.LangfuseIngestionVersion,
			LegacyPromptProjection: config.LangfuseLegacyPromptProjection,
		}
		return exporters.NewTransformingSpanExporter(
			NewTraceFileExporter(config.TracesDir, config.FileRetentionDays),
			exporters.ProjectLangfuseSpanTransform(adapterCfg),
		), nil
	case "langfuse":
		// Python: build_langfuse_span_exporter——投影 + OTLP HTTP + auth 头
		hostPort, urlPath, insecure := ParseOTLPEndpoint(config.Endpoint)
		return exporters.BuildLangfuseSpanExporter(context.Background(),
			langfuseproj.ExporterParams{
				PublicKey:              config.LangfusePublicKey,
				SecretKey:              config.LangfuseSecretKey,
				IngestionVersion:       config.LangfuseIngestionVersion,
				LegacyPromptProjection: config.LangfuseLegacyPromptProjection,
			},
			hostPort, urlPath, insecure)
	case "otlp_grpc":
		// Python: OTLPSpanExporter(endpoint=config.endpoint, insecure=True)
		// S-25: 默认 endpoint 带 scheme（http://host:port），而 grpc exporter 只接受
		// host:port，必须剥离 scheme 与路径；insecure 保持与 Python 一致恒为 true。
		hostPort, _, _ := ParseOTLPEndpoint(config.Endpoint)
		return otlptracegrpc.New(
			context.Background(),
			otlptracegrpc.WithEndpoint(hostPort),
			otlptracegrpc.WithInsecure(),
		)
	case "otlp_http":
		// Python: OTLPSpanExporter(endpoint=config.endpoint)（由 scheme 决定明文/TLS）
		// S-25: v1.20 的 otlptracehttp 无 WithEndpointURL，WithEndpoint 又只接受 host:port，
		// 传入带 scheme 的完整 URL 会拼出 http://http://host:port/v1/traces（非法）。
		// 故手工拆分 scheme / host:port / path，语义与 Python 的完整 URL 一致。
		hostPort, urlPath, insecure := ParseOTLPEndpoint(config.Endpoint)
		opts := []otlptracehttp.Option{otlptracehttp.WithEndpoint(hostPort)}
		if urlPath != "" && urlPath != "/" {
			opts = append(opts, otlptracehttp.WithURLPath(urlPath))
		}
		if insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
		return otlptracehttp.New(context.Background(), opts...)
	default:
		return nil, fmt.Errorf("不支持的导出器类型: %s", config.Exporter)
	}
}

// isConsoleExporter 检查是否为 console 导出器。
func isConsoleExporter(config *ObservabilityConfig) bool {
	return config.Exporter == "console"
}

// getCallbackFramework 懒加载 CallbackFramework 单例。
// Python: _runner_callback_framework()
func getCallbackFramework() *cb.CallbackFramework {
	return cb.GetCallbackFramework()
}
