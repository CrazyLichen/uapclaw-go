package settle

import (
	"testing"

	"github.com/stretchr/testify/assert"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// TestLookupAction_三表项 表驱动查表（spec 31.8 §5.2；key=(scope, Citations 非空)）
func TestLookupAction_三表项(t *testing.T) {
	cases := []struct {
		scope diagstate.DiagnosisScope
		cited bool
		want  settleAction
	}{
		{diagstate.ScopeHistory, true, actHitCount},
		{diagstate.ScopeBusiness, false, actNewCase},
		{diagstate.ScopeAgent, false, actNewCaseEvolve},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, LookupAction(c.scope, c.cited), "%s cited=%v", c.scope, c.cited)
	}
	// history 无引用（异常态）→ 按 business 表项兜底（新案例）
	assert.Equal(t, actNewCase, LookupAction(diagstate.ScopeHistory, false))
}

// TestEntryOf_执行属性 三表项的抽取/演进信号开关与 spec §5.2 表一致
func TestEntryOf_执行属性(t *testing.T) {
	hit := EntryOf(actHitCount)
	assert.False(t, hit.extract, "hit_count 路径零重抽")
	assert.False(t, hit.evolution)

	biz := EntryOf(actNewCase)
	assert.True(t, biz.extract)
	assert.False(t, biz.evolution, "business 路径无演进信号")

	agent := EntryOf(actNewCaseEvolve)
	assert.True(t, agent.extract)
	assert.True(t, agent.evolution, "agent 路径触发演进信号")
}
