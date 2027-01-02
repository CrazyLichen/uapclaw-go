package subagent_runtime

import (
	"context"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StreamWriter 父会话流写入窄接口（*session.Session 满足）。
// Python: Session.write_stream
type StreamWriter interface {
	WriteStream(ctx context.Context, data any) error
}

// ActivityEmitter 有界队列 + 后台 drain 的子代理活动事件发射器。
// Python: ActivityEmitter (activity_events.py:41)
type ActivityEmitter struct {
	// mu 保护 disabled/failures/dropped
	mu sync.Mutex
	// session 父会话流写入方
	session StreamWriter
	// config 运行时配置
	config SubagentRuntimeConfig
	// queue 活动缓冲队列
	queue chan SubagentActivity
	// cancel 停止 drain 循环
	cancel context.CancelFunc
	// done drain 循环退出信号
	done chan struct{}
	// started 是否已启动
	started bool
	// disabled 是否已禁用
	disabled bool
	// consecutiveFailures 连续发射失败次数
	consecutiveFailures int
	// dropped 丢弃的活动数
	dropped int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubagentActivityEventType 活动流事件类型
	// Python: SUBAGENT_ACTIVITY_EVENT_TYPE (activity_events.py:21)
	SubagentActivityEventType = "subagent_activity"
	// maxConsecutiveEmitFailures 连续发射失败禁用阈值
	// Python: _MAX_CONSECUTIVE_FAILURES (activity_events.py:23)
	maxConsecutiveEmitFailures = 3
)

// ──────────────────────────── 全局变量 ────────────────────────────

// logComponent 子代理运行时日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildActivityPayload 构建活动外部载荷（to_dict）。
// Python: build_activity_payload (activity_events.py:26)
func BuildActivityPayload(activity SubagentActivity) map[string]any {
	return activity.ToDict()
}

// EmitSubagentActivity 将一条活动写入父会话流（不吞错）。
// Python: emit_subagent_activity (activity_events.py:30)
func EmitSubagentActivity(ctx context.Context, session StreamWriter, projection map[string]any) error {
	return session.WriteStream(ctx, stream.OutputSchema{
		Type:    SubagentActivityEventType,
		Index:   0,
		Payload: map[string]any{"subagent_activity": projection},
	})
}

// NewActivityEmitter 创建活动事件发射器。
// Python: ActivityEmitter.__init__ (activity_events.py:45)
func NewActivityEmitter(session StreamWriter, config SubagentRuntimeConfig) *ActivityEmitter {
	size := config.ActivityQueueSize
	if size <= 0 {
		size = 1
	}
	return &ActivityEmitter{
		session: session,
		config:  config,
		queue:   make(chan SubagentActivity, size),
	}
}

// Disabled 返回发射器是否已禁用。
// Python: ActivityEmitter.disabled (activity_events.py:60)
func (e *ActivityEmitter) Disabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.disabled
}

// Dropped 返回丢弃的活动计数。
// Python: ActivityEmitter.dropped (activity_events.py:59)
func (e *ActivityEmitter) Dropped() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dropped
}

// Start 启动后台 drain goroutine（幂等）。
// Python: ActivityEmitter.start (activity_events.py:63)
func (e *ActivityEmitter) Start() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.started {
		return
	}
	e.started = true
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.done = make(chan struct{})
	go e.drainLoop(ctx)
}

// Offer 非阻塞投递活动；队列满时丢弃最旧项。
// Python: ActivityEmitter.offer (activity_events.py:69)
func (e *ActivityEmitter) Offer(activity SubagentActivity) {
	e.mu.Lock()
	disabled := e.disabled
	e.mu.Unlock()
	if disabled {
		return
	}
	select {
	case e.queue <- activity:
		return
	default:
	}
	select {
	case <-e.queue:
		e.mu.Lock()
		e.dropped++
		e.mu.Unlock()
	default:
	}
	select {
	case e.queue <- activity:
	default:
		e.mu.Lock()
		e.dropped++
		e.mu.Unlock()
	}
}

// Close 停止 drain goroutine 并等待退出。
// Python: ActivityEmitter.close (activity_events.py:83)
func (e *ActivityEmitter) Close() {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	cancel := e.cancel
	done := e.done
	e.cancel = nil
	e.started = false
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// drainLoop 后台消费活动队列并写入父会话流。
func (e *ActivityEmitter) drainLoop(ctx context.Context) {
	defer close(e.done)
	for {
		select {
		case <-ctx.Done():
			return
		case activity := <-e.queue:
			if err := EmitSubagentActivity(ctx, e.session, BuildActivityPayload(activity)); err != nil {
				e.mu.Lock()
				e.consecutiveFailures++
				failures := e.consecutiveFailures
				if failures >= maxConsecutiveEmitFailures {
					e.disabled = true
					e.mu.Unlock()
					logger.Warn(logComponent).Err(err).
						Int("failures", failures).
						Msg("subagent activity emitter disabled after consecutive failures")
					return
				}
				e.mu.Unlock()
				continue
			}
			e.mu.Lock()
			e.consecutiveFailures = 0
			e.mu.Unlock()
		}
	}
}
