package observability

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// cleanupInterval 清理最多每 N 次 export 执行一次，摊薄清理延迟。
	// Python: file_exporter.py:_CLEANUP_INTERVAL
	cleanupInterval = 64
	// secondsPerDay 一天的秒数（保留期换算）。
	// Python: file_exporter.py:_SECONDS_PER_DAY
	secondsPerDay = 86400
	// fileExporterLineFormat 按天文件名格式（本地时区，对齐 Python time.strftime）。
	fileExporterLineFormat = "traces-2006-01-02.jsonl"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TraceFileExporter 追加 OTLP JSON 行到 <root_dir>/traces-<YYYY-MM-DD>.jsonl。
// 每行是独立单 span ExportTraceServiceRequest（hex id），可直接 POST /v1/traces 重放；
// 不同 trace 的 span 交错同一文件，摄取端按 traceId/parentSpanId 重建树。
// 配对 BatchSpanProcessor 使用，export 异步批量调用；export() 直写盘无内存缓冲。
// mtime 早于 retention_days 的 trace 文件每 cleanupInterval 次 export 惰性清理一次。
// Python: file_exporter.py:52 TraceFileExporter(SpanExporter)
type TraceFileExporter struct {
	// rootDir 追加根目录（config.traces_dir）
	rootDir string
	// retentionDays 保留天数（0 永久保留）
	retentionDays int
	// lock 串行化追加：BatchSpanProcessor 工作线程与主线程 shutdown 并发
	lock sync.Mutex
	// writeCount export 计数（清理周期触发）
	writeCount int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTraceFileExporter 创建 exporter 并 best-effort 建目录（失败 Warn 不致命）。
// Python: file_exporter.py:__init__
func NewTraceFileExporter(rootDir string, retentionDays int) *TraceFileExporter {
	if retentionDays < 0 {
		retentionDays = 0 // Python max(0, int(retention_days))
	}
	exporter := &TraceFileExporter{
		rootDir:       rootDir,
		retentionDays: retentionDays,
	}
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		logger.Warn(logComponent).Str("traces_dir", rootDir).Err(err).
			Msg("file_exporter: cannot create traces_dir")
	}
	return exporter
}

// ExportSpans 将每个已结束 span 追加为一行到今天的文件。
// 直写盘无缓冲——没有需要 flush 的内存堆积；由 BatchSpanProcessor 异步调用。
// Python: file_exporter.py:export()——OSError 记 Warn 仍成功（不中断导出链）。
func (e *TraceFileExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	var lines []string
	for _, span := range spans {
		// on_end 只在 end 后触发，但防御性丢弃尚未结束的 span
		if span.EndTime().IsZero() {
			continue
		}
		lines = append(lines, encodeSpanLine(span))
	}

	if len(lines) > 0 {
		filePath := filepath.Join(e.rootDir, time.Now().Format(fileExporterLineFormat))
		if err := e.appendLines(filePath, lines); err != nil {
			logger.Warn(logComponent).Str("file_path", filePath).Err(err).
				Msg("file_exporter: append failed")
		}
	}

	e.maybeCleanup()
	return nil // Python SpanExportResult.SUCCESS 语义
}

// ForceFlush no-op：export() 直写盘，无缓冲需要冲刷。
// Python: file_exporter.py:force_flush
func (e *TraceFileExporter) ForceFlush(ctx context.Context) error { return nil }

// Shutdown no-op：无缓冲；最后一次 export() 已落盘。
// Python: file_exporter.py:shutdown
func (e *TraceFileExporter) Shutdown(ctx context.Context) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// appendLines 加锁后逐行追加（串行化：BatchSpanProcessor 工作线程与 shutdown 并发）。
func (e *TraceFileExporter) appendLines(filePath string, lines []string) error {
	e.lock.Lock()
	defer e.lock.Unlock()
	file, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	var builder strings.Builder
	for _, line := range lines {
		builder.WriteString(line)
		builder.WriteString("\n")
	}
	_, err = file.WriteString(builder.String())
	return err
}

// encodeSpanLine 编码单个已结束 span 为一行 OTLP JSON（hex id、无缩进）。
// Python: file_exporter.py:_encode_span_line
func encodeSpanLine(span sdktrace.ReadOnlySpan) string {
	return string(EncodeSpanToOTLPJSON(span))
}

// maybeCleanup 按计数取模触发清理；清理绝不上抛（只 Warn）。
// Python: file_exporter.py:_maybe_cleanup
func (e *TraceFileExporter) maybeCleanup() {
	e.writeCount++
	if e.writeCount%cleanupInterval != 0 {
		return
	}
	if err := e.cleanupOldFiles(); err != nil {
		logger.Warn(logComponent).Err(err).Msg("file_exporter: cleanup failed")
	}
}

// cleanupOldFiles 删除 mtime 早于保留截止线的 trace 文件。
// 列目录阶段的 FileNotFoundError 静默忽略（目录可能尚未建立）；
// 其余 OSError 记 Warn 后继续，单个坏文件不中断整轮清理。
// Python: file_exporter.py:_cleanup_old_files
func (e *TraceFileExporter) cleanupOldFiles() error {
	if e.retentionDays <= 0 {
		return nil
	}
	entries, err := os.ReadDir(e.rootDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 目录可能尚未建立
		}
		logger.Warn(logComponent).Str("dir", e.rootDir).Err(err).
			Msg("file_exporter: cannot list traces dir")
		return nil
	}

	cutoff := time.Now().Add(-time.Duration(e.retentionDays) * time.Second * secondsPerDay)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".jsonl") || entry.IsDir() {
			continue
		}
		filePath := filepath.Join(e.rootDir, entry.Name())
		info, statErr := entry.Info()
		if statErr != nil {
			if os.IsNotExist(statErr) {
				continue // listdir 与 stat 之间被其他进程删除
			}
			logger.Warn(logComponent).Str("file_path", filePath).Err(statErr).
				Msg("file_exporter: cannot stat trace file")
			continue
		}
		if info.ModTime().Before(cutoff) {
			if removeErr := os.Remove(filePath); removeErr != nil && !os.IsNotExist(removeErr) {
				logger.Warn(logComponent).Str("file_path", filePath).Err(removeErr).
					Msg("file_exporter: cannot prune trace file")
			}
		}
	}
	return nil
}
