package gateway

import (
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cm "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// NormAndForwardFunc 标准化并转发消息的回调函数类型。
// Python: _normalize_and_forward_message：先 normalize 再 deliver_to_message_handler。
// 返回 true 表示短路后续本地 handler，false 表示本地 handler 继续执行。
type NormAndForwardFunc func(msg *schema.Message) bool

// ──────────────────────────── 全局变量 ────────────────────────────

// ForwardReqMethods 仅转发到 Agent 的 Web method 集合（本体在 schema 包，
// channel_manager/web 的 HTTP unary 三层路由共用同一事实源）。
// Python: _FORWARD_REQ_METHODS
var ForwardReqMethods = routing.ForwardReqMethods

// ForwardNoLocalHandlerMethods 仅转发、无本地 handler 的方法集合。
// Python: _FORWARD_NO_LOCAL_HANDLER_METHODS
var ForwardNoLocalHandlerMethods = routing.ForwardNoLocalHandlerMethods

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeGatewayMessage 对网关入站消息进行标准化处理。
// 转换规则（对齐 Python _normalize_gateway_message）：
//  1. content → query：params 中无 query 但有 content 时，复制 content 到 query
//  2. resume → cancel：req_method 为 CHAT_RESUME 时，改为 CHAT_CANCEL 并设置 intent=resume
//  3. is_stream 推断：msg.IsStream 或 method 为 chat.send/history.get 时为 true
//
// 返回标准化后的新 Message（不修改原始消息）。
func NormalizeGatewayMessage(msg *schema.Message) *schema.Message {
	reqMethod := msg.ReqMethod
	if reqMethod == "" {
		reqMethod = schema.ReqMethodChatSend
	}

	// 解析 params 并处理 content → query 映射
	var params map[string]any
	if len(msg.Params) > 0 {
		_ = json.Unmarshal(msg.Params, &params)
	}
	if params == nil {
		params = make(map[string]any)
	}
	if _, hasQuery := params["query"]; !hasQuery {
		if content, hasContent := params["content"]; hasContent {
			params["query"] = content
		}
	}

	// resume 转换为 cancel + intent=resume
	if reqMethod == schema.ReqMethodChatResume {
		reqMethod = schema.ReqMethodChatCancel
		if _, hasIntent := params["intent"]; !hasIntent {
			params["intent"] = "resume"
		}
	}

	// is_stream 推断
	isStream := msg.IsStream || reqMethod == schema.ReqMethodChatSend || reqMethod == schema.ReqMethodHistoryGet

	// 重新序列化 params
	paramsJSON, _ := json.Marshal(params)

	// 构建标准化后的新消息
	// 身份字段（provider/chat_id/bot_id/user_id/app_id）必须透传：受控渠道判定
	// （_resolve_control_channel_type）与会话路由全部依赖它们，丢失会让 IM 消息
	// 退化成"未知渠道"、控制指令被当普通对话转发。
	return &schema.Message{
		ID:        msg.ID,
		Type:      msg.Type,
		ChannelID: msg.ChannelID,
		SessionID: msg.SessionID,
		Params:    paramsJSON,
		Timestamp: msg.Timestamp,
		OK:        msg.OK,
		ReqMethod: reqMethod,
		Mode:      msg.Mode,
		IsStream:  isStream,
		StreamSeq: msg.StreamSeq,
		StreamID:  msg.StreamID,
		Metadata:  msg.Metadata,
		Provider:  msg.Provider,
		ChatID:    msg.ChatID,
		BotID:     msg.BotID,
		UserID:    msg.UserID,
		AppID:     msg.AppID,
	}
}

// MakeNormAndForward 创建标准化+转发回调函数。
// Python: _make_norm_and_forward (app_gateway.py)：
// 三层路由逻辑：
//   - 非 forwardMethods → 不转发，返回 false（让本地 handler 处理）
//   - forwardMethods 中且有本地 handler → 转发 + 返回 false（本地 handler 继续执行）
//   - noLocalHandlerMethods 中 → 仅转发 + 返回 true（短路本地 handler）
func MakeNormAndForward(
	channelMgr *cm.ChannelManager,
	forwardMethods map[string]bool,
	noLocalHandlerMethods map[string]bool,
) NormAndForwardFunc {
	return func(msg *schema.Message) bool {
		// 从 metadata 获取 method
		methodVal := ""
		if msg.Metadata != nil {
			if m, ok := msg.Metadata["method"].(string); ok {
				methodVal = m
			}
		}

		// 非 ForwardReqMethods → 不转发，让本地 handler 处理
		if !forwardMethods[methodVal] {
			return false
		}

		// 在 ForwardReqMethods 中 → 转发到 MessageHandler
		normalized := NormalizeGatewayMessage(msg)
		channelMgr.DeliverToMessageHandler(normalized)

		logger.Info(logComponent).
			Str("event_type", "gateway_inbound").
			Str("msg_id", msg.ID).
			Str("channel_id", msg.ChannelID).
			Str("method", methodVal).
			Msg("Gateway inbound -> MessageHandler")

		// ForwardNoLocalHandlerMethods → 短路本地 handler
		if noLocalHandlerMethods[methodVal] {
			return true
		}
		return false
	}
}
