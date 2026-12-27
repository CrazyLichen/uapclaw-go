package team

// team_observability.go 团队可观测性生命周期同步
// 对齐 Python jiuwenswarm/agents/harness/team/team_manager.py:137-245
// sync_team_observability / shutdown_team_observability。
//
// 说明：Python team_observability.acquire_observability/release_observability 位于
// openjiuwen/agent_teams/observability/setup.py；Go agent_teams/observability 包不能
// import extensions/observability/demand（demand→obs 成环），故与 harness/observability
// 的 agent 包装层同构，在 team 包内以 demand 协调 + obs.InitObservability 接线。

import (
	"fmt"
	"sync"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	configutil "github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	extdemand "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/observability/demand"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// teamObservabilityRuntimeKey team runtime 的 demand 键（Python "team"）。
	teamObservabilityRuntimeKey = "team"
	// teamObservabilityShutdownTimeout 轨迹 runtime 关停等待（Python 15s）。
	teamObservabilityShutdownTimeout = 15 * time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// teamObservabilityMu 生命周期互斥（Python team_manager._observability_active 单线程；
	// Go 多请求并发补锁，对齐 agent_observability._lifecycle_lock）。
	teamObservabilityMu sync.Mutex
	// teamObservabilityActive 本同步是否持有 provider demand（Python _observability_active）。
	teamObservabilityActive bool
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SyncTeamObservability 按当前配置同步团队观测（Python sync_team_observability：
// 每次 team 流开始前调用；enabled/evolution/trajectory_ui 任一命中即拉起 provider；
// 关闭时释放 demand 并同步轨迹 runtime）。evol 初始化失败返回 error，其余失败仅告警。
func SyncTeamObservability() error {
	teamObservabilityMu.Lock()
	defer teamObservabilityMu.Unlock()

	// 1. 现读配置（get_config() 等价物）。
	cfgData := map[string]any{}
	if global := hookscfg.GetGlobalConfigForScope(); global != nil {
		data, err := global.Load()
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[TeamObservability] config load failed; treating as disabled")
		} else {
			cfgData = data
		}
	}

	// 2. want_enabled 判定（team_manager.py:162-176）。
	trajectorySettings := configutil.LoadTrajectoryStoreSettings(cfgData)
	evolutionRequested := configutil.SkillEvolutionEnabled(cfgData) ||
		configutil.SymphonyEvolutionEnabled(cfgData)
	wantEnabled := configutil.TeamObservabilityEnabled(cfgData) ||
		trajectorySettings.Enabled || evolutionRequested

	// 3. 轨迹 runtime 始终先同步（Python :179-182 try/except 仅告警；
	// Go SyncTrajectoryRuntime 内部已吞并日志，不阻断主链）。
	harnessobs.SyncTrajectoryRuntime(&trajectorySettings, nil, teamObservabilityRuntimeKey)

	// 4. 关闭分支。
	if !wantEnabled {
		if teamObservabilityActive {
			shutdownTeamObservabilityLocked()
		}
		return nil
	}

	// 5. 拉起 provider（Python :186-215）。
	obsCfg := harnessobs.BuildTeamObservabilityConfig(cfgData)
	providerExisted, err := acquireTeamObservability(obsCfg)
	if err != nil {
		teamObservabilityActive = false
		if evolutionRequested {
			return fmt.Errorf("Team evolution observability initialization failed: %w", err)
		}
		logger.Warn(logComponent).Err(err).Msg("[TeamObservability] init failed")
		return nil
	}
	wasActive := teamObservabilityActive
	teamObservabilityActive = true
	if !wasActive && !providerExisted {
		if obsCfg.Exporter == "file" {
			logger.Info(logComponent).
				Str("exporter", obsCfg.Exporter).
				Str("traces_dir", obsCfg.TracesDir).
				Msg("[TeamObservability] enabled")
		} else {
			logger.Info(logComponent).
				Str("exporter", obsCfg.Exporter).
				Str("endpoint", obsCfg.Endpoint).
				Msg("[TeamObservability] enabled")
		}
	}
	return nil
}

// ShutdownTeamObservability 关闭团队观测并释放 provider demand（Python
// shutdown_team_observability；关停/禁用/测试收尾调用）。
func ShutdownTeamObservability() {
	teamObservabilityMu.Lock()
	defer teamObservabilityMu.Unlock()
	shutdownTeamObservabilityLocked()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// shutdownTeamObservabilityLocked 锁内关停实现（Python :224-245）。
func shutdownTeamObservabilityLocked() {
	if !harnessobs.ShutdownTrajectoryRuntime(teamObservabilityShutdownTimeout, teamObservabilityRuntimeKey) {
		logger.Warn(logComponent).
			Msg("[TeamObservability] trajectory runtime did not drain cleanly")
	}
	if !teamObservabilityActive {
		return
	}
	releaseTeamObservability()
	teamObservabilityActive = false
	logger.Info(logComponent).Msg("[TeamObservability] disabled")
}

// acquireTeamObservability 获取 team demand 并初始化共享 provider（对齐 Python
// team_observability.acquire_observability → acquire_observability_demand("team")）。
func acquireTeamObservability(config *obs.ObservabilityConfig) (bool, error) {
	return extdemand.AcquireObservabilityDemand(teamObservabilityRuntimeKey, config,
		func(cfg *obs.ObservabilityConfig, processors []sdktrace.SpanProcessor) error {
			return obs.InitObservability(cfg,
				obs.WithAdditionalSpanProcessors(processors...))
		})
}

// releaseTeamObservability 释放 team demand（仅最后一个 demand 释放时关闭 provider）。
func releaseTeamObservability() {
	extdemand.ReleaseObservabilityDemand(teamObservabilityRuntimeKey)
}
