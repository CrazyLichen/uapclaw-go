package server

import (
	"context"
	"sync"
	"testing"

	swruntime "github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
)

// recordingProvisionerStopper 记录 provisioner 侧 StopSubagentRuntimes 调用。
type recordingProvisionerStopper struct {
	mu        sync.Mutex
	sessionID string
	channelID string
	reason    string
	calls     int
}

// StopSubagentRuntimes 记录四参调用并返回 nil。
func (s *recordingProvisionerStopper) StopSubagentRuntimes(
	_ context.Context, sessionID, channelID, reason string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.sessionID = sessionID
	s.channelID = channelID
	s.reason = reason
	return nil
}

// 确保测试桩满足 provisioner 的停止器接口。
var _ swruntime.SubagentRuntimeStopper = (*recordingProvisionerStopper)(nil)

// TestStopSubagentRuntimes_archiveStopperAdapter透传channelID 归档桥接不得丢弃 channelID。
func TestStopSubagentRuntimes_archiveStopperAdapter透传channelID(t *testing.T) {
	s, _ := newTestServer(t)
	if s.provisioner == nil {
		t.Fatal("AgentServer 构造后 provisioner 应已装配")
	}
	prev := s.provisioner.SubagentStopper
	rec := &recordingProvisionerStopper{}
	s.provisioner.SubagentStopper = rec
	t.Cleanup(func() { s.provisioner.SubagentStopper = prev })

	adapter := &archiveStopperAdapter{server: s}
	if err := adapter.StopSubagentRuntimes(
		context.Background(), "sess-1", "web-chan", "archive"); err != nil {
		t.Fatalf("StopSubagentRuntimes 返回错误: %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.calls != 1 {
		t.Fatalf("调用次数 = %d，期望 1", rec.calls)
	}
	if rec.sessionID != "sess-1" || rec.channelID != "web-chan" || rec.reason != "archive" {
		t.Fatalf("参数透传错误: session=%q channel=%q reason=%q",
			rec.sessionID, rec.channelID, rec.reason)
	}
}

// TestAssembleArchiveService_装配冒烟 装配后服务可用且注入缝齐备。
// Flushers 经生产缝注入（archive_wiring.go）：delete 路径 finalizer
// 停运行时后先刷盘再删目录（Python _finalize_session_body
// flush_pending_writes(10)），防队列未落盘消息随目录丢失。
func TestAssembleArchiveService_装配冒烟(t *testing.T) {
	s, _ := newTestServer(t)
	if s.archiveService == nil {
		t.Fatal("AgentServer 构造后 archiveService 应已装配")
	}
	// 未在测试态 Start（无恢复循环）：直接 Close 验证不 panic。
	s.archiveService.Close()
}
