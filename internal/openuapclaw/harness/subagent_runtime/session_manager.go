package subagent_runtime

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/checkpointer"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	executionsubject "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/execution_subject"
	subagentlifecycle "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_lifecycle"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentCreateParams 创建/恢复子代理实例的参数（对应 Python create 关键字参数）。
// Python: SubagentSessionManager.create (session_manager.py:102)
type SubagentCreateParams struct {
	// SubagentType 子代理类型
	SubagentType string
	// SubagentID 子代理标识
	SubagentID string
	// ParentSessionID 父会话标识
	ParentSessionID string
	// DisplayName 展示名称
	DisplayName string
	// Role 角色描述
	Role string
	// BrowserCapabilities 浏览器能力列表（⤵️25.8b：Go CreateSubagent 暂无该参数）
	BrowserCapabilities []string
}

// SubagentSessionManagerOptions SubagentSessionManager 构造选项。
// Python: SubagentSessionManager.__init__ 的关键字参数（session_manager.py:57-61）。
type SubagentSessionManagerOptions struct {
	// ParentSession 父会话对象（仅 KVC 运行时传递 ⤵️25.8c）
	ParentSession any
	// StatusChangeHandler 状态变更回调
	StatusChangeHandler func(ctx context.Context, subagentID string, status SubagentStatus) error
	// ActivityHandler 活动回调（同步）
	ActivityHandler func(activity SubagentActivity)
	// TranscriptHandler 转写消息回调
	TranscriptHandler func(ctx context.Context, message SubagentMessage) error
}

// SubagentSessionManager 管理单个父会话下的子代理实例生命周期。
// Python: SubagentSessionManager (session_manager.py:49)
type SubagentSessionManager struct {
	// mu 保护实例表与投影器表（Go 并发偏差 D-25.8a-7）
	mu sync.Mutex
	// parentAgent 父代理执行体
	parentAgent any
	// config 运行时配置
	config SubagentRuntimeConfig
	// runningSemaphore 共享并发槽位信号量
	runningSemaphore chan struct{}
	// parentSession 父会话对象
	parentSession any
	// statusChangeHandler 状态变更回调
	statusChangeHandler func(ctx context.Context, subagentID string, status SubagentStatus) error
	// activityHandler 活动回调
	activityHandler func(activity SubagentActivity)
	// transcriptHandler 转写消息回调
	transcriptHandler func(ctx context.Context, message SubagentMessage) error
	// instances 活跃实例表
	instances map[string]*SubagentInstance
	// instanceOrder 实例插入顺序（对齐 Python dict 顺序）
	instanceOrder []string
	// projectors 实例活动投影器表
	projectors map[string]*ActivityProjector
	// transcriptProjectors 实例转写投影器表
	transcriptProjectors map[string]*TranscriptProjector
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentSessionManager 创建子代理实例管理器。
// Python: SubagentSessionManager.__init__ (session_manager.py:52)
func NewSubagentSessionManager(
	parentAgent any,
	config SubagentRuntimeConfig,
	runningSemaphore chan struct{},
	options SubagentSessionManagerOptions,
) *SubagentSessionManager {
	return &SubagentSessionManager{
		parentAgent:          parentAgent,
		config:               config,
		runningSemaphore:     runningSemaphore,
		parentSession:        options.ParentSession,
		statusChangeHandler:  options.StatusChangeHandler,
		activityHandler:      options.ActivityHandler,
		transcriptHandler:    options.TranscriptHandler,
		instances:            map[string]*SubagentInstance{},
		projectors:           map[string]*ActivityProjector{},
		transcriptProjectors: map[string]*TranscriptProjector{},
	}
}

// Create 创建并启动一个子代理实例。
// Python: SubagentSessionManager.create (session_manager.py:102)
func (m *SubagentSessionManager) Create(ctx context.Context, params SubagentCreateParams) (*SubagentInstance, error) {
	subagent, err := invokeCreateSubagent(m.parentAgent, ctx, params.SubagentType, params.SubagentID)
	if err != nil {
		return nil, err
	}

	envs := map[string]any{}
	if subagentlifecycle.AffinityEnabled(m.parentAgent) {
		envs[kv_cache.KVCacheAffinityParentSessionIDEnv] = params.ParentSessionID
	}

	card := subagentCard(subagent)
	parentSubjectID := "main"
	if ctx != nil {
		if parentSubject := executionsubject.ExecutionSubjectFromCtx(ctx); parentSubject != nil {
			parentSubjectID = parentSubject.SubjectID
		}
	}

	sessionFactory := func() any {
		opts := []session.SessionOption{
			session.WithSessionID(params.SubagentID),
			session.WithParentSessionID(params.ParentSessionID),
		}
		if card != nil {
			opts = append(opts, session.WithCard(card))
		}
		if len(envs) > 0 {
			opts = append(opts, session.WithEnvs(envs))
		}
		// Python: kv_cache_runtime=self._parent_session.get_kv_cache_runtime() if self._parent_session is not None else None
		// ⤵️25.8c：Go Session 暂无 get_kv_cache_runtime / kv_cache_runtime 注入点。
		if !isNilLike(m.parentSession) {
			_ = attrValue(m.parentSession, "get_kv_cache_runtime")
		}
		return session.NewSession(opts...)
	}

	onTurnStart, onTurnFinished := m.buildTurnHooks(
		params.SubagentType,
		params.SubagentID,
		params.ParentSessionID,
	)

	subagentID := params.SubagentID
	onStatusChanged := func(ctx context.Context, status SubagentStatus) error {
		if m.statusChangeHandler != nil {
			return m.statusChangeHandler(ctx, subagentID, status)
		}
		return nil
	}

	projector := NewActivityProjector(subagentID, m.config)
	m.mu.Lock()
	m.projectors[subagentID] = projector
	m.mu.Unlock()
	transcriptProjector := NewTranscriptProjector(subagentID, params.ParentSessionID)
	m.mu.Lock()
	m.transcriptProjectors[subagentID] = transcriptProjector
	m.mu.Unlock()

	var instance *SubagentInstance

	onTurnStreamStart := func(ctx context.Context, op UserInputOp) error {
		if m.transcriptHandler == nil {
			return nil
		}
		message := transcriptProjector.BeginTurn(op.TaskID, op.Query)
		return m.transcriptHandler(ctx, message)
	}

	onTurnStreamEnd := func(ctx context.Context, op UserInputOp, aggregator *TurnOutputAggregator) error {
		if m.activityHandler != nil {
			for _, activity := range projector.FlushPending(op.TaskID) {
				m.activityHandler(activity)
			}
		}
		if m.transcriptHandler == nil {
			return nil
		}
		message := transcriptProjector.EndTurn(op.TaskID, aggregator)
		return m.transcriptHandler(ctx, message)
	}

	onChunk := func(ctx context.Context, chunk any) error {
		if instance == nil {
			return nil
		}
		taskID := instance.CurrentTaskID()
		if m.activityHandler != nil {
			for _, activity := range projector.Project(chunk, taskID) {
				m.activityHandler(activity)
			}
		}
		if m.transcriptHandler != nil {
			message := transcriptProjector.Project(chunk, taskID)
			if message != nil {
				return m.transcriptHandler(ctx, *message)
			}
		}
		return nil
	}

	var onChunkParam func(ctx context.Context, chunk any) error
	if m.activityHandler != nil || m.transcriptHandler != nil {
		onChunkParam = onChunk
	}
	var onTurnStreamStartParam func(ctx context.Context, op UserInputOp) error
	if m.transcriptHandler != nil {
		onTurnStreamStartParam = onTurnStreamStart
	}
	var onTurnStreamEndParam func(ctx context.Context, op UserInputOp, aggregator *TurnOutputAggregator) error
	if m.activityHandler != nil || m.transcriptHandler != nil {
		onTurnStreamEndParam = onTurnStreamEnd
	}

	turnTimeoutS := m.config.TurnTimeoutS
	inst := NewSubagentInstance(SubagentInstanceParams{
		SubagentID:             subagentID,
		SubagentType:           params.SubagentType,
		DisplayName:            params.DisplayName,
		Role:                   params.Role,
		ParentSessionID:        params.ParentSessionID,
		ParentSubjectID:        parentSubjectID,
		Agent:                  subagent,
		SessionFactory:         sessionFactory,
		RunningSemaphore:       m.runningSemaphore,
		OnChunk:                onChunkParam,
		TurnTimeoutS:           &turnTimeoutS,
		IncludeParentSessionID: subagentlifecycle.AffinityEnabled(m.parentAgent),
		OnTurnStart:            onTurnStart,
		OnTurnFinished:         onTurnFinished,
		OnStatusChanged:        onStatusChanged,
		OnTurnStreamStart:      onTurnStreamStartParam,
		OnTurnStreamEnd:        onTurnStreamEndParam,
	})
	instance = inst
	inst.StartWorker()

	m.mu.Lock()
	m.instances[subagentID] = instance
	m.instanceOrder = append(m.instanceOrder, subagentID)
	m.mu.Unlock()
	return instance, nil
}

// Find 按 ID 查找实例（不存在返回 nil）。
// Python: SubagentSessionManager.find (session_manager.py:213)
func (m *SubagentSessionManager) Find(subagentID string) *SubagentInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.instances[subagentID]
}

// Get 按 ID 获取实例（不存在返回 123029 未找到错误）。
// Python: SubagentSessionManager.get (session_manager.py:216)
func (m *SubagentSessionManager) Get(subagentID string) (*SubagentInstance, error) {
	instance := m.Find(subagentID)
	if instance == nil {
		return nil, RaiseSubagentNotFound(subagentID)
	}
	return instance, nil
}

// Remove 摘除实例并关闭其 worker，返回被移除实例（不存在返回 nil）。
// Python: SubagentSessionManager.remove (session_manager.py:222)
func (m *SubagentSessionManager) Remove(subagentID string, reason string) *SubagentInstance {
	m.mu.Lock()
	instance := m.instances[subagentID]
	if instance == nil {
		m.mu.Unlock()
		return nil
	}
	delete(m.instances, subagentID)
	delete(m.projectors, subagentID)
	delete(m.transcriptProjectors, subagentID)
	m.removeOrderLocked(subagentID)
	m.mu.Unlock()
	instance.Shutdown(reason)
	return instance
}

// ListIDs 返回全部活跃实例 ID（按创建顺序）。
// Python: SubagentSessionManager.list_ids (session_manager.py:236)
func (m *SubagentSessionManager) ListIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, len(m.instanceOrder))
	copy(ids, m.instanceOrder)
	return ids
}

// Restore 重建子代理实例（会话历史由 session.pre_run 恢复）。
// Python: SubagentSessionManager.restore (session_manager.py:239)
func (m *SubagentSessionManager) Restore(ctx context.Context, params SubagentCreateParams) (*SubagentInstance, error) {
	existing := m.Find(params.SubagentID)
	if existing != nil && !existing.IsClosed() {
		return existing, nil
	}
	cp := checkpointer.GetCheckpointer()
	exists, err := cp.SessionExists(ctx, params.SubagentID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, RaiseSubagentNotFound(params.SubagentID)
	}
	return m.Create(ctx, params)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildTurnHooks 构建 KVC 亲和的轮次开始/结束钩子。
// Python: SubagentSessionManager._build_turn_hooks (session_manager.py:74)
func (m *SubagentSessionManager) buildTurnHooks(
	subagentType string,
	subagentID string,
	parentSessionID string,
) (
	func(ctx context.Context, session any) error,
	func(ctx context.Context, session any, succeeded bool) error,
) {
	if !subagentlifecycle.AffinityEnabled(m.parentAgent) {
		return nil, nil
	}
	onTurnStart := func(ctx context.Context, sess any) error {
		return subagentlifecycle.PrepareSubagent(ctx, sess, subagentType)
	}
	onTurnFinished := func(ctx context.Context, sess any, succeeded bool) error {
		return subagentlifecycle.FinishSubagentSession(ctx, sess, subagentType, succeeded)
	}
	return onTurnStart, onTurnFinished
}

// removeOrderLocked 从顺序表移除 ID（调用方持锁）。
func (m *SubagentSessionManager) removeOrderLocked(subagentID string) {
	for i, id := range m.instanceOrder {
		if id == subagentID {
			m.instanceOrder = append(m.instanceOrder[:i], m.instanceOrder[i+1:]...)
			return
		}
	}
}

// invokeCreateSubagent 通过反射调用父代理的 CreateSubagent（对齐 Python
// `self._parent_agent.create_subagent(...)` 的鸭子调用；避免 subagent_runtime
// import harness/interfaces 的依赖方向约束）。
func invokeCreateSubagent(parentAgent any, ctx context.Context, subagentType, subagentID string) (any, error) {
	if isNilLike(parentAgent) {
		return nil, fmt.Errorf("parent agent does not support CreateSubagent")
	}
	method := reflect.ValueOf(parentAgent).MethodByName("CreateSubagent")
	if !method.IsValid() {
		return nil, fmt.Errorf("parent agent does not support CreateSubagent")
	}
	mt := method.Type()
	if mt.NumIn() != 3 || mt.NumOut() != 2 {
		return nil, fmt.Errorf("parent agent CreateSubagent signature mismatch")
	}
	args := []reflect.Value{
		reflect.ValueOf(ctx),
		reflect.ValueOf(subagentType),
		reflect.ValueOf(subagentID),
	}
	outs := method.Call(args)
	agent := outs[0].Interface()
	if !outs[1].IsNil() {
		err, _ := outs[1].Interface().(error)
		return nil, err
	}
	return agent, nil
}

// subagentCard 读取子代理的 AgentCard（对齐 Python `subagent.card`）。
func subagentCard(subagent any) *agentschema.AgentCard {
	raw := attrValue(subagent, "card")
	if isNilLike(raw) {
		return nil
	}
	switch card := raw.(type) {
	case *agentschema.AgentCard:
		return card
	case agentschema.AgentCard:
		return &card
	default:
		return nil
	}
}
