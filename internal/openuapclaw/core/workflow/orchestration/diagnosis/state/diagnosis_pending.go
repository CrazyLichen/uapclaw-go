package state

import "encoding/json"

// ──────────────────────────── 常量 ────────────────────────────

// DiagnosisPendingState 诊断 runner 挂起态（字段窄、语义准；恢复寻址三要素）。
type DiagnosisPendingState struct {
	// InteractionPayload __interaction__ 块解析出的交互 payload
	// （questions/options/multi_select/custom_input 等，按交互类型形态各异）
	InteractionPayload map[string]any `json:"interaction_payload"`
	// ComponentID 恢复寻址用组件 ID（InteractiveInput 构造的 component 定位）
	ComponentID string `json:"component_id"`
	// InteractionType 交互类型（chat.ask_user_question / chat.client_tool_request /
	// harness.activate_interaction……通用转换链分发的依据，不硬编码 ask_user）
	InteractionType string `json:"interaction_type"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Serialize 序列化为纯数据 map（唯一映射点；JSON 往返形态与 DiagnosisState.Serialize
// 同款——session state 经 checkpointer 持久化后强类型指针退化为 map，Load 侧直接
// 反序列化重建，不留第二份映射逻辑）。
func (p *DiagnosisPendingState) Serialize() map[string]any {
	if p == nil {
		return nil
	}
	data, err := json.Marshal(p)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// ──────────────────────────── 常量 ────────────────────────────
// DiagnosisPendingKey 诊断 runner 挂起态的 session state 专用键（31.10 拍板 5：
// 与 react 桥 InterruptionKey 异键——诊断 runner 是独立执行体，不假装自己是
// react 桥；同款 Save/Load/Clear 机制，含 checkpoint 往返降级 JSON 重建兜底）。
const DiagnosisPendingKey = "diagnosis_pending_state"

// ──────────────────────────── 导出函数 ────────────────────────────
// DiagnosisPendingFromMap 从 session state 还原（checkpoint 恢复路径：
// GetState 返回的字段 map 经 JSON 往返成 map[string]any，直接反序列化；
// 形态不符返回 nil——调用方按无 pending 处理）。
func DiagnosisPendingFromMap(m map[string]any) *DiagnosisPendingState {
	if m == nil {
		return nil
	}
	if _, hasKey := m[DiagnosisPendingKey]; hasKey {
		// 兼容键包裹形态（存的是 {key: fields}）
		if inner, ok := m[DiagnosisPendingKey].(map[string]any); ok {
			m = inner
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	p := &DiagnosisPendingState{}
	if err := json.Unmarshal(data, p); err != nil {
		return nil
	}
	if p.ComponentID == "" && p.InteractionType == "" && p.InteractionPayload == nil {
		// 空 map/全零字段 = 无有效 pending（形态不符，调用方按无 pending 处理）
		return nil
	}
	return p
}
