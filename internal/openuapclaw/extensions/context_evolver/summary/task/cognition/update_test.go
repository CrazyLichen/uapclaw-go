package cognition

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

type fakeSumLLM struct {
	responses []string
	calls     int
}

func (f *fakeSumLLM) Generate(_ context.Context, _ string, _ ...cecontext.GenerateOption) (string, error) {
	if f.calls >= len(f.responses) {
		return "", assert.AnError
	}
	resp := f.responses[f.calls]
	f.calls++
	return resp, nil
}

type fakeSumEmbedding struct{}

func (f *fakeSumEmbedding) Embed(_ context.Context, _ string) ([]float64, error) {
	return []float64{1, 0}, nil
}
func (f *fakeSumEmbedding) EmbedBatch(_ context.Context, texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range texts {
		out[i] = []float64{1, 0}
	}
	return out, nil
}

func TestSafeJSONLoads_围栏与回退(t *testing.T) {
	assert.Equal(t, map[string]any{"a": float64(1)}, SafeJSONLoads("```json\n{\"a\":1}\n```"))
	assert.Equal(t, map[string]any{"b": float64(2)}, SafeJSONLoads("prose {\"b\":2} tail"))
	assert.Empty(t, SafeJSONLoads("no json"))
}

func TestCognitionSummaryFlow(t *testing.T) {
	llm := &fakeSumLLM{responses: []string{
		`{"domain":"python","intent":"debugging","other":"pdb"}`,
		`{"description":"debugging with pdb","experience":["use pdb"]}`,
	}}
	sc := cecontext.NewServiceContext()
	vs := vector_store.NewMemoryVectorStore()
	sc.RegisterService("vector_store", vs)
	sc.RegisterService("embedding_model", &fakeSumEmbedding{})
	sc.RegisterService("llm", llm)
	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", "u1")
	rc.Set("query", "debug python")
	rc.Set("trajectories", []string{"step1", "step2"})
	rc.Set("is_correct", []bool{false, true})
	rc.Set("score", []float64{0, 1})
	rc.Set("query_attributes", map[string]any{"domain": "python", "intent": "debugging", "other": "pdb"})
	rc.Set("attribute_schema", map[string]any{"domain": []any{"python"}, "intent": []any{"debugging"}, "other": []any{"pdb"}})

	require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
	bestTraj, _ := cecontext.GetTyped[string](rc, "best_trajectory")
	assert.Equal(t, "step2", bestTraj)
	bestCorrect := rc.Get("best_is_correct")
	assert.Equal(t, true, bestCorrect)
	finalAttrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
	assert.Equal(t, "python", finalAttrs["domain"])

	require.NoError(t, NewGenerateExperienceOp(sc).Execute(context.Background(), rc))
	desc, _ := cecontext.GetTyped[string](rc, "generated_description")
	exp, _ := cecontext.GetTyped[[]string](rc, "generated_experience")
	assert.Equal(t, "debugging with pdb", desc)
	assert.Equal(t, []string{"use pdb"}, exp)

	require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
	memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
	require.Len(t, memories, 1)
	memIDs, _ := cecontext.GetTyped[[]string](rc, "memory_ids")
	require.Len(t, memIDs, 1)
	assert.Equal(t, 1, vs.Count())
	assert.Contains(t, memIDs[0], "cognition_u1_")

	require.NoError(t, NewPersistMemoryOp(sc, nil).Execute(context.Background(), rc))
	persistCount, _ := cecontext.GetTyped[int](rc, "persist_count")
	assert.Equal(t, 1, persistCount)
}

func TestCognitionSummary_无LLM与缺失输入(t *testing.T) {
	sc := cecontext.NewServiceContext()
	rc := cecontext.NewRuntimeContext()
	rc.Set("query", "q")
	rc.Set("trajectories", []string{"t"})
	rc.Set("attribute_schema", map[string]any{"domain": []any{}, "intent": []any{}, "other": []any{}})
	rc.Set("query_attributes", map[string]any{"domain": nil, "intent": nil, "other": nil})
	require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
	finalAttrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
	assert.Nil(t, finalAttrs["domain"])
	require.NoError(t, NewGenerateExperienceOp(sc).Execute(context.Background(), rc))
	desc, _ := cecontext.GetTyped[string](rc, "generated_description")
	assert.Equal(t, "LLM not available.", desc)
	require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
	memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
	assert.Empty(t, memories)
	require.NoError(t, NewPersistMemoryOp(sc, nil).Execute(context.Background(), rc))
	persistCount, _ := cecontext.GetTyped[int](rc, "persist_count")
	assert.Equal(t, 0, persistCount)
}
