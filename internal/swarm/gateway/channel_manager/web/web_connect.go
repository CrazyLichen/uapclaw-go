package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/wsorigin"
	"github.com/uapclaw/uapclaw-go/internal/common/wswrite"
	cm "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// WebChannelConfig Web 通道配置。
// Python: WebChannelConfig 中各字段和默认值。
type WebChannelConfig struct {
	// Enabled 是否启用
	Enabled bool
	// Host 监听地址，默认 "0.0.0.0"（用户裁决偏离 Python 默认 127.0.0.1）
	Host string
	// Port 监听端口，默认 19000
	Port int
	// Path WS 路径，默认 "/ws"
	Path string
	// AllowFrom Origin 白名单
	AllowFrom []string
}

// WebChannel Web 通道，实现 BaseChannel 接口。
// 管理 WebSocket 连接生命周期、RPC 请求分发和事件推送。
// Python: jiuwenswarm/gateway/channel_manager/web/web_connect.py (WebChannel)
type WebChannel struct {
	// config 通道配置
	config WebChannelConfig
	// clients 活跃 WebSocket 连接集合
	clients map[*websocket.Conn]bool
	// clientsMu 保护 clients 的并发访问
	clientsMu sync.RWMutex
	// methodHandlers RPC 方法注册表（对齐 Python WebChannel._method_handlers）
	methodHandlers map[string]methodHandler
	// lifecycleRegistry lifecycle 注册面（watch 触发点用；未注册时 nil）
	lifecycleRegistry *lifecycleHandlerRegistry
	// localOnlyMethods 仅本地处理、不转发 Agent 的方法集（对齐 _local_only_methods）
	localOnlyMethods map[string]bool
	// methodsMu 保护 methodHandlers / localOnlyMethods
	methodsMu sync.RWMutex
	// upgrader gorilla WebSocket 升级器实例
	upgrader websocket.Upgrader
	// running 是否正在运行
	running bool
	// runningMu 保护 running 的并发访问
	runningMu sync.RWMutex
	// onMessageCb 入站消息回调（返回 true 表示已处理，短路后续 handler）
	onMessageCb func(*schema.Message) bool
	// onConfigSavedCb 配置保存回调
	onConfigSavedCb OnConfigSavedFunc
	// channelMgr 通道管理器（fallback 路由用）
	channelMgr *cm.ChannelManager
	// connectHooks 连接建立钩子列表
	connectHooks []ConnectHook
	// connectHooksMu 保护 connectHooks 的并发访问
	connectHooksMu sync.RWMutex
	// delivery HTTP 请求级 outbound 注册表（Agent 回复路由）。
	// Python: WebChannel.__init__ self.delivery = WebDeliveryRegistry()（web_connect.py:259）。
	delivery *webDeliveryRegistry
	// connSessions 连接内出现过的 session 集合（断连时清理 kb 在途上传，30.5 ②+①）
	connSessions map[*websocket.Conn]map[string]struct{}
	// connSessionsMu 保护 connSessions
	connSessionsMu sync.Mutex
	// kbUploadSessions sid → 在途 kb 上传 upload_id 集合（断连自动 cancel，30.5 ②+①）
	kbUploadSessions map[string]map[string]struct{}
	// kbUploadMu 保护 kbUploadSessions
	kbUploadMu sync.Mutex
	// kbUploadAC kb 上传 cancel 转发用的 AgentClient（registerKBFileProxies 注入）
	kbUploadAC *routing.AgentClient
	// trajectoryMu 保护 trajectoryUpdates
	trajectoryMu sync.Mutex
	// trajectoryUpdates 待合并下发的轨迹提示（27.3 回填）
	trajectoryUpdates map[trajectoryUpdateKey]CommittedTraceUpdate
	// trajectoryWake 唤醒 drain 立即 flush
	trajectoryWake chan struct{}
	// trajectoryStop 停止 drain
	trajectoryStop chan struct{}
	// agentClient AgentServer 客户端（/ws/git 首次快照经 E2A 拉 diff 状态用）
	// Python: WebChannel.agent_client
	agentClient *routing.AgentClient
	// gitWatcherRegistry /ws/git watcher 注册表（nil 时 /ws/git 以 1011 关闭连接）
	// Python: WebChannel.git_watcher_registry
	gitWatcherRegistry gitWatcherRegistry
	// sessionBusy session_id → 是否处理中（对齐 Python _session_busy，供 /ws/git 写操作校验）
	sessionBusy map[string]bool
	// expertProcessingRequests session_id → 专家请求集合（对齐 _expert_processing_requests）
	expertProcessingRequests map[string]map[gitExpertRequestKey]struct{}
	// sessionBusyMu 保护 sessionBusy / expertProcessingRequests
	sessionBusyMu sync.Mutex
}

// gitExpertRequestKey 专家请求身份（team_id + request_id）。
// Python: _expert_processing_requests 集合元素 (team_id, request_id)
type gitExpertRequestKey struct {
	// TeamID 团队标识
	TeamID string
	// RequestID 请求标识
	RequestID string
}

// wsSender 一帧写出的目标。
// 偏差（规则 9.6）：Python 靠 duck typing 直接把 ws 对象传给 handler（调 ws.send_text）；
// Go 需要静态类型，故用只含 WriteJSON 的窄接口等价该形参。生产实现是帧收集器，
// 测试用 fake 记录帧。
type wsSender interface {
	// WriteJSON 写出一帧
	WriteJSON(v any) error
}

// frameCollector 收集 handler 写出的帧，供调用方统一写回连接。
type frameCollector struct {
	// frames 已收集的帧
	frames []map[string]any
}

// WriteJSON 收集一帧（实现 wsSender）。
func (c *frameCollector) WriteJSON(v any) error {
	frame, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("帧必须是 map[string]any，收到 %T", v)
	}
	c.frames = append(c.frames, frame)
	return nil
}

// registerMethod 注册 req method 处理器。
// Python: WebChannel.register_method (web_connect.py:371-382)。
func (wc *WebChannel) registerMethod(method string, handler methodHandler, localOnly bool) {
	wc.methodsMu.Lock()
	defer wc.methodsMu.Unlock()
	wc.methodHandlers[method] = handler
	if localOnly {
		wc.localOnlyMethods[method] = true
	}
}

// unregisterMethod 移除方法及其 localOnly 标记。
// Python: WebChannel.unregister_method (web_connect.py:384-387)。
func (wc *WebChannel) unregisterMethod(method string) {
	wc.methodsMu.Lock()
	defer wc.methodsMu.Unlock()
	delete(wc.methodHandlers, method)
	delete(wc.localOnlyMethods, method)
}

// invokeMethodHandler 调用方法处理器，返回 handler 是否已应答。
// Python: WebChannel._invoke_method_handler (web_connect.py:624-678)：
// handler 抛异常时记录诊断日志、回 INTERNAL_ERROR 帧并返回 False
// （调用方据此决定不再转发/不再重复调用）；正常返回 True。
func (wc *WebChannel) invokeMethodHandler(ws wsSender, handler methodHandler, method, reqID string, params map[string]any, sessionID string) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error(logComponent).
				Str("method", method).
				Str("id", reqID).
				Str("session_id", sessionID).
				Str("panic", fmt.Sprintf("%v", r)).
				Msg("WebChannel method handler error")
			wc.sendResponse(ws, reqID, false, nil, fmt.Sprintf("handler error: %v", r), WsErrInternalError)
			ok = false
		}
	}()
	handler(ws, reqID, params, sessionID)
	return true
}

// ──────────────────────────── 枚举 ────────────────────────────
// methodHandler RPC 方法处理器签名。
// Python: app_web_handlers.py handler 签名 `(ws, req_id, params, session_id)`；
// 响应由 handler 内部经 sendResponse 直接下发（部分方法多帧）。
type methodHandler func(ws wsSender, reqID string, params map[string]any, sessionID string)

// ConnectHook 连接建立钩子函数。
// Python: WebChannel._connect_hooks 中的 ConnectHook 签名。
type ConnectHook func(conn *websocket.Conn) error

// ──────────────────────────── 常量 ────────────────────────────
const (
	// defaultWebHost 默认监听地址（用户裁决偏离 Python 默认 127.0.0.1）
	defaultWebHost = "0.0.0.0"
	// defaultWebPort 默认监听端口
	defaultWebPort = 19000
	// defaultWSPath 默认 WebSocket 路径
	defaultWSPath = "/ws"
	// webWSMaxMessageBytes 浏览器↔Gateway 腿 WebSocket 帧上限（150MiB）。
	// Python: gateway/common/ws_limits.py WEB_WS_MAX_MESSAGE_BYTES = 150MiB
	// （放宽以承载 document.persist 100MiB 文档 base64≈133MiB；27.8 批修正：
	// 原 8MiB 是内部腿 AGENT_WS_MAX_MESSAGE_BYTES 的值，误用于浏览器腿会把
	// 合规大图/大文档拒帧）。
	webWSMaxMessageBytes = 150 * 1024 * 1024
	// protocolVersion 帧协议版本
	protocolVersion = "1.0"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// handlerBeforeCallbackMethods 需在回调转发之前先执行本地 handler 的方法集。
// Python: _HANDLER_BEFORE_CALLBACK_METHODS = frozenset({ReqMethod.CHAT_SEND.value})
// （web_connect.py:101）。chat.send 的 ack 必须先于 AgentServer 事件写出。
var handlerBeforeCallbackMethods = map[string]bool{
	"chat.send": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewWebChannel 创建 Web 通道实例。
// 初始化方法注册表、WebSocket Upgrader 和连接管理。
// onMessage 通过 RegisterChannelWithInbound 设置，构造时不注入。
// Python: WebChannel.__init__ + _register_web_handlers(bind)。
func NewWebChannel(cfg WebChannelConfig, channelMgr *cm.ChannelManager, onConfigSaved OnConfigSavedFunc) *WebChannel {
	// 填充默认值
	if cfg.Host == "" {
		cfg.Host = defaultWebHost
	}
	if cfg.Port == 0 {
		cfg.Port = defaultWebPort
	}
	if cfg.Path == "" {
		cfg.Path = defaultWSPath
	}

	wc := &WebChannel{
		config:   cfg,
		clients:  make(map[*websocket.Conn]bool),
		delivery: newWebDeliveryRegistry(),
		upgrader: websocket.Upgrader{
			CheckOrigin: wsorigin.GorillaCheckOrigin(),
		},
		onConfigSavedCb:          onConfigSaved,
		channelMgr:               channelMgr,
		methodHandlers:           make(map[string]methodHandler),
		localOnlyMethods:         make(map[string]bool),
		connSessions:             make(map[*websocket.Conn]map[string]struct{}),
		kbUploadSessions:         make(map[string]map[string]struct{}),
		sessionBusy:              make(map[string]bool),
		expertProcessingRequests: make(map[string]map[gitExpertRequestKey]struct{}),
	}
	wc.startTrajectoryUpdateDrain()

	return wc
}

// HandleWebSocket 处理 WebSocket 连接。
// 升级 HTTP 连接为 WebSocket，触发 onConnect 钩子，进入消息读取循环。
// Python: WebChannel._connection_handler 逻辑。
func (wc *WebChannel) HandleWebSocket(w http.ResponseWriter, r *http.Request) {
	// 路径分发（对齐 Python _connection_handler）：/ws/git → GitDiffWebSocketHandler。
	if r.URL.Path == "/ws/git" {
		wc.handleGitWSConnection(w, r)
		return
	}
	// path 校验（对齐 Python _connection_handler 中 URL path 检查）
	if r.URL.Path != wc.config.Path {
		http.Error(w, fmt.Sprintf("unsupported path: %s", r.URL.Path), http.StatusNotFound)
		return
	}

	// 解析 query 参数
	query := r.URL.Query()

	conn, err := wc.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Msg("WebSocket upgrade failed")
		return
	}

	// 设置消息大小限制
	conn.SetReadLimit(webWSMaxMessageBytes)

	// 加入连接集合（同时登记进程级写锁：读循环线程的 res 帧与派发线程的
	// 广播/定向出站会并发写同一连接，gorilla WriteMessage 非并发安全）
	wc.clientsMu.Lock()
	wc.clients[conn] = true
	wc.clientsMu.Unlock()
	wswrite.Register(conn)

	logger.Info(logComponent).
		Str("event_type", "ws_connected").
		Str("remote_addr", conn.RemoteAddr().String()).
		Int("total_clients", wc.clientCount()).
		Msg("WebSocket client connected")

	// 触发 onConnect 钩子（对齐 Python _connection_handler 中 _connect_hooks 遍历）
	wc.connectHooksMu.RLock()
	hooks := make([]ConnectHook, len(wc.connectHooks))
	copy(hooks, wc.connectHooks)
	wc.connectHooksMu.RUnlock()
	for _, hook := range hooks {
		if err := hook(conn); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("onConnect hook execution failed")
		}
	}

	// 生成默认 session_id（对齐 Python _handle_raw_message 中的 _make_session_id）
	defaultSessionID := MakeSessionID()

	// 消息读取循环
	defer func() {
		// 连接断开：从集合移除
		wc.clientsMu.Lock()
		delete(wc.clients, conn)
		wc.clientsMu.Unlock()
		wswrite.Unregister(conn)
		_ = conn.Close()

		logger.Info(logComponent).
			Str("event_type", "ws_disconnected").
			Str("remote_addr", conn.RemoteAddr().String()).
			Int("total_clients", wc.clientCount()).
			Msg("WebSocket client disconnected")

		// 断连清理：取消该连接各 session 的在途 kb 上传（30.5 ②+①）
		wc.cleanupKBUploadsOnDisconnect(conn)
		// 27.3 回填：清理会话→连接反向索引，避免向已断开连接投递定向事件
		wc.connSessionsMu.Lock()
		delete(wc.connSessions, conn)
		wc.connSessionsMu.Unlock()
	}()

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				logger.Warn(logComponent).
					Err(err).
					Msg("WebSocket read error")
			}
			return
		}

		// 解析请求帧（对齐 Python: data = json.loads(...)，全程 dict，无帧结构体）
		var data map[string]any
		if err := json.Unmarshal(message, &data); err != nil {
			wc.writeError(conn, "", "JSON 解码失败: "+err.Error(), WsErrBadRequest)
			continue
		}

		// 校验帧：type 必须是 req，id 与 method 必须是非空字符串
		reqID, _ := data["id"].(string)
		method, _ := data["method"].(string)
		if data["type"] != "req" || reqID == "" || method == "" {
			wc.writeError(conn, reqID, "invalid request", WsErrBadRequest)
			continue
		}

		// 解析 params
		params, _ := data["params"].(map[string]any)
		if params == nil {
			params = make(map[string]any)
		}

		// 自动生成 session_id
		sid := defaultSessionID
		if s, ok := params["session_id"].(string); ok && s != "" {
			sid = s
		}
		// 记录连接内 session（断连清理 kb 在途上传用，30.5 ②+①）
		wc.trackConnSession(conn, sid)

		// 处理文件下载（对齐 Python _process_files）
		ctx := context.Background()
		params = processFiles(ctx, params)

		// ─── 两层消息架构（对齐 Python _handle_raw_message:2180-2231）───
		// 上游分发顺序：
		//   ① local_only → 仅本地 handler，不转发
		//   ② handler-before-callback（chat.send）→ 先回 ack 再转发
		//   ③ 回调转发（_on_message_cb，否则 bus.publish_user_messages）
		//   ④ 本地 handler / unknown method
		//
		// 并发分发（卡死修复）：Python 的 handler 是 asyncio 协程，在 await 处
		// 交出事件循环，同连接其它请求照常处理；Go 若在读循环内联执行 handler，
		// 一条慢 RPC（如 models.upsert 触发重载链）即阻塞整个连接——表现为界面
		// 卡死、后台接口无响应。改为每帧一个 goroutine，读循环只负责读帧；
		// 所有写出统一经 wswrite 串行化，无新增竞态。
		isStream, _ := data["is_stream"].(bool)
		go wc.dispatchConnMessage(conn, method, reqID, params, sid, query, isStream)
	}
}

// dispatchConnMessage 单帧分发（原读循环内联体，continue 语义改为 return）。
// Python: _handle_raw_message 的两层分发体（:2180-2231）。
func (wc *WebChannel) dispatchConnMessage(conn *websocket.Conn, method, reqID string,
	params map[string]any, sid string, query map[string][]string, isStream bool) {
	wc.methodsMu.RLock()
	handler, hasHandler := wc.methodHandlers[method]
	localOnly := wc.localOnlyMethods[method]
	wc.methodsMu.RUnlock()

	// ① local_only：不转发，直接本地处理
	if localOnly {
		if !hasHandler {
			wc.writeError(conn, reqID, "unknown method: "+method, WsErrMethodNotFound)
			return
		}
		collector := &frameCollector{}
		wc.invokeMethodHandler(collector, handler, method, reqID, params, sid)
		writeCollectedFrames(conn, collector, method)
		return
	}

	collector := &frameCollector{}
	handlerAlreadyCalled := false

	// ② handler-before-callback：先执行 handler 并立即写出，再转发
	if handlerBeforeCallbackMethods[method] && hasHandler {
		called := wc.invokeMethodHandler(collector, handler, method, reqID, params, sid)
		writeCollectedFrames(conn, collector, method)
		if !called {
			// Python: if not handler_already_called: return
			return
		}
		handlerAlreadyCalled = true
	}

	// ③ 第一层：构建 user_message 并通过 onMessageCb（normAndForward）转发
	handledByCallback := false
	if wc.onMessageCb != nil {
		userMessage := BuildUserMessage(reqID, method, params, sid, query)
		userMessage.IsStream = isStream
		handledByCallback = wc.onMessageCb(userMessage)
	} else if wc.channelMgr != nil {
		// fallback: 对齐 Python self.bus.publish_user_messages
		userMessage := BuildUserMessage(reqID, method, params, sid, query)
		userMessage.IsStream = isStream
		wc.channelMgr.DeliverToMessageHandler(userMessage)
	}

	// Python: if handled_by_callback: return / if handler_already_called: return
	if handledByCallback || handlerAlreadyCalled {
		return
	}

	// ④ 第二层：本地 method handler（handler 自己写帧，对齐上游 send_response/send_event），
	// 用收集器接住再统一写出，天然支持多帧方法。
	if hasHandler {
		wc.invokeMethodHandler(collector, handler, method, reqID, params, sid)
		writeCollectedFrames(conn, collector, method)
		return
	}
	wc.writeError(conn, reqID, "unknown method: "+method, WsErrMethodNotFound)
}

// OnConnect 注册连接建立钩子。
// Python: WebChannel.on_connect(callback)，
// 新客户端接入时依次调用所有已注册的钩子。
func (wc *WebChannel) OnConnect(callback ConnectHook) {
	wc.connectHooksMu.Lock()
	defer wc.connectHooksMu.Unlock()
	wc.connectHooks = append(wc.connectHooks, callback)
}

// Config 返回当前通道配置。
func (wc *WebChannel) Config() any {
	return wc.config
}

// Start 启动 Web 通道。
// 设置 running 标志。HTTP 服务器由 AppGatewayServer 启动。
func (wc *WebChannel) Start(_ context.Context) error {
	wc.runningMu.Lock()
	defer wc.runningMu.Unlock()

	wc.running = true
	logger.Info(logComponent).
		Str("host", wc.config.Host).
		Int("port", wc.config.Port).
		Str("path", wc.config.Path).
		Msg("WebChannel started")
	return nil
}

// Stop 停止 Web 通道，发送 Close 帧后关闭所有客户端连接。
func (wc *WebChannel) Stop(ctx context.Context) error {
	// 27.3 回填：停止轨迹提示合并 drain 并清空待发队列
	wc.stopTrajectoryUpdates()
	wc.runningMu.Lock()
	wc.running = false
	wc.runningMu.Unlock()

	// 关闭全部 HTTP 请求 outbound（对齐 Python web_connect.py:913 delivery.clear()）
	wc.delivery.clear()

	// 发送 WebSocket Close 帧后关闭所有客户端连接
	wc.clientsMu.Lock()
	for conn := range wc.clients {
		// 发送 Close 帧（code=1001 Going Away），尊重 ctx 超时
		done := make(chan struct{})
		go func(c *websocket.Conn) {
			_ = c.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, "shutdown"),
				time.Now().Add(time.Second),
			)
			close(done)
		}(conn)
		select {
		case <-done:
		case <-ctx.Done():
			// ctx 取消，不再等待 Close 帧写入
		}
		_ = conn.Close()
	}
	wc.clients = make(map[*websocket.Conn]bool)
	wc.clientsMu.Unlock()
	wc.connSessionsMu.Lock()
	wc.connSessions = make(map[*websocket.Conn]map[string]struct{})
	wc.connSessionsMu.Unlock()

	logger.Info(logComponent).Msg("WebChannel stopped")
	return nil
}

// Send 向所有客户端广播消息，根据事件类型选择 full-payload 或 pure-text 路由。
// Python: web_connect.py send() (L313-L414)：
//   - msg.type == "res" → 构造 res 帧
//   - 确定事件名（默认 chat.final，优先 msg.EventType，fallback payload.event_type）
//   - full-payload 事件：透传完整 payload
//   - pure-text 事件：提取 content + session_id + role + member_name
//   - interrupt_result 副作用：自动广播 processing_status
func (wc *WebChannel) Send(_ context.Context, msg *schema.Message) error {
	if msg == nil {
		return nil
	}
	// 维护 session busy 映射（对齐 Python send() 入口 _track_session_busy，
	// 先于任何路由分支执行，供 /ws/git 写操作查询）。
	wc.trackSessionBusy(msg)

	// 响应消息：构造完整 res 帧（对齐 Python L319-341）
	if msg.Type == schema.MessageTypeRes {
		var resPayload map[string]any
		if msg.Payload != nil {
			// 浅拷贝，避免修改原始 payload
			resPayload = make(map[string]any, len(msg.Payload))
			for k, v := range msg.Payload {
				resPayload[k] = v
			}
		} else {
			resPayload = make(map[string]any)
		}

		res := map[string]any{"type": "res", "id": msg.ID, "ok": msg.OK, "payload": resPayload}
		if !msg.OK {
			// ok=false 时从 payload 提取 error/code 到顶层
			if errText, ok := resPayload["error"].(string); ok && errText != "" {
				res["error"] = errText
			}
			if codeText, ok := resPayload["code"].(string); ok && codeText != "" {
				res["code"] = codeText
			}
		}
		resData, _ := json.Marshal(res)
		// HTTP 请求级投递：metadata.ws_id 精确寻址，回退 session 桶
		// （Python web_connect.py:1340-1358；WS 广播维持既有行为，D-B2-9）。
		wc.deliverHTTPRes(res, msg.SessionID)
		wc.broadcastRaw(resData)
		return nil
	}

	// 确定事件名
	eventName := determineEventName(msg)

	// 判断是否为 full-payload 事件
	if isFullPayloadEvent(eventName) {
		// full-payload：透传完整 payload
		// 浅拷贝，避免修改原始 msg.Payload（对齐 Python {**msg.payload}）
		payload := make(map[string]any)
		if msg.Payload != nil {
			for k, v := range msg.Payload {
				payload[k] = v
			}
		}
		// 确保 session_id 存在
		if _, ok := payload["session_id"]; !ok {
			payload["session_id"] = msg.SessionID
		}
		wc.deliverHTTPFrames(eventName, payload, msg.SessionID)
		wc.broadcastEvent(eventName, payload)
	} else {
		// pure-text：提取核心字段
		payload := extractPureTextPayload(msg, eventName)
		wc.deliverHTTPFrames(eventName, payload, msg.SessionID)
		wc.broadcastEvent(eventName, payload)
	}

	// interrupt_result 副作用：自动广播 processing_status
	if eventName == string(schema.EventTypeChatInterruptResult) {
		wc.broadcastInterruptSideEffect(msg)
	}

	return nil
}

// OnMessage 注册入站消息回调。
// Python: BaseChannel.on_message，返回 true 表示已处理。
func (wc *WebChannel) OnMessage(callback func(*schema.Message) bool) {
	wc.onMessageCb = callback
}

// IsRunning 返回通道是否正在运行。
func (wc *WebChannel) IsRunning() bool {
	wc.runningMu.RLock()
	defer wc.runningMu.RUnlock()
	return wc.running
}

// ChannelID 返回通道唯一标识。
func (wc *WebChannel) ChannelID() string {
	return "web"
}

// ChannelType 返回通道类型。
func (wc *WebChannel) ChannelType() cm.ChannelType {
	return cm.ChannelTypeWeb
}

// Addr 返回监听地址字符串。
func (wc *WebChannel) Addr() string {
	return fmt.Sprintf("%s:%d", wc.config.Host, wc.config.Port)
}

// ClientCount 返回当前连接的客户端数量。
func (wc *WebChannel) ClientCount() int {
	return wc.clientCount()
}

// SendResponse 向指定连接回写 res 帧（导出，供 routing.ProxyChannel 使用）。
// Python: WebChannel.send_response
func (wc *WebChannel) SendResponse(ws any, reqID string, ok bool, payload map[string]any, errMsg, code string) {
	sender, isSender := ws.(wsSender)
	if !isSender {
		logger.Warn(logComponent).Str("req_id", reqID).Msg("SendResponse skipped: ws does not implement wsSender")
		return
	}
	wc.sendResponse(sender, reqID, ok, payload, errMsg, code)
}

// SetAgentClient 注入 AgentServer 客户端（/ws/git 首次快照经 E2A 拉 diff 状态用）。
func (wc *WebChannel) SetAgentClient(ac *routing.AgentClient) {
	wc.agentClient = ac
}

// SetGitWatcherRegistry 注入 /ws/git watcher 注册表。
func (wc *WebChannel) SetGitWatcherRegistry(registry gitWatcherRegistry) {
	wc.gitWatcherRegistry = registry
}

// HandleGitWebSocket /ws/git 路由入口（app_gateway 路由注册用）。
func (wc *WebChannel) HandleGitWebSocket(w http.ResponseWriter, r *http.Request) {
	wc.handleGitWSConnection(w, r)
}

// broadcastEvent 向所有已连接客户端广播事件帧。
func (wc *WebChannel) broadcastEvent(event string, payload map[string]any) {
	frame := map[string]any{"type": "event", "event": event, "payload": payload}
	data, err := json.Marshal(frame)
	if err != nil {
		logger.Error(logComponent).
			Str("event", event).
			Err(err).
			Msg("failed to encode event frame")
		return
	}

	wc.broadcastRaw(data)
}

// broadcastRaw 向所有已连接客户端广播原始字节数据。
func (wc *WebChannel) broadcastRaw(data []byte) {
	wc.clientsMu.RLock()
	defer wc.clientsMu.RUnlock()

	for conn := range wc.clients {
		if err := wswrite.Write(conn, data); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("failed to broadcast raw frame to client")
		}
	}
}

// writeError 写入错误响应帧。
func (wc *WebChannel) writeError(conn *websocket.Conn, reqID, errMsg, code string) {
	res := map[string]any{"type": "res", "id": reqID, "ok": false, "payload": make(map[string]any), "error": errMsg}
	if code != "" {
		res["code"] = code
	}
	data, _ := json.Marshal(res)
	if err := wswrite.Write(conn, data); err != nil {
		logger.Error(logComponent).
			Err(err).
			Msg("failed to write error response")
	}
}

// BuildUserMessage 从 RPC 请求参数构建入站 Message。
// Python: WebChannel._handle_raw_message 中构建 user_message 的逻辑。
func BuildUserMessage(reqID, method string, params map[string]any, sessionID string, query map[string][]string) *schema.Message {
	reqMethod, _ := schema.ParseReqMethod(method)
	paramsJSON, _ := json.Marshal(params)

	return &schema.Message{
		ID:        reqID,
		Type:      schema.MessageTypeReq,
		ChannelID: "web",
		SessionID: sessionID,
		Params:    paramsJSON,
		Timestamp: float64(time.Now().UnixMilli()) / 1000.0,
		OK:        true,
		ReqMethod: reqMethod,
		Mode:      parseMode(params["mode"]),
		Metadata:  map[string]any{"method": method, "query": query},
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// writeCollectedFrames 把 handler 写出的帧按序写回连接。
func writeCollectedFrames(conn *websocket.Conn, collector *frameCollector, method string) {
	for _, frame := range collector.frames {
		data, err := json.Marshal(frame)
		if err != nil {
			logger.Error(logComponent).Err(err).Str("method", method).Msg("failed to marshal response")
			continue
		}
		if err := wswrite.Write(conn, data); err != nil {
			logger.Error(logComponent).Err(err).Str("method", method).Msg("failed to write response")
		}
	}
	collector.frames = nil
}

// sendResponse 向客户端回一帧 res。
// Python: WebChannel.send_response。
func (wc *WebChannel) sendResponse(ws wsSender, reqID string, ok bool, payload map[string]any, errMsg, code string) {
	if payload == nil {
		payload = make(map[string]any)
	}
	frame := map[string]any{"type": "res", "id": reqID, "ok": ok, "payload": payload}
	if !ok {
		if errMsg == "" {
			errMsg = "request failed"
		}
		frame["error"] = errMsg
		if code != "" {
			frame["code"] = code
		}
	}
	if err := ws.WriteJSON(frame); err != nil {
		logger.Warn(logComponent).Err(err).Str("req_id", reqID).Msg("写 res 帧失败")
	}
}

// sendEventTo 向单条连接发送事件帧（lifecycle handler 定向事件用，
// Python channel.send_event 对应物；broadcastEvent 的单连接版）。
// 返回写帧错误供 GitDiffWatcherRegistry 统计连续推送失败（Python send_event 抛异常）。
func (wc *WebChannel) sendEventTo(ws wsSender, event string, payload map[string]any) error {
	frame := map[string]any{"type": "event", "event": event, "payload": payload}
	if err := ws.WriteJSON(frame); err != nil {
		logger.Warn(logComponent).Err(err).Str("event", event).Msg("写 event 帧失败")
		return err
	}
	return nil
}

// clientCount 返回当前客户端连接数。
func (wc *WebChannel) clientCount() int {
	wc.clientsMu.RLock()
	defer wc.clientsMu.RUnlock()
	return len(wc.clients)
}

// determineEventName 确定消息的事件名
//
// 优先级：msg.EventType → payload.event_type → 默认 chat.final
func determineEventName(msg *schema.Message) string {
	if msg.EventType != "" {
		return string(msg.EventType)
	}
	if msg.Payload != nil {
		if et, ok := msg.Payload["event_type"]; ok {
			if s, isStr := et.(string); isStr && s != "" {
				return s
			}
		}
	}
	return "chat.final"
}

// isFullPayloadEvent 判断事件是否需要透传完整 payload
//
// Python: web_connect.py send() 中的 full-payload 事件列表
func isFullPayloadEvent(eventName string) bool {
	// full-payload 事件白名单
	fullPayloadEvents := map[string]bool{
		"connection.ack":         true,
		"todo.updated":           true,
		"chat.tool_call":         true,
		"chat.tool_result":       true,
		"chat.processing_status": true,
		"chat.interrupt_result":  true,
		"chat.evolution_status":  true,
		"chat.symphony_status":   true,
		"chat.error":             true,
		// 25.6 补充输入：前端需读 payload.input_boundary/input_delivery 区分
		// 活跃轮插话（stream）与空闲分流（chat）
		"runtime.accepted": true,
		// 25.6 补充输入相位：input_received 需 input_request_id/content/media，
		// output_phase 需 output_phase_id/applied_input_ids/input_timestamp；
		// 走 pure-text 会被剥成只剩 content，前端无法分段/落用户气泡
		"chat.input_received": true,
		"chat.output_phase":   true,

		"heartbeat.relay":           true,
		"context.usage":             true,
		"context.compression_state": true,
		"chat.ask_user_question":    true,
		"chat.subtask_update":       true,
		"history.message":           true,
		"chat.session_result":       true,
		"chat.usage_metadata":       true,
		"chat.usage_summary":        true,
		"chat.file":                 true,
		// kb.search.event（31.5 收编批）：kb.search.stream 检索流式事件
		// （started/hits/answer_delta/done）透传给前端检索测试面板
		// （原 kb.task.event 推送面已摘除——文档列表改前端自适应轮询）
		"kb.search.event": true,
	}

	if fullPayloadEvents[eventName] {
		return true
	}

	// 通配符前缀匹配：team.*, harness.*, personal_context.*
	if strings.HasPrefix(eventName, "team.") || strings.HasPrefix(eventName, "harness.") ||
		strings.HasPrefix(eventName, "personal_context.") {
		return true
	}

	return false
}

// extractPureTextPayload 提取纯文本事件的核心字段
//
// Python: web_connect.py send() 中的 pure-text 路径：
// 仅提取 content + session_id + role + member_name + cron(error fallback)
func extractPureTextPayload(msg *schema.Message, eventName string) map[string]any {
	payload := map[string]any{
		"session_id": msg.SessionID,
	}

	if msg.Payload != nil {
		// content 提取 + error fallback（对齐 Python L374-376）
		if content, ok := msg.Payload["content"]; ok {
			if content != nil {
				contentStr := fmt.Sprintf("%v", content)
				if contentStr != "" {
					payload["content"] = content
				} else if !msg.OK {
					if errVal, ok := msg.Payload["error"]; ok {
						payload["content"] = errVal
					}
				}
			} else if !msg.OK {
				if errVal, ok := msg.Payload["error"]; ok {
					payload["content"] = errVal
				}
			}
		} else if !msg.OK {
			// 无 content 且 ok=false，从 error 提取
			if errVal, ok := msg.Payload["error"]; ok {
				payload["content"] = errVal
			}
		}
		// 角色 + 成员名
		if role, ok := msg.Payload["role"]; ok {
			payload["role"] = role
		}
		if memberName, ok := msg.Payload["member_name"]; ok {
			payload["member_name"] = memberName
		}
		// 结构字段透传白名单（对齐 Python _build_event_payload 纯文本分支）：
		// 否则 chat.delta/final 的 output_phase_id / output_suppressed /
		// output_order / timestamp 全丢，前端无法按相位忽略旧阶段输出。
		for _, key := range []string{
			"member_action", "source_channel", "user_id", "display_name",
			"request_id", "turn_request_id", "execution_id", "final_mode", "segment_id",
			"output_phase_id", "output_suppressed", "output_order", "timestamp",
			"steering_generation_start",
			"delivery_reconciled",
			"message_origin", "session_message_id", "cross_session",
			"team_name", "team_id",
			"source", "proactive_type", "proactive_target", "proactive_rec_id",
			"cron_session_stream",
		} {
			if v, ok := msg.Payload[key]; ok && v != nil {
				payload[key] = v
			}
		}
		if eventName == "chat.delta" || eventName == "chat.final" || eventName == "chat.reasoning" {
			if agentTemplateName, ok := msg.Payload["agent_template_name"]; ok && agentTemplateName != nil {
				payload["agent_template_name"] = agentTemplateName
			}
		}
		if eventName == "chat.final" {
			// cron 字段（对齐 Python L387-390）
			if cron, ok := msg.Payload["cron"]; ok {
				if _, isDict := cron.(map[string]any); isDict {
					payload["cron"] = cron
				}
			}
		}
	}

	return payload
}

// broadcastInterruptSideEffect interrupt_result 事件的副作用：
// 自动广播 processing_status 事件
//
// Python: web_connect.py send() 中 interrupt_result 后的处理：
//   - intent=pause/supplement/resume → is_processing=true（暂停/补充/恢复 → 处理中）
//   - intent=cancel → is_processing=false（取消 → 非处理中）
func (wc *WebChannel) broadcastInterruptSideEffect(msg *schema.Message) {
	isProcessing := true // 默认 true（pause/supplement/resume）
	if msg.Payload != nil {
		if intent, ok := msg.Payload["intent"]; ok {
			if s, isStr := intent.(string); isStr && s == "cancel" {
				isProcessing = false
			}
		}
	}

	statusPayload := map[string]any{
		"is_processing": isProcessing,
		"session_id":    msg.SessionID,
	}
	wc.broadcastEvent("chat.processing_status", statusPayload)
}

// parseMode 从 params 解析运行模式。
// Python: WebChannel._parse_mode (web_connect.py:2356-2358)：
// `Mode.from_raw(raw_mode, default=Mode.AGENT_WORK_NORMAL)`——先经 DEPRECATION_MAP
// 归一旧 canonical，缺省/非法值回落 agent.work.normal（plan 是运行期状态，不是缺省档）。
func parseMode(rawMode any) schema.Mode {
	return schema.ModeFromRaw(rawMode, schema.ModeAgentWorkNormal)
}

// handleGitWSConnection 处理 /ws/git 路由的连接。
// Python: WebChannel._handle_git_ws_connection（web_connect.py:1932-2000）
func (wc *WebChannel) handleGitWSConnection(w http.ResponseWriter, r *http.Request) {
	conn, err := wc.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Msg("git WebSocket upgrade failed")
		return
	}
	conn.SetReadLimit(webWSMaxMessageBytes)
	wswrite.Register(conn)
	defer func() {
		wswrite.Unregister(conn)
		_ = conn.Close()
	}()

	query := r.URL.Query()
	flatQuery := make(map[string]string, len(query))
	for k, values := range query {
		if len(values) > 0 {
			flatQuery[k] = values[0]
		} else {
			flatQuery[k] = ""
		}
	}

	// session_id 为传输层占位，不是聊天会话；非法输入先于 registry 检查被拒绝。
	rawGitSessionID := flatQuery["session_id"]
	var sessionID string
	if rawGitSessionID != "" {
		if err := common.ValidateSessionID(rawGitSessionID); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("remote_addr", conn.RemoteAddr().String()).
				Str("path", "/ws/git").
				Msg("rejected websocket with invalid session_id")
			closeGitConn(conn, websocket.ClosePolicyViolation, err.Error())
			return
		}
		sessionID = rawGitSessionID
	} else {
		sessionID = "gitws_" + hexUUID()[:12]
	}

	registry := wc.gitWatcherRegistry
	if registry == nil {
		closeGitConn(conn, websocket.CloseInternalServerErr, "git watcher registry not available")
		return
	}

	connectionUserID := strings.TrimSpace(flatQuery["user_id"])
	if connectionUserID == "" {
		connectionUserID = strings.TrimSpace(r.Header.Get("X-User-Id"))
	}
	gconn := &gitWSConn{
		conn:     conn,
		userID:   connectionUserID,
		watchKey: fmt.Sprintf("%p", conn),
	}

	logger.Info(logComponent).
		Str("event_type", "ws_connected").
		Str("user_id", connectionUserID).
		Str("session_id", sessionID).
		Str("channel", wc.ChannelID()).
		Str("remote_addr", conn.RemoteAddr().String()).
		Str("path", "/ws/git").
		Msg("git WebSocket connected")

	handler := NewGitDiffWebSocketHandler(wc, registry)
	handler.HandleConnection(gconn, flatQuery)
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Debug(logComponent).
					Str("panic", fmt.Sprintf("%v", rec)).
					Msg("[WebChannel] /ws/git cleanup_ws failed")
			}
		}()
		registry.CleanupWS(gconn)
	}()
	logger.Info(logComponent).
		Str("event_type", "ws_disconnected").
		Str("session_id", sessionID).
		Str("remote_addr", conn.RemoteAddr().String()).
		Str("path", "/ws/git").
		Msg("git WebSocket disconnected")
}

// closeGitConn 发送关闭帧并关闭连接。
// Python: await ws.close(code=..., reason=...)
func closeGitConn(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(time.Second),
	)
	_ = conn.Close()
}

// trackSessionBusy 在所有路由分支之前维护 session busy 映射（供 /ws/git 写操作查询）。
// Python: WebChannel._track_session_busy（web_connect.py:1573-1641）
func (wc *WebChannel) trackSessionBusy(msg *schema.Message) {
	if msg == nil {
		return
	}
	if msg.Payload != nil {
		if suppressed, ok := msg.Payload["output_suppressed"].(bool); ok && suppressed {
			return
		}
	}
	if msg.Type != schema.MessageTypeEvent {
		return
	}
	var payload map[string]any
	if msg.Payload != nil {
		payload = msg.Payload
	}
	var eventName string
	if msg.EventType != "" {
		eventName = string(msg.EventType)
	} else if payload != nil {
		if et, ok := payload["event_type"].(string); ok {
			eventName = et
		}
	}

	if payload != nil {
		if source, _ := payload["source"].(string); source == "org_stop" {
			sid := sessionIDFromPayload(payload, msg.SessionID)
			if sid != "" {
				if success, _ := payload["success"].(bool); success {
					wc.sessionBusyMu.Lock()
					wc.sessionBusy[sid] = false
					requests := wc.expertProcessingRequests[sid]
					if items, ok := payload["cancelled_requests"].([]any); ok {
						for _, raw := range items {
							item, isMap := raw.(map[string]any)
							if !isMap {
								continue
							}
							teamID, teamOK := item["team_id"].(string)
							requestID, requestOK := item["request_id"].(string)
							if teamOK && requestOK {
								delete(requests, gitExpertRequestKey{TeamID: teamID, RequestID: requestID})
							}
						}
					}
					if len(requests) == 0 {
						delete(wc.expertProcessingRequests, sid)
					}
					wc.sessionBusyMu.Unlock()
				}
			}
			return
		}
		if source, _ := payload["source"].(string); strings.HasPrefix(source, "org_") {
			// 专家终态不能清除属主 busy 标记：聚合保留到所有专家请求退出。
			sid := sessionIDFromPayload(payload, msg.SessionID)
			teamID := orgTeamIDFromPayload(payload)
			terminal := eventName == "org.turn_completed" || eventName == "chat.error"
			isProcessingEvent := eventName == "chat.processing_status" || terminal
			if sid != "" && teamID != "" && isProcessingEvent {
				requestID, _ := payload["request_id"].(string)
				requestID = strings.TrimSpace(requestID)
				if requestID == "" {
					return
				}
				key := gitExpertRequestKey{TeamID: teamID, RequestID: requestID}
				wc.sessionBusyMu.Lock()
				requests := wc.expertProcessingRequests[sid]
				if requests == nil {
					requests = map[gitExpertRequestKey]struct{}{}
					wc.expertProcessingRequests[sid] = requests
				}
				isProcessing, _ := payload["is_processing"].(bool)
				if !terminal && isProcessing {
					requests[key] = struct{}{}
				} else {
					delete(requests, key)
				}
				if len(requests) == 0 {
					delete(wc.expertProcessingRequests, sid)
				}
				wc.sessionBusyMu.Unlock()
			}
			return
		}
	}

	if eventName == "chat.processing_status" && payload != nil {
		sid := sessionIDFromPayload(payload, msg.SessionID)
		if sid != "" {
			isProcessing, _ := payload["is_processing"].(bool)
			wc.sessionBusyMu.Lock()
			wc.sessionBusy[sid] = isProcessing
			wc.sessionBusyMu.Unlock()
		}
	} else if eventName == "chat.interrupt_result" {
		busy := false
		if payload != nil {
			if raw, exists := payload["intent"]; exists {
				if intent, ok := raw.(string); ok {
					busy = intent == "pause" || intent == "supplement" || intent == "resume"
				}
			}
		}
		if msg.SessionID != "" {
			wc.sessionBusyMu.Lock()
			wc.sessionBusy[msg.SessionID] = busy
			wc.sessionBusyMu.Unlock()
		}
	}
}

// isSessionBusy 查询 session 是否正在执行（agent 处理中）。
// Python: WebChannel.is_session_busy
func (wc *WebChannel) isSessionBusy(sessionID string) bool {
	wc.sessionBusyMu.Lock()
	defer wc.sessionBusyMu.Unlock()
	return wc.sessionBusy[sessionID] || len(wc.expertProcessingRequests[sessionID]) > 0
}

// clearSessionBusy 清除缓存的 busy 标记（归档/删除等不经过事件流停止的场景）。
// Python: WebChannel.clear_session_busy
func (wc *WebChannel) clearSessionBusy(sessionID string) {
	if sessionID == "" {
		return
	}
	wc.sessionBusyMu.Lock()
	delete(wc.sessionBusy, sessionID)
	wc.sessionBusyMu.Unlock()
}

// clearExpertProcessing 会话关闭后释放专家请求记录。
// Python: WebChannel.clear_expert_processing
func (wc *WebChannel) clearExpertProcessing(sessionID string) {
	wc.sessionBusyMu.Lock()
	delete(wc.expertProcessingRequests, sessionID)
	wc.sessionBusyMu.Unlock()
}

// sessionIDFromPayload 取 payload.session_id，空时回退 msg.session_id。
// Python: payload.get("session_id") or msg.session_id
func sessionIDFromPayload(payload map[string]any, fallback string) string {
	if payload != nil {
		if raw, exists := payload["session_id"]; exists && raw != nil {
			if sid, ok := raw.(string); ok && sid != "" {
				return sid
			}
		}
	}
	return fallback
}

// orgTeamIDFromPayload 取专家事件团队标识（team_id 优先，回退 team_name）。
// Python: str(payload.get("team_id") or payload.get("team_name") or "")
func orgTeamIDFromPayload(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if teamID, ok := payload["team_id"].(string); ok && teamID != "" {
		return teamID
	}
	if teamName, ok := payload["team_name"].(string); ok && teamName != "" {
		return teamName
	}
	return ""
}
