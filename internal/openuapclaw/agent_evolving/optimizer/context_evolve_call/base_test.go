package context_evolve_call

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
)

type fakeOperatorForBase struct {
	operator.Operator
	id       string
	tunables map[string]operator.TunableSpec
}

func (f *fakeOperatorForBase) OperatorID() string { return f.id }
func (f *fakeOperatorForBase) GetTunables() map[string]operator.TunableSpec {
	return f.tunables
}

func TestContextEvolveOptimizerBase_构造校验与默认值(t *testing.T) {
	_, err := NewContextEvolveOptimizerBase("", nil)
	require.Error(t, err)

	base, err := NewContextEvolveOptimizerBase("metis", nil)
	require.NoError(t, err)
	assert.Equal(t, "metis", base.AlgorithmID())
	assert.Equal(t, "context", base.Domain())
	assert.Equal(t, []string{evoschema.TaskCompletedSignal}, base.SupportedSignalTypes())
	assert.True(t, base.RequiresForwardData())
	assert.Empty(t, base.DefaultTargets())
	assert.Empty(t, base.ScopeStates())
}

func TestContextEvolveOptimizerBase_Backward过滤信号(t *testing.T) {
	base, err := NewContextEvolveOptimizerBase("metis", []string{evoschema.TaskCompletedSignal})
	require.NoError(t, err)
	op := &fakeOperatorForBase{
		id: "op-1",
		tunables: map[string]operator.TunableSpec{
			evoschema.TaskMemoryTarget: {Name: evoschema.TaskMemoryTarget},
		},
	}
	n := base.Bind(map[string]operator.Operator{op.id: op}, []string{evoschema.TaskMemoryTarget}, nil)
	require.Equal(t, 1, n)

	var lastSignals []*signal.EvolutionSignal
	base.SetHooks(func(_ context.Context, _ []*trajectory.Trajectory, sigs []*signal.EvolutionSignal) error {
		lastSignals = sigs
		return nil
	}, nil)

	sig1 := signal.MakeEvolutionSignal(evoschema.TaskCompletedSignal, "", "q1")
	sig2 := signal.MakeEvolutionSignal("other_signal", "", "q2")
	require.NoError(t, base.Backward(context.Background(), []*signal.EvolutionSignal{sig1, sig2}))
	require.Len(t, lastSignals, 1)
	assert.Equal(t, "q1", lastSignals[0].Excerpt)

	// 无匹配信号不调用 Evolve
	base.SetHooks(func(_ context.Context, _ []*trajectory.Trajectory, _ []*signal.EvolutionSignal) error {
		t.Fatal("Evolve should not be called")
		return errors.New("unexpected")
	}, nil)
	require.NoError(t, base.Backward(context.Background(), []*signal.EvolutionSignal{sig2}))
}

func TestContextEvolveOptimizerBase_Bind捕获scopeStates(t *testing.T) {
	base, err := NewContextEvolveOptimizerBase("metis", nil)
	require.NoError(t, err)
	op := &fakeOperatorForBase{
		id: "op-1",
		tunables: map[string]operator.TunableSpec{
			evoschema.TaskMemoryTarget: {Name: evoschema.TaskMemoryTarget},
		},
	}
	state := map[string]any{"tips": []string{"t1"}}
	n := base.Bind(
		map[string]operator.Operator{op.id: op},
		[]string{evoschema.TaskMemoryTarget},
		map[string]any{ScopeStatesConfigKey: map[string]any{"u1": state}},
	)
	require.Equal(t, 1, n)
	got := base.ScopeStates()
	require.Contains(t, got, "u1")
	assert.Equal(t, state, got["u1"])
	// 返回副本，修改不污染内部
	got["u1"] = "changed"
	assert.Equal(t, state, base.ScopeStates()["u1"])
}

func TestContracts_默认构造(t *testing.T) {
	assert.Equal(t, "scope_states", ScopeStatesConfigKey)
	res := NewContextRetrievalResult("content", nil, nil)
	assert.NotNil(t, res.EvolutionContext)
	assert.NotNil(t, res.Metadata)
	rec := ContextEvolveRecord{ScopeID: "u1", Algorithm: "metis", Payload: 1}
	assert.Equal(t, "u1", rec.ScopeID)
}
