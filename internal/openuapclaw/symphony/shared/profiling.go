package shared

import (
	"fmt"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// logComponent 组件日志常量
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// StageTimer 阶段计时器（对齐 profiling.py:8 StageTimer）。
// Python 侧 logger 为 logging.Logger("index_builder")；Go 侧按日志规则映射组件级日志。
type StageTimer struct {
	scope  string
	start  time.Time
	phases []phaseRecord
}

// phaseRecord 单阶段记录
type phaseRecord struct {
	name      string
	elapsedMS float64
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewStageTimer 构造（对齐 profiling.py:9 __init__；空 scope 回退 "unknown"）
func NewStageTimer(scope string) *StageTimer {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" {
		trimmed = "unknown"
	}
	return &StageTimer{scope: trimmed, start: time.Now()}
}

// RunPhase 执行一个计时阶段（对齐 profiling.py:16 phase contextmanager）。
// 空名回退 "phase"；结束时记录耗时并输出 info 日志。
func (t *StageTimer) RunPhase(name string, fn func()) {
	phaseName := strings.TrimSpace(name)
	if phaseName == "" {
		phaseName = "phase"
	}
	phaseStart := time.Now()
	defer func() {
		elapsedMS := float64(time.Since(phaseStart).Microseconds()) / 1000.0
		t.phases = append(t.phases, phaseRecord{name: phaseName, elapsedMS: elapsedMS})
		logger.Info(logComponent).
			Str("scope", t.scope).
			Str("phase", phaseName).
			Float64("elapsed_ms", elapsedMS).
			Msg("timing")
	}()
	fn()
}

// Finish 输出总耗时与阶段汇总（对齐 profiling.py:31 finish）。
func (t *StageTimer) Finish() {
	totalMS := float64(time.Since(t.start).Microseconds()) / 1000.0
	phasesSummary := "-"
	if len(t.phases) > 0 {
		parts := make([]string, 0, len(t.phases))
		for _, p := range t.phases {
			parts = append(parts, fmt.Sprintf("%s:%.2fms", p.name, p.elapsedMS))
		}
		phasesSummary = strings.Join(parts, "; ")
	}
	logger.Info(logComponent).
		Str("scope", t.scope).
		Float64("total_ms", totalMS).
		Str("phases", phasesSummary).
		Msg("timing")
}
