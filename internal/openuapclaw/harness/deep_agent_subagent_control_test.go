package harness

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	observability "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	harnessobservability "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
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

// hasSubagentControlEntry 读取控制表是否含指定会话（测试辅助）。
func hasSubagentControlEntry(agent *DeepAgent, sessionID string) bool {
	agent.subagentControlsMu.Lock()
	defer agent.subagentControlsMu.Unlock()
	_, ok := agent.subagentControls[sessionID]
	return ok
}

// TestDeepAgent_Abort_释放会话控制表 验证 Abort 释放 loopSession 的控制表且幂等、无会话安全。
func TestDeepAgent_Abort_释放会话控制表(t *testing.T) {
	agent := newTestDeepAgent()
	sess := session.NewSession(session.WithSessionID("abort-sess"))
	agent.configMu.Lock()
	agent.loopSession = sess
	agent.configMu.Unlock()

	control := agent.GetSubagentControl("abort-sess")
	if control == nil {
		t.Fatal("前置条件失败：控制表未创建")
	}
	agent.Abort(context.Background())
	if hasSubagentControlEntry(agent, "abort-sess") {
		t.Fatal("Abort 后控制表应被摘除")
	}
	// 重复调用幂等
	agent.Abort(context.Background())

	// 无 loopSession 时不 panic
	emptyAgent := newTestDeepAgent()
	emptyAgent.Abort(context.Background())
}

// TestDeepAgent_releaseSessionSubagentControls_nil与无控制表安全 验证 nil 会话与不存在控制表安全。
func TestDeepAgent_releaseSessionSubagentControls_nil与无控制表安全(t *testing.T) {
	agent := newTestDeepAgent()
	agent.releaseSessionSubagentControls(nil, "test")
	var typedNil *session.Session
	agent.releaseSessionSubagentControls(typedNil, "test")
	agent.releaseSessionSubagentControls(session.NewSession(session.WithSessionID("no-control")), "test")
}

// TestDeepAgent_runTaskLoopStream_取消时释放控制表 验证流式取消时释放会话子代理控制表。
func TestDeepAgent_runTaskLoopStream_取消时释放控制表(t *testing.T) {
	model, err := llm.NewModel(&llmschema.ModelClientConfig{
		ClientID: "test-client", ClientProvider: "OpenAI", APIKey: "test-key",
		APIBase: "http://localhost:0/v1", Timeout: 30, MaxRetries: 1,
	}, &llmschema.ModelRequestConfig{ModelName: "test-model"})
	if err != nil {
		t.Fatalf("创建模型失败: %v", err)
	}
	agent := NewDeepAgent(makeTestCard("deep-stream-release", "test-deep-stream-release"))
	cfg := hschema.NewDeepAgentConfig()
	cfg.Model = model
	cfg.EnableTaskLoop = true
	if err := agent.ConfigureDeepConfig(context.Background(), cfg); err != nil {
		t.Fatalf("ConfigureDeepConfig 失败: %v", err)
	}

	sess := session.NewSession(session.WithSessionID("stream-cancel"))
	if agent.GetSubagentControl("stream-cancel") == nil {
		t.Fatal("前置条件失败：控制表未创建")
	}
	ctx, cancel := context.WithCancel(context.Background())
	invokeInputs := &agentinterfaces.InvokeInputs{Query: agentinterfaces.InvokeQueryString("test")}
	ch, err := agent.runTaskLoopStream(ctx, invokeInputs, sess, nil)
	if err != nil {
		t.Fatalf("runTaskLoopStream 失败: %v", err)
	}
	cancel()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				goto drained
			}
		case <-deadline:
			t.Fatal("等待流关闭超时")
		}
	}
drained:
	if hasSubagentControlEntry(agent, "stream-cancel") {
		t.Fatal("流式取消后控制表应被摘除")
	}
}

// harnessPortTestSpan 观测根 span 测试替身（仅 IsRecording 为 true）。
type harnessPortTestSpan struct {
	trace.Span
}

// IsRecording 返回 true。
func (*harnessPortTestSpan) IsRecording() bool { return true }

// TestDeepAgent_子代理运行时端口装配 校验 harness 装配的 ParentPorts/ObservabilityPort 行为。
func TestDeepAgent_子代理运行时端口装配(t *testing.T) {
	agent := newTestDeepAgent()

	// 配置为空时工作空间根为空、端口齐全
	ports := agent.subagentPorts()
	if ports.CreateSubagent == nil || ports.SubagentSpecs == nil || ports.WorkspaceRoot == nil ||
		ports.AffinityEnabled == nil {
		t.Fatalf("端口未装配完整: %+v", ports)
	}
	if ports.AffinityEnabled() {
		t.Fatal("未注入 KVC 生命周期实现时应关闭亲和")
	}
	if got := ports.WorkspaceRoot(); got != "" {
		t.Fatalf("空配置工作空间=%q", got)
	}
	if _, err := ports.CreateSubagent(context.Background(), "missing_agent", "sub-1"); err == nil {
		t.Fatal("缺失子代理规格应返回错误")
	}

	card := agentschema.NewAgentCard(agentschema.WithAgentName("worker"))
	withCard := &hschema.SubAgentConfig{AgentCard: card, DisplayName: "展示名", Role: "角色"}
	withoutCard := &hschema.SubAgentConfig{DisplayName: "无卡片"}
	agent.deepConfig.Store(&hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{withCard, withoutCard, agent},
		Workspace: &workspace.Workspace{RootPath: "/tmp/port-ws"},
	})
	if got := agent.subagentPorts().WorkspaceRoot(); got != "/tmp/port-ws" {
		t.Fatalf("工作空间根=%q", got)
	}
	specs := agent.subagentSpecInfos()
	if len(specs) != 1 {
		t.Fatalf("规格数=%d，期望 1（跳过无卡片与 DeepAgent 实例）", len(specs))
	}
	if specs[0].AgentCard != card || specs[0].DisplayName != "展示名" || specs[0].Role != "角色" {
		t.Fatalf("规格信息不对: %+v", specs[0])
	}

	// 观测端口：注册/解析/注销与根查询
	obsPort := agent.SubagentObservabilityPort()
	if obsPort.GetRootSpan == nil || obsPort.RegisterRunRootSpan == nil || obsPort.UnregisterRunRootSpan == nil {
		t.Fatalf("观测端口未装配完整: %+v", obsPort)
	}
	span := &harnessPortTestSpan{}
	obsPort.RegisterRunRootSpan(span, "port-child")
	t.Cleanup(func() { obsPort.UnregisterRunRootSpan(span, "port-child") })
	if got := harnessobservability.ResolveRunRootSpan("port-child"); got != span {
		t.Fatalf("子会话根 span 未注册: %v", got)
	}
	obsPort.UnregisterRunRootSpan(span, "port-child")
	if got := harnessobservability.ResolveRunRootSpan("port-child"); got != nil {
		t.Fatalf("注销后仍解析到根 span: %v", got)
	}
	observability.SetRootSpan(span, "port-parent")
	t.Cleanup(func() { observability.ClearRootSpan("port-parent", span) })
	if got := obsPort.GetRootSpan("port-parent"); got != span {
		t.Fatalf("GetRootSpan 未取到父运行根: %v", got)
	}
	if got := obsPort.GetRootSpan("port-unknown"); got != nil {
		t.Fatalf("未知会话根 span=%v", got)
	}
}
