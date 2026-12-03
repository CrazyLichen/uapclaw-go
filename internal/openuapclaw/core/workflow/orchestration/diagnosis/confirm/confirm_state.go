package confirm

import (
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// confirmStateKey confirm 节点私有态键（comp state 命名空间，与 diagnosis_state 分立）
const confirmStateKey = "confirm_state"

// ──────────────────────────── 结构体 ────────────────────────────

// confirmState confirm 节点私有态（spec 31.8 决议 14：判定结果与防重播标记
// 迁出共享 DiagnosisState——本节点自持；JSON 往返纪律同款）。
type confirmState struct {
	// Answer 恢复应答三层判定结果（路由由本节点 outputs.action 自决）
	Answer diagstate.ConfirmAnswerKind `json:"answer,omitempty"`
	// Presented 结论段已流式呈现标记（挂起恢复重放防重播）
	Presented bool `json:"presented,omitempty"`
	// PresentedKey 呈现指纹（结论内容+来源——back 重检索出新结论时照常外发）
	PresentedKey string `json:"presented_key,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Serialize 私有态序列化为纯数据 map（JSON 往返纪律，questioner 同款）。
func (c *confirmState) Serialize() map[string]any {
	data, err := json.Marshal(c)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadConfirmState 读 comp state（缺失→零值态）
func loadConfirmState(sess *session.NodeSessionFacade) *confirmState {
	if v, err := sess.GetState(state.StringKey(confirmStateKey)); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			return fromConfirmMap(m)
		}
	}
	return &confirmState{}
}

// saveConfirmState 写 comp state（挂起恢复可见）
func saveConfirmState(sess *session.NodeSessionFacade, c *confirmState) {
	sess.UpdateState(map[string]any{confirmStateKey: c.Serialize()})
}

// fromConfirmMap map → 私有态（形态不符零值）
func fromConfirmMap(m map[string]any) *confirmState {
	if inner, ok := m[confirmStateKey].(map[string]any); ok {
		m = inner
	}
	c := &confirmState{}
	data, err := json.Marshal(m)
	if err != nil {
		return c
	}
	_ = json.Unmarshal(data, c)
	return c
}
