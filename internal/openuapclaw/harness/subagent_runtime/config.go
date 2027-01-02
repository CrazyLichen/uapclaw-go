package subagent_runtime

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentRuntimeConfig 子代理运行时可调上限配置。
// Python: SubagentRuntimeConfig (config.py:25)
type SubagentRuntimeConfig struct {
	// MaxSubagents 父会话内子代理实例上限
	MaxSubagents int
	// MaxConcurrentRunning 同时运行中的子代理上限
	MaxConcurrentRunning int
	// TurnTimeoutS 单轮执行超时（秒）
	TurnTimeoutS float64
	// EnableLRUEviction 是否启用关闭记录 LRU 驱逐
	EnableLRUEviction bool
	// EnableActivityStream 是否启用活动事件流
	EnableActivityStream bool
	// ActivityQueueSize 活动事件队列容量
	ActivityQueueSize int
	// ActivityTextMaxLen 活动摘要最大长度
	ActivityTextMaxLen int
	// ActivityThrottleMs 思考活动节流间隔（毫秒）
	ActivityThrottleMs float64
	// EnableTranscriptStream 是否启用转写事件流
	EnableTranscriptStream bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// TurnTimeoutSecondsDefault 单轮执行默认超时（秒）。
	// Python: TURN_TIMEOUT_S_DEFAULT (config.py:21)
	TurnTimeoutSecondsDefault = 2400.0
	// WaitTimeoutMsDefault wait 默认超时（毫秒）
	// Python: WAIT_TIMEOUT_MS_DEFAULT (config.py:37)
	WaitTimeoutMsDefault = int(TurnTimeoutSecondsDefault * 1000)
	// WaitTimeoutMsMin wait 最小超时（毫秒）
	// Python: WAIT_TIMEOUT_MS_MIN (config.py:38)
	WaitTimeoutMsMin = 10_000
	// WaitTimeoutMsMax wait 最大超时（毫秒）
	// Python: WAIT_TIMEOUT_MS_MAX (config.py:39)
	WaitTimeoutMsMax = 3_600_000
)

// ──────────────────────────── 导出函数 ────────────────────────────

// DefaultSubagentRuntimeConfig 返回与 Python dataclass 默认值一致的运行时配置。
// Python: SubagentRuntimeConfig() (config.py:25-35)
func DefaultSubagentRuntimeConfig() SubagentRuntimeConfig {
	return SubagentRuntimeConfig{
		MaxSubagents:           10,
		MaxConcurrentRunning:   5,
		TurnTimeoutS:           TurnTimeoutSecondsDefault,
		EnableLRUEviction:      true,
		EnableActivityStream:   true,
		ActivityQueueSize:      256,
		ActivityTextMaxLen:     2000,
		ActivityThrottleMs:     500.0,
		EnableTranscriptStream: true,
	}
}
