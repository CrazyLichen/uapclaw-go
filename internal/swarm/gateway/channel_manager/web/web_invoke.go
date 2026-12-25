package web

import (
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/common/requestidentity"
	gwroute "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// _LOCAL_ROUTING_IDENTITY_PREFIXES / _LOCAL_ROUTING_IDENTITY_METHODS
// Gateway 本地 handler 只有 params：把 metadata.routing 合并进调用副本
// （不进 Message.params）。
// Python: invoke.py:26-32。
var localRoutingIdentityPrefixes = []string{"cron.", "skills.enterprise.", "workspace."}

var localRoutingIdentityMethods = map[string]bool{
	"models.list":               true,
	"project.get_sessions":      true,
	"project.get_cron_sessions": true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// WriteJSON 实现 wsSender（handler 经 sendResponse 下发帧时走此入口，
// Python: web_connect.py:414-428 _enqueue_send 的 http outbound 分支）。
func (b *httpOutboundBase) WriteJSON(v any) error {
	b.send(v)
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isEnterpriseWriteForbidden 企业写禁守卫（WS/HTTP 共用）。
// Python: invoke.py:62-75 is_enterprise_write_forbidden —— is_enterprise()
// 恒 false（个人版），整组企业封禁名单不触达，偏差 D-B2-5。
func isEnterpriseWriteForbidden(method string) bool {
	_ = method
	return false
}

// needsLocalRoutingIdentity 判定方法是否需要本地路由身份合并。
// Python: invoke.py:33-38 判定段。
func needsLocalRoutingIdentity(method string) bool {
	if localRoutingIdentityMethods[method] {
		return true
	}
	for _, prefix := range localRoutingIdentityPrefixes {
		if len(method) >= len(prefix) && method[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterRequestOutbound 注册请求级 HTTP outbound，返回 id。
// Python: web_connect.py:429-431 register_request_outbound。
func (wc *WebChannel) RegisterRequestOutbound(outbound *httpOutboundBase) string {
	return wc.delivery.register(outbound)
}

// UnregisterRequestOutbound 从路由表移除请求 outbound 并关闭。
// Python: web_connect.py:433-435 unregister_request_outbound。
func (wc *WebChannel) UnregisterRequestOutbound(outbound *httpOutboundBase) {
	wc.delivery.unregister(outbound)
}

// LookupPeer 解析 WS peer 或 HTTP outbound（metadata.ws_id / delivery.ws_id）。
// Python: web_connect.py:437-444 _lookup_peer。
func (wc *WebChannel) LookupPeer(peerID string) *httpOutboundBase {
	return wc.delivery.lookup(peerID)
}

// dispatchWebRequest 运行 HANDLER_BEFORE → on_message（或 bus）→
// 本地 handler / METHOD_NOT_FOUND 共享入站管线（WS 与 HTTP 共用）。
// outbound 是回复目标：真实 WebSocket 对端或请求级 HTTP Outbound。
// Python: invoke.py:114-211 dispatch_web_request（一比一）。
func (wc *WebChannel) dispatchWebRequest(
	outbound *httpOutboundBase,
	method string,
	reqID string,
	params map[string]any,
	sessionID string,
	userMessage *schema.Message,
) {
	// 企业写禁守卫：个人版恒 false（D-B2-5），调用位置与 Python 对齐。
	if isEnterpriseWriteForbidden(method) {
		outbound.reply(reqID, false, nil, "企业版配置由管理面统一下发", "FORBIDDEN")
		return
	}

	wc.methodsMu.RLock()
	handler, hasHandler := wc.methodHandlers[method]
	wc.methodsMu.RUnlock()

	// 路由身份已由 WS/HTTP 入口写入 metadata.routing；此处只读、不再二次归一化。
	metadata := userMessage.Metadata
	routing := requestidentity.WebRoutingIdentity(metadata)
	if _, ok := routing["bot_id"]; !ok {
		logger.Warn(logComponent).
			Str("method", method).
			Str("request_id", reqID).
			Msg("[WebChannel] missing bot_id in metadata.routing")
	}
	handlerParams := params
	if needsLocalRoutingIdentity(method) {
		// Gateway 本地 handler 只有 params：把 routing 合并进调用副本。
		handlerParams = requestidentity.MergeRoutingIntoParams(params, metadata, true)
	}

	// D-22.11-2 修复：对齐 Python dispatch.py 文档语义——「HTTP 以后按路由
	// 直接调用 handlers，不经过这张表（WS 查表）」。本地 handler 存在即直答，
	// 不得先交 onMessageCb（会话消息管线）：此前 trajectory.*/diagnosis.* 读面
	// 一元请求被错送会话管线（DeliverToMessageHandler → forwardLoop 按会话消息
	// 执行），真链活跃会话 60s 超时 chat.error（22.9 留观② GET /diagnoses 500
	// 同根）；WS 面查表命中直答故不受影响。
	// chat.send 保留 handler 先行（注册 res 路由）+ 回调补投递（进会话管线）原序。
	handlerAlreadyCalled := false
	if handlerBeforeCallbackMethods[method] && hasHandler {
		handlerAlreadyCalled = wc.invokeMethodHandler(outbound, handler, method, reqID, handlerParams, sessionID)
		if !handlerAlreadyCalled {
			return
		}
		// 回调补投递（chat.send 专用语义），无论命中与否本地 handler 已应答。
		if wc.onMessageCb != nil {
			_ = wc.onMessageCb(userMessage)
		} else if wc.channelMgr != nil {
			wc.channelMgr.DeliverToMessageHandler(userMessage)
		}
		return
	}

	// Python 三层路由（app_gateway.py:1596 起 _dispatch 分层）：①方法在
	// forward_methods → 会话消息管线（DeliverToMessageHandler → forwardLoop）；
	// ②否则本地 handler 直答（dispatch.py「HTTP 按路由直接调用 handlers」）；
	// ③兜底 METHOD_NOT_FOUND。trajectory.*/diagnosis.*/config.* 等一元读面
	// 不在 forward 集合 → 直答（D-22.11-2 根因修复）；session.create 等
	// forward 方法保持管线语义。
	if gwroute.ForwardReqMethods[method] {
		if wc.onMessageCb != nil {
			if wc.onMessageCb(userMessage) {
				return
			}
		} else if wc.channelMgr != nil {
			// fallback: 对齐 Python self.bus.publish_user_messages
			wc.channelMgr.DeliverToMessageHandler(userMessage)
		}
		if hasHandler {
			// 回调未短路（false）：落本地 handler 回 ack——对齐既有
			// 「回调已处理短路 handler」/「未处理落 handler」双用例语义。
			wc.invokeMethodHandler(outbound, handler, method, reqID, handlerParams, sessionID)
		} else {
			outbound.reply(reqID, false, nil, "unknown method: "+method, "METHOD_NOT_FOUND")
		}
		return
	}

	if hasHandler {
		wc.invokeMethodHandler(outbound, handler, method, reqID, handlerParams, sessionID)
		return
	}

	// 无 forward 无本地 handler：交会话消息管线（原判断路径兜底）。
	if wc.onMessageCb != nil {
		if wc.onMessageCb(userMessage) {
			return
		}
	} else if wc.channelMgr != nil {
		// fallback: 对齐 Python self.bus.publish_user_messages
		wc.channelMgr.DeliverToMessageHandler(userMessage)
		return
	}

	outbound.reply(reqID, false, nil, "unknown method: "+method, "METHOD_NOT_FOUND")
}

// deliverHTTPFrames 把 Agent 事件帧投递给绑定会话的 HTTP outbound。
// Python: send() 的 session 桶路由（web_connect.py:1434 peers_for_session）——
// Go 侧 WS 仍走既有广播（B1 既有决策），本函数仅补 HTTP 请求级投递（偏差登记：
// Go res 帧不按 metadata.ws_id 精确路由，见 spec §6 D-B2-9）。
func (wc *WebChannel) deliverHTTPFrames(event string, payload map[string]any, sessionID string) {
	frame := map[string]any{"type": "event", "event": event, "payload": payload}
	for _, peer := range wc.delivery.peersForSession(sessionID) {
		peer.acceptFrameBase(frame, "HttpOutbound")
	}
}

// deliverHTTPRes 把 res 帧投递给 metadata.ws_id 指向的 HTTP outbound
// （回退按 session 桶）。Python: web_connect.py:1340-1358。
func (wc *WebChannel) deliverHTTPRes(res map[string]any, sessionID string) {
	if wsID, ok := res["id"].(string); ok && wsID != "" {
		if peer := wc.delivery.lookup(wsID); peer != nil {
			peer.acceptFrameBase(res, "HttpOutbound")
			return
		}
	}
	for _, peer := range wc.delivery.peersForSession(sessionID) {
		peer.acceptFrameBase(res, "HttpOutbound")
	}
}
