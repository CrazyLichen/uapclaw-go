// Package server archive.Service 装配层。
// Python: agent_ws_server.py:1724-1725（SessionArchiveService(self._execution_runtime())
// + preparation.register("archive", start_recovery)）、:2248-2251（shutdown close）。
// archive 包不可反向依赖 runtime（provisioner 依赖在 server 层），故在此用
// adapter 把 AgentServer 持有的能力桥接到 archive 的注入缝。
package server

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	swruntime "github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session/archive"
)

// archiveRuntimeAdapter 把 provisioner 的删除事务桥接为 archive.Service
// 的 SessionRuntime 面（finalize 阶段只需 DeleteSession）。
type archiveRuntimeAdapter struct {
	server *AgentServer
}

// archiveStopperAdapter 把 quiesce/子代理停止桥接为 archive 的可选停止缝。
type archiveStopperAdapter struct {
	server *AgentServer
}

// ──────────────────────────── 导出函数 ────────────────────────────

// AssembleArchiveService 构造并装配 archive.Service（注入缝逐一桥接；
// Python getattr 逐步探测的"有就用、没有就跳过"语义对应可选缝留空）。
// Python: agent_ws_server.py:1724（SessionArchiveService(self._execution_runtime())）。
func (s *AgentServer) AssembleArchiveService() *archive.Service {
	// Python: self._owner_id = uuid.uuid4().hex（session_archive.py:64，
	// 跨进程执行归属标识，与提交锁分离）。
	service := archive.NewService(
		&archiveRuntimeAdapter{server: s}, uuid.New().String())
	stopper := &archiveStopperAdapter{server: s}
	// SessionStopper（Python runtime.stop_session_for_lifecycle）：
	// Go 侧等价面是 quiesceSessionForDelete（置 QUIESCING + 按代次 CloseSession）。
	// 偏差登记：Python 签名带 generation/stop_runner 参数，Go 适配器忽略
	// generation（quiesce 内部取当前代次）、stopRunner 恒停——见 spec 已知偏差。
	service.SetSessionStopper(stopper)
	// SubagentStopper（Python runtime.stop_subagent_runtimes）：
	// 桥接 provisioner 持有的能力面（agent_ws_server 装配同款）。
	if s.provisioner.SubagentStopper != nil {
		service.SetSubagentStopper(stopper)
	}
	// Mailbox（Python runtime.session_message_service）。
	if s.sessionMessageService != nil {
		service.SetMailbox(&archiveMailboxAdapter{inner: s.sessionMessageService})
	}
	// WriterFlusher（Python runtime.flush_pending_writes 的 metadata/history
	// 两路，session_archive.py _finalize_session_body：停运行时后先刷盘再
	// fence/搬目录，防止队列里未落盘的消息随目录丢失）。包级队列函数
	// FlushMetadataQueue/FlushHistoryQueue 与 WriterFlusher 同签名。
	service.SetFlushers(
		flusherFunc(session.FlushMetadataQueue),
		flusherFunc(session.FlushHistoryQueue),
	)
	// HeartbeatStopper：心跳服务体 ⤴️15.20（agent_manager.SetHeartbeatService(nil)），
	// 服务面缺失时不注入——对应 Python getattr 探测为假。
	// RunningProbe / GenerationProbe / ReindexPins /
	// RemoveMetadataCache：Go 侧无等价面，不注入（Python 同样探测跳过），
	// 回填点登记在 spec 已知偏差。
	// ProjectRestorer / SessionHasLeftProject：D-16 项目存储缺失 → 不注入
	// （no-op），恢复隐藏项目与推荐刷新暂不生效。
	logger.Info(logComponent).Msg("archive service assembled")
	return service
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// DeleteSession 实现 archive.SessionRuntime：桥接 provisioner 七阶段删除事务。
// Python: runtime.delete_session（archive finalizer 的 runtime_deleted 步骤）。
func (a *archiveRuntimeAdapter) DeleteSession(ctx context.Context, channelID, sessionID string) error {
	result, err := a.server.provisioner.DeleteSession(ctx, swruntime.DeleteSessionOptions{
		ChannelID:      channelID,
		SessionID:      sessionID,
		QuiesceSession: a.server.quiesceSessionForDelete,
		DisposeSession: a.server.disposeSessionAfterResourceRelease,
	})
	if err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("session delete failed: %s: %s", result.ErrorCode, result.ErrorMessage)
	}
	return nil
}

// archiveMailboxAdapter 把 SessionMessageService 桥接为 archive.Mailbox。
// Python on_target_deleted 返回取消条数（int），archive 侧不消费返回值。
type archiveMailboxAdapter struct {
	inner *SessionMessageService
}

// BlockTargetDelete 实现 archive.Mailbox。
func (a *archiveMailboxAdapter) BlockTargetDelete(sessionID string) {
	a.inner.BlockTargetDelete(sessionID)
}

// BeginTargetDelete 实现 archive.Mailbox。
func (a *archiveMailboxAdapter) BeginTargetDelete(ctx context.Context, sessionID string) error {
	return a.inner.BeginTargetDelete(ctx, sessionID)
}

// OnTargetDeleted 实现 archive.Mailbox（丢弃取消条数返回值）。
func (a *archiveMailboxAdapter) OnTargetDeleted(ctx context.Context, sessionID string) error {
	_, err := a.inner.OnTargetDeleted(ctx, sessionID)
	return err
}

// StopSessionForLifecycle 实现 archive.SessionStopper：按代次停止会话执行。
// Python: runtime.stop_session_for_lifecycle；Go 等价 quiesceSessionForDelete
// （偏差：generation 由 quiesce 内部解析、stopRunner 恒停，见 spec）。
func (a *archiveStopperAdapter) StopSessionForLifecycle(
	ctx context.Context, channelID, sessionID string, generation *int, stopRunner bool,
) error {
	return a.server.quiesceSessionForDelete(ctx, channelID, sessionID)
}

// StopSubagentRuntimes 实现 archive.SubagentStopper：桥接 provisioner 的能力面。
// Python: runtime.stop_subagent_runtimes。
func (a *archiveStopperAdapter) StopSubagentRuntimes(ctx context.Context, sessionID, channelID, reason string) error {
	return a.server.provisioner.SubagentStopper.StopSubagentRuntimes(ctx, sessionID, channelID, reason)
}

// ──────────────────────────── 枚举 ────────────────────────────
// flusherFunc 把包级刷盘函数适配为 archive.WriterFlusher。
type flusherFunc func(timeoutSeconds float64) bool

// FlushPendingWrites 实现 archive.WriterFlusher。
func (f flusherFunc) FlushPendingWrites(timeoutSeconds float64) bool {
	return f(timeoutSeconds)
}
