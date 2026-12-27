package harnessobservability

import (
	"os"
	"sync"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	extdemand "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/observability/demand"
)

// logComponent 日志组件。
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

const (
	// runtimeKey 单 agent runtime 的 demand 键。
	// Python: _RUNTIME_KEY = "agent"（setup.py:47）。
	runtimeKey = "agent"
	// runTracerName 单 agent 根 span 的 tracer 名。
	// Python: run_span.py _RUN_TRACER_NAME = "uapclaw.harness.observability"。
	runTracerName = "uapclaw.harness.observability"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// syncActive 本同步是否持有观测 demand（Python: _agent_observability_active）。
	// 仅在自身 acquire 过时才 release，避免误释放其他子系统（测试/编程式）的持有。
	syncActive bool
	// lifecycleLock 生命周期互斥。Python: _lifecycle_lock（RLock）。
	lifecycleLock sync.Mutex
	// tracingEnabled 单 agent 运行是否应开根 span。与"provider 存在"是两件事：
	// team 子系统可能在同进程持有 provider 而单 agent tracing 关闭，此时单 agent
	// span 不得出现。Python: _tracing_enabled（setup.py:53）。
	tracingEnabled bool
)

// ──────────────────────────── 导出函数 ────────────────────────────

// AcquireObservability 开启单 agent tracing，provider 不存在时初始化。
// 初始化错误向上传播，调用方以此区分"可选 tracing 失败"与"必须的演进采集失败"。
// 返回 provider 是否已存在（复用他人所有时 exporter 配置不生效）。
// Python: acquire_observability（setup.py:74-99）→ acquire_observability_demand
// （demand.py:130-158，initializer 收 (config, additional_processors)）。
func AcquireObservability(config *obs.ObservabilityConfig) (bool, error) {
	lifecycleLock.Lock()
	defer lifecycleLock.Unlock()

	existed, err := extdemand.AcquireObservabilityDemand(runtimeKey, config,
		func(cfg *obs.ObservabilityConfig, processors []sdktrace.SpanProcessor) error {
			return obs.InitObservability(cfg,
				obs.WithAdditionalSpanProcessors(processors...))
		})
	if err != nil {
		return existed, err
	}
	// Python: install_root_span_fallback()（setup.py:64）——session 注册表回退。
	obs.SetRootSpanFallback(ResolveRunRootSpan)
	tracingEnabled = true
	return existed, nil
}

// ReleaseObservability 关闭单 agent tracing 并释放 provider demand；
// 仅当无其他 runtime 持有 demand 时 provider 才关闭。
// Python: release_observability（setup.py:100-115）。
func ReleaseObservability() {
	lifecycleLock.Lock()
	defer lifecycleLock.Unlock()
	tracingEnabled = false
	ResetRunRootSpans()
	extdemand.ReleaseObservabilityDemand(runtimeKey)
}

// ShutdownAgentObservability 关停单 agent 观测（Python
// shutdown_agent_observability，agent_observability.py:227-245）：
// 轨迹 runtime 反向生命周期 + 本同步持有 demand 时释放并复位 syncActive。
// 与 SyncAgentObservability 的 disable 分支同语义；宿主/测试以
// sync 路径（SyncAgentObservability）启用过观测后，收口必须走本函数
// 而非 ReleaseObservability——后者不复位 syncActive，残留标志会让下一次
// disable 分支误关他人持有的 provider（TrajectoryPipeline e2e 实证）。
func ShutdownAgentObservability() {
	lifecycleLock.Lock()
	defer lifecycleLock.Unlock()
	SyncTrajectoryRuntime(&config.TrajectoryStoreSettings{}, nil, "agent")
	if !syncActive {
		return
	}
	tracingEnabled = false
	ResetRunRootSpans()
	extdemand.ReleaseObservabilityDemand(runtimeKey)
	syncActive = false
	logger.Info(logComponent).Msg("[AgentObservability] disabled")
}

// IsTracingEnabled 单 agent 运行是否应开根 span。
// Python: is_tracing_enabled（setup.py:116-119）。
func IsTracingEnabled() bool {
	lifecycleLock.Lock()
	defer lifecycleLock.Unlock()
	return tracingEnabled
}

// IsInitialized 共享观测 runtime 是否已初始化。
// Python: is_initialized（setup.py:121-123）。
func IsInitialized() bool {
	return extdemand.IsInitialized()
}

// GetConfig 当前生效的共享观测配置。
// Python: get_config（setup.py:125-127）。
func GetConfig() *obs.ObservabilityConfig {
	return extdemand.GetConfig()
}

// SyncAgentObservability 将单 agent 观测状态与当前配置同步（完整语义，spec D-5）。
// Python: sync_agent_observability（jiuwenswarm/agents/harness/agent_observability.py:124-215）
// —— 宿主每次 run 前调用，使 agent_observability.enabled 热加载立即生效：
//
//	disabled → enabled : acquire provider（demand 复用已有实例）
//	enabled → disabled : shutdown（仅释放本同步持有的 demand）
//	未变化             : no-op
//
// want_enabled 判定（agent_observability.py:163-172）：主开关、演进三开关
// （skill/symphony/TTSE）、trajectory_ui 数据面（22.6 已接线：LoadTrajectoryStoreSettings）、
// force/sticky（/debug 域，D-5 登记不移植）。Go 无后台写线程可 join（D-5）。
func SyncAgentObservability() {
	syncAgentObservabilityLocked()
}

// syncAgentObservabilityLocked 执行一次观测同步（lifecycleLock 保护）。
// Python: _sync_agent_observability_locked（agent_observability.py:152-215）。
func syncAgentObservabilityLocked() {
	lifecycleLock.Lock()
	defer lifecycleLock.Unlock()

	// 1. 读配置：get_config() 现读 yaml 语义的 Go 等价物（config.Load 每次读盘）。
	cfgData := map[string]any{}
	if global := hooks.GetGlobalConfigForScope(); global != nil {
		data, err := global.Load()
		if err != nil {
			logger.Warn(logComponent).Err(err).Msg("[AgentObservability] config load failed; treating as disabled")
		} else {
			cfgData = data
		}
	}

	// 2. want_enabled 判定（agent_observability.py:163-172）：
	// trajectory_ui 数据面 settings（config.py:117 解析；enabled = 开关 OR 诊断）。
	trajectorySettings := config.LoadTrajectoryStoreSettings(cfgData)
	evolutionRequested := config.SkillEvolutionEnabled(cfgData) ||
		config.SymphonyEvolutionEnabled(cfgData) ||
		config.TtseEnabled(cfgData) ||
		config.MetisEvolutionEnabled(cfgData)
	wantEnabled := config.AgentObservabilityEnabled(cfgData) || trajectorySettings.Enabled || evolutionRequested

	// 3. disabled 分支：先同步 trajectory runtime（Python :175-181 停止分支），
	// 再释放本同步 demand。
	if !wantEnabled {
		SyncTrajectoryRuntime(&trajectorySettings, nil, "agent")
		if syncActive {
			extdemand.ReleaseObservabilityDemand(runtimeKey)
			syncActive = false
			logger.Info(logComponent).Msg("[AgentObservability] disabled: released observability demand")
		}
		return
	}

	// 4. enabled 分支：装配 SDK 配置并 acquire（demand 复用已有 provider）。
	obsCfg := BuildAgentObservabilityConfig(cfgData)
	existed, err := extdemand.AcquireObservabilityDemand(runtimeKey, obsCfg,
		func(cfg *obs.ObservabilityConfig, processors []sdktrace.SpanProcessor) error {
			return obs.InitObservability(cfg, obs.WithAdditionalSpanProcessors(processors...))
		})
	if err != nil {
		logger.Error(logComponent).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Msg("[AgentObservability] acquire observability failed")
		return
	}
	// Python: :194-198 sync_trajectory_runtime(trajectory_settings, demand="agent")——
	// 轨迹读 store 是可选扇出，file/OTLP/Langfuse exporter 不受其失败影响。
	SyncTrajectoryRuntime(&trajectorySettings, nil, "agent")
	wasActive := syncActive
	syncActive = true
	obs.SetRootSpanFallback(ResolveRunRootSpan)
	if !wasActive {
		if existed {
			logger.Info(logComponent).
				Msg("[AgentObservability] reusing existing observability provider (owned by another subsystem)")
		} else {
			logger.Info(logComponent).
				Str("exporter", obsCfg.Exporter).
				Str("traces_dir", obsCfg.TracesDir).
				Str("endpoint", obsCfg.Endpoint).
				Msg("[AgentObservability] enabled")
		}
	}
}

// BuildAgentObservabilityConfig 从 config.yaml 的 agent_observability 节装配
// SDK 配置。Python: build_observability_config（observability_runtime.py:23-56，
// dict.get 映射，backend 键告警移除）。
func BuildAgentObservabilityConfig(cfgData map[string]any) *obs.ObservabilityConfig {
	section := config.AgentObservabilityConfig(cfgData)
	str := func(key, def string) string {
		if v, ok := section[key].(string); ok && v != "" {
			return v
		}
		return def
	}
	floatOf := func(key string, def float64) float64 {
		if v, ok := section[key].(float64); ok {
			return v
		}
		return def
	}
	boolOf := func(key string, def bool) bool {
		if v, ok := section[key].(bool); ok {
			return v
		}
		return def
	}
	intOf := func(key string, def int) int {
		if v, ok := section[key].(float64); ok {
			return int(v)
		}
		return def
	}
	// service_name 缺省：出厂配置 jiuwenswarm-agent（品牌值，非遥测键——
	// 22.3 品牌改名保留原值，spec §8.4）。
	tracesDir := str("traces_dir", "")
	if tracesDir == "" {
		tracesDir = workspace.WorkspaceDir() + string(os.PathSeparator) + ".trace"
	}
	return &obs.ObservabilityConfig{
		// enabled 强制 true：开关判定在 syncAgentObservabilityLocked 的
		// want_enabled 层（Python build_observability_config enabled=True 同款）。
		Enabled:                 true,
		ServiceName:             str("service_name", "jiuwenswarm-agent"),
		Exporter:                str("exporter", "otlp_grpc"),
		Endpoint:                str("endpoint", "http://localhost:4317"),
		SampleRate:              floatOf("sample_rate", 1.0),
		MaxAttributes:           intOf("max_attributes", 200),
		RedactPrompts:           boolOf("redact_prompts", false),
		RedactCompletions:       boolOf("redact_completions", false),
		AttributeValueMaxLength: intOf("attribute_value_max_length", 10240),
		LangfusePublicKey:       str("langfuse_public_key", ""),
		LangfuseSecretKey:       str("langfuse_secret_key", ""),
		TracesDir:               tracesDir,
		FileRetentionDays:       intOf("file_retention_days", 7),
	}
}
