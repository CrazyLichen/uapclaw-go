package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
)

// fbNode 构造 VectorNode 测试夹具。
func fbNode(id, content string, metadata map[string]any) *coreschema.VectorNode {
	return coreschema.NewVectorNode(id, content, nil, metadata)
}

// TestInferStoredMemoryAlgorithm 验证 node.id 前缀推断算法。
func TestInferStoredMemoryAlgorithm(t *testing.T) {
	assert.Nil(t, InferStoredMemoryAlgorithm(nil))
	got := InferStoredMemoryAlgorithm(fbNode("reasoning_bank_x", "", nil))
	require.NotNil(t, got)
	assert.Equal(t, "ReasoningBank", *got)
	got = InferStoredMemoryAlgorithm(fbNode("COGNITION_u_1", "", nil))
	require.NotNil(t, got)
	assert.Equal(t, "Cognition", *got)
	got = InferStoredMemoryAlgorithm(fbNode("reme_x", "", nil))
	require.NotNil(t, got)
	assert.Equal(t, "ReMe", *got)
	got = InferStoredMemoryAlgorithm(fbNode("ace_x", "", nil))
	require.NotNil(t, got)
	assert.Equal(t, "ACE", *got)
	assert.Nil(t, InferStoredMemoryAlgorithm(fbNode("other", "", nil)))
}

// TestDeserializationTargetAlgorithm 验证 memory 类型到目标算法名映射。
func TestDeserializationTargetAlgorithm(t *testing.T) {
	assert.Equal(t, "ReMe", DeserializationTargetAlgorithm("ReMeMemory"))
	assert.Equal(t, "ReMe", DeserializationTargetAlgorithm("OursMemory"))
	assert.Equal(t, "ACE", DeserializationTargetAlgorithm("ACEMemory"))
	assert.Equal(t, "ReasoningBank", DeserializationTargetAlgorithm("ReasoningBankMemory"))
	assert.Equal(t, "Cognition", DeserializationTargetAlgorithm("CognitionMemory"))
	assert.Equal(t, "Other", DeserializationTargetAlgorithm("Other"))
}

// TestUseCrossAlgorithmFallback 验证同算法不回落、异算法/未知存储回落。
func TestUseCrossAlgorithmFallback(t *testing.T) {
	assert.True(t, UseCrossAlgorithmFallback(nil, "Cognition"))
	assert.True(t, UseCrossAlgorithmFallback(fbNode("other", "", nil), "ACE"))
	assert.False(t, UseCrossAlgorithmFallback(fbNode("cognition_u_1", "", nil), "Cognition"))
	assert.True(t, UseCrossAlgorithmFallback(fbNode("cognition_u_1", "", nil), "ReMe"))
}

// TestReasoningBankQueryFromMetadata 验证跨算法主查询串优先级。
func TestReasoningBankQueryFromMetadata(t *testing.T) {
	assert.Equal(t, "何时", ReasoningBankQueryFromMetadata(
		map[string]any{"when_to_use": " 何时 ", "content": "c"}, nil, nil))
	assert.Equal(t, "q", ReasoningBankQueryFromMetadata(
		map[string]any{"experience_json": `["e"]`, "query": " q "}, nil, nil))
	assert.Equal(t, "ace", ReasoningBankQueryFromMetadata(
		map[string]any{"section": "s", "content": " ace "}, nil, nil))
	assert.Equal(t, "q1", ReasoningBankQueryFromMetadata(map[string]any{"query": "q1"}, nil, nil))
	assert.Equal(t, "w", ReasoningBankQueryFromMetadata(map[string]any{"when_to_use": "w"}, nil, nil))
	assert.Equal(t, "d", ReasoningBankQueryFromMetadata(map[string]any{"description": "d"}, nil, nil))
	assert.Equal(t, "t", ReasoningBankQueryFromMetadata(map[string]any{},
		nil, []map[string]string{{"title": "t"}}))
	assert.Equal(t, "node-text", ReasoningBankQueryFromMetadata(map[string]any{},
		fbNode("x", "node-text", nil), nil))
	assert.Equal(t, "", ReasoningBankQueryFromMetadata(map[string]any{}, nil, nil))
}

// TestACESectionAndContentFromMetadata 验证任意算法到 ACE section/content 映射。
func TestACESectionAndContentFromMetadata(t *testing.T) {
	t.Run("memory 条目", func(t *testing.T) {
		md := map[string]any{"memory": []any{
			map[string]any{"title": "T1", "description": "D1", "content": "C1"},
			map[string]any{"title": "", "description": "", "content": ""},
			map[string]any{"title": "T2", "content": "C2"},
		}}
		sec, content := ACESectionAndContentFromMetadata(md, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "T1\nD1\nC1\n\nT2\nC2", content)
	})

	t.Run("memory 为 []map 形态", func(t *testing.T) {
		md := map[string]any{"memory": []map[string]any{{"title": "T", "content": "C"}}}
		sec, content := ACESectionAndContentFromMetadata(md, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "T\nC", content)
	})

	t.Run("ReMe 形态", func(t *testing.T) {
		sec, content := ACESectionAndContentFromMetadata(
			map[string]any{"when_to_use": "W", "content": "C"}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "W\nC", content)
		// 仅有 when_to_use 不满足 looksLikeReMe（需同时有 content），回落通用分支得到空 content
		sec, content = ACESectionAndContentFromMetadata(map[string]any{"when_to_use": "W"}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "", content)
	})

	t.Run("experience_json 与 attributes domain", func(t *testing.T) {
		md := map[string]any{
			"experience_json": `["e1","e2"]`,
			"attributes_json": `{"domain":"dev"}`,
		}
		sec, content := ACESectionAndContentFromMetadata(md, nil)
		assert.Equal(t, "dev", sec)
		assert.Equal(t, "e1\ne2", content)
		// 非法 attributes 回落 general
		sec, content = ACESectionAndContentFromMetadata(map[string]any{
			"experience_json": `["e1"]`,
			"attributes_json": `not-json`,
		}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "e1", content)
	})

	t.Run("section 与 content 兜底", func(t *testing.T) {
		sec, content := ACESectionAndContentFromMetadata(
			map[string]any{"section": "python", "content": "body"}, nil)
		assert.Equal(t, "python", sec)
		assert.Equal(t, "body", content)

		sec, content = ACESectionAndContentFromMetadata(
			map[string]any{"attributes_json": map[string]any{"domain": "go"}}, nil)
		assert.Equal(t, "go", sec)
		assert.Equal(t, "", content)

		sec, content = ACESectionAndContentFromMetadata(map[string]any{}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "", content)

		sec, content = ACESectionAndContentFromMetadata(
			map[string]any{"memory_text": "mt"}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "mt", content)

		sec, content = ACESectionAndContentFromMetadata(
			map[string]any{"experience_json": `["exp"]`}, nil)
		assert.Equal(t, "general", sec)
		assert.Equal(t, "exp", content)

		sec, content = ACESectionAndContentFromMetadata(
			map[string]any{}, fbNode("n", "node-content", nil))
		assert.Equal(t, "general", sec)
		assert.Equal(t, "node-content", content)
	})
}

// TestReMeWhenAndContentFromMetadata 验证任意算法到 ReMe when/content 映射。
func TestReMeWhenAndContentFromMetadata(t *testing.T) {
	t.Run("memory 条目", func(t *testing.T) {
		md := map[string]any{"memory": []any{
			map[string]any{"title": "T", "description": "D", "content": "C"},
		}}
		when, content := ReMeWhenAndContentFromMetadata(md, nil)
		assert.Equal(t, "T", when)
		assert.Equal(t, "D\nC", content)
		// body 为空时回落 when
		when, content = ReMeWhenAndContentFromMetadata(
			map[string]any{"memory": []any{map[string]any{"title": "OnlyTitle"}}}, nil)
		assert.Equal(t, "OnlyTitle", when)
		assert.Equal(t, "OnlyTitle", content)
	})

	t.Run("ACE 形态", func(t *testing.T) {
		when, content := ReMeWhenAndContentFromMetadata(
			map[string]any{"section": "s", "content": "C"}, nil)
		assert.Equal(t, "C", when)
		assert.Equal(t, "C", content)
		when, content = ReMeWhenAndContentFromMetadata(
			map[string]any{"section": "s"}, fbNode("n", "nodeC", nil))
		assert.Equal(t, "nodeC", when)
		assert.Equal(t, "nodeC", content)
	})

	t.Run("experience_json 形态", func(t *testing.T) {
		when, content := ReMeWhenAndContentFromMetadata(map[string]any{
			"experience_json": `["e1","e2"]`,
			"description":     "desc",
		}, nil)
		assert.Equal(t, "desc", when)
		assert.Equal(t, "e1\ne2", content)

		when, content = ReMeWhenAndContentFromMetadata(map[string]any{
			"experience_json": `["e1"]`,
			"query":           "q",
		}, nil)
		assert.Equal(t, "q", when)
		assert.Equal(t, "e1", content)

		longExp := strings.Repeat("长", 250)
		when, content = ReMeWhenAndContentFromMetadata(map[string]any{
			"experience_json": `["` + longExp + `"]`,
		}, nil)
		assert.Equal(t, longExp[:0]+string([]rune(longExp)[:200]), when)
		assert.Equal(t, longExp, content)
	})

	t.Run("when_to_use/content 兜底", func(t *testing.T) {
		when, content := ReMeWhenAndContentFromMetadata(map[string]any{"content": "C"}, nil)
		assert.Equal(t, "C", when)
		assert.Equal(t, "C", content)

		when, content = ReMeWhenAndContentFromMetadata(map[string]any{}, fbNode("n", "nodeC", nil))
		assert.Equal(t, "nodeC", when)
		assert.Equal(t, "nodeC", content)

		when, content = ReMeWhenAndContentFromMetadata(map[string]any{"when_to_use": "W"}, nil)
		assert.Equal(t, "W", when)
		assert.Equal(t, "W", content)

		when, content = ReMeWhenAndContentFromMetadata(map[string]any{
			"when_to_use": "W", "content": "C",
		}, fbNode("n", "nodeC", nil))
		assert.Equal(t, "W", when)
		assert.Equal(t, "C", content)
	})
}

// TestCognitionFieldsFromMetadata 验证任意算法到 Cognition 四字段映射。
func TestCognitionFieldsFromMetadata(t *testing.T) {
	t.Run("原生字段优先", func(t *testing.T) {
		md := map[string]any{
			"attributes_json": `{"domain":"dev","intent":"x"}`,
			"experience_json": `["e1","e2"]`,
			"query":           " q ",
			"description":     " d ",
		}
		q, d, exp, attrs := CognitionFieldsFromMetadata(md, nil)
		assert.Equal(t, "q", q)
		assert.Equal(t, "d", d)
		assert.Equal(t, []string{"e1", "e2"}, exp)
		assert.Equal(t, map[string]any{"domain": "dev", "intent": "x"}, attrs)
	})

	t.Run("attributes_json 非法", func(t *testing.T) {
		_, _, _, attrs := CognitionFieldsFromMetadata(map[string]any{
			"attributes_json": `bad`,
		}, nil)
		assert.Empty(t, attrs)
		_, _, _, attrs = CognitionFieldsFromMetadata(map[string]any{
			"attributes_json": `[1,2]`,
		}, nil)
		assert.Empty(t, attrs)
	})

	t.Run("memory 条目映射", func(t *testing.T) {
		md := map[string]any{"memory": []any{
			map[string]any{"title": "T", "description": "D", "content": "C"},
		}}
		q, d, exp, _ := CognitionFieldsFromMetadata(md, nil)
		assert.Equal(t, "T", q)
		assert.Equal(t, "D", d)
		assert.Equal(t, []string{"T\nD\nC"}, exp)
	})

	t.Run("ACE 形态", func(t *testing.T) {
		q, d, exp, _ := CognitionFieldsFromMetadata(
			map[string]any{"section": "s", "content": "C"}, nil)
		assert.Equal(t, "C", q)
		assert.Equal(t, "C", d)
		assert.Equal(t, []string{"C"}, exp)
		// content 缺失回落 node.Content
		q, d, exp, _ = CognitionFieldsFromMetadata(
			map[string]any{"section": "s"}, fbNode("n", "nodeC", nil))
		assert.Equal(t, "nodeC", q)
		assert.Equal(t, "nodeC", d)
		assert.Equal(t, []string{"nodeC"}, exp)
	})

	t.Run("ReMe 形态", func(t *testing.T) {
		q, d, exp, _ := CognitionFieldsFromMetadata(
			map[string]any{"when_to_use": "W", "content": "C"}, nil)
		assert.Equal(t, "W", q)
		assert.Equal(t, "W", d)
		assert.Equal(t, []string{"C"}, exp)
	})

	t.Run("通用字段兜底", func(t *testing.T) {
		q, d, exp, _ := CognitionFieldsFromMetadata(
			map[string]any{"memory_text": "MT"}, nil)
		assert.Equal(t, "", q)
		assert.Equal(t, "", d)
		assert.Equal(t, []string{"MT"}, exp)

		q, d, exp, _ = CognitionFieldsFromMetadata(
			map[string]any{"content": "CT"}, nil)
		assert.Equal(t, "", q)
		assert.Equal(t, "", d)
		assert.Equal(t, []string{"CT"}, exp)

		q, d, exp, _ = CognitionFieldsFromMetadata(
			map[string]any{}, fbNode("n", "nodeC", nil))
		assert.Equal(t, "nodeC", q)
		assert.Equal(t, "nodeC", d)
		assert.Equal(t, []string{"nodeC"}, exp)

		q, d, exp, _ = CognitionFieldsFromMetadata(map[string]any{}, nil)
		assert.Equal(t, "", q)
		assert.Equal(t, "", d)
		assert.Empty(t, exp)

		// query 为空时用 when_to_use，description 仍为空时回落 query
		q, d, exp, _ = CognitionFieldsFromMetadata(
			map[string]any{"when_to_use": "W"}, nil)
		assert.Equal(t, "W", q)
		assert.Equal(t, "W", d)
		assert.Empty(t, exp)
	})
}

// TestReasoningBankItemDictsFromMetadata 验证跨算法 ReasoningBank 条目重组。
func TestReasoningBankItemDictsFromMetadata(t *testing.T) {
	t.Run("原生 memory 条目有效直接返回", func(t *testing.T) {
		md := map[string]any{"memory": []any{
			map[string]any{"title": "T", "description": "D", "content": "C"},
		}}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "T", items[0]["title"])
		assert.Equal(t, "D", items[0]["description"])
		assert.Equal(t, "C", items[0]["content"])
	})

	t.Run("memory 为 JSON 字符串", func(t *testing.T) {
		md := map[string]any{"memory": `[{"title":"T","content":"C"}]`}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "T", items[0]["title"])
		assert.Equal(t, "C", items[0]["content"])
		// 非法 JSON 字符串忽略
		assert.Empty(t, ReasoningBankItemDictsFromMetadata(map[string]any{"memory": `{bad`}, nil))
	})

	t.Run("memory 为 []map[string]any", func(t *testing.T) {
		md := map[string]any{"memory": []map[string]any{{"title": "T", "content": "C"}}}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "T", items[0]["title"])
	})

	t.Run("原生条目全空回落", func(t *testing.T) {
		md := map[string]any{
			"memory":  []any{map[string]any{"title": "", "description": "", "content": ""}},
			"section": "s",
			"content": "ACE 内容",
		}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "ACE 内容", items[0]["content"])
	})

	t.Run("ReMe 形态", func(t *testing.T) {
		md := map[string]any{"when_to_use": strings.Repeat("长", 220), "content": "body"}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, strings.Repeat("长", 200), items[0]["title"])
		assert.Equal(t, "", items[0]["description"])
		assert.Equal(t, "body", items[0]["content"])
	})

	t.Run("Cognition 形态", func(t *testing.T) {
		md := map[string]any{
			"experience_json": `["e1","e2"]`,
			"query":           strings.Repeat("q", 220),
			"description":     "desc",
		}
		items := ReasoningBankItemDictsFromMetadata(md, nil)
		require.Len(t, items, 1)
		assert.Equal(t, strings.Repeat("q", 200), items[0]["title"])
		assert.Equal(t, "desc", items[0]["description"])
		assert.Equal(t, "e1\ne2", items[0]["content"])
	})

	t.Run("Cognition 形态各兜底来源", func(t *testing.T) {
		// memory_text 兜底
		items := ReasoningBankItemDictsFromMetadata(map[string]any{
			"experience_json": `[]`,
			"is_correct":      "true",
			"query":           "q",
			"description":     "d",
			"memory_text":     "mt",
		}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "mt", items[0]["content"])

		// content 兜底
		items = ReasoningBankItemDictsFromMetadata(map[string]any{
			"experience_json": `[]`,
			"is_correct":      "true",
			"query":           "q",
			"description":     "d",
			"content":         "ct",
		}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "ct", items[0]["content"])

		// node.Content 兜底
		items = ReasoningBankItemDictsFromMetadata(map[string]any{
			"experience_json": `[]`,
			"is_correct":      "true",
			"query":           "q",
			"description":     "d",
		}, fbNode("n", "nodeC", nil))
		require.Len(t, items, 1)
		assert.Equal(t, "nodeC", items[0]["content"])

		// blob 为空且 expList 非空（不能由同一 experience_json 同时产生，构造如 query/description 缺失时）
		items = ReasoningBankItemDictsFromMetadata(map[string]any{
			"experience_json": `["e1"]`,
		}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "Memory", items[0]["title"])
		assert.Equal(t, "e1", items[0]["content"])

		// blob、q、d 全空但有 cognition shape（is_correct/query/description）时由 expList 兜底
		items = ReasoningBankItemDictsFromMetadata(map[string]any{
			"is_correct": "true", "query": "q", "description": "d",
		}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "q", items[0]["title"])
		assert.Equal(t, "d", items[0]["description"])
		assert.Equal(t, "q", items[0]["content"])
	})

	t.Run("最终兜底 title/content 来源", func(t *testing.T) {
		items := ReasoningBankItemDictsFromMetadata(
			map[string]any{"content": "raw"}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "Memory", items[0]["title"])
		assert.Equal(t, "raw", items[0]["content"])

		// title 来源优先级：when_to_use / section / description / query / attrs domain / Memory
		titleCases := []struct {
			md   map[string]any
			want string
		}{
			{map[string]any{"when_to_use": "W", "content": "x"}, "W"},
			{map[string]any{"section": "S", "memory_text": "x"}, "S"},
			{map[string]any{"description": "D", "content": "x"}, "D"},
			{map[string]any{"query": "Q", "content": "x"}, "Q"},
			{map[string]any{"attributes_json": `{"domain":"dom"}`, "content": "x"}, "dom"},
		}
		for _, tc := range titleCases {
			items := ReasoningBankItemDictsFromMetadata(tc.md, nil)
			require.Len(t, items, 1)
			assert.Equal(t, tc.want, items[0]["title"])
		}

		// memory_text / experience_json / node.Content 兜底
		items = ReasoningBankItemDictsFromMetadata(map[string]any{"memory_text": "mt"}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "mt", items[0]["content"])
		items = ReasoningBankItemDictsFromMetadata(map[string]any{"experience_json": `["e"]`}, nil)
		require.Len(t, items, 1)
		assert.Equal(t, "e", items[0]["content"])
		items = ReasoningBankItemDictsFromMetadata(map[string]any{}, fbNode("n", "nodeC", nil))
		require.Len(t, items, 1)
		assert.Equal(t, "nodeC", items[0]["content"])
		// 无任何内容返回空
		assert.Empty(t, ReasoningBankItemDictsFromMetadata(map[string]any{}, nil))
	})
}

// TestIOFallback_Auxiliary 覆盖 io_fallback.go 的辅助函数边界。
func TestIOFallback_Auxiliary(t *testing.T) {
	// parseJSONObjectOrValue
	v, ok := parseJSONObjectOrValue(`{"a":1}`)
	assert.True(t, ok)
	assert.Equal(t, map[string]any{"a": float64(1)}, v)
	_, ok = parseJSONObjectOrValue(`{bad`)
	assert.False(t, ok)
	v, ok = parseJSONObjectOrValue(map[string]any{"a": 1})
	assert.True(t, ok)
	assert.Equal(t, map[string]any{"a": 1}, v)

	// asString
	assert.Equal(t, "", asString(nil))
	assert.Equal(t, "s", asString("s"))
	assert.Equal(t, "1", asString(1))

	// expJSONToText
	assert.Equal(t, "", expJSONToText(nil))
	assert.Equal(t, "", expJSONToText("bad"))
	assert.Equal(t, "a\nb", expJSONToText(`["a",null,"","b"]`))
	assert.Equal(t, "scalar", expJSONToText(`"scalar"`))

	// attrsDomain
	assert.Equal(t, "", attrsDomain(nil))
	assert.Equal(t, "", attrsDomain("bad"))
	assert.Equal(t, "", attrsDomain(`[1]`))
	assert.Equal(t, "dev", attrsDomain(`{"domain":"dev"}`))

	// parseExperienceList
	assert.Empty(t, parseExperienceList(map[string]any{}))
	assert.Empty(t, parseExperienceList(map[string]any{"experience_json": "bad"}))
	assert.Equal(t, []string{`{"a":1}`}, parseExperienceList(map[string]any{"experience_json": `{"a":1}`}))
	assert.Equal(t, []string{"single"}, parseExperienceList(map[string]any{"experience_json": `"single"`}))
	// 非字符串非数组对象：asString 返回 JSON 文本
	assert.Equal(t, []string{`{"a":1}`}, parseExperienceList(map[string]any{"experience_json": map[string]any{"a": 1}}))
	assert.Equal(t, []string{"a", "b"}, parseExperienceList(map[string]any{"experience_json": `["a",null,"","b"]`}))

	// memoryItemDicts
	assert.Nil(t, memoryItemDicts(map[string]any{}))
	assert.Nil(t, memoryItemDicts(map[string]any{"memory": 123}))
	assert.Empty(t, memoryItemDicts(map[string]any{"memory": `[1,2]`}))
	assert.Empty(t, memoryItemDicts(map[string]any{"memory": []any{1, "x"}}))
	items := memoryItemDicts(map[string]any{"memory": []any{map[string]any{"title": "t"}}})
	require.Len(t, items, 1)
	assert.Equal(t, "t", items[0]["title"])

	// joinRBParts
	assert.Equal(t, "", joinRBParts("", " ", ""))
	assert.Equal(t, "a", joinRBParts("a", "", ""))
	assert.Equal(t, "a\nb\nc", joinRBParts(" a ", "b", "c"))

	// looksLikeReMe / looksLikeACE / cognitionHasShape
	assert.False(t, looksLikeReMe(map[string]any{"when_to_use": "w"}))
	assert.True(t, looksLikeReMe(map[string]any{"when_to_use": "w", "content": "c"}))
	assert.False(t, looksLikeACE(map[string]any{"when_to_use": "w", "section": "s", "content": "c"}))
	assert.True(t, looksLikeACE(map[string]any{"section": "s", "content": "c"}))
	assert.False(t, cognitionHasShape(map[string]any{"is_correct": "none", "query": "q", "description": "d"}))
	assert.True(t, cognitionHasShape(map[string]any{"is_correct": "true", "query": "q", "description": "d"}))
	assert.True(t, cognitionHasShape(map[string]any{"experience_json": `["e"]`}))

	// truncateRunes
	assert.Equal(t, "abc", truncateRunes("abc", 5))
	assert.Equal(t, "ab", truncateRunes("abc", 2))
	assert.Equal(t, "中文", truncateRunes("中文x", 2))

	// strPtr
	p := strPtr("x")
	require.NotNil(t, p)
	assert.Equal(t, "x", *p)
}
