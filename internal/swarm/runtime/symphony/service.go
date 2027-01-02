package symphony

// service.go SwarmSymphonyService 主体（一比一对齐 service.py:212-1246 主体段；
// 候选/flow 段见 service_candidates.go，web/log 段见 service_web.go——偏差 新-c）。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	coresymphony "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/language"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	evolutionhelpers "github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter/evolution"
	sessionmd "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// CandidatePushTransport 候选审批卡推送传输（对齐 service.py:929-940 懒 import
// 集合：RuntimeHostPushTransport + push_evolution_event；Go 经叶子包
// server/adapter/evolution 的 EvolutionPushTransport 接口注入——16.11a 已由
// AgentServer 绑定 sendPush 适配，规则 10.2 使用方窄依赖；D-16.8a-7 已回收）。
type CandidatePushTransport = evolutionhelpers.EvolutionPushTransport

// flowStartTask Flow 启动恢复任务（Python asyncio.Task 承载：单飞 goroutine
// + 结果通道）。
type flowStartTask struct {
	// done 任务完成信号
	done chan struct{}
	// candidates 恢复候选（done 后可读）
	candidates []flow.CombinationCandidate
	// err 任务错误
	err error
}

// SwarmSymphonyService 持有所有 Agent 工具共用的进程级 Symphony runtime
// （对齐 service.py:212）。

// SwarmSymphonyService 主体结构。
type SwarmSymphonyService struct {
	// buildGuard 构建守卫（asyncio.Lock → mutex，D-16.6a-1 同族）
	buildGuard sync.Mutex
	// activeBuildID 在途构建标识（空=无）
	activeBuildID string
	// activeBuildCancel 后台构建取消函数（start_refresh_graph task.cancel 等价承载）
	activeBuildCancel context.CancelFunc
	// activeBuildDone 后台构建完成信号（close 后表示 goroutine 已退出，供 CancelBuild await 等价等待）
	activeBuildDone chan struct{}
	// runtime 缓存的默认 runtime
	runtime *SymphonyRuntimeType
	// runtimeKey runtime 缓存键（service.py:533 key 元组展开承载）
	runtimeKey string
	// closing 关闭中
	closing bool
	// stateMu 状态短锁（Python 单事件循环下 notifiedCandidates/recoveredCandidates/
	// flowStarted/flowStartTask/flowStartRuntime 天然串行，Go 并发模型需显式保护）
	stateMu sync.Mutex
	// closeOnce 关闭单次
	closeOnce sync.Once
	// statusMu/status* 状态缓存族（对齐 _graph_status_* 字段）
	statusMu           sync.Mutex
	statusCacheKey     *GraphStatusCacheKey
	statusCachePayload map[string]any
	statusCacheCreated time.Time
	statusGeneration   int
	// notifiedCandidates 已通知候选（(recipe_id,version)→"id:ver"）
	notifiedCandidates map[string]bool
	// candidateLocks 候选通知互斥（Python (recipe_id,version)→asyncio.Lock 字典承载）
	candidateLocks sync.Map
	// flowStarted Flow 启动恢复已执行（service.py _flow_started）
	flowStarted bool
	// flowStartTask Flow 启动恢复在途任务（service.py _flow_start_task；单飞 goroutine 承载）
	flowStartTask *flowStartTask
	// flowStartRuntime 与 flowStartTask 绑定的 runtime（service.py _flow_start_runtime）
	flowStartRuntime *SymphonyRuntimeType
	// recoveredCandidates 启动恢复候选挂起队列（service.py _recovered_candidates）
	recoveredCandidates []flow.CombinationCandidate
	// pushTransport 审批卡推送传输（CandidatePushTransport=叶子包接口注入；
	// 16.11a 由 AgentServer.wireSymphonyRuntime 绑定 SendPush（D-16.8a-7 回收）；
	// nil 时 notify warn 降级且不记守卫，对齐 Python push 失败可重推）
	pushTransport CandidatePushTransport
	// installMu 安装串行锁（对齐 Python _install_lock；与 installReceipts 并发访问统一加锁）
	installMu sync.Mutex
	// installReceipts 安装回执
	installReceipts map[string]InstallReceipt
	// configProvider 配置读取缝（测试注入；nil 走 symphony_config 默认）
	ConfigProvider func() (*swarmcommon.SymphonyConfig, error)
}

// NewSwarmSymphonyService 构造（对齐 service.py:214 __init__ 全字段）。
func NewSwarmSymphonyService() *SwarmSymphonyService {
	return &SwarmSymphonyService{
		notifiedCandidates: map[string]bool{},
		installReceipts:    map[string]InstallReceipt{},
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// LoadServiceConfig 配置读取（对齐 load_symphony_config 调用点；注入缝承载）。
func (s *SwarmSymphonyService) LoadServiceConfig() (*swarmcommon.SymphonyConfig, error) {
	if s.ConfigProvider != nil {
		return s.ConfigProvider()
	}
	// swarm/common.LoadSymphonyConfig 经 SetSymphonyConfigLoader 注入缝承载
	return swarmcommon.LoadSymphonyConfig(nil)
}

// GraphStatus 服务级状态（对齐 service.py:240 graph_status 五步）。
func (s *SwarmSymphonyService) GraphStatus(ctx context.Context) (map[string]any, error) {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return nil, err
	}
	skillsRoot := config.Paths.SkillsRoot
	graphDir := config.Paths.GraphDir
	s.repairInterruptedBuildState(graphDir)
	cacheKey := GraphStatusCacheKeyOf(config, skillsRoot, graphDir)
	graphPayload := s.cachedGraphStatus(config, skillsRoot, graphDir, cacheKey)
	return ComposeGraphStatusPayload(graphPayload, graphDir), nil
}

// cachedGraphStatus 仅缓存昂贵扫描（对齐 service.py:265 _cached_graph_status）。
func (s *SwarmSymphonyService) cachedGraphStatus(
	config *swarmcommon.SymphonyConfig,
	skillsRoot, graphDir string,
	cacheKey *GraphStatusCacheKey,
) map[string]any {
	s.statusMu.Lock()
	cached := s.statusCachePayload
	fresh := s.graphStatusCacheIsFresh(cacheKey)
	s.statusMu.Unlock()
	if fresh && cached != nil {
		return cached
	}
	buildStatus := func() map[string]any {
		// 新鲜度跟随已发布 graph 捕获的模型身份：当前默认模型属于在线规划
		// 关切，即使变更也不应仅因此判定 graph 过期。（注释原文）
		result, err := GraphStatus(skillsRoot, graphDir, nil, config, nil)
		if err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("%v", err)}
		}
		return result.ToDict()
	}
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	cached = s.statusCachePayload
	if s.graphStatusCacheIsFresh(cacheKey) && cached != nil {
		return cached
	}
	generation := s.statusGeneration
	payload := buildStatus()
	if generation == s.statusGeneration {
		s.statusCacheKey = cacheKey
		s.statusCachePayload = payload
		s.statusCacheCreated = time.Now()
	}
	return payload
}

// graphStatusCacheIsFresh 缓存新鲜判定（对齐 service.py:298）。
func (s *SwarmSymphonyService) graphStatusCacheIsFresh(cacheKey *GraphStatusCacheKey) bool {
	if !s.statusCacheKey.Equal(cacheKey) || s.statusCachePayload == nil {
		return false
	}
	age := time.Since(s.statusCacheCreated).Seconds()
	return age < GraphStatusCacheTTLSeconds
}

// invalidateGraphStatusCache 构建改变输入后丢弃缓存（对齐 service.py:307）。
// 加 statusMu：后台构建 goroutine 与 CancelBuild 并发调用时保护状态缓存族字段。
func (s *SwarmSymphonyService) invalidateGraphStatusCache() {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.statusGeneration++
	s.statusCacheKey = nil
	s.statusCachePayload = nil
	s.statusCacheCreated = time.Time{}
}

// RefreshGraph 构建或刷新（对齐 service.py:314 refresh_graph）。
func (s *SwarmSymphonyService) RefreshGraph(ctx context.Context, force bool, progress func(map[string]any), llmConfig *LLMConfig) map[string]any {
	return s.buildGraph(ctx, force, progress, false, nil, llmConfig)
}

// StartRefreshGraph 启动或复用进程级后台构建（对齐 service.py:327；
// asyncio task → goroutine，activeBuildID 承载）。
func (s *SwarmSymphonyService) StartRefreshGraph(ctx context.Context, force bool) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("%v", err)}
	}
	graphDir := config.Paths.GraphDir
	s.buildGuard.Lock()
	s.invalidateGraphStatusCache()
	running := s.activeBuildID != ""
	if running {
		s.buildGuard.Unlock()
		payload := map[string]any{
			"success": true, "background": true, "build_status": "running",
			"graph_dir": graphDir, "detail": "技能总谱已在后台构建中。",
		}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		if progress, isMap := payload["build_progress"].(map[string]any); !isMap || progress["status"] != "running" {
			payload["build_progress"] = StartingBuildProgress()
		}
		return payload
	}
	buildLogger := NewBuildProcessLogger(filepath.Join(graphDir, buildLogFilename), nil)
	buildLogger.Reset()
	buildLogger.Record("update.start", map[string]any{"skills_root": config.Paths.SkillsRoot, "out_dir": graphDir, "force": force})
	buildCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.activeBuildID = NewRunID()
	s.activeBuildCancel = cancel
	s.activeBuildDone = done
	go func() {
		defer close(done)
		s.buildGraph(buildCtx, force, nil, true, config, nil)
	}()
	s.buildGuard.Unlock()
	payload := map[string]any{
		"success": true, "background": true, "build_status": "running",
		"graph_dir": graphDir, "detail": "技能总谱后台构建已启动。",
	}
	for key, value := range BuildLogPayload(graphDir, 80) {
		payload[key] = value
	}
	return payload
}

// CancelBuild 取消构建（对齐 service.py:371：记录取消日志、取消 task 并等待结束）。
func (s *SwarmSymphonyService) CancelBuild(ctx context.Context) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("%v", err)}
	}
	graphDir := config.Paths.GraphDir
	s.buildGuard.Lock()
	running := s.activeBuildID != ""
	currentTask := s.activeBuildID
	cancel := s.activeBuildCancel
	done := s.activeBuildDone
	if running {
		s.invalidateGraphStatusCache()
	}
	s.buildGuard.Unlock()
	if !running {
		RepairInterruptedBuildLog(graphDir)
		s.invalidateGraphStatusCache()
		payload := map[string]any{
			"success": false, "graph_dir": graphDir, "cancelled": false,
			"build_status": "idle", "detail": "当前没有正在运行的技能总谱构建。",
		}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		payload["build_status"] = "idle"
		return payload
	}
	buildLogger := NewBuildProcessLogger(filepath.Join(graphDir, buildLogFilename), nil)
	buildLogger.Record("update.cancel_requested", nil)
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	// 取消等待期间 activeBuildID 保持占用，避免新构建插入后与本步骤清理交错；
	// 落 update.cancelled 后仅当仍是本任务时释放槽位（buildGraph defer 可能已清理）。
	s.buildGuard.Lock()
	if BuildProgress(ReadBuildLog(graphDir, 80))["status"] != "cancelled" {
		buildLogger.Record("update.cancelled", nil)
	}
	if s.activeBuildID == currentTask {
		s.activeBuildID = ""
		s.activeBuildCancel = nil
		s.activeBuildDone = nil
	}
	s.invalidateGraphStatusCache()
	s.buildGuard.Unlock()
	payload := map[string]any{
		"success": true, "graph_dir": graphDir, "cancelled": true,
		"build_status": "cancelled", "detail": "已取消技能总谱构建，已完成的缓存和 checkpoint 会保留。",
	}
	for key, value := range BuildLogPayload(graphDir, 80) {
		payload[key] = value
	}
	return payload
}

// Graph Web UI 消费形态的公开图谱工件（对齐 service.py:412 graph）。
func (s *SwarmSymphonyService) Graph(ctx context.Context) map[string]any {
	config, cfgErr := s.LoadServiceConfig()
	graphDir := ""
	if cfgErr == nil {
		graphDir = config.Paths.GraphDir
		s.repairInterruptedBuildState(graphDir)
	}
	var payload map[string]any
	artifact, readErr := s.readGraphArtifact(graphDir)
	if cfgErr != nil || readErr != nil {
		payload = map[string]any{
			"success": false, "graph_dir": graphDir,
			"detail": "技能总谱不存在或不完整，请先构建总谱。",
		}
		if readErr != nil {
			payload["error"] = fmt.Sprintf("%v", readErr)
		}
	} else {
		minEdge := 0.0
		disabled := []string{}
		if cfgErr == nil {
			minEdge = config.Orchestration.MinEdgeConfidence
		}
		payload = WebGraphPayload(artifact, graphDir, minEdge, disabled, config.Paths.SkillsRoot)
	}
	for key, value := range BuildLogPayload(graphDir, 80) {
		payload[key] = value
	}
	PreferBuildFailureDetail(payload)
	return payload
}

// Plan 编排规划（对齐 service.py:455 plan 七步；runtime.graph_engine.plan →
// 批一 engine.Plan 门面委派）。
func (s *SwarmSymphonyService) Plan(ctx context.Context, query string, mode string, candidateSkillIDs []string, progress func(map[string]any), llmConfig *LLMConfig) map[string]any {
	query = strings.TrimSpace(query)
	if query == "" {
		return map[string]any{"success": false, "detail": "query is required"}
	}
	candidateIDs := CandidateIDsFromSkillIDs(candidateSkillIDs)
	config, cfgErr := s.LoadServiceConfig()
	if cfgErr != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("%v", cfgErr)}
	}
	requestedMode := strings.TrimSpace(orDefaultString(mode, config.Orchestration.Mode))
	// 对齐 service.py:477：模式合法性预检（orchestration_config_from_swarm raise → detail）
	if _, modeErr := OrchestrationConfigFromSwarm(config, requestedMode); modeErr != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("%v", modeErr)}
	}
	status, statusErr := s.GraphStatus(ctx)
	if statusErr != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("%v", statusErr)}
	}
	if status["success"] == false {
		return map[string]any{"success": false, "detail": "Skill Score status check failed before planning", "graph_status": status}
	}
	var graphBuild map[string]any
	if GraphNeedsBuild(status) {
		graphBuild = s.RefreshGraph(ctx, false, progress, llmConfig)
		if graphBuild["success"] == false {
			failure := map[string]any{
				"success": false, "detail": "Skill Score build failed before planning",
				"graph_status": status, "graph_build": graphBuild,
			}
			if graphBuild["reason"] == "graph_preparing" {
				failure["reason"] = "graph_preparing"
				failure["retryable"] = false
				failure["build_status"] = "running"
				failure["operation"] = "plan"
				failure["detail"] = orDefaultString(pyStrOf(graphBuild["detail"]), pyStrOf(failure["detail"]))
			}
			return failure
		}
		graphBuild["rebuilt"] = true
	}
	transientRuntime := llmConfig != nil
	runtime, runtimeErr := s.runtimeFor(config, llmConfig)
	var payload map[string]any
	if runtimeErr != nil {
		payload = map[string]any{"success": false, "detail": fmt.Sprintf("%v", runtimeErr)}
	} else {
		graphEngine := runtime.GraphEngine
		publicPayload, planErr := graphEngine.Plan(ctx, query, candidateIDs, ResolveOrchestrationLanguageFromConfig(), nil, nil, runtime.GraphScopeID, "", "", requestedMode, nil)
		if planErr != nil {
			payload = map[string]any{"success": false, "detail": fmt.Sprintf("%v", planErr)}
		} else {
			payload = publicPayload
		}
	}
	if transientRuntime && runtime != nil {
		_ = runtime.Aclose()
	}
	if payload == nil {
		return map[string]any{"success": false, "detail": "Symphony orchestration returned an invalid payload", "graph_status": status}
	}
	if payload["success"] == false {
		merged := map[string]any{"success": false, "graph_status": status}
		if graphBuild != nil {
			merged["graph_build"] = graphBuild
		}
		for key, value := range payload {
			merged[key] = value
		}
		return merged
	}
	plannedGraph, isMap := payload["planned_graph"].(map[string]any)
	if !isMap {
		missing := map[string]any{"success": false, "detail": "Symphony orchestration returned no planned_graph", "graph_status": status}
		if graphBuild != nil {
			missing["graph_build"] = graphBuild
		}
		return missing
	}
	result := map[string]any{"success": true, "planned_graph": plannedGraph}
	if graphBuild != nil {
		result["graph_build"] = graphBuild
	}
	return result
}

// SubmitEvolutionAndNotify 提交 Rail 图对并投递新安装候选（对齐 service.py:814；
// 16.8a 真身——D-16.6a-b2-1 桩回收）。
func (s *SwarmSymphonyService) SubmitEvolutionAndNotify(ctx context.Context, plannedGraph, executionGraph map[string]any, sessionID, captureMode, channelID string) error {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return err
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return nil
	}
	runtime, runtimeErr := s.runtimeFor(config, nil)
	if runtimeErr != nil {
		return nil
	}
	result, submitErr := runtime.SubmitEvolution(plannedGraph, executionGraph, sessionID, captureMode)
	if submitErr != nil {
		// Python: submit_evolution 内部已捕获异常 warn；此处兜底同形降级
		logger.Warn(logger.ComponentAgentCore).Err(submitErr).Msg("Symphony graph evolution submission failed")
		return nil
	}
	var receiptCandidates []flow.CombinationCandidate
	if result != nil {
		receiptCandidates = result.NewCandidates
	}
	recovered := []flow.CombinationCandidate{}
	// Python try: started_candidates = await self._start_flow(runtime)
	started, startErr := s.startFlow(ctx, runtime)
	if startErr != nil {
		logger.Warn(logger.ComponentAgentCore).Msgf("Symphony Flow startup recovery failed (%s)", "error")
	} else {
		// Python 在 await 返回后同步完成共享留存队列读写；Go 用 stateMu 保证原子
		s.stateMu.Lock()
		recovered = append(recovered, s.recoveredCandidates...)
		recovered = append(recovered, started...)
		if pyStrOf(executionGraph["outcome"]) == "success" {
			// Python: 成功任务提供会话上下文，消费共享留存队列
			s.recoveredCandidates = nil
		} else {
			// Python: 启动恢复无来源会话——取消/部分成功不得推送无关历史推荐，
			// 候选回留存队列等下一个成功任务
			s.recoveredCandidates = uniqueCandidates(recovered)
			recovered = nil
		}
		s.stateMu.Unlock()
	}
	candidates := uniqueCandidates(append(append([]flow.CombinationCandidate{}, recovered...), receiptCandidates...))
	for i := range candidates {
		if err := s.notifyCandidate(ctx, &candidates[i], sessionID, channelID); err != nil {
			logger.Warn(logger.ComponentAgentCore).Msg("Symphony candidate delivery failed")
		}
	}
	return nil
}

// startFlow Flow 启动恢复单飞（对齐 service.py:876 _start_flow；
// asyncio.create_task→单飞 goroutine + 完成通道承载）。
func (s *SwarmSymphonyService) startFlow(ctx context.Context, runtime *SymphonyRuntimeType) ([]flow.CombinationCandidate, error) {
	var task *flowStartTask
	s.stateMu.Lock()
	if s.closing {
		s.stateMu.Unlock()
		return nil, fmt.Errorf("Symphony service is closing")
	}
	if runtime.FlowEngine == nil || s.flowStarted {
		s.stateMu.Unlock()
		return nil, nil
	}
	retry := false
	if s.flowStartTask != nil {
		task = s.flowStartTask
		if s.flowStartRuntime != runtime {
			select {
			case <-task.done:
			default:
				s.stateMu.Unlock()
				return nil, fmt.Errorf("Symphony Flow is preparing for another runtime")
			}
		}
		select {
		case <-task.done:
			retry = task.err != nil
		default:
			retry = true
		}
	} else {
		retry = true
	}
	if retry {
		task = &flowStartTask{done: make(chan struct{})}
		s.flowStartTask = task
		s.flowStartRuntime = runtime
		go func(t *flowStartTask) {
			defer close(t.done)
			candidates, err := runtime.FlowEngine.Start()
			t.candidates = candidates
			t.err = err
		}(task)
	}
	s.stateMu.Unlock()
	// 等待任务完成期间不持 stateMu（挪出短临界区，避免阻塞其他候选面）
	select {
	case <-task.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.stateMu.Lock()
	if s.closing {
		s.stateMu.Unlock()
		return nil, fmt.Errorf("Symphony service is closing")
	}
	// Python: 恢复候选只有一个认领方；其余调用方经 submit_evolution_and_notify
	// 消费共享留存队列
	if s.flowStarted {
		s.stateMu.Unlock()
		return nil, nil
	}
	s.flowStarted = true
	s.stateMu.Unlock()
	return task.candidates, nil
}

// notifyCandidate 投递一条候选审批卡（对齐 service.py:911 _notify_candidate；
// 去重锁 + 推送 + 已通知标记；pushTransport nil → warn 降级**不记守卫**，
// push 失败同样不记——Python push 异常由调用方 warn、守卫仅在投递成功后设置，
// 下次 submit 自动重推，偏差 D-16.8a-7）。
func (s *SwarmSymphonyService) notifyCandidate(ctx context.Context, candidate *flow.CombinationCandidate, sessionID, channelID string) error {
	key := candidateKey(candidate.RecipeID, candidate.Version)
	lockAny, _ := s.candidateLocks.LoadOrStore(key, &sync.Mutex{})
	lock := lockAny.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	s.stateMu.Lock()
	notified := s.notifiedCandidates[key]
	s.stateMu.Unlock()
	if notified {
		return nil
	}
	requestID := ExperienceRequestID(candidate.RecipeID, candidate.Version)
	payload := CandidateQuestion(candidate, requestID)
	if s.pushTransport == nil {
		// Python: push 异常→warn 不记守卫（下次 submit 重推）；
		// Go 传输未注入（16.11a 已由 AgentServer 绑定，nil 仅测试/未装配形态）同形降级
		logger.Warn(logger.ComponentAgentCore).Str("request_id", requestID).
			Msg("Symphony candidate push transport unavailable")
		return nil
	}
	pushCtx := &evolutionhelpers.EvolutionPushContext{
		Transport: s.pushTransport,
		ChannelID: channelID,
		SessionID: sessionID,
	}
	if err := evolutionhelpers.PushEvolutionEvent(ctx, pushCtx, requestID, payload, sessionmd.BuildServerPushMessage); err != nil {
		return err
	}
	// Python: 投递成功即记进程级守卫（用户未应答也不重推）
	s.stateMu.Lock()
	s.notifiedCandidates[key] = true
	s.stateMu.Unlock()
	return nil
}

// SetPushTransport 注入审批卡推送传输（16.11a Assembly 链路已接线；测试注入缝）。
func (s *SwarmSymphonyService) SetPushTransport(transport CandidatePushTransport) {
	s.pushTransport = transport
}

// Start Flow 恢复启动（对齐 service.py:687 start；Flow 未实装 → no-op）。
func (s *SwarmSymphonyService) Start(ctx context.Context) error {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return err
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return nil
	}
	_, err = s.runtimeFor(config, nil)
	return err
}

// RuntimeFor Rail 装配的进程级 runtime（对齐 service.py:610 runtime property）。
func (s *SwarmSymphonyService) RuntimeFor(ctx context.Context) (*SymphonyRuntimeType, error) {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return nil, err
	}
	return s.runtimeFor(config, nil)
}

// Close 关闭（对齐 service.py:943 close）：取消在途后台构建并等待其退出后释放 runtime。
func (s *SwarmSymphonyService) Close() error {
	return s.CloseContext(context.Background())
}

// CloseContext 关闭并取消在途后台构建（ctx 限制等待构建退出的时长）。
// 对齐 Python service.py:1163 _close_owned 关闭链：等待在途 Flow 启动任务、
// 清空候选状态、改调 runtime.Aclose() 并复位 closing。
func (s *SwarmSymphonyService) CloseContext(ctx context.Context) error {
	var err error
	s.closeOnce.Do(func() {
		s.stateMu.Lock()
		s.closing = true
		preparation := s.flowStartTask
		s.flowStartTask = nil
		s.flowStartRuntime = nil
		s.stateMu.Unlock()
		if preparation != nil {
			select {
			case <-preparation.done:
			default:
				select {
				case <-preparation.done:
				case <-ctx.Done():
					if err == nil {
						err = ctx.Err()
					}
				}
			}
		}
		s.buildGuard.Lock()
		cancel := s.activeBuildCancel
		done := s.activeBuildDone
		s.buildGuard.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				if err == nil {
					err = ctx.Err()
				}
			}
		}
		s.stateMu.Lock()
		runtime := s.runtime
		s.runtime = nil
		s.runtimeKey = ""
		s.flowStarted = false
		s.recoveredCandidates = nil
		s.notifiedCandidates = map[string]bool{}
		s.candidateLocks.Range(func(key, _ any) bool {
			s.candidateLocks.Delete(key)
			return true
		})
		s.stateMu.Unlock()
		if runtime != nil {
			if closeErr := runtime.Aclose(); closeErr != nil && err == nil {
				err = closeErr
			}
		}
		s.stateMu.Lock()
		s.closing = false
		s.stateMu.Unlock()
	})
	return err
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isClosing 读取关闭态（stateMu 保护，对齐 Python self._closing 单线程读）。
func (s *SwarmSymphonyService) isClosing() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.closing
}

// buildGraph 构建主链（对齐 service.py:491 _build_graph，步骤序照搬；
// probe → service_build_graph → 取消/失败载荷族）。
func (s *SwarmSymphonyService) buildGraph(ctx context.Context, force bool, progress func(map[string]any), prestarted bool, config *swarmcommon.SymphonyConfig, llmConfig *LLMConfig) map[string]any {
	if config == nil {
		loaded, err := s.LoadServiceConfig()
		if err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("%v", err)}
		}
		config = loaded
	}
	skillsRoot := config.Paths.SkillsRoot
	graphDir := config.Paths.GraphDir
	s.buildGuard.Lock()
	currentTask := NewRunID()
	if prestarted && s.activeBuildID != "" {
		// 对齐 Python service.py:491-505：后台任务由 start_refresh_graph 预登记
		// active_build_task 为自身 task；Go 以预写 runID 作为同一任务标识，
		// 否则新生成的 currentTask 与预登记 ID 不同会误判为双启而直接早退。
		currentTask = s.activeBuildID
	}
	activeTask := s.activeBuildID
	if activeTask != "" && activeTask != currentTask {
		s.buildGuard.Unlock()
		payload := map[string]any{
			"success": false, "graph_dir": graphDir, "reason": "graph_preparing",
			"retryable": false, "build_status": "running",
			"detail": "已有技能总谱构建正在运行，请等待完成或先取消当前构建。",
		}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		return payload
	}
	s.activeBuildID = currentTask
	s.invalidateGraphStatusCache()
	s.buildGuard.Unlock()
	progressDispatcher := NewOrderedProgressDispatcher(progress)
	progressDispatcher.Start()
	buildLogger := NewBuildProcessLogger(filepath.Join(graphDir, buildLogFilename), progressDispatcher)
	defer func() {
		s.invalidateGraphStatusCache()
		progressDispatcher.Close()
		// 仅清理本任务占用（后台 goroutine 与 CancelBuild 竞态防护）
		s.buildGuard.Lock()
		if s.activeBuildID == currentTask {
			s.activeBuildID = ""
			s.activeBuildCancel = nil
			s.activeBuildDone = nil
		}
		s.buildGuard.Unlock()
	}()
	if !prestarted {
		buildLogger.Reset()
		buildLogger.Record("update.start", map[string]any{"skills_root": skillsRoot, "out_dir": graphDir, "force": force})
	}
	// 对齐 service.py:618-640：模型探测
	if llmConfig == nil {
		resolved, resolveErr := LLMConfigFromDefaultModel()
		if resolveErr != nil {
			buildLogger.Record("update.failed", map[string]any{"error": fmt.Sprintf("%v", resolveErr), "detail": fmt.Sprintf("%v", resolveErr), "failure_stage": "model.probe"})
			payload := map[string]any{"success": false, "graph_dir": graphDir, "detail": fmt.Sprintf("%v", resolveErr)}
			for key, value := range BuildLogPayload(graphDir, 80) {
				payload[key] = value
			}
			return payload
		}
		llmConfig = resolved
	}
	modelName := llmConfig.Model
	buildLogger.Record("model.probe.start", map[string]any{"model": modelName})
	if probeErr := ProbeModelConnection(ctx, llmConfig); probeErr != nil {
		if ctx.Err() != nil {
			if BuildProgress(ReadBuildLog(graphDir, 80))["status"] != "cancelled" {
				buildLogger.Record("update.cancelled", nil)
			}
			payload := map[string]any{
				"success": false, "graph_dir": graphDir, "cancelled": true,
				"build_status": "cancelled", "detail": "技能总谱构建已取消，可再次执行增量构建继续。",
			}
			for key, value := range BuildLogPayload(graphDir, 80) {
				payload[key] = value
			}
			return payload
		}
		errorText := strings.TrimSpace(probeErr.Error())
		detail := fmt.Sprintf("主模型连接测试未通过：%s", errorText)
		buildLogger.Record("update.failed", map[string]any{"error": errorText, "detail": detail, "failure_stage": "model.probe"})
		payload := map[string]any{"success": false, "graph_dir": graphDir, "detail": detail, "error": errorText}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		return payload
	}
	buildLogger.Record("model.probe.done", map[string]any{"model": modelName})
	// 对齐 service.py:641-647：service_build_graph 委派
	select {
	case <-ctx.Done():
		if BuildProgress(ReadBuildLog(graphDir, 80))["status"] != "cancelled" {
			buildLogger.Record("update.cancelled", nil)
		}
		payload := map[string]any{
			"success": false, "graph_dir": graphDir, "cancelled": true,
			"build_status": "cancelled", "detail": "技能总谱构建已取消，可再次执行增量构建继续。",
		}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		return payload
	default:
	}
	result, buildErr := BuildGraphEntry(ctx, skillsRoot, graphDir, llmConfig, force, buildLogger.Record, config, nil, true, nil)
	if buildErr != nil {
		if ctx.Err() != nil {
			if BuildProgress(ReadBuildLog(graphDir, 80))["status"] != "cancelled" {
				buildLogger.Record("update.cancelled", nil)
			}
			payload := map[string]any{
				"success": false, "graph_dir": graphDir, "cancelled": true,
				"build_status": "cancelled", "detail": "技能总谱构建已取消，可再次执行增量构建继续。",
			}
			for key, value := range BuildLogPayload(graphDir, 80) {
				payload[key] = value
			}
			return payload
		}
		errorText := strings.TrimSpace(buildErr.Error())
		detail := fmt.Sprintf("Symphony 总谱构建失败: %s", errorText)
		buildLogger.Record("update.failed", map[string]any{"error": errorText, "detail": detail})
		payload := map[string]any{"success": false, "graph_dir": graphDir, "detail": detail, "error": errorText}
		for key, value := range BuildLogPayload(graphDir, 80) {
			payload[key] = value
		}
		return payload
	}
	resultDict := result.ToDict()
	if resultDict["success"] != true {
		resultDict["success"] = false
		buildLogger.Record("update.failed", resultDict)
		for key, value := range BuildLogPayload(graphDir, 80) {
			resultDict[key] = value
		}
		return resultDict
	}
	buildLogger.Record("update.done", resultDict)
	for key, value := range BuildLogPayload(graphDir, 80) {
		resultDict[key] = value
	}
	return resultDict
}

// runtimeFor runtime 获取（对齐 service.py:542 _runtime_for；
// llm_config 显式 → transient；默认 → 缓存键复用/重建）。
func (s *SwarmSymphonyService) runtimeFor(config *swarmcommon.SymphonyConfig, llmConfig *LLMConfig) (*SymphonyRuntimeType, error) {
	if s.isClosing() {
		return nil, fmt.Errorf("Symphony service is closing")
	}
	if llmConfig != nil {
		return s.createRuntime(config, llmConfig, false)
	}
	defaultLLM, err := LLMConfigFromDefaultModel()
	if err != nil {
		return nil, err
	}
	llmSignature := LLMConfigSignature(defaultLLM)
	key := strings.Join([]string{
		config.Paths.GraphDir,
		config.Orchestration.Mode,
		fmt.Sprintf("%d", config.Orchestration.TopK),
		fmt.Sprintf("%d", config.Orchestration.MaxDepth),
		fmt.Sprintf("%v", config.Orchestration.MinEdgeConfidence),
		fmt.Sprintf("%v", swarmcommon.EvolutionFlowEnabled(config)),
		llmSignature,
	}, "\x00")
	if s.runtime == nil || s.runtimeKey != key {
		previousRuntime := s.runtime
		if previousRuntime != nil && previousRuntime.FlowEngine != nil {
			// A Flow store has exactly one process owner.（注释原文）
			return previousRuntime, nil
		}
		if previousRuntime != nil {
			s.retireRuntime(previousRuntime)
		}
		created, createErr := s.createRuntime(config, defaultLLM, true)
		if createErr != nil {
			return nil, createErr
		}
		s.runtime = created
		s.runtimeKey = key
	}
	return s.runtime, nil
}

// createRuntime 创建 runtime（对齐 service.py:744 _create_runtime；
// Flow 段 16.8a 装配真身——D-16.6a-b2-1 桩回收）。
func (s *SwarmSymphonyService) createRuntime(config *swarmcommon.SymphonyConfig, llmConfig *LLMConfig, withFlow bool) (*SymphonyRuntimeType, error) {
	model, err := ModelFromConfig(llmConfig)
	if err != nil {
		return nil, err
	}
	// Python: flow_engine = None；with_flow and evolution_flow_enabled(config) 双门控
	var flowEngine *flow.SymphonyFlowEngine
	if withFlow && swarmcommon.EvolutionFlowEnabled(config) {
		// Python: flow_dir = config.paths.graph_dir.parent / "flow"
		flowDir := filepath.Join(filepath.Dir(config.Paths.GraphDir), "flow")
		llm := NewCoreModelSymphonyLLM(model)
		flowEngine = flow.NewSymphonyFlowEngine(
			flowDir,
			FlowConfigFromSwarm(config),
			llm,
			nil,
			nil,
			flow.NewPackageReviewGate(flow.NewLLMPackageReviewAgent(llm)),
			flow.SkillPackAdapter{},
		)
	}
	orchestrationCfg, err := OrchestrationConfigFromSwarm(config, "")
	if err != nil {
		return nil, err
	}
	observer := symphonyObserverAdapterOf(ModelResponseObserverFromConfig(llmConfig))
	runtime, err := coresymphony.NewSymphonyRuntime(
		config.Paths.GraphDir,
		[]any{},
		model,
		observer,
		orchestrationCfg,
		nil,
		GraphConfigFromSwarm(config),
		nil,
		nil,
		GraphScopeID(config.Paths.GraphDir),
	)
	if err != nil {
		return nil, err
	}
	// Python 构造参数 flow_engine=flow_engine——Go 构造后字段注入（D-16.8a-8）
	runtime.FlowEngine = flowEngine
	return runtime, nil
}

// FlowConfigFromSwarm Host 蒸馏阈值→Core 契约映射（对齐 service.py:70
// _symphony_flow_config：仅 min_successes/min_pack_success_rate 两字段；
// Enabled/MaxNarrativeExamples 沿 Core 缺省）。
func FlowConfigFromSwarm(config *swarmcommon.SymphonyConfig) *flow.SymphonyFlowConfig {
	cfg := flow.DefaultSymphonyFlowConfig()
	cfg.MinSuccesses = config.Evolution.Flow.MinSuccesses
	cfg.MinPackSuccessRate = config.Evolution.Flow.MinPackSuccessRate
	return &cfg
}

// retireRuntime 关闭被替换 runtime（对齐 service.py:580；同步形态承载）。
func (s *SwarmSymphonyService) retireRuntime(runtime *SymphonyRuntimeType) {
	if runtime.FlowEngine == nil {
		_ = runtime.Close()
		return
	}
	_ = runtime.Aclose()
}

// repairInterruptedBuildState 修复中断构建（对齐 service.py:1019；
// checkpoint 残留 → cancelled 化，build log 修复）。
func (s *SwarmSymphonyService) repairInterruptedBuildState(graphDir string) {
	// 对齐 service.py:1230-1241：在途构建时不得把运行中日志误判为孤儿取消。
	s.buildGuard.Lock()
	running := s.activeBuildID != ""
	s.buildGuard.Unlock()
	if running {
		return
	}
	if RepairInterruptedBuildLog(graphDir) {
		s.invalidateGraphStatusCache()
		return
	}
	resumeFrom := LatestIncompleteBuild(graphDir)
	if resumeFrom == "" {
		return
	}
	checkpoint := NewBuildCheckpoint(resumeFrom)
	if checkpoint.IsRunning() {
		checkpoint.RecordCancelled("process_interrupted")
	}
}

// readGraphArtifact 读图工件（对齐 service.py:990 _read_graph_artifact）。
func (s *SwarmSymphonyService) readGraphArtifact(graphDir string) (map[string]any, error) {
	runtime, err := newIdentityRuntime(graphDir)
	if err != nil {
		return nil, err
	}
	return runtime.Orchestration().Read("")
}

// GraphScopeID 作用域 ID（对齐 service.py:89 _graph_scope_id：
// f"jiuwenswarm-{sha256(str(graph_dir.resolve())[:20]}"；品牌映射 jiuwenswarm→uapclawswarm）。
func GraphScopeID(graphDir string) string {
	return "uapclawswarm-" + StableIdentitySha256(graphDir)[:20]
}

// ResolveOrchestrationLanguageFromConfig 语言归一（对齐 service.py:1446；
// get_config().preferred_language 默认 zh——注入缝承载，缺省 zh）。
func ResolveOrchestrationLanguageFromConfig() string {
	return orchestrationLanguageFromValue("zh")
}

// orchestrationLanguageFromValue 值归一（language 子包转发）。
func orchestrationLanguageFromValue(value string) string {
	return language.ResolveOrchestrationLanguage(value)
}

// LLMConfigFromDefaultModel 默认模型解析（对齐 llm.py:50 from_default_model；
// 经 configProvider 注入面读 config.yaml，GetDefaultModels 真身）。
func LLMConfigFromDefaultModel() (*LLMConfig, error) {
	// 对齐 from_default_model 内 get_config()：注入缝缺失时回空（报错文案与 Python 一致）
	config := map[string]any{}
	if loaded, loadErr := swarmcommon.ConfigProvider(); loadErr == nil && loaded != nil {
		config = loaded
	}
	models := mappingAnyLocal(config["models"])
	defaultsList := []any{}
	if items, isList := models["defaults"].([]any); isList && len(items) > 0 {
		defaultsList = items
	} else if _, isMap := models["default"].(map[string]any); isMap {
		defaultsList = []any{models["default"]}
	}
	if len(defaultsList) == 0 {
		return nil, fmt.Errorf("No JiuwenSwarm default model is configured in config.yaml.")
	}
	var entry map[string]any
	for _, item := range defaultsList {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		if m["is_default"] == true {
			entry = m
			break
		}
	}
	if entry == nil {
		first, _ := defaultsList[0].(map[string]any)
		entry = first
	}
	return LLMConfigFromModelEntry(entry)
}

// GraphNeedsBuild 状态是否需构建（对齐 service.py:1260 _graph_needs_build；
// stale/missing/empty 三态——status.success ∧ exists ∧ ¬stale → false）。
func GraphNeedsBuild(status map[string]any) bool {
	if status["success"] != true {
		return true
	}
	if status["exists"] != true {
		return true
	}
	return status["stale"] == true
}

// orDefaultString 空串回默认。
func orDefaultString(value, def string) string {
	if value == "" {
		return def
	}
	return value
}

// ensureDirFor 确保目录（保留供加载面）。
func ensureDirFor(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0o755)
}

var (
	_ = os.Stat
	_ = sync.Once{}
)

// mappingAnyLocal 非 dict 回空 dict（本包局部承载）。
func mappingAnyLocal(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}
