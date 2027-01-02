package subagent_runtime

import (
	"context"
	"sync"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StatusChannel 单个子代理实例的进程内状态发布/订阅通道。
// Python: StatusChannel (status.py:12)
type StatusChannel struct {
	// mu 保护状态、版本与通知通道
	mu sync.Mutex
	// status 当前状态快照
	status SubagentStatus
	// version 状态版本号（每次 Set 递增）
	version int
	// closed 通道是否已关闭
	closed bool
	// notify 广播通知通道（每次变更关闭并替换，等价 asyncio.Condition.notify_all）
	notify chan struct{}
}

// StatusReceiver 状态接收端，各自追踪已见版本。
// Python: StatusReceiver (status.py:49)
type StatusReceiver struct {
	// channel 关联的状态通道
	channel *StatusChannel
	// seen 已见版本号
	seen int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewStatusChannel 创建状态通道，初始状态缺省为 pending_init。
// Python: StatusChannel.__init__ (status.py:15)
func NewStatusChannel(initial *SubagentStatus) *StatusChannel {
	status := PendingInitStatus()
	if initial != nil {
		status = *initial
	}
	return &StatusChannel{
		status: status,
		notify: make(chan struct{}),
	}
}

// Current 返回当前状态快照。
// Python: StatusChannel.current (status.py:21)
func (c *StatusChannel) Current() SubagentStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Version 返回当前状态版本号。
// Python: StatusChannel.version (status.py:24)
func (c *StatusChannel) Version() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

// Subscribe 创建新的状态接收端。
// Python: StatusChannel.subscribe (status.py:27)
func (c *StatusChannel) Subscribe() *StatusReceiver {
	return &StatusReceiver{channel: c, seen: c.Version()}
}

// Set 发布新状态，递增版本并唤醒全部等待者。
// Python: StatusChannel.set (status.py:30)
func (c *StatusChannel) Set(status SubagentStatus) {
	_ = c.setWithCallback(status, nil)
}

// Close 关闭通道并唤醒全部等待者（不递增版本）。
// Python: StatusChannel.close (status.py:36)
func (c *StatusChannel) Close() {
	c.mu.Lock()
	c.closed = true
	c.broadcastLocked()
	c.mu.Unlock()
}

// WaitForVersionChange 等待版本变化或通道关闭。
// 返回值：最新版本、版本是否发生变化（false 表示仅关闭）。
// Python: StatusChannel.wait_for_version_change (status.py:41)
func (c *StatusChannel) WaitForVersionChange(ctx context.Context, seen int) (int, bool) {
	for {
		c.mu.Lock()
		if c.version != seen || c.closed {
			version := c.version
			changed := c.version != seen
			c.mu.Unlock()
			return version, changed
		}
		waitCh := c.notify
		c.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			c.mu.Lock()
			version := c.version
			changed := c.version != seen
			c.mu.Unlock()
			return version, changed
		}
	}
}

// Current 返回关联通道的当前状态。
// Python: StatusReceiver.current (status.py:56)
func (r *StatusReceiver) Current() SubagentStatus {
	return r.channel.Current()
}

// Changed 等待下一次变化；通道关闭且版本未推进时返回 false。
// Python: StatusReceiver.changed (status.py:59)
func (r *StatusReceiver) Changed(ctx context.Context) bool {
	version, changed := r.channel.WaitForVersionChange(ctx, r.seen)
	r.seen = version
	return changed
}

// WaitForFinal 等待状态进入终态；通道关闭则返回当前状态。
// Python: StatusReceiver.wait_for_final (status.py:65)
func (r *StatusReceiver) WaitForFinal(ctx context.Context) SubagentStatus {
	status := r.Current()
	for !status.IsFinal() {
		if !r.Changed(ctx) {
			return r.Current()
		}
		status = r.Current()
	}
	return status
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// setWithCallback 更新状态并执行同步回调后唤醒等待者。
// Go 并发适配：Python 中状态通知入队后回调的同步前缀会先于等待协程执行；
// Go 侧把广播延后到回调返回，保持等待者看到终态时轮次归档等回调副作用已完成。
func (c *StatusChannel) setWithCallback(status SubagentStatus, callback func() error) error {
	c.mu.Lock()
	c.status = status
	c.version++
	c.mu.Unlock()
	var err error
	if callback != nil {
		err = callback()
	}
	c.mu.Lock()
	c.broadcastLocked()
	c.mu.Unlock()
	return err
}

// broadcastLocked 关闭当前通知通道并替换为新通道（调用方持锁）。
func (c *StatusChannel) broadcastLocked() {
	close(c.notify)
	c.notify = make(chan struct{})
}
