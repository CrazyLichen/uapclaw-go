package repositories

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// previewCountDefault 预览消息默认条数（对齐 _PREVIEW_COUNT_DEFAULT=30）
	previewCountDefault = 30
	// previewCountMax 预览消息最大条数（对齐 _PREVIEW_COUNT_MAX=100）
	previewCountMax = 100
)

// ──────────────────────────── 全局变量 ────────────────────────────

// controlSessionMethods 控制面会话方法集合。
// Python: server/control/methods.py CONTROL_SESSION_METHODS（:14-20）：
// list / get_metadata / pin / color_set / preview。
// Go 侧 list 与 get_metadata 走网关本地实现（session.list/session.get_metadata
// 既有链路），此处承载 pin / color_set / preview。
var controlSessionMethods = map[string]bool{
	"session.pin":       true,
	"session.color_set": true,
	"session.preview":   true,
}

// validAccentColors 合法主题色集合（对齐 _VALID_ACCENT_COLORS）。
var validAccentColors = map[string]bool{
	"default": true,
	"blue":    true,
	"green":   true,
	"pink":    true,
	"purple":  true,
	"red":     true,
	"yellow":  true,
}

// previewChatEventTypes 预览允许的非 user 事件类型（对齐 _PREVIEW_CHAT_EVENT_TYPES）。
var previewChatEventTypes = map[string]bool{
	"chat.final":   true,
	"team.message": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// HandleSessionRequest 控制面会话请求统一入口。
// Python: session_repository.py handle_session_request（:202-228）——
// 非列表方法先过 lifecycle guard，再按方法分派。
func HandleSessionRequest(request *schema.AgentRequest) *schema.AgentResponse {
	method := string(request.ReqMethod)
	if !controlSessionMethods[method] {
		return buildErrorResponse(request,
			"unsupported control session method: "+method, "BAD_REQUEST")
	}
	// 非列表方法先过 lifecycle guard（Python :207-217）
	params := requestParamsMap(request)
	if err := lifecycle.Guard(sessionTargetText(params, request), ""); err != nil {
		code := "BAD_REQUEST"
		if le, ok := err.(*lifecycle.LifecycleError); ok && le.Code != "" {
			code = le.Code
		}
		return buildErrorResponse(request, err.Error(), code)
	}
	switch request.ReqMethod {
	case schema.ReqMethodSessionPin:
		return HandleSessionPin(request)
	case schema.ReqMethodSessionColorSet:
		return HandleSessionColorSet(request)
	case schema.ReqMethodSessionPreview:
		return HandleSessionPreview(request)
	default:
		return buildErrorResponse(request,
			"unsupported control session method: "+method, "BAD_REQUEST")
	}
}

// HandleSessionPin 置顶/取消置顶会话。
// Python: session_repository.py handle_pin（:213-231）。
func HandleSessionPin(request *schema.AgentRequest) *schema.AgentResponse {
	params := requestParamsMap(request)
	sid := strings.TrimSpace(stringFromParams(params, "session_id"))
	if sid == "" {
		return buildErrorResponse(request, "session_id is required", "BAD_REQUEST")
	}
	rawPinned, ok := params["pinned"].(bool)
	if !ok {
		return buildErrorResponse(request, "pinned must be boolean", "BAD_REQUEST")
	}
	newPinned, newOrder, found := swarmsession.SetSessionPinned(sid, rawPinned)
	if !found {
		return buildErrorResponse(request, "session not found", "NOT_FOUND")
	}
	return sessionOKResponse(request, map[string]any{"pinned": newPinned, "pin_order": float64(newOrder)})
}

// HandleSessionColorSet 设置/查询会话主题色。
// Python: session_repository.py handle_color_set（:145-178）。
func HandleSessionColorSet(request *schema.AgentRequest) *schema.AgentResponse {
	params := requestParamsMap(request)
	target := strings.TrimSpace(sessionTargetText(params, request))
	if target == "" {
		return buildErrorResponse(request, "session_id is required", "BAD_REQUEST")
	}
	rawColor, hasColor := params["color"]
	if !hasColor || rawColor == nil {
		// 查询当前主题色（cache_bust 直读盘）
		metadata := swarmsession.ReadSessionMetadata(swarmsession.GetSessionsDir(), target)
		var accentColor any = "default"
		if len(metadata) > 0 {
			if v, ok := metadata["accent_color"]; ok {
				accentColor = v
			}
		}
		return sessionOKResponse(request, map[string]any{
			"session_id":   target,
			"accent_color": accentColor,
		})
	}
	color := utils.PyStr(rawColor)
	if !validAccentColors[color] {
		return buildErrorResponse(request, "invalid color: "+color, "BAD_REQUEST")
	}
	if _, err := swarmsession.PatchSessionMetadata(target, map[string]any{"accent_color": color}); err != nil {
		logger.Warn(logger.ComponentAgentServer).
			Err(err).
			Str("session_id", target).
			Msg("[session_repository] session.color_set failed")
		return buildErrorResponse(request, err.Error(), "INTERNAL_ERROR")
	}
	return sessionOKResponse(request, map[string]any{
		"session_id":   target,
		"accent_color": color,
	})
}

// HandleSessionPreview 获取会话历史预览（白名单过滤）。
// Python: session_repository.py handle_preview（:181-203）。
func HandleSessionPreview(request *schema.AgentRequest) *schema.AgentResponse {
	params := requestParamsMap(request)
	target := strings.TrimSpace(sessionTargetText(params, request))
	if target == "" {
		return buildErrorResponse(request, "session_id is required", "BAD_REQUEST")
	}
	previewCount := parseIntParam(params, "count", previewCountDefault, 1, previewCountMax)
	var previewMessages []map[string]any
	raw, err := swarmsession.ReadHistoryRecordsFor(target, "")
	if err != nil {
		logger.Warn(logger.ComponentAgentServer).
			Err(err).
			Str("session_id", target).
			Msg("[session_repository] session.preview read failed")
		previewMessages = make([]map[string]any, 0)
	} else {
		previewMessages = buildPreviewMessages(raw, previewCount)
	}
	return sessionOKResponse(request, map[string]any{
		"session_id":       target,
		"preview_messages": previewMessages,
	})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sessionOKResponse 成功响应（携带 request.metadata）。
// Python: session_repository.py _ok。
func sessionOKResponse(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithPayload(payload),
		schema.WithResponseMetadata(request.Metadata),
	)
}

// sessionTargetText 提取目标会话标识文本（未 trim）。
// Python: str(params.get("session_id") or request.session_id or "")。
func sessionTargetText(params map[string]any, request *schema.AgentRequest) string {
	if v, ok := params["session_id"]; ok && isTruthyValue(v) {
		return utils.PyStr(v)
	}
	if request != nil && request.SessionID != nil {
		return *request.SessionID
	}
	return ""
}

// isTruthyValue Python 真值语义判定。
func isTruthyValue(value any) bool {
	if value == nil {
		return false
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool()
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	}
	return true
}

// parseIntParam 宽松解析整型参数并夹取到 [minimum, maximum]。
// Python: server/control/responses.py parse_int_param。
func parseIntParam(params map[string]any, key string, defaultValue, minimum, maximum int) int {
	value := defaultValue
	raw := params[key]
	switch v := raw.(type) {
	case int:
		value = v
	case int8:
		value = int(v)
	case int16:
		value = int(v)
	case int32:
		value = int(v)
	case int64:
		value = int(v)
	case uint:
		value = int(v)
	case uint8:
		value = int(v)
	case uint16:
		value = int(v)
	case uint32:
		value = int(v)
	case uint64:
		value = int(v)
	case float32:
		if !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) && float64(v) == math.Trunc(float64(v)) {
			value = int(v)
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v) {
			value = int(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil {
			value = int(n)
		}
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed != "" && isASCIIDigits(trimmed) {
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
				value = int(n)
			} else {
				value = math.MaxInt
			}
		}
	}
	if value < minimum {
		value = minimum
	}
	if value > maximum {
		value = maximum
	}
	return value
}

// isASCIIDigits 判断字符串是否全为 ASCII 数字（Python str.isdigit 常规分支）。
func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// buildPreviewMessages 从历史记录按白名单提取最近 count 条预览消息。
// Python: session_repository.py _build_preview_messages（:47-65）。
func buildPreviewMessages(raw []map[string]any, count int) []map[string]any {
	messages := make([]map[string]any, 0)
	if raw == nil {
		return messages
	}
	previewable := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if isPreviewable(item) {
			previewable = append(previewable, item)
		}
	}
	start := len(previewable) - count
	if start < 0 {
		start = 0
	}
	for _, msg := range previewable[start:] {
		var role any = "unknown"
		if v, ok := msg["role"]; ok {
			role = v
		}
		content := ""
		if s, ok := msg["content"].(string); ok {
			content = s
		}
		var eventType any = ""
		if v, ok := msg["event_type"]; ok {
			eventType = v
		}
		messages = append(messages, map[string]any{
			"role":       role,
			"content":    content,
			"event_type": eventType,
		})
	}
	return messages
}

// isPreviewable 判断单条历史记录是否可预览。
// Python: session_repository.py _is_previewable（:34-44）：
// user 消息或 chat.final/team.message 事件，且 content 为非空白字符串。
func isPreviewable(item map[string]any) bool {
	if item == nil {
		return false
	}
	content, contentIsStr := item["content"].(string)
	hasContent := contentIsStr && strings.TrimSpace(content) != ""
	if role, _ := item["role"].(string); role == "user" {
		return hasContent
	}
	eventType, _ := item["event_type"].(string)
	return previewChatEventTypes[eventType] && hasContent
}

// stringFromParams 取参数字符串字段。
func stringFromParams(params map[string]any, key string) string {
	s, _ := params[key].(string)
	return s
}
