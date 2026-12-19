// 已提交轨迹修订提示的进程间投递。
// Python: jiuwenswarm/observability/gateway_hints.py 全量。
// 轨迹 SQLite 写者与浏览器 WebSocket 通道分属不同进程，进程内更新 broker
// 唤不醒 Gateway。本桥只把水位经既有 AgentServer 推送连接搬运过去；
// SQLite 仍是事实源。
package store

import (
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

const hintLogComponent = logger.ComponentChannel

// 推送重试退避常量（Python: :22-24）。
const (
	retryDelaySeconds    = 100 * time.Millisecond
	maxRetryDelaySeconds = 5 * time.Second
)

// GatewayPushSender 经既有 AgentServer 推送面发送一条提示；false/err 即推送失败。
// 偏差 D-22.7-2：Python 经 asyncio loop + call_soon_threadsafe 调度，Go 侧
// 以单一 drain goroutine + channel 等价（deviation 登记 spec §8）。
type GatewayPushSender func(message map[string]any) bool

// TrajectoryGatewayHintBridge 把写者线程的提交搬到 AgentServer→Gateway socket。
// Python: :26-46。
type TrajectoryGatewayHintBridge struct {
	mu          sync.Mutex
	sender      GatewayPushSender
	pending     map[string]CommittedTraceUpdate
	drainWakeup chan struct{}
	wakeupMu    sync.Mutex
	retryDelay  time.Duration
	draining    bool
}

// TrajectoryGatewayHintBridge 全局单例。Python: trajectory_gateway_hint_bridge :199。
var TrajectoryGatewayHintBridgeSingleton = NewTrajectoryGatewayHintBridge()

// NewTrajectoryGatewayHintBridge 构造。
func NewTrajectoryGatewayHintBridge() *TrajectoryGatewayHintBridge {
	return &TrajectoryGatewayHintBridge{
		pending:     map[string]CommittedTraceUpdate{},
		drainWakeup: make(chan struct{}, 1),
		retryDelay:  retryDelaySeconds,
	}
}

// Bind 绑定 AgentServer 的推送面发送器。Python: :48-54 bind。
func (b *TrajectoryGatewayHintBridge) Bind(sender GatewayPushSender) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sender = sender
	b.retryDelay = retryDelaySeconds
}

// NotifyAvailable Gateway 推送连接恢复，立即重试未决提示。Python: :56-63。
func (b *TrajectoryGatewayHintBridge) NotifyAvailable() {
	b.mu.Lock()
	if b.sender == nil {
		b.mu.Unlock()
		return
	}
	b.retryDelay = retryDelaySeconds
	b.mu.Unlock()
	b.wakeupMu.Lock()
	select {
	case b.drainWakeup <- struct{}{}:
	default:
	}
	b.wakeupMu.Unlock()
}

// Unbind 停止后续投递并清空未决。Python: :65-77 unbind。
func (b *TrajectoryGatewayHintBridge) Unbind() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sender = nil
	b.pending = map[string]CommittedTraceUpdate{}
}

// Publish 合并已提交提示并调度无损的发送循环。Python: :79-97。
func (b *TrajectoryGatewayHintBridge) Publish(updates []CommittedTraceUpdate) {
	b.mu.Lock()
	if b.sender == nil {
		b.mu.Unlock()
		return
	}
	for _, update := range updates {
		sessionID := trimSpaceASCII(update.SessionID)
		traceID := trimSpaceASCII(update.TraceID)
		if sessionID == "" || traceID == "" {
			continue
		}
		key := sessionID + "\x00" + traceID
		current, ok := b.pending[key]
		if !ok || watermarksGreater(update, current) {
			b.pending[key] = update
		}
	}
	b.mu.Unlock()
	b.ensureDrain()
}

// ensureDrain 最多一个发送循环。Python: :99-104。
func (b *TrajectoryGatewayHintBridge) ensureDrain() {
	b.mu.Lock()
	if b.draining {
		b.mu.Unlock()
		return
	}
	b.draining = true
	b.mu.Unlock()
	go b.drain()
}

// drain 持续排走先前发送在途时到达的修订。Python: :106-148。
func (b *TrajectoryGatewayHintBridge) drain() {
	defer func() {
		b.mu.Lock()
		b.draining = false
		b.mu.Unlock()
	}()
	for {
		b.mu.Lock()
		sender := b.sender
		if len(b.pending) == 0 || sender == nil {
			b.mu.Unlock()
			return
		}
		var update CommittedTraceUpdate
		for _, pending := range b.pending {
			update = pending
			break
		}
		delete(b.pending, update.SessionID+"\x00"+update.TraceID)
		b.mu.Unlock()
		message := pushMessage(update)
		if sender(message) {
			b.mu.Lock()
			b.retryDelay = retryDelaySeconds
			b.mu.Unlock()
			continue
		}
		b.requeue(update)
		// 指数退避等待重试。
		b.mu.Lock()
		delay := b.retryDelay
		b.retryDelay *= 2
		if b.retryDelay > maxRetryDelaySeconds {
			b.retryDelay = maxRetryDelaySeconds
		}
		b.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-b.wakeupDrain():
		}
	}
}

// wakeupDrain 取唤醒通道。
func (b *TrajectoryGatewayHintBridge) wakeupDrain() chan struct{} {
	return b.drainWakeup
}

// requeue 在 Gateway 重连前保留最新的未发送水位。Python: :150-157。
func (b *TrajectoryGatewayHintBridge) requeue(update CommittedTraceUpdate) {
	key := update.SessionID + "\x00" + update.TraceID
	b.mu.Lock()
	defer b.mu.Unlock()
	current, ok := b.pending[key]
	if !ok || watermarksGreater(update, current) {
		b.pending[key] = update
	}
}

// watermarksGreater 两个提示按双水位比较（记录与帧独立推进，携带新帧的提示
// 不能输给它同批到达的提示）。Python: _watermarks :159-166。
func watermarksGreater(a, b CommittedTraceUpdate) bool {
	if a.Revision != b.Revision {
		return a.Revision > b.Revision
	}
	return a.FrameSeq > b.FrameSeq
}

// pushMessage 组装推送消息。Python: _push_message :168-184。
func pushMessage(update CommittedTraceUpdate) map[string]any {
	requestID := "trajectory:" + update.SessionID + ":" + update.TraceID +
		":" + strconvFormatInt(int64(update.Revision)) + ":" + strconvFormatInt(update.FrameSeq)
	var storeEpoch any
	if update.StoreEpoch != nil {
		storeEpoch = *update.StoreEpoch
	}
	return map[string]any{
		"request_id": requestID,
		"channel_id": "web",
		"session_id": update.SessionID,
		"payload": map[string]any{
			"event_type":  "trace.updated",
			"session_id":  update.SessionID,
			"trace_id":    update.TraceID,
			"revision":    update.Revision,
			"frame_seq":   update.FrameSeq,
			"store_epoch": storeEpoch,
			"lifecycle":   update.Lifecycle,
		},
		"is_complete": false,
	}
}

// PublishUpdates 经全局单例发布（runtime 组合回调用）。
func PublishUpdates(updates []CommittedTraceUpdate) {
	TrajectoryGatewayHintBridgeSingleton.Publish(updates)
}
