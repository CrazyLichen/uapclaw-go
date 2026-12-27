package service

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// stringPtr 构造 string 指针。
func stringPtr(s string) *string { return &s }

// TestNormalizeAlgoName_Cognition 验证 Cognition / reasoning_bank 规范化。
func TestNormalizeAlgoName_Cognition(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"cognition", "Cognition"},
		{"COGNITION", "Cognition"},
		{"Cognition", "Cognition"},
		{"reasoning_bank", "ReasoningBank"},
	} {
		got, err := NormalizeAlgoName(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
}

// TestNewTaskMemoryService_Cognition构造 验证 Cognition 检索/总结管线装配。
func TestNewTaskMemoryService_Cognition构造(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithRetrievalAlgo("cognition"), WithSummaryAlgo("cognition"))
	require.NoError(t, err)
	assert.Equal(t, "Cognition", svc.retrievalAlgorithm)
	assert.Equal(t, "Cognition", svc.summaryAlgorithm)
	assert.NotNil(t, svc.retrieveFlow)
	assert.NotNil(t, svc.summaryFlow)
}

// TestTaskMemoryService_Retrieve_Cognition 验证 Cognition Retrieve 取 memory_string 与检索项。
func TestTaskMemoryService_Retrieve_Cognition(t *testing.T) {
	svc := &TaskMemoryService{
		retrievalAlgorithm: "Cognition",
		retrieveFlow: &mockFlowOp{
			setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memory_string", "cognition formatted memory")
				rc.Set("retrieved_memories", []ceschema.MemoryItem{
					ceschema.CognitionRetrievedMemory{
						ID: "c1", Query: "q", Description: "d", Experience: []string{"e1", "e2"},
					},
				})
			},
		},
	}
	result, err := svc.Retrieve(context.Background(), "user1", "test query")
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "cognition formatted memory", result.MemoryString)
	assert.Equal(t, "Cognition", result.Algorithm)
	require.Len(t, result.RetrievedMemory, 1)
	cog, ok := result.RetrievedMemory[0].(ceschema.CognitionRetrievedMemory)
	require.True(t, ok)
	assert.Equal(t, "c1", cog.ID)
}

// TestTaskMemoryService_Summarize_四算法返回具体类型 验证 Memories 为 MemoryInterface 且类型正确。
func TestTaskMemoryService_Summarize_四算法返回具体类型(t *testing.T) {
	t.Run("Cognition", func(t *testing.T) {
		svc := &TaskMemoryService{
			summaryAlgorithm: "Cognition",
			summaryFlow: &mockFlowOp{setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memories", []ceschema.CognitionMemory{
					{ID: "c1", Query: "q", Description: "d", Experience: []string{"e"}},
				})
			}},
		}
		result, err := svc.Summarize(context.Background(), "u", "none", "q", []string{"t"})
		require.NoError(t, err)
		assert.Equal(t, "success", result.Status)
		require.Len(t, result.Memories, 1)
		cog, ok := result.Memories[0].(ceschema.CognitionMemory)
		require.True(t, ok)
		assert.Equal(t, "c1", cog.ID)
	})

	t.Run("ReasoningBank", func(t *testing.T) {
		svc := &TaskMemoryService{
			summaryAlgorithm: "ReasoningBank",
			summaryFlow: &mockFlowOp{setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memories", []*ceschema.ReasoningBankMemory{
					{Query: "q", Memory: []ceschema.ReasoningBankMemoryItem{{Title: "t", Content: "c"}}},
				})
			}},
		}
		result, err := svc.Summarize(context.Background(), "u", "none", "q", []string{"t"})
		require.NoError(t, err)
		assert.Equal(t, "success", result.Status)
		require.Len(t, result.Memories, 1)
		rb, ok := result.Memories[0].(*ceschema.ReasoningBankMemory)
		require.True(t, ok)
		assert.Equal(t, "q", rb.Query)
	})

	t.Run("ReMe", func(t *testing.T) {
		svc := &TaskMemoryService{
			summaryAlgorithm: "ReMe",
			summaryFlow: &mockFlowOp{setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memories", []*ceschema.ReMeMemory{
					{WhenToUse: "w", Content: "c"},
				})
			}},
		}
		result, err := svc.Summarize(context.Background(), "u", "none", "q", []string{"t"})
		require.NoError(t, err)
		assert.Equal(t, "success", result.Status)
		require.Len(t, result.Memories, 1)
		reme, ok := result.Memories[0].(*ceschema.ReMeMemory)
		require.True(t, ok)
		assert.Equal(t, "w", reme.WhenToUse)
	})

	t.Run("default 走 ACE", func(t *testing.T) {
		svc := &TaskMemoryService{
			summaryAlgorithm: "Unknown",
			summaryFlow: &mockFlowOp{setupFn: func(rc *cecontext.RuntimeContext) {
				rc.Set("memories", []ceschema.ACEMemory{{ID: "a", Content: "c"}})
			}},
		}
		result, err := svc.Summarize(context.Background(), "u", "none", "q", []string{"t"})
		require.NoError(t, err)
		assert.Equal(t, "success", result.Status)
		require.Len(t, result.Memories, 1)
		ace, ok := result.Memories[0].(ceschema.ACEMemory)
		require.True(t, ok)
		assert.Equal(t, "a", ace.ID)
	})
}

// TestTaskMemoryService_AddMemory_Cognition 验证 Cognition 手动添加、属性映射与持久化路径。
func TestTaskMemoryService_AddMemory_Cognition(t *testing.T) {
	tmp := t.TempDir()
	svc, vs, err := newTestTaskMemoryService(
		WithSummaryAlgo("Cognition"),
		WithPersistType("json"),
		WithPersistPath(filepath.Join(tmp, "{algo_name}", "{user_id}.json")),
	)
	require.NoError(t, err)

	result, err := svc.AddMemory(context.Background(), "user1", AddMemoryRequest{
		Content:     "手动经验",
		Query:       stringPtr("怎么处理"),
		Description: stringPtr("描述文本"),
		Section:     "general",
		Attributes: map[string]any{
			"domain": "python",
			"intent": "debug",
			"other":  map[string]any{"k": "v"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, "Cognition", result.Algorithm)
	assert.Equal(t, "user1", result.UserID)
	sum := md5.Sum([]byte("手动经验"))
	assert.Equal(t, "cognition_user1_"+fmt.Sprintf("%x", sum[:4]), result.MemoryID)
	assert.Equal(t, 1, vs.upserts)

	// 校验入库节点 metadata
	rawNode := vs.nodes[result.MemoryID]
	require.NotNil(t, rawNode)
	node, ok := rawNode.(*coreschema.VectorNode)
	require.True(t, ok)
	assert.Equal(t, "exp_memory", node.Metadata["type"])
	assert.Equal(t, "python", func() string {
		var attrs map[string]any
		_ = json.Unmarshal([]byte(fmt.Sprint(node.Metadata["attributes_json"])), &attrs)
		return fmt.Sprint(attrs["domain"])
	}())

	// 持久化落盘 cognition/{user_id}.json
	filePath := filepath.Join(tmp, "cognition", "user1.json")
	_, statErr := os.Stat(filePath)
	require.NoError(t, statErr)
	content, err := os.ReadFile(filePath)
	require.NoError(t, err)
	data := string(content)
	assert.Contains(t, data, "手动经验")
	assert.Contains(t, data, "exp_memory")
	assert.Contains(t, data, "python")
}

// TestTaskMemoryService_AddMemory_Cognition_属性默认值 验证属性缺省值与回退规则。
func TestTaskMemoryService_AddMemory_Cognition_属性默认值(t *testing.T) {
	svc, vs, err := newTestTaskMemoryService(WithSummaryAlgo("Cognition"))
	require.NoError(t, err)

	// Description/Query 为空 → 均回落 "Manual Seed"；Section 非 general 时作为 default_domain
	result, err := svc.AddMemory(context.Background(), "u", AddMemoryRequest{
		Content: "x",
		Section: "custom",
	})
	require.NoError(t, err)
	raw, ok := vs.nodes[result.MemoryID]
	require.True(t, ok)
	node, ok := raw.(*coreschema.VectorNode)
	require.True(t, ok)
	assert.Equal(t, "Manual Seed", node.Metadata["query"])
	assert.Equal(t, "Manual Seed", node.Metadata["description"])
	assert.Contains(t, node.Metadata["attributes_json"], `"domain":"custom"`)
}

// TestTaskMemoryService_createCognitionMemory 直接验证节点构造与属性优先级。
func TestTaskMemoryService_createCognitionMemory(t *testing.T) {
	svc := &TaskMemoryService{}

	t.Run("默认值与手动种子", func(t *testing.T) {
		node, id := svc.createCognitionMemory(context.Background(), "u", AddMemoryRequest{Content: "body"})
		bodySum := md5.Sum([]byte("body"))
		assert.Equal(t, "cognition_u_"+fmt.Sprintf("%x", bodySum[:4]), id)
		assert.Equal(t, id, node.ID)
		assert.Contains(t, node.Content, "Manual Seed")
		md := node.Metadata
		assert.Equal(t, "exp_memory", md["type"])
		assert.Equal(t, "u", md["workspace_id"])
		assert.Equal(t, "Manual Seed", md["query"])
		assert.Equal(t, "Manual Seed", md["description"])
		assert.Equal(t, `["body"]`, md["experience_json"])
		assert.Equal(t, "true", md["is_correct"])
		assert.Contains(t, md["attributes_json"], `"domain":"general"`)
		assert.Contains(t, md["attributes_json"], `"intent":"general"`)
	})

	t.Run("字段与属性覆盖", func(t *testing.T) {
		other := map[string]any{"x": 1}
		node, _ := svc.createCognitionMemory(context.Background(), "u", AddMemoryRequest{
			Content:     "body",
			Query:       stringPtr("q"),
			WhenToUse:   stringPtr("w"),
			Description: stringPtr("d"),
			Section:     "sec",
			Attributes: map[string]any{
				"domain": "dom",
				"intent": "int",
				"other":  other,
			},
		})
		md := node.Metadata
		assert.Equal(t, "q", md["query"])
		assert.Equal(t, "d", md["description"])
		attrs := md["attributes_json"].(string)
		assert.Contains(t, attrs, `"domain":"dom"`)
		assert.Contains(t, attrs, `"intent":"int"`)
		assert.Contains(t, attrs, `"x":1`)
	})

	t.Run("非空 WhenToUse 作为 Query 回退", func(t *testing.T) {
		node, _ := svc.createCognitionMemory(context.Background(), "u", AddMemoryRequest{
			Content:   "body",
			WhenToUse: stringPtr("only-when"),
			Section:   "custom",
		})
		md := node.Metadata
		assert.Equal(t, "only-when", md["query"])
		// Description 优先 WhenToUse
		assert.Equal(t, "only-when", md["description"])
		assert.Contains(t, md["attributes_json"], `"domain":"custom"`)
	})

	t.Run("Attributes 缺省键与 nil 值", func(t *testing.T) {
		node, _ := svc.createCognitionMemory(context.Background(), "u", AddMemoryRequest{
			Content:    "body",
			Attributes: map[string]any{"domain": nil, "intent": nil},
		})
		attrs := node.Metadata["attributes_json"].(string)
		// Python dict.get(key, default)：键存在且为 None 时保留 None，Go map 序列化为 null
		assert.Contains(t, attrs, `"domain":null`)
		assert.Contains(t, attrs, `"intent":null`)
	})
}

// TestTaskMemoryService_AddMemory_Cognition_缺少内容 验证 Cognition 内容校验。
func TestTaskMemoryService_AddMemory_Cognition_缺少内容(t *testing.T) {
	svc, _, err := newTestTaskMemoryService(WithSummaryAlgo("Cognition"))
	require.NoError(t, err)
	_, err = svc.AddMemory(context.Background(), "u", AddMemoryRequest{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "content")
}

// TestTaskMemoryService_LoadMemories_Cognition 验证 Cognition 持久化加载路径（algo 名 cognition）。
func TestTaskMemoryService_LoadMemories_Cognition(t *testing.T) {
	tmp := t.TempDir()
	ph := cepersistence.NewMemoryPersistenceHelper(
		cepersistence.WithPersistType("json"),
		cepersistence.WithPersistPath(filepath.Join(tmp, "{algo_name}", "{user_id}.json")),
	)
	nodeData := ceschema.CognitionMemory{
		BaseMemory:  ceschema.BaseMemory{WorkspaceID: "user1"},
		ID:          "c1",
		Query:       "q",
		Description: "d",
		Experience:  []string{"e1"},
	}.ToVectorNode().ToDict()
	require.NoError(t, ph.Save(context.Background(), "user1", "cognition",
		map[string]any{"cognition_user1_c1": nodeData}))

	vs := newMockVectorStore()
	svc := &TaskMemoryService{
		summaryAlgorithm:  "Cognition",
		vectorStore:       vs,
		persistenceHelper: ph,
	}
	require.NoError(t, svc.LoadMemories(context.Background(), "user1"))
	assert.Equal(t, 1, vs.count)
}

// TestAlgoToPersistName_Cognition 验证 Cognition 持久化名。
func TestAlgoToPersistName_Cognition(t *testing.T) {
	assert.Equal(t, "cognition", algoToPersistName("Cognition"))
}

// TestConfigFloat 验证配置浮点读取转换分支。
func TestConfigFloat(t *testing.T) {
	key := "TEST_CONFIG_FLOAT"
	defer ceconfig.Delete(key)

	assert.Equal(t, 0.7, configFloat(key, 0.7))
	ceconfig.Set(key, float64(0.2))
	assert.Equal(t, 0.2, configFloat(key, 0.7))
	ceconfig.Set(key, float32(0.3))
	assert.InDelta(t, 0.3, configFloat(key, 0.7), 1e-6)
	ceconfig.Set(key, 1)
	assert.Equal(t, 1.0, configFloat(key, 0.7))
	ceconfig.Set(key, int64(2))
	assert.Equal(t, 2.0, configFloat(key, 0.7))
	ceconfig.Set(key, "0.5")
	assert.Equal(t, 0.5, configFloat(key, 0.7))
	ceconfig.Set(key, "bad")
	assert.Equal(t, 0.7, configFloat(key, 0.7))
	ceconfig.Set(key, true)
	assert.Equal(t, 0.7, configFloat(key, 0.7))
}

// TestNewTaskMemoryService_独立Embedding配置 验证 EMBEDDING_API_KEY/API_BASE 覆盖路径。
func TestNewTaskMemoryService_独立Embedding配置(t *testing.T) {
	ceconfig.Set("API_KEY", "llm-key")
	ceconfig.Set("EMBEDDING_API_KEY", "embed-key")
	ceconfig.Set("EMBEDDING_API_BASE", "https://embed.example.com/v1")
	ceconfig.Set("MODEL_PROVIDER", "CustomProvider")
	ceconfig.Set("LLM_TEMPERATURE", 0.25)
	defer func() {
		ceconfig.Delete("API_KEY")
		ceconfig.Delete("EMBEDDING_API_KEY")
		ceconfig.Delete("EMBEDDING_API_BASE")
		ceconfig.Delete("MODEL_PROVIDER")
		ceconfig.Delete("LLM_TEMPERATURE")
	}()

	svc, err := NewTaskMemoryService(WithRetrievalAlgo("ACE"), WithSummaryAlgo("ACE"))
	require.NoError(t, err)
	require.NotNil(t, svc)
	assert.Equal(t, 0.25, svc.llm.temperature)
}
