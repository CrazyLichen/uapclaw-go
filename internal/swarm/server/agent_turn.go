package server

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/observability/turn"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// agent_turn.go 轨迹轮次身份与 root span 的宿主接线辅助。
// Python: interface_deep.py 的 _resolve_trajectory_turn / _continues_current_turn /
// _is_interrupt_resume_dispatch（L16157-16204）。
// 一个 turn = 一个完整 ReAct 循环（turn.py 模块注释）；身份挂 session 而非
// 单条 root span，uapclaw.turn.id 把同一轮的多条 trace 拼回一起。

// ──────────────────────────── 结构体 ────────────────────────────

// metadataTurnSession 会话元数据文件承载的 TurnSession 适配。
// Python: SessionTurnTracker._load/_persist 走 Session state（update_state）；
// Go 的 AgentServer 层拿不到 DeepAgent 的 Session 对象，改用 server 侧会话
// 元数据存储（同份持久语义：跨重启可恢复），偏差登记 spec D-6。
type metadataTurnSession struct {
	sessionID string
}

// GetState 读取 trajectory_turn 键。
// Python: SessionTurnTracker._load（turn.py:196-205；失败按缺席处理由 tracker.load 承担）。
func (m metadataTurnSession) GetState(key state.StateKey) (any, error) {
	metadata := swsession.GetSessionMetadata(m.sessionID)
	if metadata == nil {
		return nil, nil
	}
	return metadata[turn.SessionStateKey], nil
}

// UpdateState 写入 trajectory_turn 键（读改写元数据文件，直写同步）。
// Python: session.update_state（turn.py:207-220 的尽力语义由本实现保证不 panic）。
func (m metadataTurnSession) UpdateState(data map[string]any) {
	metadata := swsession.GetSessionMetadata(m.sessionID)
	if metadata == nil {
		metadata = map[string]any{"session_id": m.sessionID}
	}
	for k, v := range data {
		metadata[k] = v
	}
	// Python: session.update_state —— 仅写本次给定键，其余字段以磁盘为准
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	// 写失败无恢复路径，显式忽略以满足 errcheck
	_ = swsession.WriteSessionMetadata(swsession.GetSessionsDir(), m.sessionID, metadata, swsession.MetadataWriteOptions{
		MergeFields: keys,
	})
}

// Commit 元数据为直写存储，无独立检查点，no-op。
// Python: session.commit（异步检查点）；Go 元数据 Write 即持久。
func (m metadataTurnSession) Commit(_ context.Context) error {
	return nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TurnTrackerFor 返回会话的轮次 tracker（懒建）。
// Python: 每个 session 作用域适配器持有一个 SessionTurnTracker；Go 以
// AgentServer 生命周期内 per-session map 等价。
func (s *AgentServer) TurnTrackerFor(sessionID string) *turn.SessionTurnTracker {
	if sessionID == "" {
		sessionID = "default"
	}
	s.turnTrackersMu.Lock()
	defer s.turnTrackersMu.Unlock()
	tracker, ok := s.turnTrackers[sessionID]
	if !ok {
		tracker = turn.NewSessionTurnTracker()
		s.turnTrackers[sessionID] = tracker
	}
	return tracker
}

// ResolveTrajectoryTurn 解析本次请求 root span 所属的轨迹轮。
// Python: interface_deep.py:16187 _resolve_trajectory_turn —— 经
// _continues_current_turn(request.params) 裁决后续轮或开新轮。
func (s *AgentServer) ResolveTrajectoryTurn(request *schema.AgentRequest, params map[string]any) turn.TurnIdentity {
	sessionID := ""
	if request.SessionID != nil {
		sessionID = *request.SessionID
	}
	return s.TurnTrackerFor(sessionID).Resolve(metadataTurnSession{sessionID: sessionID}, s.continuesCurrentTurn(params, sessionID))
}

// SyncTrajectoryTurn 会话可用后检查点已解析的轮次（直写存储下为 no-op 保底）。
// Python: SessionTurnTracker.sync；Go metadataTurnSession.Commit 为 no-op，
// 保留调用点对齐上游时序。
func (s *AgentServer) SyncTrajectoryTurn(request *schema.AgentRequest) {
	sessionID := ""
	if request.SessionID != nil {
		sessionID = *request.SessionID
	}
	s.TurnTrackerFor(sessionID).Sync(metadataTurnSession{sessionID: sessionID})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// continuesCurrentTurn 该请求是否续接在跑的 ReAct 循环。
// Python: interface_deep.py:16157 _continues_current_turn —— 两类输入留在
// 当前轮：HITL resume（续答 agent 自问的问题）、折入进行中轮次的 steer
// （仅当确有轮次可折入；对空闲会话 steer 自起新循环）。其余全部开新轮，
// 包括 supplement / cancel——它们会放弃在跑的循环再运行新消息。
func (s *AgentServer) continuesCurrentTurn(params map[string]any, sessionID string) bool {
	if runtime.IsInterruptResumeDispatch(params) {
		return true
	}
	mode := sessionpkg.ResolveSessionInputMode(params)
	if mode == nil || *mode != sessionpkg.SessionInputModeSteer {
		return false
	}
	// Python: getattr(self._instance, "active_round", None) is not None。
	// Go 无 adapter 实例，以在飞流任务槽为等价物（偏差 D-6）：supplement /
	// cancel 在运行前取消在飞任务并清槽，空闲会话自然为空。
	return s.hasActiveRound(sessionID)
}

// hasActiveRound 会话是否有在飞轮次（流任务槽非空）。
func (s *AgentServer) hasActiveRound(sessionID string) bool {
	s.sessionStreamTasksMu.Lock()
	defer s.sessionStreamTasksMu.Unlock()
	_, ok := s.sessionStreamTasks[sessionID]
	return ok
}
