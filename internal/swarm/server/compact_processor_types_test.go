package server

import (
	"reflect"
	"testing"
)

// TestManualCompactProcessorTypes_Python对齐 验证手动 /compact 白名单与 Python 同款。
// Python: agent_ws_server.py:294 _MANUAL_COMPACT_PROCESSOR_TYPES。
func TestManualCompactProcessorTypes_Python对齐(t *testing.T) {
	want := []string{"MessageSummaryOffloader", "RoundLevelCompressor"}
	got := []string{manualCompactProcessorOffloader, manualCompactProcessorCompressor}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manual compact processor types = %v, want %v", got, want)
	}
}
