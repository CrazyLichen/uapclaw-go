package metis

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ReflectTextOptions 文本反思参数。
type ReflectTextOptions struct {
	TaskID           string
	Query            string
	Trajectory       string
	ExistingTips     []Tip
	ExistingTools    []*CodeTool
	RecentQueries    []string
	RecentlyCodified []CodifiedPlanTools
	Outcome          string
	ExecutorContext  string
}

// ReflectCodePlanOnlyOptions Plan 级代码提炼参数。
type ReflectCodePlanOnlyOptions struct {
	Plan            *ExecutionPlan
	CandidatePairs  [][2]string // (task_id, query)
	RelatedTasks    []TaskReference
	ExistingTools   []*CodeTool
	ExecutorContext string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// jsonFenceOpenRe 匹配 ```json 围栏起点。
// Python: reflection.py:22 _JSON_FENCE_OPEN = re.compile(r"```json\s*")
var jsonFenceOpenRe = regexp.MustCompile("```json\\s*")

// labelToCategory 反思 label → TipCategory 映射。
// Python: reflection.py:25 _LABEL_TO_CATEGORY
var labelToCategory = map[string]string{
	"ENVIRONMENT":       TipCategoryEnvironment,
	"EXECUTION_PLAN":    TipCategoryExecutionPlan,
	"EXECUTION_PITFALL": TipCategoryExecutionPitfall,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ParseReflection 将反射 JSON 条目转为新 Tip 或 TipUpdate 指令。
// Python: reflection.py:38 parse_reflection
func ParseReflection(
	parsed []any,
	taskID string,
	query string,
	existingToolNames []string,
) []ReflectionItem {
	existing := make(map[string]struct{}, len(existingToolNames))
	for _, name := range existingToolNames {
		existing[name] = struct{}{}
	}
	out := make([]ReflectionItem, 0)
	for index, raw := range parsed {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		action := strings.ToLower(strings.TrimSpace(asPyString(entry["action"])))
		if action == "update" {
			targetIDsRaw, isList := entry["target_ids"].([]any)
			newID := entry["id"]
			if !isList || len(targetIDsRaw) == 0 || !isTruthy(newID) {
				debugLog("[reflect] drop update: missing target_ids/id")
				continue
			}
			targetIDs := make([]string, 0, len(targetIDsRaw))
			for _, id := range targetIDsRaw {
				targetIDs = append(targetIDs, pyStr(id))
			}
			dependencies := filterKnownTools(entry["dependent_tools"], existing)
			out = append(out, &TipUpdate{
				TargetIDs:             targetIDs,
				NewID:                 pyStr(newID),
				NewContent:            asPyString(entry["content"]),
				NewDependentToolNames: dependencies,
				SourceTaskIDs:         []string{taskID},
			})
			continue
		}
		if action != "create" {
			continue
		}
		label := strings.ToUpper(strings.TrimSpace(asPyString(entry["label"])))
		category, known := labelToCategory[label]
		content := entry["content"]
		if !known || !isTruthy(content) {
			debugLog("[reflect] drop create: bad label/content")
			continue
		}
		var tipID string
		if idVal := entry["id"]; isTruthy(idVal) {
			tipID = pyStr(idVal)
		} else {
			tipID = fmt.Sprintf("%s_%s_%d", category, taskID, index)
		}
		base := BaseTip{
			ID:            tipID,
			SourceTaskIDs: []string{taskID},
			Content:       pyStr(content),
			Category:      category,
		}
		if category == TipCategoryExecutionPlan {
			dependencies := filterKnownTools(entry["dependent_tools"], existing)
			out = append(out, &ExecutionPlan{
				BaseTip:              base,
				CodifyCandidateTasks: []TaskReference{{TaskID: taskID, TaskQuery: query}},
				DependentToolNames:   dependencies,
			})
			continue
		}
		out = append(out, TipClassForCategory(category)(base))
	}
	return out
}

// ReflectText 将一条轨迹反思为可复用 Tip 与 TipUpdate。
// Python: reflection.py:114 reflect_text
func ReflectText(ctx context.Context, llm PromptLLM, opts ReflectTextOptions) ([]ReflectionItem, error) {
	prompt := BuildTextReflectPrompt(TextReflectPromptOptions{
		Query:            opts.Query,
		Trajectory:       opts.Trajectory,
		ExistingTips:     opts.ExistingTips,
		ExistingTools:    opts.ExistingTools,
		RecentQueries:    opts.RecentQueries,
		RecentlyCodified: opts.RecentlyCodified,
		Outcome:          opts.Outcome,
		ExecutorContext:  opts.ExecutorContext,
	})
	text, err := llm.AsyncGenerate(ctx, prompt)
	if err != nil {
		return nil, err
	}
	parsed, ok := parseFencedArray(text)
	if !ok {
		return []ReflectionItem{}, nil
	}
	toolNames := make([]string, 0, len(opts.ExistingTools))
	for _, tool := range opts.ExistingTools {
		toolNames = append(toolNames, tool.FunctionName)
	}
	return ParseReflection(parsed, opts.TaskID, opts.Query, toolNames), nil
}

// ParseCodeTools 将代码反思 JSON 条目转为工具规格。
// Python: reflection.py:141 parse_code_tools
func ParseCodeTools(parsed []any, sourceTaskIDs []string, sourcePlanID *string) []*CodeTool {
	tools := make([]*CodeTool, 0, len(parsed))
	for index, raw := range parsed {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		functionName := "tool_" + fmt.Sprint(index)
		if fn := entry["function_name"]; isTruthy(fn) {
			functionName = pyStr(fn)
		}
		docstring := ""
		if v, exists := entry["docstring"]; exists {
			docstring = asPyString(v)
		}
		params, _ := entry["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		returnAnnotation := "Any"
		if v, exists := entry["return_annotation"]; exists && v != nil {
			returnAnnotation = pyStr(v)
		}
		implementation := "pass"
		if v, exists := entry["implementation"]; exists && v != nil {
			implementation = pyStr(v)
		}
		if sourcePlanID != nil {
			cp := *sourcePlanID
			sourcePlanID = &cp
		}
		tools = append(tools, &CodeTool{
			ID:               functionName,
			SourceTaskIDs:    append([]string(nil), sourceTaskIDs...),
			FunctionName:     functionName,
			Docstring:        docstring,
			Parameters:       deepCopyMap(params),
			ReturnAnnotation: returnAnnotation,
			Implementation:   implementation,
			Dependencies:     []string{},
			SourcePlanID:     sourcePlanID,
		})
	}
	return tools
}

// ReflectCodePlanOnly 将一个反复出现的 plan 提炼为可复用辅助工具。
// Python: reflection.py:170 reflect_code_plan_only
func ReflectCodePlanOnly(ctx context.Context, llm PromptLLM, opts ReflectCodePlanOnlyOptions) ([]*CodeTool, error) {
	if len(opts.CandidatePairs) == 0 {
		return []*CodeTool{}, nil
	}
	candidateQueries := make([]string, 0, len(opts.CandidatePairs))
	sourceTaskIDs := make([]string, 0, len(opts.CandidatePairs))
	for _, pair := range opts.CandidatePairs {
		sourceTaskIDs = append(sourceTaskIDs, pair[0])
		candidateQueries = append(candidateQueries, pair[1])
	}
	relatedQueries := make([]string, 0, len(opts.RelatedTasks))
	for _, ref := range opts.RelatedTasks {
		relatedQueries = append(relatedQueries, ref.TaskQuery)
	}
	planContent := ""
	var planID *string
	if opts.Plan != nil {
		planContent = opts.Plan.Content
		id := opts.Plan.ID
		planID = &id
	}
	prompt := BuildCodeReflectPrompt(CodeReflectPromptOptions{
		PlanContent:      planContent,
		CandidateQueries: candidateQueries,
		RelatedQueries:   relatedQueries,
		ExistingTools:    opts.ExistingTools,
		ExecutorContext:  opts.ExecutorContext,
	})
	text, err := llm.AsyncGenerate(ctx, prompt)
	if err != nil {
		return nil, err
	}
	parsed, ok := parseFencedArray(text)
	if !ok {
		return []*CodeTool{}, nil
	}
	return ParseCodeTools(parsed, sourceTaskIDs, planID), nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseFencedArray 返回文本中最后一个合法 json 围栏 JSON 数组。
// Python: reflection.py:30 _parse_fenced_array
func parseFencedArray(text string) ([]any, bool) {
	var last []any
	found := false
	matches := jsonFenceOpenRe.FindAllStringIndex(text, -1)
	for _, match := range matches {
		start := match[1]
		chunk := strings.TrimLeft(text[start:], " \t\r\n")
		dec := json.NewDecoder(strings.NewReader(chunk))
		var value any
		if err := dec.Decode(&value); err != nil {
			continue
		}
		if arr, ok := value.([]any); ok {
			last = arr
			found = true
		}
	}
	return last, found
}

// filterKnownTools 仅保留存在于 existing 的工具名。
func filterKnownTools(raw any, existing map[string]struct{}) []string {
	result := []string{}
	items, ok := raw.([]any)
	if !ok {
		return result
	}
	for _, item := range items {
		name := pyStr(item)
		if _, ok := existing[name]; ok {
			result = append(result, name)
		}
	}
	return result
}

// asPyString Python str() 近似（缺失值 → ""；字符串原样）。
func asPyString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return pyStr(v)
}

// isTruthy Python 真值近似。
func isTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case string:
		return val != ""
	case bool:
		return val
	case float64:
		return val != 0
	case int:
		return val != 0
	case []any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return true
	}
}

// debugLog 输出反射丢弃调试记录。
func debugLog(msg string) {
	// Python: logger.debug("[reflect] ...")
	logger.Debug(logComponent).Msg(msg)
}
