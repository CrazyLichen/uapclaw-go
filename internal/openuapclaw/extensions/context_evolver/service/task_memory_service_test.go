package service

import (
	"context"
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	vector_store "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// mockVectorStoreForTMS 用于 TaskMemoryService 测试的 VectorStoreService mock。
type mockVectorStoreForTMS struct {
	nodes   map[string]any
	count   int
	upserts int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

func newMockVectorStore() *mockVectorStoreForTMS {
	return &mockVectorStoreForTMS{nodes: make(map[string]any)}
}

func (m *mockVectorStoreForTMS) Upsert(_ context.Context, node *schema.VectorNode) error {
	m.upserts++
	m.nodes[node.ID] = node
	m.count = len(m.nodes)
	return nil
}

func (m *mockVectorStoreForTMS) Search(_ context.Context, _ []float64, _ int, _ map[string]any) ([]*schema.VectorNode, error) {
	return nil, nil
}

func (m *mockVectorStoreForTMS) Delete(_ context.Context, nodeID string) (bool, error) {
	if _, ok := m.nodes[nodeID]; ok {
		delete(m.nodes, nodeID)
		m.count = len(m.nodes)
		return true, nil
	}
	return false, nil
}

func (m *mockVectorStoreForTMS) Clear() {
	m.nodes = make(map[string]any)
	m.count = 0
}

func (m *mockVectorStoreForTMS) Count() int {
	return m.count
}

func (m *mockVectorStoreForTMS) GetAll(_ map[string]any) []*schema.VectorNode {
	return nil
}

// newTestTaskMemoryService 创建测试用 TaskMemoryService。
// 使用 mock client 注入 LLMWrapper/EmbeddingWrapper + MemoryVectorStore。
func newTestTaskMemoryService(opts ...TaskMemoryServiceOption) (*TaskMemoryService, *mockVectorStoreForTMS, error) {
	cfg := &taskMemoryServiceConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	cfg = applyConfigDefaults(cfg)

	sc := cecontext.NewServiceContext()
	llm := &LLMWrapper{
		modelName:    cfg.llmModel,
		temperature:  0.7,
		maxTokens:    2000,
		isNewerModel: false,
		client:       &mockLLMClient{},
	}
	emb := NewEmbeddingWrapperWithClient(cfg.embeddingModel, &mockEmbeddingClient{})
	vs := newMockVectorStore()

	sc.RegisterService("llm", llm)
	sc.RegisterService("embedding_model", emb)
	sc.RegisterService("vector_store", vs)

	svc, err := newTaskMemoryServiceWithServices(sc, llm, emb, vs, cfg)
	return svc, vs, err
}

// TestNormalizeAlgoName_正常值 验证算法名规范化。
func TestNormalizeAlgoName_正常值(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"ACE", "ACE"},
		{"ace", "ACE"},
		{"RB", "ReasoningBank"},
		{"rb", "ReasoningBank"},
		{"REASONINGBANK", "ReasoningBank"},
		{"REME", "ReMe"},
		{"reme", "ReMe"},
		{"REFCON", "RefCon"},
		{"DIVCON", "DivCon"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			result, err := NormalizeAlgoName(tc.input)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestNormalizeAlgoName_非法值 验证未知算法名返回错误。
func TestNormalizeAlgoName_非法值(t *testing.T) {
	_, err := NormalizeAlgoName("unknown")
	require.Error(t, err)
	var baseErr *exception.BaseError
	assert.ErrorAs(t, err, &baseErr)
}

// TestNewTaskMemoryService_基本构造 验证 ACE 算法的基本构造。
func TestNewTaskMemoryService_基本构造(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	assert.NotNil(t, svc)
	assert.Equal(t, "ACE", svc.retrievalAlgorithm)
	assert.Equal(t, "ACE", svc.summaryAlgorithm)
	assert.NotNil(t, svc.retrieveFlow)
	assert.NotNil(t, svc.summaryFlow)
}

// TestNewTaskMemoryService_RB算法 验证 ReasoningBank 算法构造。
func TestNewTaskMemoryService_RB算法(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("RB"), WithSummaryAlgo("RB"))
	require.NoError(t, err)
	assert.Equal(t, "ReasoningBank", svc.retrievalAlgorithm)
	assert.Equal(t, "ReasoningBank", svc.summaryAlgorithm)
}

// TestNewTaskMemoryService_ReMe算法 验证 ReMe 算法构造。
func TestNewTaskMemoryService_ReMe算法(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("ReMe"), WithSummaryAlgo("ReMe"))
	require.NoError(t, err)
	assert.Equal(t, "ReMe", svc.retrievalAlgorithm)
	assert.Equal(t, "ReMe", svc.summaryAlgorithm)
}

// TestNewTaskMemoryService_RefCon算法 验证 RefCon 算法构造。
func TestNewTaskMemoryService_RefCon算法(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("RefCon"), WithSummaryAlgo("RefCon"))
	require.NoError(t, err)
	assert.Equal(t, "RefCon", svc.retrievalAlgorithm)
}

// TestNewTaskMemoryService_DivCon算法 验证 DivCon 算法构造。
func TestNewTaskMemoryService_DivCon算法(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("DivCon"), WithSummaryAlgo("DivCon"))
	require.NoError(t, err)
	assert.Equal(t, "DivCon", svc.retrievalAlgorithm)
}

// TestNewTaskMemoryService_默认值 验证默认算法为 ACE。
func TestNewTaskMemoryService_默认值(t *testing.T) {
	svc, _, err := newTestTaskMemoryService()
	require.NoError(t, err)
	assert.Equal(t, "ACE", svc.retrievalAlgorithm)
	assert.Equal(t, "ACE", svc.summaryAlgorithm)
}

// TestNewTaskMemoryService_非法算法 验证非法算法返回错误。
func TestNewTaskMemoryService_非法算法(t *testing.T) {
	_, _, err := newTestTaskMemoryService(WithRetrievalAlgo("invalid"))
	require.Error(t, err)
}

// TestTaskMemoryService_AddMemory_ACE 验证 ACE 算法的添加记忆。
func TestTaskMemoryService_AddMemory_ACE(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content: "This is a test memory",
		Section: "general",
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "user1", result.UserID)
	assert.Equal(t, "ACE", result.Algorithm)
	assert.Equal(t, 1, vs.upserts)
}

// TestTaskMemoryService_AddMemory_ACE_缺少内容 验证 ACE 输入校验。
func TestTaskMemoryService_AddMemory_ACE_缺少内容(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	_, err = svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Section: "general",
		// Content 为空
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires content")
}

// TestTaskMemoryService_AddMemory_ReMe 验证 ReMe 算法的添加记忆。
func TestTaskMemoryService_AddMemory_ReMe(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ReMe"))
	require.NoError(t, err)

	whenToUse := "when debugging"
	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content:   "This is a ReMe memory",
		WhenToUse: &whenToUse,
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "ReMe", result.Algorithm)
}

// TestTaskMemoryService_AddMemory_ReMe_缺少WhenToUse 验证 ReMe 输入校验。
func TestTaskMemoryService_AddMemory_ReMe_缺少WhenToUse(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ReMe"))
	require.NoError(t, err)

	_, err = svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content: "This is a ReMe memory",
		// WhenToUse 为空
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "content and when_to_use")
}

// TestTaskMemoryService_AddMemory_ReasoningBank 验证 RB 算法的添加记忆。
func TestTaskMemoryService_AddMemory_ReasoningBank(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("RB"))
	require.NoError(t, err)

	title := "test title"
	desc := "test description"
	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content:     "This is an RB memory",
		Title:       &title,
		Description: &desc,
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "ReasoningBank", result.Algorithm)
}

// TestTaskMemoryService_AddMemory_RB_缺少Title 验证 RB 缺少 Title 时从 query/默认值推导。
func TestTaskMemoryService_AddMemory_RB_缺少Title(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("RB"))
	require.NoError(t, err)

	desc := "test description"
	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content:     "This is an RB memory",
		Description: &desc,
		// Title 为空：对齐 Python rb_title = request.title or request.query or "Memory"
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
}

// TestTaskMemoryService_AddMemory_RB_缺少Description 验证 RB 缺少 Description 时从 query/title 推导。
func TestTaskMemoryService_AddMemory_RB_缺少Description(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("RB"))
	require.NoError(t, err)

	title := "test title"
	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content: "This is an RB memory",
		Title:   &title,
		// Description 为空：对齐 Python rb_description = request.description or request.query or rb_title
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
}

// TestTaskMemoryService_AddMemory_不支持的算法 验证不支持的算法返回错误。
func TestTaskMemoryService_AddMemory_不支持的算法(t *testing.T) {
	svc := &TaskMemoryService{
		summaryAlgorithm: "Unknown",
		embedding:        NewEmbeddingWrapperWithClient("test", &mockEmbeddingClient{}),
	}

	_, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content: "test",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unsupported algorithm")
}

// TestTaskMemoryService_Reconfigure 验证重新配置算法。
func TestTaskMemoryService_Reconfigure(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	err = svc.Reconfigure("RB")
	require.NoError(t, err)
	assert.Equal(t, "ReasoningBank", svc.retrievalAlgorithm)
	assert.Equal(t, "ReasoningBank", svc.summaryAlgorithm)
}

// TestTaskMemoryService_Reconfigure_非法算法 验证非法算法名重新配置返回错误。
func TestTaskMemoryService_Reconfigure_非法算法(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	err = svc.Reconfigure("invalid")
	require.Error(t, err)
	// 原算法不变
	assert.Equal(t, "ACE", svc.retrievalAlgorithm)
}

// TestTaskMemoryService_LoadMemories_无Persistence 验证无持久化时为 no-op。
func TestTaskMemoryService_LoadMemories_无Persistence(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	assert.Nil(t, svc.PersistenceHelper())

	err = svc.LoadMemories(context.Background(), "user1")
	require.NoError(t, err)
}

// TestTaskMemoryService_LoadMemories_有Persistence 验证从持久化加载记忆。
func TestTaskMemoryService_LoadMemories_有Persistence(t *testing.T) {
	vs := newMockVectorStore()
	ph := cepersistence.NewMemoryPersistenceHelper(
		cepersistence.WithPersistType("json"),
		cepersistence.WithPersistPath(t.TempDir()+"/{algo_name}/{user_id}.json"),
	)

	// 预先保存一些数据
	nodesData := map[string]any{
		"ace_user1_m1": map[string]any{
			"id":        "ace_user1_m1",
			"content":   "test memory",
			"metadata":  map[string]any{"workspace_id": "user1"},
			"embedding": []float64{0.1, 0.2},
		},
	}
	err := ph.Save(context.Background(), "user1", "ace", nodesData)
	require.NoError(t, err)

	svc := &TaskMemoryService{
		summaryAlgorithm:  "ACE",
		vectorStore:       vs,
		persistenceHelper: ph,
	}

	err = svc.LoadMemories(context.Background(), "user1")
	require.NoError(t, err)
	assert.Equal(t, 1, vs.count)
}

// TestAlgoToPersistName 验证算法名到持久化名的映射。
func TestAlgoToPersistName(t *testing.T) {
	tests := []struct {
		algo     string
		expected string
	}{
		{"ACE", "ace"},
		{"ReasoningBank", "rb"},
		{"ReMe", "reme"},
		{"RefCon", "reme"},
		{"DivCon", "reme"},
		{"unknown", "unknown"}, // 默认分支：ToLower
	}
	for _, tc := range tests {
		t.Run(tc.algo, func(t *testing.T) {
			assert.Equal(t, tc.expected, algoToPersistName(tc.algo))
		})
	}
}

// TestApplyConfigDefaults 验证默认值应用。
func TestApplyConfigDefaults(t *testing.T) {
	cfg := applyConfigDefaults(nil)
	assert.Equal(t, "gpt-5.2", cfg.llmModel)
	assert.Equal(t, "text-embedding-3-small", cfg.embeddingModel)
	assert.Equal(t, "ACE", cfg.retrievalAlgo)
	assert.Equal(t, "ACE", cfg.summaryAlgo)
}

// TestApplyConfigDefaults_自定义值 验证自定义值不被覆盖。
func TestApplyConfigDefaults_自定义值(t *testing.T) {
	cfg := applyConfigDefaults(&taskMemoryServiceConfig{
		llmModel:       "custom-model",
		embeddingModel: "custom-emb",
		retrievalAlgo:  "RB",
		summaryAlgo:    "ReMe",
	})
	assert.Equal(t, "custom-model", cfg.llmModel)
	assert.Equal(t, "custom-emb", cfg.embeddingModel)
	assert.Equal(t, "RB", cfg.retrievalAlgo)
	assert.Equal(t, "ReMe", cfg.summaryAlgo)
}

// TestNewEmbeddingWrapperWithClient 验证 WithClient 构造。
func TestNewEmbeddingWrapperWithClient(t *testing.T) {
	mock := &mockEmbeddingClient{}
	wrapper := NewEmbeddingWrapperWithClient("test-model", mock)
	assert.Equal(t, "test-model", wrapper.modelName)
	assert.Equal(t, mock, wrapper.client)
}

// TestNewLLMWrapperWithMockClient 验证内部构造注入。
func TestNewLLMWrapperWithMockClient(t *testing.T) {
	mock := &mockLLMClient{}
	wrapper := &LLMWrapper{
		modelName:    "gpt-3.5-turbo",
		temperature:  0.7,
		maxTokens:    2000,
		isNewerModel: false,
		client:       mock,
	}
	assert.NotNil(t, wrapper)
	assert.Equal(t, "gpt-3.5-turbo", wrapper.modelName)
}

// TestTaskMemoryService_GetPlaybook_非ACE 验证 Playbook 查询不按算法过滤（对齐 Python get_all）。
func TestTaskMemoryService_GetPlaybook_非ACE(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ReMe"))
	require.NoError(t, err)

	result, err := svc.GetPlaybook(context.Background(), "user1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "user1", result.UserID)
	assert.Equal(t, 0, result.MemoryCount)
	assert.Empty(t, result.Memories)
}

// TestTaskMemoryService_ClearPlaybook_非ACE 验证清空不按算法过滤（对齐 Python clear）。
func TestTaskMemoryService_ClearPlaybook_非ACE(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ReMe"))
	require.NoError(t, err)
	vs.Upsert(context.Background(), schema.NewVectorNode(
		"reme_user1_1", "content", []float64{0.1},
		map[string]any{"workspace_id": "user1", "type": "reme_memory"},
	))

	result, err := svc.ClearPlaybook(context.Background(), "user1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "success", result.Status)
	assert.Contains(t, result.Message, "user1")
	assert.Equal(t, 0, vs.count)
}

// TestTaskMemoryService_GetPlaybook_ACE 验证 ACE 算法返回 playbook 字典结构。
func TestTaskMemoryService_GetPlaybook_ACE(t *testing.T) {
	vs := vector_store.NewMemoryVectorStore()
	vs.LoadNode("ace_user1_test1", schema.NewVectorNode(
		"ace_user1_test1", "content", []float64{0.1},
		map[string]any{"workspace_id": "user1", "type": "ace_memory"},
	))

	svc := &TaskMemoryService{
		vectorStore:      vs,
		summaryAlgorithm: "ACE",
	}

	result, err := svc.GetPlaybook(context.Background(), "user1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "user1", result.UserID)
	assert.Equal(t, 1, result.MemoryCount)
	require.Len(t, result.Memories, 1)
	assert.Equal(t, "ace_user1_test1", result.Memories[0]["id"])
	assert.Equal(t, "content", result.Memories[0]["content"])
	assert.Equal(t, "ace_memory", result.Memories[0]["type"])
	assert.Equal(t, "user1", result.Memories[0]["workspace_id"])
}

// TestTaskMemoryService_GetPlaybook_元数据覆盖idcontent 验证 Python 合并顺序 metadata 覆盖 id/content。
func TestTaskMemoryService_GetPlaybook_元数据覆盖idcontent(t *testing.T) {
	vs := vector_store.NewMemoryVectorStore()
	vs.LoadNode("node1", schema.NewVectorNode(
		"node1", "raw", []float64{0.1},
		map[string]any{"workspace_id": "u", "id": "meta-id", "content": "meta-content"},
	))
	svc := &TaskMemoryService{vectorStore: vs, summaryAlgorithm: "ACE"}
	result, err := svc.GetPlaybook(context.Background(), "u")
	require.NoError(t, err)
	require.Len(t, result.Memories, 1)
	assert.Equal(t, "meta-id", result.Memories[0]["id"])
	assert.Equal(t, "meta-content", result.Memories[0]["content"])
}

// TestTaskMemoryService_ClearPlaybook_ACE 验证 ACE 算法清除 playbook。
func TestTaskMemoryService_ClearPlaybook_ACE(t *testing.T) {
	vs := vector_store.NewMemoryVectorStore()
	vs.LoadNode("ace_user1_test1", schema.NewVectorNode(
		"ace_user1_test1", "content", []float64{0.1},
		map[string]any{"workspace_id": "user1", "type": "ace_memory"},
	))

	svc := &TaskMemoryService{
		vectorStore:      vs,
		summaryAlgorithm: "ACE",
	}

	result, err := svc.ClearPlaybook(context.Background(), "user1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "Cleared playbook for user user1", result.Message)
	assert.Equal(t, 0, vs.Count())
}

// TestTaskMemoryService_Playbook_空vectorStore报错 验证 vectorStore 为 nil 时的错误码。
func TestTaskMemoryService_Playbook_空vectorStore报错(t *testing.T) {
	svc := &TaskMemoryService{}
	_, err := svc.GetPlaybook(context.Background(), "u")
	require.Error(t, err)
	var baseErr *exception.BaseError
	assert.ErrorAs(t, err, &baseErr)

	_, err = svc.ClearPlaybook(context.Background(), "u")
	require.Error(t, err)
	assert.ErrorAs(t, err, &baseErr)
}

// TestFormatMemoryItems_空切片 验证空输入返回空字符串。
func TestFormatMemoryItems_空切片(t *testing.T) {
	assert.Equal(t, "", formatMemoryItems(nil))
	assert.Equal(t, "", formatMemoryItems([]ceschema.MemoryItem{}))
}

// TestFormatMemoryItems_单条 验证单条记忆格式化。
func TestFormatMemoryItems_单条(t *testing.T) {
	items := []ceschema.MemoryItem{
		ceschema.ReMeRetrievedMemory{Content: "test content", WhenToUse: "when testing"},
	}
	result := formatMemoryItems(items)
	assert.Contains(t, result, "test content")
	assert.Contains(t, result, "when testing")
}

// TestFormatMemoryItems_多条 验证多条记忆用换行拼接。
func TestFormatMemoryItems_多条(t *testing.T) {
	items := []ceschema.MemoryItem{
		ceschema.ReMeRetrievedMemory{Content: "content1", WhenToUse: "use1"},
		ceschema.ReMeRetrievedMemory{Content: "content2", WhenToUse: "use2"},
	}
	result := formatMemoryItems(items)
	assert.Contains(t, result, "content1")
	assert.Contains(t, result, "content2")
	assert.Contains(t, result, "\n")
}

// TestFormatMemoryItems_混合类型 验证不同 MemoryItem 类型混合格式化。
func TestFormatMemoryItems_混合类型(t *testing.T) {
	items := []ceschema.MemoryItem{
		ceschema.ReMeRetrievedMemory{Content: "reme content", WhenToUse: "reme use"},
		ceschema.ReasoningBankRetrievedMemory{Title: "rb title", Description: "rb desc", Content: "rb content"},
	}
	result := formatMemoryItems(items)
	assert.Contains(t, result, "reme content")
	assert.Contains(t, result, "rb title")
}

// TestTaskMemoryService_属性访问器 验证 PersistType/PersistPath/Milvus 属性。
func TestTaskMemoryService_属性访问器(t *testing.T) {
	svc := &TaskMemoryService{
		persistType:      strPtr("milvus"),
		persistPath:      "/tmp/memories",
		milvusHost:       "localhost",
		milvusPort:       19530,
		milvusCollection: "vector_nodes",
	}
	assert.Equal(t, "milvus", *svc.PersistType())
	assert.Equal(t, "/tmp/memories", svc.PersistPath())
	assert.Equal(t, "localhost", svc.MilvusHost())
	assert.Equal(t, 19530, svc.MilvusPort())
	assert.Equal(t, "vector_nodes", svc.MilvusCollection())
}

// TestTaskMemoryService_属性访问器_默认值 验证未设置时的默认值。
func TestTaskMemoryService_属性访问器_默认值(t *testing.T) {
	svc := &TaskMemoryService{}
	assert.Nil(t, svc.PersistType())
	assert.Equal(t, "", svc.PersistPath())
	assert.Equal(t, "", svc.MilvusHost())
	assert.Equal(t, 0, svc.MilvusPort())
	assert.Equal(t, "", svc.MilvusCollection())
}

// TestNewEmbeddingWrapper_CeconfigFallback 验证 APIKey 空时从 ceconfig 兜底。
func TestNewEmbeddingWrapper_CeconfigFallback(t *testing.T) {
	// 设置 ceconfig 中的 API_KEY
	ceconfig.Set("API_KEY", "test-ceconfig-key")
	defer ceconfig.Delete("API_KEY")

	wrapper, err := NewEmbeddingWrapper("text-embedding-3-small", "", "https://api.openai.com/v1")
	require.NoError(t, err)
	assert.NotNil(t, wrapper)
}

// TestNewEmbeddingWrapper_CeconfigFallback_无Key 验证 ceconfig 无 key 时返回错误。
func TestNewEmbeddingWrapper_CeconfigFallback_无Key(t *testing.T) {
	// 清除 ceconfig 中的 API_KEY
	ceconfig.Delete("API_KEY")
	// 清除 os.Getenv 中的 API_KEY（以防环境变量存在）
	origEnv := os.Getenv("API_KEY")
	os.Unsetenv("API_KEY")
	defer func() {
		if origEnv != "" {
			os.Setenv("API_KEY", origEnv)
		}
	}()

	_, err := NewEmbeddingWrapper("text-embedding-3-small", "", "https://api.openai.com/v1")
	require.Error(t, err)
}

// TestNewTaskMemoryService_需APIKey 验证 APIKey 缺失时返回错误。
func TestNewTaskMemoryService_需APIKey(t *testing.T) {
	ceconfig.Delete("API_KEY")
	origEnv := os.Getenv("API_KEY")
	os.Unsetenv("API_KEY")
	defer func() {
		if origEnv != "" {
			os.Setenv("API_KEY", origEnv)
		}
	}()

	_, err := NewTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.Error(t, err)
}

// TestNewTaskMemoryService_通过Ceconfig 验证通过 ceconfig 提供 APIKey 可成功构造。
func TestNewTaskMemoryService_通过Ceconfig(t *testing.T) {
	ceconfig.Set("API_KEY", "test-api-key-for-tms")
	defer ceconfig.Delete("API_KEY")

	svc, err := NewTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	assert.NotNil(t, svc)
	assert.Equal(t, "ACE", svc.retrievalAlgorithm)
}

// mockFlowOp 设置 RuntimeContext 后返回成功的 BaseOp mock。
type mockFlowOp struct {
	// setupFn 在 Execute 中调用来设置 RuntimeContext
	setupFn func(rc *cecontext.RuntimeContext)
	// err Execute 返回的错误
	err error
}

func (m *mockFlowOp) Execute(_ context.Context, rc *cecontext.RuntimeContext) error {
	if m.setupFn != nil {
		m.setupFn(rc)
	}
	return m.err
}

// TestTaskMemoryService_Retrieve_ACE 验证 ACE 算法 Retrieve 结果格式化。
func TestTaskMemoryService_Retrieve_ACE(t *testing.T) {
	svc := &TaskMemoryService{
		retrievalAlgorithm: "ACE",
		retrieveFlow: &mockFlowOp{
			setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("retrieved_memories", []ceschema.MemoryItem{
					ceschema.ACEMemory{ID: "1", Content: "ace content", Section: "debug"},
				})
			},
		},
	}

	result, err := svc.Retrieve(context.Background(), "user1", "test query")
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "user1", result.UserID)
	assert.Equal(t, "test query", result.Query)
	assert.Equal(t, "ACE", result.Algorithm)
	assert.Len(t, result.RetrievedMemory, 1)
	assert.Contains(t, result.MemoryString, "ace content")
}

// TestTaskMemoryService_Retrieve_ReMe 验证 ReMe 算法 Retrieve 使用 memory_string。
func TestTaskMemoryService_Retrieve_ReMe(t *testing.T) {
	svc := &TaskMemoryService{
		retrievalAlgorithm: "ReMe",
		retrieveFlow: &mockFlowOp{
			setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memory_string", "reme formatted memory")
				rc.Set("retrieved_memories", []ceschema.MemoryItem{
					ceschema.ReMeRetrievedMemory{Content: "reme content", WhenToUse: "when testing"},
				})
			},
		},
	}

	result, err := svc.Retrieve(context.Background(), "user1", "test query")
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "reme formatted memory", result.MemoryString)
	assert.Equal(t, "ReMe", result.Algorithm)
}

// TestTaskMemoryService_Retrieve_执行失败 验证 flow 执行失败时返回错误。
func TestTaskMemoryService_Retrieve_执行失败(t *testing.T) {
	svc := &TaskMemoryService{
		retrievalAlgorithm: "ACE",
		retrieveFlow: &mockFlowOp{
			err: fmt.Errorf("flow execution failed"),
		},
	}

	_, err := svc.Retrieve(context.Background(), "user1", "test query")
	require.Error(t, err)
	var baseErr *exception.BaseError
	assert.ErrorAs(t, err, &baseErr)
}

// TestTaskMemoryService_Summarize_ACE 验证 ACE 算法 Summarize 结果。
func TestTaskMemoryService_Summarize_ACE(t *testing.T) {
	svc := &TaskMemoryService{
		summaryAlgorithm: "ACE",
		summaryFlow: &mockFlowOp{
			setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memories", []ceschema.ACEMemory{
					{ID: "id1", Content: "content"},
				})
			},
		},
	}

	result, err := svc.Summarize(context.Background(), "user1", "matts", "query", []string{"traj1"})
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "user1", result.UserID)
	assert.Equal(t, "ACE", result.Algorithm)
	assert.Len(t, result.Memories, 1)
}

// TestTaskMemoryService_Summarize_执行失败 验证 flow 执行失败时返回错误。
func TestTaskMemoryService_Summarize_执行失败(t *testing.T) {
	svc := &TaskMemoryService{
		summaryAlgorithm: "ACE",
		summaryFlow: &mockFlowOp{
			err: fmt.Errorf("summarize flow failed"),
		},
	}

	_, err := svc.Summarize(context.Background(), "user1", "matts", "query", []string{"traj1"})
	require.Error(t, err)
	var baseErr *exception.BaseError
	assert.ErrorAs(t, err, &baseErr)
}

// strPtr 辅助函数，返回字符串指针。
func strPtr(s string) *string { return &s }

// TestWithLLMModel 验证 WithLLMModel 选项。
func TestWithLLMModel(t *testing.T) {
	opt := WithLLMModel("gpt-4")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "gpt-4", cfg.llmModel)
}

// TestWithEmbeddingModel 验证 WithEmbeddingModel 选项。
func TestWithEmbeddingModel(t *testing.T) {
	opt := WithEmbeddingModel("text-embedding-3-large")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "text-embedding-3-large", cfg.embeddingModel)
}

// TestWithAPIKey 验证 WithAPIKey 选项。
func TestWithAPIKey(t *testing.T) {
	opt := WithAPIKey("sk-test-123")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "sk-test-123", cfg.apiKey)
}

// TestWithAPIBase 验证 WithAPIBase 选项。
func TestWithAPIBase(t *testing.T) {
	opt := WithAPIBase("https://api.custom.com/v1")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "https://api.custom.com/v1", cfg.apiBase)
}

// TestWithPersistType 验证 WithPersistType 选项。
func TestWithPersistType(t *testing.T) {
	opt := WithPersistType("milvus")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	require.NotNil(t, cfg.persistType)
	assert.Equal(t, "milvus", *cfg.persistType)
}

// TestWithPersistPath 验证 WithPersistPath 选项。
func TestWithPersistPath(t *testing.T) {
	opt := WithPersistPath("/data/memories")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "/data/memories", cfg.persistPath)
}

// TestWithMilvusHost 验证 WithMilvusHost 选项。
func TestWithMilvusHost(t *testing.T) {
	opt := WithMilvusHost("milvus.internal")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "milvus.internal", cfg.milvusHost)
}

// TestWithMilvusPort 验证 WithMilvusPort 选项。
func TestWithMilvusPort(t *testing.T) {
	opt := WithMilvusPort(19530)
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, 19530, cfg.milvusPort)
}

// TestWithMilvusCollection 验证 WithMilvusCollection 选项。
func TestWithMilvusCollection(t *testing.T) {
	opt := WithMilvusCollection("my_collection")
	cfg := &taskMemoryServiceConfig{}
	opt(cfg)
	assert.Equal(t, "my_collection", cfg.milvusCollection)
}

// TestVectorStore 测试 VectorStore() 返回向量存储服务。
func TestVectorStore(t *testing.T) {
	svc, _, err := newTestTaskMemoryService()
	require.NoError(t, err)
	vs := svc.VectorStore()
	assert.NotNil(t, vs)
}

// TestAddMemory_ACE节点与Python对齐 验证 ACE 手工记忆的 node ID、type 与时间戳。
// Python: ACEMemory.to_vector_node() → node_id=f"ace_{workspace_id}_{id}"
func TestAddMemory_ACE节点与Python对齐(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	res, err := svc.AddMemory(context.Background(), "u1", AddMemoryRequest{Content: "hello", Section: "general"})
	require.NoError(t, err)

	h := md5.Sum([]byte("hello"))
	want := fmt.Sprintf("ace_u1_general-%x", h[:4])
	assert.Equal(t, want, res.MemoryID)

	raw, ok := vs.nodes[want]
	require.True(t, ok, "未写入预期 node id，实际: %v", vs.nodes)
	node, ok := raw.(*schema.VectorNode)
	require.True(t, ok)
	assert.Equal(t, "ace_memory", node.Metadata["type"])
	_, hasCreated := node.Metadata["created_at"]
	assert.True(t, hasCreated, "metadata 缺少 created_at")
	_, hasUpdated := node.Metadata["updated_at"]
	assert.True(t, hasUpdated, "metadata 缺少 updated_at")
}

// TestAddMemory_ReMe节点与Python对齐 验证 ReMe 节点类型、嵌入文本与嵌套 metadata。
// Python: embedding_content = when_to_use；content 存进 metadata
func TestAddMemory_ReMe节点与Python对齐(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ReMe"))
	require.NoError(t, err)

	whenToUse := "when testing go code"
	res, err := svc.AddMemory(context.Background(), "u1", AddMemoryRequest{
		Content:   "use table tests",
		WhenToUse: &whenToUse,
	})
	require.NoError(t, err)

	raw, ok := vs.nodes[res.MemoryID]
	require.True(t, ok, "未写入预期 node id，实际: %v", vs.nodes)
	node, ok := raw.(*schema.VectorNode)
	require.True(t, ok)
	assert.Equal(t, "reme_memory", node.Metadata["type"])
	assert.Equal(t, whenToUse, node.Content, "嵌入文本应为 when_to_use")
	assert.Equal(t, "use table tests", node.Metadata["content"])
	_, hasNested := node.Metadata["metadata"]
	assert.True(t, hasNested, "metadata 缺少嵌套 metadata 段")
	_, hasCreated := node.Metadata["created_at"]
	assert.True(t, hasCreated, "metadata 缺少 created_at")
}

// TestAddMemory_Section缺省为general 验证不传 Section 时默认 general。
func TestAddMemory_Section缺省为general(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	res, err := svc.AddMemory(context.Background(), "u1", AddMemoryRequest{Content: "hello"})
	require.NoError(t, err)
	assert.Contains(t, res.MemoryID, "_general-")
	assert.Len(t, vs.nodes, 1)
}

// TestAddMemory_Content为空仍报错 验证必填校验未被放宽。
func TestAddMemory_Content为空仍报错(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)

	_, err = svc.AddMemory(context.Background(), "u1", AddMemoryRequest{})
	assert.Error(t, err)
}

// TestLoadMemories_加载失败不阻断 验证加载失败只记录日志、不返回错误（对齐 Python）。
func TestLoadMemories_加载失败不阻断(t *testing.T) {
	dir := t.TempDir()
	brokenPath := filepath.Join(dir, "broken.json")
	require.NoError(t, os.Mkdir(brokenPath, 0o755)) // 目录占用文件路径 → 读取必然失败

	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	svc.persistenceHelper = cepersistence.NewMemoryPersistenceHelper(
		cepersistence.WithPersistType("json"),
		cepersistence.WithPersistPath(brokenPath),
	)

	assert.NoError(t, svc.LoadMemories(context.Background(), "u1"))
}

// TestLoadMemories_无持久化时直接返回 验证未配置持久化时不报错。
func TestLoadMemories_无持久化时直接返回(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	assert.NoError(t, svc.LoadMemories(context.Background(), "u1"))
}

// TestLoadMemories_无数据时提前返回 验证空节点表直接返回（对齐 Python if not data: return）。
func TestLoadMemories_无数据时提前返回(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	svc.persistenceHelper = cepersistence.NewMemoryPersistenceHelper(
		cepersistence.WithPersistType("json"),
		cepersistence.WithPersistPath(t.TempDir()+"/{algo_name}/{user_id}.json"),
	)

	require.NoError(t, svc.LoadMemories(context.Background(), "u1"))
	assert.Equal(t, 0, vs.Count())
}
