package query_rewriter

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
)

// TestFillTemplate 占位符替换（Python TestFillTemplate 2 例）
func TestFillTemplate(t *testing.T) {
	// 占位符替换
	assert.Equal(t, "a=1 b=2", fillTemplate("a={a} b={b}",
		templateKV{key: "a", value: "1"}, templateKV{key: "b", value: "2"}))
	// JSON 示例花括号不误伤
	assert.Equal(t, `output: hi, example: {"x":1}`,
		fillTemplate(`output: {history}, example: {"x":1}`, templateKV{key: "history", value: "hi"}))
}

// TestFillTemplate_声明序语义 T-03：对齐 Python kwargs 按声明序迭代——
// history 先替换、query 后替换；history 值中的字面 {query} 占位符
// 会被后续 query 值替换（map 迭代序随机时 50% 概率破坏该语义）。
func TestFillTemplate_声明序语义(t *testing.T) {
	out := fillTemplate("H={history} Q={query}",
		templateKV{key: "history", value: "user discussed {query} syntax"},
		templateKV{key: "query", value: "real query"},
	)
	// Python 语义：history 先替换 → "{query} syntax" 中的占位符再被 query 值替换
	assert.Equal(t, "H=user discussed real query syntax Q=real query", out)
}


// TestSchemaRepair schema 校验修复（Python TestSchemaRepair 5 例 + typo 特判）
func TestSchemaRepair(t *testing.T) {
	compressSchema := map[string]llmjson.SchemaFieldType{"theme": llmjson.FieldList, "summary": llmjson.FieldString}

	// compress schema 原样通过
	out := schemaRepair(map[string]any{"theme": []any{"a"}, "summary": "b"}, compressSchema)
	assert.Equal(t, map[string]any{"theme": []any{"a"}, "summary": "b"}, out)

	// None/缺失字段填默认（Python: output.get(field) 缺失或 None 同路径）
	out = schemaRepair(map[string]any{"theme": nil, "summary": nil}, compressSchema)
	assert.Equal(t, []any{}, out["theme"])
	assert.Equal(t, "", out["summary"])

	// rewrite schema 全字段
	rewriteSchema := map[string]llmjson.SchemaFieldType{
		"before": llmjson.FieldString, "intention": llmjson.FieldString,
		"standalone_query": llmjson.FieldString, "references": llmjson.FieldDict,
		"missing": llmjson.FieldList, "typo": llmjson.FieldList,
		"gibberish": llmjson.FieldList, "from_history": llmjson.FieldString,
	}
	raw := map[string]any{
		"before": "那运费呢？", "intention": "咨询运费",
		"standalone_query": "淘美乐退货的运费谁出？",
		"references":       map[string]any{"那": "退货运费"},
		"missing":          []any{}, "typo": []any{}, "gibberish": []any{},
		"from_history": "history",
	}
	out = schemaRepair(raw, rewriteSchema)
	assert.Equal(t, "淘美乐退货的运费谁出？", out["standalone_query"])
	assert.Equal(t, []any{}, out["typo"])

	// typo 子结构修复（合法 dict 元素三键收敛）
	out = schemaRepair(
		map[string]any{"typo": []any{map[string]any{"original": "teh", "corrected": "the", "reason": "typo"}}},
		map[string]llmjson.SchemaFieldType{"typo": llmjson.FieldList},
	)
	typoList := out["typo"].([]any)
	assert.Equal(t, "teh", typoList[0].(map[string]any)["original"])
	assert.Equal(t, "the", typoList[0].(map[string]any)["corrected"])

	// Go 增强：typo 非 dict 元素 forceJSON 包裹后三键白名单收敛——
	// 字符串 "teh" 解析失败包成 {"typo":"teh"}，白名单键全缺失 → 三键皆 ""
	// （Python L160-170 同款：item.get(key) 拿不到白名单键填 ""）
	out = schemaRepair(
		map[string]any{"typo": []any{"teh"}},
		map[string]llmjson.SchemaFieldType{"typo": llmjson.FieldList},
	)
	typoList = out["typo"].([]any)
	assert.Equal(t, map[string]any{"original": "", "corrected": "", "reason": ""},
		typoList[0].(map[string]any))

	// Go 增强：typo 元素是 JSON 字符串（含白名单键）→ forceJSON 解析后键存活
	out = schemaRepair(
		map[string]any{"typo": []any{`{"original":"teh","corrected":"the","reason":"spelling"}`}},
		map[string]llmjson.SchemaFieldType{"typo": llmjson.FieldList},
	)
	typoList = out["typo"].([]any)
	assert.Equal(t, "teh", typoList[0].(map[string]any)["original"])
	assert.Equal(t, "the", typoList[0].(map[string]any)["corrected"])
	assert.Equal(t, "spelling", typoList[0].(map[string]any)["reason"])

	// Go 增强：typo dict 元素缺键/None 值/非 str 值三态收敛（Python L164-170）
	out = schemaRepair(
		map[string]any{"typo": []any{map[string]any{"original": 123, "corrected": nil}}},
		map[string]llmjson.SchemaFieldType{"typo": llmjson.FieldList},
	)
	item := out["typo"].([]any)[0].(map[string]any)
	assert.Equal(t, "123", item["original"]) // 非 str → forceString
	assert.Equal(t, "", item["corrected"])   // None → ""
	assert.Equal(t, "", item["reason"])      // 缺失 → ""

	// Go 增强：typo 非 list 输入先 forceList 化（Python L156-157）
	out = schemaRepair(
		map[string]any{"typo": "teh"},
		map[string]llmjson.SchemaFieldType{"typo": llmjson.FieldList},
	)
	assert.Len(t, out["typo"], 1)

	// 正常空输入不报错（Python "非 dict → 155604" 在 Go 编译期消解，spec §8）
	schemaRepair(map[string]any{}, compressSchema)

	// 类型不匹配 force 转换：string 字段给数字（Python L175-177）
	out = schemaRepair(map[string]any{"summary": 123}, compressSchema)
	assert.Equal(t, "123", out["summary"])

	// 类型不匹配 force 转换：list 字段给字符串（Python L178-179）
	out = schemaRepair(map[string]any{"theme": "a"}, compressSchema)
	assert.Equal(t, []any{"a"}, out["theme"])

	// 类型不匹配 force 转换：dict 字段给 JSON 字符串（Python L180-181）
	out = schemaRepair(map[string]any{"references": `{"k":"v"}`},
		map[string]llmjson.SchemaFieldType{"references": llmjson.FieldDict})
	assert.Equal(t, map[string]any{"k": "v"}, out["references"])
}
