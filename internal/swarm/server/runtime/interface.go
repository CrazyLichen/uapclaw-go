package runtime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/team"
	buildctx "github.com/uapclaw/uapclaw-go/internal/swarm/agents/swarm/buildctx"
	"github.com/uapclaw/uapclaw-go/internal/swarm/extensions"
	swsession "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	swruntimeattachments "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/attachments"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/equipment"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skilldev"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/types"
)

// ──────────────────────────── 结构体 ────────────────────────────

// UapClawSwarm Agent 统一门面。
// 提供：SDK 适配器路由、统一对外 API、公共编排
// （session 队列、Skills 路由、heartbeat、流式包装）。
// Python: jiuwenswarm/server/runtime/agent_adapter/interface.py (JiuWenClaw)
type UapClawSwarm struct {
	// rsiHarnessMu / rsiHarnessLoad RSI Harness 热加载状态（Task 17.9c）。
	rsiHarnessMu   sync.Mutex
	rsiHarnessLoad *rsiHarnessLoadState

	// adapter SDK 适配器（延迟初始化，ensureAdapter 时创建）。
	adapter adapter.AgentAdapter

	// skillManager 技能管理器（server 层）。
	skillManager *skill.SkillManager

	// agentConfigService Agent 配置 CRUD 服务。
	agentConfigService *AgentConfigService

	// sessionManager 门面自有的会话任务队列（同会话串行、跨会话并发）
	// Python: self._session_manager = SessionManager()（interface.py:1574）
	//
	// 与 coordinator 是**互斥**关系而非串联：一次请求按 uses_session_runtime 二选一，
	// 走协调器的不再进门面队列（Python service.py:1873 同）。
	sessionManager *session.SessionManager

	// agentRuntime 执行账本归属方（P4 收归）。
	// Python: 门面不持有 Runtime；Go 侧为消除"每个 UapClawSwarm 各持一本账"，
	// 由 AgentManager 创建后经 SetAgentRuntime 注入，账本调用一律经它转接。
	//
	// 构造期即创建一本自有 Runtime（等价于 Python 的"Runtime 自带账本"）：
	// 这样单测直接构造门面也能用，同时 AgentManager 会用共享那本覆盖它。
	//
	// SetAgentRuntime 在 createAgent goroutine 注入，读取方在请求/建实例
	// goroutine（如 TryStartDreaming），必须经 atomics 同步（CI race 实证）。
	agentRuntimeMu sync.RWMutex
	agentRuntime   agentRuntimeHandle

	// skilldevService SkillDev 服务（懒初始化，ensureSkillDevService 时创建）。
	skilldevService *skilldev.SkillDevService

	// adapterMu 保护 adapter 字段的并发访问。
	adapterMu sync.Mutex

	// skilldevMu 保护 skilldevService 字段的并发访问。
	skilldevMu sync.Mutex

	// appCtx 应用级 context，随服务生命周期创建和取消。
	// dreaming 等后台服务使用此 context 而非 context.Background()，
	// 确保服务关闭时后台服务可优雅停止。
	appCtx    context.Context
	appCancel context.CancelFunc
}

// roundStateRounds 轮状态协调器窄面（结构化匹配 swruntime.RoundStateCoordinator，
// 由 CoordinatorPort 的 mark/resume waiting-for-input 两方法构成；接口本身留在
// session 包避免 server/runtime 反向 import swruntime）。
type roundStateRounds interface {
	MarkSessionWaitingForInput(sessionID string, generation int)
	ResumeWaitingForInput(sessionID string, generation int)
}

// agentConfigListerBridge 将 runtime.AgentConfigService 桥接到 adapter.AgentConfigLister 接口。
// 避免 adapter 直接导入 runtime 包造成循环依赖。
// 使用 types.AgentDefinition 共享类型，无需逐字段拷贝。
type agentConfigListerBridge struct {
	svc *AgentConfigService
}

// createInstanceConfig CreateInstance 的内部配置。
type createInstanceConfig struct {
	config  map[string]any
	mode    string
	subMode string
	// agentDefinition 声明式 root-Agent 定义（可为 nil）
	// Python: interface.py:1764 create_instance(..., agent_definition=...)
	agentDefinition map[string]any
}

// uapClawUnloadAdapter 设备卸载缝的门面实现。
type uapClawUnloadAdapter struct {
	swarm *UapClawSwarm
}

// UnloadEquipmentIfLoaded 确保根适配器后委托卸载扇出。
func (u *uapClawUnloadAdapter) UnloadEquipmentIfLoaded(kind, packageID string) error {
	adapter, err := u.swarm.ensureAdapter("")
	if err != nil {
		return err
	}
	return adapter.UnloadEquipmentIfLoaded(kind, packageID)
}

// SetAgentRuntime 注入执行账本归属方（P4）。
// Python: 门面不持有 Runtime，账本调用在 Runtime 内完成
//
// Go 侧由 AgentManager 造出 UapClawSwarm 后注入，避免构造期
// Runtime ↔ Manager ↔ 门面 三者互相引用成环。
func (uc *UapClawSwarm) SetAgentRuntime(runtime agentRuntimeHandle) {
	uc.agentRuntimeMu.Lock()
	defer uc.agentRuntimeMu.Unlock()
	uc.agentRuntime = runtime
}

// currentAgentRuntime 读当前 Runtime 归属方（nil 表示未注入）。
func (uc *UapClawSwarm) currentAgentRuntime() agentRuntimeHandle {
	uc.agentRuntimeMu.RLock()
	defer uc.agentRuntimeMu.RUnlock()
	return uc.agentRuntime
}

// currentSessionMessageService 读 mailbox 服务引用（nil=未装配）。
// Python: get_current_runtime().session_message_service 的 Go 注入等价物。
func (uc *UapClawSwarm) currentSessionMessageService() any {
	if rt := uc.currentAgentRuntime(); rt != nil {
		return rt.SessionMessageService()
	}
	return nil
}

// executionCoordinator 返回执行账本（经 Runtime，未注入时退回自身字段）。
// Python: service.py 内 self._session_coordinator
func (uc *UapClawSwarm) executionCoordinator() swsession.CoordinatorPort {
	if runtime := uc.currentAgentRuntime(); runtime != nil {
		return runtime.Coordinator()
	}
	return nil
}

// ProcessMessage 通过门面自有的会话调度器处理请求。
// Python: interface.py process_message（schedule_session=True）
//
// 与 ExecuteMessage 的唯一区别是调度归属：本方法把执行排进门面会话队列
// （同会话串行），适用于不归 Runtime 协调器管的零碎 RPC。
func (uc *UapClawSwarm) ProcessMessage(
	ctx context.Context, request *schema.AgentRequest,
) (*schema.AgentResponse, error) {
	return uc.processMessageInternal(ctx, request, true)
}

// ExecuteMessage 执行一次由 AgentRuntime 拥有调度的请求。
// Python: interface.py execute_message（schedule_session=False）
//
// 不排门面队列：Runtime 协调器已经为它分配了执行与代次，再排一次会把
// 同一请求调度两遍。
func (uc *UapClawSwarm) ExecuteMessage(
	ctx context.Context, request *schema.AgentRequest,
) (*schema.AgentResponse, error) {
	return uc.processMessageInternal(ctx, request, false)
}

// processMessageInternal 处理非流式请求的公共实现。
// Python: interface.py _process_message(request, schedule_session=...)
//
// scheduleSession 为真时把执行排进门面会话队列（同会话串行）；
// 为假时直接执行（Runtime 协调器已负责调度）。
func (uc *UapClawSwarm) processMessageInternal(
	ctx context.Context, request *schema.AgentRequest, scheduleSession bool,
) (*schema.AgentResponse, error) {
	if !scheduleSession || uc.sessionManager == nil {
		return uc.runMessageDirect(ctx, request)
	}
	sessionID := session.GetSessionID(request.SessionID)
	value, err := uc.sessionManager.SubmitAndWait(ctx, sessionID,
		func(taskCtx context.Context) (any, error) {
			return uc.runMessageDirect(taskCtx, request)
		})
	if err != nil {
		return nil, err
	}
	response, _ := value.(*schema.AgentResponse)
	return response, nil
}

// runMessageDirect 直接执行一次非流式 Agent 请求（不经门面队列）。
// Python: JiuWenClaw.process_message(request) 的实现体
func (uc *UapClawSwarm) runMessageDirect(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	// Python: logger.info：请求日志
	sessionIDForLog := ""
	if request.SessionID != nil {
		sessionIDForLog = *request.SessionID
	}
	logger.Info(logComponent).
		Str("event_type", "process_message").
		Str("request_id", request.RequestID).
		Str("channel_id", request.ChannelID).
		Str("session_id", sessionIDForLog).
		Msg("processing non-stream request")

	// Python: interface.py:3408 —— COMMAND_GOAL 在无状态 RPC / skills 判定之前
	// 单独处理，且不写 user 历史（:4205 的条件）。此前缺这段，导致
	// command.goal 被当普通 chat 轮执行：写空 query 历史 + 调模型。
	if request.ReqMethod == schema.ReqMethodCommandGoal {
		return uc.processGoalCommand(ctx, request)
	}

	// 1. CANCEL 分支 → 委托 ProcessInterrupt
	if request.ReqMethod == schema.ReqMethodChatCancel {
		return uc.ProcessInterrupt(ctx, request)
	}

	// 2. 无状态 RPC 分支（skills/skilldev/plugins/Skill Graph）不需要 adapter，
	// 对齐 Python interface.py:3509-3523：在 _ensure_adapter 之前检查，避免触发
	// adapter 懒初始化；SkillDev 优先于 Skills 判断。
	if resp, err := uc.handleSkillDevRequest(ctx, request); resp != nil || err != nil {
		return resp, err
	}
	if resp, err := uc.handleSkillsRequest(ctx, request); resp != nil || err != nil {
		return resp, err
	}
	if resp, err := uc.handlePluginsRequest(ctx, request); resp != nil || err != nil {
		return resp, err
	}

	// 3. 确保 adapter
	mode := uc.adapterModeForRequest(request)
	a, err := uc.ensureAdapter(mode)
	if err != nil {
		return nil, err
	}

	// 4. ANSWER 分支
	if request.ReqMethod == schema.ReqMethodChatAnswer {
		return a.HandleUserAnswer(ctx, request)
	}

	// 5. heartbeat 分支
	if resp, herr := a.HandleHeartbeat(ctx, request); resp != nil {
		return resp, herr
	}

	// 8. 常规对话
	sessionID := session.NormalizeSessionID(uc.extractSessionID(request))

	// 记录 user 历史，对齐 Python：补传 mode 和 channel_metadata
	userMode := ""
	if p := parseRequestParams(request); p != nil {
		if m, ok := p["mode"].(string); ok {
			userMode = m
		}
	}
	if userMode == "" {
		userMode = "unknown"
	}
	session.AppendHistoryRecord(sessionID, request.RequestID, request.ChannelID,
		"user", uc.extractQuery(request), float64(time.Now().UnixMilli())/1000,
		"", nil, request.Metadata, userMode)

	// 构建 inputs
	inputs, memoryMode, _ := uc.BuildInputs(request)

	// 云端记忆对话前钩子（对齐 Python: interface.py:834-845 MEMORY_BEFORE_CHAT trigger）
	if memoryMode == "cloud" {
		extensions.TriggerMemoryBeforeChat(ctx, request, inputs, filepath.Join(workspace.AgentRootDir(), "home"), parseRequestParams(request))
	}

	// 提交到会话协调器并等待结果
	// Python: AgentRuntime 的 _session_coordinator.run_unary（10.3.28d 取代 sessionManager.SubmitAndWait）
	//
	// 账本一律经 Runtime 取（Python 门面不持有 coordinator，见 doc.go）。
	// 注意：这里**不能提前 return**——后面的 assistant 历史与 MEMORY_AFTER_CHAT
	// 钩子必须对所有执行路径生效（Python 只有一个出口）。
	coordinator := uc.executionCoordinator()
	if coordinator == nil {
		return nil, swsession.ErrCoordinatorUnavailable
	}
	_, _ = coordinator.RegisterSession(sessionID, request.ChannelID,
		swsession.SessionPersistencePolicyPersistent)
	workKind := swsession.SessionWorkKindChatStream
	if runtime := uc.currentAgentRuntime(); runtime != nil {
		if kind := runtime.EffectiveSessionWorkKindOf(request); kind != nil {
			workKind = *kind
		}
	}
	result, err := coordinator.RunUnary(ctx, sessionID, request.RequestID,
		workKind,
		func(taskCtx context.Context) (any, error) {
			return a.ProcessMessageImpl(taskCtx, request, inputs)
		},
		swsession.UnaryOptions{})
	if err != nil {
		return nil, err
	}

	resp, ok := result.(*schema.AgentResponse)
	if !ok || resp == nil {
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(true),
		), nil
	}

	// 记录 assistant 历史
	assistantContent := ""
	if resp.OK {
		assistantContent = uc.extractResponseContent(resp)
		// Python: 补传 extra 和 mode
		assistantMode := ""
		if p := parseRequestParams(request); p != nil {
			if m, ok := p["mode"].(string); ok {
				assistantMode = m
			}
		}
		if assistantMode == "" {
			assistantMode = "unknown"
		}
		session.AppendHistoryRecord(sessionID, request.RequestID, request.ChannelID,
			"assistant", assistantContent, float64(time.Now().UnixMilli())/1000,
			"chat.final", nil, nil, assistantMode)
	}

	// 云端记忆对话后钩子（对齐 Python: interface.py:852-878 MEMORY_AFTER_CHAT trigger。
	// Python 双条件 result.ok and payload.get("content")——响应无内容不触发）
	if memoryMode == "cloud" && resp.OK && assistantContent != "" {
		extensions.TriggerMemoryAfterChat(ctx, request, assistantContent, filepath.Join(workspace.AgentRootDir(), "home"), parseRequestParams(request))
	}

	return resp, nil
}

// ProcessMessageStream 通过门面自有的会话调度器处理流式请求。
// Python: interface.py process_message_stream（schedule_session=True）
//
// 与 ExecuteMessageStream 的唯一区别是调度归属；流式请求一旦排进队列，
// 返回的 channel 由队列内的执行协程生产，调用方照常消费。
func (uc *UapClawSwarm) ProcessMessageStream(
	ctx context.Context, request *schema.AgentRequest,
) (<-chan *schema.AgentResponseChunk, error) {
	return uc.processMessageStreamInternal(ctx, request, true)
}

// ExecuteMessageStream 执行一次由 AgentRuntime 拥有调度的流式请求。
// Python: interface.py execute_message_stream（schedule_session=False）
func (uc *UapClawSwarm) ExecuteMessageStream(
	ctx context.Context, request *schema.AgentRequest,
) (<-chan *schema.AgentResponseChunk, error) {
	return uc.processMessageStreamInternal(ctx, request, false)
}

// processMessageStreamInternal 流式请求的公共实现。
// Python: interface.py _process_message_stream(request, schedule_session=...)
//
// 流式不能像非流式那样"先排队再同步等结果"：队列里跑的是生产协程，
// 调用方要在外面消费它产出的 channel。这里用转接协程把队列内的输出搬到
// 外层 channel，保证调用方拿到的仍是连续流。
func (uc *UapClawSwarm) processMessageStreamInternal(
	ctx context.Context, request *schema.AgentRequest, scheduleSession bool,
) (<-chan *schema.AgentResponseChunk, error) {
	// Python: interface.py:4175 —— 流式 command.goal 的 get/pause/clear 在此单帧
	// 短路（控制类流量不进会话队列）；set/resume 继续走下面的完整流式链
	// （适配器的 attach→control 两段映射）。
	if request.ReqMethod == schema.ReqMethodCommandGoal {
		if action := goalActionOf(request); action != "set" && action != "resume" {
			chunks, goalErr := uc.processGoalCommandStream(ctx, request)
			if goalErr != nil {
				return nil, goalErr
			}
			out := make(chan *schema.AgentResponseChunk, len(chunks))
			for _, chunk := range chunks {
				out <- chunk
			}
			close(out)
			return out, nil
		}
	}
	sessionID := session.GetSessionID(request.SessionID)

	// 执行接线（Python service.py:2261-2418 对齐）：work_kind 非 None 的
	// 会话执行型请求经 coordinator 注册 execution（RunStream/RunTeamStream）。
	// 接线点在门面（用户确认）：必须在 scheduleSession 早退回普通直调前判定，
	// 否则 ExecuteMessageStream（scheduleSession=false）永远绕过协调器；
	// EffectiveSessionWorkKindOf 同步完成陈旧 ask_user 降级（Python :2254）。
	// work_kind 为 nil（非会话执行型）或 coordinator 不可用时维持原队列路径。
	if runtime := uc.currentAgentRuntime(); runtime != nil {
		if kind := runtime.EffectiveSessionWorkKindOf(request); kind != nil {
			if *kind == swsession.SessionWorkKindSessionInput {
				return uc.runViaSessionInputCoordinator(ctx, request, sessionID, runtime)
			}
			return uc.runViaExecutionCoordinator(ctx, request, sessionID, *kind, runtime)
		}
	}
	if !scheduleSession || uc.sessionManager == nil {
		return uc.runMessageStreamDirect(ctx, request)
	}
	inner := make(chan *schema.AgentResponseChunk)
	ready := make(chan error, 1)
	uc.sessionManager.SubmitTask(ctx, sessionID, func(taskCtx context.Context) (any, error) {
		stream, streamErr := uc.runMessageStreamDirect(taskCtx, request)
		if streamErr != nil {
			ready <- streamErr
			close(inner)
			return nil, streamErr
		}
		ready <- nil
		for chunk := range stream {
			select {
			case inner <- chunk:
			case <-taskCtx.Done():
				close(inner)
				return nil, taskCtx.Err()
			}
		}
		close(inner)
		return nil, nil
	})
	// 等首个结果（错误或"已开始生产"），避免调用方拿到空 channel 却不知原因
	if err := <-ready; err != nil {
		return nil, err
	}
	return inner, nil
}

// runMessageStreamDirect 直接执行一次流式 Agent 请求（不经门面队列）。
// Python: JiuWenClaw.process_message_stream(request) 的实现体
func (uc *UapClawSwarm) runMessageStreamDirect(ctx context.Context, request *schema.AgentRequest) (<-chan *schema.AgentResponseChunk, error) {
	// Python: logger.info：流式请求日志
	sessionIDForLog := ""
	if request.SessionID != nil {
		sessionIDForLog = *request.SessionID
	}
	logger.Info(logComponent).
		Str("event_type", "process_message_stream").
		Str("request_id", request.RequestID).
		Str("channel_id", request.ChannelID).
		Str("session_id", sessionIDForLog).
		Msg("processing stream request")

	// 1. SkillDev 流式分支
	if skill.IsSkillDevMethod(request.ReqMethod) {
		return uc.handleSkillDevStreamRequest(ctx, request)
	}

	// 2. 确保 adapter
	mode := uc.adapterModeForRequest(request)
	a, err := uc.ensureAdapter(mode)
	if err != nil {
		return nil, err
	}

	// 3. 提取 sessionID
	sessionID := session.NormalizeSessionID(uc.extractSessionID(request))

	// Team 模式判断（对齐 Python: interface.py:909-918）
	isTeam := isTeamMode(request)
	isAutoResume := isAutoHarnessResume(request)

	// 4. 记录 user 历史，对齐 Python：mode 取 request.params["mode"]，空时设为 "unknown"
	userMode := ""
	if p := parseRequestParams(request); p != nil {
		if m, ok := p["mode"].(string); ok {
			userMode = m
		}
	}
	if userMode == "" {
		userMode = "unknown"
	}
	session.AppendHistoryRecord(sessionID, request.RequestID, request.ChannelID,
		"user", uc.extractQuery(request), float64(time.Now().UnixMilli())/1000,
		"", nil, request.Metadata, userMode)

	// 5. 构建 inputs
	inputs, memoryMode, rawQuery := uc.BuildInputs(request)

	// Team 模式：使用原始 query，不经过 BuildUserPrompt 包装（对齐 Python: interface.py:940-949）
	if isTeam {
		if _, ok := inputs["query"].(*interaction.InteractiveInput); !ok {
			inputs["query"] = rawQuery
			logger.Info(logComponent).
				Str("event_type", "team_raw_query").
				Str("raw_query", truncateStr(rawQuery, 100)).
				Msg("team mode using original query")
		}
	}

	// 云端记忆对话前钩子（对齐 Python: interface.py:951-963 MEMORY_BEFORE_CHAT trigger）
	if memoryMode == "cloud" {
		extensions.TriggerMemoryBeforeChat(ctx, request, inputs, filepath.Join(workspace.AgentRootDir(), "home"), parseRequestParams(request))
	}

	// 6. 创建中转 channel
	outCh := make(chan *schema.AgentResponseChunk, 64)

	// 7. 生产者 goroutine
	go func() {
		// 结束时关闭 outCh（对齐 Python 队列哨兵语义：消费者顺序处理完所有 chunk 后退出）。
		// 关闭的带缓冲 channel 接收端会先排空缓冲数据再返回 !ok，天然保证不丢 chunk。
		defer close(outCh)
		chunkCh, streamErr := a.ProcessMessageStreamImpl(ctx, request, inputs)
		if streamErr != nil {
			// Python: except asyncio.CancelledError：取消不作为错误（不落 history、不发帧）。
			// 注意只能以 ctx 状态判定：WrapError 曾用 %v 断链，errors.Is(err, …) 不可靠。
			if utils.Canceled(ctx) {
				return
			}
			// Python: append_history_record(event_type="chat.error", ...)
			errMode := ""
			if p := parseRequestParams(request); p != nil {
				if m, ok := p["mode"].(string); ok {
					errMode = m
				}
			}
			if errMode == "" {
				errMode = "unknown"
			}
			session.AppendHistoryRecord(sessionID, request.RequestID, request.ChannelID,
				"assistant", streamErr.Error(), float64(time.Now().UnixMilli())/1000,
				"chat.error", nil, nil, errMode)
			outCh <- schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
				map[string]any{"event_type": "chat.error", "error": streamErr.Error()},
			)
			return
		}
		for chunk := range chunkCh {
			outCh <- chunk
		}
	}()

	// 8. 消费者 goroutine
	resultCh := make(chan *schema.AgentResponseChunk, 64)
	go func() {
		defer close(resultCh)
		var finalAnswerContent string
		var finalAnswerChunks []string

		// 顺序消费 outCh 直至关闭（对齐 Python 异步队列 + 哨兵的顺序语义：
		// 每个 chunk 都完整经过 history 记录与 finalAnswer 收集，不存在跳过路径）
		for chunk := range outCh {
			if payload := chunk.Payload; payload != nil {
				if eventType, _ := payload["event_type"].(string); eventType != "" {
					// 取消后的错误帧一律丢弃（既不下发也不落 history）。
					// 对齐 Python：取消（CancelledError）不产生 chat.error；Go 侧错误帧
					// 源头分散（ReAct 收尾、task-loop 轮次结果、adapter 兜底），在这里统一收口。
					if eventType == "chat.error" && utils.Canceled(ctx) {
						continue
					}
					switch eventType {
					case "chat.input_received":
						// 补充输入用户记录由输入边界事件落盘（Python interface.py:4677
						// _persist_input_boundary）；不作为 assistant 事件记录。
						uc.recordStreamInputBoundaryHistory(sessionID, request, payload)
					case "chat.output_phase":
						// 相位边界标记只下发前端做气泡分段，不落 assistant 历史
						// （Python interface.py:5035-5053）。
					default:
						if shouldRecordHistory(eventType) {
							// Python: 补传 mode
							streamMode := streamRequestMode(request)
							// Python: extra_fields = payload 去掉 event_type/content 后的全部字段
							// （对齐 interface.py:1063/1102；team.message 额外展平 event 子字段）
							extraFields := payloadExtras(payload)
							extraFields = mergeTeamEventExtras(extraFields, payload)
							session.AppendHistoryRecord(sessionID, request.RequestID, request.ChannelID,
								"assistant", extractChunkContent(payload), float64(time.Now().UnixMilli())/1000,
								eventType, extraFields, nil, streamMode)
						}
					}
					// Python: context_compression_state 事件写入 compact history
					if eventType == "context_compression_state" {
						compMode := ""
						if p := parseRequestParams(request); p != nil {
							if m, ok := p["mode"].(string); ok {
								compMode = m
							}
						}
						if compMode == "" {
							compMode = "unknown"
						}
						session.AppendCompactHistoryFromPayload(payload, sessionID, request.RequestID, request.ChannelID, compMode)
					}
					switch eventType {
					case "chat.final":
						if c, ok := payload["content"].(string); ok {
							finalAnswerContent = c
						}
					case "chat.delta":
						if c, ok := payload["content"].(string); ok {
							finalAnswerChunks = append(finalAnswerChunks, c)
						}
					}
				}
			}
			resultCh <- chunk
		}

		// 云端记忆对话后钩子（对齐 Python: interface.py:1134-1146 MEMORY_AFTER_CHAT trigger）
		if memoryMode == "cloud" {
			assistantMessage := finalAnswerContent
			if assistantMessage == "" {
				assistantMessage = strings.Join(finalAnswerChunks, "")
			}
			extensions.TriggerMemoryAfterChat(ctx, request, assistantMessage, filepath.Join(workspace.AgentRootDir(), "home"), parseRequestParams(request))
		}
		resultCh <- schema.NewTerminalChunk(request.RequestID, request.ChannelID)
	}()

	// 9. 提交流式任务
	// Auto-Harness resume 绕过 Session 队列（对齐 Python: interface.py:1007-1012）
	// 注意：Go 中流式请求已直接通过 goroutine 执行，不经过 SubmitAndWait 串行化，
	// EnsureSessionProcessor 仅确保 session 有追踪/取消能力。
	if isAutoResume {
		logger.Info(logComponent).
			Str("request_id", request.RequestID).
			Str("session_id", sessionID).
			Msg("auto-harness resume request")
	} else {
		// ⤵️ 10.6.19-23: Team 后续请求绕过 Session 队列（等待 TeamManager）
		// S09: 缺少 is_team_first_request 判断逻辑，Team 模式下后续请求会错误排队
		// Python 通过 team_manager.active_session_id / pending_session_id / has_stream_task 判断首次/后续
		if coordinator := uc.executionCoordinator(); coordinator != nil {
			_, _ = coordinator.RegisterSession(sessionID, "", swsession.SessionPersistencePolicyPersistent)
		}
	}

	return resultCh, nil
}

// ProcessInterrupt 处理中断请求。
// Python: JiuWenClaw._process_interrupt(request)
func (uc *UapClawSwarm) ProcessInterrupt(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	intent := uc.extractIntent(request)
	sessionID := session.NormalizeSessionID(uc.extractSessionID(request))

	// Team 模式分流（对齐 Python: interface.py:702-763）
	if isTeamMode(request) {
		return uc.processTeamInterrupt(ctx, request, intent, sessionID)
	}

	mode := uc.adapterModeForRequest(request)
	a, err := uc.ensureAdapter(mode)
	if err != nil {
		return nil, err
	}

	// 暂停/恢复
	if intent == "pause" || intent == "resume" {
		return a.ProcessInterrupt(ctx, request)
	}

	// 补充信息
	if intent == "supplement" {
		resp, err := a.ProcessInterrupt(ctx, request)
		_, _ = uc.cancelExecution(sessionID, swsession.CancelExecutionOptions{
			RequestID: &sessionID,
		})
		return resp, err
	}

	// cancel（默认）
	resp, err := a.ProcessInterrupt(ctx, request)
	uc.cancelTeamWorkForSession(sessionID, request.ChannelID, "interrupt(intent="+intent+"): ")
	waitTimeout := 5 * time.Second
	_, _ = uc.cancelExecution(sessionID, swsession.CancelExecutionOptions{
		RequestID:   &sessionID,
		WaitTimeout: &waitTimeout,
	})
	return resp, err
}

// GetContextUsage 获取上下文使用量。
// Python: JiuWenClaw.get_context_usage(session_id) → adapter.GetContextUsage
func (uc *UapClawSwarm) GetContextUsage(ctx context.Context, sessionID string) (map[string]any, error) {
	a, err := uc.ensureAdapter("agent")
	if err != nil {
		return map[string]any{"usage": 0, "limit": 0}, err
	}
	cc, ok := a.(adapter.ContextCompressor)
	if !ok {
		return map[string]any{"usage": 0, "limit": 0}, nil
	}
	return cc.GetContextUsage(ctx, sessionID)
}

// CompressContext 压缩上下文。
// Python: JiuWenClaw.compress_context(session_id, return_state=True) → adapter.CompressContext
func (uc *UapClawSwarm) CompressContext(ctx context.Context, sessionID string) (map[string]any, error) {
	a, err := uc.ensureAdapter("agent")
	if err != nil {
		return map[string]any{"ok": false, "compressed": false}, err
	}
	cc, ok := a.(adapter.ContextCompressor)
	if !ok {
		return map[string]any{"ok": false, "compressed": false}, nil
	}
	// session=nil 安全：DeepAdapter.CompressContext 内部通过 WithCompressSessionID 传递 sessionID，
	// contextEngine 做 sess → opt.SessionID → defaultSessionID 三层 fallback。
	return cc.CompressContext(ctx, sessionID, nil, true)
}

// GenerateRecap 生成会话回顾。
// Python: JiuWenClaw.generate_recap(session_id) → adapter.GenerateRecap
func (uc *UapClawSwarm) GenerateRecap(ctx context.Context, sessionID string) (map[string]any, error) {
	a, err := uc.ensureAdapter("agent")
	if err != nil {
		return map[string]any{"status": "failed", "error": err.Error()}, err
	}
	cc, ok := a.(adapter.ContextCompressor)
	if !ok {
		return map[string]any{"status": "failed", "error": "adapter 未实现 ContextCompressor"}, nil
	}
	return cc.GenerateRecap(ctx, sessionID)
}

// SwitchMode 切换运行模式，执行完整的 session 生命周期。
// 流程：preRun → switchMode → loadState → updateState → postRun
//
// Python: jiuwenswarm/server/agent_ws_server.py:1145-1154
func (uc *UapClawSwarm) SwitchMode(ctx context.Context, sessionID, subMode string) error {
	// adapterSnapshot 加锁读：与 Cleanup 的 `uc.adapter = nil` 并发时不得裸读。
	a := uc.adapterSnapshot()
	if a == nil {
		return nil
	}
	return a.SwitchMode(ctx, sessionID, subMode)
}

// CreateInstance 创建 Agent 实例。
// Python: JiuWenClaw.create_instance(config=None, *, mode="agent", sub_mode=None)
func (uc *UapClawSwarm) CreateInstance(opts ...CreateInstanceOption) error {
	cfg := defaultCreateInstanceConfig()
	for _, o := range opts {
		o(&cfg)
	}
	a, err := uc.ensureAdapter(cfg.mode)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := a.CreateInstance(ctx, cfg.config, cfg.mode, cfg.subMode, cfg.agentDefinition); err != nil {
		return err
	}
	logger.Info(logComponent).
		Str("sdk", adapter.ResolveSDKChoice()).
		Str("mode", cfg.mode).
		Str("sub_mode", cfg.subMode).
		Msg("UapClawSwarm Agent instance created")
	// 启动 dreaming 后台任务（对齐 Python: interface.py:319-322）
	if dreamer, ok := a.(adapter.DreamingController); ok {
		go func() {
			_ = dreamer.TryStartDreaming(uc.appCtx, func() bool {
				return uc.hasActiveExecutions()
			})
		}()
	}
	return nil
}

// ReloadAgentConfig 重载 Agent 配置。
// Python: JiuWenClaw.reload_agent_config(config_base, env_overrides,
// target_session_id, reload_scopes)
func (uc *UapClawSwarm) ReloadAgentConfig(configBase map[string]any, envOverrides map[string]any,
	targetSessionID string, reloadScopes []string) error {
	uc.adapterMu.Lock()
	a := uc.adapter
	uc.adapterMu.Unlock()
	if a == nil {
		return nil
	}
	// 停止 dreaming（对齐 Python: interface.py:336-337）
	if dreamer, ok := a.(adapter.DreamingController); ok {
		_ = dreamer.TryStopDreaming(uc.appCtx)
	}
	if err := a.ReloadAgentConfig(context.Background(), configBase, envOverrides, targetSessionID, reloadScopes); err != nil {
		return err
	}
	// 重启 dreaming（对齐 Python: interface.py:340-343）
	if dreamer, ok := a.(adapter.DreamingController); ok {
		go func() {
			_ = dreamer.TryStartDreaming(uc.appCtx, func() bool {
				return uc.hasActiveExecutions()
			})
		}()
	}
	return nil
}

// CancelInflightWork 取消在途任务。
// Python: JiuWenClaw.cancel_inflight_work(log_prefix)
func (uc *UapClawSwarm) CancelInflightWork(reason string) error {
	_ = uc.closeCoordinator()
	uc.adapterMu.Lock()
	a := uc.adapter
	uc.adapterMu.Unlock()
	if a == nil {
		return nil
	}
	// Python: abort_fn = getattr(adapter, "abort_on_gateway_disconnect", None)
	if aborter, ok := a.(interface {
		AbortOnGatewayDisconnect(ctx context.Context) error
	}); ok {
		if err := aborter.AbortOnGatewayDisconnect(context.Background()); err != nil {
			logger.Error(logComponent).Err(err).
				Str("event_type", "GATEWAY_DISCONNECT_ABORT_FAILED").
				Msg("adapter.AbortOnGatewayDisconnect failed")
		}
	}
	return nil
}

// Cleanup 清理资源。
// Python: JiuWenClaw.cleanup()
func (uc *UapClawSwarm) Cleanup() error {
	uc.adapterMu.Lock()
	a := uc.adapter
	uc.adapter = nil
	uc.adapterMu.Unlock()
	if a != nil {
		_ = a.Cleanup()
	}
	return nil
}

// GetInstance 获取底层 DeepAgent 实例。
// Python: JiuWenClaw.get_instance() → self._adapter._instance（返回 DeepAgent）
//
// 10.3.28f 起根 adapter 是纯 router，不再持有自己的 DeepAgent，
// 因此该方法在"该 agent 只有根、尚未发生任何会话"时返回 nil。
// 需要"该会话正在跑的实例"请用 GetLiveSessionInstance。
// ResolveTTSERail 解析该会话的驻留 TTSE rail（无/未启用返回 nil）。
// Python: diagnosis/ttse_trigger.py:85-107 _resolve_rail 的适配器解析面。
func (uc *UapClawSwarm) ResolveTTSERail(ctx context.Context, sessionID string) *evolution.TTSERail {
	if uc == nil {
		return nil
	}
	a := uc.adapterSnapshot()
	if a == nil {
		return nil
	}
	resolver, ok := a.(adapter.TTSERailResolver)
	if !ok {
		return nil
	}
	return resolver.ResolveTTSERail(ctx, sessionID)
}

// SetAdapterForTest 注入外部构建的适配器（仅测试用）。
// 集成测试需要 AgentManager 持有测试自建的 *DeepAdapter 以驱动会话并断言
// 其内部状态（模型缓存/压缩处理器）；生产路径 adapter 由 ensureAdapter 构建。
func (uc *UapClawSwarm) SetAdapterForTest(a adapter.AgentAdapter) {
	uc.adapterMu.Lock()
	uc.adapter = a
	uc.adapterMu.Unlock()
}

func (uc *UapClawSwarm) GetInstance() *harness.DeepAgent {
	if uc == nil {
		return nil
	}
	a := uc.adapterSnapshot()
	if a == nil {
		return nil
	}
	return a.Instance()
}

// EnsureInstance 确保该 agent 的 DeepAgent 就绪并返回。
// Python: interface.py ensure_instance（:5779-5793）
//
// 根的 DeepAgent 是惰建的（_skip_own_instance_build :12727）：
// chat 路径只建会话 child，只有"需要 DeepAgent 句柄的非 chat 路径"
// （plan 状态读写、harness 包装配、rewind 等）才会在这里把它建出来。
func (uc *UapClawSwarm) EnsureInstance(ctx context.Context) (*harness.DeepAgent, error) {
	if uc == nil {
		return nil, nil
	}
	a, err := uc.ensureAdapter("agent")
	if err != nil {
		return nil, err
	}
	// AgentAdapter 已是主接口方法，直接调用（规则 10）
	return a.EnsureInstance(ctx)
}

// EnsureLiveSessionInstance 确保该会话的子适配器已启动，返回其 DeepAgent。
// Python: interface.py ensure_live_session_instance（:5809-5821）
//
// 上游用途写明：plan 状态同步必须写进"即将承接 chat.send 的那个 Session"，
// 而非临时 Session。与 EnsureInstance（建本适配器自己的 DeepAgent）是
// 两个不同方法，不可互换。
func (uc *UapClawSwarm) EnsureLiveSessionInstance(ctx context.Context, sessionID string) (*harness.DeepAgent, error) {
	if live := uc.GetLiveSessionInstance(sessionID); live != nil {
		return live, nil
	}
	a, err := uc.ensureAdapter("agent")
	if err != nil {
		return nil, err
	}
	return a.EnsureLiveSessionInstance(ctx, sessionID)
}

// GetLiveSessionInstance 返回正在跑该会话的 DeepAgent，没有则 nil。
// Python: interface.py get_live_session_instance（:5795-5808）
//
// 会话分身后 DeepAgent 按会话各一份，plan 状态、上下文用量等运行态
// 都挂在"那一个"上；取根的 instance 是错的。
func (uc *UapClawSwarm) GetLiveSessionInstance(sessionID string) *harness.DeepAgent {
	if uc == nil {
		return nil
	}
	a := uc.adapterSnapshot()
	if a == nil {
		return nil
	}
	return a.GetLiveSessionInstance(sessionID)
}

// ListCustomAgents 实现 adapter.AgentConfigLister 接口。
func (b *agentConfigListerBridge) ListCustomAgents() []*types.AgentDefinition {
	return b.svc.ListCustomAgents()
}

// ──────────────────────────── 枚举 ────────────────────────────
// agentRuntimeHandle 门面需要的 Runtime 能力（与 AgentRuntimeHandle 同形）。
//
// 上游 interface.py 的门面对 Runtime 只用到 coordinator 相关能力（账本登记、
// 取消、关协调器、活跃判定），没有一处需要 Runtime 的完整方法面。Go 侧用窄接口
// 代替 *swruntime.AgentRuntime，使本文件不 import swarm/runtime 的具体类型。
type agentRuntimeHandle = AgentRuntimeHandle

// CreateInstanceOption CreateInstance 的可选参数。
type CreateInstanceOption func(*createInstanceConfig)

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 日志组件标识
const logComponent = logger.ComponentAgentServer

// ──────────────────────────── 导出函数 ────────────────────────────
// WithCreateInstanceConfig 设置 CreateInstance 配置。
func WithCreateInstanceConfig(config map[string]any) CreateInstanceOption {
	return func(c *createInstanceConfig) { c.config = config }
}

// WithCreateInstanceMode 设置 CreateInstance 模式。
func WithCreateInstanceMode(mode string) CreateInstanceOption {
	return func(c *createInstanceConfig) { c.mode = mode }
}

// WithCreateInstanceSubMode 设置 CreateInstance 子模式。
func WithCreateInstanceSubMode(subMode string) CreateInstanceOption {
	return func(c *createInstanceConfig) { c.subMode = subMode }
}

// WithCreateInstanceAgentDefinition 设置声明式 root-Agent 定义。
// Python: interface.py:1786 create_kwargs["agent_definition"] = dict(agent_definition)
func WithCreateInstanceAgentDefinition(agentDefinition map[string]any) CreateInstanceOption {
	return func(c *createInstanceConfig) { c.agentDefinition = agentDefinition }
}

// NewUapClaw 创建 UapClawSwarm 实例。
// Python: JiuWenClaw.__init__()
//
// 账本不再由门面持有：AgentRuntime 构造期自建（Python
// `session_coordinator or RuntimeSessionCoordinator()`）。门面这里造一个自有
// Runtime 只是为了让"直接构造门面"的单测也有可用账本；生产路径上
// AgentManager 会用共享的那本覆盖（SetAgentRuntime）。
func NewUapClaw() *UapClawSwarm {
	appCtx, appCancel := context.WithCancel(context.Background())
	sm := skill.NewSkillManager(workspace.AgentWorkspaceDir())
	sm.SetSymphonyService(swarmtools.GetSwarmSymphonyService())
	uc := &UapClawSwarm{
		skillManager:       sm,
		agentConfigService: NewAgentConfigService(workspace.WorkspaceDir()),
		appCtx:             appCtx,
		appCancel:          appCancel,
		sessionManager:     session.NewSessionManager(),
	}
	// 设备卸载缝注入（extension_package_manager update/delete/uninstall 的
	// unload-live 联动；Python: interface_deep.py unload_equipment_if_loaded
	// 经 self._adapter 属性探测）。懒初始化适配器，未启动前 no-op。
	equipment.SetUnloadLiveAdapter(&uapClawUnloadAdapter{swarm: uc})
	// skill_manager 检索能力依赖显式注入（批四拍板：替代包级 hook，D-L12 修订）
	swarmtools.WireSkillRetrievalDeps(uc.skillManager)
	return uc
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// defaultCreateInstanceConfig 返回 CreateInstance 默认配置。
func defaultCreateInstanceConfig() createInstanceConfig {
	return createInstanceConfig{mode: "agent"}
}

// isTeamMode 判断请求是否为 Team 模式。
// Python: is_team_mode = team_flag or (mode in {"team", "team.plan", "code.team"})
func isTeamMode(request *schema.AgentRequest) bool {
	params := parseRequestParams(request)
	if teamFlag, ok := params["team"].(bool); ok && teamFlag {
		return true
	}
	if mode, ok := params["mode"].(string); ok {
		return schema.IsTeamMode(mode)
	}
	return false
}

// isAutoHarnessResume 判断请求是否为 Auto-Harness resume。
// Python: is_auto_harness_resume = mode == "auto_harness" and isinstance(activate_response, dict)
func isAutoHarnessResume(request *schema.AgentRequest) bool {
	params := parseRequestParams(request)
	if mode, ok := params["mode"].(string); ok {
		if strings.TrimSpace(strings.ToLower(mode)) == "auto_harness" {
			if _, ok2 := params["activate_response"].(map[string]any); ok2 {
				return true
			}
		}
	}
	return false
}

// processTeamInterrupt 处理 Team 模式中断请求。
// Python: JiuWenClaw._process_team_interrupt()
func (uc *UapClawSwarm) processTeamInterrupt(
	ctx context.Context,
	request *schema.AgentRequest,
	intent string,
	sessionID string,
) (*schema.AgentResponse, error) {
	switch intent {
	case "resume":
		// Python: resume 直接返回提示信息
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(true),
			schema.WithResponsePayload(map[string]any{
				"event_type": "chat.interrupt_result",
				"intent":     intent,
				"success":    true,
				"message":    "团队暂停后，直接发送下一条消息即可继续。",
			}),
		), nil

	case "pause":
		// Python: interface.py:3279 paused = await team_manager.pause_session_runtime(session_id, reason)
		// interrupt 流直调团队管理器（懒 import 的 Go 等价物是普通 import）；
		// 生命周期适配器（runtime/team_session_lifecycle.py）只服务
		// service.py:1418 的执行取消流（ExecutionCancelCause），不在此路径。
		reason := "interrupt(intent=pause): "
		paused := false
		if tm := team.GetTeamManager(request.ChannelID); tm != nil {
			var pauseErr error
			paused, pauseErr = tm.PauseSessionRuntime(ctx, sessionID, reason, nil)
			if pauseErr != nil {
				logger.Warn(logComponent).Err(pauseErr).Str("session_id", sessionID).
					Msg("team pause failed")
			}
		}
		// Python: await self._session_manager.cancel_session_task(session_id, reason, wait_timeout=5.0)
		if uc.sessionManager != nil {
			timeout := 5.0
			_ = uc.sessionManager.CancelSessionTask(ctx, sessionID, reason, &timeout)
		}
		message := "团队已暂停"
		if !paused {
			message = "当前没有可暂停的团队任务"
		}
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(true),
			schema.WithResponsePayload(map[string]any{
				"event_type": "chat.interrupt_result",
				"intent":     intent,
				"success":    paused,
				"message":    message,
			}),
		), nil

	case "cancel":
		// Python: interface.py:3289 cancelled = await team_manager.cancel_session_runtime(
		//     session_id, reason=..., workflow_disposition=...)
		// Go 的 TeamManager.cancel_session_runtime 尚未移植（⤴️10.6.19-23 挂账），
		// 现以协调器取消顶替、cancelled 恒 false——语义缺口见挂账注记。
		cancelled := false
		_, _ = uc.cancelExecution(sessionID, swsession.CancelExecutionOptions{
			RequestID: &sessionID,
		})
		message := "团队当前执行已结束"
		if !cancelled {
			message = "当前没有可取消的团队任务"
		}
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(true),
			schema.WithResponsePayload(map[string]any{
				"event_type": "chat.interrupt_result",
				"intent":     intent,
				"success":    cancelled,
				"message":    message,
			}),
		), nil

	default:
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(true),
			schema.WithResponsePayload(map[string]any{
				"event_type": "chat.interrupt_result",
				"intent":     intent,
				"success":    false,
				"message":    "团队模式暂不支持中断意图: " + intent,
			}),
		), nil
	}
}

// cancelTeamWorkForSession 终止当前 session 的 Team runtime（若存在）。
// Python: JiuWenClaw._cancel_team_work_for_session()
func (uc *UapClawSwarm) cancelTeamWorkForSession(sessionID string, channelID string, logPrefix string) bool {
	// ⤵️ 10.6.19-23: get_team_manager + terminate_session_runtime
	// T09: CodeAdapter 缺少 configure_team_member_agent，Team 模式下 code 成员 Agent 无法正确配置
	// Python: teamManager := getTeamManager(channelID)
	// Python: return teamManager.TerminateSessionRuntime(ctx, sessionID, logPrefix)
	logger.Info(logComponent).
		Str("session_id", sessionID).
		Str("channel_id", channelID).
		Msg("cancelTeamWorkForSession awaiting TeamManager backfill (10.6.19-23)")
	return false
}

// ensureAdapter 确保 SDK adapter 已初始化，幂等。
func (uc *UapClawSwarm) ensureAdapter(mode string) (adapter.AgentAdapter, error) {
	uc.adapterMu.Lock()
	defer uc.adapterMu.Unlock()
	if uc.adapter != nil {
		return uc.adapter, nil
	}
	a, err := adapter.CreateAdapter("", mode)
	if err != nil {
		return nil, err
	}
	// 若 adapter 有 SetSkillManager 方法，注入 skillManager
	if setter, ok := a.(interface{ SetSkillManager(*skill.SkillManager) }); ok {
		setter.SetSkillManager(uc.skillManager)
	}
	// 若 adapter 有 SetConfigLister 方法，注入 agentConfigService 桥接
	if setter, ok := a.(interface {
		SetConfigLister(adapter.AgentConfigLister)
	}); ok {
		setter.SetConfigLister(&agentConfigListerBridge{svc: uc.agentConfigService})
	}
	// 若 adapter 有 SetSessionMessageServiceProvider 方法，注入 mailbox 服务
	// 提供方（25.6；Python adapter 经 get_current_runtime() 取
	// runtime.session_message_service，Go 无等价任务级访问手段，改构造后
	// 注入 provider——AgentManager runtimeProvider 同款姿势，spec §5）。
	if setter, ok := a.(interface {
		SetSessionMessageServiceProvider(func() any)
	}); ok {
		setter.SetSessionMessageServiceProvider(uc.currentSessionMessageService)
	}
	// 注册 SkillNet 安装完成后的回调（对齐 Python: interface.py:288-289）
	uc.skillManager.SetSkillnetInstallCompleteHook(func(ctx context.Context) error {
		return uc.CreateInstance(WithCreateInstanceConfig(nil))
	})
	uc.adapter = a
	logger.Info(logComponent).
		Str("sdk", adapter.ResolveSDKChoice()).
		Str("mode", mode).
		Msg("UapClawSwarm adapter initialized")
	return a, nil
}

// ensureSkillDevService 确保 SkillDevService 已初始化，幂等。
// SkillDevService 是无状态的，单实例即可服务所有请求。
// 首次调用时构造完整依赖：stateStore/workspaceProvider 基于 workspace 下
// skilldev 目录，模型配置从 config models.default 提取，
// MCP 工具工厂注入 swarmtools.GetMcpTools。
// Python: JiuWenClaw._get_skilldev_service (interface.py:247-279)
func (uc *UapClawSwarm) ensureSkillDevService() (*skilldev.SkillDevService, error) {
	uc.skilldevMu.Lock()
	defer uc.skilldevMu.Unlock()
	if uc.skilldevService != nil {
		return uc.skilldevService, nil
	}
	// 对齐 Python interface.py:261-263: get_workspace_dir() / "skilldev"
	skilldevBase := filepath.Join(workspace.WorkspaceDir(), "skilldev")
	stateStore := skilldev.NewStateStore(skilldevBase)
	workspaceProvider := skilldev.NewWorkspaceProvider(skilldevBase)

	// 对齐 Python interface.py:265-267: config.get("models", {}).get("default", {})
	// （get_config 含 _normalize_config——custom_headers 结构化——2026-10-28 审查接线）
	modelName := ""
	modelClientConfig := map[string]any{}
	if c, cfgErr := config.New("", config.WithNormalize(config.NormalizeConfig)); cfgErr == nil {
		if loaded, loadErr := c.Load(); loadErr == nil {
			if models, ok := loaded["models"].(map[string]any); ok {
				if defaultModel, ok := models["default"].(map[string]any); ok {
					if n, ok := defaultModel["model_name"].(string); ok {
						modelName = n
					}
					if mcc, ok := defaultModel["model_client_config"].(map[string]any); ok {
						modelClientConfig = mcc
					}
				}
			}
		}
	}

	deps := &skilldev.SkillDevDeps{
		ModelName:         modelName,
		ModelClientConfig: modelClientConfig,
		MCPToolsFactory:   swarmtools.GetMcpTools, // 对齐 Python: mcp_tools_factory=get_mcp_tools
		SysOpConfig:       nil,                    // 对齐 Python: sysop_config=None
		StateStore:        stateStore,
		WorkspaceProvider: workspaceProvider,
	}
	svc := skilldev.NewSkillDevService(deps)
	uc.skilldevService = svc
	logger.Info(logComponent).
		Msg("UapClawSwarm SkillDevService initialized with full deps")
	return svc, nil
}

// adapterModeForRequest 从请求参数中提取 adapter mode。
// Python: _adapter_mode_for_request：strip+lower + team.plan→code + code.*→code。
func (uc *UapClawSwarm) adapterModeForRequest(request *schema.AgentRequest) string {
	params := parseRequestParams(request)
	if modeVal, ok := params["mode"]; ok {
		if modeStr, ok := modeVal.(string); ok && modeStr != "" {
			// 三段 canonical 按串语义解析（code environment → code 适配器）
			if managerMode, _, _, ok := schema.ResolveNewCanonicalMode(modeStr); ok {
				return managerMode
			}
			modeText := strings.TrimSpace(strings.ToLower(modeStr))
			// team.plan 映射为 code 模式
			if modeText == "team.plan" {
				return "code"
			}
			parts := strings.SplitN(modeText, ".", 2)
			return parts[0]
		}
	}
	return "agent"
}

// extractSessionID 从请求中提取 sessionID 字符串。
func (uc *UapClawSwarm) extractSessionID(request *schema.AgentRequest) string {
	if request.SessionID != nil {
		return *request.SessionID
	}
	return ""
}

// extractQuery 从请求参数中提取 query 字段。
func (uc *UapClawSwarm) extractQuery(request *schema.AgentRequest) string {
	params := parseRequestParams(request)
	if q, ok := params["query"]; ok {
		if qStr, ok := q.(string); ok {
			return qStr
		}
	}
	return ""
}

// extractResponseContent 从响应中提取 content。
func (uc *UapClawSwarm) extractResponseContent(resp *schema.AgentResponse) string {
	if resp.Payload == nil {
		return ""
	}
	if content, ok := resp.Payload["content"]; ok {
		if cStr, ok := content.(string); ok {
			return cStr
		}
	}
	return ""
}

// extractIntent 从请求参数中提取 intent（默认 "cancel"）。
func (uc *UapClawSwarm) extractIntent(request *schema.AgentRequest) string {
	params := parseRequestParams(request)
	if intent, ok := params["intent"]; ok {
		if intentStr, ok := intent.(string); ok && intentStr != "" {
			return intentStr
		}
	}
	return "cancel"
}

// payloadExtras 构造 history 记录的附加字段。
// 对齐 Python: interface.py:1063/1102 —— 取 payload 中除 event_type/content 外的全部字段。
// 注意保留 team.message 的嵌套 event（前端 extractTeamEventRecord 一级回退依赖它）。
func payloadExtras(payload map[string]any) map[string]any {
	extra := make(map[string]any, len(payload))
	for k, v := range payload {
		if k == "event_type" || k == "content" {
			continue
		}
		extra[k] = v
	}
	return extra
}

// mergeTeamEventExtras 把 team.message 的 event 子字段展平到 extra 顶层。
// 对齐 Python: interface.py:1064-1070 —— event 里的 type/timestamp/content 不展平
// （它们属于事件元信息，且嵌套 event 已整体保留）。
func mergeTeamEventExtras(extra, payload map[string]any) map[string]any {
	if extra == nil || payload == nil {
		return extra
	}
	eventType, _ := payload["event_type"].(string)
	if eventType != "team.message" {
		return extra
	}
	eventData, ok := payload["event"].(map[string]any)
	if !ok {
		return extra
	}
	for k, v := range eventData {
		if k == "type" || k == "timestamp" || k == "content" {
			continue
		}
		extra[k] = v
	}
	return extra
}

// extractChunkContent 从 chunk payload 中提取 history 记录的 content。
// Python: interface.py:1085 —— payload.get("content") or payload.get("error") or ""
func extractChunkContent(payload map[string]any) string {
	if content, ok := payload["content"].(string); ok && content != "" {
		return content
	}
	if errText, ok := payload["error"].(string); ok {
		return errText
	}
	return ""
}

// streamRequestMode 取请求 params.mode（空时 "unknown"）。
func streamRequestMode(request *schema.AgentRequest) string {
	if p := parseRequestParams(request); p != nil {
		if m, ok := p["mode"].(string); ok && m != "" {
			return m
		}
	}
	return "unknown"
}

// recordStreamInputBoundaryHistory 把 chat.input_received 边界记为 user 历史。
// Python: interface.py:4677-4706 _persist_input_boundary
func (uc *UapClawSwarm) recordStreamInputBoundaryHistory(
	sessionID string, request *schema.AgentRequest, payload map[string]any,
) {
	inputRequestID, _ := payload["input_request_id"].(string)
	if inputRequestID == "" {
		inputRequestID = request.RequestID
	}
	content, _ := payload["content"].(string)
	timestamp := float64(time.Now().UnixMilli()) / 1000
	switch raw := payload["timestamp"].(type) {
	case float64:
		if raw > 0 {
			timestamp = raw / 1000
		}
	case int64:
		if raw > 0 {
			timestamp = float64(raw) / 1000
		}
	case int:
		if raw > 0 {
			timestamp = float64(raw) / 1000
		}
	}
	extra := map[string]any{"is_supplemental_input": true}
	for _, key := range []string{"message_origin", "session_message_id", "cross_session", "media_items", "output_order"} {
		if v, ok := payload[key]; ok && v != nil {
			extra[key] = v
		}
	}
	session.AppendHistoryRecord(sessionID, inputRequestID, request.ChannelID,
		"user", content, timestamp, "", extra, nil, streamRequestMode(request))
}

// shouldRecordHistory 判断 event_type 是否需要记录到 history。
// Python: should_record = et.startswith("chat.") or et == "team.message"
func shouldRecordHistory(eventType string) bool {
	if strings.HasPrefix(eventType, "chat.") {
		return true
	}
	// Python: team.message 也记录 history
	return eventType == "team.message"
}

// handleSkillsRequest 处理 skills.* 请求。
func (uc *UapClawSwarm) handleSkillsRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	if uc.skillManager == nil {
		return nil, nil
	}
	// Python: 有 pending 的 skillnet_install 时，阻止其他 skills 操作
	if uc.skillManager.HasPendingSkillnetInstall() {
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(false),
			schema.WithResponsePayload(map[string]any{
				"error": "有 SkillNet 安装正在进行中，请等待完成后再操作",
			}),
		), nil
	}
	handler, ok := skill.SkillRoutes[request.ReqMethod]
	if !ok {
		return nil, nil
	}
	var params map[string]any
	if err := json.Unmarshal(request.Params, &params); err != nil {
		params = make(map[string]any)
	}
	// 对齐 Python interface.py:2553-2562：会话绑定参数由门面注入（体验候选需
	// _session_id + _channel_id；导入本地/技能详情需 _session_id）。
	switch request.ReqMethod {
	case schema.ReqMethodSkillsImportLocal, schema.ReqMethodSkillsGet, schema.ReqMethodSkillsExperienceRequest:
		params["_session_id"] = strings.TrimSpace(uc.extractSessionID(request))
		if request.ReqMethod == schema.ReqMethodSkillsExperienceRequest {
			params["_channel_id"] = strings.TrimSpace(request.ChannelID)
		}
	}
	result, err := handler(uc.skillManager, ctx, params)
	if err != nil {
		return nil, err
	}
	// 若方法需要重建 Agent 实例
	// Python: skillnet_install 且 pending 时不重建，等安装完成回调触发
	if skill.NeedsRebuild(request.ReqMethod) {
		if request.ReqMethod == schema.ReqMethodSkillsSkillnetInstall {
			if pending, _ := result["pending"].(bool); pending {
				// SkillNet 安装尚在进行中，等完成回调触发重建
			} else {
				_ = uc.CreateInstance()
			}
		} else {
			_ = uc.CreateInstance()
		}
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithResponsePayload(result),
	), nil
}

// handleSkillDevRequest 处理 skilldev.* 请求（非流式）。
// 消费 chunk channel，收集所有 payload 后打包为 AgentResponse。
func (uc *UapClawSwarm) handleSkillDevRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	if !skill.IsSkillDevMethod(request.ReqMethod) {
		return nil, nil
	}
	svc, err := uc.ensureSkillDevService()
	if err != nil {
		return nil, err
	}
	chunkCh, err := svc.Handle(ctx, request)
	if err != nil {
		return nil, err
	}
	// 收集所有 chunk 的 payload
	var events []map[string]any
	for chunk := range chunkCh {
		events = append(events, chunk.Payload)
	}
	payload := map[string]any{
		"ok":     true,
		"events": events,
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithResponsePayload(payload),
	), nil
}

// handlePluginsRequest 处理 plugins.* 请求。
func (uc *UapClawSwarm) handlePluginsRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	if uc.skillManager == nil {
		return nil, nil
	}
	handler, ok := skill.PluginRoutes[request.ReqMethod]
	if !ok {
		return nil, nil
	}
	var params map[string]any
	if err := json.Unmarshal(request.Params, &params); err != nil {
		params = make(map[string]any)
	}
	result, err := handler(uc.skillManager, ctx, params)
	if err != nil {
		return nil, err
	}
	if skill.NeedsRebuild(request.ReqMethod) {
		_ = uc.CreateInstance()
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithResponsePayload(result),
	), nil
}

// handleSkillDevStreamRequest 处理 skilldev.* 流式请求。
// Handle 现在直接返回 chunk channel，此处只需追加终止哨兵。
func (uc *UapClawSwarm) handleSkillDevStreamRequest(ctx context.Context, request *schema.AgentRequest) (<-chan *schema.AgentResponseChunk, error) {
	svc, err := uc.ensureSkillDevService()
	if err != nil {
		ch := make(chan *schema.AgentResponseChunk, 1)
		ch <- schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{"event_type": "skilldev.error", "error": err.Error()},
		)
		ch <- schema.NewTerminalChunk(request.RequestID, request.ChannelID)
		close(ch)
		return ch, nil
	}
	// Handle 现在直接返回 chunk channel
	chunkCh, err := svc.Handle(ctx, request)
	if err != nil {
		ch := make(chan *schema.AgentResponseChunk, 1)
		ch <- schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{"event_type": "skilldev.error", "error": err.Error()},
		)
		ch <- schema.NewTerminalChunk(request.RequestID, request.ChannelID)
		close(ch)
		return ch, nil
	}
	// 包装：追加终止哨兵
	resultCh := make(chan *schema.AgentResponseChunk, 64)
	go func() {
		defer close(resultCh)
		for chunk := range chunkCh {
			resultCh <- chunk
		}
		resultCh <- schema.NewTerminalChunk(request.RequestID, request.ChannelID)
	}()
	return resultCh, nil
}

// truncateStr 截断字符串到指定长度，超过时追加 "..."。
func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// PlanStateAccessor 返回 plan 状态读写入口。
func (uc *UapClawSwarm) PlanStateAccessor() schema.PlanStateAccessor {
	// 加锁读：本方法在 chat 流 goroutine 里被调用，而 Cleanup 会并发
	// 把 uc.adapter 置 nil（-race 实测：Cleanup vs checkPlanExit）。
	a := uc.adapterSnapshot()
	if a == nil {
		return nil
	}
	// AgentAdapter 已是主接口方法，直接调用（规则 10）。
	// 之前靠匿名断言，CodeAdapter 因具名组合缺该方法而静默返回 nil，
	// 导致 code 模式的 plan 状态读写整体失效。
	return a.PlanStateAccessor()
}

// PlanModeSnapshot 只读当前会话 plan 模式（不做任何状态写入）。
// Python: DeepAgentState.plan_mode（session.plan_status 用）
func (uc *UapClawSwarm) PlanModeSnapshot(ctx context.Context, sessionID string) (string, bool) {
	acc := uc.PlanStateAccessor()
	if acc == nil || sessionID == "" {
		return "", false
	}
	st, err := acc.LoadPlanState(ctx, sessionID)
	if err != nil {
		return "", false
	}
	return st.Mode, true
}

// hasActiveExecutions 是否有任何非终态执行。
// 取代 SessionManager.HasActiveTasks()（10.3.28d）。
func hasActiveExecutions(c *swsession.RuntimeSessionCoordinator) bool {
	for _, snap := range c.SnapshotSessions() {
		for _, exec := range snap.Executions {
			if !exec.State.Terminal() {
				return true
			}
		}
	}
	return false
}

// HasSessionRuntime 门面是否还持有该会话运行时。
// Python: interface.py has_session_runtime（:6188）
//
// 两侧都查：门面会话队列 + adapter 侧会话运行时。任一为真即认为仍占用，
// 这样 cleanup_session_runtime 不会漏掉"队列还排着活"的会话。
func (uc *UapClawSwarm) HasSessionRuntime(sessionID string) bool {
	if uc.sessionManager != nil && uc.sessionManager.HasSessionRuntime(&sessionID) {
		return true
	}
	adapterValue := uc.adapterSnapshot()
	if adapterValue == nil {
		return false
	}
	return adapterValue.HasSessionRuntime(sessionID)
}

// CleanupSessionRuntime 释放该会话在门面与 adapter 侧的内存运行时，保留持久历史。
// Python: interface.py cleanup_session_runtime（:6176）
//
// 两半顺序与上游一致：先关门面队列，再清 adapter 侧缓存。
func (uc *UapClawSwarm) CleanupSessionRuntime(ctx context.Context, sessionID string) error {
	if uc.sessionManager != nil {
		if _, err := uc.sessionManager.CloseSession(ctx, sessionID, nil); err != nil {
			return err
		}
	}
	adapterValue := uc.adapterSnapshot()
	if adapterValue == nil {
		return nil
	}
	if !adapterValue.CleanupSessionAdapter(sessionID) {
		logger.Debug(logComponent).Str("session_id", sessionID).
			Msg("adapter side cleanup_session_adapter found nothing to clean")
	}
	return nil
}

// adapterSnapshot 并发安全地取当前 adapter（未初始化返回 nil）。
func (uc *UapClawSwarm) adapterSnapshot() adapter.AgentAdapter {
	uc.adapterMu.Lock()
	defer uc.adapterMu.Unlock()
	return uc.adapter
}

// processGoalCommand 处理非流式 command.goal 请求。
// Python: interface.py:3408-3505 _process_message 的 COMMAND_GOAL 分支
//
// 非流式承担全部五个 action；set/resume 的真正执行仍走流式路径。
func (uc *UapClawSwarm) processGoalCommand(
	ctx context.Context, request *schema.AgentRequest,
) (*schema.AgentResponse, error) {
	params := parseRequestParams(request)
	action := goalActionOf(request)
	sessionID := session.GetSessionID(request.SessionID)
	logger.Info(logComponent).
		Str("event_type", "goal_command").
		Str("request_id", request.RequestID).
		Str("action", action).
		Str("session_id", sessionID).
		Msg("command.goal received")

	a, err := uc.goalAdapter(request)
	if err != nil {
		return nil, err
	}
	control, err := a.DispatchGoalControl(ctx, sessionID, action,
		paramString(params, "objective"), boolField(params, "overwrite_confirmed"),
		intField(params, "token_budget"), intField(params, "max_attempts"))
	if err != nil {
		// Python: except Exception → ok=False, {"error": f"Goal command error: {exc}"}
		logger.Error(logComponent).Err(err).
			Str("event_type", "GOAL_COMMAND_FAILED").
			Str("request_id", request.RequestID).
			Msg("command.goal failed")
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(false),
			schema.WithPayload(map[string]any{
				"error": "Goal command error: " + err.Error(),
			})), nil
	}
	if control == nil {
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(false),
			schema.WithPayload(map[string]any{"error": "Goal command not handled"})), nil
	}
	return goalControlResponse(request, action, control), nil
}

// processGoalCommandStream 流式 command.goal 的 get/pause/clear 单帧短路。
// Python: interface.py:4175-4235 —— action 不在 {set,resume} 时只发一帧即 return，
// 不进入 attach_output；set/resume 由适配器流式主链路接管（attach→control 两段映射）。
func (uc *UapClawSwarm) processGoalCommandStream(
	ctx context.Context, request *schema.AgentRequest,
) ([]*schema.AgentResponseChunk, error) {
	params := parseRequestParams(request)
	action := goalActionOf(request)
	sessionID := session.GetSessionID(request.SessionID)
	a, err := uc.goalAdapter(request)
	if err != nil {
		return nil, err
	}
	control, err := a.DispatchGoalControl(ctx, sessionID, action,
		paramString(params, "objective"), boolField(params, "overwrite_confirmed"),
		intField(params, "token_budget"), intField(params, "max_attempts"))
	if err != nil {
		logger.Error(logComponent).Err(err).
			Str("event_type", "GOAL_COMMAND_STREAM_FAILED").
			Str("request_id", request.RequestID).
			Msg("streaming command.goal failed")
		return []*schema.AgentResponseChunk{schema.NewAgentResponseChunk(
			request.RequestID, request.ChannelID, map[string]any{
				"event_type": "chat.error",
				"error":      "Goal command error: " + err.Error(),
			}, schema.WithChunkIsComplete(true))}, nil
	}
	if control == nil {
		return []*schema.AgentResponseChunk{schema.NewAgentResponseChunk(
			request.RequestID, request.ChannelID, map[string]any{
				"event_type": "chat.error",
				"error":      "Goal command not handled",
			}, schema.WithChunkIsComplete(true))}, nil
	}
	if resultType, _ := control["result_type"].(string); resultType == "goal_error" {
		return []*schema.AgentResponseChunk{schema.NewAgentResponseChunk(
			request.RequestID, request.ChannelID, map[string]any{
				"event_type": "chat.error",
				"code":       control["error_code"],
				"error":      control["error"],
				"goal":       control["goal"],
			}, schema.WithChunkIsComplete(true))}, nil
	}
	return []*schema.AgentResponseChunk{schema.NewAgentResponseChunk(
		request.RequestID, request.ChannelID, map[string]any{
			"event_type":   "goal.snapshot",
			"action":       control["action"],
			"goal":         control["goal"],
			"cleared_goal": control["cleared_goal"],
			"message":      control["output"],
		}, schema.WithChunkIsComplete(true))}, nil
}

// goalAdapter 按请求 mode 取适配器（goal 命令必须真实 adapter）。
func (uc *UapClawSwarm) goalAdapter(request *schema.AgentRequest) (adapter.AgentAdapter, error) {
	return uc.ensureAdapter(uc.adapterModeForRequest(request))
}

// goalControlResponse 把控制结果组装成 RPC payload。
// Python: interface.py:3460-3485 —— message 与 error 双写，兼容 Gateway 顶层
// error 转发与旧客户端；record 是 goal 的副本，保留给既有 TUI 命令面。
func goalControlResponse(
	request *schema.AgentRequest, action string, control map[string]any,
) *schema.AgentResponse {
	resultType, _ := control["result_type"].(string)
	ok := resultType != "goal_error" && resultType != "goal_confirm_required"
	human, _ := control["output"].(string)
	if human == "" {
		human, _ = control["error"].(string)
	}
	payload := map[string]any{
		"action":              control["action"],
		"message":             human,
		"goal":                control["goal"],
		"record":              control["goal"],
		"cleared_goal":        control["cleared_goal"],
		"existing_goal":       control["existing_goal"],
		"requested_objective": control["requested_objective"],
		"code":                control["error_code"],
	}
	if !ok && human != "" {
		payload["error"] = human
	}
	if action == "" {
		action = "get"
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(ok),
		schema.WithPayload(payload))
}

// goalActionOf 取 command.goal 的 action（缺省 get）。
// Python: str(params.get("action") or "get").strip().lower()
func goalActionOf(request *schema.AgentRequest) string {
	action := strings.ToLower(strings.TrimSpace(paramString(parseRequestParams(request), "action")))
	if action == "" {
		action = "get"
	}
	return action
}

// boolField 取布尔参数（非 bool 返回 false）。
func boolField(params map[string]any, key string) bool {
	value, _ := params[key].(bool)
	return value
}

// intField 取整型参数（JSON 解出 float64；非数值返回 0）。
func intField(params map[string]any, key string) int {
	switch value := params[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

// paramString 取字符串参数（非字符串返回空串）。
func paramString(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}

// ──────────────────────────── 账本转接（P4） ────────────────────────────

// cancelExecution 取消会话执行；账本经 Runtime（未注入时退回自身字段）。
// Python: service.py 内 self._session_coordinator.cancel_execution
func (uc *UapClawSwarm) cancelExecution(
	sessionID string, options swsession.CancelExecutionOptions,
) (swsession.CancelExecutionResult, error) {
	coordinator := uc.executionCoordinator()
	if coordinator == nil {
		return swsession.CancelExecutionResult{}, swsession.ErrCoordinatorUnavailable
	}
	return coordinator.CancelExecution(sessionID, options)
}

// hasActiveExecutions 是否存在未终态执行。
// Python: service.py:845/:1216 snapshot 里的 executions 判定
func (uc *UapClawSwarm) hasActiveExecutions() bool {
	if runtime := uc.currentAgentRuntime(); runtime != nil {
		return runtime.ActiveExecutions()
	}
	coordinator := uc.executionCoordinator()
	if coordinator == nil {
		return false
	}
	// 与 hasActiveExecutions 同一判定：任一执行未终态即为真
	for _, snapshot := range coordinator.SnapshotSessions() {
		for _, execution := range snapshot.Executions {
			if !execution.State.Terminal() {
				return true
			}
		}
	}
	return false
}

// closeCoordinator 关闭执行账本。
// Python: Runtime close 内的协调器关闭
func (uc *UapClawSwarm) closeCoordinator() error {
	coordinator := uc.executionCoordinator()
	if coordinator == nil {
		return nil
	}
	return coordinator.Close(nil, nil)
}

// SetHeartbeatService 注入进程级心跳服务（转发 adapter；duck-typing 容忍缺席）。
// Python: interface.py:1590-1600 adapter set_heartbeat_service 转发段。
func (uc *UapClawSwarm) SetHeartbeatService(service buildctx.HeartbeatJobService) {
	if uc.adapter == nil {
		return
	}
	if setter, ok := uc.adapter.(interface {
		SetHeartbeatService(buildctx.HeartbeatJobService)
	}); ok {
		setter.SetHeartbeatService(service)
	}
}

// runViaSessionInputCoordinator 补充输入分流：三守卫+parent 绑定+idle 分流，
// 不进每会话 FIFO 串行（Python service.py:2304-2359）。
// operation 借宿主渠道直调 runMessageStreamDirect（Python
// _stream_session_input_started 的 Go 对应物见 runViaExecutionCoordinator
// 上层组合）；idle_operation 先发 runtime.accepted(input_delivery=chat) 再退
// 普通新轮（Python idle_input 一比一，含 steer+图拒收）。
func (uc *UapClawSwarm) runViaSessionInputCoordinator(ctx context.Context,
	request *schema.AgentRequest, sessionID string, runtime agentRuntimeHandle,
) (<-chan *schema.AgentResponseChunk, error) {
	// 补充输入准入校验（service.go validateSessionInputRequest 已在入口链做过；
	// 这里做会话登记幂等）
	if _, err := runtime.Coordinator().RegisterSession(sessionID, request.ChannelID,
		swsession.SessionPersistencePolicyPersistent); err != nil {
		return nil, err
	}
	out := make(chan *schema.AgentResponseChunk, 64)
	go func() {
		defer close(out)
		operation := func(opCtx context.Context, channelID string) (<-chan *schema.AgentResponseChunk, error) {
			// Python: _stream_session_input_started（service.py:2765-2790）：
			// ① 借宿主查活跃 agent（nowait）→ 无则 REJECTED
			// ② agent 无投递能力 → REJECTED
			// ③ deliver(request) 逐 chunk 转 AgentResponseChunk
			mode := uc.adapterModeForRequest(request)
			a, err := uc.ensureAdapter(mode)
			if err != nil {
				return nil, &swsession.SessionInputRejectedError{
					Message: "session has no active agent: " + sessionID,
				}
			}
			deep, ok := a.(*adapter.DeepAdapter)
			if !ok {
				return nil, &swsession.SessionInputRejectedError{
					Message: "active agent does not support supplemental input",
				}
			}
			sid := session.NormalizeSessionID(uc.extractSessionID(request))
			if deep.CachedSessionAdapter(sid) == nil {
				return nil, &swsession.SessionInputRejectedError{
					Message: "session has no active agent: " + sid,
				}
			}
			// A4 装配（25.6 收尾批）：execution 账本查询 →
			// EnqueueBoundSessionInput ①复核；suspended 判定已回归
			// loop session 中断态（_stream_completion_state 对齐），无需探针
			coord := runtime.Coordinator()
			adapter.SetSessionInputExecutionLookup(coord.LookupExecution)
			// steer 图片解析闭包（25.6 遗留回填；attachments 属 runtime 层）
			deep.SetSteerImageResolver(swruntimeattachments.ResolveSteerImageReferences)
			// inputs 由门面构建（Python 在 adapter 内 _build_inputs；层级映射差异，
			// 见 adapter/deep_adapter_session_input.go 头注）
			inputs, _, _ := uc.BuildInputs(request)
			return deep.DeliverSessionInput(opCtx, request, inputs)
		}
		idleOperation := func(opCtx context.Context) (<-chan *schema.AgentResponseChunk, error) {
			// Python idle_input 闭包（service.py:2309-2348）：
			// ① steer+media_items → TARGET_CHANGED（图必须附着活跃轮）
			params := requestParamsOfInterface(request)
			if mode := swsession.ResolveSessionInputMode(params); mode != nil &&
				*mode == swsession.SessionInputModeSteer {
				if items, _ := params["media_items"].([]any); len(items) > 0 {
					return nil, &swsession.SessionInputTargetError{
						Message: "image supplemental input requires an active execution; supplemental input was not sent",
					}
				}
			}
			// ② 先发 accepted 帧（input_delivery=chat）再退普通新轮
			ch := make(chan *schema.AgentResponseChunk, 8)
			go func() {
				defer close(ch)
				ch <- schema.NewAgentResponseChunk(request.RequestID, request.ChannelID, map[string]any{
					"event_type":     "runtime.accepted",
					"request_id":     request.RequestID,
					"session_id":     sessionID,
					"input_delivery": "chat",
				}, schema.WithChunkIsComplete(false))
				stream, err := uc.runMessageStreamDirect(opCtx, request)
				if err != nil {
					ch <- schema.NewAgentResponseChunk(request.RequestID, request.ChannelID, map[string]any{
						"event_type": "chat.error", "error": err.Error(),
					}, schema.WithChunkIsComplete(true))
					return
				}
				for chunk := range stream {
					ch <- chunk
				}
			}()
			return ch, nil
		}
		var expected *string
		if params := requestParamsOfInterface(request); params != nil {
			if eid, ok := params["expected_execution_id"].(string); ok && eid != "" {
				expected = &eid
			}
		}
		// interaction_ids 从 chunk 提取（Python interaction_ids(RuntimeEvent)：
		// ask_user/client_tool_request→request_id、activate_interaction→
		// interaction_id；提取键落在 schema.InteractionIDsFromChunk——server/runtime
		// 与 swarm/runtime 互斥的依赖约束下，chunk 形态桥只能落 schema 包）。
		// 缺此接线时执行从不登记 WAITING_CONTROL，流结束即 SUCCEEDED，
		// 交互应答因无活跃执行而失败（duplex 问答闭环 RUNTIME_FAILED 根因）。
		interactionIDs := func(chunk *schema.AgentResponseChunk) map[string]struct{} {
			return schema.InteractionIDsFromChunk(chunk)
		}
		opts := swsession.StreamSessionInputOptions{
			SessionID:           sessionID,
			RequestID:           request.RequestID,
			Operation:           operation,
			IdleOperation:       idleOperation,
			InteractionIDs:      interactionIDs,
			ExpectedExecutionID: expected,
		}
		runErr := runtime.StreamSessionInput(ctx, opts, emitTo(out))
		if runErr != nil {
			logger.Warn(logComponent).Str("session_id", sessionID).
				Str("request_id", request.RequestID).Err(runErr).
				Msg("runViaSessionInputCoordinator: coordinator run failed")
		}
	}()
	return out, nil
}

// requestParamsOfInterface 门面侧 params 解析（nil 安全）。
func requestParamsOfInterface(request *schema.AgentRequest) map[string]any {
	if request == nil || len(request.Params) == 0 {
		return nil
	}
	params := map[string]any{}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return nil
	}
	return params
}

// runViaExecutionCoordinator 会话执行型流经 coordinator 注册 execution 后执行。
// Python: service.py:2261-2418——work_kind 非 None 时 team→run_team_stream /
// 单 agent→run_stream；operation 内保留 sessionManager 会话队列串行语义，
// coordinator 只做执行登记/快照可见/取消链/作用域（包裹，不改生产路径）。
// chunk→any 桥：adapter 产出的 *AgentResponseChunk 经 any 通道进 runStream，
// emit 回调转回本函数返回的 out 通道给调用方。
// InteractionIDs 从 chunk 提取交互标识（schema.InteractionIDsFromChunk）：
// ask_user 挂起 MarkAwaitingControl（对齐 Python interaction_ids(RuntimeEvent)；
// 交互挂起桥接批回填，原偏差「传 nil」已销）。
func (uc *UapClawSwarm) runViaExecutionCoordinator(ctx context.Context,
	request *schema.AgentRequest, sessionID string, kind swsession.SessionWorkKind,
	runtime agentRuntimeHandle,
) (<-chan *schema.AgentResponseChunk, error) {
	// RegisterSession 幂等（coordinator.go:241 exists 复用）
	if _, err := runtime.Coordinator().RegisterSession(sessionID, request.ChannelID,
		swsession.SessionPersistencePolicyPersistent); err != nil {
		return nil, err
	}

	isTeam := kind == swsession.SessionWorkKindTeamRequest ||
		kind == swsession.SessionWorkKindTeamControl ||
		kind == swsession.SessionWorkKindTeamBackground
	var details *swsession.TeamExecutionDetails
	if isTeam {
		details = runtime.TeamDetailsOf(request, kind)
	}

	out := make(chan *schema.AgentResponseChunk, 64)
	go func() {
		defer close(out)
		// operation 精简后形态：SubmitTaskStream 排队即返回流（fn 由会话
		// processor 执行时直写流）——无桥 goroutine、无类型转换层。
		operation := func(opCtx context.Context) (<-chan *schema.AgentResponseChunk, error) {
			if uc.sessionManager == nil {
				return uc.runMessageStreamDirect(opCtx, request)
			}
			return uc.sessionManager.SubmitTaskStream(opCtx, sessionID,
				func(taskCtx context.Context) (<-chan *schema.AgentResponseChunk, error) {
					return uc.runMessageStreamDirect(taskCtx, request)
				}), nil
		}
		var runErr error
		if isTeam {
			runErr = runtime.RunTeamStream(ctx, sessionID, request.RequestID, kind,
				func(opCtx context.Context, teamCtx swsession.TeamExecutionContext) (<-chan *schema.AgentResponseChunk, error) {
					// 团队代次同步给 TeamManager（pause/stop 的 generation-aware 守卫
					// 依赖它；否则 SetSessionGeneration 缺失导致 PauseSessionRuntime
					// 代次不匹配直接返回 false，暂停收尾链失效）
					if mgr := team.GetTeamManager(request.ChannelID); mgr != nil {
						mgr.SetSessionGeneration(sessionID, teamCtx.Session.Generation)
					}
					return operation(opCtx)
				},
				swsession.StreamOptions{Details: details, ChannelID: request.ChannelID},
				emitTo(out))
		} else {
			runErr = runtime.RunStream(ctx, sessionID, request.RequestID, kind,
				operation,
				swsession.StreamOptions{ChannelID: request.ChannelID},
				emitTo(out))
		}
		if runErr != nil {
			logger.Warn(logComponent).Str("session_id", sessionID).
				Str("request_id", request.RequestID).Err(runErr).
				Msg("runViaExecutionCoordinator: coordinator run failed")
		}
	}()
	return out, nil
}

// emitTo emit 转发（out 通道直写——窄化后无类型断言）。
func emitTo(out chan<- *schema.AgentResponseChunk) func(*schema.AgentResponseChunk) bool {
	return func(chunk *schema.AgentResponseChunk) bool {
		out <- chunk
		return true
	}
}
