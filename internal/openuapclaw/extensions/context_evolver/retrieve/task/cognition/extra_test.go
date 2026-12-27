package cognition

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// errCogEmbedding 可注入失败的单条/批量 Embedding 测试替身。
type errCogEmbedding struct {
	embedErr      error
	embedBatchErr error
}

func (f *errCogEmbedding) Embed(context.Context, string) ([]float64, error) {
	if f.embedErr != nil {
		return nil, f.embedErr
	}
	return []float64{1, 0}, nil
}

func (f *errCogEmbedding) EmbedBatch(_ context.Context, texts []string) ([][]float64, error) {
	if f.embedBatchErr != nil {
		return nil, f.embedBatchErr
	}
	out := make([][]float64, len(texts))
	for i := range texts {
		out[i] = []float64{1, 0}
	}
	return out, nil
}

// errCogVectorStore 可注入 Search 错误的 VectorStore 测试替身。
type errCogVectorStore struct {
	*vector_store.MemoryVectorStore
	searchErr   error
	searchNodes []*coreschema.VectorNode
}

func (s *errCogVectorStore) Search(context.Context, []float64, int, map[string]any) ([]*coreschema.VectorNode, error) {
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	return s.searchNodes, nil
}

// TestCognitionRetrieve_Helpers 覆盖 run.go 辅助函数边界。
func TestCognitionRetrieve_Helpers(t *testing.T) {
	assert.Equal(t, `{"a":1}`, stripJSON("  ```json\n{\"a\":1}\n```  "))
	assert.Equal(t, `{"a":1}`, stripJSON("```\n{\"a\":1}\n```"))
	assert.Equal(t, `{"a":1}`, stripJSON("{\"a\":1}"))

	obj, err := parseJSONObject("null")
	require.NoError(t, err)
	assert.Empty(t, obj)
	_, err = parseJSONObject("bad")
	require.Error(t, err)
	assert.Equal(t, "null", jsonText(func() {}))
	assert.Contains(t, jsonText(map[string]any{"a": "中文"}), "中文")
	assert.Equal(t, "[]", jsonTextIndent(func() {}))
	assert.Contains(t, jsonTextIndent(map[string]any{"a": 1}), "\n  ")
	assert.Equal(t, []string{"a", "b"}, sortedKeys(map[string]any{"b": 1, "a": 2}))

	rc := cecontext.NewRuntimeContext()
	fallback := map[string]any{"x": 1}
	assert.Equal(t, fallback, getStringAnyMap(rc, "missing", fallback))
	rc.Set("present", map[string]any{"y": 2})
	assert.Equal(t, map[string]any{"y": 2}, getStringAnyMap(rc, "present", fallback))

	assert.True(t, containsAttrValue([]string{"a", "b"}, "b"))
	assert.False(t, containsAttrValue("not-list", "a"))
	assert.Equal(t, []any{"a", "b"}, anySlice([]string{"a", "b"}))
	assert.Empty(t, anySlice(123))
	assert.True(t, attrEqual(nil, nil))
	assert.False(t, attrEqual(nil, "x"))
	assert.False(t, attrEqual("x", nil))
	assert.True(t, attrEqual(1, "1"))

	assert.Equal(t, []float64{1, 0}, cosineScores([][]float64{{1, 0}, {0, 0}}, []float64{1, 0}))
	assert.Equal(t, []float64{0}, cosineScores([][]float64{{1, 2}}, []float64{0, 0}))
	nan := math.NaN()
	assert.Equal(t, []float64{0}, cosineScores([][]float64{{nan, 1}}, []float64{1, 0}))
	assert.InDelta(t, 1/math.Sqrt(5), cosineScores([][]float64{{1}}, []float64{1, 2})[0], 1e-9)
	assert.Equal(t, 5.0, norm([]float64{3, 4}))
}

// TestCognitionRetrieve_Constructors 覆盖 topK 缺省兜底。
func TestCognitionRetrieve_Constructors(t *testing.T) {
	sc := cecontext.NewServiceContext()
	assert.Equal(t, defaultTopK, NewRecallCognitionOp(sc, 0).topK)
	assert.Equal(t, defaultTopK, NewRerankCognitionOp(sc, -1).topK)
	assert.Equal(t, 3, NewRecallCognitionOp(sc, 3).topK)
	assert.Equal(t, 4, NewRerankCognitionOp(sc, 4).topK)
}

// TestCognitionLoadSchema_Branches 覆盖无向量库、检索错误、nil 节点与属性去重。
func TestCognitionLoadSchema_Branches(t *testing.T) {
	t.Run("无向量库", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
		got, _ := cecontext.GetTyped[map[string]any](rc, "attribute_schema")
		assert.Contains(t, got, "domain")
		all, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "all_cognitions")
		assert.Empty(t, all)
	})
	t.Run("检索错误", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		store := &errCogVectorStore{MemoryVectorStore: vector_store.NewMemoryVectorStore(), searchErr: errors.New("search fail")}
		sc.RegisterService("vector_store", store)
		rc := cecontext.NewRuntimeContext()
		rc.Set("user_id", "u1")
		require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
	})
	t.Run("nil 节点与属性去重", func(t *testing.T) {
		cog := ceschema.CognitionMemory{
			BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"}, ID: "c1",
			Attributes: map[string]any{
				"domain": "python",
				"other":  nil,
				"new":    "v",
			},
		}
		node := cog.ToVectorNode()
		cog2 := ceschema.CognitionMemory{
			BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"}, ID: "c2",
			Attributes: map[string]any{"domain": "python"},
		}
		sc := cecontext.NewServiceContext()
		store := &errCogVectorStore{
			MemoryVectorStore: vector_store.NewMemoryVectorStore(),
			searchNodes:       []*coreschema.VectorNode{nil, node, cog2.ToVectorNode()},
		}
		sc.RegisterService("vector_store", store)
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewLoadSchemaOp(sc).Execute(context.Background(), rc))
		schema, _ := cecontext.GetTyped[map[string]any](rc, "attribute_schema")
		assert.Contains(t, schema, "new")
		assert.Equal(t, []any{"python"}, schema["domain"])
		assert.Equal(t, []any{}, schema["other"])
	})
}

// TestCognitionClassifyQuery_ParseRetryAndExhaust 覆盖 JSON 解析失败重试与耗尽回落。
func TestCognitionClassifyQuery_ParseRetryAndExhaust(t *testing.T) {
	t.Run("一次解析失败后成功", func(t *testing.T) {
		llm := &fakeCogLLM{responses: []string{"not json", `{"domain":"python","intent":"d","other":"x"}`}}
		sc, _ := newCogServiceContext(llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("query", "q")
		require.NoError(t, NewClassifyQueryOp(sc).Execute(context.Background(), rc))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "query_attributes")
		assert.Equal(t, "python", attrs["domain"])
		assert.Equal(t, 2, llm.calls)
	})
	t.Run("全部失败回落", func(t *testing.T) {
		llm := &fakeCogLLM{responses: []string{"bad", "bad", "bad", "bad", "bad"}}
		sc, _ := newCogServiceContext(llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("query", "q")
		require.NoError(t, NewClassifyQueryOp(sc).Execute(context.Background(), rc))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "query_attributes")
		assert.Equal(t, "Unclassified", attrs["other"])
		assert.Equal(t, 5, llm.calls)
	})
}

// TestCognitionRecall_AttributeMatchesAndSemanticOther 覆盖精确/部分匹配与语义 other 匹配分支。
func TestCognitionRecall_AttributeMatchesAndSemanticOther(t *testing.T) {
	sc, _ := newCogServiceContext(nil)
	rc := cecontext.NewRuntimeContext()
	c1 := &ceschema.CognitionMemory{ID: "c1", Attributes: map[string]any{"domain": "python", "intent": "debug"}}
	c2 := &ceschema.CognitionMemory{ID: "c2", Attributes: map[string]any{"domain": "go", "intent": "debug"}}
	c3 := &ceschema.CognitionMemory{ID: "c3", Attributes: map[string]any{"domain": "python", "intent": "build"}}
	rc.Set("all_cognitions", []*ceschema.CognitionMemory{c1, c2, c3})
	rc.Set("attribute_schema", map[string]any{
		"domain": []any{"python", "go"},
		"other":  []any{"a", "b", "c"},
	})
	rc.Set("query_attributes", map[string]any{"domain": "python", "intent": "debug", "other": ""})
	require.NoError(t, NewRecallCognitionOp(sc, 2).Execute(context.Background(), rc))
	recalled, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	require.Len(t, recalled, 1)
	assert.Equal(t, "c1", recalled[0].ID)

	// 无精确匹配 → 任一结构化属性匹配即可（c1,c2,c3 至少匹配属性）
	rc.Set("query_attributes", map[string]any{"domain": "nomatch", "intent": "debug"})
	require.NoError(t, NewRecallCognitionOp(sc, 2).Execute(context.Background(), rc))
	recalled, _ = cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	require.Len(t, recalled, 2)
	assert.Equal(t, "c1", recalled[0].ID)
	assert.Equal(t, "c2", recalled[1].ID)

	// other 语义 topK 截断（existingOthers len 3 > topK 2）
	c4 := &ceschema.CognitionMemory{ID: "c4", Attributes: map[string]any{"other": "a"}}
	c5 := &ceschema.CognitionMemory{ID: "c5", Attributes: map[string]any{"other": "c"}}
	rc.Set("all_cognitions", []*ceschema.CognitionMemory{c4, c5})
	rc.Set("query_attributes", map[string]any{"other": "a"})
	require.NoError(t, NewRecallCognitionOp(sc, 2).Execute(context.Background(), rc))
	recalled, _ = cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	require.Len(t, recalled, 1)
	assert.Equal(t, "c4", recalled[0].ID)

	// 无 query_attributes → 全量回落
	rc.Set("query_attributes", nil)
	require.NoError(t, NewRecallCognitionOp(sc, 2).Execute(context.Background(), rc))
	recalled, _ = cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	assert.Len(t, recalled, 2)
}

// TestCognitionRecall_SemanticEmbeddingErrors 覆盖语义 other 匹配时 embed/batch 失败回退全部 other。
func TestCognitionRecall_SemanticEmbeddingErrors(t *testing.T) {
	cases := []struct {
		name string
		emb  *errCogEmbedding
	}{
		{"单条 embed 失败", &errCogEmbedding{embedErr: errors.New("embed fail")}},
		{"批量 embed 失败", &errCogEmbedding{embedBatchErr: errors.New("batch fail")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := cecontext.NewServiceContext()
			sc.RegisterService("embedding_model", tc.emb)
			rc := cecontext.NewRuntimeContext()
			c3 := &ceschema.CognitionMemory{ID: "c3", Attributes: map[string]any{"other": "c"}}
			rc.Set("all_cognitions", []*ceschema.CognitionMemory{c3})
			rc.Set("attribute_schema", map[string]any{"other": []any{"a", "b", "c"}})
			rc.Set("query_attributes", map[string]any{"other": "a"})
			require.NoError(t, NewRecallCognitionOp(sc, 2).Execute(context.Background(), rc))
			recalled, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
			require.Len(t, recalled, 1, "embedding 失败应保留全部 existing others")
			assert.Equal(t, "c3", recalled[0].ID)
		})
	}
}

// TestCognitionRerank_LLMPaths 覆盖重排成功/重试/过滤/耗尽与无 LLM 路径。
func TestCognitionRerank_LLMPaths(t *testing.T) {
	newRerankRC := func() *cecontext.RuntimeContext {
		rc := cecontext.NewRuntimeContext()
		rc.Set("query", "q")
		rc.Set("recalled_cognitions", []*ceschema.CognitionMemory{
			{ID: "c1"}, {ID: "c2"}, {ID: "c3"},
		})
		return rc
	}
	t.Run("LLM 成功但过滤非法 ID 且保持相关顺序", func(t *testing.T) {
		llm := &fakeCogLLM{responses: []string{`["c2","bogus","c1"]`}}
		sc, _ := newCogServiceContext(llm)
		rc := newRerankRC()
		require.NoError(t, NewRerankCognitionOp(sc, 2).Execute(context.Background(), rc))
		selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
		require.Len(t, selected, 2)
		assert.Equal(t, "c1", selected[0].ID)
		assert.Equal(t, "c2", selected[1].ID)
		assert.Equal(t, 1, llm.calls)
	})
	t.Run("解析失败重试后成功", func(t *testing.T) {
		llm := &fakeCogLLM{responses: []string{"not-json", `not-list`, `["c3"]`}}
		sc, _ := newCogServiceContext(llm)
		rc := newRerankRC()
		require.NoError(t, NewRerankCognitionOp(sc, 2).Execute(context.Background(), rc))
		selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
		require.Len(t, selected, 1)
		assert.Equal(t, "c3", selected[0].ID)
		assert.Equal(t, 3, llm.calls)
	})
	t.Run("5 次失败回落 topK", func(t *testing.T) {
		llm := &fakeCogLLM{responses: []string{"bad", "bad", "bad", "bad", "bad"}}
		sc, _ := newCogServiceContext(llm)
		rc := newRerankRC()
		require.NoError(t, NewRerankCognitionOp(sc, 2).Execute(context.Background(), rc))
		selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
		require.Len(t, selected, 2)
		assert.Equal(t, "c1", selected[0].ID)
		assert.Equal(t, 5, llm.calls)
	})
	t.Run("候选数不足 topK 直接通过", func(t *testing.T) {
		sc, _ := newCogServiceContext(nil)
		rc := newRerankRC()
		require.NoError(t, NewRerankCognitionOp(sc, 5).Execute(context.Background(), rc))
		selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
		assert.Len(t, selected, 3)
	})
}
