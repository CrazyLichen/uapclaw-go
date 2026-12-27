package metis

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// PromptLLM Metis Manager/Reflector 依赖的文本生成契约。
// Python: Manager/Reflector 调用 llm.async_generate(prompt=...)
type PromptLLM interface {
	AsyncGenerate(ctx context.Context, prompt string) (string, error)
}

// ──────────────────────────── 常量 ────────────────────────────

// ManagerFilterPrompt Manager 选择提示词模板（原文照抄，占位符用 @@ 形式）。
// Python: manager_select.py:20 MANAGER_FILTER_PROMPT
const ManagerFilterPrompt = `You are a Task Orchestrator. Select the exact set of text tips AND code tools the execution agent will need for the task below — in ONE consistent decision.

# Task
@@QUERY@@

# Available Text Tips
Each tip has an id, a category, and advice content.
@@FORMATTED_TIPS@@

# Available Code Tools
Each tool has an id, a signature, and a description (implementations omitted — rely on the signature + description).
@@FORMATTED_TOOLS@@

# Instructions
1. Selection: choose the tips AND tools needed for THIS task as one coherent set.
   - If you pick an EXECUTION_PLAN tip, also pick the code tools its procedure relies on.
   - If a pitfall warns "do not use tool X" and it applies here, drop X.
   - Exclude anything whose scope does not clearly fit a sub-step of this task — a wrongly selected tip or tool misleads the agent.
2. Fitness: for each selected tip, verify it truly applies to a sub-step (break the query down and check); for each selected tool, read its docstring for scope/assumptions that may not hold. Drop anything unsuitable. Selecting nothing is fine.
3. Do not select tips that only concern task-completion mechanics (how/whether to signal the task is done) — that is executor policy, not reusable knowledge.

# Output
Reason in plain prose FIRST, then emit ONE JSON object with EXACTLY two fields:
{"selected_tip_ids": ["..."], "selected_tool_ids": ["..."]}
Use [] for either when none apply. IDs must be EXACTLY as listed above (case-sensitive); do not invent or alter ids.
`

// ──────────────────────────── 全局变量 ────────────────────────────

// categoryLabelMap 分类 → Manager/反射显示标签。
// Python: manager_select.py:16 _CATEGORY_LABEL
var categoryLabelMap = map[string]string{
	TipCategoryEnvironment:      "ENVIRONMENT",
	TipCategoryExecutionPlan:    "EXECUTION_PLAN",
	TipCategoryExecutionPitfall: "EXECUTION_PITFALL",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ToolSignature 将存储工具渲染为紧凑 Python 签名。
// Python: manager_select.py:56 tool_signature
func ToolSignature(tool *CodeTool) string {
	if tool == nil {
		return ""
	}
	names := make([]string, 0, len(tool.Parameters))
	for name := range tool.Parameters {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		info, _ := tool.Parameters[name].(map[string]any)
		typ := "Any"
		if info != nil {
			if v, ok := info["type"]; ok && v != nil {
				typ = pyStr(v)
			}
		}
		if info != nil {
			if def, exists := info["default"]; exists {
				parts = append(parts, fmt.Sprintf("%s: %s = %s", name, typ, pyRepr(def)))
				continue
			}
		}
		parts = append(parts, fmt.Sprintf("%s: %s", name, typ))
	}
	return fmt.Sprintf("%s(%s) -> %s", tool.FunctionName, strings.Join(parts, ", "), tool.ReturnAnnotation)
}

// FormatTipsForFilter 渲染存活 Tip 供 Manager 选择。
// Python: manager_select.py:72 format_tips_for_filter
func FormatTipsForFilter(tips []Tip) string {
	live := make([]Tip, 0, len(tips))
	for _, tip := range tips {
		if tip != nil && !tip.Base().IsInvalidated {
			live = append(live, tip)
		}
	}
	if len(live) == 0 {
		return "(none)"
	}
	lines := make([]string, 0, len(live))
	for _, tip := range live {
		b := tip.Base()
		label, ok := categoryLabelMap[b.Category]
		if !ok {
			label = b.Category
		}
		lines = append(lines, fmt.Sprintf("- %s [%s]: %s", b.ID, label, b.Content))
	}
	return strings.Join(lines, "\n")
}

// FormatToolsForFilter 渲染工具签名与描述供 Manager 选择。
// Python: manager_select.py:81 format_tools_for_filter
func FormatToolsForFilter(tools []*CodeTool) string {
	if len(tools) == 0 {
		return "(none)"
	}
	lines := make([]string, 0, len(tools))
	for _, tool := range tools {
		head := ""
		if stripped := strings.TrimSpace(tool.Docstring); stripped != "" {
			head = strings.Split(stripped, "\n")[0]
		}
		line := fmt.Sprintf("- %s: `%s`", tool.ID, ToolSignature(tool))
		if head != "" {
			line += " — " + head
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// BuildManagerPrompt 用完整候选库填充 Manager 提示词。
// Python: manager_select.py:93 build_manager_prompt
func BuildManagerPrompt(query string, tips []Tip, tools []*CodeTool) string {
	prompt := strings.ReplaceAll(ManagerFilterPrompt, "@@QUERY@@", query)
	prompt = strings.ReplaceAll(prompt, "@@FORMATTED_TIPS@@", FormatTipsForFilter(tips))
	prompt = strings.ReplaceAll(prompt, "@@FORMATTED_TOOLS@@", FormatToolsForFilter(tools))
	return prompt
}

// ParseUnifiedResponse 从 LLM 输出解析 {selected_tip_ids, selected_tool_ids}。
// 容忍代码围栏与前导 prose；存在多个 JSON 对象时取最后一个含选择键的对象；
// 解析失败返回 ([], [])。
// Python: manager_select.py:104 parse_unified_response
func ParseUnifiedResponse(text string) ([]string, []string) {
	candidates := make([]map[string]any, 0)
	consumedUntil := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '{' || i < consumedUntil {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var parsed any
		if err := dec.Decode(&parsed); err != nil {
			continue
		}
		// 记录本轮 JSON 结束位置（InputOffset 相对 text[i:] 起点的字节偏移）
		consumed := i + int(dec.InputOffset())
		if consumed > consumedUntil {
			consumedUntil = consumed
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			continue
		}
		if _, hasTip := obj["selected_tip_ids"]; hasTip {
			candidates = append(candidates, obj)
			continue
		}
		if _, hasTool := obj["selected_tool_ids"]; hasTool {
			candidates = append(candidates, obj)
		}
	}
	if len(candidates) == 0 {
		return []string{}, []string{}
	}
	obj := candidates[len(candidates)-1]
	return idListOf(obj["selected_tip_ids"]), idListOf(obj["selected_tool_ids"])
}

// ManagerSelect 一次 LLM 调用选择相干的 tips + tools 子集（已按候选池校验）。
// Python: manager_select.py:132 manager_select
func ManagerSelect(
	ctx context.Context,
	llm PromptLLM,
	query string,
	tips []Tip,
	tools []*CodeTool,
) ([]string, []string, error) {
	visible := make([]Tip, 0, len(tips))
	for _, tip := range tips {
		if tip != nil && !tip.Base().IsInvalidated {
			visible = append(visible, tip)
		}
	}
	if len(visible) == 0 && len(tools) == 0 {
		return []string{}, []string{}, nil
	}
	text, err := llm.AsyncGenerate(ctx, BuildManagerPrompt(query, visible, tools))
	if err != nil {
		return nil, nil, err
	}
	tipIDs, toolIDs := ParseUnifiedResponse(text)
	validTips := make(map[string]struct{}, len(visible))
	for _, tip := range visible {
		validTips[tip.Base().ID] = struct{}{}
	}
	validTools := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		validTools[tool.ID] = struct{}{}
	}
	filteredTips := make([]string, 0, len(tipIDs))
	for _, id := range tipIDs {
		if _, ok := validTips[id]; ok {
			filteredTips = append(filteredTips, id)
		}
	}
	filteredTools := make([]string, 0, len(toolIDs))
	for _, id := range toolIDs {
		if _, ok := validTools[id]; ok {
			filteredTools = append(filteredTools, id)
		}
	}
	return filteredTips, filteredTools, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// idListOf 将 JSON 值转为字符串 ID 列表（非列表→空）。
func idListOf(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, pyStr(item))
	}
	return out
}

// pyStr Python str() 近似（id 转换用）。
func pyStr(v any) string {
	switch val := v.(type) {
	case nil:
		return "None"
	case string:
		return val
	case bool:
		if val {
			return "True"
		}
		return "False"
	case float64:
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
		return fmt.Sprintf("%v", val)
	default:
		return fmt.Sprint(val)
	}
}

// pyRepr Python repr() 近似（默认参数展示用）。
func pyRepr(v any) string {
	switch val := v.(type) {
	case nil:
		return "None"
	case bool:
		if val {
			return "True"
		}
		return "False"
	case string:
		if strings.Contains(val, "'") && !strings.Contains(val, "\"") {
			return "\"" + val + "\""
		}
		escaped := strings.ReplaceAll(strings.ReplaceAll(val, `\`, `\\`), "'", `\'`)
		return "'" + escaped + "'"
	default:
		return pyStr(val)
	}
}
