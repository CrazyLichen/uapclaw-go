package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	cronbridge "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools/cron"
	webapp "github.com/uapclaw/uapclaw-go/internal/swarm/channels/web"
	cm "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager"
	gwa2a "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/protocol/a2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/tui"
	web "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
	gwcron "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/cron"
	gwheartbeat "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/heartbeat"
	impipeline "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/im_pipeline"
	mh "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/message_handler"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AppGatewayServer Gateway 应用服务器（HTTP 宿主+组装器），整合 HTTP 路由、WebChannel、ChannelManager、MessageHandler。
// 对应 Python app_gateway.py _run() 函数的组装职责（Python 侧无同名类）。
// 提供 WebSocket RPC 端点、静态文件服务和文件操作 HTTP API，
// 通过 AgentClient 与 AgentServer 通信。
type AppGatewayServer struct {
	// config 配置管理器
	config *config.Config
	// router chi 路由器实例
	router *chi.Mux
	// webChannel Web 通道
	webChannel *web.WebChannel
	// channelMgr 渠道管理器
	channelMgr *cm.ChannelManager
	// msgHandler 消息处理器
	msgHandler *mh.MessageHandler
	// agentClient AgentServer 客户端
	agentClient *routing.AgentClient
	// httpServer HTTP 服务器
	httpServer *http.Server
	// gwServer 多路由 WS 服务器（11.9，对齐 Python GatewayServer 类）；
	// Start 内装配（对齐 Python run() 启动序），gwServerMu 保护装配窗口的并发读
	// （生产路径 Start→Stop 串行，锁为测试/外部观测读取的并发安全兜底）
	gwServer *GatewayServer
	// gwServerMu gwServer 字段读写锁
	gwServerMu sync.RWMutex
	// inboundServer 入站队列服务（11.9，对齐 Python _InboundGatewayServer）
	inboundServer *InboundGatewayServer
	// cronScheduler cron 调度器（11.10，对齐 Python cron_scheduler）
	cronScheduler *gwcron.CronSchedulerService
	// heartbeatService 心跳服务（11.11，对齐 Python heartbeat_service）
	heartbeatService *gwheartbeat.GatewayHeartbeatService
	// imInbound 数字分身入站管线（11.12，对齐 Python im_inbound）
	// 供 11.16 飞书 / 11.21 企微适配器 RegisterAdapter 接线引用
	imInbound *impipeline.IMInboundPipeline
	// imOutbound 数字分身出站管线（11.12，对齐 Python im_outbound）
	imOutbound *impipeline.IMOutboundPipeline
	// a2aChannel A2A 入站通道（11.26，对齐 Python a2a_channel）
	a2aChannel *gwa2a.A2AChannel
}

// ackMessagePublisher connection.ack 出站推送适配器（审查修复 T-11）。
// 将 *mh.MessageHandler 适配为 web.MessageHandler 接口：底层
// PublishRobotMessages 无 error 返回（channel 满非阻塞丢弃 + Warn，对齐
// Python 队列 put_nowait 语义），ctx 忽略（非阻塞无取消面）。
type ackMessagePublisher struct {
	// mh 消息处理器（机器人消息出站队列）
	mh *mh.MessageHandler
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentGateway

// shutdownTimeout 优雅关闭超时时间
const shutdownTimeout = 5 * time.Second

// ──────────────────────────── 导出函数 ────────────────────────────

// PublishRobotMessages 实现 web.MessageHandler 接口（审查修复 T-11：
// connection.ack 经 mh 出站管线推送，对齐 Python publish_robot_messages
// 优先路径）。
func (a ackMessagePublisher) PublishRobotMessages(_ context.Context, msg *schema.Message) error {
	a.mh.PublishRobotMessages(msg)
	return nil
}

// NewAppGatewayServer 创建 Gateway 服务器实例。
// 初始化 MessageHandler、ChannelManager、WebChannel，组装 chi 路由。
// 创建顺序对齐 Python app_gateway.py：
//  1. 创建消息处理器
//  2. 创建频道管理器
//  3. 创建 Web 频道
//  4. 注册频道入站回调
func NewAppGatewayServer(cfg *config.Config, agentClient *routing.AgentClient) (*AppGatewayServer, error) {
	// 11.7+11.13：注册全局 Config（幂等，对齐 Python get_config() 全局可用性）
	// Python: 独立 Gateway 进程不启动 AgentServer，全局函数随时可读；
	// Go 由 NewAppGatewayServer 注册，12.7 单体路径由 AgentServer 注册，谁先启动谁注册
	hookscfg.RegisterConfig(cfg)

	// 从配置读取 Web 通道参数
	webCfg := web.WebChannelConfig{
		Enabled: true,
		Host:    defaultHost(),
		Port:    defaultPort(),
		Path:    "/ws",
	}

	// 步骤1：创建 MessageHandler（1 参数，对齐 Python MessageHandler(agent_client)）
	msgHandler := mh.NewMessageHandler(agentClient)

	// 步骤2：创建 ChannelManager（3 参数，对齐 Python ChannelManager(message_handler, config, on_config_updated)）
	channelMgr := cm.NewChannelManager(msgHandler, nil, nil)

	// 先创建 AppGatewayServer（onConfigSavedImpl 需要 agentClient 和 config）
	s := &AppGatewayServer{
		config:      cfg,
		channelMgr:  channelMgr,
		msgHandler:  msgHandler,
		agentClient: agentClient,
	}

	// 步骤3：创建 WebChannel（对齐 Python WebChannel(config, on_config_saved)）
	// onMessage 通过 RegisterChannelWithInbound 设置，构造时不注入
	onConfigSavedCb := s.OnConfigSaved()
	wc := web.NewWebChannel(webCfg, channelMgr, onConfigSavedCb)

	// 27.3 回填：向 MessageHandler 注入 WebChannel 会话定向事件下发消费面
	// （对齐 Python message_handler.py _resolve_web_channel）。
	msgHandler.SetWebChannel(wc)

	s.webChannel = wc

	// 27.6：注入 Git diff 监控注册表（对齐 Python app_gateway.py L2442-2469）
	// 1. channel 注入供事件推送；2. fetcher 经 E2A 委托 AgentServer 计算 diff 状态
	gitWatcherRegistry := web.GetGitDiffWatcherRegistry()
	gitWatcherRegistry.SetChannel(wc)
	gitWatcherRegistry.SetDiffStatusFetcher(func(request map[string]any) (bool, map[string]any) {
		projectID, _ := request["project_id"].(string)
		sessionID, _ := request["session_id"].(string)
		includeFiles, _ := request["include_files"].(bool)
		includeHunks, _ := request["include_hunks"].(bool)
		var hunkPaths []string
		switch hp := request["hunk_paths"].(type) {
		case []string:
			hunkPaths = hp
		case []any:
			for _, item := range hp {
				if s, ok := item.(string); ok {
					hunkPaths = append(hunkPaths, s)
				}
			}
		}
		userID, _ := request["user_id"].(string)
		return routing.FetchGitDiffStatus(
			agentClient, projectID, sessionID,
			includeFiles, includeHunks, hunkPaths, userID, "web",
		)
	})
	wc.SetGitWatcherRegistry(gitWatcherRegistry)

	// 步骤4：注册 WebChannel（对齐 Python register_channel_with_inbound）
	// web_norm_and_forward 回调：三层路由逻辑，对齐 Python _make_norm_and_forward
	webNormAndForward := MakeNormAndForward(
		channelMgr,
		ForwardReqMethods,
		ForwardNoLocalHandlerMethods,
	)
	channelMgr.RegisterChannelWithInbound(wc, webNormAndForward)

	// 步骤4.5：Cron 调度服务装配（11.10，对齐 Python app_gateway.py L858-865）
	// 构造 store/scheduler/controller + 方案 B 进程注册 + MessageHandler 注入；
	// scheduler 实际启动在 Start()（对齐 Python L1615 await cron_scheduler.start()）
	cronStore := gwcron.NewCronJobStore(path.CronJobsPath())
	cronScheduler := gwcron.NewCronSchedulerService(cronStore, agentClient, msgHandler, nil)
	if cfg != nil {
		cronScheduler.SetConfigLoader(func() map[string]any {
			data, err := cfg.Raw()
			if err != nil {
				return nil
			}
			return data
		})
	}
	gwcron.SetProcessScheduler(cronScheduler)
	cronController := gwcron.NewCronController(cronStore, cronScheduler)
	msgHandler.SetCronController(cronController)
	s.cronScheduler = cronScheduler

	// 步骤4.6：Heartbeat 心跳服务装配（11.11，对齐 Python app_gateway.py L867-912）
	// 0) 旧探活键迁移：heartbeat.{every,target,active_hours} → health_check.*
	//    对齐 app_gateway.py:192-206（失败只 Warn，不丢弃可读配置；成功后重载 cfg）
	if migrated, migErr := config.MigrateLegacyHeartbeatProbeConfig(); migErr != nil {
		logger.Warn(logComponent).
			Err(migErr).
			Msg("failed to migrate legacy heartbeat probe config; continuing with the existing config")
	} else if migrated {
		logger.Info(logComponent).Msg("migrated legacy heartbeat probe config to health_check")
		if cfg != nil {
			if reloadErr := cfg.Reload(); reloadErr != nil {
				logger.Warn(logComponent).Err(reloadErr).Msg("failed to reload config after heartbeat probe migration")
			}
		}
	}

	// 1) 读探活配置段：优先 health_check（新版），回退 heartbeat（迁移失败时的兜底）
	var heartbeatCfgMap map[string]any
	if cfg != nil {
		data, err := cfg.Load()
		if err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("failed to read heartbeat config, using defaults")
		} else if hb, ok := data["health_check"].(map[string]any); ok {
			heartbeatCfgMap = hb
		} else if hb, ok := data["heartbeat"].(map[string]any); ok {
			heartbeatCfgMap = hb
		}
	}
	var cfgEvery, cfgTarget, cfgActiveHours any
	if heartbeatCfgMap != nil {
		cfgEvery = heartbeatCfgMap["every"]
		cfgTarget = heartbeatCfgMap["target"]
		cfgActiveHours = heartbeatCfgMap["active_hours"]
	}

	// 2) 三级回退（对齐 L893-900）
	// 审查修复 T-06：env 非法值时 Python float() ValueError 直接炸装配
	// （fail-fast）；Go 静默保持默认但补 Warn 日志保证可观测。
	interval := 60.0
	if v := os.Getenv("HEARTBEAT_INTERVAL"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			interval = f
		} else {
			logger.Warn(logComponent).
				Str("env", "HEARTBEAT_INTERVAL").
				Str("value", v).
				Msg("invalid HEARTBEAT_INTERVAL, fallback to default")
		}
	} else if cfgEvery != nil {
		// 偏差⑧：Python float(str(cfg_every)) 字符串中转；Go 数值直转
		if f, ok := cfgEvery.(float64); ok {
			interval = f
		} else if i, ok := cfgEvery.(int); ok {
			interval = float64(i)
		} else if s, ok := cfgEvery.(string); ok {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				interval = f
			}
		}
	}
	var timeout *float64
	if v := os.Getenv("HEARTBEAT_TIMEOUT"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			timeout = &f
		} else {
			// 审查修复 T-06：同 HEARTBEAT_INTERVAL，非法值补 Warn
			logger.Warn(logComponent).
				Str("env", "HEARTBEAT_TIMEOUT").
				Str("value", v).
				Msg("invalid HEARTBEAT_TIMEOUT, ignored")
		}
	}
	// 审查修复 S-05：cfgTarget != nil 即赋值（含空串）——对齐 Python
	// or-chain（str(cfg_target) if cfg_target is not None else "web"）。
	// 原实现 s != "" 拦截空串回退默认 "web"，把 config 显式 target: ""
	// 禁用 relay 的合法配置反转为向 web 通道回传心跳；空串经下游
	// tick falsy 判断不回传，终效与 Python 一致。
	relayChannel := "web"
	if v := os.Getenv("HEARTBEAT_RELAY_CHANNEL_ID"); v != "" {
		relayChannel = v
	} else if cfgTarget != nil {
		relayChannel = fmt.Sprint(cfgTarget)
	}
	var activeHours map[string]any
	if ah, ok := cfgActiveHours.(map[string]any); ok {
		activeHours = ah
	}

	// 3) 构造服务（对齐 L902-912）
	hbConfig := &gwheartbeat.HeartbeatConfig{
		IntervalSeconds: interval,
		TimeoutSeconds:  timeout,
		ChannelID:       gwheartbeat.HeartbeatChannelID,
		RelayChannelID:  &relayChannel,
		ActiveHours:     activeHours,
	}
	s.heartbeatService = gwheartbeat.NewGatewayHeartbeatService(agentClient, hbConfig, msgHandler, nil)

	// 步骤4.7：IM Pipeline 装配（11.12，对齐 Python app_gateway.py L851-856）
	// Python: start_forwarding 之后、cron 装配之前：
	//     im_inbound = IMInboundPipeline()
	//     im_outbound = IMOutboundPipeline()
	//     message_handler.set_inbound_pipeline(im_inbound)
	//     message_handler.set_outbound_pipeline(im_outbound)
	// 适配器注册留 11.16 飞书 / 11.21 企微（Python L1279/1355/1568 通道装配处）；
	// 本期零适配器运行：管线全放行，Web 通道行为零变化。
	s.imInbound = impipeline.NewIMInboundPipeline(nil, nil)
	s.imOutbound = impipeline.NewIMOutboundPipeline()
	msgHandler.SetInboundPipeline(s.imInbound)
	// config 回调：与 Python set_outbound_pipeline 内 get_config_raw/update_channel_in_config
	// 等价——Go 侧直接读全局注册的 config（getConfigSnapshot 语义），无独立模块函数可引
	msgHandler.SetOutboundPipeline(s.imOutbound, makeConfigRawReader(cfg), nil)

	// 11.10 已回填：cronbridge 全局注入（对齐 Python MessageHandler.get_instance() 单例语义）
	// 单进程形态下 AgentServer 侧 bridge 惰性构造 CronTools 时消费这些全局注入：
	// - wake 发布器：MessageHandler.PublishUserMessagesNowait 隐式满足 UserMessagePublisher
	// - config 读取器：pushToTargets 渠道元数据路由用（对齐 Python get_config_raw）
	// - agent 客户端：内嵌调度器 standalone fallback 用（对齐 Python AgentServerClient）
	// E2A push 通道由 AgentServer 侧注入（agent_server.go SetGlobalGatewayPushFunc(s.SendPush)）
	cronbridge.SetGlobalUserPublisher(msgHandler)
	cronbridge.SetGlobalAgentClient(agentClient)
	cronbridge.SetGlobalConfigLoader(func() map[string]any {
		if cfg == nil {
			return nil
		}
		data, err := cfg.Raw()
		if err != nil {
			return nil
		}
		return data
	})

	// 步骤4.8：A2A 入站通道装配（11.26，对齐 Python app_gateway.py L1071-1124）
	// env 解析 → 建通道 → 注册进 ChannelManager；实际监听在 Start 内后台启动
	// Python: channel_manager.register_channel(a2a_channel)
	//         + asyncio.create_task(a2a_channel.start())
	s.a2aChannel = gwa2a.NewA2AChannel(gwa2a.ConfigFromEnv(os.Getenv))
	channelMgr.RegisterChannel(s.a2aChannel)

	// 步骤5：注册 Web RPC handlers + onConnect 钩子（对齐 Python _register_web_handlers(bind)）
	// AgentClient 通过 BindParams 闭包捕获，不直接设到 WebChannel
	// CryptoProvider 生产不注入（传 nil）：handler 每次请求经 resolveCrypto 查全局，
	// 对齐 Python ExtensionRegistry.get_instance().get_crypto_provider() 逐请求取
	// （app_web_handlers.py L612/L696/L858）——避免装配期快照在扩展热加载后陈旧。
	// BindParams 注入通道仅测试使用（T-03，对齐设计文档 §七"生产不注入"）。
	// 审查修复 T-11：补注入 MessageHandler——connection.ack 走
	// publish_robot_messages 过出站管线（对齐 Python _on_connect L592-596
	// 优先路径），失败 fallback channel.Send。mh.PublishRobotMessages 无
	// error 返回（channel 满丢弃 Warn，对齐 Python 非阻塞语义）——包装
	// 适配 web.MessageHandler 接口（ctx 忽略：底层非阻塞无取消面）。
	web.RegisterWebHandlers(&web.WebHandlersBindParams{
		Channel:        wc,
		AgentClient:    agentClient,
		ChannelManager: channelMgr,
		OnConfigSaved:  onConfigSavedCb,
		MessageHandler: ackMessagePublisher{mh: msgHandler},
		// CryptoProvider 生产不注入（传 nil）：handler 每次请求经 resolveCrypto 查全局
		CryptoProvider:   nil,
		CronController:   cronController,     // 11.10 注入：8 个 cron.job.* 端点
		HeartbeatService: s.heartbeatService, // 11.11 注入：heartbeat.get_conf/set_conf/get_path
	})

	// 组装路由
	s.setupRouter()

	return s, nil
}

// ListenErr 返回 Web WS 服务器的监听错误通道（未启动时返回 nil）。
// 供集成测试判断 Start 是否真的绑定成功：Start 非阻塞，端口被占用时
// 它仍返回 nil，错误只会走 gwServer 的 listenErr 通道。
func (s *AppGatewayServer) ListenErr() <-chan error {
	s.gwServerMu.RLock()
	defer s.gwServerMu.RUnlock()
	if s.gwServer == nil {
		return nil
	}
	return s.gwServer.ListenErr()
}

// RequestHandler 返回 HTTP 面处理链：埋点就绪时经 otelhttp 提取 traceparent
// 续调用方 trace（22.1，偏差 D-2），未就绪时直通。Start 与测试共用此构造。
// Python: build_http_app 的 FastAPI 入站埋点（agent_http_routes.py:105）。
func (s *AppGatewayServer) RequestHandler() http.Handler {
	return otelcommon.HTTPHandler(s.router, "gateway")
}

// Start 启动 Gateway 服务器。
// 注册 WebChannel、启动 MessageHandler 转发循环、启动 HTTP 服务器。
func (s *AppGatewayServer) Start(ctx context.Context) error {
	// 11.12 已回填：IM Pipeline 装配在 NewAppGatewayServer 步骤4.7（管线为纯
	// 预处理器，无启动/停止生命周期；Python L851-856 也仅构造+注入）

	// 11.10 已回填：启动 cron 调度器（对齐 Python L1615 await cron_scheduler.start()）
	if s.cronScheduler != nil {
		if err := s.cronScheduler.Start(ctx); err != nil {
			logger.Error(logComponent).Err(err).Msg("failed to start cron scheduler")
		}
	}

	// 11.11 已回填：启动心跳服务（对齐 Python L913 await heartbeat_service.start()）
	if s.heartbeatService != nil {
		if err := s.heartbeatService.Start(ctx); err != nil {
			logger.Error(logComponent).Err(err).Msg("failed to start heartbeat service")
		}
	}

	// WebChannel 已通过 RegisterChannelWithInbound 注册（对齐 Python register_channel_with_inbound）

	if err := s.webChannel.Start(ctx); err != nil {
		return err
	}

	// 11.26：后台启动 A2A 通道（对齐 Python asyncio.create_task(a2a_channel.start())，
	// 启动失败只记日志不阻塞主流程，对齐 Python _on_a2a_task_done L1111-1124）
	if s.a2aChannel != nil {
		ch := s.a2aChannel
		go func() {
			if err := ch.Start(ctx); err != nil {
				logger.Error(logComponent).
					Err(err).
					Str("channel_id", ch.ChannelID()).
					Msg("A2A channel failed to start")
			}
		}()
	}

	// 启动 AgentClient 接收循环（对齐 Python connect 启动 _message_receiver_loop）
	// 使用 connectWithRetry 带重试连接，对齐 Python _connect_with_retry
	if s.agentClient != nil {
		maxRetries := 20
		if v := os.Getenv("AGENT_CONNECT_RETRY"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				maxRetries = n
			}
		}
		retryInterval := 3 * time.Second
		if v := os.Getenv("AGENT_CONNECT_RETRY_INTERVAL"); v != "" {
			if d, err := strconv.ParseFloat(v, 64); err == nil && d > 0 {
				retryInterval = time.Duration(d * float64(time.Second))
			}
		}
		if err := connectWithRetry(ctx, s.agentClient, maxRetries, retryInterval); err != nil {
			logger.Error(logComponent).
				Err(err).
				Msg("failed to connect to AgentServer")
			return err
		}
	}

	// 启动 MessageHandler 转发循环
	if s.msgHandler != nil {
		if err := s.msgHandler.StartForwarding(ctx); err != nil {
			logger.Error(logComponent).
				Err(err).
				Msg("failed to start MessageHandler forward loop")
		}
	}

	// 启动出站派发循环（对齐 Python channel_manager.start_dispatch()）
	if s.channelMgr != nil {
		if err := s.channelMgr.StartDispatch(ctx); err != nil {
			logger.Error(logComponent).
				Err(err).
				Msg("failed to start ChannelManager outbound dispatch loop")
		}
	}

	// ── 11.9：GatewayServer 多路由 WS 入站链装配（对齐 Python L1032-1069）──
	s.inboundServer = NewInboundGatewayServer(func(ctx context.Context, msg *schema.Message) {
		NormalizeAndForwardMessage(msg, s.channelMgr)
	})
	if err := s.inboundServer.Start(ctx); err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to start inbound gateway server")
	}

	gwCfg := NewGatewayServerConfig()
	if v := os.Getenv("UAPCLAW_GATEWAY_HOST"); v != "" {
		gwCfg.Host = v
	}
	if v := os.Getenv("UAPCLAW_GATEWAY_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			gwCfg.Port = p
		}
	}
	// ── 路由 binding 工厂链（对齐 Python L1037-1062 route_bindings + _build_route_config_map）──
	// 顺序与 Python 一致：/acp 在前、/tui 在后。/tui 的 13 个本地 handler（5 chat/history + 3 会话项目代理 + 5 memory）由 Install
	// 回调在 server 构造后注册（对齐 build_cli_route_binding 的 install）；
	// 剩余纯本地 handler 完整范围（config.*/session.list/cron.* 等）待 11.15 补齐（memory.* 已对齐）。
	var routeBindings []*routing.RouteBinding
	routeBindings = append(routeBindings, BuildACPRouteBinding("/acp", "acp"))
	if s.msgHandler != nil {
		routeBindings = append(routeBindings,
			tui.BuildRouteBinding(tui.RouteParams{
				MessageHandler: s.msgHandler,
				AgentClient:    s.agentClient,
			}))
	}
	gwCfg.Routes = BuildRouteConfigMap(routeBindings)
	s.gwServerMu.Lock()
	s.gwServer = NewGatewayServer(gwCfg)
	gwServer := s.gwServer
	s.gwServerMu.Unlock()

	// ACP 桥构造 + 注入（对齐 Python GatewayServer.__init__ L256-262 + L281-287
	// _dispatch_on_message → _on_message_cb = acp_inbound_server.handle_message；
	// Go 装配分离：SetAcpBridge + InstallDefaultAcpHooks，偏差 §9-10）
	acpBridge := NewAcpGatewayBridge(
		func(ctx context.Context, msg *schema.Message) error {
			if gwServer.onMessageCb == nil {
				return nil
			}
			return gwServer.onMessageCb(ctx, msg)
		},
		WithBindSessionClient(func(sessionID string, ws *websocket.Conn) {
			// 对齐 Python _bind_acp_session_client (L289-292)
			gwServer.clientsMu.Lock()
			gwServer.sessionToClient[[2]string{"acp", sessionID}] = ws
			gwServer.clientsMu.Unlock()
		}))
	gwServer.SetAcpBridge(acpBridge)
	gwServer.InstallDefaultAcpHooks()

	// 对齐 Python L1064-1068：for binding in route_bindings
	//   register_external_channel(route_config.channel_id, gateway_server)
	//   if binding.install is not None: binding.install(gateway_server)
	for _, binding := range routeBindings {
		routeConfig := gwCfg.Routes[binding.Path]
		if routeConfig == nil {
			continue
		}
		s.channelMgr.RegisterExternalChannel(routeConfig.ChannelID, gwServer)
		if binding.Install != nil {
			binding.Install(gwServer)
		}
	}

	// 对齐 Python L1069：gateway_server.on_message(acp_inbound_server.handle_message)
	gwServer.OnMessage(s.inboundServer.HandleMessage)

	if err := gwServer.Start(ctx); err != nil {
		logger.Error(logComponent).Err(err).Msg("failed to start GatewayServer (19001)")
	}

	// 启动 HTTP 服务器
	// 对齐 Python app_web.py:2729：ThreadingHTTPServer 构造即同步 bind+listen，
	// 监听就绪先于任何"已启动"提示，不存在"猜启动"窗口（原实现 goroutine 内
	// ListenAndServe + 固定 100ms 等待，Windows 冷启动 bind 慢时浏览器先到、
	// 页面拒绝连接数秒——本修复改为先同步 net.Listen 再异步 Serve）。
	addr := s.webChannel.Addr()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("addr", addr).
			Msg("failed to bind AppGatewayServer HTTP listener")
		return fmt.Errorf("绑定 HTTP 监听地址 %s 失败: %w", addr, err)
	}
	s.httpServer = &http.Server{
		Handler: s.RequestHandler(),
	}

	logger.Info(logComponent).
		Str("addr", addr).
		Msg("AppGatewayServer HTTP starting")

	// 监听已就绪，Serve 在 goroutine 中运行；Stop 经 Shutdown 关闭
	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	logger.Info(logComponent).
		Str("addr", addr).
		Msg("AppGatewayServer started")
	return nil
}

// GetGatewayServer 返回多路由 WS 服务器（装配前为 nil）。
// [Go 扩展] 并发安全的装配观测点：Start 内装配完成后可读（测试/诊断用；
// Python 无对应物——gwServer 在 run() 局部变量内）。
func (s *AppGatewayServer) GetGatewayServer() *GatewayServer {
	s.gwServerMu.RLock()
	defer s.gwServerMu.RUnlock()
	return s.gwServer
}

// Addr 返回 Web 通道监听地址（host:port），用于启动提示与诊断。
// [Go 扩展] 供 CLI 打印"界面地址"并自动打开浏览器（Python 在 run() 内直接拼接）。
func (s *AppGatewayServer) Addr() string {
	if s.webChannel == nil {
		return ""
	}
	return s.webChannel.Addr()
}

// Stop 优雅关闭 Gateway 服务器。
// 停止顺序：GatewayServer(19001) → InboundGatewayServer → WebChannel → MessageHandler → Transport → HTTP Server → CronScheduler。
func (s *AppGatewayServer) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	// 11.10 已回填：停止 cron 调度器（对齐 Python L1736 await cron_scheduler.stop()）
	if s.cronScheduler != nil {
		s.cronScheduler.Stop()
	}

	// 停 19001 多路由 WS 服务器（先于 WebChannel，对齐 Python 停机逆序）
	s.gwServerMu.RLock()
	gwServer := s.gwServer
	s.gwServerMu.RUnlock()
	if gwServer != nil {
		if err := gwServer.Stop(); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to stop GatewayServer")
		}
	}
	if s.inboundServer != nil {
		s.inboundServer.Stop()
	}

	// 11.26：停止 A2A 通道并注销（对齐 Python L1651-1652
	// await a2a_channel.stop() + unregister_channel）
	// S-04：A2A 与 WebChannel 各用独立超时 ctx。原实现共用同一个 5s ctx，
	// A2A 一旦吃满预算，WebChannel 拿到的就是已过期 ctx，优雅停机退化为强制关闭。
	if s.a2aChannel != nil {
		a2aCtx, a2aCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		if err := s.a2aChannel.Stop(a2aCtx); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to stop A2A channel")
		}
		a2aCancel()
		if s.channelMgr != nil {
			s.channelMgr.UnregisterChannel(s.a2aChannel.ChannelID())
		}
	}

	// 关闭 WebChannel（独立 ctx，不受 A2A 停机耗时影响）
	webCtx, webCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	if err := s.webChannel.Stop(webCtx); err != nil {
		logger.Error(logComponent).
			Err(err).
			Msg("failed to close WebChannel")
	}
	webCancel()

	// 停止出站派发循环（对齐 Python channel_manager.stop_dispatch()）
	if s.channelMgr != nil {
		if err := s.channelMgr.StopDispatch(); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("failed to stop ChannelManager outbound dispatch loop")
		}
	}

	// 11.11 已回填：停止心跳服务（对齐 Python L1738 await heartbeat_service.stop()）
	if s.heartbeatService != nil {
		s.heartbeatService.Stop()
	}

	// 停止 MessageHandler
	if s.msgHandler != nil {
		if err := s.msgHandler.StopForwarding(); err != nil {
			logger.Error(logComponent).
				Err(err).
				Msg("failed to stop MessageHandler")
		}
	}

	// 断开 AgentClient
	if s.agentClient != nil {
		s.agentClient.Disconnect()
	}

	// 关闭 HTTP 服务器
	if s.httpServer != nil {
		if err := s.httpServer.Shutdown(ctx); err != nil {
			logger.Error(logComponent).
				Err(err).
				Msg("failed to shutdown HTTP server")
			return err
		}
	}

	logger.Info(logComponent).Msg("AppGatewayServer stopped")
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// makeConfigRawReader 构造 config 原始数据读取回调（对齐 Python get_config_raw：
// 读全局 config 返回原始 map；未注册/读失败返回 nil）。
func makeConfigRawReader(cfg *config.Config) func() map[string]any {
	return func() map[string]any {
		if cfg == nil {
			return nil
		}
		data, err := cfg.Raw()
		if err != nil {
			return nil
		}
		return data
	}
}

// setupRouter 组装 chi 路由。
// 路由布局：
//   - GET /ws → WebSocket 端点
//   - /file-api/* → 文件操作 API
//   - /* → 前端静态文件（SPA fallback）
func (s *AppGatewayServer) setupRouter() {
	r := chi.NewRouter()

	// 中间件
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(zerologMiddleware)

	// WebSocket 路由
	r.Get("/ws", s.webChannel.HandleWebSocket)
	// /ws/git：Git diff 订阅与 turn 改动专用长连（27.6，Python /ws/git 路径分发）
	r.Get("/ws/git", s.webChannel.HandleGitWebSocket)

	// /api/v1 HTTP 面：CORE + mapped 表路由（27-A B2；与 /ws 同端口同进程，
	// 对齐 Python uvicorn 同端口承载）。
	web.RegisterWebHTTPAPIRoutes(r, s.webChannel)

	// 文件 API 与静态资源：实现位于 channels/web（对齐 Python channels/web/app_web.py），
	// 本层只做挂载，保持单进程单端口。
	// 下载链 AgentClient 注入（verified-asset 分块 E2A 中转，对齐 Python
	// attach_container_file_routes 的 AgentOSRouterClient 装配缝）。
	webapp.SetFileDownloadAgentClient(s.agentClient)
	r.Mount("/file-api", webapp.FileAPIRouter())

	// 静态文件（SPA fallback）
	r.HandleFunc("/*", webapp.SPAHandler().ServeHTTP)

	s.router = r
}

// zerologMiddleware zerolog 请求日志中间件。
func zerologMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

		next.ServeHTTP(ww, r)

		duration := time.Since(start)
		logger.Info(logComponent).
			Str("method", r.Method).
			Str("path", r.URL.Path).
			Int("status", ww.Status()).
			Dur("duration", duration).
			Msg("HTTP request")
	})
}

// connectWithRetry 带重试的连接逻辑，对齐 Python _connect_with_retry。
// 循环 maxRetries 次，每次调用 client.Connect(ctx)：
//   - 成功则 return nil
//   - 失败则 Warn 日志 + time.Sleep(retryInterval)
//   - 超过最大次数则 Error 日志 + return 最后一次 error
func connectWithRetry(ctx context.Context, client *routing.AgentClient, maxRetries int, retryInterval time.Duration) error {
	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		if err := client.Connect(ctx); err != nil {
			lastErr = err
			if attempt >= maxRetries {
				logger.Error(logComponent).
					Err(err).
					Int("attempt", attempt).
					Int("max_retries", maxRetries).
					Msg("failed to connect to AgentServer, max retries reached")
				return lastErr
			}
			logger.Warn(logComponent).
				Err(err).
				Int("attempt", attempt).
				Int("max_retries", maxRetries).
				Dur("retry_interval", retryInterval).
				Msg("failed to connect to AgentServer, retrying")
			time.Sleep(retryInterval)
			continue
		}
		logger.Info(logComponent).
			Int("attempt", attempt).
			Msg("connected to AgentServer")
		return nil
	}
	return lastErr
}

// defaultHost 返回 Web 通道的默认监听地址。
// 优先级：命令行 --host（由 cmd 层写入环境变量）> 环境变量 UAPCLAW_WEB_HOST > 默认 0.0.0.0
// Python: args.host or os.getenv("WEB_HOST", "127.0.0.1")（app_gateway.py:1807）；
// host 默认 0.0.0.0（2026-11-27 用户裁决：出厂即局域网可访问，有意偏离 Python 的 127.0.0.1）。
func defaultHost() string {
	if v := os.Getenv("UAPCLAW_WEB_HOST"); v != "" {
		return v
	}
	return "0.0.0.0"
}

// defaultPort 返回 Web 通道的默认监听端口。
// 优先级：命令行 --port（由 cmd 层写入环境变量）> 环境变量 UAPCLAW_WEB_PORT > 默认 19000
// Python: args.port or int(os.getenv("WEB_PORT", "19000"))（app_gateway.py:1808）
func defaultPort() int {
	if v := os.Getenv("UAPCLAW_WEB_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			return p
		}
	}
	return 19000
}
