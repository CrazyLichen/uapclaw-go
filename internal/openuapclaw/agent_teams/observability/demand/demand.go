package demand

import (
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// mu 保护 processor 槽位。Python: _DEMAND_LOCK 语义。
	mu sync.Mutex
	// trajectorySpanProcessor 进程级 processor 槽位（nil=未构造）。
	// Python: _TRAJECTORY_SPAN_PROCESSOR (demand.py:41)。
	trajectorySpanProcessor sdktrace.SpanProcessor
)

// ──────────────────────────── 导出函数 ────────────────────────────

// GetTrajectorySpanProcessor 返回进程级 trajectory span processor。
// 首次调用懒构造（Python: get_trajectory_span_processor demand.py:52-66）。
// Go 侧 max_pending 传 0 = 无上限（对齐 Python 构造默认 None）。
func GetTrajectorySpanProcessor() sdktrace.SpanProcessor {
	mu.Lock()
	defer mu.Unlock()
	if trajectorySpanProcessor != nil {
		return trajectorySpanProcessor
	}
	trajectorySpanProcessor = trajectory.NewTrajectorySpanProcessor(0)
	return trajectorySpanProcessor
}
