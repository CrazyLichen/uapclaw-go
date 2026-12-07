package server

import (
	"testing"
)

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
