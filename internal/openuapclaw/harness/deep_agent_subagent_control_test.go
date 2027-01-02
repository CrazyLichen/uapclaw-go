package harness

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 测试 ────────────────────────────

// TestDeepAgent_GetSubagentControl_懒创建与父会话绑定 控制表按会话懒创建并绑定父会话写流/状态能力。
func TestDeepAgent_GetSubagentControl_懒创建与父会话绑定(t *testing.T) {
	agent := newTestDeepAgent()
	sess := session.NewSession(session.WithSessionID("parent-a"))
	agent.loopSession = sess

	control := agent.GetSubagentControl("parent-a")
	if control == nil {
		t.Fatal("GetSubagentControl 返回 nil")
	}
	again := agent.GetSubagentControl("parent-a")
	if again != control {
		t.Fatal("同一父会话应复用同一控制表")
	}

	// 绑定父会话后 Flush 应把子代理桶写入父会话状态
	control.Flush()
	raw, err := sess.GetState(state.StringKey(subagent_runtime.SubagentsKey))
	if err != nil {
		t.Fatalf("读取父会话状态失败: %v", err)
	}
	bucket, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("父会话状态未写入子代理桶: %#v", raw)
	}
	if bucket["revision"] != 1 {
		t.Fatalf("bucket revision=%v，期望 1", bucket["revision"])
	}

	if err := agent.ReleaseSubagentControl("parent-a", "test"); err != nil {
		t.Fatalf("ReleaseSubagentControl 返回错误: %v", err)
	}
	recreated := agent.GetSubagentControl("parent-a")
	if recreated == control {
		t.Fatal("释放后应重新创建控制表")
	}
	if err := agent.ReleaseSubagentControl("parent-a", "test"); err != nil {
		t.Fatalf("重复释放返回错误: %v", err)
	}
	if err := agent.ReleaseSubagentControl("never-existed", "test"); err != nil {
		t.Fatalf("释放不存在会话返回错误: %v", err)
	}
}

// TestDeepAgent_SubagentControl_ReleaseAll多会话 释放全部父会话控制表且幂等。
func TestDeepAgent_SubagentControl_ReleaseAll多会话(t *testing.T) {
	agent := newTestDeepAgent()
	controlA := agent.GetSubagentControl("sess-a")
	controlB := agent.GetSubagentControl("sess-b")
	if controlA == nil || controlB == nil || controlA == controlB {
		t.Fatalf("控制表创建异常: a=%p b=%p", controlA, controlB)
	}

	agent.ReleaseAllSubagentControls("rail_uninit")
	if agent.GetSubagentControl("sess-a") == controlA {
		t.Fatal("ReleaseAll 后 sess-a 控制表应被摘除")
	}
	if agent.GetSubagentControl("sess-b") == controlB {
		t.Fatal("ReleaseAll 后 sess-b 控制表应被摘除")
	}
	// 清空后再次释放幂等
	agent.ReleaseAllSubagentControls("rail_uninit")
}

// TestDeepAgent_SubagentControl_ActiveSession与Nil安全 活跃会话登记与按 ID 解析、nil 接收者安全。
func TestDeepAgent_SubagentControl_ActiveSession与Nil安全(t *testing.T) {
	agent := newTestDeepAgent()
	sess := session.NewSession(session.WithSessionID("s-active"))

	agent.registerActiveSession(sess)
	if got := agent.resolveSubagentParentSession("s-active"); got != sess {
		t.Fatalf("resolveSubagentParentSession=%v，期望登记会话", got)
	}
	if got := agent.resolveSubagentParentSession(""); got != nil {
		t.Fatalf("空会话 ID 应返回 nil，实际 %v", got)
	}
	control := agent.GetSubagentControl("s-active")
	control.Flush()
	raw, _ := sess.GetState(state.StringKey(subagent_runtime.SubagentsKey))
	if _, ok := raw.(map[string]any); !ok {
		t.Fatalf("活跃会话未绑定到控制表: %#v", raw)
	}
	agent.unregisterActiveSession(sess)
	if got := agent.resolveSubagentParentSession("s-active"); got != nil {
		t.Fatalf("注销后应返回 nil，实际 %v", got)
	}

	// 交互会话/循环会话按 ID 解析
	interaction := session.NewSession(session.WithSessionID("s-interaction"))
	agent.interactionSession = interaction
	if got := agent.resolveSubagentParentSession("s-interaction"); got != interaction {
		t.Fatalf("交互会话解析失败: %v", got)
	}
	loopSess := session.NewSession(session.WithSessionID("s-loop"))
	agent.loopSession = loopSess
	if got := agent.resolveSubagentParentSession("s-loop"); got != loopSess {
		t.Fatalf("循环会话解析失败: %v", got)
	}

	// nil / typed nil 安全
	agent.registerActiveSession(nil)
	agent.unregisterActiveSession(nil)
	if !sessionFacadeIsNil(nil) {
		t.Fatal("nil 接口应判定为 nil")
	}
	if !sessionFacadeIsNil((*session.Session)(nil)) {
		t.Fatal("typed nil 应判定为 nil")
	}
	if sessionFacadeIsNil(sess) {
		t.Fatal("非空会话不应判定为 nil")
	}
	other := session.NewSession(session.WithSessionID("s-active"))
	if !sameSessionFacade(sess, sess) || sameSessionFacade(sess, other) {
		t.Fatal("sameSessionFacade 判定异常")
	}

	var nilAgent *DeepAgent
	if nilAgent.GetSubagentControl("x") != nil {
		t.Fatal("nil 接收者 GetSubagentControl 应返回 nil")
	}
	if err := nilAgent.ReleaseSubagentControl("x", "r"); err != nil {
		t.Fatalf("nil 接收者释放应返回 nil: %v", err)
	}
	nilAgent.ReleaseAllSubagentControls("r")

	// 清理：释放控制表避免后台发射器泄漏
	_ = agent.ReleaseSubagentControl("s-active", "test")
}
