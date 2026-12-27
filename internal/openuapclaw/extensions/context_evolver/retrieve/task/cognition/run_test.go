package cognition

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

type fakeCogLLM struct {
	responses []string
	calls     int
}

func (f *fakeCogLLM) Generate(_ context.Context, _ string, _ ...cecontext.GenerateOption) (string, error) {
	if f.calls >= len(f.responses) {
		return "", errors.New("no response")
	}
	resp := f.responses[f.calls]
	f.calls++
	return resp, nil
}

type fakeCogEmbedding struct{}

func (f *fakeCogEmbedding) Embed(_ context.Context, _ string) ([]float64, error) {
	return []float64{1, 0}, nil
}
func (f *fakeCogEmbedding) EmbedBatch(_ context.Context, texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range texts {
		out[i] = []float64{1, 0}
	}
	return out, nil
}

func newCogServiceContext(llm cecontext.LLMService) (*cecontext.ServiceContext, *vector_store.MemoryVectorStore) {
	sc := cecontext.NewServiceContext()
	vs := vector_store.NewMemoryVectorStore()
	sc.RegisterService("vector_store", vs)
	sc.RegisterService("embedding_model", &fakeCogEmbedding{})
	if llm != nil {
		sc.RegisterService("llm", llm)
	}
	return sc, vs
}

func TestCognitionRetrieveFlow_全链路(t *testing.T) {
	llm := &fakeCogLLM{responses: []string{
		`{"domain":"python","intent":"debugging","other":"pdb"}`,
		`[]`,
		`{"domain":"python","intent":"debugging","other":"pdb"}`,
	}}
	sc, vs := newCogServiceContext(llm)
	cog := ceschema.CognitionMemory{
		BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"},
		ID:         "c1", Query: "debug python", Description: "use pdb", Experience: []string{"use pdb.set_trace"},
		Attributes: map[string]any{"domain": "python", "intent": "debugging", "other": "pdb"},
	}
	node := cog.ToVectorNode()
	node.Embedding = []float64{1, 0}
	require.NoError(t, vs.Upsert(context.Background(), node))

	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", "u1")
	rc.Set("query", "how debug python")
	require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
	schema, _ := cecontext.GetTyped[map[string]any](rc, "attribute_schema")
	require.Contains(t, schema, "domain")
	all, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "all_cognitions")
	require.Len(t, all, 1)

	require.NoError(t, NewClassifyQueryOp(sc).Execute(context.Background(), rc))
	attrs, _ := cecontext.GetTyped[map[string]any](rc, "query_attributes")
	assert.Equal(t, "python", attrs["domain"])
	assert.Equal(t, "pdb", attrs["other"])

	require.NoError(t, NewRecallCognitionOp(sc, 5).Execute(context.Background(), rc))
	recalled, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	require.Len(t, recalled, 1)

	require.NoError(t, NewRerankCognitionOp(sc, 5).Execute(context.Background(), rc))
	selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
	require.Len(t, selected, 1)

	require.NoError(t, NewRewriteMemoryOp(sc).Execute(context.Background(), rc))
	memStr, _ := cecontext.GetTyped[string](rc, "memory_string")
	assert.Contains(t, memStr, "- [1]: use pdb.set_trace")
	items, _ := cecontext.GetTyped[[]ceschema.MemoryItem](rc, "retrieved_memories")
	require.Len(t, items, 1)
	_, ok := items[0].(ceschema.CognitionRetrievedMemory)
	assert.True(t, ok)
}

func TestCognitionRetrieve_空库与无LLM保底(t *testing.T) {
	sc, _ := newCogServiceContext(nil)
	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", "u1")
	rc.Set("query", "q")
	require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
	require.NoError(t, NewClassifyQueryOp(sc).Execute(context.Background(), rc))
	attrs, _ := cecontext.GetTyped[map[string]any](rc, "query_attributes")
	assert.Nil(t, attrs["domain"])
	require.NoError(t, NewRecallCognitionOp(sc, 5).Execute(context.Background(), rc))
	recalled, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	assert.Empty(t, recalled)
	require.NoError(t, NewRewriteMemoryOp(sc).Execute(context.Background(), rc))
	memStr, _ := cecontext.GetTyped[string](rc, "memory_string")
	assert.Equal(t, "", memStr)
}

func TestCognitionRetrieve_Classify冲突回落(t *testing.T) {
	llm := &fakeCogLLM{responses: []string{
		`{"domain":null,"intent":null,"other":null}`,
		`{"domain":null,"intent":null,"other":null}`,
		`{"domain":null,"intent":null,"other":null}`,
		`{"domain":null,"intent":null,"other":null}`,
		`{"domain":null,"intent":null,"other":null}`,
	}}
	sc, _ := newCogServiceContext(llm)
	rc := cecontext.NewRuntimeContext()
	rc.Set("query", "q")
	rc.Set("attribute_schema", map[string]any{"domain": []any{}, "intent": []any{}, "other": []any{}})
	require.NoError(t, NewClassifyQueryOp(sc).Execute(context.Background(), rc))
	attrs, _ := cecontext.GetTyped[map[string]any](rc, "query_attributes")
	assert.Equal(t, "Unclassified", attrs["other"])
}

func TestCognitionRetrieve_RecallFallback与Rerank过滤(t *testing.T) {
	sc, vs := newCogServiceContext(nil)
	cog := ceschema.CognitionMemory{
		BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"}, ID: "c1",
		Query: "q", Description: "d", Experience: []string{"e"}, Attributes: map[string]any{"domain": "x"},
	}
	node := cog.ToVectorNode()
	node.Embedding = []float64{1, 0}
	require.NoError(t, vs.Upsert(context.Background(), node))
	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", "u1")
	rc.Set("x", 1)
	require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
	rc.Set("query_attributes", map[string]any{"domain": "nomatch"})
	require.NoError(t, NewRecallCognitionOp(sc, 5).Execute(context.Background(), rc))
	recalled, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	require.Len(t, recalled, 1, "无匹配时回退全量候选")
	// rerank with > topK candidate triggers LLM path; no llm -> topK slice
	rc.Set("recalled_cognitions", []*ceschema.CognitionMemory{recalled[0], recalled[0]})
	require.NoError(t, NewRerankCognitionOp(sc, 1).Execute(context.Background(), rc))
	selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
	assert.Len(t, selected, 1)
	_ = coreschema.VectorNode{}
}
