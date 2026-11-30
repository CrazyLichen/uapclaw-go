package query_rewriter

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// templateKV 模板占位符替换的有序键值对。
// T-03：用切片而非 map（对齐 Python **kwargs 按声明序迭代——
// history 先替换、query 后替换，后值可包含已被前值引入的 {key} 占位符；
// map 迭代序随机会 50% 概率破坏该替换顺序语义）。
type templateKV struct {
	key   string
	value string
}

// fillTemplate 只替换模板中显式 {key} 占位符，其他花括号不动
// （JSON 示例不触发 str.format KeyError，Python _fill_template）。
func fillTemplate(template string, kv ...templateKV) string {
	out := template
	for _, pair := range kv {
		out = strings.ReplaceAll(out, "{"+pair.key+"}", pair.value)
	}
	return out
}

// schemaRepair schema 校验修复入口（Python _schema_repair）。通用类型校正
// 收口 llmjson.SchemaRepair 共享单点（31.3 IntentNode 视觉抽取同用）；
// 本包保留 rewrite schema 特有的 typo 字段三键收敛特判（Python L155-173）。
// typo 预处理在通用修复前执行：收敛产物为 []any(map[string]any)，与
// FieldList 最终校验相容（空/已收敛列表原样通过），输出与原实现逐行等价。
func schemaRepair(output map[string]any, outputSchema map[string]llmjson.SchemaFieldType) map[string]any {
	work := make(map[string]any, len(output))
	for k, v := range output {
		work[k] = v
	}
	if _, inSchema := outputSchema["typo"]; inSchema {
		work["typo"] = repairTypoField(work["typo"])
	}
	return llmjson.SchemaRepair(work, outputSchema)
}

// repairTypoField typo 特判：不看 expected_type，先 list 化再逐元素
// 三键（original/corrected/reason）收敛（Python L155-173）。
func repairTypoField(value any) any {
	if _, isList := value.([]any); !isList {
		value = llmjson.ForceList(value)
	}
	repairedTypo := []any{}
	for _, item := range value.([]any) {
		m, isMap := item.(map[string]any)
		if !isMap {
			m = llmjson.ForceJSON("typo", item)
		}
		repairedItem := map[string]any{}
		for _, key := range []string{"original", "corrected", "reason"} {
			v, ok := m[key]
			if !ok || v == nil {
				v = ""
			} else if _, isStr := v.(string); !isStr {
				v = llmjson.ForceString(v)
			}
			repairedItem[key] = v
		}
		repairedTypo = append(repairedTypo, repairedItem)
	}
	return repairedTypo
}
