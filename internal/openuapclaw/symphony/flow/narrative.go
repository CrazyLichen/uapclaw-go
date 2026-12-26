// Package flow 的 narrative 文件：叙事蒸馏——任务描述与执行过程文本（LLM 优先，模板降级）。
//
// 对齐 Python：openjiuwen/symphony/flow/narrative.py（182 行，一比一）。
package flow

import (
	"strings"

	"context"
	"encoding/json"
	"errors"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// ──────────────────────────── 常量 ────────────────────────────

// NarrativeSourceLLM LLM 来源标记（对齐 narrative.py:13）。
const NarrativeSourceLLM = "llm"

// NarrativeSourceTemplate 模板来源标记（对齐 narrative.py:14）。
const NarrativeSourceTemplate = "template"

// memberDefaultDescription 成员缺省描述（对齐 narrative.py:16）。
const memberDefaultDescription = "协作成员能力"

// narrativeSystemPrompt 叙事蒸馏系统提示词（对齐 narrative.py:18，逐字复制）。
const narrativeSystemPrompt = "你是编排经验蒸馏助手。根据历史任务请求和已验证的能力组合结构，" +
	"归纳简短功能名、任务类型描述、适用触发条件、示例请求与执行过程说明。" +
	"name 必须是说明整体功能的英文 kebab-case 名称，不得使用 Skill ID 列表、执行箭头或步骤列表。要求：" +
	"只依据给定材料，不得虚构未出现的能力、步骤或结论；" +
	"不得把相关性表述为因果关系；示例请求必须是对历史请求的改写归纳，" +
	"不得原样复制。只输出 JSON 对象，字段为 " +
	`{"name": str, "task_description": str, "trigger_conditions": str, ` +
	`"example_requests": [str], "execution_narrative": str}。`

// ──────────────────────────── 导出函数 ────────────────────────────

// DistillTexts 蒸馏 applicability 与 execution_narrative；LLM 失败时模板降级（对齐 narrative.py:52）。
func DistillTexts(
	records []*RecipeEvidence,
	skillPack map[string]any,
	maxExamples int,
	llmClient interfaces.SymphonyLLM,
	capabilityInfos map[string]any,
) map[string]any {
	order := TopologicalOrder(skillPack)
	members := []any{}
	for _, capabilityID := range order {
		members = append(members, map[string]any{
			"id":          capabilityID,
			"description": memberDescriptionOf(capabilityID, capabilityInfos),
		})
	}
	if llmClient != nil {
		result, err := distillWithLLM(records, members, order, maxExamples, llmClient)
		if err == nil {
			return result
		}
		// 对齐 except Exception: pass——降级模板
	}
	return templateTexts(records, members, order)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// memberDescriptionOf 成员描述（对齐 narrative.py:30）。
func memberDescriptionOf(capabilityID string, capabilityInfos map[string]any) string {
	info, _ := capabilityInfos[capabilityID].(map[string]any)
	if info == nil {
		return memberDefaultDescription
	}
	text := pyStrip(stringOrEmpty(info["description"]))
	if text == "" {
		return memberDefaultDescription
	}
	return text
}

// distinctQueries 去重查询（对齐 narrative.py:41）。
func distinctQueries(records []*RecipeEvidence, limit int) []string {
	queries := []string{}
	seen := map[string]struct{}{}
	for _, record := range records {
		query := SanitizeDistilledText(record.Query)
		if query == "" {
			continue
		}
		if _, exists := seen[query]; exists {
			continue
		}
		seen[query] = struct{}{}
		queries = append(queries, query)
	}
	if len(queries) > limit {
		queries = queries[:limit]
	}
	return queries
}

// distillWithLLM LLM 蒸馏（对齐 narrative.py:84）。
func distillWithLLM(
	records []*RecipeEvidence,
	members []any,
	order []string,
	maxExamples int,
	llmClient interfaces.SymphonyLLM,
) (map[string]any, error) {
	queries := distinctQueries(records, maxExamples*2)
	queriesAny := make([]any, len(queries))
	for i, q := range queries {
		queriesAny[i] = q
	}
	userPayload, err := json.Marshal(map[string]any{
		"queries": queriesAny,
		"steps":   toAnySlice(order),
		"members": members,
	})
	if err != nil {
		return nil, err
	}
	// ensure_ascii=False 等价：Marshal 默认原样输出非 ASCII（仅转义 <>& 需关闭）
	userContent := string(userPayload)

	response, err := llmClient.Invoke(context.Background(), interfaces.SymphonyMessages{
		Items: []interfaces.SymphonyMessage{
			{"role": "system", "content": narrativeSystemPrompt},
			{"role": "user", "content": userContent},
		},
	}, nil)
	if err != nil {
		return nil, err
	}
	raw, err := ModelResponseText(response)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return nil, errors.New("narrative distillation produced invalid JSON")
	}
	sourceQueries := []string{}
	for _, record := range records {
		if record.Query != "" {
			sourceQueries = append(sourceQueries, record.Query)
		}
	}
	taskDescription := SanitizeDistilledText(payload["task_description"], sourceQueries...)
	narrative := SanitizeDistilledText(payload["execution_narrative"], sourceQueries...)
	if taskDescription == "" || narrative == "" {
		return nil, errors.New("narrative distillation produced empty text")
	}
	name := skillPackName(SanitizeDistilledText(payload["name"], sourceQueries...), order)
	exampleRequests := []any{}
	rawExamples, _ := payload["example_requests"].([]any)
	for _, item := range rawExamples {
		sanitized := SanitizeDistilledText(item, sourceQueries...)
		if sanitized != "" {
			exampleRequests = append(exampleRequests, sanitized)
		}
	}
	if len(exampleRequests) > maxExamples {
		exampleRequests = exampleRequests[:maxExamples]
	}
	return map[string]any{
		"name": name,
		"applicability": map[string]any{
			"task_description":   taskDescription,
			"trigger_conditions": SanitizeDistilledText(payload["trigger_conditions"], sourceQueries...),
			"example_requests":   exampleRequests,
		},
		"execution_narrative": narrative,
		"narrative_source":    NarrativeSourceLLM,
	}, nil
}

// templateTexts 模板降级（对齐 narrative.py:151）。
func templateTexts(records []*RecipeEvidence, members []any, order []string) map[string]any {
	queries := distinctQueries(records, 3)
	taskDescription := "基于 " + itoa(len(order)) + " 个能力协作完成的任务（" + joinOrder(order) + "）"
	triggerConditions := "用户请求需要多个检索、整理或生成能力接力完成，且任务形态与历史成功执行相似。"
	exampleRequests := []any{}
	for _, query := range queries {
		exampleRequests = append(exampleRequests, "请帮我完成类似任务："+query)
	}
	narrativeSteps := ""
	for i, rawMember := range members {
		member := rawMember.(map[string]any)
		if i > 0 {
			narrativeSteps += "；"
		}
		narrativeSteps += "由能力 " + stringOrEmpty(member["id"]) + "（" + stringOrEmpty(member["description"]) + "）接力执行"
	}
	executionNarrative := "执行过程：" + narrativeSteps + "。"
	return map[string]any{
		"name": skillPackName("", order),
		"applicability": map[string]any{
			"task_description":   taskDescription,
			"trigger_conditions": triggerConditions,
			"example_requests":   exampleRequests,
		},
		"execution_narrative": executionNarrative,
		"narrative_source":    NarrativeSourceTemplate,
	}
}

// skillPackName 稳定可安装功能名（对齐 narrative.py:175）。
func skillPackName(value string, order []string) string {
	raw := pyStrip(value)
	fallbackValue := "skill-pack"
	if len(order) > 0 {
		fallbackValue = order[len(order)-1]
	}
	fallback := NormalizeMetaName(fallbackValue, "skill-pack")
	if raw == "" || containsArrow(raw) {
		return fallback
	}
	return NormalizeMetaName(raw, fallback)
}

// joinOrder " → " 连接（对齐 ' → '.join(order)）。
func joinOrder(order []string) string {
	result := ""
	for i, item := range order {
		if i > 0 {
			result += " → "
		}
		result += item
	}
	return result
}

// containsArrow 箭头检测（对齐 "→" in raw or "->" in raw）。
func containsArrow(raw string) bool {
	return containsSubstring(raw, "→") || containsSubstring(raw, "->")
}

// containsSubstring 子串判定。
func containsSubstring(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && strings.Contains(haystack, needle)
}
