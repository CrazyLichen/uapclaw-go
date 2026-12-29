package session

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/checkpointer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/controller"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/internal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Session Agent 公开会话，提供用户面向的 API。
// 组合内部层 AgentSession，实现 PreRun→Invoke/Stream→PostRun 完整生命周期。
// 负责：状态读写、流写入、交互、回调触发、检查点持久化。
// Python: openjiuwen/core/session/agent.py (Session)
type Session struct {
	// sessionID 会话唯一标识，Session 自身持有，不依赖 inner
	sessionID string
	// inner 内部 AgentSession 实例
	inner *internal.AgentSession
	// card Agent 身份元数据
	card *agentschema.AgentCard
	// envs 环境变量（通过 WithEnvs 设置）
	// Python: Session.__init__(envs=dict)
	envs map[string]any
	// checkpointer 检查点器（通过 WithCheckpointer option 设置）
	checkpointer interfaces.Checkpointer
	// streamWriterManager 流写入管理器（通过 WithStreamWriterManager 设置）
	// Python: Session.__init__(stream_writer_manager=StreamWriterManager|None)
	// ✅ 5.10 已回填：any → *stream.StreamWriterManager
	streamWriterManager *stream.StreamWriterManager
	// preRunDone PreRun 是否已执行
	preRunDone bool
	// postRunDone PostRun 是否已执行
	postRunDone bool
	// closeStreamOnPostRun PostRun 时是否自动关闭流
	closeStreamOnPostRun bool
	// interaction 交互实例（懒初始化）
	interaction *interaction.SimpleAgentInteraction
	// sourceMetadata 流数据来源元数据
	sourceMetadata map[string]any
	// parentSessionID 拥有本子会话的产品会话标识（血缘，一经绑定不可改）
	// Python: Session._parent_session_id（core/session/agent.py L62-66）
	parentSessionID string
	// teamCacheScope 团队成员的缓存作用域（team_id, agent_id）
	// Python: Session._team_cache_scope（core/session/agent.py L67）
	teamCacheScope *teamCacheScope
}

// teamCacheScope 团队成员缓存作用域：所有成员共享产品会话 id，
// 必须靠 team_id + agent_id 才能推出各自的缓存身份。
// Python: Session._team_cache_scope: tuple[str, str] | None（agent.py L67）
type teamCacheScope struct {
	// teamID 团队标识
	teamID string
	// agentID 成员 agent 标识
	agentID string
}

// SessionOption Session 构造选项函数类型
type SessionOption func(*Session)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

// _ 编译时验证 Session 满足 SessionFacade 接口
var _ interfaces.SessionFacade = (*Session)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSession 创建公开层 Session 实例。
// 默认行为（对齐 Python Session.__init__）：
//   - sessionID: 若未指定，自动生成 UUID
//   - config: 创建默认 Config 并设置 envs，传入 inner
//     ⤵️ 5.12 回填：创建真实 SessionConfig 实例，当前用 map[string]any 占位
//   - checkpointer: 若未通过 WithCheckpointer 设置，使用 checkpointer.GetCheckpointer()
//   - streamWriterManager: 若未通过 WithStreamWriterManager 设置，传 nil 给 inner
//     （inner 会自动创建默认实例，✅ 5.10 已回填）
//   - closeStreamOnPostRun: 默认 true
//   - sourceMetadata: 默认空 map
//
// Python: openjiuwen/core/session/agent.py create_agent_session()
func NewSession(opts ...SessionOption) *Session {
	s := &Session{
		sessionID:            uuid.New().String(),
		closeStreamOnPostRun: true,
		sourceMetadata:       make(map[string]any),
		envs:                 make(map[string]any),
	}
	for _, opt := range opts {
		opt(s)
	}

	// 统一用最终确定的 sessionID 创建一次 AgentSession，
	// 同时注入各组件，对齐 Python AgentSession 的默认行为

	// 1. config：外层创建 SessionConfig + SetEnvs，传给 inner
	//    Python: config = Config(); config.set_envs(envs); self._inner = AgentSession(config=config)
	cfg := config.NewSessionConfig(context.Background())
	if len(s.envs) > 0 {
		cfg.SetEnvs(s.envs)
	}

	// 2. checkpointer：未设置时从全局工厂获取
	//    Python: checkpointer = CheckpointerFactory.get_checkpointer()
	cp := s.checkpointer
	if cp == nil {
		cp = checkpointer.GetCheckpointer()
	}

	// 3. streamWriterManager：外层透传给 inner
	//    Python: self._inner = AgentSession(stream_writer_manager=stream_writer_manager)
	//    未设置时传 nil，由 inner 自动创建默认实例（✅ 5.10 已回填）

	s.inner = internal.NewAgentSession(s.sessionID,
		internal.WithConfig(cfg),
		internal.WithCard(s.card),
		internal.WithCheckpointer(cp),
		internal.WithStreamWriterManager(s.streamWriterManager),
	)

	logger.Info(logComponent).
		Str("action", "new_session").
		Str("session_id", s.sessionID).
		Msg("created public layer Session")

	return s
}

// WithSessionID 设置会话 ID 的选项
func WithSessionID(id string) SessionOption {
	return func(s *Session) {
		s.sessionID = id
	}
}

// WithCard 设置 Agent 身份元数据的选项
func WithCard(card *agentschema.AgentCard) SessionOption {
	return func(s *Session) {
		s.card = card
	}
}

// WithEnvs 设置环境变量的选项。
// 外层 NewSession 会创建默认 Config 并将 envs 写入，再传给 inner。
// Python: Session.__init__(envs=dict[str, Any]=None) → config.set_envs(envs)
func WithEnvs(envs map[string]any) SessionOption {
	return func(s *Session) {
		s.envs = envs
	}
}

// WithCheckpointer 设置检查点器的选项。
// 若不设置，NewSession 默认注入 checkpointer.GetCheckpointer()。
func WithCheckpointer(cp interfaces.Checkpointer) SessionOption {
	return func(s *Session) {
		// 存到临时字段，在 NewSession 创建 inner 时使用
		s.checkpointer = cp
	}
}

// WithStreamWriterManager 设置流写入管理器的选项。
// 外层透传给 inner，由 inner 自动创建默认实例。
// Python: Session.__init__(stream_writer_manager=StreamWriterManager|None)
// ✅ 5.10 已回填：参数类型从 any 改为 *stream.StreamWriterManager
func WithStreamWriterManager(mgr *stream.StreamWriterManager) SessionOption {
	return func(s *Session) {
		s.streamWriterManager = mgr
	}
}

// WithCloseStreamOnPostRun 设置 PostRun 时是否自动关闭流的选项
func WithCloseStreamOnPostRun(v bool) SessionOption {
	return func(s *Session) {
		s.closeStreamOnPostRun = v
	}
}

// WithSourceMetadata 设置流数据来源元数据的选项
func WithSourceMetadata(meta map[string]any) SessionOption {
	return func(s *Session) {
		s.sourceMetadata = meta
	}
}

// WithParentSessionID 设置产品侧父会话标识的选项。
// Python: Session(parent_session_id=...)（core/session/agent.py L62-66）
func WithParentSessionID(parentSessionID string) SessionOption {
	return func(s *Session) {
		s.parentSessionID = normalizeParentSessionID(parentSessionID)
	}
}

// GetSessionID 返回会话唯一标识
func (s *Session) GetSessionID() string {
	return s.sessionID
}

// GetEnv 获取环境变量值。
// Python: Session.get_env(key, default) → self._inner.config().get_env(key, default)
func (s *Session) GetEnv(key string, defaultValue ...any) any {
	cfg := s.inner.Config()
	if cfg == nil {
		return nil
	}
	return cfg.GetEnv(key, defaultValue...)
}

// GetEnvs 获取所有环境变量。
// Python: Session.get_envs() → self._inner.config().get_envs()
func (s *Session) GetEnvs() map[string]any {
	cfg := s.inner.Config()
	if cfg == nil {
		return nil
	}
	return cfg.GetEnvs()
}

// GetSourceMetadata 返回描述会话归属方的元数据副本。
// Python: Session.get_source_metadata (core/session/agent.py L116-118)
func (s *Session) GetSourceMetadata() map[string]any {
	out := make(map[string]any, len(s.sourceMetadata))
	for k, v := range s.sourceMetadata {
		out[k] = v
	}
	return out
}

// GetParentSessionID 返回拥有本子会话的产品会话标识，无血缘返回空串。
// Python: Session.get_parent_session_id (core/session/agent.py L73-75)
func (s *Session) GetParentSessionID() string {
	return s.parentSessionID
}

// BindParentSessionID 在会话开始运行前绑定产品侧父会话。
// 血缘一经设定不可迁移：重复绑定同值幂等，改绑返回错误（调用方持有所有权）。
// Python: Session.bind_parent_session_id (core/session/agent.py L77-100)
func (s *Session) BindParentSessionID(parentSessionID string) error {
	normalized := normalizeParentSessionID(parentSessionID)
	if normalized == "" {
		return nil
	}
	if s.parentSessionID == "" {
		s.parentSessionID = normalized
		return nil
	}
	if s.parentSessionID != normalized {
		return fmt.Errorf("Session parent is already bound to %q; cannot rebind to %q",
			s.parentSessionID, normalized)
	}
	return nil
}

// SetTeamCacheScope 绑定成员会话推导缓存身份所需的团队作用域。
// 两个参数缺一即忽略（对齐 Python 的空值守卫）。
// Python: Session.set_team_cache_scope (core/session/agent.py L120-124)
// GetTeamID 返回团队标识（单 agent 会话恒空串）。
// Python: AgentSession 无 get_team_id（duck-typing 缺席语义 → 空串承载）。
func (s *Session) GetTeamID() string { return "" }

// SetTeamCacheScope 绑定成员会话推导缓存身份所需的团队作用域（两参数缺一即忽略）。
func (s *Session) SetTeamCacheScope(teamID, agentID string) {
	if teamID == "" || agentID == "" {
		return
	}
	s.teamCacheScope = &teamCacheScope{teamID: teamID, agentID: agentID}
}

// GetCacheIdentity 返回本会话拥有的 provider 面向缓存身份。
// 团队子会话必须带成员作用域——所有成员共享产品会话 id；独立子会话用运行时
// 会话 id 作为 cache_id，并可指向显式的产品会话父级。
// Python: Session.get_cache_identity (core/session/agent.py L126-174)
//
// ★ 严格对齐：Python 签名 -> KVCacheIdentity（无 raise），Go 返回单个值。
// 内部 team_member_cache_identity 缺参时 Python 会抛 ValueError 冒泡；Go 侧该
// 错误由本方法按「外层防御性兜底」记 Debug 并回落自指身份（对齐
// react_agent.py:1390-1393 的 try/except），不向外传播。
func (s *Session) GetCacheIdentity() kv_cache.KVCacheIdentity {
	// Python: 1. if self._team_cache_scope is not None: return KVCacheIdentity(...)
	if s.teamCacheScope != nil {
		cacheID, err := kv_cache.TeamMemberCacheIdentity(
			s.sessionID, s.teamCacheScope.teamID, s.teamCacheScope.agentID)
		if err != nil {
			logger.Debug(logComponent).Err(err).Str("session_id", s.sessionID).
				Msg("team member cache identity failed, falling back to self identity")
		} else {
			parentCacheID := s.parentSessionID
			if parentCacheID == "" {
				parentCacheID = s.sessionID
			}
			return kv_cache.KVCacheIdentity{CacheID: cacheID, ParentCacheID: parentCacheID}
		}
	}
	// Python: 2. source_agent_id/source_team_id = self._source_metadata.get(...)
	sourceAgentID, _ := s.sourceMetadata["source_agent_id"].(string)
	sourceTeamID, _ := s.sourceMetadata["source_team_id"].(string)
	// Python: 3. if source_team_id and source_agent_id: return KVCacheIdentity(...)
	if sourceTeamID != "" && sourceAgentID != "" {
		cacheID, err := kv_cache.TeamMemberCacheIdentity(s.sessionID, sourceTeamID, sourceAgentID)
		if err != nil {
			logger.Debug(logComponent).Err(err).Str("session_id", s.sessionID).
				Msg("source team cache identity failed, falling back to self identity")
		} else {
			return kv_cache.KVCacheIdentity{CacheID: cacheID, ParentCacheID: s.sessionID}
		}
	}
	// Python: 4. cache_id/parent_cache_id = self.get_env(...)，并判断 strip 后非空
	cacheID, _ := s.GetEnv(kv_cache.KVCacheAffinitySessionIDEnv).(string)
	parentCacheID, _ := s.GetEnv(kv_cache.KVCacheAffinityParentSessionIDEnv).(string)
	hasCacheID := strings.TrimSpace(cacheID) != ""
	hasParentCacheID := strings.TrimSpace(parentCacheID) != ""
	// Python: 5. if has_cache_id or has_parent_cache_id or self._parent_session_id: ...
	if hasCacheID || hasParentCacheID || s.parentSessionID != "" {
		resolvedCacheID := cacheID
		if resolvedCacheID == "" {
			resolvedCacheID = s.sessionID
		}
		resolvedParent := parentCacheID
		if resolvedParent == "" {
			resolvedParent = s.parentSessionID
		}
		if resolvedParent == "" {
			resolvedParent = resolvedCacheID
		}
		return kv_cache.KVCacheIdentity{CacheID: resolvedCacheID, ParentCacheID: resolvedParent}
	}
	// Python: 6. return KVCacheIdentity(cache_id=self._session_id, parent_cache_id=self._session_id)
	return kv_cache.KVCacheIdentity{CacheID: s.sessionID, ParentCacheID: s.sessionID}
}

// GetAgentID 返回 Agent ID
// Python: AgentSession.agent_id()
func (s *Session) GetAgentID() string {
	if s.card != nil {
		return s.card.AbilityID()
	}
	return ""
}

// GetAgentName 返回 Agent 名称
func (s *Session) GetAgentName() string {
	if s.card != nil {
		return s.card.Name
	}
	return ""
}

// GetAgentDescription 返回 Agent 描述
func (s *Session) GetAgentDescription() string {
	if s.card != nil {
		return s.card.Description
	}
	return ""
}

// Tracer 获取会话追踪器，委托到 inner.Tracer()。
func (s *Session) Tracer() *tracer.Tracer {
	if s.inner == nil {
		return nil
	}
	return s.inner.Tracer()
}

// UpdateState 更新全局状态，委托到 inner.State() 的 SessionState
func (s *Session) UpdateState(data map[string]any) {
	s.inner.State().UpdateGlobal(data)
}

// GetState 获取全局状态值，委托到 inner.State() 的 SessionState
func (s *Session) GetState(key state.StateKey) (any, error) {
	return s.inner.State().GetGlobal(key), nil
}

// DumpState 导出完整状态快照，委托到 inner.State() 的 SessionState
func (s *Session) DumpState() map[string]any {
	return s.inner.State().Dump()
}

// WriteStream 写入标准输出流。
// SessionFacade 接口实现。
// Python: Session.write_stream(data)
func (s *Session) WriteStream(ctx context.Context, data any) error {
	return s.writeStream(data)
}

// WriteCustomStream 写入自定义流。
// SessionFacade 接口实现。
// Python: Session.write_custom_stream(data)
func (s *Session) WriteCustomStream(ctx context.Context, data any) error {
	return s.writeCustomStream(data)
}

// StreamIterator 返回流迭代 channel。
// Python: Session.stream_iterator()
// ✅ 5.10 已回填：StreamWriterManager 实现后填充真实逻辑
func (s *Session) StreamIterator() <-chan stream.Schema {
	mgr := s.inner.StreamWriterManager()
	if mgr == nil {
		ch := make(chan stream.Schema)
		close(ch)
		return ch
	}
	return mgr.StreamOutput()
}

// CloseStream 关闭流发射器。
// Python: Session.close_stream()
// ✅ 5.10 已回填：StreamWriterManager 实现后填充真实逻辑
// ✅ SW-33 已回填：注销该 session 的 StreamWrite 全部回调
func (s *Session) CloseStream() error {
	ctx := context.Background()
	mgr := s.inner.StreamWriterManager()
	if mgr == nil {
		return nil
	}
	// 关闭 emitter，发送 END_FRAME
	_ = mgr.StreamEmitter().Close(ctx)

	// ⤴️ SW-33 回填：注销该 session 的 StreamWrite 全部回调
	// Python: await Runner.callback_framework.unregister_event(event=self._session_id + "write_stream")
	callback.GetCallbackFramework().OffAllCustom(s.GetSessionID() + "write_stream")
	return nil
}

// StreamEmitter 返回会话流发射器（窄访问器）。
// 供交互监督器写入不进 writer 回调链、不经类型白名单的控制帧
// （如 round boundary 哨兵）。Python 通过 session._inner 直达同一对象：
// session._inner.stream_writer_manager().stream_emitter()（deep_agent.py L4490）。
// ⤴️ 9.87 回填
func (s *Session) StreamEmitter() *stream.StreamEmitter {
	if s.inner == nil {
		return nil
	}
	mgr := s.inner.StreamWriterManager()
	if mgr == nil {
		return nil
	}
	return mgr.StreamEmitter()
}

// PreRun 会话预运行：触发 AGENT_SESSION_CREATED 回调 + 检查点预执行。
// 幂等：多次调用只执行一次。
// Python: Session.pre_run()
func (s *Session) PreRun(ctx context.Context, inputs ...map[string]any) error {
	if s.preRunDone {
		return nil
	}

	// 触发 AgentSessionCreated 回调
	var cardValue any
	if s.card != nil {
		cardValue = s.card
	}
	callback.GetCallbackFramework().TriggerSession(ctx, &callback.SessionCallEventData{
		Event:     callback.AgentSessionCreated,
		SessionID: s.GetSessionID(),
		Card:      cardValue,
		Session:   s,
	})

	// 检查点预执行
	if cp := s.inner.Checkpointer(); cp != nil {
		var inputVal any
		if len(inputs) > 0 {
			inputVal = inputs[0]
		}
		if err := cp.PreAgentExecute(ctx, s.inner, inputVal); err != nil {
			return err
		}
	}

	s.preRunDone = true
	logger.Info(logComponent).
		Str("action", "session_pre_run").
		Str("session_id", s.GetSessionID()).
		Msg("Session PreRun completed")

	return nil
}

// PostRun 会话后运行：关闭流 + 提交检查点。
// 幂等：多次调用只执行一次。
// Python: Session.post_run()
// Python 中 commit() 内部 post_agent_execute 抛异常时会向上传播，Go 同样返回 Commit 错误。
func (s *Session) PostRun(ctx context.Context) error {
	if s.postRunDone {
		return nil
	}

	if s.closeStreamOnPostRun {
		_ = s.CloseStream()
	}

	// G-08 修复：不再吞掉 Commit 错误，对齐 Python 异常传播行为
	// G17 修复：commit 失败后不设 postRunDone=true，允许重试 PostRun
	if err := s.Commit(ctx); err != nil {
		logger.Error(logComponent).Err(err).
			Str("action", "session_post_run").
			Str("session_id", s.GetSessionID()).
			Msg("Session PostRun Commit failed")
		return err
	}

	s.postRunDone = true
	logger.Info(logComponent).
		Str("action", "session_post_run").
		Str("session_id", s.GetSessionID()).
		Msg("Session PostRun completed")

	return nil
}

// Commit 提交当前状态到检查点（不关闭流）。
// Python: Session.commit()
func (s *Session) Commit(ctx context.Context) error {
	if cp := s.inner.Checkpointer(); cp != nil {
		return cp.PostAgentExecute(ctx, s.inner)
	}
	return nil
}

// CommitInterrupt 在轮次以中断（ask_user / 工具中断）收尾时落检查点。
// Python: Session.commit_interrupt()（native_harness.py:1481 调用）
//
// 与 Commit 的区别：中断态需要 InterruptAgentExecute 这条专用入口，
// 只写 PostAgentExecute 不会记录"这一轮停在哪个中断上"，冷恢复时无法续。
func (s *Session) CommitInterrupt(ctx context.Context) error {
	if cp := s.inner.Checkpointer(); cp != nil {
		return cp.InterruptAgentExecute(ctx, s.inner)
	}
	return nil
}

// ClearSession 清空所有会话状态并重置生命周期标志。
// 对齐 Python session.clear_session()：
//   - 清除 globalState / agentState / traceState
//   - 释放 checkpointer 资源
//   - 重置 preRunDone / postRunDone 标志
//
// Python: openjiuwen/core/single_agent/agents/react_agent.py clear_session(session_id)
// Python: await Runner.release(session_id=session_id)
// Python: await self.context_engine.clear_context(session_id=session_id)
func (s *Session) ClearSession(ctx context.Context) {
	// 1. 清除状态
	if stateColl, ok := s.inner.State().(*state.AgentStateCollection); ok {
		stateColl.Clear()
	} else if ims, ok := s.inner.State().(*state.InMemoryStateLike); ok {
		ims.Clear()
	}

	// 2. 释放 checkpointer 资源
	// Python: await Runner.release(session_id=session_id)
	//         → await CheckpointerFactory.get_checkpointer().release(session_id)
	if cp := s.inner.Checkpointer(); cp != nil {
		_ = cp.Release(ctx, s.sessionID)
	}

	// 3. 重置生命周期标志（允许 session 被复用）
	s.preRunDone = false
	s.postRunDone = false

	logger.Info(logComponent).
		Str("action", "session_clear").
		Str("session_id", s.sessionID).
		Msg("Session cleared")
}

// Interact 请求用户输入。
// ✅ 5.7 已回填：SimpleAgentInteraction 实现后填充真实逻辑
// Python: Session.interact(value)
func (s *Session) Interact(ctx context.Context, value any) error {
	if s.interaction == nil {
		s.interaction = interaction.NewSimpleAgentInteraction(s.inner)
	}
	return s.interaction.WaitUserInputs(ctx, value)
}

// CreateWorkflowSession 创建子 WorkflowSession。
// 从 AgentSession 的 AgentStateCollection 获取 globalState，
// 包装为 WorkflowCommitState 与 AgentSession 共享全局状态。
// WorkflowSession 的 globalState 更新 commit 后 AgentSession 也能读到。
// Python: Session.create_workflow_session()
func (s *Session) CreateWorkflowSession() *WorkflowSession {
	// 取出 AgentStateCollection 的 globalState（*InMemoryStateLike 实例）
	var workflowState *state.WorkflowCommitState
	if coll, ok := s.inner.State().(*state.AgentStateCollection); ok {
		// 用 globalState 包装为 InMemoryCommitState，与 AgentSession 共享同一个底层实例
		sharedGlobalState := state.NewInMemoryCommitState(coll.GlobalState())
		workflowState = state.NewInMemoryWorkflowState(sharedGlobalState)
	} else {
		workflowState = state.NewInMemoryWorkflowState()
	}

	inner := internal.NewWorkflowSession(
		internal.WithWorkflowParent(s.inner),
		internal.WithWorkflowSessionID(s.inner.SessionID()),
		internal.WithWorkflowState(workflowState),
	)

	return NewWorkflowSession(
		WithWorkflowSessionInner(inner),
		WithWorkflowSessionParent(s.inner),
		WithWorkflowSessionID(s.inner.SessionID()),
	)
}

// CreateAgentSession 创建 Agent 会话实例。
// Python: openjiuwen/core/session/agent.py create_agent_session(session_id, envs, card)
// 用于 AgentSessionContainer.load() 从磁盘恢复会话时创建真实 Session。
func CreateAgentSession(sessionID string, card *agentschema.AgentCard, envs map[string]any) *Session {
	opts := []SessionOption{WithSessionID(sessionID)}
	if card != nil {
		opts = append(opts, WithCard(card))
	}
	if envs != nil {
		opts = append(opts, WithEnvs(envs))
	}
	return NewSession(opts...)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
func init() {
	// 注册 Session 创建函数到 controller 包，解决循环依赖
	// Python: AgentSessionContainer.load → create_agent_session(session_id, card=AgentCard(id=agent_id))
	controller.RegisterSessionCreator(func(sessionID string, card *agentschema.AgentCard, envs map[string]any) controller.StateAccessor {
		return CreateAgentSession(sessionID, card, envs)
	})
}

// normalizeParentSessionID 归一化父会话标识：去空白，空值视为未提供。
// Python: parent_session_id.strip() if isinstance(str) and strip() else None（agent.py L62-66）
func normalizeParentSessionID(parentSessionID string) string {
	return strings.TrimSpace(parentSessionID)
}

// writeStream 写入标准输出流（内部实现）。
// Python: Session.write_stream(data)
// data 接受 any 类型，内部通过 normalizeOutputStream 统一转为 OutputSchema。
// ✅ 5.10 已回填：StreamWriterManager 实现后填充真实逻辑
// ✅ SW-31 已回填：触发自定义 StreamWrite 回调
func (s *Session) writeStream(data any) error {
	ctx := context.Background()
	streamData := normalizeOutputStream(s.tagStreamPayload(data))

	// ⤴️ SW-31 回填：触发自定义 StreamWrite 事件
	// Python: await trigger(self._session_id + "write_stream", data=stream_data)
	callback.GetCallbackFramework().TriggerCustom(ctx,
		s.GetSessionID()+"write_stream",
		map[string]any{"data": streamData},
	)

	mgr := s.inner.StreamWriterManager()
	if mgr == nil {
		return nil
	}
	writer := mgr.GetOutputWriter()
	if writer == nil {
		return nil
	}
	return writer.Write(ctx, streamData)
}

// writeCustomStream 写入自定义流（内部实现）。
// Python: Session.write_custom_stream(data)
// ✅ 5.10 已回填：StreamWriterManager 实现后填充真实逻辑
// ✅ SW-32 已回填：触发自定义 StreamWrite 回调
func (s *Session) writeCustomStream(data any) error {
	ctx := context.Background()
	streamData := s.tagStreamPayload(data)

	// ⤴️ SW-32 回填：触发自定义 StreamWrite 事件
	// Python: await trigger(self._session_id + "write_stream", data=stream_data)
	callback.GetCallbackFramework().TriggerCustom(ctx,
		s.GetSessionID()+"write_stream",
		map[string]any{"data": streamData},
	)

	mgr := s.inner.StreamWriterManager()
	if mgr == nil {
		return nil
	}
	writer := mgr.GetCustomWriter()
	if writer == nil {
		return nil
	}
	schema := normalizeCustomStream(streamData)
	return writer.Write(ctx, schema)
}

// tagStreamPayload 为流数据添加来源元数据。
// Python: Session._tag_stream_payload(data)
// ✅ 5.10 已回填：支持 map[string]any、OutputSchema 和 CustomSchema
func (s *Session) tagStreamPayload(data any) any {
	if len(s.sourceMetadata) == 0 {
		return data
	}
	switch v := data.(type) {
	case map[string]any:
		result := make(map[string]any, len(v)+len(s.sourceMetadata))
		for k, val := range v {
			result[k] = val
		}
		for k, val := range s.sourceMetadata {
			result[k] = val
		}
		return result
	case *stream.OutputSchema:
		// 指针类型：在副本上修改 Payload 注入 sourceMetadata
		payload := v.Payload
		if payloadMap, ok := payload.(map[string]any); ok {
			newPayload := make(map[string]any, len(payloadMap)+len(s.sourceMetadata))
			for k, val := range payloadMap {
				newPayload[k] = val
			}
			for k, val := range s.sourceMetadata {
				newPayload[k] = val
			}
			payload = newPayload
		} else {
			newPayload := make(map[string]any, 1+len(s.sourceMetadata))
			newPayload["value"] = payload
			for k, val := range s.sourceMetadata {
				newPayload[k] = val
			}
			payload = newPayload
		}
		return &stream.OutputSchema{Type: v.Type, Index: v.Index, Payload: payload, IsLastSchema: v.IsLastSchema}
	case stream.OutputSchema:
		payload := v.Payload
		if payloadMap, ok := payload.(map[string]any); ok {
			newPayload := make(map[string]any, len(payloadMap)+len(s.sourceMetadata))
			for k, val := range payloadMap {
				newPayload[k] = val
			}
			for k, val := range s.sourceMetadata {
				newPayload[k] = val
			}
			payload = newPayload
		} else {
			newPayload := make(map[string]any, 1+len(s.sourceMetadata))
			newPayload["value"] = payload
			for k, val := range s.sourceMetadata {
				newPayload[k] = val
			}
			payload = newPayload
		}
		return stream.OutputSchema{Type: v.Type, Index: v.Index, Payload: payload, IsLastSchema: v.IsLastSchema}
	case stream.CustomSchema:
		// Python: CustomSchema 的 extra="allow" 语义下，metadata 合并进 Data 字段
		newData := make(map[string]any, len(v.Data)+len(s.sourceMetadata))
		for k, val := range v.Data {
			newData[k] = val
		}
		for k, val := range s.sourceMetadata {
			newData[k] = val
		}
		return stream.CustomSchema{Type: v.Type, Data: newData}
	default:
		return data
	}
}

// normalizeOutputStream 将流数据统一转为 OutputSchema。
// Python: Session._normalize_output_stream(data)
// ✅ 5.10 已回填：R1 回填
//
// 转换逻辑对齐 Python:
//   - *OutputSchema / OutputSchema → 直接返回（指针解引用为值）
//   - dict 含 type/index/payload → 构造 OutputSchema（对齐 Pydantic model_validate）
//   - 其他 → OutputSchema{Type:"message", Index:0, Payload:data}
func normalizeOutputStream(data any) stream.OutputSchema {
	switch v := data.(type) {
	case *stream.OutputSchema:
		// 指针类型：解引用为值返回（对齐 Python isinstance(data, OutputSchema) 直接 return）
		return *v
	case stream.OutputSchema:
		return v
	case map[string]any:
		// 检查是否包含完整 OutputSchema 字段
		if _, hasType := v["type"]; hasType {
			if _, hasIndex := v["index"]; hasIndex {
				if _, hasPayload := v["payload"]; hasPayload {
					// JSON 反序列化后数值为 float64，先尝试 float64 再尝试 int
					var index int
					switch idx := v["index"].(type) {
					case float64:
						index = int(idx)
					case int:
						index = idx
					}
					typeStr, _ := v["type"].(string)
					return stream.OutputSchema{
						Type:    typeStr,
						Index:   index,
						Payload: v["payload"],
					}
				}
			}
		}
	}
	// 默认构造
	return stream.OutputSchema{Type: "message", Index: 0, Payload: data}
}

// normalizeCustomStream 将流数据统一转为 CustomSchema。
// Python: CustomStreamWriter.write(data) → CustomSchema.model_validate(data)
//
// 转换逻辑对齐 Python:
//   - CustomSchema → 直接返回
//   - dict（字典） → CustomSchema{Type:"custom", Data:dict}
//   - 其他 → CustomSchema{Type:"custom", Data:{"value": data}}
func normalizeCustomStream(data any) stream.CustomSchema {
	switch v := data.(type) {
	case stream.CustomSchema:
		return v
	case map[string]any:
		return stream.CustomSchema{Type: "custom", Data: v}
	default:
		return stream.CustomSchema{Type: "custom", Data: map[string]any{"value": data}}
	}
}
