// Package harnessobservability 的轨迹 runtime 同步（真实拉起）。
// Python: jiuwenswarm/observability/runtime.py 全量。22.7 归档 v2 批接通
// store 启动分支，闭合 22.6 空转壳（规则 8）与 22.3 挂账①。
package harnessobservability

import (
	"errors"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteamsobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// runtimeMu 进程级 runtime 锁。Python: _runtime_lock。
	runtimeMu sync.Mutex
	// runtimeSink 活动的进程级路由 sink。Python: _runtime_sink。
	runtimeSink *store.TrajectorySessionSinkRouter
	// runtimeProcessor 已注册消费的 processor。Python: _runtime_processor。
	runtimeProcessor *agentteamsobs.SpanRecordProcessor
	// runtimeSettings 当前启用的设置快照。Python: _runtime_settings。
	runtimeSettings *config.TrajectoryStoreSettings
	// runtimeDemands 活跃需求集合。Python: _runtime_demands。
	runtimeDemands = map[string]bool{}
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SyncTrajectoryRuntime 让 AgentServer sink 与当前轨迹设置同步。
// Python: runtime.py:45-66 sync_trajectory_runtime。
func SyncTrajectoryRuntime(settings *config.TrajectoryStoreSettings, onCommit store.CommitCallback, demand string) *store.TrajectorySessionSinkRouter {
	resolved := settings
	if resolved == nil {
		loaded := config.LoadTrajectoryStoreSettings(nil)
		resolved = &loaded
	}
	normalizedDemand := trimSpace(demand)
	if !resolved.Enabled {
		ShutdownTrajectoryRuntime(15*time.Second, orEmpty(normalizedDemand))
		return nil
	}
	if normalizedDemand != "" {
		runtimeMu.Lock()
		runtimeDemands[normalizedDemand] = true
		runtimeMu.Unlock()
	}
	sink, err := StartTrajectoryRuntime(resolved, onCommit)
	if err != nil {
		if normalizedDemand != "" {
			runtimeMu.Lock()
			delete(runtimeDemands, normalizedDemand)
			runtimeMu.Unlock()
		}
		logger.Error(logComponent).Err(err).Msg("[trajectory] runtime sync failed")
		return nil
	}
	return sink
}

// StartTrajectoryRuntime 启动并注册进程级 sink（一次）。
// sink 先于暴露给 Core 就绪。设置变更先执行反向生命周期：注销、排空、关闭、
// 再替换。Python: runtime.py:68-118 start_trajectory_runtime。
func StartTrajectoryRuntime(settings *config.TrajectoryStoreSettings, onCommit store.CommitCallback) (*store.TrajectorySessionSinkRouter, error) {
	resolved := settings
	if resolved == nil {
		loaded := config.LoadTrajectoryStoreSettings(nil)
		resolved = &loaded
	}
	if !resolved.Enabled {
		ShutdownTrajectoryRuntime(15*time.Second, "")
		return nil, nil
	}
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	if runtimeSink != nil && runtimeProcessor != nil && settingsEqual(runtimeSettings, resolved) {
		runtimeSink.SetCommitCallback(combinedCommitCallback(onCommit))
		return runtimeSink, nil
	}
	if runtimeSink != nil || runtimeProcessor != nil {
		if !shutdownLocked(15*time.Second, false) {
			return nil, errors.New("Previous trajectory runtime did not stop cleanly")
		}
	}
	sink := createSink(*resolved, combinedCommitCallback(onCommit))
	if err := sink.Start(10 * time.Second); err != nil {
		_ = closeSinkQuietly(sink)
		return nil, err
	}
	processor := agentteamsobs.GetSpanRecordProcessor()
	if err := processor.AddConsumer(sink); err != nil {
		_ = closeSinkQuietly(sink)
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to register sink consumer")
		return nil, err
	}
	store.SetTrajectorySessionDeleteBackend(sink)
	store.SetTrajectorySessionDatabaseRoot(resolved.DatabasePath)
	runtimeSink = sink
	runtimeProcessor = processor
	runtimeSettings = resolved
	logger.Info(logComponent).
		Str("database", resolved.DatabasePath).
		Int("queue_size", resolved.QueueSize).
		Msg("Trajectory runtime enabled")
	return sink, nil
}

// ShutdownTrajectoryRuntime 先注销，再排空并关闭进程级 sink。
// Python: runtime.py:120-142 shutdown_trajectory_runtime。
func ShutdownTrajectoryRuntime(timeout time.Duration, demand string) bool {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	normalizedDemand := trimSpace(demand)
	if normalizedDemand != "" {
		delete(runtimeDemands, normalizedDemand)
		if len(runtimeDemands) > 0 {
			return true
		}
	}
	return shutdownLocked(timeout, true)
}

// GetTrajectoryRuntimeSink 返回活动的进程内 sink（诊断用）。
// Python: runtime.py:139-142 get_trajectory_runtime_sink。
func GetTrajectoryRuntimeSink() *store.TrajectorySessionSinkRouter {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	return runtimeSink
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// shutdownLocked 锁内的关停实现。Python: runtime.py:145-191 _shutdown_locked。
func shutdownLocked(timeout time.Duration, clearDemands bool) bool {
	sink := runtimeSink
	processor := runtimeProcessor
	if sink == nil && processor == nil {
		runtimeSettings = nil
		if clearDemands {
			runtimeDemands = map[string]bool{}
		}
		return true
	}
	unregistered := processor == nil
	if processor != nil && sink != nil {
		if err := processor.RemoveConsumer(sink, int64(timeout/time.Millisecond)); err != nil {
			logger.Error(logComponent).Err(err).Msg("Trajectory runtime consumer unregister failed")
			// 仍在运行的 sink 保持可达且注册。此刻关闭它会在 Core 可能仍持有
			// consumer 引用的情况下留下一个已停单例。
			return false
		}
		runtimeProcessor = nil
		unregistered = true
	}
	stopped := sink == nil
	if sink != nil {
		stopped = sink.Close(timeout)
	}
	if unregistered && stopped {
		store.SetTrajectorySessionDeleteBackend(nil)
		runtimeSink = nil
		runtimeProcessor = nil
		runtimeSettings = nil
		if clearDemands {
			runtimeDemands = map[string]bool{}
		}
		logger.Info(logComponent).Msg("Trajectory runtime disabled")
		return true
	}
	return false
}

// createSink 构造路由 sink。Python: runtime.py:194-199 _create_sink。
func createSink(settings config.TrajectoryStoreSettings, onCommit store.CommitCallback) *store.TrajectorySessionSinkRouter {
	return store.NewTrajectorySessionSinkRouter(settings, onCommit, nil)
}

// combinedCommitCallback 组合提交回调：网关提示桥 + 调用方回调。
// Python: runtime.py:202-210 _combined_commit_callback。
func combinedCommitCallback(onCommit store.CommitCallback) store.CommitCallback {
	return func(updates []store.CommittedTraceUpdate) {
		store.PublishUpdates(updates)
		if onCommit != nil {
			onCommit(updates)
		}
	}
}

// closeSinkQuietly 安静关闭 sink。
func closeSinkQuietly(sink *store.TrajectorySessionSinkRouter) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error(logComponent).Msg("Trajectory runtime startup cleanup failed")
			err = nil
		}
	}()
	sink.Close(15 * time.Second)
	return nil
}

// settingsEqual 设置等价（逐字段，对齐 Python dataclass ==）。
func settingsEqual(a, b *config.TrajectoryStoreSettings) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// trimSpace 去首尾空白。
func trimSpace(text string) string {
	start, end := 0, len(text)
	for start < end && isSpaceByte(text[start]) {
		start++
	}
	for end > start && isSpaceByte(text[end-1]) {
		end--
	}
	return text[start:end]
}

// isSpaceByte 空白字节判定。
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// orEmpty 空串归 ""。
func orEmpty(text string) string {
	if text == "" {
		return ""
	}
	return text
}
