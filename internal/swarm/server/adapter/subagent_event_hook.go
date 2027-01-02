package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
	subagenttools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/subagent"
)

// ──────────────────────────── 结构体 ────────────────────────────

// subagentEventHook 同步 TaskTool 委派的观测钩子。
// Python: jiuwenswarm/server/runtime/agent_adapter/task_tool_events.py
// 负责在同步委派期间向父会话流发射花名册（subagent_updated）与活动
// （subagent_activity）事件：开始 pending_init、运行中心跳 running、
// 成功 completed、失败 errored。
type subagentEventHook struct {
	// mu 保护 revisions/activitySeqs 计数表
	mu sync.Mutex
	// revisions 每个 sub_session_id 的修订号计数（跨轮单调递增）
	// Python: _REVISIONS (task_tool_events.py:39)
	revisions map[string]int
	// activitySeqs 每个 sub_session_id 的活动序号计数（跨轮单调递增）
	// Python: _ACTIVITY_SEQS (task_tool_events.py:44)
	activitySeqs map[string]int
	// heartbeatInterval 花名册心跳间隔（默认 20s，测试可注入更短间隔）
	heartbeatInterval time.Duration
}

// syncActivityEmitter 单次委派的活动事件发射器（故障隔离）。
// Python: _SyncActivityEmitter (task_tool_events.py:108)
type syncActivityEmitter struct {
	// mu 串行化投影器与失败计数访问
	mu sync.Mutex
	// hook 所属钩子（提供跨委派单调的活动序号）
	hook *subagentEventHook
	// parentSession 父会话写流方
	parentSession subagenttools.ParentSessionWriter
	// parentSessionID 父会话标识
	parentSessionID string
	// subagentID 子会话标识
	subagentID string
	// projector 活动投影器（惰性创建）
	projector *subagent_runtime.ActivityProjector
	// consecutiveFailures 连续发射失败次数
	consecutiveFailures int
	// disabled 是否已禁用
	disabled bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// subagentEventMaxTaskDescriptionChars 花名册任务描述最大字符数
	// Python: _MAX_TASK_DESCRIPTION_CHARS (task_tool_events.py:45)
	subagentEventMaxTaskDescriptionChars = 500
	// subagentEventMaxConsecutiveFailures 连续发射失败禁用阈值
	// Python: _MAX_CONSECUTIVE_EMIT_FAILURES (task_tool_events.py:46)
	subagentEventMaxConsecutiveFailures = 3
	// subagentHeartbeatInterval 花名册心跳间隔
	// Python: _HEARTBEAT_INTERVAL_S (task_tool_events.py:47)
	subagentHeartbeatInterval = 20 * time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// taskToolEventHookOnce 保证进程内同步 TaskTool 钩子只安装一次
	// Python: _PATCH_APPLIED (task_tool_events.py:38)
	taskToolEventHookOnce sync.Once
	// installedTaskToolEventHook 已安装的钩子实例（幂等测试可观察）
	installedTaskToolEventHook subagenttools.TaskToolEventHook
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentEventHook 创建同步 TaskTool 观测钩子。
// Python: task_tool_events 模块级函数集合（Go 聚合到 hook 实例，偏差 D-25.8a-2）
func NewSubagentEventHook() *subagentEventHook {
	return &subagentEventHook{
		revisions:         make(map[string]int),
		activitySeqs:      make(map[string]int),
		heartbeatInterval: subagentHeartbeatInterval,
	}
}

// Invoke 包装一次同步子代理委派，发射花名册/活动/心跳事件。
// Python: _invoke_with_event_forwarding (task_tool_events.py:278)
func (h *subagentEventHook) Invoke(
	ctx context.Context,
	req subagenttools.TaskToolEventRequest,
	run func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error),
) (map[string]any, error) {
	parentSession := req.ParentSession
	subSessionID := strings.TrimSpace(req.SubSessionID)
	normalizedType := strings.TrimSpace(req.NormalizedType)
	parentSessionID := strings.TrimSpace(req.ParentSessionID)
	if parentSession == nil || subSessionID == "" || normalizedType == "" || parentSessionID == "" {
		return run(nil)
	}

	displayName := subagentEventDisplayName(req.Subagent, normalizedType)
	taskText := req.TaskDescription
	startedAtMs := float64(time.Now().UnixNano()) / 1e6

	h.emitRosterEvent(ctx, parentSession, h.buildProjection(
		subSessionID,
		normalizedType,
		displayName,
		parentSessionID,
		taskText,
		subagent_runtime.PendingInitStatus(),
		h.nextRevision(subSessionID),
		startedAtMs,
	))
	emitter := newSyncActivityEmitter(h, parentSession, parentSessionID, subSessionID)
	heartbeatCancel, heartbeatDone := h.startRosterHeartbeat(ctx, parentSession, subSessionID,
		normalizedType, displayName, parentSessionID, taskText, startedAtMs)

	var (
		result   map[string]any
		runErr   error
		panicked bool
		panicVal any
	)
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				panicked = true
				panicVal = recovered
			}
		}()
		result, runErr = run(emitter)
	}()
	if panicked || runErr != nil {
		h.stopHeartbeat(heartbeatCancel, heartbeatDone)
		message := "subagent failed"
		if runErr != nil {
			if text := runErr.Error(); text != "" {
				message = text
			}
		} else if panicVal != nil {
			if text := fmt.Sprint(panicVal); text != "" {
				message = text
			}
		}
		h.emitRosterEvent(ctx, parentSession, h.buildProjection(
			subSessionID,
			normalizedType,
			displayName,
			parentSessionID,
			taskText,
			subagent_runtime.ErroredStatus(message, nil),
			h.nextRevision(subSessionID),
			startedAtMs,
		))
		if panicked {
			panic(panicVal)
		}
		return nil, runErr
	}
	h.stopHeartbeat(heartbeatCancel, heartbeatDone)
	h.emitRosterEvent(ctx, parentSession, h.buildProjection(
		subSessionID,
		normalizedType,
		displayName,
		parentSessionID,
		taskText,
		subagent_runtime.CompletedStatus(nil),
		h.nextRevision(subSessionID),
		startedAtMs,
	))
	return result, nil
}

// ForwardChunk 将子代理流 chunk 投影为活动事件写入父会话流。
// Python: _SyncActivityEmitter.forward_chunk (task_tool_events.py:143)
func (e *syncActivityEmitter) ForwardChunk(ctx context.Context, chunk stream.Schema) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.disabled {
		return nil
	}
	activities := e.ensureProjector().Project(chunk, e.subagentID)
	for _, activity := range activities {
		e.emitActivity(ctx, activity)
	}
	return nil
}

// Flush 刷出子代理流结束时仍缓冲的思考尾部活动。
// Python: _SyncActivityEmitter.flush (task_tool_events.py:158)
func (e *syncActivityEmitter) Flush(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.disabled {
		return
	}
	pending := e.ensureProjector().FlushPending(e.subagentID)
	for _, activity := range pending {
		e.emitActivity(ctx, activity)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ensureTaskToolEventHookInstalled 幂等安装包级同步 TaskTool 事件钩子。
// Python: apply_task_tool_event_patch (task_tool_events.py:368)
func ensureTaskToolEventHookInstalled() subagenttools.TaskToolEventHook {
	taskToolEventHookOnce.Do(func() {
		hook := NewSubagentEventHook()
		installedTaskToolEventHook = hook
		subagenttools.SetTaskToolEventHook(hook)
	})
	return installedTaskToolEventHook
}

// nextRevision 返回指定子会话的下一个修订号。
// Python: _next_revision (task_tool_events.py:52)
func (h *subagentEventHook) nextRevision(subagentID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revisions[subagentID]++
	return h.revisions[subagentID]
}

// nextActivitySeq 返回指定子会话的下一个活动序号。
// Python: _next_activity_seq (task_tool_events.py:57)
func (h *subagentEventHook) nextActivitySeq(subagentID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activitySeqs[subagentID]++
	return h.activitySeqs[subagentID]
}

// subagentEventDisplayName 计算花名册展示名称。
// Python: _display_name (task_tool_events.py:62)
func subagentEventDisplayName(subagent interfaces.DeepAgentInterface, normalizedType string) string {
	name := ""
	if subagent != nil {
		if card := subagent.Card(); card != nil {
			name = card.Name
		}
	}
	if name == "" {
		name = normalizedType
	}
	if name == "" {
		name = "subagent"
	}
	return name
}

// emitRosterEvent 向父会话流写入一条花名册事件（失败仅告警）。
// Python: _emit_roster_event (task_tool_events.py:67)
func (h *subagentEventHook) emitRosterEvent(
	ctx context.Context,
	parentSession subagenttools.ParentSessionWriter,
	projection map[string]any,
) {
	subagenttools.EmitSubagentUpdated(ctx, parentSession, projection)
}

// buildProjection 构建 subagent_updated 事件投影。
// Python: _build_projection (task_tool_events.py:78)
func (h *subagentEventHook) buildProjection(
	subagentID, normalizedType, displayName, parentSessionID, taskDescription string,
	status subagent_runtime.SubagentStatus,
	revision int,
	createdAtMs float64,
) map[string]any {
	taskRunes := []rune(taskDescription)
	if len(taskRunes) > subagentEventMaxTaskDescriptionChars {
		taskRunes = taskRunes[:subagentEventMaxTaskDescriptionChars]
	}
	return subagenttools.BuildSubagentUpdatedPayload(subagent_runtime.SubagentUpdatedPayloadParams{
		SubagentID:      subagentID,
		SubagentType:    normalizedType,
		DisplayName:     displayName,
		Role:            "",
		ParentSessionID: parentSessionID,
		TaskDescription: string(taskRunes),
		CreatedAtMs:     createdAtMs,
		UpdatedAtMs:     float64(time.Now().UnixNano()) / 1e6,
		ClosedAtMs:      nil,
		Status:          status,
		Revision:        revision,
	})
}

// startRosterHeartbeat 启动花名册心跳 goroutine。
// Python: asyncio.create_task(_run_roster_heartbeat(...)) (task_tool_events.py:318)
func (h *subagentEventHook) startRosterHeartbeat(
	ctx context.Context,
	parentSession subagenttools.ParentSessionWriter,
	subagentID, normalizedType, displayName, parentSessionID, taskText string,
	createdAtMs float64,
) (context.CancelFunc, <-chan struct{}) {
	interval := h.heartbeatInterval
	if interval <= 0 {
		interval = subagentHeartbeatInterval
	}
	heartbeatCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				h.emitRosterEvent(heartbeatCtx, parentSession, h.buildProjection(
					subagentID,
					normalizedType,
					displayName,
					parentSessionID,
					taskText,
					subagent_runtime.RunningStatus(),
					h.nextRevision(subagentID),
					createdAtMs,
				))
			}
		}
	}()
	return cancel, done
}

// stopHeartbeat 取消并等待花名册心跳 goroutine 退出。
// Python: _stop_heartbeat (task_tool_events.py:270)
func (h *subagentEventHook) stopHeartbeat(cancel context.CancelFunc, done <-chan struct{}) {
	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		<-done
	}
}

// newSyncActivityEmitter 创建单次委派的活动事件发射器。
// Python: _SyncActivityEmitter(...) (task_tool_events.py:313)
func newSyncActivityEmitter(
	hook *subagentEventHook,
	parentSession subagenttools.ParentSessionWriter,
	parentSessionID, subagentID string,
) *syncActivityEmitter {
	return &syncActivityEmitter{
		hook:            hook,
		parentSession:   parentSession,
		parentSessionID: parentSessionID,
		subagentID:      subagentID,
	}
}

// ensureProjector 惰性创建活动投影器。
// Python: _SyncActivityEmitter._ensure_projector (task_tool_events.py:132)
func (e *syncActivityEmitter) ensureProjector() *subagent_runtime.ActivityProjector {
	if e.projector == nil {
		e.projector = subagent_runtime.NewActivityProjector(
			e.subagentID,
			subagent_runtime.DefaultSubagentRuntimeConfig(),
		)
	}
	return e.projector
}

// emitActivity 发射一条活动事件（用跨委派序号重编号并写父会话流）。
// Python: _SyncActivityEmitter._emit_activity (task_tool_events.py:170)
func (e *syncActivityEmitter) emitActivity(ctx context.Context, activity subagent_runtime.SubagentActivity) {
	seq := e.hook.nextActivitySeq(e.subagentID)
	if activity.Seq != seq {
		activity.Seq = seq
	}
	projection := activity.ToDict()
	projection["parent_session_id"] = e.parentSessionID
	if err := subagent_runtime.EmitSubagentActivity(ctx, e.parentSession, projection); err != nil {
		e.recordFailure(err)
		return
	}
	e.consecutiveFailures = 0
}

// recordFailure 累加连续失败次数，达到阈值后禁用发射器。
// Python: _SyncActivityEmitter._record_failure (task_tool_events.py:196)
func (e *syncActivityEmitter) recordFailure(err error) {
	e.consecutiveFailures++
	if e.consecutiveFailures >= subagentEventMaxConsecutiveFailures {
		e.disabled = true
		logger.Warn(logComponent).
			Err(err).
			Int("failures", e.consecutiveFailures).
			Msg("[task-tool-events] sync activity emission disabled after consecutive failures")
	}
}
