// 对应 Python 代码：jiuwenswarm/runtime/interaction.py（interaction_ids 桥）
package schema

import "strings"

// 交互索取事件键表（与 internal/swarm/runtime/interaction.go interactionIDKeys
// 同源；schema 不 import runtime——server/runtime 与 swarm/runtime 互斥的依赖
// 约束下，chunk 形态桥只能落本包。两表变更须同步，锚点=interaction.py:32-36）。
const (
	// interactionChunkKeyRequestID 按 request_id 索引交互的事件键
	interactionChunkKeyRequestID = "request_id"

	// interactionChunkKeyInteractionID 按 interaction_id 索引交互的事件键
	interactionChunkKeyInteractionID = "interaction_id"

	// interactionChunkTypeAskUser 向用户提问事件
	interactionChunkTypeAskUser = "chat.ask_user_question"

	// interactionChunkTypeClientTool 客户端工具请求事件
	interactionChunkTypeClientTool = "chat.client_tool_request"

	// interactionChunkTypeActivate 激活确认交互事件
	interactionChunkTypeActivate = "harness.activate_interaction"
)

// interactionChunkIDKeys 每种事件类型里承载交互标识的 payload 键。
var interactionChunkIDKeys = map[string]string{
	interactionChunkTypeAskUser:    interactionChunkKeyRequestID,
	interactionChunkTypeClientTool: interactionChunkKeyRequestID,
	interactionChunkTypeActivate:   interactionChunkKeyInteractionID,
}

// InteractionIDsFromChunk 返回一个流 chunk 所要回答的交互标识（不索取则为空集）。
//
// chunk.Payload 形态：{"event_type": ..., "payload": {...业务字段...}}；扁平化
// 两层后按键表取标识。供会话协调器在交互挂起桥接（MarkAwaitingControl）中把
// chunk 流映射为交互标识——对齐 Python interaction_ids(RuntimeEvent)。
func InteractionIDsFromChunk(chunk *AgentResponseChunk) map[string]struct{} {
	if chunk == nil || len(chunk.Payload) == 0 {
		return map[string]struct{}{}
	}
	flat := make(map[string]any, len(chunk.Payload)+8)
	for k, v := range chunk.Payload {
		flat[k] = v
	}
	if inner, ok := chunk.Payload["payload"].(map[string]any); ok {
		for k, v := range inner {
			flat[k] = v
		}
	}
	rawEventType, _ := flat["event_type"].(string)
	eventType := strings.TrimSpace(rawEventType)
	key, ok := interactionChunkIDKeys[eventType]
	if !ok {
		return map[string]struct{}{}
	}
	raw := ""
	if text, okString := flat[key].(string); okString {
		raw = text
	}
	interactionID := strings.TrimSpace(raw)
	if interactionID == "" {
		return map[string]struct{}{}
	}
	return map[string]struct{}{interactionID: {}}
}
