// 提交缝登记表：Symphony 执行图捕获 rail 的进程内提交接收端。
//
// Python 真相源无生产装配（submit_evolution 生产接线随 16.10 观测域），
// Go 侧本登记表是 16.7 装配缝（evolution_rails.go buildSymphonyGraphEvolutionRail）
// 的过渡接收端：rail 构造好 (planned, execution) 对后写入本登记表；
// 16.10 SymphonyRuntime 装配批将把登记表消费端替换为观测入库 + flow 投影。
//
// 诊断落盘缝（D-16.7-5）：环境变量 SYMPHONY_EVOLUTION_SUBMIT_SINK 指向
// JSONL 文件时，每次提交追加一行（跨进程 e2e 断言面；生产留空 = 仅内存）。
//
// 对应 Python 代码：openjiuwen/harness/rails/evolution/symphony_graph_evolution_rail.py
// （SymphonyEvolutionSubmitCallback 协议的生产消费端）。
package evolution

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonySubmitRecord 一次提交的登记条目。
type SymphonySubmitRecord struct {
	// PlannedGraph 计划图信封（可为 nil：无计划 invoke）
	PlannedGraph map[string]any
	// ExecutionGraph 执行图信封
	ExecutionGraph map[string]any
	// SessionID 会话标识
	SessionID string
	// CaptureMode 采集模式（agent/team）
	CaptureMode string
	// ReceivedAt 接收时刻
	ReceivedAt time.Time
}

// registrySubmitter 登记表提交端（SymphonyEvolutionSubmitter 实现）。
type registrySubmitter struct{}

// submitRegistry 提交登记表（进程级单例）。
var submitRegistry = struct {
	// mu 保护 records
	mu sync.Mutex
	// records 按接收序排列（上限截断最旧）
	records []SymphonySubmitRecord
}{}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// submitRegistryCapacity 登记表容量上限（超出丢最旧）
	submitRegistryCapacity = 256
	// submitSinkEnvVar 诊断落盘环境变量（D-16.7-5）
	submitSinkEnvVar = "SYMPHONY_EVOLUTION_SUBMIT_SINK"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewRegistrySubmitter 构造登记表提交端（16.7 装配缝生产实现；
// 16.10 SymphonyRuntime 就位后替换）。
func NewRegistrySubmitter() SymphonyEvolutionSubmitter {
	return registrySubmitter{}
}

// RecordSymphonySubmit 写入一条登记（外部消费方入口）。
func RecordSymphonySubmit(record SymphonySubmitRecord) {
	submitRegistry.mu.Lock()
	defer submitRegistry.mu.Unlock()
	if len(submitRegistry.records) >= submitRegistryCapacity {
		submitRegistry.records = submitRegistry.records[1:]
	}
	submitRegistry.records = append(submitRegistry.records, record)
}

// SymphonySubmitRecords 返回登记快照（按接收序）。
func SymphonySubmitRecords() []SymphonySubmitRecord {
	submitRegistry.mu.Lock()
	defer submitRegistry.mu.Unlock()
	out := make([]SymphonySubmitRecord, len(submitRegistry.records))
	copy(out, submitRegistry.records)
	return out
}

// ResetSymphonySubmitRecords 清空登记表（测试/诊断用）。
func ResetSymphonySubmitRecords() {
	submitRegistry.mu.Lock()
	defer submitRegistry.mu.Unlock()
	submitRegistry.records = nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SubmitEvolution 实现 SymphonyEvolutionSubmitter：登记 + 可选落盘。
func (registrySubmitter) SubmitEvolution(
	_ context.Context, plannedGraph, executionGraph map[string]any, sessionID, captureMode string,
) error {
	RecordSymphonySubmit(SymphonySubmitRecord{
		PlannedGraph:   plannedGraph,
		ExecutionGraph: executionGraph,
		SessionID:      sessionID,
		CaptureMode:    captureMode,
		ReceivedAt:     time.Now(),
	})
	return appendSubmitSink(plannedGraph, executionGraph, sessionID, captureMode)
}

// appendSubmitSink D-16.7-5 诊断落盘：env 指向 JSONL 文件时追加一行。
// 落盘失败只记入返回错误（rail 侧 fail-closed 吞掉并登记质量码），不中断采集。
func appendSubmitSink(plannedGraph, executionGraph map[string]any, sessionID, captureMode string) error {
	sinkPath := os.Getenv(submitSinkEnvVar)
	if sinkPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(sinkPath), 0o755); err != nil {
		return fmt.Errorf("create sink dir: %w", err)
	}
	line := map[string]any{
		"planned_graph":   plannedGraph,
		"execution_graph": executionGraph,
		"session_id":      sessionID,
		"capture_mode":    captureMode,
		"received_at":     time.Now().UTC().Format(time.RFC3339Nano),
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("marshal submit record: %w", err)
	}
	file, err := os.OpenFile(sinkPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open sink: %w", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("write sink: %w", err)
	}
	return nil
}
