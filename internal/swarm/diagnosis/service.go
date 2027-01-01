package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	common "github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// 推送事件名与等待常量（Python service.py:76-78）
const (
	// ProgressEvent progress 推送事件名
	ProgressEvent = "trajectory.diagnosis.progress"
	// StatusEvent status 推送事件名
	StatusEvent = "trajectory.diagnosis.status"
	// cancelWait 取消等待时长
	cancelWait = 5 * time.Second
)

// ttsePassthroughCodes TTSE 失败码中直接透传给用户的闭集（Python service.py:89）
var ttsePassthroughCodes = map[string]bool{"TTSE_NOT_SUPPORTED": true, "TTSE_UNAVAILABLE": true}

// allowedEvolutionCategories 模式档位允许的演化类别闭集（Python service.py:93）
var allowedEvolutionCategories = map[ModeProfile]map[string]bool{
	ModeProfileAgentWork: {"skill": true, "experience": true},
	ModeProfileAgentCode: {},
	ModeProfileTeam:      {"skill": true},
}

// ──────────────────────────── 函数类型 ────────────────────────────

// PushFn 推送通道：(session_id, event, payload)（Python service.py PushFn）
type PushFn func(ctx context.Context, sessionID string, event string, payload map[string]any) error

// BusyFn 会话忙探针（Python service.py BusyFn）
type BusyFn func(sessionID string) bool

// MetadataLoader 会话元数据装载器（Python service.py MetadataLoader）
type MetadataLoader func(sessionID string) (map[string]any, error)

// ReaderProvider 轨迹读器提供器（Python service.py ReaderProvider）
type ReaderProvider func() SubjectReader

// ModelResolver 模型选型解析器（Python service.py ModelResolver；
// D-22.9-3：本批由 host 注入桩，22.10 接 resolve_diagnosis_model）
type ModelResolver func(ctx context.Context, sessionID string, teamName string) (*ResolvedDiagnosisModel, error)

// TtseTriggerFn TTSE 触发器：把经验根因交给 TTSE 管线（Python service.py TtseTriggerFn）。
// 每个 payload 带 id/outcome/score/task_query/messages；应答为
// (true, {"results": {id: {"result","message"?}}}) 或 (false, {"error"})。
type TtseTriggerFn func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error)

// EnabledFn 功能开关探针（Python service.py EnabledFn）
type EnabledFn func() bool

// ──────────────────────────── 结构体 ────────────────────────────

// SessionContext 从会话元数据推导的会话事实（Python service.py:100 SessionContext）
type SessionContext struct {
	// ModeProfile 模式档位
	ModeProfile ModeProfile
	// TeamName 团队名（可空）
	TeamName *string
}

// runState 一次运行中诊断的可变状态（Python service.py:108 _RunState）
type runState struct {
	record *DiagnosisRecord
	// recordMu 保护 record 的跨 goroutine 访问：record 变更只发生在引擎任务
	// goroutine（run/finish/onEngineEvent 等），外部读侧（Start 快照/load/
	// ListSummaries）必须持 RLock。Python 侧由 asyncio 单线程天然串行，Go 侧
	// 以读写锁等价替代。
	recordMu     sync.RWMutex
	snapshot     *TrajectorySnapshot
	ranges       []SubjectRange
	index        *ScopeIndex
	model        *ResolvedDiagnosisModel
	context      SessionContext
	cancel       context.CancelFunc
	done         chan struct{}
	stageStarted map[string]time.Time
	// finishing 收尾标志：finish 置位，load 读侧轮询读。跨 goroutine 访问，
	// 由 finishingMu 保护（不能借 s.mu——finish 里的 persist/sendStatus 耗时
	// 且会回调外部，持 s.mu 会阻塞所有服务操作）。
	finishing   bool
	finishingMu sync.RWMutex
}

// isFinishing 读 finishing 标志（RLock）。
func (r *runState) isFinishing() bool {
	r.finishingMu.RLock()
	defer r.finishingMu.RUnlock()
	return r.finishing
}

// markFinishing 置 finishing 标志（Lock）。
func (r *runState) markFinishing() {
	r.finishingMu.Lock()
	r.finishing = true
	r.finishingMu.Unlock()
}

// recordID 读运行记录的 DiagnosisID（RLock：record 变更在引擎任务 goroutine，
// Cancel/Delete 等外部读侧必须持锁，与 load/ListSummaries 同约定）。
func (r *runState) recordID() string {
	r.recordMu.RLock()
	defer r.recordMu.RUnlock()
	return r.record.DiagnosisID
}

// deepCopyRecord 深拷贝记录（Python model_copy(deep=True)；序列化直出保持 json tag 事实源）
func deepCopyRecord(record *DiagnosisRecord) *DiagnosisRecord {
	data, err := json.Marshal(record)
	if err != nil {
		return record
	}
	copied := &DiagnosisRecord{}
	if err := json.Unmarshal(data, copied); err != nil {
		return record
	}
	return copied
}

// DiagnosisService 在 AgentServer 内运行、持久化并发布诊断（Python service.py:290 DiagnosisService）。
// host 持有不因引擎而异的一切：每会话单飞行、scope 修正、mode-profile 约束、
// 事件顺序化、持久化与 TTSE 触发；引擎只产内容，入库前经过滤。
type DiagnosisService struct {
	store          *DiagnosisStore
	readerProvider ReaderProvider
	push           PushFn
	isBusy         BusyFn
	metadataLoader MetadataLoader
	engine         DiagnosisEngine
	modelResolver  ModelResolver
	ttseTrigger    TtseTriggerFn
	isEnabled      EnabledFn

	mu           sync.Mutex
	running      map[string]*runState
	starting     map[string]bool
	ttseLocks    map[string]*sync.Mutex
	shuttingDown bool
}

// NewDiagnosisService 构造服务；构造时清扫上次进程遗留的 running 记录（Python __init__ service.py:293-324）
func NewDiagnosisService(
	store *DiagnosisStore,
	readerProvider ReaderProvider,
	push PushFn,
	isBusy BusyFn,
	metadataLoader MetadataLoader,
	engine DiagnosisEngine,
	modelResolver ModelResolver,
	ttseTrigger TtseTriggerFn,
	isEnabled EnabledFn,
) *DiagnosisService {
	if isEnabled == nil {
		isEnabled = defaultEnabled
	}
	s := &DiagnosisService{
		store:          store,
		readerProvider: readerProvider,
		push:           push,
		isBusy:         isBusy,
		metadataLoader: metadataLoader,
		engine:         engine,
		modelResolver:  modelResolver,
		ttseTrigger:    ttseTrigger,
		isEnabled:      isEnabled,
		running:        map[string]*runState{},
		starting:       map[string]bool{},
		ttseLocks:      map[string]*sync.Mutex{},
	}
	interrupted, err := store.MarkRunningInterrupted()
	if err != nil {
		logger.Warn(logComponent).
			Err(err).
			Msg("[diagnosis] startup interruption sweep failed")
	} else if interrupted > 0 {
		logger.Info(logComponent).
			Int("count", interrupted).
			Msg("[diagnosis] marked stale running record(s) as interrupted")
	}
	return s
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DeriveModeProfile 从会话元数据推导诊断模式档位（Python service.py:123 derive_mode_profile）。
// 其他会话报 UNSUPPORTED_SESSION_MODE。
func DeriveModeProfile(metadata map[string]any) (SessionContext, error) {
	rawValue := metadata["mode"]
	modeStr, isStr := rawValue.(string)
	if !isStr || len(modeStr) == 0 || len(modeStr) != len(trimSpace(modeStr)) {
		return SessionContext{}, NewDiagnosisHostError("UNSUPPORTED_SESSION_MODE",
			"diagnosis supports known Agent and Team sessions only", 403)
	}
	canonical := schema.CanonicalizeModeText(modeStr)
	teamName := trimSpace(stringOr(metadata["team_name"], ""))
	if schema.IsTeamMode(canonical) && teamName != "" {
		return SessionContext{ModeProfile: ModeProfileTeam, TeamName: &teamName}, nil
	}
	if schema.IsSingleAgentMode(canonical) && teamName == "" {
		profile := ModeProfileAgentWork
		if schema.IsCodeProfileMode(canonical) {
			profile = ModeProfileAgentCode
		}
		return SessionContext{ModeProfile: profile}, nil
	}
	return SessionContext{}, NewDiagnosisHostError("UNSUPPORTED_SESSION_MODE",
		"diagnosis supports Agent and Team sessions only", 403)
}

// FilterRewardFailureCauses 对失败原因表应用接口 5.3 节（Python service.py:195 filter_reward_failure_causes）
func FilterRewardFailureCauses(causes []RewardFailureCause, index *ScopeIndex, reward map[string]any) []RewardFailureCause {
	var requirements map[string]bool
	if reward != nil {
		requirements = map[string]bool{}
		dimensions, _ := reward["dimensions"].([]any)
		for _, dimensionAny := range dimensions {
			if dimension, ok := dimensionAny.(map[string]any); ok {
				if requirement, ok := dimension["requirement"]; ok && requirement != nil {
					requirements[fmt.Sprintf("%v", requirement)] = true
				}
			}
		}
	}
	kept := []RewardFailureCause{}
	for _, cause := range causes {
		// 运行尚未完成时 host 可能还没有 reward；
		// 带 reward 的最终过滤会再查一次维度。
		if requirements != nil && !requirements[cause.Dimension] {
			continue
		}
		refs := scopedRefs(cause.Evidence, index)
		if len(refs) == 0 || crossesSubjects(refs) {
			continue
		}
		suggestion := []string{}
		for _, item := range cause.Suggestion {
			if trimSpace(item) != "" {
				suggestion = append(suggestion, item)
			}
		}
		if len(suggestion) == 0 {
			continue
		}
		keptCause := cause
		keptCause.Evidence = refs
		keptCause.Suggestion = suggestion
		kept = append(kept, keptCause)
	}
	return kept
}

// FilterEvolutionJudge 对演化项表应用接口 5.4 节（Python service.py:224 filter_evolution_judge）。
// skill 证据可引用多个主体；experience 固定在单主体上（TTSE 重放单主体窗口）。
// 无在域引用的项丢弃；reward 失败原因另行保持单主体规则。
func FilterEvolutionJudge(judges []EvolutionJudge, index *ScopeIndex, profile ModeProfile) []EvolutionJudge {
	allowed := allowedEvolutionCategories[profile]
	kept := []EvolutionJudge{}
	experienceSeen := false
	for _, judge := range judges {
		if !allowed[judge.Category] {
			continue
		}
		refs := scopedRefs(judge.Evidence, index)
		if len(refs) == 0 || (judge.Category != "skill" && crossesSubjects(refs)) {
			continue
		}
		suggestion := []string{}
		for _, item := range judge.Suggestion {
			if trimSpace(item) != "" {
				suggestion = append(suggestion, item)
			}
		}
		if len(suggestion) == 0 && judge.Category != "experience" {
			continue
		}
		keptJudge := judge
		keptJudge.Evidence = refs
		keptJudge.Suggestion = suggestion
		if judge.Category == "skill" {
			if judge.Target == nil || judge.Score < 0.0 || judge.Score > 1.0 {
				continue
			}
		} else {
			if judge.Outcome == nil {
				continue
			}
			if experienceSeen {
				continue
			}
			experienceSeen = true
		}
		kept = append(kept, keptJudge)
	}
	return kept
}

// FilterEngineResult 对原始引擎输出执行 host 不变量（接口第 5 节；Python service.py:262 filter_engine_result）。
// 丢弃诊断域外（或 node_id 非法）的步引用；留下无在域、单主体引用的原因一并丢弃；
// 移除模式档位不支持的类别与出口。reward 原样保留；没有 reward 时每条失败原因
// 都无意义，表清空。
func FilterEngineResult(result EngineResult, index *ScopeIndex, profile ModeProfile) EngineResult {
	causes := []RewardFailureCause{}
	if result.Reward != nil {
		causes = FilterRewardFailureCauses(result.RewardFailureCauses, index, result.Reward)
	}
	judges := FilterEvolutionJudge(result.EvolutionJudge, index, profile)
	return EngineResult{
		TrajectorySummary:   result.TrajectorySummary,
		RewardFailureCauses: causes,
		EvolutionJudge:      judges,
		ArtifactImprovement: result.ArtifactImprovement,
		Error:               result.Error,
		Reward:              result.Reward,
	}
}

// ──────────────────────────── 导出方法 ────────────────────────────

// CheckAccess 校验功能开关与会话（Python service.py:328 check_access）。
// 任何失败以契约错误码抛 DiagnosisHostError。
func (s *DiagnosisService) CheckAccess(sessionID string) (SessionContext, error) {
	if !s.isEnabled() {
		return SessionContext{}, NewDiagnosisHostError("FEATURE_DISABLED", "trajectory diagnosis is disabled", 403)
	}
	normalized := trimSpace(sessionID)
	if normalized != sessionID || !common.IsValidSessionID(normalized) {
		return SessionContext{}, NewDiagnosisHostError("BAD_REQUEST", "invalid session_id", 400)
	}
	metadata, err := s.metadataLoader(normalized)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("session_id", normalized).
			Msg("[diagnosis] session metadata lookup failed")
		return SessionContext{}, NewDiagnosisHostError("INTERNAL_ERROR", "session lookup failed", 500)
	}
	if len(metadata) == 0 {
		return SessionContext{}, NewDiagnosisHostError("SESSION_NOT_FOUND", "session not found", 404)
	}
	return DeriveModeProfile(metadata)
}

// HasRunningDiagnosis 返回该会话是否有诊断任务占着运行槽位（s.running）。
// 槽位在 finish 落盘终态并推送状态之后才释放；等待诊断完全收尾的调用方
// （如测试轮询）必须同时检查终态记录与本槽位，等价 Python 测试
// _wait_finished 的 `_running.get(session_id) is None` 条件。
func (s *DiagnosisService) HasRunningDiagnosis(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, running := s.running[sessionID]
	return running
}

// ListSummaries 返回摘要，最新在前；运行中的那条用活体状态（Python service.py:350 list_summaries）
func (s *DiagnosisService) ListSummaries(sessionID string) ([]DiagnosisSummary, error) {
	if _, err := s.CheckAccess(sessionID); err != nil {
		return nil, err
	}
	summaries, err := s.store.ListSummaries(sessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	running := s.running[sessionID]
	s.mu.Unlock()
	if running == nil {
		return summaries, nil
	}
	running.recordMu.RLock()
	live := running.record.ToSummary()
	running.recordMu.RUnlock()
	merged := make([]DiagnosisSummary, 0, len(summaries)+1)
	inserted := false
	for _, item := range summaries {
		if item.DiagnosisID == live.DiagnosisID {
			merged = append(merged, live)
			inserted = true
		} else {
			merged = append(merged, item)
		}
	}
	if !inserted {
		merged = append([]DiagnosisSummary{live}, merged...)
	}
	return merged, nil
}

// GetRecord 返回一条记录；运行中用活体快照（Python service.py:363 get_record）
func (s *DiagnosisService) GetRecord(sessionID string, diagnosisID string) (*DiagnosisRecord, error) {
	if _, err := s.CheckAccess(sessionID); err != nil {
		return nil, err
	}
	return s.load(sessionID, diagnosisID)
}

// load 单记录装载（Python service.py:368 _load）
func (s *DiagnosisService) load(sessionID string, diagnosisID string) (*DiagnosisRecord, error) {
	s.mu.Lock()
	running := s.running[sessionID]
	s.mu.Unlock()
	if running != nil && !running.isFinishing() {
		running.recordMu.RLock()
		liveRecord := running.record
		if liveRecord.DiagnosisID == diagnosisID {
			copied := deepCopyRecord(liveRecord)
			running.recordMu.RUnlock()
			return copied, nil
		}
		running.recordMu.RUnlock()
	}
	if !IsValidDiagnosisID(diagnosisID) {
		return nil, NewDiagnosisHostError("NOT_FOUND", "diagnosis not found", 404)
	}
	record, err := s.store.Load(sessionID, diagnosisID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, NewDiagnosisHostError("NOT_FOUND", "diagnosis not found", 404)
	}
	return record, nil
}

// Start 修正 scope、创建记录并启动引擎任务（Python service.py:385 start）。
// 返回 status=running 的新建记录。
func (s *DiagnosisService) Start(ctx context.Context, sessionID string, request DiagnosisRunRequest) (*DiagnosisRecord, error) {
	sessionContext, err := s.CheckAccess(sessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	_, isRunning := s.running[sessionID]
	_, isStarting := s.starting[sessionID]
	if isRunning || isStarting {
		s.mu.Unlock()
		return nil, NewDiagnosisHostError("DIAGNOSIS_ALREADY_RUNNING",
			"a diagnosis is already running for this session", 409)
	}
	if request.Scope.Kind == ScopeKindFull && s.isBusy(sessionID) {
		s.mu.Unlock()
		return nil, NewDiagnosisHostError("FULL_SCOPE_WHILE_BUSY",
			"full-trajectory diagnosis requires an idle session", 409)
	}
	// 第一个 await 前先占位，使并发请求不能同时通过上面的检查。
	s.starting[sessionID] = true
	s.mu.Unlock()

	state, prepareErr := s.prepare(ctx, sessionID, request, sessionContext)

	s.mu.Lock()
	delete(s.starting, sessionID)
	if prepareErr != nil {
		s.mu.Unlock()
		return nil, prepareErr
	}
	runCtx, cancel := context.WithCancel(ctx)
	state.cancel = cancel
	state.done = make(chan struct{})
	s.running[sessionID] = state
	s.mu.Unlock()

	go func() {
		defer close(state.done)
		s.run(runCtx, sessionID, state)
	}()
	state.recordMu.RLock()
	snapshot := deepCopyRecord(state.record)
	state.recordMu.RUnlock()
	return snapshot, nil
}

// prepare 装载快照、解析区间并创建运行记录（Python service.py:419 _prepare）
func (s *DiagnosisService) prepare(ctx context.Context, sessionID string, request DiagnosisRunRequest, sessionContext SessionContext) (*runState, error) {
	model, err := s.modelResolver(ctx, sessionID, derefString(sessionContext.TeamName))
	if err != nil {
		return nil, err
	}
	snapshot, excludedRunning, err := LoadTrajectorySnapshot(ctx, s.readerProvider(), sessionID)
	if err != nil {
		var hostErr *DiagnosisHostError
		if asHostErr(err, &hostErr) {
			return nil, hostErr
		}
		logger.Error(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("[diagnosis] trajectory read failed")
		return nil, NewDiagnosisHostError("INTERNAL_ERROR", "trajectory read failed", 500)
	}
	// 区间解析与索引是对整条轨迹的 CPU 工作；Python 经 to_thread 移出事件循环，
	// Go 侧直接执行（同线程语义，无事件循环缝）。
	ranges, index, spanCount, err := fixRanges(snapshot, request)
	if err != nil {
		return nil, err
	}
	var userNote *string
	if request.UserNote != nil {
		trimmed := trimSpace(*request.UserNote)
		if trimmed != "" {
			userNote = &trimmed
		}
	}
	ordinal, err := s.store.AllocateOrdinal(sessionID)
	if err != nil {
		return nil, err
	}
	resolvedRanges := make([]SelectionRange, 0, len(ranges))
	for _, item := range ranges {
		resolvedRanges = append(resolvedRanges, SelectionRange{
			SubjectID:     item.SubjectID,
			StartUnixNano: i64ToNano(item.StartNano),
			EndUnixNano:   i64ToNano(item.EndNano),
		})
	}
	record := &DiagnosisRecord{
		DiagnosisSummary: DiagnosisSummary{
			DiagnosisID:         NewDiagnosisID(),
			Ordinal:             ordinal,
			Status:              DiagnosisStatusRunning,
			CreatedAt:           UtcNowISO(),
			ScopeKind:           request.Scope.Kind,
			EvaluateArtifact:    true,
			ArtifactEvalApplied: false,
		},
		SessionID: sessionID,
		Input: DiagnosisInput{
			ModeProfile:       sessionContext.ModeProfile,
			Model:             model.Info,
			Scope:             request.Scope,
			UserNote:          userNote,
			EvaluateArtifact:  true,
			Locale:            request.Locale,
			ResolvedSpanCount: spanCount,
			ResolvedRanges:    resolvedRanges,
			ExcludedRunning:   excludedRunning,
		},
	}
	if err := s.store.Save(record); err != nil {
		return nil, err
	}
	return &runState{
		record:       record,
		snapshot:     snapshot,
		ranges:       ranges,
		index:        index,
		model:        model,
		context:      sessionContext,
		stageStarted: map[string]time.Time{},
	}, nil
}

// run 引擎任务主体（Python service.py:476 _run）
func (s *DiagnosisService) run(ctx context.Context, sessionID string, state *runState) {
	record := state.record
	finalStatus := DiagnosisStatusCompleted
	// host 开关逐次运行读取，设置变更在下一次诊断生效。
	configData := globalConfigData()
	inputs := EngineInputs{
		SessionID:   sessionID,
		ModeProfile: state.context.ModeProfile,
		Locale:      record.Input.Locale,
		UserNote:    record.Input.UserNote,
		Snapshot:    state.snapshot,
		Ranges:      state.ranges,
		Model:       state.model,
		// 模式门在此决定并交给引擎，没有出口的模式不挂工具或提示块。
		SkillEvolution: config.SkillEvolutionEnabled(configData) && (state.context.ModeProfile == ModeProfileAgentWork || state.context.ModeProfile == ModeProfileTeam),
		TtseAdvice:     config.TtseEnabled(configData) && state.context.ModeProfile == ModeProfileAgentWork,
	}
	emit := func(ctx context.Context, event EngineEvent) error {
		return s.onEngineEvent(ctx, sessionID, state, event)
	}
	dumpRunTrace("run started", sessionID, nil)
	raw, runErr := s.engine.Run(ctx, inputs, emit)
	dumpRunTrace("engine returned", sessionID, map[string]any{"error": func() any {
		if runErr != nil {
			return runErr.Error()
		}
		return nil
	}()})
	if runErr != nil {
		if ctx.Err() != nil {
			// Python asyncio.CancelledError：shutdown 期间为 interrupted，否则 cancelled
			if s.isShuttingDown() {
				finalStatus = DiagnosisStatusInterrupted
			} else {
				finalStatus = DiagnosisStatusCancelled
			}
		} else if engineErr, ok := runErr.(*EngineError); ok {
			logger.Warn(logComponent).
				Str("session_id", sessionID).
				Str("code", engineErr.Code).
				Msg("[diagnosis] engine reported failure")
			finalStatus = DiagnosisStatusFailed
			state.recordMu.Lock()
			record.Error = &DiagnosisError{Code: engineErr.Code, Message: engineErr.Message}
			state.recordMu.Unlock()
		} else {
			logger.Error(logComponent).
				Err(runErr).
				Str("session_id", sessionID).
				Msg("[diagnosis] engine failed")
			finalStatus = DiagnosisStatusFailed
			message := runErr.Error()
			if message == "" {
				message = fmt.Sprintf("%T", runErr)
			}
			state.recordMu.Lock()
			record.Error = &DiagnosisError{Code: "INTERNAL_ERROR", Message: message}
			state.recordMu.Unlock()
		}
	} else {
		filtered := FilterEngineResult(raw, state.index, state.context.ModeProfile)
		state.recordMu.Lock()
		applyResult(record, filtered)
		state.recordMu.Unlock()
	}
	dumpRunTrace("run finishing", sessionID, map[string]any{"final_status": string(finalStatus)})
	s.finish(sessionID, state, finalStatus)
	dumpRunTrace("run finished", sessionID, map[string]any{"final_status": string(finalStatus)})
}

// dumpRunTrace 生命周期轨迹落盘（UAPCLAW_REWARD_DEBUG=1；22.10a 真链排障）。
func dumpRunTrace(stage, sessionID string, extra map[string]any) {
	if os.Getenv("UAPCLAW_REWARD_DEBUG") == "" {
		return
	}
	payload := map[string]any{"stage": stage, "session_id": sessionID, "ts": time.Now().Format("15:04:05")}
	for k, v := range extra {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	f, err := os.OpenFile("/tmp/reward_run_trace.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write(append(data, '\n'))
}

// finish 收尾：running 阶段转 failed、落终态并推送状态（Python service.py:520 _finish）
func (s *DiagnosisService) finish(sessionID string, state *runState, status DiagnosisStatus) {
	record := state.record
	state.recordMu.Lock()
	for i := range record.Stages {
		if record.Stages[i].Status == StageStatusRunning {
			record.Stages[i].Status = StageStatusFailed
		}
	}
	record.Status = status
	finishedAt := UtcNowISO()
	record.FinishedAt = &finishedAt
	record.Seq++
	state.recordMu.Unlock()
	// 读者从此处开始装载落盘快照，并发的 TTSE 写不会被本次最终保存覆盖。
	state.markFinishing()
	if err := s.persist(sessionID, record); err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("[diagnosis] final persist failed")
	}
	s.sendStatus(sessionID, record)
	s.mu.Lock()
	if s.running[sessionID] == state {
		delete(s.running, sessionID)
	}
	s.mu.Unlock()
}

// onEngineEvent 引擎事件处理（Python service.py:541 _on_engine_event）
func (s *DiagnosisService) onEngineEvent(ctx context.Context, sessionID string, state *runState, event EngineEvent) error {
	record := state.record
	switch event.Kind {
	case EngineEventReward:
		return s.onReward(ctx, sessionID, state, event)
	case EngineEventRewardFailureCauses:
		return s.onRewardFailureCauses(ctx, sessionID, state, event)
	case EngineEventEvolutionJudge:
		return s.onEvolutionJudge(ctx, sessionID, state, event)
	}
	// 阶段段事件读写 record；外部读侧（load/ListSummaries）持 RLock 对冲。
	state.recordMu.Lock()
	defer state.recordMu.Unlock()
	stageIndex := -1
	for i := range record.Stages {
		if record.Stages[i].StageID == event.StageID {
			stageIndex = i
			break
		}
	}
	var elapsedMs *int64
	if event.Kind == EngineEventStageStarted {
		if stageIndex < 0 {
			record.Stages = append(record.Stages, DiagnosisStage{StageID: event.StageID})
			stageIndex = len(record.Stages) - 1
		}
		if event.Title != nil {
			record.Stages[stageIndex].Title = *event.Title
		}
		record.Stages[stageIndex].Status = StageStatusRunning
		startedAt := UtcNowISO()
		record.Stages[stageIndex].StartedAt = &startedAt
		state.stageStarted[event.StageID] = time.Now()
	} else if stageIndex < 0 {
		return nil
	} else if event.Kind == EngineEventOutputDelta {
		// 引擎每增量发一条进度行；不带换行的补一个换行，
		// 保持累计输出在 UI 上可读。
		if event.TextDelta != nil && !endsWithNewline(*event.TextDelta) {
			appended := *event.TextDelta + "\n"
			event.TextDelta = &appended
		}
		if event.TextDelta != nil {
			record.Stages[stageIndex].Output += *event.TextDelta
		}
	} else {
		status := "completed"
		if event.Status != nil {
			status = *event.Status
		}
		record.Stages[stageIndex].Status = StageStatus(status)
		record.Stages[stageIndex].Summary = event.Summary
		record.Stages[stageIndex].SkipReason = event.SkipReason
		if started, ok := state.stageStarted[event.StageID]; ok {
			delete(state.stageStarted, event.StageID)
			ms := time.Since(started).Milliseconds()
			elapsedMs = &ms
			record.Stages[stageIndex].ElapsedMs = &ms
		}
	}
	record.Seq++
	payload := DiagnosisProgressEvent{
		SessionID:   sessionID,
		DiagnosisID: record.DiagnosisID,
		Seq:         record.Seq,
		StageID:     event.StageID,
		Kind:        event.Kind,
		Title:       event.Title,
		TextDelta:   event.TextDelta,
		Status:      event.Status,
		Summary:     event.Summary,
		SkipReason:  event.SkipReason,
		ElapsedMs:   elapsedMs,
	}
	if err := s.safePush(ctx, sessionID, ProgressEvent, payloadMap(payload)); err != nil {
		return err
	}
	if event.Kind == EngineEventStageFinished {
		if err := s.persist(sessionID, record); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("session_id", sessionID).
				Msg("[diagnosis] stage persist failed")
		}
	}
	return nil
}

// onReward 诊断一出评分即发布产物评价（Python service.py:599 _on_reward）
func (s *DiagnosisService) onReward(ctx context.Context, sessionID string, state *runState, event EngineEvent) error {
	if event.Reward == nil {
		return nil
	}
	record := state.record
	state.recordMu.Lock()
	defer state.recordMu.Unlock()
	record.Reward = event.Reward
	record.Seq++
	progress := DiagnosisProgressEvent{
		SessionID:   sessionID,
		DiagnosisID: record.DiagnosisID,
		Seq:         record.Seq,
		StageID:     event.StageID,
		Kind:        EngineEventReward,
		Reward:      record.Reward,
	}
	if err := s.safePush(ctx, sessionID, ProgressEvent, payloadMap(progress)); err != nil {
		return err
	}
	if err := s.persist(sessionID, record); err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("[diagnosis] reward persist failed")
	}
	return nil
}

// onRewardFailureCauses 用引擎刚报告的表替换失败原因表（Python service.py:621 _on_reward_failure_causes）
func (s *DiagnosisService) onRewardFailureCauses(ctx context.Context, sessionID string, state *runState, event EngineEvent) error {
	record := state.record
	state.recordMu.Lock()
	defer state.recordMu.Unlock()
	admitted := FilterRewardFailureCauses(event.RewardFailureCauses, state.index, record.Reward)
	record.RewardFailureCauses = admitted
	record.Seq++
	payload := DiagnosisProgressEvent{
		SessionID:           sessionID,
		DiagnosisID:         record.DiagnosisID,
		Seq:                 record.Seq,
		StageID:             event.StageID,
		Kind:                event.Kind,
		RewardFailureCauses: admitted,
	}
	return s.safePush(ctx, sessionID, ProgressEvent, payloadMap(payload))
}

// onEvolutionJudge 用引擎刚报告的表替换演化项表（Python service.py:643 _on_evolution_judge）
func (s *DiagnosisService) onEvolutionJudge(ctx context.Context, sessionID string, state *runState, event EngineEvent) error {
	record := state.record
	state.recordMu.Lock()
	defer state.recordMu.Unlock()
	admitted := FilterEvolutionJudge(event.EvolutionJudge, state.index, state.context.ModeProfile)
	record.EvolutionJudge = admitted
	record.Seq++
	payload := DiagnosisProgressEvent{
		SessionID:      sessionID,
		DiagnosisID:    record.DiagnosisID,
		Seq:            record.Seq,
		StageID:        event.StageID,
		Kind:           event.Kind,
		EvolutionJudge: admitted,
	}
	return s.safePush(ctx, sessionID, ProgressEvent, payloadMap(payload))
}

// persist 保存运行中诊断的记录，除非会话在此期间被移走（Python service.py:665 _persist）。
// 删除或归档会话会把目录挪走；此后再保存只会重建一个只含这条记录的幽灵会话目录。
func (s *DiagnosisService) persist(sessionID string, record *DiagnosisRecord) error {
	if !s.sessionExists(sessionID) {
		logger.Info(logComponent).
			Str("session_id", sessionID).
			Msg("[diagnosis] session is gone, record not persisted")
		return nil
	}
	// 引擎任务可能仍在改写记录；先快照再落盘，保证文件内容一致。
	return s.store.Save(deepCopyRecord(record))
}

// sessionExists 会话存在性探针（Python service.py:678 _session_exists）。
// 不可读的探测不得让已完成的诊断丢失。
func (s *DiagnosisService) sessionExists(sessionID string) bool {
	metadata, err := s.metadataLoader(sessionID)
	if err != nil {
		return true
	}
	return len(metadata) > 0
}

// applyResult 把过滤后的引擎结果写回记录（Python service.py:686 _apply_result）
func applyResult(record *DiagnosisRecord, result EngineResult) {
	record.TrajectorySummary = &result.TrajectorySummary
	record.RewardFailureCauses = result.RewardFailureCauses
	record.EvolutionJudge = result.EvolutionJudge
	record.ArtifactImprovement = result.ArtifactImprovement
	// 引擎可以在保留部分结果的同时报告终态归因失败；
	// 记录保持 completed 但携带错误。
	record.Error = result.Error
	record.Reward = result.Reward
}

// sendStatus 推送状态事件（Python service.py:696 _send_status）
func (s *DiagnosisService) sendStatus(sessionID string, record *DiagnosisRecord) {
	payload := DiagnosisStatusEvent{
		SessionID:   sessionID,
		DiagnosisID: record.DiagnosisID,
		Seq:         record.Seq,
		Status:      record.Status,
		Summary:     record.ToSummary(),
	}
	_ = s.safePush(context.Background(), sessionID, StatusEvent, payloadMap(payload))
}

// safePush 推送失败只告警不中断（Python service.py:706 _safe_push）
// safePush 非阻塞推送（Python queue.put_nowait 对齐）：push 卡死（如下游
// transport 锁被弃连的 WS 消费者占住——22.10a 真链实证）时 10s 超时丢弃，
// 事件推送不得阻塞引擎主链。
func (s *DiagnosisService) safePush(ctx context.Context, sessionID string, event string, payload map[string]any) error {
	done := make(chan error, 1)
	go func() {
		done <- s.push(ctx, sessionID, event, payload)
	}()
	select {
	case err := <-done:
		if err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("session_id", sessionID).
				Str("event", event).
				Msg("[diagnosis] push failed")
		}
	case <-time.After(10 * time.Second):
		logger.Warn(logComponent).
			Str("session_id", sessionID).
			Str("event", event).
			Msg("[diagnosis] push timeout, event dropped")
	}
	return nil
}

// Cancel 取消运行中的诊断；终态记录原样返回（Python service.py:714 cancel）
func (s *DiagnosisService) Cancel(sessionID string, diagnosisID string) (*DiagnosisRecord, error) {
	if _, err := s.CheckAccess(sessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	state := s.running[sessionID]
	s.mu.Unlock()
	if state != nil && state.recordID() == diagnosisID {
		if state.cancel != nil {
			state.cancel()
		}
		select {
		case <-state.done:
		case <-time.After(cancelWait):
		}
		return s.load(sessionID, diagnosisID)
	}
	record, err := s.load(sessionID, diagnosisID)
	if err != nil {
		return nil, err
	}
	if record.Status == DiagnosisStatusRunning {
		// 没有任务的 running 记录属于上一个进程。
		record.Status = DiagnosisStatusInterrupted
		finishedAt := UtcNowISO()
		record.FinishedAt = &finishedAt
		if err := s.store.Save(record); err != nil {
			return nil, err
		}
	}
	return record, nil
}

// Delete 删除一条已完结记录（Python service.py:732 delete）
func (s *DiagnosisService) Delete(sessionID string, diagnosisID string) error {
	if _, err := s.CheckAccess(sessionID); err != nil {
		return err
	}
	s.mu.Lock()
	state := s.running[sessionID]
	s.mu.Unlock()
	if state != nil && state.recordID() == diagnosisID {
		return NewDiagnosisHostError("DIAGNOSIS_RUNNING", "cancel the running diagnosis first", 409)
	}
	if !IsValidDiagnosisID(diagnosisID) {
		return NewDiagnosisHostError("NOT_FOUND", "diagnosis not found", 404)
	}
	removed, err := s.store.Delete(sessionID, diagnosisID)
	if err != nil {
		return err
	}
	if !removed {
		return NewDiagnosisHostError("NOT_FOUND", "diagnosis not found", 404)
	}
	return nil
}

// TriggerTtse 把经验演化项交给 TTSE 并记录结果（Python service.py:743 trigger_ttse）。
// 诊断只报告这段轨迹如何；TTSE 自己生成并保存经验。已成功触发的项不再触发，
// 失败的可以重试。
func (s *DiagnosisService) TriggerTtse(ctx context.Context, sessionID string, diagnosisID string, evolutionJudgeID string) (map[string]TtseTriggerResult, error) {
	if _, err := s.CheckAccess(sessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	lockKey := sessionID + "/" + diagnosisID
	lock, ok := s.ttseLocks[lockKey]
	if !ok {
		lock = &sync.Mutex{}
		s.ttseLocks[lockKey] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	record, err := s.load(sessionID, diagnosisID)
	if err != nil {
		return nil, err
	}
	if record.Input.ModeProfile != ModeProfileAgentWork {
		return nil, NewDiagnosisHostError("TTSE_NOT_SUPPORTED", "this session mode does not support TTSE", 409)
	}
	if record.Status != DiagnosisStatusCompleted {
		return nil, NewDiagnosisHostError("DIAGNOSIS_NOT_COMPLETED", "the diagnosis has not completed", 409)
	}
	var judge *EvolutionJudge
	for i := range record.EvolutionJudge {
		if record.EvolutionJudge[i].ID == evolutionJudgeID && record.EvolutionJudge[i].Category == "experience" {
			judge = &record.EvolutionJudge[i]
			break
		}
	}
	if judge == nil {
		return nil, NewDiagnosisHostError("BAD_REQUEST",
			fmt.Sprintf("unknown experience evolution judge id: %s", evolutionJudgeID), 400)
	}
	if needsTtseTrigger(record.TtseTrigger[evolutionJudgeID]) {
		results, triggerErr := s.trigger(ctx, sessionID, record.Input, []EvolutionJudge{*judge})
		if triggerErr != nil {
			return nil, triggerErr
		}
		if record.TtseTrigger == nil {
			record.TtseTrigger = map[string]TtseTriggerResult{}
		}
		for id, result := range results {
			record.TtseTrigger[id] = result
		}
		if err := s.store.Save(record); err != nil {
			return nil, err
		}
	}
	return map[string]TtseTriggerResult{evolutionJudgeID: record.TtseTrigger[evolutionJudgeID]}, nil
}

// trigger 装载快照并为每个演化项构造 TTSE 载荷（Python service.py:796 _trigger）
func (s *DiagnosisService) trigger(ctx context.Context, sessionID string, diagnosed DiagnosisInput, judges []EvolutionJudge) (map[string]TtseTriggerResult, error) {
	if s.ttseTrigger == nil {
		return nil, NewDiagnosisHostError("AGENT_UNAVAILABLE", "TTSE trigger is not configured", 502)
	}
	snapshot, _, err := LoadTrajectorySnapshot(ctx, s.readerProvider(), sessionID)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("[diagnosis] trajectory read failed")
		return nil, NewDiagnosisHostError("INTERNAL_ERROR", "trajectory read failed", 500)
	}
	now := UtcNowISO()
	results := map[string]TtseTriggerResult{}
	payloads := []map[string]any{}
	for _, judge := range judges {
		subjectID := dominantSubjectID(judge.Evidence)
		window := diagnosedWindow(snapshot, diagnosed, subjectID)
		taskQuery := ""
		messages := []map[string]any{}
		if window != nil {
			taskQuery, messages = BuildTtseConversation(snapshot, subjectID, window[0], window[1])
		}
		if len(messages) == 0 || judge.Outcome == nil {
			results[judge.ID] = TtseTriggerResult{
				Result:      TtseTriggerOutcomeFailed,
				Message:     ptrStringOf("no trajectory evidence left for this evolution item"),
				TriggeredAt: now,
			}
			continue
		}
		payloads = append(payloads, map[string]any{
			"id":         judge.ID,
			"outcome":    *judge.Outcome,
			"score":      judge.Score,
			"task_query": taskQuery,
			"messages":   messages,
		})
	}
	if len(payloads) == 0 {
		return results, nil
	}
	ok, response, err := s.ttseTrigger(ctx, sessionID, payloads)
	if err != nil {
		return nil, err
	}
	if !ok {
		code := stringOr(response["code"], "")
		if !ttsePassthroughCodes[code] {
			code = "AGENT_UNAVAILABLE"
		}
		message := stringOr(response["error"], "TTSE is unavailable")
		if message == "" {
			message = "TTSE is unavailable"
		}
		return nil, NewDiagnosisHostError(code, message, ErrorStatusByCode[code])
	}
	rawResults, _ := response["results"].(map[string]any)
	if rawResults == nil {
		rawResults = map[string]any{}
	}
	for _, payload := range payloads {
		id := fmt.Sprintf("%v", payload["id"])
		entry, hasEntry := rawResults[id]
		outcome := TtseTriggerOutcomeFailed
		var message = ptrStringOf("no result returned")
		if hasEntry {
			if entryMap, ok := entry.(map[string]any); ok {
				if resultStr := stringOr(entryMap["result"], ""); resultStr != "" {
					if TtseTriggerOutcome(resultStr) == TtseTriggerOutcomeTriggered || resultStr == string(TtseTriggerOutcomeFailed) {
						outcome = TtseTriggerOutcome(resultStr)
					} else {
						message = ptrStringOf("unrecognized result")
					}
				}
				if msg, hasMsg := entryMap["message"]; hasMsg && msg != nil && fmt.Sprintf("%v", msg) != "" {
					message = ptrStringOf(fmt.Sprintf("%v", msg))
				}
			}
		}
		results[id] = TtseTriggerResult{Result: outcome, Message: message, TriggeredAt: now}
	}
	return results, nil
}

// Shutdown 取消每个运行中的诊断；其记录变为 interrupted（Python service.py:865 shutdown）
func (s *DiagnosisService) Shutdown() {
	s.mu.Lock()
	s.shuttingDown = true
	dones := []<-chan struct{}{}
	for _, state := range s.running {
		if state.cancel != nil && state.done != nil {
			state.cancel()
			dones = append(dones, state.done)
		}
	}
	s.mu.Unlock()
	for _, done := range dones {
		select {
		case <-done:
		case <-time.After(cancelWait):
		}
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// scopedRefs 保留诊断域内的引用，按身份去重（Python service.py:157 _scoped_refs）
func scopedRefs(refs []StepRef, index *ScopeIndex) []StepRef {
	type identity struct {
		subject string
		key     string
		node    *string
	}
	seen := map[identity]bool{}
	kept := []StepRef{}
	for _, ref := range refs {
		id := identity{subject: ref.SubjectID, key: ref.Key(), node: ref.NodeID}
		if index.Admits(ref) && !seen[id] {
			seen[id] = true
			kept = append(kept, ref)
		}
	}
	return kept
}

// crossesSubjects 判断引用是否跨主体（Python service.py:169 _crosses_subjects）
func crossesSubjects(refs []StepRef) bool {
	subjects := map[string]bool{}
	for _, ref := range refs {
		subjects[ref.SubjectID] = true
	}
	return len(subjects) > 1
}

// dominantSubjectID 被引用最多的主体；并列保持先出现者（Python service.py:173 _dominant_subject_id）
func dominantSubjectID(refs []StepRef) string {
	counts := map[string]int{}
	order := []string{}
	for _, ref := range refs {
		subjectID := ref.SubjectID
		if subjectID == "" {
			continue
		}
		if _, ok := counts[subjectID]; !ok {
			counts[subjectID] = 0
			order = append(order, subjectID)
		}
		counts[subjectID]++
	}
	chosen := ""
	best := 0
	for _, subjectID := range order {
		count := counts[subjectID]
		if count > best {
			best = count
			chosen = subjectID
		}
	}
	return chosen
}

// needsTtseTrigger 判断一条根因是否仍需触发 TTSE（未触发过，或上次失败）（Python service.py:879 _needs_ttse_trigger）
func needsTtseTrigger(previous TtseTriggerResult) bool {
	if previous.Result == "" {
		return true
	}
	return previous.Result == TtseTriggerOutcomeFailed
}

// fixRanges 解析区间并构建索引（Python service.py:884 _fix_ranges）
func fixRanges(snapshot *TrajectorySnapshot, request DiagnosisRunRequest) ([]SubjectRange, *ScopeIndex, int, error) {
	ranges, err := ResolveRanges(snapshot, request.Scope)
	if err != nil {
		return nil, nil, 0, err
	}
	return ranges, BuildScopeIndex(snapshot, ranges), CountRecordsInRange(snapshot, ranges), nil
}

// diagnosedWindow 返回诊断落到该主体的轨迹段（Python service.py:892 _diagnosed_window）。
// 区间存档前写入的记录回退为对当前快照重新解析 scope。
func diagnosedWindow(snapshot *TrajectorySnapshot, diagnosed DiagnosisInput, subjectID string) *[2]int64 {
	if len(diagnosed.ResolvedRanges) > 0 {
		for _, item := range diagnosed.ResolvedRanges {
			if item.SubjectID == subjectID {
				return &[2]int64{nanoToI64(item.StartUnixNano), nanoToI64(item.EndUnixNano)}
			}
		}
		return nil
	}
	ranges, err := ResolveRanges(snapshot, diagnosed.Scope)
	if err != nil {
		return nil
	}
	for _, item := range ranges {
		if item.SubjectID == subjectID {
			return &[2]int64{item.StartNano, item.EndNano}
		}
	}
	return nil
}

// defaultEnabled 默认功能开关（Python service.py:920 _default_enabled；
// 读 trajectory_ui.diagnosis_enabled 活配置）
func defaultEnabled() bool {
	return config.IsTrajectoryDiagnosisEnabled(globalConfigData())
}

// globalConfigData 读全局活配置快照（对齐 trajectory/host.go Settings 的取数路径）
func globalConfigData() map[string]any {
	cfgData := map[string]any{}
	if global := hookscfg.GetGlobalConfigForScope(); global != nil {
		if data, err := global.Load(); err == nil {
			cfgData = data
		}
	}
	return cfgData
}

// isShuttingDown 关停标记读取
func (s *DiagnosisService) isShuttingDown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shuttingDown
}

// payloadMap 事件载荷：编码为 map（Python model_dump(mode="json", exclude_none=True)；
// omitempty tag 已承担 exclude_none）
func payloadMap(event any) map[string]any {
	data, err := json.Marshal(event)
	if err != nil {
		return map[string]any{}
	}
	payload := map[string]any{}
	_ = json.Unmarshal(data, &payload)
	return payload
}

// trimSpace 去首尾空白
func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && isSpaceByte(s[start]) {
		start++
	}
	for end > start && isSpaceByte(s[end-1]) {
		end--
	}
	return s[start:end]
}

// isSpaceByte ASCII 空白判定
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// derefString 取指针字符串，nil 为空串
func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// ptrStringOf 取字符串指针
func ptrStringOf(value string) *string {
	return &value
}

// endsWithNewline 判断是否以换行结尾
func endsWithNewline(s string) bool {
	return len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r')
}

// i64ToNano int64 转十进制纳秒串
func i64ToNano(value int64) string {
	return fmt.Sprintf("%d", value)
}

// asHostErr 错误类型断言助手
func asHostErr(err error, target **DiagnosisHostError) bool {
	if hostErr, ok := err.(*DiagnosisHostError); ok {
		*target = hostErr
		return true
	}
	return false
}
