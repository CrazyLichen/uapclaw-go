package observability

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestTraceFileExporter_追加与按天切分 两批导出都落到今天的文件，行数与换行对齐。
func TestTraceFileExporter_追加与按天切分(t *testing.T) {
	dir := t.TempDir()
	exporter := NewTraceFileExporter(dir, 7)

	spans := goldenSpans()
	err := exporter.ExportSpans(t.Context(), spans[:1])
	require.NoError(t, err)
	err = exporter.ExportSpans(t.Context(), spans[1:])
	require.NoError(t, err)

	filePath := filepath.Join(dir, "traces-"+time.Now().Format("2006-01-02")+".jsonl")
	data, readErr := os.ReadFile(filePath)
	require.NoError(t, readErr)

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 3)
	for _, line := range lines {
		assert.Contains(t, line, "resourceSpans", "每行应为独立 OTLP JSON")
	}
	assert.True(t, strings.HasSuffix(string(data), "\n"), "文件以换行结尾")
}

// TestTraceFileExporter_保留清理 过期 .jsonl 被删，非 .jsonl 文件不受影响。
func TestTraceFileExporter_保留清理(t *testing.T) {
	dir := t.TempDir()
	exporter := NewTraceFileExporter(dir, 1)

	// 造两个过期文件：一个 .jsonl 一个无关文件
	oldTrace := filepath.Join(dir, "traces-2000-01-01.jsonl")
	oldOther := filepath.Join(dir, "keep-me.txt")
	for _, path := range []string{oldTrace, oldOther} {
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
		stamp := time.Now().AddDate(0, 0, -2)
		require.NoError(t, os.Chtimes(path, stamp, stamp))
	}

	// 灌满清理周期：64 次 export 触发一次清理
	spans := goldenSpans()
	for i := 0; i < 64; i++ {
		require.NoError(t, exporter.ExportSpans(t.Context(), spans[:1]))
	}

	assert.NoFileExists(t, oldTrace, "过期 trace 文件应被删除")
	assert.FileExists(t, oldOther, "非 .jsonl 文件不受清理影响")
}

// TestTraceFileExporter_零保留天数清理恒跳过 retention_days=0 时不删除任何文件。
func TestTraceFileExporter_零保留天数清理恒跳过(t *testing.T) {
	dir := t.TempDir()
	exporter := NewTraceFileExporter(dir, 0)

	oldTrace := filepath.Join(dir, "traces-2000-01-01.jsonl")
	require.NoError(t, os.WriteFile(oldTrace, []byte("x"), 0o644))
	stamp := time.Now().AddDate(0, 0, -2)
	require.NoError(t, os.Chtimes(oldTrace, stamp, stamp))

	spans := goldenSpans()
	for i := 0; i < 64; i++ {
		require.NoError(t, exporter.ExportSpans(t.Context(), spans[:1]))
	}
	assert.FileExists(t, oldTrace, "retention_days=0 应永久保留")
}

// TestTraceFileExporter_防御跳过未结束span end 为零值的 span 不落盘。
func TestTraceFileExporter_防御跳过未结束span(t *testing.T) {
	dir := t.TempDir()
	exporter := NewTraceFileExporter(dir, 7)

	// 零值 end 的只读 span（tracetest 快照），模拟运行中
	recordingStub := tracetest.SpanStub{
		Name: "running", SpanContext: goldenSpans()[0].SpanContext(),
		StartTime: time.Unix(0, 1797088143511545681), EndTime: time.Time{},
		Resource: goldenSpans()[0].Resource(),
	}
	require.NoError(t, exporter.ExportSpans(t.Context(), []sdktrace.ReadOnlySpan{recordingStub.Snapshot()}))

	entries, listErr := os.ReadDir(dir)
	require.NoError(t, listErr)
	assert.Len(t, entries, 0, "无已结束 span 时不产生文件")

	// 已结束 span 正常落盘
	require.NoError(t, exporter.ExportSpans(t.Context(), goldenSpans()[:1]))
	entries, listErr = os.ReadDir(dir)
	require.NoError(t, listErr)
	assert.Len(t, entries, 1)
}

// TestTraceFileExporter_Shutdown与ForceFlush no-op 语义。
func TestTraceFileExporter_Shutdown与ForceFlush(t *testing.T) {
	exporter := NewTraceFileExporter(t.TempDir(), 7)
	assert.NoError(t, exporter.ForceFlush(t.Context()))
	assert.NoError(t, exporter.Shutdown(t.Context()))
}
