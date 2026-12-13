package harness

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
)

// TestDeepAgentStart_挂载session观测绑定 22.3a 收尾：Start 时绑定共享观测层
// 当前 session（Python deep_agent.py:3953-3960 set_current_session_id），
// attachRunContexts 继承 ctx 级 session id。
func TestDeepAgentStart_挂载session观测绑定(t *testing.T) {
	observability.ResetSpanContextState()
	defer observability.ResetSpanContextState()
	d := newTestDeepAgent()
	sess := session.NewSession(session.WithSessionID("s-223a"))
	if err := d.Start(context.Background(), sess); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer d.Stop(context.Background())
	if got := observability.GetCurrentSessionID(); got != "s-223a" {
		t.Fatalf("GetCurrentSessionID = %q, want s-223a", got)
	}
	ctx := d.attachRunContexts(context.Background())
	if got := observability.SessionIDFromCtx(ctx); got != "s-223a" {
		t.Fatalf("SessionIDFromCtx = %q, want s-223a", got)
	}
}

// TestDeepAgentStop_清理session观测绑定 Stop 对称清理（Python clear_current_session_id）。
func TestDeepAgentStop_清理session观测绑定(t *testing.T) {
	observability.ResetSpanContextState()
	defer observability.ResetSpanContextState()
	d := newTestDeepAgent()
	sess := session.NewSession(session.WithSessionID("s-223a-b"))
	if err := d.Start(context.Background(), sess); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := d.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := observability.GetCurrentSessionID(); got != "" {
		t.Fatalf("Stop 后 GetCurrentSessionID = %q, want 空", got)
	}
}
