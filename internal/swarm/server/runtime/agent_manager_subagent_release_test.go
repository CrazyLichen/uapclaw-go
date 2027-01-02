package runtime

import (
	"errors"
	"testing"
)

// TestReleaseSubagentRuntime_命中owner并透传参数 优先按会话定位 owner 并调 adapter。
func TestReleaseSubagentRuntime_命中owner并透传参数(t *testing.T) {
	am := NewAgentManager()
	ownerAdapter := newFakeAdapter()
	ownerAdapter.hasRuntime = true
	owner := &UapClawSwarm{adapter: ownerAdapter}
	otherAdapter := newFakeAdapter()
	other := &UapClawSwarm{adapter: otherAdapter}
	am.PreSetAgent("web", "agent:normal::", other, "agent", "normal", "")
	am.PreSetAgent("web", "z-owner", owner, "agent", "normal", "")

	if !am.ReleaseSubagentRuntimeForSession("web", "sid-1", "session_deleted") {
		t.Fatal("命中 owner 时应返回 true")
	}
	ownerAdapter.mu.Lock()
	calls := append([]releaseCallRecord(nil), ownerAdapter.releaseCalls...)
	ownerAdapter.mu.Unlock()
	if len(calls) != 1 || calls[0].sessionID != "sid-1" || calls[0].reason != "session_deleted" {
		t.Fatalf("owner adapter 调用参数错误: %+v", calls)
	}
	otherAdapter.mu.Lock()
	otherCalls := len(otherAdapter.releaseCalls)
	otherAdapter.mu.Unlock()
	if otherCalls != 0 {
		t.Fatalf("非 owner adapter 不应被调用，实际 %d 次", otherCalls)
	}
}

// TestReleaseSubagentRuntime_回退GetAgentNoWait 会话未命中时回退通用 agent。
func TestReleaseSubagentRuntime_回退GetAgentNoWait(t *testing.T) {
	am := NewAgentManager()
	a := newFakeAdapter()
	agent := &UapClawSwarm{adapter: a}
	am.PreSetAgent("web", "agent:normal::", agent, "agent", "normal", "")

	if !am.ReleaseSubagentRuntimeForSession("web", "sid-2", "archive") {
		t.Fatal("回退通用 agent 时应返回 true")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.releaseCalls) != 1 || a.releaseCalls[0].sessionID != "sid-2" || a.releaseCalls[0].reason != "archive" {
		t.Fatalf("回退调用参数错误: %+v", a.releaseCalls)
	}
}

// TestReleaseSubagentRuntime_无adapter返回false 未找到 agent 或 adapter 缺失返回 false。
func TestReleaseSubagentRuntime_无adapter返回false(t *testing.T) {
	am := NewAgentManager()
	if am.ReleaseSubagentRuntimeForSession("web", "sid-x", "archive") {
		t.Fatal("无任何 agent 时应返回 false")
	}
	am.PreSetAgent("web", "agent:normal::", &UapClawSwarm{}, "agent", "normal", "")
	if am.ReleaseSubagentRuntimeForSession("web", "sid-x", "archive") {
		t.Fatal("adapter 为 nil 时应返回 false")
	}
}

// TestReleaseSubagentRuntime_adapter报错仍返回true adapter 返回错误仍视为已调用并返回 true。
func TestReleaseSubagentRuntime_adapter报错仍返回true(t *testing.T) {
	am := NewAgentManager()
	a := newFakeAdapter()
	a.hasRuntime = true
	a.releaseErr = errors.New("boom")
	am.PreSetAgent("web", "agent:normal::", &UapClawSwarm{adapter: a}, "agent", "normal", "")

	if !am.ReleaseSubagentRuntimeForSession("web", "sid-3", "session_deleted") {
		t.Fatal("adapter 报错仍应返回 true（吞错契约）")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.releaseCalls) != 1 {
		t.Fatalf("应调用 adapter 一次，实际 %d", len(a.releaseCalls))
	}
}

// TestReleaseSubagentRuntime_空sessionID防御 空白会话标识直接返回 false 且不调 adapter。
func TestReleaseSubagentRuntime_空sessionID防御(t *testing.T) {
	am := NewAgentManager()
	a := newFakeAdapter()
	am.PreSetAgent("web", "agent:normal::", &UapClawSwarm{adapter: a}, "agent", "normal", "")
	if am.ReleaseSubagentRuntimeForSession("web", "   ", "session_deleted") {
		t.Fatal("空白会话标识应返回 false")
	}
	if am.ReleaseSubagentRuntimeForSession("web", "", "session_deleted") {
		t.Fatal("空会话标识应返回 false")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.releaseCalls) != 0 {
		t.Fatalf("空会话标识不应调用 adapter，实际 %d 次", len(a.releaseCalls))
	}
}
