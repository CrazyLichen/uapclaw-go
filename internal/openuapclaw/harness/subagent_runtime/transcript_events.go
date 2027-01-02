package subagent_runtime

import (
	"context"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TranscriptEmitter 不丢弃地发射完整保真子代理转写事件。
// Python: TranscriptEmitter (transcript_events.py:39)
type TranscriptEmitter struct {
	// mu 保护 disabled/failures
	mu sync.Mutex
	// session 父会话流写入方
	session StreamWriter
	// config 运行时配置
	config SubagentRuntimeConfig
	// disabled 是否已禁用
	disabled bool
	// consecutiveFailures 连续失败次数
	consecutiveFailures int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubagentMessageEventType 转写流事件类型
	// Python: SUBAGENT_MESSAGE_EVENT_TYPE (transcript_events.py:19)
	SubagentMessageEventType = "subagent_message"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildMessagePayload 构建转写外部载荷（to_dict）。
// Python: build_message_payload (transcript_events.py:24)
func BuildMessagePayload(message SubagentMessage) map[string]any {
	return message.ToDict()
}

// EmitSubagentMessage 将一条转写消息写入父会话流（不吞错）。
// Python: emit_subagent_message (transcript_events.py:28)
func EmitSubagentMessage(ctx context.Context, session StreamWriter, projection map[string]any) error {
	return session.WriteStream(ctx, stream.OutputSchema{
		Type:    SubagentMessageEventType,
		Index:   0,
		Payload: map[string]any{"subagent_message": projection},
	})
}

// NewTranscriptEmitter 创建转写事件发射器。
// Python: TranscriptEmitter.__init__ (transcript_events.py:42)
func NewTranscriptEmitter(session StreamWriter, config SubagentRuntimeConfig) *TranscriptEmitter {
	return &TranscriptEmitter{session: session, config: config}
}

// Disabled 返回发射器是否已禁用。
// Python: TranscriptEmitter.disabled (transcript_events.py:53)
func (e *TranscriptEmitter) Disabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.disabled
}

// Emit 发射一条转写消息；禁用或未启用转写流时跳过，连续失败达阈值后禁用。
// Python: TranscriptEmitter.emit (transcript_events.py:57)
func (e *TranscriptEmitter) Emit(ctx context.Context, message SubagentMessage) {
	e.mu.Lock()
	if e.disabled || !e.config.EnableTranscriptStream {
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()
	if err := EmitSubagentMessage(ctx, e.session, BuildMessagePayload(message)); err != nil {
		e.mu.Lock()
		e.consecutiveFailures++
		failures := e.consecutiveFailures
		if failures >= maxConsecutiveEmitFailures {
			e.disabled = true
			e.mu.Unlock()
			logger.Warn(logComponent).Err(err).
				Int("failures", failures).
				Msg("subagent message emitter disabled after consecutive failures")
			return
		}
		e.mu.Unlock()
		return
	}
	e.mu.Lock()
	e.consecutiveFailures = 0
	e.mu.Unlock()
}
