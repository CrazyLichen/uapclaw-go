package cognition

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// fakeSumStore 可注入 Upsert 错误与自定义 GetAll 结果的 VectorStore 替身。
type fakeSumStore struct {
	*vector_store.MemoryVectorStore
	upsertErr   error
	getAllNodes []*coreschema.VectorNode
}

func (s *fakeSumStore) Upsert(ctx context.Context, node *coreschema.VectorNode) error {
	if s.upsertErr != nil {
		return s.upsertErr
	}
	return s.MemoryVectorStore.Upsert(ctx, node)
}

func (s *fakeSumStore) GetAll(filter map[string]any) []*coreschema.VectorNode {
	if s.getAllNodes != nil {
		return s.getAllNodes
	}
	return s.MemoryVectorStore.GetAll(filter)
}

// fakeSumErrEmbedding 可注入错误的 embedding 替身。
type fakeSumErrEmbedding struct {
	embedErr error
}

func (f *fakeSumErrEmbedding) Embed(context.Context, string) ([]float64, error) {
	return nil, f.embedErr
}

func (f *fakeSumErrEmbedding) EmbedBatch(context.Context, []string) ([][]float64, error) {
	return nil, f.embedErr
}

// TestCognitionSummary_Helpers 覆盖 update.go 辅助函数边界。
func TestCognitionSummary_Helpers(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, sortedKeys(map[string]any{"b": 1, "a": 2}))
	assert.Equal(t, "null", jsonText(func() {}))
	assert.Contains(t, jsonText(map[string]any{"k": "中文"}), "中文")
	assert.Equal(t, "{}", jsonTextIndent(func() {}))
	assert.Contains(t, jsonTextIndent(map[string]any{"a": 1}), "\n  ")

	rc := cecontext.NewRuntimeContext()
	assert.Empty(t, stringAnyMapFromContext(rc, "missing"))
	rc.Set("m", map[string]any{"a": 1})
	assert.Equal(t, map[string]any{"a": 1}, stringAnyMapFromContext(rc, "m"))

	rc.Set("trajectories", []string{"a", "b"})
	assert.Equal(t, []string{"a", "b"}, trajectoriesFromContext(rc))
	rc.Set("trajectories", []any{"a", nil, 2, "b"})
	assert.Equal(t, []string{"a", "2", "b"}, trajectoriesFromContext(rc))
	rc.Set("trajectories", 123)
	assert.Nil(t, trajectoriesFromContext(rc))

	rc.Set("flags", []bool{true, false})
	assert.Equal(t, []bool{true, false}, boolListFromContext(rc, "flags"))
	rc.Set("flags", []any{true, "x", false})
	assert.Equal(t, []bool{true, false, false}, boolListFromContext(rc, "flags"))
	rc.Set("flags", true)
	assert.Equal(t, []bool{true}, boolListFromContext(rc, "flags"))
	rc.Set("flags", "x")
	assert.Nil(t, boolListFromContext(rc, "flags"))

	rc.Set("scores", []float64{1.5})
	assert.Equal(t, []float64{1.5}, floatListFromContext(rc, "scores"))
	rc.Set("scores", []int{1, 2})
	assert.Equal(t, []float64{1, 2}, floatListFromContext(rc, "scores"))
	rc.Set("scores", []any{1.5, 2, true, false, "x"})
	assert.Equal(t, []float64{1.5, 2, 1, 0, 0}, floatListFromContext(rc, "scores"))
	rc.Set("scores", "x")
	assert.Nil(t, floatListFromContext(rc, "scores"))

	assert.Equal(t, "None", pyBoolRepr(nil))
	assert.Equal(t, "True", pyBoolRepr(true))
	assert.Equal(t, "False", pyBoolRepr(false))
	assert.Equal(t, "x", pyBoolRepr("x"))

	assert.Empty(t, deepCopyAnyMap(nil))
	src := map[string]any{
		"nested": map[string]any{"a": 1},
		"list":   []any{1, "x"},
		"strs":   []string{"a", "b"},
		"scalar": 3,
	}
	cp := deepCopyAnyMap(src)
	assert.Equal(t, src, cp)
	cp["nested"].(map[string]any)["a"] = 2
	cp["list"].([]any)[0] = 9
	cp["strs"].([]string)[0] = "z"
	assert.Equal(t, 1, src["nested"].(map[string]any)["a"])
	assert.Equal(t, 1, src["list"].([]any)[0])
	assert.Equal(t, "a", src["strs"].([]string)[0])
}

// TestCognitionSummary_SolutionClassifyBranches 覆盖挑选分支、重试成功/耗尽与错误回落。
func TestCognitionSummary_SolutionClassifyBranches(t *testing.T) {
	t.Run("无轨迹早退", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		assert.Nil(t, rc.Get("final_attributes"))
	})
	t.Run("无 is_correct 按最高分选且 best_is_correct=分数非零", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{`{"domain":"go"}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0", "t1"})
		rc.Set("score", []float64{0, 0.8})
		rc.Set("query", "q")
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		assert.Equal(t, "t1", rc.Get("best_trajectory"))
		assert.Equal(t, true, rc.Get("best_is_correct"))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
		assert.Equal(t, "go", attrs["domain"])
	})
	t.Run("is_correct 无 True 且分数全 0 时取首个且 best_is_correct=false", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{`{"domain":"x"}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0", "t1"})
		rc.Set("is_correct", []bool{false, false})
		rc.Set("score", []float64{0, 0})
		rc.Set("query", "q")
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		assert.Equal(t, "t0", rc.Get("best_trajectory"))
		assert.Equal(t, false, rc.Get("best_is_correct"))
	})
	t.Run("无 is_correct 无分数 best_is_correct=nil", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{`{"domain":"x"}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0"})
		rc.Set("query", "q")
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		assert.Nil(t, rc.Get("best_is_correct"))
	})
	t.Run("is_correct 索引越界回退 0 且无 schema 用默认", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{`{"domain":"x","intent":"y","other":"z"}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"only"})
		rc.Set("is_correct", []bool{false, true}) // bestIdx=1 越界 → 回退 0
		rc.Set("query", "q")
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		assert.Equal(t, "only", rc.Get("best_trajectory"))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
		assert.Equal(t, "x", attrs["domain"])
		assert.Equal(t, "y", attrs["intent"])
		assert.Equal(t, "z", attrs["other"])
	})
	t.Run("解析失败后重试成功", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{"bad", `{"domain":"go"}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0"})
		rc.Set("query", "q")
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
		assert.Equal(t, "go", attrs["domain"])
		assert.Equal(t, 2, llm.calls)
	})
	t.Run("5 次失败回落初始属性", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{"bad", "bad", "bad", "bad", "bad"}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0"})
		rc.Set("query", "q")
		rc.Set("query_attributes", map[string]any{"domain": "initial"})
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
		assert.Equal(t, "initial", attrs["domain"])
		assert.Equal(t, 5, llm.calls)
	})
	t.Run("Generate 报错重试耗尽", func(t *testing.T) {
		llm := &fakeSumLLM{} // 无响应返回 assert.AnError
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("trajectories", []string{"t0"})
		rc.Set("attribute_schema", map[string]any{"domain": []any{}})
		require.NoError(t, NewSolutionClassifyOp(sc).Execute(context.Background(), rc))
		attrs, _ := cecontext.GetTyped[map[string]any](rc, "final_attributes")
		assert.Empty(t, attrs)
	})
}

// TestCognitionSummary_GenerateExperienceBranches 覆盖无效响应、重试与耗尽回落。
func TestCognitionSummary_GenerateExperienceBranches(t *testing.T) {
	t.Run("成功过滤 null 并转字符串", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{`{"description":"ok","experience":["a",null,123]}`}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("query", "q")
		rc.Set("best_trajectory", "t")
		rc.Set("best_is_correct", true)
		require.NoError(t, NewGenerateExperienceOp(sc).Execute(context.Background(), rc))
		desc, _ := cecontext.GetTyped[string](rc, "generated_description")
		exp, _ := cecontext.GetTyped[[]string](rc, "generated_experience")
		assert.Equal(t, "ok", desc)
		assert.Equal(t, []string{"a", "123"}, exp)
	})
	t.Run("缺失 description 或 experience 重试耗尽", func(t *testing.T) {
		llm := &fakeSumLLM{responses: []string{
			`{"description":"","experience":["a"]}`,
			`{"description":"d","experience":"not-list"}`,
			`{"description":"d","experience":[]}`,
			`not-json`,
			`{"experience":["a"]}`,
		}}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		rc.Set("query", "q")
		rc.Set("best_trajectory", "t")
		require.NoError(t, NewGenerateExperienceOp(sc).Execute(context.Background(), rc))
		desc, _ := cecontext.GetTyped[string](rc, "generated_description")
		exp, _ := cecontext.GetTyped[[]string](rc, "generated_experience")
		assert.Equal(t, "The description of this task is not generated properly.", desc)
		assert.Equal(t, []string{""}, exp)
		assert.Equal(t, 5, llm.calls)
	})
	t.Run("Generate 报错重试耗尽", func(t *testing.T) {
		llm := &fakeSumLLM{}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("llm", llm)
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewGenerateExperienceOp(sc).Execute(context.Background(), rc))
		desc, _ := cecontext.GetTyped[string](rc, "generated_description")
		assert.Equal(t, "The description of this task is not generated properly.", desc)
	})
}

// TestCognitionSummary_UpdateVectorStoreBranches 覆盖缺输入/无服务/失败与成功条件。
func TestCognitionSummary_UpdateVectorStoreBranches(t *testing.T) {
	t.Run("缺失 experience 或 attributes", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
		memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		assert.Empty(t, memories)
	})
	t.Run("无 vectorStore 或 embedding", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", vector_store.NewMemoryVectorStore())
		rc := cecontext.NewRuntimeContext()
		rc.Set("generated_experience", []string{"e"})
		rc.Set("final_attributes", map[string]any{"domain": "go"})
		require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
		memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		assert.Empty(t, memories)
	})
	t.Run("embedding 失败", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", vector_store.NewMemoryVectorStore())
		sc.RegisterService("embedding_model", &fakeSumErrEmbedding{embedErr: errors.New("embed fail")})
		rc := cecontext.NewRuntimeContext()
		rc.Set("generated_experience", []string{"e"})
		rc.Set("final_attributes", map[string]any{"domain": "go"})
		require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
		memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		assert.Empty(t, memories)
	})
	t.Run("upsert 失败", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", &fakeSumStore{
			MemoryVectorStore: vector_store.NewMemoryVectorStore(),
			upsertErr:         errors.New("upsert fail"),
		})
		sc.RegisterService("embedding_model", &fakeSumEmbedding{})
		rc := cecontext.NewRuntimeContext()
		rc.Set("generated_experience", []string{"e"})
		rc.Set("generated_description", "d")
		rc.Set("final_attributes", map[string]any{"domain": "go"})
		rc.Set("is_correct_list", []bool{true})
		require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
		memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		assert.Empty(t, memories)
	})
	t.Run("成功：默认 user/query、is_correct=false、attributes 深拷贝", func(t *testing.T) {
		store := &fakeSumStore{MemoryVectorStore: vector_store.NewMemoryVectorStore()}
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", store)
		sc.RegisterService("embedding_model", &fakeSumEmbedding{})
		rc := cecontext.NewRuntimeContext()
		attrs := map[string]any{"domain": "go", "nested": map[string]any{"x": 1}}
		rc.Set("generated_experience", []string{"e1", "e2"})
		rc.Set("generated_description", "desc")
		rc.Set("final_attributes", attrs)
		rc.Set("best_is_correct", false)
		require.NoError(t, NewUpdateVectorStoreOp(sc).Execute(context.Background(), rc))
		memories, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		require.Len(t, memories, 1)
		mem := memories[0]
		assert.Equal(t, "default", mem.WorkspaceID)
		assert.Equal(t, "Unknown Query", mem.Query)
		require.NotNil(t, mem.IsCorrect)
		assert.False(t, *mem.IsCorrect)
		assert.Equal(t, "desc", mem.Description)
		assert.Equal(t, []string{"e1", "e2"}, mem.Experience)
		// 深拷贝：修改返回值不影响原 attrs
		mem.Attributes["nested"].(map[string]any)["x"] = 2
		assert.Equal(t, 1, attrs["nested"].(map[string]any)["x"])
	})
}

// TestCognitionSummary_PersistMemoryBranches 覆盖无向量库/无节点/保存成功与失败。
func TestCognitionSummary_PersistMemoryBranches(t *testing.T) {
	t.Run("无向量库", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		rc := cecontext.NewRuntimeContext()
		require.NoError(t, NewPersistMemoryOp(sc, nil).Execute(context.Background(), rc))
		assert.Equal(t, 0, rc.Get("persist_count"))
	})
	t.Run("无节点", func(t *testing.T) {
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", vector_store.NewMemoryVectorStore())
		rc := cecontext.NewRuntimeContext()
		rc.Set("user_id", "u1")
		require.NoError(t, NewPersistMemoryOp(sc, nil).Execute(context.Background(), rc))
		assert.Equal(t, 0, rc.Get("persist_count"))
	})
	t.Run("有节点无 helper", func(t *testing.T) {
		store := vector_store.NewMemoryVectorStore()
		cog := ceschema.CognitionMemory{BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"}, ID: "c1"}
		node := cog.ToVectorNode()
		node.Embedding = []float64{1, 0}
		require.NoError(t, store.Upsert(context.Background(), node))
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", store)
		rc := cecontext.NewRuntimeContext()
		rc.Set("user_id", "u1")
		require.NoError(t, NewPersistMemoryOp(sc, nil).Execute(context.Background(), rc))
		assert.Equal(t, 1, rc.Get("persist_count"))
	})
	t.Run("有 helper 保存成功与失败", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "{algo_name}", "{user_id}.json")
		helper := cepersistence.NewMemoryPersistenceHelper(
			cepersistence.WithPersistType("json"),
			cepersistence.WithPersistPath(path),
		)
		store := vector_store.NewMemoryVectorStore()
		cog := ceschema.CognitionMemory{BaseMemory: ceschema.BaseMemory{WorkspaceID: "u1"}, ID: "c1"}
		node := cog.ToVectorNode()
		node.Embedding = []float64{1, 0}
		require.NoError(t, store.Upsert(context.Background(), node))
		sc := cecontext.NewServiceContext()
		sc.RegisterService("vector_store", store)
		rc := cecontext.NewRuntimeContext()
		rc.Set("user_id", "u1")
		require.NoError(t, NewPersistMemoryOp(sc, helper).Execute(context.Background(), rc))
		assert.Equal(t, 1, rc.Get("persist_count"))
		_, err := os.Stat(filepath.Join(dir, "cognition", "u1.json"))
		require.NoError(t, err)

		// 构造保存失败：父路径是普通文件
		blocker := filepath.Join(dir, "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
		badHelper := cepersistence.NewMemoryPersistenceHelper(
			cepersistence.WithPersistType("json"),
			cepersistence.WithPersistPath(filepath.Join(blocker, "out.json")),
		)
		rc2 := cecontext.NewRuntimeContext()
		rc2.Set("user_id", "u1")
		require.NoError(t, NewPersistMemoryOp(sc, badHelper).Execute(context.Background(), rc2))
		assert.Equal(t, 0, rc2.Get("persist_count"))
	})
}
