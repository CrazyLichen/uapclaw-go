package subagent

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// registryFakeSession 控制注册表测试用的父会话替身。
type registryFakeSession struct {
	mu          sync.Mutex
	state       map[string]any
	commitCalls int
}

// registryFakeParent 控制注册表测试用的 DeepAgent 替身。
type registryFakeParent struct {
	*fakeDeepAgentProvider
	mu             sync.Mutex
	controls       map[string]*subagent_runtime.SubagentControl
	sessions       map[string]*registryFakeSession
	setParentCalls int
	releaseErr     error
	releaseCalls   []string
	allReason      string
	allCalls       int
}

// ──────────────────────────── 非导出函数 ────────────────────────────

func newRegistryFakeSession() *registryFakeSession {
	return &registryFakeSession{state: map[string]any{}}
}

func newRegistryFakeParent() *registryFakeParent {
	return &registryFakeParent{
		controls: map[string]*subagent_runtime.SubagentControl{},
		sessions: map[string]*registryFakeSession{},
	}
}

func (s *registryFakeSession) GetState(key state.StateKey) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state[key.String()], nil
}

func (s *registryFakeSession) UpdateState(data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range data {
		s.state[k] = v
	}
}

func (s *registryFakeSession) WriteStream(context.Context, any) error { return nil }

func (s *registryFakeSession) Commit(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCalls++
	return nil
}

// GetSessionID 返回空会话标识（满足 SessionFacade）。
func (s *registryFakeSession) GetSessionID() string { return "" }

// GetAgentID 返回空 agent 标识。
func (s *registryFakeSession) GetAgentID() string { return "" }

// GetTeamID 返回空团队标识。
func (s *registryFakeSession) GetTeamID() string { return "" }

// GetCacheIdentity 返回空缓存身份。
func (s *registryFakeSession) GetCacheIdentity() kv_cache.KVCacheIdentity {
	return kv_cache.KVCacheIdentity{}
}

// GetParentSessionID 返回空父会话标识。
func (s *registryFakeSession) GetParentSessionID() string { return "" }

// DumpState 返回空状态副本。
func (s *registryFakeSession) DumpState() map[string]any { return map[string]any{} }

// WriteCustomStream 空实现。
func (s *registryFakeSession) WriteCustomStream(context.Context, any) error { return nil }

// GetEnv 空实现。
func (s *registryFakeSession) GetEnv(string, ...any) any { return nil }

// Interact 空实现。
func (s *registryFakeSession) Interact(context.Context, any) error { return nil }

// ClearSession 空实现。
func (s *registryFakeSession) ClearSession(context.Context) {}

// ports 构造父代理协作端口（注入 SubagentControl）。
func (p *registryFakeParent) ports() subagent_runtime.ParentPorts {
	return subagent_runtime.ParentPorts{
		CreateSubagent: func(ctx context.Context, subagentType, subSessionID string) (subagent_runtime.SubagentAgent, error) {
			agent, err := p.CreateSubagent(ctx, subagentType, subSessionID)
			if err != nil || agent == nil {
				return nil, err
			}
			return agent.(subagent_runtime.SubagentAgent), nil
		},
		SubagentSpecs: func() []subagent_runtime.SubagentSpecInfo {
			cfg := p.DeepConfig()
			if cfg == nil {
				return nil
			}
			out := make([]subagent_runtime.SubagentSpecInfo, 0, len(cfg.Subagents))
			for _, spec := range cfg.Subagents {
				sub, ok := spec.(*hschema.SubAgentConfig)
				if !ok || sub == nil || sub.AgentCard == nil {
					continue
				}
				out = append(out, subagent_runtime.SubagentSpecInfo{
					AgentCard:   sub.AgentCard,
					DisplayName: sub.DisplayName,
					Role:        sub.Role,
				})
			}
			return out
		},
		WorkspaceRoot: func() string {
			cfg := p.DeepConfig()
			if cfg == nil || cfg.Workspace == nil {
				return ""
			}
			return cfg.Workspace.RootPath
		},
	}
}

func (s *registryFakeSession) commitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitCalls
}

func (p *registryFakeParent) GetSubagentControl(sessionID string) *subagent_runtime.SubagentControl {
	p.mu.Lock()
	defer p.mu.Unlock()
	control := p.controls[sessionID]
	session := p.sessions[sessionID]
	if control != nil {
		if session != nil {
			control.SetParentSession(session)
			p.setParentCalls++
		}
		control.MergePersistedRecords()
		return control
	}
	var parentSession sessioninterfaces.SessionFacade
	if session != nil {
		parentSession = session
	}
	cfg := subagent_runtime.DefaultSubagentRuntimeConfig()
	cfg.EnableActivityStream = false
	cfg.EnableTranscriptStream = false
	control = subagent_runtime.NewSubagentControl(p.ports(), sessionID, cfg, parentSession)
	control.Hydrate()
	p.controls[sessionID] = control
	control.MergePersistedRecords()
	return control
}

func (p *registryFakeParent) ReleaseSubagentControl(sessionID, reason string) error {
	p.mu.Lock()
	p.releaseCalls = append(p.releaseCalls, sessionID+":"+reason)
	if p.releaseErr != nil {
		err := p.releaseErr
		p.mu.Unlock()
		return err
	}
	control := p.controls[sessionID]
	delete(p.controls, sessionID)
	p.mu.Unlock()
	if control != nil {
		control.CancelAll(context.Background(), reason)
	}
	return nil
}

func (p *registryFakeParent) ReleaseAllSubagentControls(reason string) {
	p.mu.Lock()
	p.allReason = reason
	p.allCalls++
	p.mu.Unlock()
	p.mu.Lock()
	ids := make([]string, 0, len(p.controls))
	for id := range p.controls {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	for _, id := range ids {
		_ = p.ReleaseSubagentControl(id, reason)
	}
}

func (p *registryFakeParent) controlCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.controls)
}

func (p *registryFakeParent) lastReleaseCall() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.releaseCalls) == 0 {
		return ""
	}
	return p.releaseCalls[len(p.releaseCalls)-1]
}

// ──────────────────────────── 测试 ────────────────────────────

// TestControlRegistry_懒创建与幂等 首次调用懒创建，二次调用返回同一实例并重新绑定父会话。
func TestControlRegistry_懒创建与幂等(t *testing.T) {
	parent := newRegistryFakeParent()
	sessionA := newRegistryFakeSession()
	sessionB := newRegistryFakeSession()
	parent.sessions["parent_a"] = sessionA

	first := GetSubagentControl(parent, "parent_a")
	if first == nil {
		t.Fatal("GetSubagentControl 返回 nil")
	}
	if parent.setParentCalls != 0 {
		t.Fatalf("首次创建不应调用 SetParentSession，实际 %d 次", parent.setParentCalls)
	}
	second := GetSubagentControl(parent, "parent_a")
	if first != second {
		t.Fatal("同一父会话应返回同一控制表实例")
	}
	if parent.controlCount() != 1 {
		t.Fatalf("控制器数量=%d，期望 1", parent.controlCount())
	}
	if parent.setParentCalls != 1 {
		t.Fatalf("二次调用应调用 SetParentSession 1 次，实际 %d 次", parent.setParentCalls)
	}

	// 切换同会话 ID 的活跃父会话对象：再次取表应触发 SetParentSession，后续写入落新会话。
	parent.sessions["parent_a"] = sessionB
	_ = GetSubagentControl(parent, "parent_a")
	if parent.setParentCalls != 2 {
		t.Fatalf("切换会话后应累计调用 SetParentSession 2 次，实际 %d 次", parent.setParentCalls)
	}
	if err := ReleaseSubagentControl(parent, "parent_a", "test"); err != nil {
		t.Fatalf("ReleaseSubagentControl 返回错误: %v", err)
	}
	if sessionA.commitCount() != 0 {
		t.Fatalf("旧父会话不应收到提交，实际 %d", sessionA.commitCount())
	}
	if sessionB.commitCount() != 1 {
		t.Fatalf("新父会话应收到 1 次提交，实际 %d", sessionB.commitCount())
	}
}

// TestControlRegistry_多会话隔离 不同父会话各自持表，互不影响。
func TestControlRegistry_多会话隔离(t *testing.T) {
	parent := newRegistryFakeParent()
	parent.sessions["parent_a"] = newRegistryFakeSession()
	parent.sessions["parent_b"] = newRegistryFakeSession()

	controlA := GetSubagentControl(parent, "parent_a")
	controlB := GetSubagentControl(parent, "parent_b")
	if controlA == controlB {
		t.Fatal("不同父会话应返回不同控制表")
	}
	if parent.controlCount() != 2 {
		t.Fatalf("控制器数量=%d，期望 2", parent.controlCount())
	}
}

// TestControlRegistry_Release摘表并CancelAll 释放会取消全部子代理并摘除控制表。
func TestControlRegistry_Release摘表并CancelAll(t *testing.T) {
	parent := newRegistryFakeParent()
	session := newRegistryFakeSession()
	parent.sessions["parent_sess"] = session

	control := GetSubagentControl(parent, "parent_sess")
	if err := ReleaseSubagentControl(parent, "parent_sess", "test"); err != nil {
		t.Fatalf("ReleaseSubagentControl 返回错误: %v", err)
	}
	if parent.controlCount() != 0 {
		t.Fatalf("释放后控制器数量=%d，期望 0", parent.controlCount())
	}
	if parent.lastReleaseCall() != "parent_sess:test" {
		t.Fatalf("释放参数=%q，期望 parent_sess:test", parent.lastReleaseCall())
	}
	if session.commitCount() != 1 {
		t.Fatalf("CancelAll 应持久化提交 1 次，实际 %d", session.commitCount())
	}
	// 释放后可重新懒创建新实例
	recreated := GetSubagentControl(parent, "parent_sess")
	if recreated == control {
		t.Fatal("释放后应重新创建控制表实例")
	}
	// 重复释放（不存在）幂等
	if err := ReleaseSubagentControl(parent, "missing", "test"); err != nil {
		t.Fatalf("重复释放应返回 nil，实际 %v", err)
	}
}

// TestControlRegistry_ReleaseAll释放全部 ReleaseAllSubagentControls 释放全部父会话控制表。
func TestControlRegistry_ReleaseAll释放全部(t *testing.T) {
	parent := newRegistryFakeParent()
	sessionA := newRegistryFakeSession()
	sessionB := newRegistryFakeSession()
	parent.sessions["parent_a"] = sessionA
	parent.sessions["parent_b"] = sessionB

	_ = GetSubagentControl(parent, "parent_a")
	_ = GetSubagentControl(parent, "parent_b")

	ReleaseAllSubagentControls(parent, "rail_uninit")
	if parent.controlCount() != 0 {
		t.Fatalf("释放后控制器数量=%d，期望 0", parent.controlCount())
	}
	if parent.allCalls != 1 || parent.allReason != "rail_uninit" {
		t.Fatalf("ReleaseAll 记录 calls=%d reason=%q", parent.allCalls, parent.allReason)
	}
	if sessionA.commitCount() != 1 || sessionB.commitCount() != 1 {
		t.Fatalf("两个父会话各应提交 1 次，实际 a=%d b=%d",
			sessionA.commitCount(), sessionB.commitCount())
	}
}

// TestControlRegistry_错误仅Warn不panic 释放错误向上返回并由注册表记 Warn，nil 安全。
func TestControlRegistry_错误仅Warn不panic(t *testing.T) {
	parent := newRegistryFakeParent()
	parent.releaseErr = errors.New("boom")
	if err := ReleaseSubagentControl(parent, "parent_a", "test"); err == nil {
		t.Fatal("预期返回错误")
	}
	// 重复调用仍不 panic
	_ = ReleaseSubagentControl(parent, "parent_a", "test")

	// nil parent 全部安全
	if GetSubagentControl(nil, "parent_a") != nil {
		t.Fatal("nil parent 应返回 nil")
	}
	if err := ReleaseSubagentControl(nil, "parent_a", "test"); err != nil {
		t.Fatalf("nil parent 释放应返回 nil，实际 %v", err)
	}
	ReleaseAllSubagentControls(nil, "rail_uninit")
}

// TestRequireSubagentSession 校验父会话缺失错误码与文案。
func TestRequireSubagentSession(t *testing.T) {
	if _, err := requireSubagentSession(nil); err == nil {
		t.Fatal("nil 会话应返回错误")
	} else {
		assertBaseErrorStatusForRegistry(t, err, exception.StatusToolSessionToolInvoked)
	}
	sess := &fakeHandlerSess{sessionID: "sess-1"}
	sessionID, err := requireSubagentSession(sess)
	if err != nil {
		t.Fatalf("有效会话不应报错: %v", err)
	}
	if sessionID != "sess-1" {
		t.Fatalf("sessionID=%q，期望 sess-1", sessionID)
	}
}

// assertBaseErrorStatusForRegistry 断言错误状态码与 reason 参数。
func assertBaseErrorStatusForRegistry(t *testing.T, err error, want exception.StatusCode) {
	t.Helper()
	var baseErr *exception.BaseError
	if !errors.As(err, &baseErr) {
		t.Fatalf("错误类型=%T，期望 *exception.BaseError", err)
	}
	if baseErr.Status() != want {
		t.Fatalf("错误码=%v，期望 %v", baseErr.Status(), want)
	}
	if baseErr.Params()["reason"] != "subagent tools require a valid session in kwargs" {
		t.Fatalf("reason=%v", baseErr.Params()["reason"])
	}
}

// TestControlRegistry_编译期接口检查 确保 fake 实现 DeepAgentInterface（新方法由本文件补齐）。
var _ interfaces.DeepAgentInterface = (*registryFakeParent)(nil)
