package state

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiagnosisPendingState_序列化往返 pending 态 map 往返还原（唯一映射点惯例同
// DiagnosisState.Serialize/FromMap；payload 内层 map 键值保真）。
func TestDiagnosisPendingState_序列化往返(t *testing.T) {
	p := &DiagnosisPendingState{
		InteractionPayload: map[string]any{
			"request_id": "r1",
			"questions":  []any{"偶发还是必现？"},
		},
		ComponentID:     "confirm_node",
		InteractionType: "chat.ask_user_question",
	}
	got := DiagnosisPendingFromMap(p.Serialize())
	require.NotNil(t, got)
	assert.Equal(t, p.ComponentID, got.ComponentID)
	assert.Equal(t, p.InteractionType, got.InteractionType)
	assert.Equal(t, "r1", got.InteractionPayload["request_id"])
}

// TestDiagnosisPendingFromMap_空输入 空输入返回 nil（调用方按无 pending 处理）。
func TestDiagnosisPendingFromMap_空输入(t *testing.T) {
	assert.Nil(t, DiagnosisPendingFromMap(nil))
	assert.Nil(t, DiagnosisPendingFromMap(map[string]any{}))
}
