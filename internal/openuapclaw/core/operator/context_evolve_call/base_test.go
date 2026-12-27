package context_evolve_call

import (
	"testing"

	"github.com/stretchr/testify/assert"

	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
)

func TestContextEvolveOperator_Preview校验与记录(t *testing.T) {
	called := false
	op := NewContextEvolveOperator("u1", func(target string, _ any) {
		called = true
		assert.Equal(t, "experiences", target)
	})
	assert.Equal(t, "context_evolve_u1", op.OperatorID())
	assert.Equal(t, "u1", op.ScopeID())
	op.SetParameter("experiences", map[string]any{"x": 1})
	assert.False(t, called, "无策略 target 不应触发回调")

	allowed := [][2]string{{evoschema.AppendMode, evoschema.StateEffect}}
	op = NewContextEvolveOperatorWithPolicies("u1", map[string]UpdatePolicy{
		"experiences": {Allowed: allowed, Kind: "experience", Path: "library"},
	}, WithParameterUpdatedCallback(func(target string, _ any) {
		called = true
		assert.Equal(t, "experiences", target)
	}))
	op.SetParameter("experiences", map[string]any{"x": 1})
	assert.True(t, called)
	op.SetParameter("experiences", nil)
	op.SetParameter("nope", 1)

	ok := op.PreviewUpdate("experiences", evoschema.UpdateValue{
		Payload: map[string]any{"a": 1}, Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState,
	})
	assert.True(t, ok.Applied)
	assert.Len(t, ok.Records, 1)
	assert.Equal(t, "local_apply_completed", *ok.LifecycleStage)
	assert.Equal(t, "u1", ok.Metadata["scope_id"])
	assert.Equal(t, "library", op.GetTunables()["experiences"].Path)
	assert.Equal(t, "experience", string(op.GetTunables()["experiences"].Kind))
	assert.Equal(t, map[string]any{"type": "delta"}, op.GetTunables()["experiences"].Constraint)

	rej := op.PreviewUpdate("experiences", evoschema.UpdateValue{Mode: evoschema.UpdateModeReplace, Effect: evoschema.UpdateEffectState})
	assert.False(t, rej.Applied)
	assert.NotEmpty(t, rej.Errors)
	missing := op.PreviewUpdate("nope", evoschema.UpdateValue{Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState})
	assert.False(t, missing.Applied)
	assert.Contains(t, missing.Errors[0], "unsupported target")
	noPayload := op.PreviewUpdate("experiences", evoschema.UpdateValue{Payload: nil, Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState})
	assert.False(t, noPayload.Applied)
	assert.Empty(t, noPayload.Records)
	assert.Empty(t, op.GetState())
	op.LoadState(map[string]any{"a": 1})
}

func TestContextEvolveOperator_ApplyUpdate路由Preview(t *testing.T) {
	op := NewContextEvolveOperatorWithPolicies("u1", map[string]UpdatePolicy{
		"task_memory": {Allowed: [][2]string{{evoschema.AppendMode, evoschema.StateEffect}}},
	})
	res := op.ApplyUpdate("task_memory", evoschema.UpdateValue{Payload: "x", Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState})
	assert.True(t, res.Applied)
	assert.Equal(t, []any{"x"}, res.Records)
}
