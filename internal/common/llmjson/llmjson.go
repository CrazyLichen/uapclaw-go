// Package llmjson LLM 输出 JSON 的提取/解析/修复/Schema 校正共享单点。
// 收口自 query_rewriter/repair.go 通用部分（pythonsem 收口先例同款，规则 8：
// 通用实现单点，消费方直 import）。两层修复链：
// ① ExtractJSON 截取首个 { 到最后 }；② ParseLLMJSON 先 Unmarshal 失败走
// json-repair 修复重试（根非 dict 不再修复）；③ SchemaRepair 按 schema
// 期望类型 force 三兄弟校正 + 缺失默认值。
// 对应 Python 代码：openjiuwen/core/retrieval/query_rewriter（_extract_json/
// _parse_llm_json/_schema_repair/_force_string/_force_list/_force_json）。
package llmjson

// ──────────────────────────── 导入 ────────────────────────────

import (
	"encoding/json"
	"fmt"
	"strings"

	jsonrepair "github.com/RealAlexandreAI/json-repair"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
)

// ──────────────────────────── 枚举 ────────────────────────────

// SchemaFieldType schema 字段期望类型（Python str/list/dict 类型对象）。
type SchemaFieldType int

const (
	// FieldString 期望字符串
	FieldString SchemaFieldType = iota
	// FieldList 期望列表
	FieldList
	// FieldDict 期望字典
	FieldDict
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponent 日志组件标识
	logComponent = logger.ComponentCommon
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ExtractJSON 提取 LLM 输出中首个 { 到最后 } 之间的 JSON 文本（Python _extract_json）。
func ExtractJSON(modelOutput string) string {
	start := strings.IndexByte(modelOutput, '{')
	end := strings.LastIndexByte(modelOutput, '}')
	if start == -1 || end == -1 || end <= start {
		logger.Debug(logComponent).Msg("No JSON object found in model output")
		return ""
	}
	logger.Debug(logComponent).Msg("JSON object from output extracted")
	return modelOutput[start : end+1]
}

// ParseLLMJSON 解析 LLM 输出 JSON 字符串：先 json.Unmarshal，
// 失败再经 json-repair 修复重试；返回 dict 与是否成功，不返回 error
// （Python _parse_llm_json 的 None 语义）。
// 对齐要点：loads 成功但根非 dict（数组/null 字面量）时 Python 直接
// return None 不再尝试 repair；Go null 进 map Unmarshal 成功但 out 为
// nil，nil 守卫即该语义（"null" 测试用例锁定）。
func ParseLLMJSON(jsonStr string) (map[string]any, bool) {
	if strings.TrimSpace(jsonStr) == "" {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &out); err == nil && out != nil {
		return out, true
	}
	// json-repair 修复后重试（Python repair_json 分支）
	result, err := jsonrepair.RepairWithOptions(jsonStr, jsonrepair.RepairOptions{})
	if err != nil {
		return nil, false
	}
	if m, ok := result.Value.(map[string]any); ok {
		logger.Debug(logComponent).Msg("JSON parsed after repair_json")
		return m, true
	}
	return nil, false
}

// SchemaRepair 按 schema 校验修复 LLM 输出：类型不匹配时强制转换，
// 缺失字段填类型默认值。返回只含 schema 字段且类型匹配的 dict（Python _schema_repair）。
// Python 中非 dict 入参与未知类型两分支抛 155604；Go 入参已是
// map[string]any（Python 非 dict 分支编译期消解），SchemaFieldType 仅三态
// （"其他类型"分支同样编译期消解），error 无发生路径，按 Go 惯例去掉 error 返回值。
func SchemaRepair(output map[string]any, outputSchema map[string]SchemaFieldType) map[string]any {
	repaired := map[string]any{}

	for field, expectedType := range outputSchema {
		value, exists := output[field]
		// Python output.get(field)：缺失与 None 同走默认填充路径
		if !exists || value == nil {
			switch expectedType {
			case FieldString:
				value = ""
			case FieldList:
				value = []any{}
			case FieldDict:
				value = map[string]any{}
			}
		}

		// 最终类型校验：不匹配走 force 三兄弟（Python L175-186）
		switch expectedType {
		case FieldString:
			if _, isStr := value.(string); !isStr {
				value = ForceString(value)
			}
		case FieldList:
			if _, isList := value.([]any); !isList {
				value = ForceList(value)
			}
		case FieldDict:
			if _, isMap := value.(map[string]any); !isMap {
				value = ForceJSON(field, value)
			}
		}

		repaired[field] = value
	}
	logger.Debug(logComponent).Msg("Schema check and repair done")
	return repaired
}

// ForceString 值转字符串：dict 走 JSON 序列化（非 ASCII 不转义、
// HTML 字符不转义——utils.MarshalNoEscape 对齐 ensure_ascii=False），
// 失败 Debug 日志后回落 fmt.Sprint；其他类型 fmt.Sprint（Python _force_string）。
func ForceString(raw any) string {
	if m, ok := raw.(map[string]any); ok {
		data, err := utils.MarshalNoEscape(m)
		if err == nil {
			return string(data)
		}
		logger.Debug(logComponent).Msg("json.dumps failed when forcing value to string, using str(raw)")
	}
	return fmt.Sprint(raw)
}

// ForceList 值转列表：list 直返，其他包单元素（Python _force_list）。
func ForceList(raw any) []any {
	if l, ok := raw.([]any); ok {
		return l
	}
	return []any{raw}
}

// ForceJSON 值转 dict：dict 直返；str 尝试 JSON 解析（成 dict 返回 /
// 成功非 dict 包 {key: parsed} / 失败包 {key: raw}）；list/其他包 {key: raw}
// （Python _force_json）。
func ForceJSON(key string, raw any) map[string]any {
	switch v := raw.(type) {
	case map[string]any:
		return v
	case string:
		var parsed any
		if err := json.Unmarshal([]byte(v), &parsed); err == nil {
			if m, ok := parsed.(map[string]any); ok {
				return m
			}
			return map[string]any{key: parsed}
		}
		return map[string]any{key: raw}
	default:
		return map[string]any{key: raw}
	}
}
