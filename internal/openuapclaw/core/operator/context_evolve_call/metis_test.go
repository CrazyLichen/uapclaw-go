package context_evolve_call

import (
	"testing"

	"github.com/stretchr/testify/assert"

	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
)

func TestMetisContextEvolveOperator_策略(t *testing.T) {
	op := NewMetisContextEvolveOperator("user-1")
	assert.Equal(t, "metis_context_evolve_user-1", op.OperatorID())
	tun := op.GetTunables()
	spec := tun[evoschema.TaskMemoryTarget]
	assert.Equal(t, "task_memory", string(spec.Kind))
	assert.Equal(t, "library", spec.Path)
	assert.Equal(t, map[string]any{"type": "delta"}, spec.Constraint)
	res := op.PreviewUpdate(evoschema.TaskMemoryTarget, evoschema.UpdateValue{
		Payload: "delta", Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState,
	})
	assert.True(t, res.Applied)
	assert.Equal(t, "user-1", res.Metadata["scope_id"])
	rej := op.PreviewUpdate(evoschema.TaskMemoryTarget, evoschema.UpdateValue{
		Payload: "delta", Mode: evoschema.UpdateModeReplace, Effect: evoschema.UpdateEffectState,
	})
	assert.False(t, rej.Applied)
}
