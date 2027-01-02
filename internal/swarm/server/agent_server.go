package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/modalityprobe"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/recommendation"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	cronbridge "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools/cron"
	teamharness "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/team"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	trajstore "github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/observability/turn"
	swruntime "github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	personalcontext "github.com/uapclaw/uapclaw-go/internal/swarm/server/personal_context"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session/archive"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// streamTaskEntry 流式任务登记项。
// 持有 requestID 仅用于日志与身份判定；context.CancelFunc 是函数值、不可比较，
// 因此「槽里还是不是我」必须靠本结构体的指针相等来判断。
type streamTaskEntry struct {
	// requestID 该流式请求的标识
	requestID string
	// cancel 该请求 streamCtx 的取消函数
	cancel context.CancelFunc
}

// AgentServer Agent 核心服务，对齐 Python AgentWebSocketServer，通过 AgentTransport 接口通信。
// Start() 非阻塞（内部起 goroutine 运行主循环），对齐 Python server.start() 风格。
// 流式任务通过 sessionStreamTasks 追踪，支持按会话取消。
// 支持 ChannelTransport（进程内）和将来的 WebSocketTransport（跨进程）。
// Python: jiuwenswarm/server/agent_server.py (AgentWebSocketServer)
type AgentServer struct {
	// symphonyService Symphony 应用装配服务（16.6a 批二偏差新-d；
	// 装配入口 SetSymphonyService——16.11a 已接线）
	symphonyService *swruntimesymphony.SwarmSymphonyService
	// config 配置实例
	config *config.Config
	// transport 传输通道（AgentTransport 接口，支持 ChannelTransport 和将来的 WebSocketTransport）
	transport transport.AgentTransport
	// agentManager Agent 实例管理器
	agentManager *runtime.AgentManager
	// agentRuntime 运行时编排（Align: Python runtime/service.py AgentRuntime）
	agentRuntime *swruntime.AgentRuntime
	// planController 计划模式控制器（进程内唯一，对齐 Python _SERVER_PLAN_CONTROLLER）
	planController *swruntime.PlanModeController
	// provisioner 会话供给事务编排器（10.3.28b/c）
	// Python: AgentRuntime._session_provisioner
	provisioner *swruntime.RuntimeSessionProvisioner
	// sessionMessageService 跨会话消息邮箱编排（25.6）
	// Python: self._session_message_service（_install_session_message_service 装配）
	sessionMessageService *SessionMessageService
	// sessionMessageMetadataProvider 邮箱元数据注入缝
	sessionMessageMetadataProvider SessionMessageMetadataProvider
	// sessionMessageModeClassifier 邮箱 mode 判定注入缝
	sessionMessageModeClassifier SessionMessageModeClassifier
	// agentConfigService Agent 配置 CRUD 服务
	// Python: self._agent_config_service = AgentConfigService(workspace_dir)
	agentConfigService *runtime.AgentConfigService
	// archiveService 会话归档/删除生命周期服务（Python agent_ws_server.py:1724
	// SessionArchiveService(self._execution_runtime())；handle_lifecycle.go 消费）
	archiveService *archive.Service
	// sessionStreamTasks 流式任务登记表（sessionID → 当前流任务 entry）
	// 存 entry 指针而非裸 cancel：收尾需要按身份判定「槽里还是不是我」
	sessionStreamTasks map[string]*streamTaskEntry
	// sessionStreamTasksMu 保护 sessionStreamTasks 的读写锁
	sessionStreamTasksMu sync.RWMutex
	// turnTrackers 轨迹轮次 tracker 表（sessionID → tracker，22.3 agent_turn.go）
	// Python 每个 session 作用域适配器持有一个 SessionTurnTracker；Go 以
	// server 生命周期内 per-session map 等价。
	turnTrackers map[string]*turn.SessionTurnTracker
	// turnTrackersMu 保护 turnTrackers 的读写锁
	turnTrackersMu sync.RWMutex
	// imageModalityWarmupFn 图像模态预热入口（测试注入点；默认走统一防抖槽）
	// Python: self.schedule_image_modality_warmup（agent_ws_server.py:1857）
	imageModalityWarmupFn func(reason string, resetCache bool)
	// imageModalityRefreshMu 保护统一预热任务槽
	// Python: _image_modality_refresh_task 单任务槽（agent_ws_server.py:1862-1865）
	imageModalityRefreshMu sync.Mutex
	// imageModalityRefreshCancel 当前在途预热任务的取消函数；nil=无在途任务
	imageModalityRefreshCancel context.CancelFunc
	// imageModalityRefreshCtx 当前在途预热任务的上下文（随槽位更替）
	imageModalityRefreshCtx context.Context
	// imageModalityRefreshRound 预热轮次序号（防旧 goroutine 清掉新一轮槽位登记）
	imageModalityRefreshRound uint64
	// running 是否正在运行
	running bool
	// runningMu 保护 running 的读写锁
	runningMu sync.RWMutex
	// cancel 停止 AgentServer 的取消函数
	cancel context.CancelFunc
	// stopCh run() 退出时关闭的信号通道
	stopCh chan struct{}
	// agentFactoryOverride Agent 创建工厂覆盖（测试注入 mock，避免 createAgent 触发真实 LLM 初始化）
	agentFactoryOverride runtime.AgentFactory
	// streamKeepaliveInterval 流式心跳间隔（默认 keepaliveInterval，测试可缩短）
	streamKeepaliveInterval time.Duration
	// proactiveEngine 主动推荐引擎；未注入时 proactive.tick 返回「not initialized」
	// Python: services.proactive_engine
	proactiveEngine *recommendation.ProactiveEngine
	// personalContext 主动上下文宿主 API（24.3）
	// Python: self._personal_context_host（agent_ws_server.py:1381-1385）
	personalContext *personalcontext.PersonalContextHostAPI
	// projectStopWG 项目移除后台停会话任务等待组（27.6；Stop 时等待清理）。
	// Python: project_adapter.py _PROJECT_STOP_TASKS 集合生命周期挂服务退出。
	projectStopWG sync.WaitGroup
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponent 日志组件
	logComponent = logger.ComponentAgentServer
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// agentServerInstance AgentServer 单例实例
	agentServerInstance *AgentServer
	// agentServerOnce 保证单例只设置一次
	agentServerOnce sync.Once
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewAgentServer 创建 AgentServer 实例。
// Python: AgentWebSocketServer.__init__() 风格——AgentManager 在构造时创建。
func NewAgentServer(cfg *config.Config, transport transport.AgentTransport) *AgentServer {
	// Python: AgentConfigService(workspace_dir)
	// Python 默认 Path.cwd()，Go 使用 workspace.WorkspaceDir()
	agentConfigService := runtime.NewAgentConfigService(workspace.WorkspaceDir())
	// manager 由 AgentServer 创建后注入 Runtime。
	//
	// spec D-1 原计划"Runtime 内部自建"，但 AgentManager 属于 server 包，
	// 上游 Runtime 无法 import 它（会成循环），故自建只能在 server 侧完成；
	// Runtime 仍是唯一持有与对外提供方（AgentManager() 访问器），
	// 门面与用法一律经 Runtime 取，不再各自持有。
	agentManager := runtime.NewAgentManager()
	server := &AgentServer{
		config:                  cfg,
		transport:               transport,
		agentManager:            agentManager,
		agentConfigService:      agentConfigService,
		sessionStreamTasks:      make(map[string]*streamTaskEntry),
		turnTrackers:            make(map[string]*turn.SessionTurnTracker),
		stopCh:                  make(chan struct{}),
		streamKeepaliveInterval: keepaliveInterval,
	}
	// 控制事件走 push 通道（对齐 Python _send_runtime_event 的 plan_mode_exited 分支）
	server.planController = swruntime.NewPlanModeController()
	// mcp 连接器 live 联动钩子（Python services.agent_manager 转发语义，R-6 回填）
	wireMcpAgentHooks(agentManager)
	// 账本由 Runtime 构造期自建（Python: `session_coordinator or RuntimeSessionCoordinator()`），
	// server 不再自己 new 一份——那是 P4 之前"两本账"的根源。
	server.agentRuntime = swruntime.NewAgentRuntime(swruntime.AgentRuntimeDeps{
		Manager:        agentManager,
		PlanController: server.planController,
		// 无状态 RPC 兜底 agent（对齐 Python _get_stateless_agent 的 JiuWenSwarm() 构造）
		NewStatelessAgent: func() swruntime.ChatAgentPort { return runtime.NewUapClaw() },
		ResetPlanSession: func(sessionID string) {
			server.planController.ResetSession(sessionID)
		},
		OnControlEvent: func(ev *swruntime.RuntimeEvent) {
			// 控制事件推送失败只影响前端状态刷新，记日志不阻断运行时
			if pushErr := server.SendPush(context.Background(), map[string]any{
				"channel_id": ev.ChannelID,
				"session_id": ev.SessionID,
				"payload":    ev.Payload,
			}); pushErr != nil {
				logger.Warn(logComponent).
					Str("session_id", ev.SessionID).
					Err(pushErr).
					Msg("send control event push failed")
			}
		},
	})
	// 主动上下文宿主装配（Python agent_ws_server.py:1381-1385：
	// PersonalContextHostAPI(home=get_user_workspace_dir() / ".personal_context")）
	server.personalContext = personalcontext.NewPersonalContextHostAPI(
		filepath.Join(workspace.WorkspaceDir(), ".personal_context"), cfg)
	// AgentManager 创建门面时把共享账本注入门面（P4：门面不自建账本）。
	// 返回窄接口（agentRuntimePort）：*AgentRuntime 的两个方法满足它，
	// 而 AgentManager 侧就不用 import swarm/runtime 的具体类型（P-7 前置）。
	agentManager.SetRuntimeProvider(func() runtime.AgentRuntimeHandle { return server.agentRuntime })
	server.provisioner = newSessionProvisioner(server.planController, server.agentManager, server.agentRuntime)
	// provisioner 回注 Runtime：Runtime 的 6 个会话开通委托（prepare_* / commit / abort /
	// delete）都要经它。Python service.py:403-409 由 __init__ 自造；Go 侧依赖方向相反
	// （provisioner 的依赖在 server 层），故改为构造后注入。
	server.agentRuntime.SetSessionProvisioner(server.provisioner)
	// 会话生命周期服务装配（Python agent_ws_server.py:1724-1725
	// SessionArchiveService(self._execution_runtime()) + preparation.register；
	// StartRecovery 在 Start 中启动，Close 在 Stop 中调用）。
	server.archiveService = server.AssembleArchiveService()
	// 进程级心跳服务注入（Python agent_ws_server.py:1334 set_heartbeat_service）。
	// 服务体（HeartbeatRailRuntime）⤴️15.20——装配点保留、暂传 nil（buildctx
	// Get 返回 nil，member_rails 心跳门控走既有跳过路径）。
	server.agentManager.SetHeartbeatService(nil)
	// 无 waiter 终态帧 push fallback 装配（Python team_manager.py:879-910
	// _push_event_without_waiter → AgentWebSocketServer.send_push；Go 经
	// SetPushFallback 回调注入防 team→server 反向依赖）。web/tui 双渠道
	// manager 各装配（GetTeamManager 渠道粒度既定差异）。
	for _, channel := range []string{"web", "tui"} {
		channelID := channel
		teamharness.GetTeamManager(channelID).SetPushFallback(
			func(pushChannelID, pushSessionID string, payload map[string]any) {
				if pushErr := server.SendPush(context.Background(), map[string]any{
					"channel_id": pushChannelID,
					"session_id": pushSessionID,
					"payload":    payload,
				}); pushErr != nil {
					logger.Warn(logComponent).
						Str("channel_id", pushChannelID).
						Str("session_id", pushSessionID).
						Err(pushErr).
						Msg("waiter-less terminal push failed")
				}
			})
	}
	return server
}

// SetAgentFactoryForTest 设置 Agent 创建工厂覆盖（仅测试用）。
// 必须在 Start() 之前调用，run() 中会应用此覆盖。
func (s *AgentServer) SetAgentFactoryForTest(factory runtime.AgentFactory) {
	s.agentFactoryOverride = factory
}

// Start 启动 AgentServer（非阻塞，内部起 goroutine 运行主循环）。
// Python: AgentWebSocketServer.start() 风格——调用方无需 go 包一层。
func (s *AgentServer) Start(ctx context.Context) error {
	s.runningMu.Lock()
	if s.running {
		s.runningMu.Unlock()
		logger.Warn(logComponent).Msg("AgentServer already running, skipping duplicate start")
		return nil
	}
	s.running = true
	s.runningMu.Unlock()

	// 注册全局 Config，供 HookExecutor.queryLLM 运行时读取（executor 已迁 common/hooks）
	// Python: from jiuwenswarm.common.config import get_config
	hookscfg.RegisterConfig(s.config)

	// 主动上下文 best-effort 启动（Python agent_ws_server.py:1833-1834, 1887-1895
	// preparation.register("personal_context") + _start_personal_context_best_effort：
	// 失败仅记日志，不阻断主服务）
	go func() {
		if err := s.personalContext.Start(); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("personal_context best-effort start failed")
		}
	}()

	// 归档服务启动恢复（Python agent_ws_server.py:1725
	// preparation.register("archive", start_recovery)——重启后恢复未完成 finalizer）
	go s.archiveService.StartRecovery(context.Background())

	// 跨会话消息邮箱装配（Python agent_ws_server.py:1412-1433
	// _install_session_message_service；25.6 批一遗漏了 Start 期安装接线）
	s.InstallSessionMessageService(ctx)

	// 30.10 修复：系统库启动期幂等预建（对齐 31.5 拍板 3/12「app 启动装配期
	// 幂等创建 sys-diagnosis-business/history」；31.10 拍板 6 触发权迁诊断域装配后
	// 仅首个诊断请求才懒触发，工单首问前系统库可能未就绪且 kb.* 集成断言 stale）。
	// upsert 幂等，诊断装配期仍会重试；失败仅记日志不阻断主服务。
	if kbDomain := getKBDomain(); kbDomain != nil {
		if err := kbDomain.UpsertSystemKBs(context.Background()); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("system kb startup upsert failed (diagnosis assembly will retry)")
		}
	}

	// 注入默认 SendPush 到 adapter 包，避免 adapter→server→adapter 循环依赖
	adapter.SetDefaultSendPushFunc(s.SendPush)
	// 10.7.2: 建议就绪推送经 SendPush 通道（对齐 Python _fork 内即时构造 transport）
	WireSuggestionReadyPusher()

	// 11.10 已回填：注入 E2A push 到 cronbridge（对齐 Python WebSocketGatewayPushTransport 注入）
	// Agent 侧 CronTools.SendSplit 经此通道转发 cron 请求到 Gateway
	cronbridge.SetGlobalGatewayPushFunc(s.SendPush)

	// 10.6.24b 已回填：注入 SendFile push/history 双函数到 swarmtools
	// Python 为函数体 lazy import + AgentWebSocketServer.get_instance() 单例——
	// Go 编译期成环（swarmtools→server），等价机制为启动接线（与上行 cronbridge 四行对称）
	swarmtools.SetSendFilePushFunc(s.SendPush)
	swarmtools.SetSendFileHistoryFunc(session.AppendHistoryRecord)

	// 23.9 复审批2 后半：语音任务装配缝注入（对齐 Python video_task 直接 import 单例；
	// Go 编译期成环（videotask→server），等价机制为启动接线）
	s.injectVideotaskAssembly()

	// 10.6.24c 已回填：注入 MultiSession push/agentProvider 双函数到 swarmtools
	// Python 为 notify 内 AgentWebSocketServer.get_instance() 单例直取——
	// Go 编译期成环（swarmtools→server），等价机制为启动接线（与上行 24b 对称）
	swarmtools.SetSessionPushFunc(s.SendPush)
	swarmtools.SetSessionAgentProvider(func() agentinterfaces.BaseAgent {
		u := s.AgentManager().GetAgentNoWait("", "", "", "")
		if u == nil {
			return nil
		}
		return u.GetInstance()
	})

	// 10.6.24d 已回填：注入 AcpOutputManager push（六输出工具经 E2A server_push
	// 推 IDE，acp.tool_response 回流完成）。Python 为 send_jsonrpc_request 内
	// AgentWebSocketServer.get_instance() 单例直取——Go 同 24b/24c 启动接线。
	swarmtools.GetAcpOutputManager().SetSendPushFunc(s.SendPush)

	// 23.7 已接线：服务启动预热图像模态缓存（reason="startup"）。
	// Python: agent_ws_server preparation 阶段统一调度（schedule_image_modality_warmup）
	s.scheduleImageModalityWarmup("startup", false)

	// 10.3.31a 已接线：主动推荐引擎（proactive.tick / proactive.feedback 两个 RPC 的服务端）。
	// Python: server/worker/capabilities.py:73 prepare_proactive →
	// await init_proactive_engine(server, proactive_config)。
	// Go 无 worker.bootstrap 阶段，等价机制为启动接线（与上行 24b/24c/24d 同款）。
	// 装配失败只告警不阻断启动（Python 侧 signals.degraded 后继续）。
	s.initProactiveEngine(ctx)

	// 16.11a：绑定 Symphony 候选推送传输并异步启动 Flow 候选恢复。
	s.wireSymphonyRuntime()

	// 27.3 回填：绑定轨迹实时提示桥，SQLite 提交批经桥 drain → sendPushDelivered
	// 投递到 Gateway（对齐 Python server/worker/telemetry.py:49-51 install_runtime_observability）。
	trajstore.TrajectoryGatewayHintBridgeSingleton.Bind(func(msg map[string]any) bool {
		return s.sendPushDelivered(context.Background(), msg)
	})
	trajstore.TrajectoryGatewayHintBridgeSingleton.NotifyAvailable()

	ctx, s.cancel = context.WithCancel(ctx)
	go s.run(ctx)

	return nil
}

// scheduleImageModalityWarmup 把图像模态预热任务放进统一槽位调度。
//
// 启动预热与模型配置变更重探共用一个任务槽：新任务启动前取消上一轮未完成的
// 任务，避免启动预热在配置变化后继续写已作废的结论。
//
// Python: agent_ws_server.py:1857-1880 schedule_image_modality_warmup
func (s *AgentServer) scheduleImageModalityWarmup(reason string, resetCache bool) {
	s.imageModalityRefreshMu.Lock()
	// 取消上一轮未完成任务（含启动预热轮）：旧结论已作废
	if s.imageModalityRefreshCancel != nil {
		s.imageModalityRefreshCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.imageModalityRefreshRound++
	s.imageModalityRefreshCancel = cancel
	s.imageModalityRefreshCtx = ctx
	ownRound := s.imageModalityRefreshRound
	fn := s.imageModalityWarmupFn
	if fn == nil {
		fn = func(r string, rc bool) {
			if rc {
				modalityprobe.ResetImageSupportCache()
			}
			runtime.WarmImageModalityCache(nil, r)
		}
	}
	s.imageModalityRefreshMu.Unlock()

	go func() {
		fn(reason, resetCache)
		s.imageModalityRefreshMu.Lock()
		// 仅当仍是自己这一轮时清空槽位，避免误清新一轮的登记
		if s.imageModalityRefreshRound == ownRound {
			s.imageModalityRefreshCancel = nil
			s.imageModalityRefreshCtx = nil
		}
		s.imageModalityRefreshMu.Unlock()
	}()
}

// imageModalityRefreshContext 返回当前在途预热任务的上下文（测试观察用）；
// 无在途任务时返回已取消的上下文。
func (s *AgentServer) imageModalityRefreshContext() context.Context {
	s.imageModalityRefreshMu.Lock()
	defer s.imageModalityRefreshMu.Unlock()
	if s.imageModalityRefreshCtx == nil {
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		return cancelled
	}
	return s.imageModalityRefreshCtx
}

// Stop 停止 AgentServer：取消所有任务 → 清理 AgentManager → 等待主循环退出。
func (s *AgentServer) Stop() error {
	// 27.3 回填：解绑轨迹实时提示桥（对齐 Python unbind_runtime_observability）。
	trajstore.TrajectoryGatewayHintBridgeSingleton.Unbind()

	// 1. 取消所有流式任务
	s.cancelAllStreamTasks()
	logger.Info(logComponent).Msg("all streaming tasks cancelled")
	// 0. kbadmin 域停止（chroma client 全量释放——chroma shim hnsw 为内存态
	// + sync_threshold(1000) 阈值落盘，Close 才强制 flush；不停域则重启后
	// hnsw 段目录缺失、检索恒 0 hits。2026-12-16 用户 Windows 实测 + 本地复现）
	StopKBDomain()

	// 2. 取消所有进行中的任务（对齐 Python agent_ws_server.py L726）
	s.cancelAllInflightWork()

	// 2b. 取消在飞的建议生成（对齐 agent_ws_server.py:2259 forks.shutdown()）。
	// 上游用 try/except 包住，失败不得阻断后续服务关闭；Go 侧 Shutdown 无 error。
	recommendation.Forks.Shutdown()
	logger.Debug(logComponent).Msg("prompt suggestion forks shut down")

	// 3. 停止调度器（对齐 Python agent_ws_server.py L732）
	s.stopScheduler()

	// 3b. 关闭归档服务（Python agent_ws_server.py:2248-2251
	// self._archive_service.close()——等在途 finalizer 收尾）
	if s.archiveService != nil {
		s.archiveService.Close()
	}
	// 3b-1. 停止跨会话消息邮箱投递协程
	if s.sessionMessageService != nil {
		s.sessionMessageService.Stop(context.Background())
	}

	// 4. 取消所有 team 流式任务（对齐 Python agent_ws_server.py L737）
	s.cancelAllTeamStreamTasks()

	// 4b. 等待项目移除后台停会话任务收尾（27.6；task 生命周期挂服务退出清理）
	s.projectStopWG.Wait()

	// 5. 清理 AgentManager
	if s.agentManager != nil {
		if err := s.agentManager.Cleanup(); err != nil {
			logger.Error(logComponent).Err(err).Msg("AgentManager cleanup failed")
		} else {
			logger.Info(logComponent).Msg("AgentManager cleaned up")
		}
	}

	// 6. 取消主循环
	if s.cancel != nil {
		s.cancel()
	}

	// 7. 等待主循环退出
	<-s.stopCh

	// 16.11a：关闭 Symphony 应用服务（与启动恢复对称）。
	s.closeSymphonyService()

	logger.Info(logComponent).Msg("AgentServer stopped")
	return nil
}

// AgentRuntime 返回运行时编排实例（跨包守卫窗口同步等装配面使用）。
func (s *AgentServer) AgentRuntime() *swruntime.AgentRuntime {
	return s.agentRuntime
}

// AgentManager 返回 AgentManager 实例，供 handler 使用。
func (s *AgentServer) AgentManager() *runtime.AgentManager {
	return s.agentManager
}

// PlanController 返回服务端持有的计划模式控制器。
// Python: agent_ws_server.py 模块级 _SERVER_PLAN_CONTROLLER（get_plan_active_sessions 同源）
func (s *AgentServer) PlanController() *swruntime.PlanModeController {
	return s.planController
}

// Transport 返回传输通道实例，供 handler 写入响应。
func (s *AgentServer) Transport() transport.AgentTransport {
	return s.transport
}

// GetInstance 返回 AgentServer 单例实例。
// Python: AgentWebSocketServer.get_instance()
func GetInstance() *AgentServer { return agentServerInstance }

// ResetInstance 重置单例（仅用于测试）。
// Python: AgentWebSocketServer.reset_instance()
func ResetInstance() {
	agentServerInstance = nil
	agentServerOnce = sync.Once{}
}

// SendPush AgentServer 主动向 Gateway 推送消息（高层方法）。
// Python: AgentWebSocketServer.send_push(msg)
// 内部流程：BuildServerPushWire(msg) → json.Marshal → sendToGateway(data)
// 这是所有 server_push 场景的统一入口。
// Python 中所有异常仅 warn 不上抛（返回 None），Go 对齐此行为统一返回 nil。
func (s *AgentServer) SendPush(ctx context.Context, msg map[string]any) error {
	// Python: if self._current_ws is None or self._current_send_lock is None
	if s.transport == nil {
		logger.Warn(logComponent).Msg("SendPush failed: no active Gateway connection")
		return nil
	}
	// Python: try/except Exception — 捕获 panic 防止整个 goroutine 崩溃
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).
				Any("error", r).
				Str("stack", string(debug.Stack())).
				Msg("SendPush failed")
		}
	}()

	wire := transport.BuildServerPushWire(msg)
	data, err := json.Marshal(wire)
	if err != nil {
		// Python: except Exception → warn + 静默返回
		logger.Warn(logComponent).Err(err).Msg("SendPush: wire coding failed")
		return nil
	}
	s.sendToGateway(data)

	responseKind := ""
	if rk, ok := msg["response_kind"].(string); ok {
		responseKind = strings.TrimSpace(rk)
	}
	if responseKind != "" {
		channelID, _ := msg["channel_id"].(string)
		logger.Info(logComponent).
			Str("channel_id", channelID).
			Str("response_kind", responseKind).
			Msg("SendPush response_kind wire sent")
	} else {
		// Python: logger.info("send_push 已发送(E2A wire): channel_id=%s", ...)
		// 增量回答期间逐 chunk 推送，Info 级刷屏（2026-12-07 用户反馈），
		// 降为 Debug（Python info → Go Debug 偏差，spec 已知偏差登记）
		channelID, _ := msg["channel_id"].(string)
		logger.Debug(logComponent).
			Str("channel_id", channelID).
			Msg("SendPush sent (E2A wire)")
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// run 执行 AgentServer 主循环（阻塞直到 ctx 取消）。
// 按 Python AgentWebSocketServer.start() + app_agentserver.py _run() 顺序初始化。
func (s *AgentServer) run(ctx context.Context) {
	// 先设置 runErr 和 running=false，再 close(stopCh)，
	// 保证 Stop() 中 <-s.stopCh 返回时 running 已为 false、runErr 已就绪。
	defer func() {
		s.runningMu.Lock()
		s.running = false
		s.runningMu.Unlock()
		close(s.stopCh)
	}()

	// 设置单例
	agentServerOnce.Do(func() {
		agentServerInstance = s
	})

	// 0. 清理 team 模式会话目录（对齐 Python remove_team_mode_session_dirs_at_startup）
	session.RemoveTeamModeSessionDirsAtStartup()

	// 1. 重置 harness 包状态到 native（对齐 Python agent_ws_server.py L440）
	s.resetHarnessPackagesState()

	// 2. 确保持久化检查点器就绪（对齐 Python agent_ws_server.py L443）
	if err := adapter.EnsurePersistentCheckpointer(ctx); err != nil {
		logger.Error(logComponent).Err(err).Msg("persist checkpoint initializer failed")
		// Python: raise RuntimeError，Go 侧记录错误但继续启动（best-effort）
	}

	// 3. 应用测试工厂覆盖（如有）
	if s.agentFactoryOverride != nil {
		s.agentManager.SetAgentFactory(s.agentFactoryOverride)
	}
	logger.Info(logComponent).Msg("AgentManager ready")

	// 4. 发送 connection.ack 事件帧（对齐 Python AgentWebSocketServer._connection_handler 首帧）
	ackFrame := transport.BuildConnectionAckFrame()
	ackData, err := json.Marshal(ackFrame)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("coding connection.ack failed")
	} else {
		s.sendToGateway(ackData)
		logger.Info(logComponent).Msg("AgentServer ready (connection.ack sent)")
	}

	// 5. 沙箱自动启动（对齐 Python agent_ws_server.py L475）
	s.bootstrapInternalJiuwenbox()

	// 6. 队友启动守护进程（对齐 Python app_agentserver.py L156）
	s.startTeammateBootstrapDaemon(ctx)

	// 7. 进入消费循环（阻塞直到 ctx 取消）
	s.startConsumeLoop(ctx)
}

// startConsumeLoop 从传输通道持续读取 JSON 字节并反序列化为 E2AEnvelope 分发处理。
// 阻塞直到 ctx 取消或通道关闭。
// 当前 ChannelTransport 的 Send/Recv 接口方法是从 Gateway 视角设计的：
//   - Send(data) 写入 sendCh（Gateway→AgentServer）
//   - Recv() 返回 recvCh 的读取端（AgentServer→Gateway）
//
// AgentServer 作为被动方，需要反方向使用：
//   - 读取请求：从 sendCh 读取（通过 ChannelTransport.SendCh()）
//   - 写入响应：向 recvCh 写入（通过 ChannelTransport.RecvCh()）
//
// TODO(Transport): AgentTransport 接口增加服务端方法后消除类型断言。
func (s *AgentServer) startConsumeLoop(ctx context.Context) {
	var recvCh <-chan []byte
	if ct, ok := s.transport.(*transport.ChannelTransport); ok {
		recvCh = ct.SendCh()
	} else {
		var err error
		recvCh, err = s.transport.Recv()
		if err != nil {
			logger.Error(logComponent).Err(err).Msg("failed to get receive channel")
			return
		}
	}
	for {
		select {
		case <-ctx.Done():
			dumpConsumeExit("ctx canceled", ctx)
			logger.Info(logComponent).Msg("AgentServer consume loop exited (context canceled)")
			return
		case data, ok := <-recvCh:
			if !ok {
				dumpConsumeExit("sendCh closed", ctx)
				logger.Info(logComponent).Msg("AgentServer consume loop exited (channel closed)")
				return
			}
			// JSON 字节 → map → E2AEnvelope（对齐 Python json.loads → E2AEnvelope.from_dict）
			var m map[string]any
			if err := json.Unmarshal(data, &m); err != nil {
				logger.Warn(logComponent).Err(err).Msg("consume loop: request JSON decode failed")
				continue
			}
			envelope := e2a.EnvelopeFromMap(m)
			if envelope == nil {
				logger.Warn(logComponent).Msg("consume loop: E2AEnvelope deserialization failed")
				continue
			}
			logger.Debug(logComponent).
				Str("request_id", envelope.RequestID).
				Str("method", envelope.Method).
				Msg("E2A request envelope received")
			go s.handleMessage(ctx, envelope)
		}
	}
}

// dumpConsumeExit 消费循环退场原因落盘（UAPCLAW_REWARD_DEBUG=1；22.10a 真链排障）。
func dumpConsumeExit(reason string, ctx context.Context) {
	if os.Getenv("UAPCLAW_REWARD_DEBUG") == "" {
		return
	}
	errStr := ""
	if ctx.Err() != nil {
		errStr = ctx.Err().Error()
	}
	_ = os.WriteFile("/tmp/reward_consume_exit.json",
		[]byte(fmt.Sprintf("%s | ctx_err=%s | ts=%s", reason, errStr, time.Now().Format("15:04:05"))), 0o644)
}

// beginStreamTask 创建流式请求的子 ctx 并登记任务，返回收尾函数。
// 收尾顺序：先按身份释放登记项，再无条件 cancel 本次子 ctx。
// Python 的 asyncio.Task 完成即自身终结、自动从父任务集合移除；Go 的
// context.WithCancel 必须显式 cancel 才会从父 ctx 的 children 表摘除，
// 否则每次正常完成的流式请求都会泄漏一个子 context（go vet 的 lostcancel
// 不会报，因为 cancel 作为实参传给了 registerStreamTask）。
// 这里的 cancel 只作用于本请求自己的 ctx，不会像旧实现那样按 sessionID
// 查槽位误取消下一轮；cancel 幂等，handleCancel 提前取消后再调也是 no-op。
func (s *AgentServer) beginStreamTask(ctx context.Context, sessionID, requestID string) (context.Context, func()) {
	streamCtx, cancel := context.WithCancel(ctx)
	entry := s.registerStreamTask(sessionID, requestID, cancel)
	return streamCtx, func() {
		s.releaseStreamTask(sessionID, entry)
		cancel()
	}
}

// registerStreamTask 注册流式任务并返回登记项。
// 单槽语义（对齐 Python agent_ws_server.py:1172）：同一 session 只保留最新一条，
// 后注册会覆盖先注册。被覆盖的旧流此后无法被 cancelStreamTask 选中，
// 因此这里补一条 warn 让"同一 session 两条流重叠"从静默变为可观测。
func (s *AgentServer) registerStreamTask(sessionID, requestID string, cancel context.CancelFunc) *streamTaskEntry {
	entry := &streamTaskEntry{requestID: requestID, cancel: cancel}
	s.sessionStreamTasksMu.Lock()
	prev, hasPrev := s.sessionStreamTasks[sessionID]
	s.sessionStreamTasks[sessionID] = entry
	s.sessionStreamTasksMu.Unlock()

	if hasPrev && prev != nil && prev != entry {
		logger.Warn(logComponent).
			Str("session_id", sessionID).
			Str("prev_request_id", prev.requestID).
			Str("request_id", requestID).
			Msg("stream task overwritten: previous stream is no longer cancellable")
	}

	logger.Debug(logComponent).
		Str("session_id", sessionID).
		Str("request_id", requestID).
		Msg("stream task registered")
	return entry
}

// releaseStreamTask 释放登记项：仅当槽内仍是自己时才删除，永不调用 cancel。
// Python: agent_ws_server.py:1259-1261 —— if map.get(sid) is current_task: pop
// （"仅清除自身，避免误删后续新任务"；Go 额外保证不会取消别人的 cancel）
func (s *AgentServer) releaseStreamTask(sessionID string, entry *streamTaskEntry) {
	s.sessionStreamTasksMu.Lock()
	defer s.sessionStreamTasksMu.Unlock()
	cur, ok := s.sessionStreamTasks[sessionID]
	if !ok || cur != entry {
		// 槽已被 handleCancel 清空，或已被下一轮覆盖：不动别人的登记
		return
	}
	delete(s.sessionStreamTasks, sessionID)
	logger.Debug(logComponent).
		Str("session_id", sessionID).
		Str("request_id", entry.requestID).
		Msg("stream task released")
}

// cancelStreamTask 取消并移除指定会话当前登记的流式任务。
// 只有 handleCancel（intent=cancel/supplement）与进程退出才会走到这里；
// 请求自身的收尾用 releaseStreamTask，不能用本函数。
func (s *AgentServer) cancelStreamTask(sessionID string) {
	s.sessionStreamTasksMu.Lock()
	entry, ok := s.sessionStreamTasks[sessionID]
	if ok {
		delete(s.sessionStreamTasks, sessionID)
	}
	s.sessionStreamTasksMu.Unlock()
	if !ok {
		return
	}
	entry.cancel()
	logger.Debug(logComponent).
		Str("session_id", sessionID).
		Str("request_id", entry.requestID).
		Msg("stream task cancelled")
}

// cancelAllStreamTasks 取消所有流式任务并清空映射。
func (s *AgentServer) cancelAllStreamTasks() {
	s.sessionStreamTasksMu.Lock()
	entries := make([]*streamTaskEntry, 0, len(s.sessionStreamTasks))
	for sessionID, entry := range s.sessionStreamTasks {
		entries = append(entries, entry)
		logger.Debug(logComponent).
			Str("session_id", sessionID).
			Str("request_id", entry.requestID).
			Msg("stream task cancelled")
	}
	s.sessionStreamTasks = make(map[string]*streamTaskEntry)
	s.sessionStreamTasksMu.Unlock()

	// 锁外取消：cancel 会唤醒下游 goroutine，持锁取消可能与其收尾路径互相等待
	for _, entry := range entries {
		entry.cancel()
	}
}

// sendPushDelivered 与 SendPush 同构，但透出 sendToGateway 的真实投递结果，
// 供轨迹提示桥在投递失败时重排队与指数退避。
// SendPush 对外保持恒 nil（对齐 Python send_push 仅 warn 不上抛）。
func (s *AgentServer) sendPushDelivered(ctx context.Context, msg map[string]any) bool {
	_ = ctx
	if s.transport == nil {
		logger.Warn(logComponent).Msg("sendPushDelivered failed: no active Gateway connection")
		return false
	}
	// 捕获 panic 防止桥的 drain goroutine 崩溃（同 SendPush）
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).
				Any("error", r).
				Str("stack", string(debug.Stack())).
				Msg("sendPushDelivered failed")
		}
	}()
	wire := transport.BuildServerPushWire(msg)
	data, err := json.Marshal(wire)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("sendPushDelivered: wire coding failed")
		return false
	}
	return s.sendToGateway(data)
}

// sendToGateway 通过传输通道发送数据到 Gateway 侧。
// Python: AgentWebSocketServer 中 ws.send(json_str) 写响应。
// 同 startConsumeLoop，AgentServer 需要反方向使用通道：
//   - 写入响应：向 recvCh 写入（通过 ChannelTransport.TrySendToRecvCh）
//
// M-42: 改调 TrySendToRecvCh（持锁 + closed 检查 + 非阻塞丢弃语义）——
// 原先裸 `ct.RecvCh() <- data` 绕过锁保护，Close 后 send on closed channel panic。
// TODO(Transport): AgentTransport 接口增加服务端方法后消除类型断言。
// 返回 false 表示 transport 已关闭或接收缓冲已满（对齐 Python _send_runtime_event
// "发送失败即停止流" 的语义）。
func (s *AgentServer) sendToGateway(data []byte) bool {
	if s.transport == nil {
		logger.Warn(logComponent).Msg("sendToGateway failed: no transport")
		return false
	}
	if ct, ok := s.transport.(*transport.ChannelTransport); ok {
		return ct.TrySendToRecvCh(data)
	}
	// 将来 WebSocketTransport 走 Send 路径
	if err := s.transport.Send(context.Background(), data); err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to send to Gateway")
		return false
	}
	return true
}

// TODO(#stub): stub 方法（对齐 Python）

// resetHarnessPackagesState 重置 harness 包状态到 native。
// Python: jiuwenswarm/agents/harness/common/auto_harness/service.py reset_harness_packages_state()
// TODO(⤵️ AutoHarness): 清空 harness-packages.json 中的 active_package_ids
func (s *AgentServer) resetHarnessPackagesState() {
	// 未实现：等 AutoHarness 包管理系统实现后回填
}

// bootstrapInternalJiuwenbox 沙箱自动启动。
// Python: jiuwenswarm/server/agent_ws_server.py _bootstrap_internal_jiuwenbox()
// TODO(⤵️ JiuwenBox): 按 config.yaml::sandbox.startup_mode 决定是否自动拉起 jiuwenbox
func (s *AgentServer) bootstrapInternalJiuwenbox() {
	// 未实现：等 JiuwenBox 沙箱系统实现后回填
}

// startTeammateBootstrapDaemon 启动队友 bootstrap 守护进程。
// Python: jiuwenswarm/agents/harness/team/remote_member_bootstrap.py run_teammate_bootstrap_daemon()
// TODO(⤵️ Team): 启动守护 goroutine 消费远程队友 bootstrap
func (s *AgentServer) startTeammateBootstrapDaemon(ctx context.Context) {
	// 未实现：等 Team 功能实现后回填
}

// cancelAllInflightWork 取消所有进行中的任务。
// Python: jiuwenswarm/server/runtime/agent_manager.py cancel_all_inflight_work(reason)
func (s *AgentServer) cancelAllInflightWork() {
	if s.agentManager == nil {
		return
	}
	// Python: agent_ws_server.py L726-727: reason="[gateway ws closed {remote}] "
	_ = s.agentManager.CancelAllInflightWork(context.Background(), "[gateway ws disconnect] ")
}

// stopScheduler 停止调度器。
// Python: jiuwenswarm/server/agent_ws_server.py _stop_scheduler()
// TODO(⤵️ Scheduler): 等调度器实现后回填
//
// Python 实现逻辑（agent_ws_server.py _stop_scheduler）：
//   - 调用 self._scheduler.stop()（Scheduler.stop 内部取消所有定时任务 + 等待当前执行完成）
//   - 设置 self._scheduler = None
//   - 记录日志："scheduler stopped"
func (s *AgentServer) stopScheduler() {
	// 依赖 10.6.11 AutoHarness scheduler_service，Go 侧尚未移植；记录并保持空操作。
	logger.Debug(logComponent).Msg("stopScheduler deferred to 10.6.11 (AutoHarness scheduler_service absent)")
}

// cancelAllTeamStreamTasks 取消所有 team 流式任务。
// Python: jiuwenswarm/agents/harness/team/ cancel_all_team_stream_tasks_across_managers()
// TODO(⤵️ Team): 等 Team 流式任务管理实现后回填
//
// Python 实现逻辑（team/ cancel_all_team_stream_tasks_across_managers）：
//   - 遍历所有 TeamManager 实例
//   - 对每个 TeamManager 调用 cancel_all_team_stream_tasks(reason="server_shutdown")
//   - 每个 TeamManager 内部：遍历 _stream_tasks（dict[str, asyncio.Task]），逐个 cancel
//   - 等待所有 stream task 完成（asyncio.gather + return_exceptions=True）
//   - 清空 _stream_tasks
func (s *AgentServer) cancelAllTeamStreamTasks() {
	// Python: cancel_all_team_stream_tasks_across_managers(reason="server_shutdown")
	teamharness.CancelAllTeamStreamTasksAcrossManagers("server_shutdown")
	logger.Info(logComponent).Msg("all team stream tasks cancelled")
}

// PersonalContextHost 返回主动上下文宿主 API（24.3 装配面访问器；
// 供运维面与缝1 工厂注册使用，Python agent_ws_server 持有 host 属性的对应物）。
func (s *AgentServer) PersonalContextHost() *personalcontext.PersonalContextHostAPI {
	return s.personalContext
}
