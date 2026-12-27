package metis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMetisLLMPolicy_默认值(t *testing.T) {
	assert.Equal(t, 120.0, MetisLLMPolicy.AttemptTimeoutSecs)
	assert.Equal(t, 300.0, MetisLLMPolicy.TotalBudgetSecs)
	assert.Equal(t, 2, MetisLLMPolicy.MaxAttempts)
	r := NewMetisReflectorLLM(nil, "m")
	assert.Equal(t, "m", r.model)
	assert.Equal(t, MetisLLMPolicy, r.policy)
}
