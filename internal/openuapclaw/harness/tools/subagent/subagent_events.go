package subagent

import (
	"context"
	"reflect"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TaskToolChunkForwarder 同步 TaskTool 子代理流 chunk 转发器。
// Python: task_tool_events._SyncActivityEmitter（forward_chunk/flush）
type TaskToolChunkForwarder interface {
	// ForwardChunk 转发一个子代理流 chunk（映射为活动事件写入父会话流）
	ForwardChunk(ctx context.Context, chunk stream.Schema) error
	// Flush 刷出缓冲的尾部活动事件
	Flush(ctx context.Context)
}

// ParentSessionWriter 父会话写流能力窄接口（同步 TaskTool 事件钩子使用）。
// Python: parent_session.write_stream(...)（task_tool_events.py:187）
type ParentSessionWriter interface {
	// WriteStream 写入父会话流
	WriteStream(ctx context.Context, data any) error
}

// TaskToolEventRequest 同步 TaskTool 事件钩子的入参。
// Python: task_tool_events._invoke_with_event_forwarding 的 kwargs 集合
type TaskToolEventRequest struct {
	// ParentSession 父会话（写流能力窄接口）
	ParentSession ParentSessionWriter
	// ParentSessionID 父会话标识
	ParentSessionID string
	// SubSessionID 子会话标识
	SubSessionID string
	// NormalizedType 归一后的子代理类型
	NormalizedType string
	// DisplayName 展示名称（card.Name 或类型或 "subagent"）
	DisplayName string
	// TaskDescription 任务描述
	TaskDescription string
	// Subagent 创建出的子代理实例
	Subagent interfaces.DeepAgentInterface
	// TaskTool TaskTool 本身（可读属性，如 resilience/card）
	TaskTool any
}

// TaskToolEventHook 同步 TaskTool 观测钩子（产品层注入）。
// 包装子代理执行：执行前发 pending_init，期间心跳发 running，
// 成功发 completed，panic/error 发 errored。
// Python: task_tool_events._PATCH_APPLIED 猴补（Go 改为接口注入，偏差 D-25.8a-2）
type TaskToolEventHook interface {
	// Invoke 包装一次子代理执行
	Invoke(
		ctx context.Context,
		req TaskToolEventRequest,
		run func(forwarder TaskToolChunkForwarder) (map[string]any, error),
	) (map[string]any, error)
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubagentUpdatedEventType 状态更新事件类型（重导出 status_events）
	// Python: SUBAGENT_UPDATED_EVENT_TYPE (status_events.py:21)
	SubagentUpdatedEventType = subagent_runtime.SubagentUpdatedEventType
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// taskToolEventHookMu 保护 taskToolEventHook 的读写
	taskToolEventHookMu sync.RWMutex
	// taskToolEventHook 当前安装的同步 TaskTool 观测钩子（nil = 直通）
	taskToolEventHook TaskToolEventHook
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildSubagentUpdatedPayload 构建 subagent_updated 事件投影。
// Python: build_subagent_updated_payload (status_events.py:96)
func BuildSubagentUpdatedPayload(p subagent_runtime.SubagentUpdatedPayloadParams) map[string]any {
	return subagent_runtime.BuildSubagentUpdatedPayload(p)
}

// EmitSubagentUpdated 向父会话流写入一条 subagent_updated 事件（失败仅告警）。
// Python: emit_subagent_updated (status_events.py:192)
func EmitSubagentUpdated(
	ctx context.Context,
	session subagent_runtime.StreamWriter,
	projection map[string]any,
) {
	subagent_runtime.EmitSubagentUpdated(ctx, session, projection)
}

// IsExternallyClosed 判断状态是否属于外部关闭类。
// Python: is_externally_closed (status_events.py:88)
func IsExternallyClosed(status subagent_runtime.SubagentStatus) bool {
	return subagent_runtime.IsExternallyClosed(status)
}

// IsInstanceClosed 判断状态是否为已关闭。
// Python: is_instance_closed (status_events.py:78)
func IsInstanceClosed(status subagent_runtime.SubagentStatus) bool {
	return subagent_runtime.IsInstanceClosed(status)
}

// IsTurnFinished 判断状态是否为轮次终态。
// Python: is_turn_finished (status_events.py:68)
func IsTurnFinished(status subagent_runtime.SubagentStatus) bool {
	return subagent_runtime.IsTurnFinished(status)
}

// MapStatusToView 将内部状态映射为外部视图字段。
// Python: map_status_to_view (status_events.py:46)
func MapStatusToView(status subagent_runtime.SubagentStatus) map[string]any {
	return subagent_runtime.MapStatusToView(status)
}

// ResolveTurnOutcome 将内部状态映射为持久化轮次结果。
// Python: resolve_turn_outcome (status_events.py:35)
func ResolveTurnOutcome(status subagent_runtime.SubagentStatus) *string {
	return subagent_runtime.ResolveTurnOutcome(status)
}

// SetTaskToolEventHook 安装/清除同步 TaskTool 观测钩子（幂等，nil = 直通）。
// Python: task_tool_events._PATCH_APPLIED 模块级猴补安装（Go 接口注入，偏差 D-25.8a-2）
func SetTaskToolEventHook(h TaskToolEventHook) {
	taskToolEventHookMu.Lock()
	defer taskToolEventHookMu.Unlock()
	if h == nil {
		taskToolEventHook = nil
		return
	}
	value := reflect.ValueOf(h)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		if value.IsNil() {
			taskToolEventHook = nil
			return
		}
	}
	taskToolEventHook = h
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getTaskToolEventHook 返回当前安装的钩子（nil = 无钩子直通）。
// Python: task_tool_events._PATCH_APPLIED 判定
func getTaskToolEventHook() TaskToolEventHook {
	taskToolEventHookMu.RLock()
	defer taskToolEventHookMu.RUnlock()
	return taskToolEventHook
}
