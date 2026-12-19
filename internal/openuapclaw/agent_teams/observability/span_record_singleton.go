// Package observability 的 span record processor 进程级单例。
// Python: openjiuwen/extensions/observability/demand.py:75-88 get_span_record_processor
// （Go 侧 demand 子包引父包会成环，单例落在本包，语义不变）。
package observability

import "sync"

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// spanRecordProcessorMu 保护 span record processor 槽位。
	spanRecordProcessorMu sync.Mutex
	// spanRecordProcessor 进程级 processor 槽位（nil=未构造）。
	// Python: _SPAN_RECORD_PROCESSOR (demand.py)。
	spanRecordProcessor *SpanRecordProcessor
)

// ──────────────────────────── 导出函数 ────────────────────────────

// GetSpanRecordProcessor 返回进程级 span record processor。
// 首次调用懒构造。Python: demand.py:75-88 get_span_record_processor
func GetSpanRecordProcessor() *SpanRecordProcessor {
	spanRecordProcessorMu.Lock()
	defer spanRecordProcessorMu.Unlock()
	if spanRecordProcessor == nil {
		spanRecordProcessor = NewSpanRecordProcessor()
	}
	return spanRecordProcessor
}
