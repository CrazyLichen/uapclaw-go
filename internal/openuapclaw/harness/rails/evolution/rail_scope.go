package evolution

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// rail_scope.go 演化 rail 的订阅与 scope 窗口机械。
// 对齐 Python: harness/rails/evolution/evolution_rail.py L312-613（_InvokeCapture/
// _scope_windows/_scope_locks/get_trajectory/_project_window/_with_scope_metadata，
// 2026-12-04 快照）。
//
// 偏差 D-25.2b-11：Go 侧 span 源 = rail collector 增量（AfterModelCall/
// AfterToolCall 经 builder.RecordSpan 累积），而非全局 otel provider 的
// processor drain——Go harness 的 LLM/工具 span 尚未全量经 otel 落地。
// 窗口合并/裁剪/投影与上游同构（MergeTrajectories+TrimTrajectoryWindow）。
// 回收条件：观测链 GenAI span 全量经 otel 落地后切换为 processor drain。

// ──────────────────────────── 结构体 ────────────────────────────

// invokeCapture 一次 invoke 的采集登记。
// Python: evolution_rail.py _InvokeCapture。
type invokeCapture struct {
	subscription *trajectory.SubscriptionHandle
	scopeKey     string
	sessionID    string
	memberID     string
	teamID       string
}

// scopeWindowState 一个 scope 的窗口与其游标。
// Python: _scope_windows[key] = Trajectory。
type scopeWindowState struct {
	trajectory *trajectory.Trajectory
}

// ScopeProcessorLike rail 需要的进程级 processor 面（订阅/退订）。
type ScopeProcessorLike interface {
	Subscribe(includeCategories []string, traceID string) (*trajectory.SubscriptionHandle, error)
	Unsubscribe(handle *trajectory.SubscriptionHandle)
	// Drain 排空订阅 pending buffer（Python: processor.drain(subscription)——
	// 22.8 采集面回收：增量权威源，含全部订阅类别）。
	Drain(handle *trajectory.SubscriptionHandle) (*trajectory.Trajectory, []map[string]any)
}

// ──────────────────────────── 枚举 ────────────────────────────
// scopeProcessorLike 内部别名。
type scopeProcessorLike = ScopeProcessorLike

// InjectScopeTrajectoryForTest 测试注入团队 scope 轨迹（评审反馈证据面）。
// 迁移期测试支持（span_helpers.go 同款先例，Python 无对应实现）：
// scopeWindows 仅由真实 AfterInvoke 采集流程填充，评审反馈全链集成测试
// 需要"成员读 SKILL.md 证据"的轨迹前置，经此面注入以驱动守卫。
func (r *EvolutionRail) InjectScopeTrajectoryForTest(sessionID, teamID string, traj *trajectory.Trajectory) {
	key := scopeKeyOf("team", sessionID, "")
	r.scopeMu.Lock()
	if r.scopeWindows == nil {
		r.scopeWindows = map[string]*scopeWindowState{}
	}
	r.scopeWindows[key] = &scopeWindowState{trajectory: traj}
	r.scopeMu.Unlock()
}

// InjectAgentScopeTrajectoryForTest 测试注入 agent scope 轨迹（22.8 采集面
// 回收后 rails/skills 子包测试的统一注入面；builder 已删除）。
// 调用方须先以同 sessionID 完成 BeforeInvoke 使 currentCapture.scopeKey 匹配。
func (r *EvolutionRail) InjectAgentScopeTrajectoryForTest(sessionID string, traj *trajectory.Trajectory) {
	key := scopeKeyOf("agent", sessionID, "")
	r.scopeMu.Lock()
	if r.scopeWindows == nil {
		r.scopeWindows = map[string]*scopeWindowState{}
	}
	r.scopeWindows[key] = &scopeWindowState{trajectory: traj}
	r.scopeMu.Unlock()
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// scopeKeyOf 窗口键（team/agent 互斥）。
// Python: evolution_rail.py _scope_key。
func scopeKeyOf(scope, sessionID, memberID string) string {
	return scope + "\x00" + sessionID + "\x00" + memberID
}

// trajectoryMetadata 构造规范资源元数据信封。
// Python: evolution_rail.py _trajectory_metadata。
func trajectoryMetadata(sessionID, memberID, teamID, memberRole string) map[string]any {
	metadata := map[string]any{
		trajectory.TrajectoryID:                    uuid.NewString(),
		trajectory.TrajectoryProjectionVersionAttr: trajectory.TrajectoryProjectionVersion,
		trajectory.TrajectorySource:                "online",
		trajectory.SessionID:                       sessionID,
	}
	if memberID != "" {
		metadata[trajectory.MemberID] = memberID
	}
	if teamID != "" {
		metadata[trajectory.TeamID] = teamID
	}
	if memberRole != "" {
		metadata["agentteam.agent.role"] = memberRole
	}
	return metadata
}

// withScopeMetadata 用规范信封替换生产方资源属性。
// Python: evolution_rail.py _with_scope_metadata。
func withScopeMetadata(traj *trajectory.Trajectory, metadata map[string]any) (*trajectory.Trajectory, error) {
	payload := traj.ToOTLP()
	resourceSpans, _ := payload["resourceSpans"].([]any)
	for _, rsItem := range resourceSpans {
		resourceSpan, isMap := rsItem.(map[string]any)
		if !isMap {
			continue
		}
		resource, _ := resourceSpan["resource"].(map[string]any)
		if resource == nil {
			resource = map[string]any{}
		}
		resource["attributes"] = trajectory.AttributesFromMap(metadata)
		resourceSpan["resource"] = resource
	}
	return trajectory.FromOTLP(payload)
}

// ──────────────────────────── EvolutionRail 窗口方法 ────────────────────────────

// beginScopeCapture 登记 scope 采集（订阅 + 游标初始化）。
// Python: evolution_rail.py before_invoke 的订阅段（L355-371）。
func (r *EvolutionRail) beginScopeCapture(sessionID, memberID, teamID string) *invokeCapture {
	// capture scope 路由（Python evolution_rail.py _capture_route 子类覆写）：
	// 团队 rail（TeamSkillEvolutionRail）按 team scope 捕获（("team", team_id, session_id)，
	// 上游 _TeamTrajectoryCaptureMixin）；agent rail 恒 agent scope。
	// D-25.2b-17 偏差销账：读侧 D-15.24d-5 已切 team scope，写侧若仍 agent scope
	// 则团队轨迹查询恒空、评审反馈演化证据链断裂（-race/集成实证）。
	scopeKind := "agent"
	if r.teamScopeCapture {
		scopeKind = "team"
		memberID = ""
	}
	capture := &invokeCapture{
		scopeKey:  scopeKeyOf(scopeKind, sessionID, memberID),
		sessionID: sessionID,
		memberID:  memberID,
		teamID:    teamID,
	}
	if processor := r.scopeProcessor(); processor != nil {
		// 订阅当前 rail 关注的类别；trace 未绑定时按活跃订阅语义接收
		//（processor.go OnEnd 路由，D-25.2b-4）。
		if handle, err := processor.Subscribe([]string{"llm", "tool", "event"}, ""); err == nil {
			capture.subscription = handle
		}
	}
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	if r.scopeWindows == nil {
		r.scopeWindows = map[string]*scopeWindowState{}
	}
	if _, exists := r.scopeWindows[capture.scopeKey]; !exists {
		r.scopeWindows[capture.scopeKey] = &scopeWindowState{}
	}
	if r.activeCaptures == nil {
		r.activeCaptures = map[*invokeCapture]struct{}{}
	}
	if r.activeCaptures == nil {
		r.activeCaptures = map[*invokeCapture]struct{}{}
	}
	r.activeCaptures[capture] = struct{}{}
	r.currentCapture = capture
	return capture
}

// currentCaptureSnapshot 加锁读取最近一次采集（兼容旧读面）。
func (r *EvolutionRail) currentCaptureSnapshot() *invokeCapture {
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	return r.currentCapture
}

// isActiveCapture 判断采集是否仍在活跃表内（Python _active_captures 活性检查）。
func (r *EvolutionRail) isActiveCapture(capture *invokeCapture) bool {
	if capture == nil {
		return false
	}
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	_, active := r.activeCaptures[capture]
	return active
}

// captureRouteForCallback 解析回调所属的 scope 定位符（对齐 Python
// evolution_rail.py _capture_route：session.get_agent_id 优先，回退 agent card）。
func (r *EvolutionRail) captureRouteForCallback(cbc *agentinterfaces.AgentCallbackContext) (string, string, string) {
	sessionID := ""
	if cbc != nil {
		if sess := cbc.Session(); sess != nil {
			sessionID = sess.GetSessionID()
		}
		if sessionID == "" {
			switch inp := cbc.Inputs().(type) {
			case *agentinterfaces.InvokeInputs:
				if inp != nil {
					sessionID = inp.ConversationID
				}
			case *agentinterfaces.TaskIterationInputs:
				if inp != nil {
					sessionID = inp.ConversationID
				}
			}
		}
	}
	memberID := ""
	if cbc != nil {
		if sess := cbc.Session(); sess != nil {
			memberID = sess.GetAgentID()
		}
		if memberID == "" {
			if agent := cbc.Agent(); agent != nil {
				if card := agent.Card(); card != nil {
					memberID = card.GetID()
				}
			}
		}
	}
	teamID := r.teamID
	if teamID == "" && cbc != nil {
		if sess := cbc.Session(); sess != nil {
			teamID = sess.GetTeamID()
		}
		if teamID == "" {
			teamID = cbcTeamID(cbc)
		}
	}
	return sessionID, memberID, teamID
}

// captureForCallback 解析回调所属 invoke 的采集（对齐 Python
// EvolutionRail._resolve_capture）：优先 cbc extra 中的 invoke 采集标记
// （Go 侧对齐 ContextVar；ForkForToolCall 继承快照），回退按会话/scope
// 定位；共享 rail 并发会话时互不串位。
func (r *EvolutionRail) captureForCallback(cbc *agentinterfaces.AgentCallbackContext) *invokeCapture {
	if cbc == nil {
		return r.currentCaptureSnapshot()
	}
	if value, ok := cbc.GetExtra(invokeCaptureExtraKey); ok {
		if capture, ok := value.(*invokeCapture); ok && r.isActiveCapture(capture) {
			return capture
		}
	}
	sessionID, memberID, teamID := r.captureRouteForCallback(cbc)
	if sessionID != "" {
		return r.resolveCaptureByScope(sessionID, memberID, teamID)
	}
	if capture := r.currentCaptureSnapshot(); r.isActiveCapture(capture) {
		return capture
	}
	return nil
}

// captureMatches 判定采集是否匹配全部给定 scope 定位符。
// Python: evolution_rail.py _capture_matches（:623-637，staticmethod）。
// Python 还要求采集仍在活跃表内（subscription is capture）；Go 的 currentCapture
// 在 endScopeCapture 时同步清空，等价承载该活性判定。
func captureMatches(capture *invokeCapture, sessionID, memberID, teamID string) bool {
	if sessionID != "" && capture.sessionID != sessionID {
		return false
	}
	if memberID != "" && capture.memberID != memberID {
		return false
	}
	if teamID != "" && capture.teamID != teamID {
		return false
	}
	return true
}

// findActiveCapture 返回精确 scope 键下唯一的活跃采集（无则 nil）。
// Python: evolution_rail.py _find_active_capture（:639-646）。
func (r *EvolutionRail) findActiveCapture(scopeKey string) *invokeCapture {
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	var match *invokeCapture
	count := 0
	for capture := range r.activeCaptures {
		if capture.scopeKey == scopeKey {
			match = capture
			count++
		}
	}
	if count == 1 {
		return match
	}
	if count > 1 {
		logger.Warn(logComponent).
			Str("scope_key", scopeKey).
			Msg("multiple active trajectory captures match scope")
	}
	return nil
}

// resolveCaptureByScope 显式 scope 定位解析活跃采集。
// Python: evolution_rail.py _resolve_capture（:658-711）——先匹配当前采集，
// 再按 scope_key 查活跃采集表；都未命中返回 nil。
func (r *EvolutionRail) resolveCaptureByScope(sessionID, memberID, teamID string) *invokeCapture {
	capture := r.currentCaptureSnapshot()
	if r.isActiveCapture(capture) && captureMatches(capture, sessionID, memberID, teamID) {
		return capture
	}
	if sessionID == "" {
		return nil
	}
	var scopeKey string
	if r.teamScopeCapture {
		scopeKey = scopeKeyOf("team", sessionID, "")
	} else {
		scopeKey = scopeKeyOf("agent", sessionID, memberID)
	}
	if capture := r.findActiveCapture(scopeKey); capture != nil &&
		captureMatches(capture, sessionID, memberID, teamID) {
		return capture
	}
	return nil
}

// endScopeCapture 收口：释放订阅，窗口保留（上游同语义）。
// Python: evolution_rail.py after_invoke finally 段 + uninit。
func (r *EvolutionRail) endScopeCapture(capture *invokeCapture) {
	if capture == nil {
		return
	}
	if processor := r.scopeProcessor(); processor != nil && capture.subscription != nil {
		processor.Unsubscribe(capture.subscription)
	}
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	delete(r.activeCaptures, capture)
	if r.currentCapture == capture {
		r.currentCapture = nil
	}
}

// scopeProcessor 返回进程级 processor（demand 懒构造；evolution→demand
// 无环，直接引用。Python: rail 持有注入的 processor 实例）。
func (r *EvolutionRail) scopeProcessor() ScopeProcessorLike {
	if p := demand.GetTrajectorySpanProcessor(); p != nil {
		if tp, ok := p.(*trajectory.TrajectorySpanProcessor); ok {
			return tp
		}
	}
	return nil
}

// mergeIncrement 把增量轨迹合并进 scope 窗口并裁剪。
// Python: evolution_rail.py:732 _merge_clean_increment（merge_trajectories +
// trim_trajectory_window + 写回 scope_windows）。
func (r *EvolutionRail) mergeIncrement(capture *invokeCapture, increment *trajectory.Trajectory) (*trajectory.Trajectory, error) {
	if capture == nil {
		return nil, nil
	}
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	state := r.scopeWindows[capture.scopeKey]
	if state == nil {
		state = &scopeWindowState{}
		r.scopeWindows[capture.scopeKey] = state
	}
	merged, err := r.mergeWindowLocked(state.trajectory, increment)
	if err != nil {
		return nil, err
	}
	state.trajectory = merged
	return state.trajectory, nil
}

// mergeWindowLocked 窗口合并 + 裁剪（持锁调用）。
// Python: _merge_clean_increment 的 merge_trajectories + trim_trajectory_window。
func (r *EvolutionRail) mergeWindowLocked(current *trajectory.Trajectory, increment *trajectory.Trajectory) (*trajectory.Trajectory, error) {
	if increment == nil {
		return current, nil
	}
	incrementPayload := additionsToPayload(trajectory.IterSpans(increment.ToOTLP()))
	var merged *trajectory.Trajectory
	var err error
	if current != nil {
		merged, err = trajectory.MergeTrajectories(current.ToOTLP(), incrementPayload)
	} else {
		merged, err = trajectory.MergeTrajectories(incrementPayload)
	}
	if err != nil {
		return nil, err
	}
	trimmed, err := trajectory.TrimTrajectoryWindow(merged, r.maxTrajectorySteps)
	if err != nil {
		return nil, err
	}
	return trimmed, nil
}

// additionsToPayload 把 span 列表包成 OTLP 载荷（合并输入）。
func additionsToPayload(spans []map[string]any) map[string]any {
	spanList := make([]any, 0, len(spans))
	for _, span := range spans {
		spanList = append(spanList, span)
	}
	// 增量载荷注入 trajectory_id 资源属性（NewTrajectory 校验要求；
	// 合并后窗口的规范信封由 projectScopeWindow/GetTrajectory 重写）。
	return map[string]any{"resourceSpans": []any{
		map[string]any{"resource": map[string]any{"attributes": []any{
			map[string]any{"key": trajectory.TrajectoryID, "value": map[string]any{"stringValue": uuid.NewString()}},
		}}, "scopeSpans": []any{
			map[string]any{"scope": map[string]any{}, "spans": spanList},
		}},
	}}
}

// projectScopeWindow 返回带规范元数据的窗口脱离快照。
// Python: evolution_rail.py _project_window。
func (r *EvolutionRail) projectScopeWindow(capture *invokeCapture) (*trajectory.Trajectory, error) {
	if capture == nil {
		return nil, nil
	}
	r.scopeMu.Lock()
	state := r.scopeWindows[capture.scopeKey]
	var payload map[string]any
	if state != nil && state.trajectory != nil {
		payload = state.trajectory.ToOTLP()
	}
	r.scopeMu.Unlock()
	if payload == nil {
		return nil, nil
	}
	projected, err := trajectory.FromOTLP(payload)
	if err != nil {
		return nil, err
	}
	return withScopeMetadata(projected, trajectoryMetadata(
		capture.sessionID, capture.memberID, capture.teamID, r.memberRole))
}

// GetTrajectory 返回 Agent/Team scope 的当前干净窗口。
// Python: evolution_rail.py get_trajectory（L589-613）。
// team_id 与 member_id 互斥（同报 ValueError 语义）。
func (r *EvolutionRail) GetTrajectory(sessionID, memberID, teamID string) (*trajectory.Trajectory, error) {
	if teamID != "" && memberID != "" {
		return nil, fmt.Errorf("member_id must be omitted for a Team trajectory scope")
	}
	var key string
	if teamID != "" {
		key = scopeKeyOf("team", sessionID, "")
	} else {
		key = scopeKeyOf("agent", sessionID, memberID)
	}
	r.scopeMu.Lock()
	state := r.scopeWindows[key]
	var payload map[string]any
	if state != nil && state.trajectory != nil {
		payload = state.trajectory.ToOTLP()
	}
	r.scopeMu.Unlock()
	if payload == nil {
		return nil, nil
	}
	projected, err := trajectory.FromOTLP(payload)
	if err != nil {
		return nil, err
	}
	member := memberID
	if teamID != "" {
		member = ""
	}
	return withScopeMetadata(projected, trajectoryMetadata(sessionID, member, teamID, r.memberRole))
}

// resetCurrentScope 丢弃当前 capture 的 scope 窗口（TTSE 每轮 invoke 起始边界调用）。
// Python: evolution_rail.py:744-752 _reset_current_scope
func (r *EvolutionRail) resetCurrentScope() {
	capture := r.currentCaptureSnapshot()
	if capture == nil {
		return
	}
	r.scopeMu.Lock()
	if r.scopeWindows != nil {
		delete(r.scopeWindows, capture.scopeKey)
	}
	r.scopeMu.Unlock()
}

// clearScopeWindows 丢弃全部窗口（rail uninit 语义）。
// Python: evolution_rail.py uninit 的窗口清理段。
func (r *EvolutionRail) clearScopeWindows() {
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	r.scopeWindows = map[string]*scopeWindowState{}
}
