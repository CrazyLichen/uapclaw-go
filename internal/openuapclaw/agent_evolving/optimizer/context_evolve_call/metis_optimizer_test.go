package context_evolve_call

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
	contextevolveop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator/context_evolve_call"
)

type fakeMetisOptimizerLLM struct {
	reflectJSON string
}

func (f *fakeMetisOptimizerLLM) AsyncGenerate(_ context.Context, prompt string) (string, error) {
	if strings.Contains(prompt, "## Knowledge Entry Categories") {
		return "```json\n" + f.reflectJSON + "\n```", nil
	}
	return "```json\n[]\n```", nil
}

func TestMetisOptimizer_基本属性(t *testing.T) {
	opt, err := NewMetisContextEvolveOptimizer(nil, "m", WithMetisOptimizerThreshold(2))
	require.NoError(t, err)
	assert.Equal(t, "metis", opt.AlgorithmID())
	assert.Equal(t, "context", opt.Domain())
	assert.Equal(t, []string{evoschema.TaskMemoryTarget}, opt.DefaultTargets())
	assert.Equal(t, []string{evoschema.TaskCompletedSignal}, opt.SupportedSignalTypes())
	assert.Equal(t, 2, opt.threshold)
}

func TestMetisOptimizer_Backward与Step(t *testing.T) {
	reflector := &fakeMetisOptimizerLLM{
		reflectJSON: `[{"action":"create","id":"env1","label":"ENVIRONMENT","content":"fact","source":"success"}]`,
	}
	opt, err := NewMetisContextEvolveOptimizer(nil, "m", WithMetisOptimizerReflector(reflector))
	require.NoError(t, err)

	op := contextevolveop.NewMetisContextEvolveOperator("u1")
	state := &metis.EvolveState{}
	var opIfc operator.Operator = op
	n := opt.Bind(
		map[string]operator.Operator{op.OperatorID(): opIfc},
		[]string{evoschema.TaskMemoryTarget},
		map[string]any{contracts.ScopeStatesConfigKey: map[string]any{"u1": state}},
	)
	require.Equal(t, 1, n)

	sig := signal.MakeEvolutionSignal(
		evoschema.TaskCompletedSignal, "", "task query",
		signal.WithContext(map[string]any{
			"task_id":          "t1",
			"query":            "task query",
			"outcome":          "Success",
			"selected_tip_ids": []string{"plan_x"},
			"trajectory_text":  "[step 1 | tool]\ntool: t",
		}),
	)
	require.NoError(t, opt.Backward(context.Background(), []*signal.EvolutionSignal{sig}))

	// 梯度已写入 parameter
	grad := opt.Parameters()[op.OperatorID()].GetGradient(evoschema.TaskMemoryTarget)
	delta, ok := grad.(*metis.MetisMemoryDelta)
	require.True(t, ok)
	assert.Equal(t, "u1", delta.UserID)
	assert.Equal(t, "t1", delta.TaskID)
	assert.Equal(t, []string{"env1"}, delta.NewTipIDs)
	assert.Len(t, delta.State.Tips, 1)

	updates, err := opt.Step()
	require.NoError(t, err)
	key := evoschema.UpdateKey{op.OperatorID(), evoschema.TaskMemoryTarget}
	raw, exists := updates[key]
	require.True(t, exists)
	var upd evoschema.UpdateValue
	switch v := raw.(type) {
	case evoschema.UpdateValue:
		upd = v
	default:
		t.Fatalf("unexpected update type %T", raw)
	}
	assert.Equal(t, evoschema.UpdateModeAppend, upd.Mode)
	assert.Equal(t, evoschema.UpdateEffectState, upd.Effect)
	require.NotNil(t, upd.ChangeType)
	assert.Equal(t, evoschema.TaskMemoryEntry, *upd.ChangeType)
	assert.Equal(t, "u1", upd.Metadata["scope_id"])
	assert.Equal(t, "t1", upd.Metadata["task_id"])
}

func TestMetisOptimizer_缺scope_states报错(t *testing.T) {
	reflector := &fakeMetisOptimizerLLM{reflectJSON: "[]"}
	opt, err := NewMetisContextEvolveOptimizer(nil, "m", WithMetisOptimizerReflector(reflector))
	require.NoError(t, err)
	op := contextevolveop.NewMetisContextEvolveOperator("u2")
	var opIfc operator.Operator = op
	n := opt.Bind(
		map[string]operator.Operator{op.OperatorID(): opIfc},
		nil,
		nil,
	)
	require.Equal(t, 1, n)
	sig := signal.MakeEvolutionSignal(evoschema.TaskCompletedSignal, "", "q")
	err = opt.Backward(context.Background(), []*signal.EvolutionSignal{sig})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scope_states missing")
}
