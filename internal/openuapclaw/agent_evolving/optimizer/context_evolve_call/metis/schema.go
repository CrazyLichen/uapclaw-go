package metis

import (
	"encoding/json"
	"maps"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Tip 文本经验条目接口；具体实现为 *BaseTip / *EnvironmentTip / *ExecutionPitfall / *ExecutionPlan。
// Python: schema.py:17 BaseTip 及其子类（用接口保持 isinstance 多态语义）
type Tip interface {
	ReflectionItem
	// Base 返回嵌入的公共字段指针
	Base() *BaseTip
}

// ReflectionItem 反思结果条目（Tip 或 *TipUpdate）。
// Python: reflection.py:38 List[Union[BaseTip, TipUpdate]]
type ReflectionItem interface {
	reflectionItemMarker()
}

// BaseTip 注入 Agent 提示词的文本经验。
// is_invalidated 软删除：保留审计、对所有 LLM 可见面过滤。
// Python: schema.py:17 BaseTip
type BaseTip struct {
	// ID 经验标识
	ID string `json:"id"`
	// SourceTaskIDs 来源任务标识列表
	SourceTaskIDs []string `json:"source_task_ids"`
	// Content 经验文本
	Content string `json:"content"`
	// Category 分类（environment/execution_plan/execution_pitfall）
	Category string `json:"category"`
	// IsInvalidated 是否已失效（软删除）
	IsInvalidated bool `json:"is_invalidated"`
}

// EnvironmentTip 执行环境硬事实（API 行为、约束）。
// Python: schema.py:35 EnvironmentTip(BaseTip)
type EnvironmentTip struct {
	BaseTip
}

// ExecutionPitfall 从失败或低效中提炼的通用警告。
// Python: schema.py:40 ExecutionPitfall(BaseTip)
type ExecutionPitfall struct {
	BaseTip
}

// TaskReference 仅含 query 的任务引用（plan 级别证据上下文）。
// Python: schema.py:44 TaskReference
type TaskReference struct {
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// TaskQuery 任务 query 快照
	TaskQuery string `json:"task_query"`
}

// ExecutionPlan 带 plan-counter 证据的执行方案 Tip。
// Python: schema.py:51 ExecutionPlan(BaseTip)
type ExecutionPlan struct {
	BaseTip
	// RelatedTasks 已消费候选的历史任务引用
	RelatedTasks []TaskReference `json:"related_tasks"`
	// CodifyCandidateTasks 达到阈值前的候选任务证据缓冲
	CodifyCandidateTasks []TaskReference `json:"codify_candidate_tasks"`
	// DependentToolNames 注入时随 plan 拉取的 CodeTool function_name 列表
	DependentToolNames []string `json:"dependent_tool_names"`
}

// TipUpdate 反思指令：失效一个或多个 Tip 并追加一个新 Tip。
// Python: schema.py:88 TipUpdate
type TipUpdate struct {
	// TargetIDs 被失效/合并的目标 Tip ID 列表
	TargetIDs []string
	// NewID 新 Tip ID
	NewID string
	// NewContent 新 Tip 内容
	NewContent string
	// NewDependentToolNames 仅当目标分类为 EXECUTION_PLAN 时生效
	NewDependentToolNames []string
	// SourceTaskIDs 新 Tip 来源任务
	SourceTaskIDs []string
}

// CodeTool 可复用代码工具规格（扁平化）。
// Python: schema.py:106 CodeTool
type CodeTool struct {
	// ID 工具标识（等于 FunctionName）
	ID string `json:"id"`
	// SourceTaskIDs 来源任务标识
	SourceTaskIDs []string `json:"source_task_ids"`
	// FunctionName 函数名
	FunctionName string `json:"function_name"`
	// Docstring 文档字符串
	Docstring string `json:"docstring"`
	// Parameters 参数表：name -> {type, description, default?}
	Parameters map[string]any `json:"parameters"`
	// ReturnAnnotation 返回注解
	ReturnAnnotation string `json:"return_annotation"`
	// Implementation 实现源码
	Implementation string `json:"implementation"`
	// Dependencies 依赖的其它工具函数名
	Dependencies []string `json:"dependencies"`
	// SourcePlanID 来源 ExecutionPlan ID（可选）
	SourcePlanID *string `json:"source_plan_id"`
}

// ──────────────────────────── 常量 ────────────────────────────

// TipCategory 规范分类常量。
// Python: schema.py:16 TipCategory
const (
	TipCategoryEnvironment      = "environment"
	TipCategoryExecutionPlan    = "execution_plan"
	TipCategoryExecutionPitfall = "execution_pitfall"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// Base 返回公共字段指针（指针接收者；嵌入子类指针可调用）。
// Python: schema.py Tip 公共字段访问
func (b *BaseTip) Base() *BaseTip { return b }

// reflectionItemMarker 标记 *BaseTip 属于反思结果条目。
func (b *BaseTip) reflectionItemMarker() {}

// reflectionItemMarker 标记 *TipUpdate 属于反思结果条目。
func (t *TipUpdate) reflectionItemMarker() {}

// IsInvalidatedTip 返回是否失效。
func (b *BaseTip) IsInvalidatedTip() bool { return b.IsInvalidated }

// SetInvalidated 设置失效标记。
func (b *BaseTip) SetInvalidated(v bool) { b.IsInvalidated = v }

// TipClassForCategory 返回分类对应 Tip 构造函数（未知分类回落 BaseTip）。
// Python: schema.py:130 tip_class_for_category
func TipClassForCategory(category string) func(BaseTip) Tip {
	switch category {
	case TipCategoryEnvironment:
		return func(b BaseTip) Tip { return &EnvironmentTip{BaseTip: b} }
	case TipCategoryExecutionPlan:
		return func(b BaseTip) Tip { return &ExecutionPlan{BaseTip: b} }
	case TipCategoryExecutionPitfall:
		return func(b BaseTip) Tip { return &ExecutionPitfall{BaseTip: b} }
	default:
		return func(b BaseTip) Tip { return &b }
	}
}

// TipToDict 序列化一个 Tip 及其子类特有字段。
// Python: schema.py:139 tip_to_dict
func TipToDict(tip Tip) map[string]any {
	if tip == nil {
		return map[string]any{}
	}
	base := tip.Base()
	data := map[string]any{
		"id":              base.ID,
		"category":        base.Category,
		"content":         base.Content,
		"source_task_ids": append([]string(nil), base.SourceTaskIDs...),
		"is_invalidated":  base.IsInvalidated,
	}
	if plan, ok := tip.(*ExecutionPlan); ok {
		related := make([]map[string]any, 0, len(plan.RelatedTasks))
		for _, ref := range plan.RelatedTasks {
			related = append(related, map[string]any{"task_id": ref.TaskID, "task_query": ref.TaskQuery})
		}
		candidates := make([]map[string]any, 0, len(plan.CodifyCandidateTasks))
		for _, ref := range plan.CodifyCandidateTasks {
			candidates = append(candidates, map[string]any{"task_id": ref.TaskID, "task_query": ref.TaskQuery})
		}
		data["related_tasks"] = related
		data["codify_candidate_tasks"] = candidates
		data["dependent_tool_names"] = append([]string(nil), plan.DependentToolNames...)
	}
	return data
}

// TipFromDict 从快照表示反序列化一个 Tip。
// Python: schema.py:157 tip_from_dict
func TipFromDict(data map[string]any) Tip {
	category := stringField(data, "category")
	base := BaseTip{
		ID:            stringField(data, "id"),
		SourceTaskIDs: stringSliceField(data, "source_task_ids"),
		Content:       stringField(data, "content"),
		Category:      category,
		IsInvalidated: boolField(data, "is_invalidated"),
	}
	ctor := TipClassForCategory(category)
	tip := ctor(base)
	if plan, ok := tip.(*ExecutionPlan); ok {
		plan.RelatedTasks = taskRefsField(data, "related_tasks")
		plan.CodifyCandidateTasks = taskRefsField(data, "codify_candidate_tasks")
		plan.DependentToolNames = stringSliceField(data, "dependent_tool_names")
	}
	return tip
}

// ToolToDict 序列化一个提炼代码工具为快照表示。
// Python: schema.py:179 tool_to_dict
func ToolToDict(tool *CodeTool) map[string]any {
	if tool == nil {
		return map[string]any{}
	}
	var sourcePlan any
	if tool.SourcePlanID != nil {
		sourcePlan = *tool.SourcePlanID
	}
	return map[string]any{
		"id":                tool.ID,
		"function_name":     tool.FunctionName,
		"docstring":         tool.Docstring,
		"parameters":        deepCopyMap(tool.Parameters),
		"return_annotation": tool.ReturnAnnotation,
		"implementation":    tool.Implementation,
		"dependencies":      append([]string(nil), tool.Dependencies...),
		"source_task_ids":   append([]string(nil), tool.SourceTaskIDs...),
		"source_plan_id":    sourcePlan,
	}
}

// ToolFromDict 从快照表示反序列化一个代码工具。
// Python: schema.py:194 tool_from_dict
func ToolFromDict(data map[string]any) *CodeTool {
	params, _ := data["parameters"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	returnAnnotation := stringField(data, "return_annotation")
	if returnAnnotation == "" {
		returnAnnotation = "Any"
	}
	implementation := stringField(data, "implementation")
	if implementation == "" {
		implementation = "pass"
	}
	var sourcePlanID *string
	if raw, exists := data["source_plan_id"]; exists && raw != nil {
		if s, ok := raw.(string); ok {
			cp := s
			sourcePlanID = &cp
		}
	}
	return &CodeTool{
		ID:               stringField(data, "id"),
		SourceTaskIDs:    stringSliceField(data, "source_task_ids"),
		FunctionName:     stringField(data, "function_name"),
		Docstring:        stringField(data, "docstring"),
		Parameters:       deepCopyMap(params),
		ReturnAnnotation: returnAnnotation,
		Implementation:   implementation,
		Dependencies:     stringSliceField(data, "dependencies"),
		SourcePlanID:     sourcePlanID,
	}
}

// CloneTip 深拷贝一个 Tip（保留具体子类类型）。
func CloneTip(tip Tip) Tip {
	if tip == nil {
		return nil
	}
	switch v := tip.(type) {
	case *ExecutionPlan:
		cp := *v
		cp.SourceTaskIDs = append([]string(nil), v.SourceTaskIDs...)
		cp.RelatedTasks = append([]TaskReference(nil), v.RelatedTasks...)
		cp.CodifyCandidateTasks = append([]TaskReference(nil), v.CodifyCandidateTasks...)
		cp.DependentToolNames = append([]string(nil), v.DependentToolNames...)
		return &cp
	case *EnvironmentTip:
		cp := *v
		cp.SourceTaskIDs = append([]string(nil), v.SourceTaskIDs...)
		return &cp
	case *ExecutionPitfall:
		cp := *v
		cp.SourceTaskIDs = append([]string(nil), v.SourceTaskIDs...)
		return &cp
	case *BaseTip:
		cp := *v
		cp.SourceTaskIDs = append([]string(nil), v.SourceTaskIDs...)
		return &cp
	default:
		return TipFromDict(TipToDict(tip))
	}
}

// CloneCodeTool 深拷贝一个 CodeTool。
func CloneCodeTool(tool *CodeTool) *CodeTool {
	if tool == nil {
		return nil
	}
	cp := *tool
	cp.SourceTaskIDs = append([]string(nil), tool.SourceTaskIDs...)
	cp.Dependencies = append([]string(nil), tool.Dependencies...)
	cp.Parameters = deepCopyMap(tool.Parameters)
	if tool.SourcePlanID != nil {
		s := *tool.SourcePlanID
		cp.SourcePlanID = &s
	}
	return &cp
}

// CloneCodeTools 深拷贝工具切片。
func CloneCodeTools(tools []*CodeTool) []*CodeTool {
	out := make([]*CodeTool, 0, len(tools))
	for _, tool := range tools {
		out = append(out, CloneCodeTool(tool))
	}
	return out
}

// CloneTips 深拷贝 Tip 切片。
func CloneTips(tips []Tip) []Tip {
	out := make([]Tip, 0, len(tips))
	for _, tip := range tips {
		out = append(out, CloneTip(tip))
	}
	return out
}

// ──────────────────────────── 非导出函数（字段读取/深拷贝辅助） ────────────────────────────

// stringField 读取映射中的字符串字段，缺失或类型不符时返回空串。
func stringField(data map[string]any, key string) string {
	if v, ok := data[key].(string); ok {
		return v
	}
	return ""
}

// boolField 读取映射中的布尔字段，缺失或类型不符时返回 false。
func boolField(data map[string]any, key string) bool {
	if v, ok := data[key].(bool); ok {
		return v
	}
	return false
}

// stringSliceField 读取映射中的字符串切片字段，兼容 []string 与 []any 两种形态。
func stringSliceField(data map[string]any, key string) []string {
	raw, ok := data[key]
	if !ok || raw == nil {
		return []string{}
	}
	out := []string{}
	switch v := raw.(type) {
	case []string:
		out = append(out, v...)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			} else if item != nil {
				out = append(out, toString(item))
			}
		}
	}
	return out
}

// taskRefsField 读取映射中的任务引用列表字段。
func taskRefsField(data map[string]any, key string) []TaskReference {
	raw, ok := data[key]
	if !ok || raw == nil {
		return []TaskReference{}
	}
	out := []TaskReference{}
	switch v := raw.(type) {
	case []TaskReference:
		out = append(out, v...)
	case []map[string]any:
		for _, m := range v {
			out = append(out, TaskReference{
				TaskID:    stringField(m, "task_id"),
				TaskQuery: stringField(m, "task_query"),
			})
		}
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, TaskReference{
					TaskID:    stringField(m, "task_id"),
					TaskQuery: stringField(m, "task_query"),
				})
			}
		}
	}
	return out
}

// toString 把任意值转为字符串（非字符串值序列化为 JSON）。
func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := jsonMarshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// jsonMarshal 序列化辅助（保持 stdlib 一致）。
func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

// deepCopyMap 递归复制 map[string]any（JSON-like 值）。
func deepCopyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = deepCopyValue(v)
	}
	return dst
}

// deepCopyValue 递归复制 JSON-like 值。
func deepCopyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCopyMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = deepCopyValue(item)
		}
		return out
	case []string:
		return append([]string(nil), val...)
	default:
		return v
	}
}

// cloneStringMap 复制 map[string]any（保留 nil）。
func cloneStringMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	maps.Copy(dst, src)
	return dst
}
