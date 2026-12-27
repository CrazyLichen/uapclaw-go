package schema

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
)

// unknownMemoryEntry 未知 MemoryInterface 实现，用于测试 MemoryFieldsFromEntry default 分支。
type unknownMemoryEntry struct{}

// GetWorkspaceID 实现 MemoryInterface。
func (unknownMemoryEntry) GetWorkspaceID() string { return "" }

// ToVectorNode 实现 MemoryInterface。
func (unknownMemoryEntry) ToVectorNode() *coreschema.VectorNode { return nil }

// 编译期验证接口实现。
var (
	_ MemoryInterface = CognitionMemory{}
	_ MemoryItem      = CognitionRetrievedMemory{}
)

// TestMemoryFields_四算法检索条目 验证四类 retrieved memory 的字段视图与格式化。
func TestMemoryFields_四算法检索条目(t *testing.T) {
	ace := ACERetrievedMemory{ID: "c1", Content: "ace", Section: "s"}
	f := ace.MemoryFields()
	assert.Equal(t, "c1", f.ID)
	assert.Equal(t, "ace", f.Content)
	assert.Equal(t, "s", f.Section)
	assert.Equal(t, "[c1] helpful=0 harmful=0 neutral=0\nSection: s\nContent: ace", ace.FormatMemoryString())

	rb := ReasoningBankRetrievedMemory{Title: "T", Description: "D", Content: "C"}
	f = rb.MemoryFields()
	assert.Equal(t, "T", f.Title)
	assert.Equal(t, "C", f.Content)
	assert.Equal(t, "Title: T\nDescription: D\nContent: C", rb.FormatMemoryString())

	reme := ReMeRetrievedMemory{WhenToUse: "W", Content: "C2"}
	f = reme.MemoryFields()
	assert.Equal(t, "W", f.WhenToUse)
	assert.Equal(t, "C2", f.Content)
	assert.Equal(t, "When to use: W\nContent: C2", reme.FormatMemoryString())

	cog := CognitionRetrievedMemory{ID: "cog", Query: "q", Description: "d", Experience: []string{"a", "", "b"}}
	f = cog.MemoryFields()
	assert.Equal(t, "cog", f.ID)
	assert.Equal(t, "d", f.Title)
	assert.Equal(t, "q", f.Query)
	assert.Equal(t, "a; b", f.Content)
	assert.Equal(t, []string{"a", "", "b"}, f.Experience)
	assert.Equal(t, "Query: q\nDescription: d\nExperience: a; b", cog.FormatMemoryString())
}

// TestMemoryFieldsFromEntry_SummarizeMemory对象 验证四类 MemoryInterface 提取规则。
func TestMemoryFieldsFromEntry_SummarizeMemory对象(t *testing.T) {
	// ACE 值/指针
	f := MemoryFieldsFromEntry(ACEMemory{BaseMemory: BaseMemory{WorkspaceID: "u"}, ID: "a1", Section: "s", Content: "ace"})
	assert.Equal(t, MemoryFields{ID: "a1", Content: "ace", Section: "s"}, f)
	f = MemoryFieldsFromEntry(&ACEMemory{ID: "a2", Section: "s2", Content: "ace2"})
	assert.Equal(t, "a2", f.ID)
	assert.Equal(t, "ace2", f.Content)
	assert.Equal(t, "s2", f.Section)

	// ReasoningBank 值/指针（嵌套 item 展开）
	rb := ReasoningBankMemory{
		Query: "q",
		Memory: []ReasoningBankMemoryItem{
			{Title: "t1", Description: "d1", Content: "c1"},
			{Title: "t2", Content: "  "},
			{Title: "t3", Content: "c2"},
		},
	}
	f = MemoryFieldsFromEntry(rb)
	assert.Equal(t, "q", f.ID)
	assert.Equal(t, "q", f.Query)
	assert.Equal(t, "c1\nc2", f.Content)
	assert.Equal(t, "t1", f.Title)
	f = MemoryFieldsFromEntry(&rb)
	assert.Equal(t, "c1\nc2", f.Content)
	assert.Equal(t, "t1", f.Title)
	// 空 Memory
	f = MemoryFieldsFromEntry(ReasoningBankMemory{Query: "only-q"})
	assert.Equal(t, "", f.Title)
	assert.Equal(t, "", f.Content)

	// ReMe 值/指针
	reme := ReMeMemory{WhenToUse: "W", Content: "C"}
	f = MemoryFieldsFromEntry(reme)
	assert.Equal(t, "C", f.Content)
	assert.Equal(t, "W", f.WhenToUse)
	assert.Equal(t, "W", f.Title)
	f = MemoryFieldsFromEntry(&reme)
	assert.Equal(t, "W", f.WhenToUse)

	// Cognition 值/指针
	cog := CognitionMemory{
		ID: "c1", Query: "q", Description: "d",
		Experience: []string{"e1", "", "e2"},
	}
	f = MemoryFieldsFromEntry(cog)
	assert.Equal(t, "c1", f.ID)
	assert.Equal(t, "e1; e2", f.Content)
	assert.Equal(t, "d", f.Title)
	assert.Equal(t, "q", f.Query)
	assert.Equal(t, []string{"e1", "", "e2"}, f.Experience)
	f = MemoryFieldsFromEntry(&cog)
	assert.Equal(t, "e1; e2", f.Content)

	// nil / 未知类型
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(nil))
	var nilACE *ACEMemory
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(nilACE))
	var nilRB *ReasoningBankMemory
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(nilRB))
	var nilReMe *ReMeMemory
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(nilReMe))
	var nilCog *CognitionMemory
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(nilCog))
	assert.Equal(t, MemoryFields{}, MemoryFieldsFromEntry(unknownMemoryEntry{}))
}

// TestACEMemory_MemoryFields 验证 ACE 摘要结果对象字段视图。
func TestACEMemory_MemoryFields(t *testing.T) {
	m := ACEMemory{ID: "a", Section: "s", Content: "c"}
	assert.Equal(t, MemoryFields{ID: "a", Content: "c", Section: "s"}, m.MemoryFields())
}

// TestCognitionMemory_ToVectorNode 验证 CognitionMemory 序列化为节点元数据。
func TestCognitionMemory_ToVectorNode(t *testing.T) {
	isCorrect := true
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := CognitionMemory{
		BaseMemory:  BaseMemory{WorkspaceID: "u1"},
		ID:          "abc12345",
		Query:       "query",
		Description: "desc",
		Experience:  []string{"exp1", "exp2"},
		IsCorrect:   &isCorrect,
		Attributes:  map[string]any{"domain": "dev"},
		CreatedAt:   created,
	}
	node := m.ToVectorNode()
	assert.Equal(t, "cognition_u1_abc12345", node.ID)
	assert.Equal(t, "Query: query\nDescription: desc", node.Content)
	require.NotNil(t, node.Metadata)
	assert.Equal(t, "exp_memory", node.Metadata["type"])
	assert.Equal(t, "abc12345", node.Metadata["id"])
	assert.Equal(t, "u1", node.Metadata["workspace_id"])
	assert.Equal(t, "query", node.Metadata["query"])
	assert.Equal(t, "desc", node.Metadata["description"])
	assert.Equal(t, "true", node.Metadata["is_correct"])
	assert.Equal(t, `["exp1","exp2"]`, node.Metadata["experience_json"])
	assert.Equal(t, `{"domain":"dev"}`, node.Metadata["attributes_json"])
	assert.Equal(t, "exp1\nexp2", node.Metadata["memory_text"])
	assert.Equal(t, created.UTC().Format(time.RFC3339Nano), node.Metadata["created_at"])

	// IsCorrect=false、空 Experience、零时间用当前时间
	falseVal := false
	m2 := CognitionMemory{
		BaseMemory:  BaseMemory{WorkspaceID: "u2"},
		ID:          "x",
		Query:       "q",
		Description: "d",
		IsCorrect:   &falseVal,
	}
	node2 := m2.ToVectorNode()
	assert.Equal(t, "false", node2.Metadata["is_correct"])
	assert.Equal(t, "null", node2.Metadata["experience_json"])
	assert.Equal(t, "d", node2.Metadata["memory_text"])
	assert.NotEmpty(t, node2.Metadata["created_at"])

	// IsCorrect=nil → "none"
	m3 := CognitionMemory{Query: "q", Description: "d"}
	node3 := m3.ToVectorNode()
	assert.Equal(t, "none", node3.Metadata["is_correct"])
}

// TestNewCognitionMemoryFromVectorNode_原生解析 验证原生 exp_memory 节点反序列化。
func TestNewCognitionMemoryFromVectorNode_原生解析(t *testing.T) {
	assert.Nil(t, NewCognitionMemoryFromVectorNode(nil))

	isCorrect := true
	created := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	orig := CognitionMemory{
		BaseMemory:  BaseMemory{WorkspaceID: "u"},
		ID:          "id1",
		Query:       "q",
		Description: "d",
		Experience:  []string{"e1", "e2"},
		IsCorrect:   &isCorrect,
		Attributes:  map[string]any{"domain": "x"},
		CreatedAt:   created,
	}
	got := NewCognitionMemoryFromVectorNode(orig.ToVectorNode())
	require.NotNil(t, got)
	assert.Equal(t, "u", got.WorkspaceID)
	assert.Equal(t, "id1", got.ID)
	assert.Equal(t, "q", got.Query)
	assert.Equal(t, "d", got.Description)
	assert.Equal(t, []string{"e1", "e2"}, got.Experience)
	require.NotNil(t, got.IsCorrect)
	assert.True(t, *got.IsCorrect)
	assert.Equal(t, map[string]any{"domain": "x"}, got.Attributes)
	assert.True(t, created.Equal(got.CreatedAt.UTC()))

	// memory_text 回退 experience；description 回退 query；query 回退 description
	node := coreschema.NewVectorNode("cognition_u_id2", "", nil, map[string]any{
		"type":         "exp_memory",
		"workspace_id": "u",
		"id":           "id2",
		"memory_text":  "fallback-exp",
	})
	got = NewCognitionMemoryFromVectorNode(node)
	require.NotNil(t, got)
	assert.Equal(t, []string{"fallback-exp"}, got.Experience)
	assert.Equal(t, "", got.Query)
	assert.Equal(t, "", got.Description)
	assert.Nil(t, got.IsCorrect)
	assert.NotNil(t, got.Attributes)
	assert.Empty(t, got.Attributes)
	assert.False(t, got.CreatedAt.IsZero())

	node2 := coreschema.NewVectorNode("cognition_u_id3", "", nil, map[string]any{
		"type":            "exp_memory",
		"description":     "only-desc",
		"attributes_json": "not-json",
		"experience_json": "not-json",
	})
	got = NewCognitionMemoryFromVectorNode(node2)
	require.NotNil(t, got)
	assert.Equal(t, "only-desc", got.Query)
	assert.Equal(t, "only-desc", got.Description)
	assert.Empty(t, got.Experience)
	assert.Empty(t, got.Attributes)
	assert.Equal(t, "default", got.WorkspaceID) // workspace 为空回退 default

	// is_correct 各类型
	for _, tc := range []struct {
		raw  any
		want *bool
	}{
		{"none", nil},
		{"", nil},
		{true, boolPtr(true)},
		{false, boolPtr(false)},
		{"TRUE", boolPtr(true)},
		{"false", boolPtr(false)},
		{123, nil},
	} {
		node := coreschema.NewVectorNode("cognition_u_id", "", nil, map[string]any{
			"type": "exp_memory", "is_correct": tc.raw,
		})
		got := NewCognitionMemoryFromVectorNode(node)
		if tc.want == nil {
			assert.Nil(t, got.IsCorrect, "raw=%v", tc.raw)
		} else {
			require.NotNil(t, got.IsCorrect, "raw=%v", tc.raw)
			assert.Equal(t, *tc.want, *got.IsCorrect, "raw=%v", tc.raw)
		}
	}

	// 非法 attributes_json 回落空 map
	node3 := coreschema.NewVectorNode("cognition_u_id4", "", nil, map[string]any{
		"type": "exp_memory", "attributes_json": "bad", "experience_json": `["a",null,"","b"]`,
	})
	got = NewCognitionMemoryFromVectorNode(node3)
	assert.Equal(t, []string{"a", "b"}, got.Experience)
	assert.Empty(t, got.Attributes)

	// 原生 paths with attributes_json non-map / experience_json non-array
	node4 := coreschema.NewVectorNode("cognition_u_id5", "", nil, map[string]any{
		"type": "exp_memory", "attributes_json": `[1]`, "experience_json": `{"a":1}`,
	})
	got = NewCognitionMemoryFromVectorNode(node4)
	assert.Empty(t, got.Experience)
	assert.Empty(t, got.Attributes)
}

// TestNewCognitionMemoryFromVectorNode_跨算法回退 验证異算法元数据走 CognitionFieldsFromMetadata。
func TestNewCognitionMemoryFromVectorNode_跨算法回退(t *testing.T) {
	// ACE 元数据 + id 前缀 ace_ → 推断为 ACE，与 Cognition 不同触发回退
	node := coreschema.NewVectorNode("ace_u_1", "", nil, map[string]any{
		"type":         "ace_memory",
		"section":      "py",
		"content":      "ace content",
		"workspace_id": "u",
		"id":           "1",
	})
	got := NewCognitionMemoryFromVectorNode(node)
	require.NotNil(t, got)
	assert.Equal(t, "ace content", got.Query)
	assert.Equal(t, "ace content", got.Description)
	assert.Equal(t, []string{"ace content"}, got.Experience)

	// ReMe 元数据触发回退
	node2 := coreschema.NewVectorNode("reme_u_1", "", nil, map[string]any{
		"type": "reme_memory", "when_to_use": "W", "content": "C",
	})
	got = NewCognitionMemoryFromVectorNode(node2)
	require.NotNil(t, got)
	assert.Equal(t, "W", got.Query)
	assert.Equal(t, []string{"C"}, got.Experience)

	// 同算法前缀（cognition_）但结构为 ACE → 不触发回退，走原生路径
	node3 := coreschema.NewVectorNode("cognition_u_1", "", nil, map[string]any{
		"type": "ace_memory", "section": "py", "content": "ace content",
	})
	got = NewCognitionMemoryFromVectorNode(node3)
	require.NotNil(t, got)
	assert.Empty(t, got.Experience)
	assert.Equal(t, "", got.Query)
}

// boolPtr 构造 bool 指针。
func boolPtr(v bool) *bool { return &v }

// TestCognitionSchemas_默认值与往返 验证请求 Unmarshal 默认值/错误与响应泛型。
func TestCognitionSchemas_默认值与往返(t *testing.T) {
	var sumReq CognitionSummarizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{"query":"q"}`), &sumReq))
	assert.Equal(t, "none", sumReq.Matts)
	assert.Equal(t, "q", sumReq.Query)
	require.NoError(t, json.Unmarshal([]byte(`{"matts":"parallel"}`), &sumReq))
	assert.Equal(t, "parallel", sumReq.Matts)
	assert.Error(t, json.Unmarshal([]byte(`{bad`), &sumReq))

	var retReq CognitionRetrieveRequest
	require.NoError(t, json.Unmarshal([]byte(`{"query":"q"}`), &retReq))
	assert.Equal(t, 5, retReq.TopK)
	require.NoError(t, json.Unmarshal([]byte(`{"topk":9}`), &retReq))
	assert.Equal(t, 9, retReq.TopK)
	assert.Error(t, json.Unmarshal([]byte(`{bad`), &retReq))

	// 响应结构与 JSON 往返
	sumResp := CognitionSummarizeResponse{
		Status: "success",
		Memory: []CognitionMemory{{ID: "i", Query: "q", Description: "d", Experience: []string{"e"}}},
	}
	data, err := json.Marshal(sumResp)
	require.NoError(t, err)
	var sumBack CognitionSummarizeResponse
	require.NoError(t, json.Unmarshal(data, &sumBack))
	assert.Equal(t, "i", sumBack.Memory[0].ID)

	retResp := CognitionRetrieveResponse{
		Status:       "success",
		MemoryString: "ms",
		RetrievedMemory: []CognitionRetrievedMemory{
			{ID: "i", Query: "q", Description: "d", Experience: []string{"e"}},
		},
	}
	data, err = json.Marshal(retResp)
	require.NoError(t, err)
	var retBack CognitionRetrieveResponse
	require.NoError(t, json.Unmarshal(data, &retBack))
	assert.Equal(t, "ms", retBack.MemoryString)
	assert.Equal(t, "i", retBack.RetrievedMemory[0].ID)
}

// TestMemoryFromVectorNode_跨算法回退 验证 ACE/RB/ReMe 的 from_vector_node 跨算法映射。
func TestMemoryFromVectorNode_跨算法回退(t *testing.T) {
	// ACE ← Cognition 元数据
	aceNode := coreschema.NewVectorNode("cognition_u_x", "", nil, map[string]any{
		"type":            "exp_memory",
		"experience_json": `["e1","e2"]`,
		"attributes_json": `{"domain":"dev"}`,
		"workspace_id":    "u",
	})
	ace := NewACEMemoryFromVectorNode(aceNode)
	require.NotNil(t, ace)
	assert.Equal(t, "dev", ace.Section)
	assert.Equal(t, "e1\ne2", ace.Content)

	// ACE 原生类型不走回退
	nativeACE := coreschema.NewVectorNode("ace_u_1", "", nil, map[string]any{
		"type": "ace_memory", "section": "s", "content": "c", "workspace_id": "u",
	})
	ace = NewACEMemoryFromVectorNode(nativeACE)
	assert.Equal(t, "s", ace.Section)
	assert.Equal(t, "c", ace.Content)

	// ReasoningBank ← ACE 元数据
	rbNode := coreschema.NewVectorNode("ace_u_1", "", nil, map[string]any{
		"type": "ace_memory", "section": "s", "content": "ace content", "workspace_id": "u",
	})
	rb := NewReasoningBankMemoryFromVectorNode(rbNode)
	require.NotNil(t, rb)
	require.Len(t, rb.Memory, 1)
	assert.Equal(t, "ace content", rb.Memory[0].Content)
	assert.Equal(t, "ace content", rb.Query)

	// ReasoningBank 原生类型保留 memory / label
	label := true
	rbNative := coreschema.NewVectorNode("reasoning_bank_u_1", "", nil, map[string]any{
		"type":   "reasoning_bank_memory",
		"query":  "q",
		"memory": []any{map[string]any{"title": "T", "description": "D", "content": "C"}},
		"label":  true,
	})
	rb = NewReasoningBankMemoryFromVectorNode(rbNative)
	require.Len(t, rb.Memory, 1)
	assert.Equal(t, "T", rb.Memory[0].Title)
	require.NotNil(t, rb.Label)
	assert.Equal(t, label, *rb.Label)
	// label *bool 形态
	rbNative2 := coreschema.NewVectorNode("reasoning_bank_u_2", "", nil, map[string]any{
		"type": "reasoning_bank_memory", "label": &label,
	})
	rb = NewReasoningBankMemoryFromVectorNode(rbNative2)
	require.NotNil(t, rb.Label)
	assert.True(t, *rb.Label)

	// ReMe ← ACE 元数据
	remeNode := coreschema.NewVectorNode("ace_u_1", "", nil, map[string]any{
		"type": "ace_memory", "section": "s", "content": "ace content", "workspace_id": "u",
	})
	reme := NewReMeMemoryFromVectorNode(remeNode)
	require.NotNil(t, reme)
	assert.Equal(t, "ace content", reme.WhenToUse)
	assert.Equal(t, "ace content", reme.Content)

	// ReMe 原生保留字段 + 嵌套 metadata
	remeNative := coreschema.NewVectorNode("reme_u_1", "", nil, map[string]any{
		"type":        "reme_memory",
		"when_to_use": "W",
		"content":     "C",
		"score":       0.8,
		"metadata":    map[string]any{"tags": []any{"x"}, "step_type": "manual"},
	})
	reme = NewReMeMemoryFromVectorNode(remeNative)
	assert.Equal(t, "W", reme.WhenToUse)
	assert.Equal(t, "C", reme.Content)
	assert.Equal(t, 0.8, reme.Score)
	assert.Equal(t, []string{"x"}, reme.Metadata.Tags)
	require.NotNil(t, reme.Metadata.StepType)
	assert.Equal(t, "manual", *reme.Metadata.StepType)
}

// TestVectorNodeToMemory_exp_memory 验证 exp_memory 分派到 Cognition。
func TestVectorNodeToMemory_exp_memory(t *testing.T) {
	node := coreschema.NewVectorNode("cognition_u_1", "", nil, map[string]any{
		"type": "exp_memory", "id": "1", "workspace_id": "u",
		"query": "q", "description": "d", "experience_json": `["e"]`,
	})
	mem, err := VectorNodeToMemory(node)
	require.NoError(t, err)
	cog, ok := mem.(*CognitionMemory)
	require.True(t, ok)
	assert.Equal(t, "1", cog.ID)
	assert.Equal(t, []string{"e"}, cog.Experience)
}
