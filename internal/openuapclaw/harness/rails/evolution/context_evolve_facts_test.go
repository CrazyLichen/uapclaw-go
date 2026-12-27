package evolution

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEvolutionSnapshot_ContextEvolveFacts可选(t *testing.T) {
	snap := &EvolutionSnapshot{}
	assert.Nil(t, snap.ContextEvolve)
	facts := &ContextEvolveFacts{
		TaskID:           "t1",
		Query:            "q",
		Outcome:          "Success",
		EvolutionContext: map[string]any{"selected_tip_ids": []string{"a"}},
	}
	snap.ContextEvolve = facts
	assert.Equal(t, "t1", snap.ContextEvolve.TaskID)
	assert.Equal(t, "q", snap.ContextEvolve.Query)
	assert.Equal(t, "Success", snap.ContextEvolve.Outcome)
}
