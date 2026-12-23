package attribution

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// ToolIDPrefix 工具 id 前缀（tools.py:27）。
const ToolIDPrefix = "attribution"

// ──────────────────────────── 结构体 ────────────────────────────

// ToolOutput 工具执行输出（core.foundation.tool ToolOutput 的本包等价载体）。
type ToolOutput struct {
	// Success 是否成功
	Success bool
	// Content 成功时的 JSON 文本载荷
	Content string
	// Error 失败时的错误文本
	Error string
}

// AttributionTool 一个归因工具：名称/schema/调用闭包（tools.py:57
// 类继承体系的 Go 等价——每工具一个构造函数返回实例，偏差 D-22.10-8）。
type AttributionTool struct {
	// ToolName 工具名
	ToolName string
	// ToolID 工具 id（前缀.名称）
	ToolID string
	// Description 描述
	Description string
	// InputSchema 入参 schema
	InputSchema map[string]any
	// Invoke 执行体
	Invoke func(inputs map[string]any) ToolOutput
}

// attributionToolContext 单个工具实例的共享上下文（tools.py:71 __init__）。
type attributionToolContext struct {
	runtime   AttributionAgentRuntime
	signals   map[string]*DiagnosticSignal
	signalIDs map[string]bool
}

// ok 成功输出（tools.py:84）：载荷 JSON 化为 content。
func (c *attributionToolContext) ok(payload map[string]any) ToolOutput {
	data, _ := json.Marshal(jsonOrdered(payload))
	return ToolOutput{Success: true, Content: string(data)}
}

// fail 失败输出（tools.py:88）。
func (c *attributionToolContext) fail(err string) ToolOutput {
	return ToolOutput{Success: false, Error: err}
}

// nodeMissing 节点不存在提示（tools.py:92）。
func (c *attributionToolContext) nodeMissing(nodeID string) ToolOutput {
	return c.ok(map[string]any{"error": fmt.Sprintf(
		"节点不存在：%s。请核对 node_id（照抄工具返回）。/ Node not found: %s. Verify the node id (copy verbatim from tool output).",
		nodeID, nodeID)})
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SameSubagent 两个节点 id 是否同主体（tools.py:49）。
func SameSubagent(fromID, toID string) bool {
	left, right := splitNodeID(fromID), splitNodeID(toID)
	if left == nil || right == nil {
		return false
	}
	return left[0] == right[0]
}

// BuildAttributionTools 实例化绑定到本次运行时与信号的归因工具全集
// （tools.py:872）。
func BuildAttributionTools(runtime AttributionAgentRuntime, signals []*DiagnosticSignal) []*AttributionTool {
	context := &attributionToolContext{
		runtime:   runtime,
		signals:   map[string]*DiagnosticSignal{},
		signalIDs: map[string]bool{},
	}
	for _, signal := range signals {
		context.signals[signal.SignalID] = signal
		context.signalIDs[signal.SignalID] = true
	}
	tools := []*AttributionTool{
		keywordRegTool(context),
		viewTrajectoryTool(context),
		viewPartialTrajectoryTool(context),
		viewNodeDetailTool(context),
		viewNodeFieldTool(context),
		submitRewardFailureTool(context),
		submitSkillEvolutionCauseTool(context),
		submitExperienceCauseTool(context),
		markSignalTopicTool(context),
		markSignalInvalidTool(context),
		submitSkillEvolutionTool(context),
		submitExperienceEvolutionTool(context),
		submitArtifactImprovementTool(context),
		submitTrajectorySummaryTool(context),
		checkAttributionCompleteTool(context),
	}
	for _, tool := range tools {
		tool.ToolID = ToolIDPrefix + "." + tool.ToolName
	}
	return tools
}

// BuildSummaryTools 摘要专用运行的读面+总结工具（tools.py:896）。
func BuildSummaryTools(runtime AttributionAgentRuntime) []*AttributionTool {
	context := &attributionToolContext{runtime: runtime, signals: map[string]*DiagnosticSignal{}, signalIDs: map[string]bool{}}
	tools := []*AttributionTool{
		keywordRegTool(context),
		viewTrajectoryTool(context),
		viewPartialTrajectoryTool(context),
		viewNodeDetailTool(context),
		viewNodeFieldTool(context),
		submitTrajectorySummaryTool(context),
	}
	for _, tool := range tools {
		tool.ToolID = ToolIDPrefix + "." + tool.ToolName
	}
	return tools
}

// RenderTrajectoryView 主体节点路由到 overview 或 summary 档（tools.py:911）。
func RenderTrajectoryView(nodes []*TrajectoryNode, language string) map[string]any {
	if len(nodes) > 500 {
		return RenderOverview(nodes)
	}
	return RenderSummary(nodes, language)
}

// RenderPartialView 两端节点（含）之间片段的摘要档渲染（tools.py:918）。
func RenderPartialView(nodes []*TrajectoryNode, fromID, toID, language string) map[string]any {
	positions := make(map[string]int, len(nodes))
	for index, node := range nodes {
		positions[node.NodeID] = index
	}
	start, hasStart := positions[fromID]
	end, hasEnd := positions[toID]
	if !hasStart || !hasEnd {
		missing := fromID
		if hasStart {
			missing = toID
		}
		return map[string]any{"error": "node not found in range: " + missing}
	}
	low, high := start, end
	if low > high {
		low, high = high, low
	}
	selected := nodes[low : high+1]
	if len(selected) > 500 {
		return RenderOverview(selected)
	}
	return RenderSummary(selected, language)
}

// ──────────────────────────── 非导出函数（各工具构造，tools.py:102-870） ────────────────────────────

// schemaOf 构造入参 schema（tools.py:30）。
func schemaOf(properties map[string]any, required []string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required}
}

// textProp 双语文本属性（tools.py:34）。
func textProp(cn, en string) map[string]any {
	return map[string]any{"type": "string", "description": cn + " / " + en}
}

// keywordRegTool 正则检索工具（tools.py:102）。
func keywordRegTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "keyword_reg",
		Description: "在选中范围内全部 subagent 的轨迹节点中做正则检索（re.search 语义、忽略大小写），按 subagent 分组返回；全局命中 <30 返回命中节点（node_id、内容片段、上下文），≥30 仅返回各 subagent 命中数量并提示收紧正则。/ Regex search (re.search, case-insensitive) over all subjects' nodes in the selected range, grouped per subject; <30 global hits return matched nodes (node_id, snippet, context), >=30 returns per-subject counts only — tighten the regex.",
		InputSchema: schemaOf(map[string]any{"keyword": textProp("正则表达式（Python re 语法）", "Regex (Python re syntax)")}, []string{"keyword"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			keyword := stringOf(inputs["keyword"])
			if keyword == "" {
				return c.fail("keyword must be a non-empty string")
			}
			return c.ok(c.runtime.SearchKeyword(keyword))
		},
	}
}

// viewTrajectoryTool 查看主体轨迹工具（tools.py:131）。
func viewTrajectoryTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "view_trajectory",
		Description: "按顺序查看某个 subagent 选中范围内的全部轨迹节点；>500 节点返回整体级（时间坐标 + user/error/markers 规则锚点），≤500 返回摘要级（逐行截断内容）。/ View all nodes of one subject's selected range in order; >500 nodes returns the overview level (coordinates + rule anchors), <=500 the summary level (per-line truncated content).",
		InputSchema: schemaOf(map[string]any{"subagent_id": textProp("目标 subagent 的 id，取自 subagent 列表", "Target subagent id, from the subagent list")}, []string{"subagent_id"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			subagentID := stringOf(inputs["subagent_id"])
			if subagentID == "" {
				return c.fail("subagent_id must be a non-empty string")
			}
			return c.ok(c.runtime.RenderTrajectory(subagentID))
		},
	}
}

// viewPartialTrajectoryTool 片段查看工具（tools.py:159）。
func viewPartialTrajectoryTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "view_partial_trajectory",
		Description: "查看同一 subagent 内 [node_id_from, node_id_end] 之间（含两端）的轨迹节点，按节点顺序返回；两端入参顺序不限；跨 subagent 返回错误。/ View nodes between node_id_from and node_id_end (both inclusive, either order) within one subject, in node order; cross-subject input is an error.",
		InputSchema: schemaOf(map[string]any{
			"node_id_from": textProp("片段一端的节点 ID（照抄工具返回）", "Node id of one endpoint (copy verbatim)"),
			"node_id_end":  textProp("片段另一端的节点 ID（照抄工具返回）", "Node id of the other endpoint (copy verbatim)"),
		}, []string{"node_id_from", "node_id_end"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			fromID := stringOf(inputs["node_id_from"])
			toID := stringOf(inputs["node_id_end"])
			if splitNodeID(fromID) == nil || splitNodeID(toID) == nil {
				return c.fail("node_id_from/node_id_end must be valid node ids")
			}
			if !SameSubagent(fromID, toID) {
				return c.ok(map[string]any{"error": fmt.Sprintf(
					"start_node_id 与 end_node_id 属于不同 subagent（%s vs %s），不可成对定位；请分别成条提交。/ start_node_id and end_node_id belong to different subagents (%s vs %s); paired location is not allowed — submit separate entries.",
					fromID, toID, fromID, toID)})
			}
			return c.ok(c.runtime.RenderPartialTrajectory(fromID, toID))
		},
	}
}

// viewNodeDetailTool 节点详情工具（tools.py:200）。
func viewNodeDetailTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "view_node_detail",
		Description: "查看单个节点的完整详情（各字段最多 1000 字符，超长标记 [truncated]，含时间戳与来源 ID）。/ View the full detail of one node (fields capped at 1000 chars with [truncated] marks, incl. timestamps and source ids).",
		InputSchema: schemaOf(map[string]any{"node_id": textProp("目标节点 ID（照抄工具返回）", "Target node id (copy verbatim from tool output)")}, []string{"node_id"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			nodeID := stringOf(inputs["node_id"])
			if splitNodeID(nodeID) == nil {
				return c.fail("node_id must be a valid node id")
			}
			result := c.runtime.RenderNodeDetail(nodeID)
			if _, hasError := result["error"]; hasError {
				return c.nodeMissing(nodeID)
			}
			return c.ok(result)
		},
	}
}

// viewNodeFieldTool 字段窗口工具（tools.py:226）。
func viewNodeFieldTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "view_node_field",
		Description: "按字符窗口读取某节点某字段的一段内容（游标式）：field 仅限 content 或 tool_calls（tool_calls 为 JSON 文本，切片处可能不完整，不影响阅读）；start 为字符起点（缺省 0）；limit 为窗口上限（缺省 50000、最大 50000）；返回 {text, start, end, total_chars, has_more}——续读时把上次的 end 作为下次的 start 照抄，直到 has_more=false；start 超出字段总长时返回空 text 且 has_more=false（非错误）。仅当该节点内容对归因关键、且 view_node_detail 的 [truncated]/field_lengths 表明仍有剩余时才调用，避免浪费预算。/ Read one character window of one node field (cursor-style): field is only content or tool_calls (tool_calls is JSON text; the slice may be structurally incomplete, which is fine for reading); start is the character offset (default 0); limit is the window cap (default 50000, max 50000); returns {text, start, end, total_chars, has_more} — to continue, copy the previous end as the next start until has_more=false; a start at or past the field length returns empty text with has_more=false (not an error). Call only when the node matters for attribution and view_node_detail's [truncated]/field_lengths show remaining content; don't waste budget.",
		InputSchema: schemaOf(map[string]any{
			"node_id": textProp("目标节点 ID（照抄工具返回）", "Target node id (copy verbatim from tool output)"),
			"field":   textProp("字段名：content 或 tool_calls", "Field name: content or tool_calls"),
			"start":   map[string]any{"type": "integer", "description": "字符起点（0-based，缺省 0；续读照抄上次返回的 end）/ character offset (0-based, default 0; copy the previous end to continue)"},
			"limit":   map[string]any{"type": "integer", "description": "窗口上限，缺省 50000、最大 50000 / window cap, default 50000, max 50000"},
		}, []string{"node_id", "field"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			nodeID := stringOf(inputs["node_id"])
			field := stringOf(inputs["field"])
			if splitNodeID(nodeID) == nil {
				return c.fail("node_id must be a valid node id")
			}
			if field != "content" && field != "tool_calls" {
				return c.fail("field must be one of: content, tool_calls")
			}
			startValue, hasStart := inputs["start"]
			if hasStart && startValue != nil {
				start, isInt := startValue.(float64)
				if !isInt || start < 0 {
					return c.fail("start must be a non-negative integer")
				}
			}
			limitValue, hasLimit := inputs["limit"]
			if hasLimit && limitValue != nil {
				limit, isInt := limitValue.(float64)
				if !isInt || limit < 1 {
					return c.fail("limit must be a positive integer")
				}
			}
			effectiveStart := 0
			if value, ok := inputs["start"].(float64); ok {
				effectiveStart = int(value)
			}
			effectiveLimit := FieldWindowLimit
			if value, ok := inputs["limit"].(float64); ok {
				effectiveLimit = int(value)
			}
			if effectiveLimit > FieldWindowLimit {
				return c.fail(fmt.Sprintf("limit must not exceed %d", FieldWindowLimit))
			}
			result := c.runtime.RenderNodeField(nodeID, field, effectiveStart, effectiveLimit)
			if _, hasError := result["error"]; hasError {
				return c.nodeMissing(nodeID)
			}
			return c.ok(result)
		},
	}
}

// entrySchema 归因条目 schema（tools.py:392）。
func entrySchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "定位条目列表 [{text_md, start_node_id, end_node_id?}]；end_node_id 缺省 = 节点级，成对 = 片段级（须同 subagent）。text_md 一句话讲清问题，尽量简单精炼，不写长篇分析。/ Entries [{text_md, start_node_id, end_node_id?}]; omitted end_node_id = node-level, a pair = span-level (same subject). Keep text_md to one concise sentence; no long analysis.",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text_md":       map[string]any{"type": "string", "description": "归因说明（简明）/ concise attribution markdown"},
				"start_node_id": map[string]any{"type": "string", "description": "起始节点 ID / start node id"},
				"end_node_id":   map[string]any{"type": "string", "description": "结束节点 ID（可选）/ end node id (optional)"},
			},
			"required": []string{"text_md", "start_node_id"},
		},
	}
}

// rewardEntrySchema Reward 条目 schema（tools.py:412，附 suggestion 必填）。
func rewardEntrySchema() map[string]any {
	base := entrySchema()
	base["description"] = "条目列表 [{text_md, start_node_id, end_node_id?, suggestion}]；end_node_id 缺省 = 节点级，成对 = 片段级（须同 subagent）。text_md 只写问题，一句话讲清、尽量简单精炼；suggestion 写一条可执行的改进建议（应该怎么改）。/ Entries [{text_md, start_node_id, end_node_id?, suggestion}]; text_md states the problem in one concise sentence; suggestion is one actionable improvement (what to change)."
	items := base["items"].(map[string]any)
	properties := items["properties"].(map[string]any)
	properties["suggestion"] = map[string]any{"type": "string", "description": "可执行的改进建议：应该怎么改 / actionable improvement: what to change"}
	items["required"] = append(toStringSlice(items["required"]), "suggestion")
	return base
}

// causeSchema 三类成因工具的共用入参 schema（tools.py:437）。
func causeSchema(entrySchemaValue map[string]any) map[string]any {
	if entrySchemaValue == nil {
		entrySchemaValue = entrySchema()
	}
	return schemaOf(map[string]any{
		"diag_signal_id": textProp("诊断信号 id（照抄信号列表）", "Diagnostic signal id (copy verbatim from the signal list)"),
		"results":        entrySchemaValue,
	}, []string{"diag_signal_id", "results"})
}

// submitCauseTool 三类定向成因工具的共用执行体（tools.py:290 基类）：
// 一次提交一个信号的全部条目，整条原子生效，重复调用整条覆盖。
func submitCauseTool(c *attributionToolContext, toolName, description string, schema map[string]any, recordMethod string, checkSignal func(string) string, extraEntryError func(map[string]any) string, extraEntryFields func(map[string]any) map[string]any) *AttributionTool {
	return &AttributionTool{
		ToolName:    toolName,
		Description: description,
		InputSchema: schema,
		Invoke: func(inputs map[string]any) ToolOutput {
			signalID := stringOf(inputs["diag_signal_id"])
			if !c.signalIDs[signalID] {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "signal_id is not part of this run"})
			}
			if c.runtime.InvalidSignals()[signalID] {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "signal is marked invalid"})
			}
			if mismatch := checkSignal(signalID); mismatch != "" {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": mismatch})
			}
			entries, failure := validateCauseEntries(c, signalID, inputs["results"], extraEntryError, extraEntryFields)
			if failure != nil {
				return c.ok(failure)
			}
			status := recordCause(c.runtime, recordMethod, signalID, entries)
			c.runtime.OnProgress()
			return c.ok(map[string]any{"status": status, "signal_id": signalID, "accepted_count": len(entries)})
		},
	}
}

// validateCauseEntries 条目校验（tools.py:317 _entry_error）：
// 非空列表、对象形态、start/end 节点 id 合法且同主体、节点存在、
// 工具特有字段校验；任一条目非法整条失败。
func validateCauseEntries(c *attributionToolContext, signalID string, results any, extraEntryError func(map[string]any) string, extraEntryFields func(map[string]any) map[string]any) ([]map[string]any, map[string]any) {
	list, isList := results.([]any)
	if !isList || len(list) == 0 {
		return nil, map[string]any{"status": "error", "signal_id": signalID, "error": "results must be a non-empty list"}
	}
	entries := make([]map[string]any, 0, len(list))
	for _, item := range list {
		entry, isMap := item.(map[string]any)
		if !isMap {
			return nil, map[string]any{"status": "error", "signal_id": signalID, "error": "every entry must be an object"}
		}
		startNodeID := stringOf(entry["start_node_id"])
		endNodeID := stringOf(entry["end_node_id"])
		if splitNodeID(startNodeID) == nil {
			return nil, map[string]any{"status": "error", "signal_id": signalID, "error": "invalid start_node_id: " + startNodeID}
		}
		if endNodeID != "" {
			if splitNodeID(endNodeID) == nil {
				return nil, map[string]any{"status": "error", "signal_id": signalID, "error": "invalid end_node_id: " + endNodeID}
			}
			if !SameSubagent(startNodeID, endNodeID) {
				return nil, map[string]any{"status": "error", "signal_id": signalID, "error": fmt.Sprintf(
					"start_node_id 与 end_node_id 属于不同 subagent（%s vs %s），不可成对定位；请分别成条提交。/ start_node_id and end_node_id belong to different subagents (%s vs %s); paired location is not allowed — submit separate entries.",
					startNodeID, endNodeID, startNodeID, endNodeID)}
			}
		}
		if _, hasError := c.runtime.RenderNodeDetail(startNodeID)["error"]; hasError {
			return nil, map[string]any{"status": "error", "signal_id": signalID, "error": fmt.Sprintf(
				"节点不存在：%s。/ Node not found: %s. Any invalid entry fails the whole call; fix it and resubmit the complete list.",
				startNodeID, startNodeID)}
		}
		if endNodeID != "" {
			if _, hasError := c.runtime.RenderNodeDetail(endNodeID)["error"]; hasError {
				return nil, map[string]any{"status": "error", "signal_id": signalID, "error": fmt.Sprintf(
					"节点不存在：%s。/ Node not found: %s. Any invalid entry fails the whole call; fix it and resubmit the complete list.",
					endNodeID, endNodeID)}
			}
		}
		if extraEntryError != nil {
			if message := extraEntryError(entry); message != "" {
				return nil, map[string]any{"status": "error", "signal_id": signalID, "error": message}
			}
		}
		endValue := (*string)(nil)
		if endNodeID != "" {
			endValue = &endNodeID
		}
		stored := (&AttributionEntry{TextMD: stringOf(entry["text_md"]), StartNodeID: startNodeID, EndNodeID: endValue}).ToDict()
		if extraEntryFields != nil {
			for key, value := range extraEntryFields(entry) {
				stored[key] = value
			}
		}
		entries = append(entries, stored)
	}
	return entries, nil
}

// recordCause 按记录方法名路由到运行时写面（tools.py:298 _record 等价）。
func recordCause(runtime AttributionAgentRuntime, method, signalID string, entries []map[string]any) string {
	switch method {
	case "record_reward_failure":
		return runtime.RecordRewardFailure(signalID, entries)
	case "record_skill_cause":
		return runtime.RecordSkillCause(signalID, entries)
	case "record_experience_cause":
		return runtime.RecordExperienceCause(signalID, entries)
	default:
		return "error"
	}
}

// submitRewardFailureTool reward 失败归因工具（tools.py:449）。
func submitRewardFailureTool(c *attributionToolContext) *AttributionTool {
	return submitCauseTool(c, "submit_reward_failure",
		"提交一条产物评价信号（reward 源）的失败归因：一次调用提交该信号的全部条目，重复调用整条覆盖；每条目为 {text_md, start_node_id, end_node_id?, suggestion}，end 缺省为节点级、成对为片段级（须同 subagent）；任一条目非法则整条报错、不部分记录。text_md 只写问题，一句话讲清、尽量简单精炼；suggestion 写一条可执行的改进建议（应该怎么改）。/ Submit the located cause of one reward-source signal: all entries in one call; re-calls overwrite the whole set; each entry is {text_md, start_node_id, end_node_id?, suggestion}; any invalid entry fails the whole call with no partial record. text_md states the problem in one concise sentence; suggestion is one actionable improvement (what to change).",
		causeSchema(rewardEntrySchema()), "record_reward_failure",
		func(signalID string) string {
			signal, ok := c.signals[signalID]
			if !ok || signal.Source != SignalSourceReward {
				return "submit_reward_failure only accepts reward-source signals"
			}
			return ""
		},
		func(entry map[string]any) string {
			if strings.TrimSpace(stringOf(entry["suggestion"])) == "" {
				return "every reward entry needs a non-empty suggestion (one actionable improvement)"
			}
			return ""
		},
		func(entry map[string]any) map[string]any {
			return map[string]any{"suggestion": strings.TrimSpace(stringOf(entry["suggestion"]))}
		})
}

// skillMarkCheck 已标类别检查（tools.py:493/:516 的共用形态）。
func skillMarkCheck(c *attributionToolContext, category string) func(string) string {
	return func(signalID string) string {
		if _, marked := c.runtime.Marks()[signalID][category]; !marked {
			return fmt.Sprintf("signal is not marked %s; call mark_signal_topic(category=%q) first", category, category)
		}
		return ""
	}
}

// submitSkillEvolutionCauseTool 技能成因工具（tools.py:482）。
func submitSkillEvolutionCauseTool(c *attributionToolContext) *AttributionTool {
	return submitCauseTool(c, "submit_skill_evolution_cause",
		"提交一条**已用 mark_signal_topic(category=\"skill\") 标记**的信号的定位归因；未标记或已标无效的信号会被拒绝。一次调用提交该信号的全部条目，重复调用整条覆盖；任一条目非法则整条报错、不部分记录。text_md 写问题与 skill 执行依据的关系，尽量简单精炼。/ Submit the located cause of one signal already marked with mark_signal_topic(category=\"skill\"); unmarked or invalidated signals are rejected. All entries in one call; re-calls overwrite the whole set. text_md states how the problem relates to the skill's execution; keep it concise.",
		causeSchema(nil), "record_skill_cause", skillMarkCheck(c, MarkCategorySkill), nil, nil)
}

// submitExperienceCauseTool 经验成因工具（tools.py:506）。
func submitExperienceCauseTool(c *attributionToolContext) *AttributionTool {
	return submitCauseTool(c, "submit_experience_cause",
		"提交一条**已用 mark_signal_topic(category=\"experience\") 标记**的信号的定位归因；未标记或已标无效的信号会被拒绝。一次调用提交该信号的全部条目，重复调用整条覆盖；任一条目非法则整条报错、不部分记录。text_md 写经验相关问题依据，尽量简单精炼。/ Submit the located cause of one signal already marked with mark_signal_topic(category=\"experience\"); unmarked or invalidated signals are rejected. All entries in one call; re-calls overwrite the whole set. text_md states the evidence for the experience issue; keep it concise.",
		causeSchema(nil), "record_experience_cause", skillMarkCheck(c, MarkCategoryExperience), nil, nil)
}

// markSignalInvalidTool 信号无效标记工具（tools.py:529）。
func markSignalInvalidTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "mark_signal_invalid",
		Description: "将诊断信号标为无效/无需归因（误判、不重要、或选中范围内找不到相关节点）；标记后无需再为它提交结果，也解除它的 skill/experience 义务。已标 skill/experience 的信号如要撤销标记，唯一方式也是调用本工具。/ Mark a diagnostic signal as invalid/not worth attributing (false positive, unimportant, or no relevant nodes in range); no further submission is needed for it and its skill/experience obligations are released. This is also the only way to undo a topic mark.",
		InputSchema: schemaOf(map[string]any{"diag_signal_id": textProp("诊断信号 id（照抄信号列表）", "Diagnostic signal id (copy verbatim from the signal list)")}, []string{"diag_signal_id"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			signalID := stringOf(inputs["diag_signal_id"])
			if !c.signalIDs[signalID] {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "signal_id is not part of this run"})
			}
			status := c.runtime.MarkSignalInvalid(signalID)
			c.runtime.OnProgress()
			return c.ok(map[string]any{"status": status, "signal_id": signalID})
		},
	}
}

// markSignalTopicTool 信号主题标记工具（tools.py:561）。
func markSignalTopicTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "mark_signal_topic",
		Description: "标记一条诊断信号的演进话题：category=\"skill\" 时必须给 skill_key（取自本次轨迹的 Skill 清单，每次调用只标一个 skill），category=\"experience\" 时不给 skill_key。同一信号可分别标记 skill 与 experience；同一 category 重复调用覆盖。标记是提交 skill/experience 归因与全局演进建议的前提；只判定会沉淀经验时才标 experience。撤销标记只能调用 mark_signal_invalid。/ Mark one diagnostic signal's evolution topic: category=\"skill\" requires skill_key (from the Skill list of this trajectory, one skill per call); category=\"experience\" leaves it empty. A signal may be marked skill and experience separately; re-marking the same category overwrites. Marking is the prerequisite of the skill/experience cause submission and global advice; mark experience only when you decide to distill one. Undo a mark only via mark_signal_invalid.",
		InputSchema: schemaOf(map[string]any{
			"diag_signal_id": textProp("诊断信号 id（照抄信号列表）", "Diagnostic signal id (copy verbatim from the signal list)"),
			"category":       map[string]any{"type": "string", "enum": []string{"skill", "experience"}, "description": "话题类别 / topic category"},
			"skill_key":      textProp("skill 名称或 skill.md 绝对路径（category=skill 时必填）", "Skill name or absolute skill.md path (required when category=skill)"),
			"relation":       map[string]any{"type": "string", "enum": []string{"uses_skill", "caused_by_skill"}, "description": "可选：skill 参与方式，仅供判断记录 / optional skill relation note"},
		}, []string{"diag_signal_id", "category"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			signalID := stringOf(inputs["diag_signal_id"])
			category := stringOf(inputs["category"])
			skillKey := strings.TrimSpace(stringOf(inputs["skill_key"]))
			relation := strings.TrimSpace(stringOf(inputs["relation"]))
			if !c.signalIDs[signalID] {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "signal_id is not part of this run"})
			}
			if c.runtime.InvalidSignals()[signalID] {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "signal is marked invalid"})
			}
			if category != MarkCategorySkill && category != MarkCategoryExperience {
				return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "category must be skill or experience"})
			}
			var skillKeyValue *string
			if category == MarkCategorySkill {
				if !c.runtime.SkillEvolutionEnabled() {
					return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "skill evolution is disabled"})
				}
				if skillKey == "" {
					return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "skill_key is required for category=skill"})
				}
				if !c.runtime.SkillKeys()[skillKey] {
					return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": fmt.Sprintf(
						"skill_key not in this trajectory's Skill list: %s. Copy it verbatim from the Skill list / skill_key 不在本次轨迹的 Skill 清单中，请照抄清单。", skillKey)})
				}
				skillKeyValue = &skillKey
			} else {
				if !c.runtime.TtseAdviceEnabled() {
					return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "experience advice is disabled"})
				}
			}
			var relationValue *string
			if relation != "" {
				if relation != "uses_skill" && relation != "caused_by_skill" {
					return c.ok(map[string]any{"status": "error", "signal_id": signalID, "error": "relation must be uses_skill or caused_by_skill"})
				}
				relationValue = &relation
			}
			status := c.runtime.MarkSignalTopic(signalID, category, skillKeyValue, relationValue)
			c.runtime.OnProgress()
			return c.ok(map[string]any{"status": status, "signal_id": signalID, "category": category})
		},
	}
}

// submitArtifactImprovementTool 产物改进建议工具（tools.py:649，实验路径不参与收口）。
func submitArtifactImprovementTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "submit_artifact_improvement",
		Description: "提交产物/任务执行改进意见（markdown，宽泛信息，每个改进点 ≤200 token）；重复调用整条覆盖。本工具是实验对照路径，可选、不参与收口。/ Submit artifact/execution improvement feedback (markdown, broad; <=200 tokens per point); re-calls overwrite the whole text. Optional experimental path; it does not take part in closure.",
		InputSchema: schemaOf(map[string]any{"md_string": textProp("markdown 改进意见；每个改进点 ≤200 token", "Markdown improvement notes; each point <=200 tokens")}, []string{"md_string"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			mdString := stringOf(inputs["md_string"])
			if strings.TrimSpace(mdString) == "" {
				return c.fail("md_string must be a non-empty string")
			}
			if !c.runtime.ArtifactImprovementRequired() {
				return c.ok(map[string]any{"error": "本次没有评估交付物（框选中没有交付物的最终版本），不提交产物改进意见；把建议写进归因（如调用了 skill，也可写进技能改进）。/ No deliverable was reviewed this run (the selection holds no final version of one): submit no artifact improvement; put advice in attributions (or skill improvements if a skill was used)."})
			}
			status := c.runtime.RecordArtifactImprovement(mdString)
			return c.ok(map[string]any{"status": status})
		},
	}
}

// submitSkillEvolutionTool 技能演进提案工具（tools.py:689）。
func submitSkillEvolutionTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "submit_skill_evolution",
		Description: "提交某个 skill 的演进建议：skill_name_or_filename 必须从本次轨迹的 Skill 清单选择，且该 skill 至少有一条已被标记的归因信号（先 mark_signal_topic 再提交）；每个 skill 至多一份，重复调用整条覆盖。md_string 是整段改进建议 markdown；confidence 是你对该 skill 需要改进的总体置信度（0=没把握，1=非常确信）。/ Submit one skill's evolution advice: skill_name_or_filename must come from this trajectory's Skill list and the skill needs at least one marked signal (mark_signal_topic first). At most one per skill; re-calls overwrite. md_string is the whole markdown advice; confidence (0..1) is your overall confidence that the skill needs improvement.",
		InputSchema: schemaOf(map[string]any{
			"skill_name_or_filename": textProp("Skill 清单里的名称或路径", "Name or path from the Skill list"),
			"md_string":              textProp("markdown 改进意见；每个改进点 ≤200 token", "Markdown improvement notes; each point <=200 tokens"),
			"confidence":             map[string]any{"type": "number", "description": "0-1, default 0.5 / 置信度，缺省 0.5"},
		}, []string{"skill_name_or_filename", "md_string"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			key := strings.TrimSpace(stringOf(inputs["skill_name_or_filename"]))
			mdString := stringOf(inputs["md_string"])
			confidenceValue, hasConfidence := inputs["confidence"]
			confidence := 0.5
			if hasConfidence && confidenceValue != nil {
				value, isNumber := confidenceValue.(float64)
				if !isNumber || value < 0 || value > 1 {
					return c.fail("confidence must be a number within [0, 1]")
				}
				confidence = value
			}
			if key == "" {
				return c.fail("skill_name_or_filename must be a non-empty string")
			}
			if !c.runtime.SkillKeys()[key] {
				return c.ok(map[string]any{"error": fmt.Sprintf(
					"skill not in this trajectory's Skill list: %s. Copy it verbatim from the list, or leave skill evolution out / skill 不在本次轨迹的 Skill 清单中，请照抄清单或不提交。", key)})
			}
			marked := false
			for signalID, categories := range c.runtime.Marks() {
				mark, ok := categories[MarkCategorySkill]
				if ok && !c.runtime.InvalidSignals()[signalID] && mark.SkillKey != nil && *mark.SkillKey == key {
					marked = true
					break
				}
			}
			if !marked {
				return c.ok(map[string]any{"error": "no signal is marked for this skill; call mark_signal_topic(category=\"skill\", skill_key=...) and submit its cause first / 先标记该 skill 的信号并提交归因。"})
			}
			status := c.runtime.RecordSkillEvolution(key, mdString, confidence)
			return c.ok(map[string]any{"status": status, "key": key})
		},
	}
}

// submitExperienceEvolutionTool 经验演化判定工具（tools.py:757）。
func submitExperienceEvolutionTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "submit_experience_evolution",
		Description: "提交本次诊断的经验沉淀判定：outcome 必填（success / partial / fail），suggestions 是 1-3 条 fact/tip 预览（可选）；每次诊断至多一份，重复调用整条覆盖。提交前必须已用 mark_signal_topic(category=\"experience\") 标记至少一条信号。/ Submit this diagnosis's experience verdict: outcome is required (success / partial / fail); suggestions are 1-3 fact/tip previews (optional). At most one per diagnosis; re-calls overwrite. At least one signal must already be marked with mark_signal_topic(category=\"experience\").",
		InputSchema: schemaOf(map[string]any{
			"outcome":     map[string]any{"type": "string", "enum": []string{"success", "partial", "fail"}, "description": "经验判定结果 / experience outcome"},
			"suggestions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "1-3 条 fact/tip 预览（可选）/ 1-3 fact/tip previews (optional)"},
		}, []string{"outcome"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			outcome := stringOf(inputs["outcome"])
			rawSuggestions, hasSuggestions := inputs["suggestions"]
			if outcome != "success" && outcome != "partial" && outcome != "fail" {
				return c.fail("outcome must be one of: success, partial, fail")
			}
			if hasSuggestions && rawSuggestions != nil {
				if _, isList := rawSuggestions.([]any); !isList {
					return c.fail("suggestions must be a list of strings")
				}
			}
			var suggestions []string
			if hasSuggestions && rawSuggestions != nil {
				for _, item := range listOf(rawSuggestions) {
					if trimmed := strings.TrimSpace(stringOf(item)); trimmed != "" {
						suggestions = append(suggestions, trimmed)
					}
				}
			}
			marked := false
			for signalID, categories := range c.runtime.Marks() {
				if _, ok := categories[MarkCategoryExperience]; ok && !c.runtime.InvalidSignals()[signalID] {
					marked = true
					break
				}
			}
			if !marked {
				return c.ok(map[string]any{"error": "no signal is marked experience; call mark_signal_topic(category=\"experience\") first / 先标记经验信号。"})
			}
			status := c.runtime.RecordExperienceEvolution(outcome, suggestions)
			return c.ok(map[string]any{"status": status})
		},
	}
}

// submitTrajectorySummaryTool 轨迹总结工具（tools.py:814）。
func submitTrajectorySummaryTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "submit_trajectory_summary",
		Description: "提交这段轨迹的叙事摘要：发生了什么、存在哪些问题（含未标记规则信号的归因结论）。一段话即可，控制在 300 字以内，不要包含具体节点 id（如 main:0）；覆盖式；收口必交。/ Submit this trajectory's narrative summary: what happened and what problems exist (including conclusions for unmarked rule signals). One paragraph; keep it within 300 characters; do not include concrete node ids (e.g. main:0); overwrites; required before finishing.",
		InputSchema: schemaOf(map[string]any{"summary": textProp("轨迹摘要（一段话，≤300 字，不含节点 id）", "Trajectory summary (one paragraph, ≤300 chars, no node ids)")}, []string{"summary"}),
		Invoke: func(inputs map[string]any) ToolOutput {
			summary := strings.TrimSpace(stringOf(inputs["summary"]))
			if summary == "" {
				return c.fail("summary must be a non-empty string")
			}
			status := c.runtime.RecordTrajectorySummary(summary)
			return c.ok(map[string]any{"status": status})
		},
	}
}

// checkAttributionCompleteTool 收口校验工具（tools.py:845）。
func checkAttributionCompleteTool(c *attributionToolContext) *AttributionTool {
	return &AttributionTool{
		ToolName:    "check_attribution_complete",
		Description: "校验归因是否收口：reward 信号已归因或标无效；被标 skill/experience 的信号已提交对应归因；每个被标 skill 有全局建议、被标 experience 有经验判定；轨迹摘要已提交。返回 all_done，false 时附未完成分组；宣布结束前必须调用并收到 all_done=true。/ Verify attribution closure: reward signals attributed or invalidated; marked skill/experience signals have their cause; every marked skill has global advice and marked experience has a verdict; the trajectory summary is submitted. Returns all_done, with pending groups when false; must be called and return all_done=true before finishing.",
		InputSchema: schemaOf(map[string]any{}, []string{}),
		Invoke: func(inputs map[string]any) ToolOutput {
			signals := make([]*DiagnosticSignal, 0, len(c.signals))
			for _, signal := range c.signals {
				signals = append(signals, signal)
			}
			sort.Slice(signals, func(i, j int) bool { return signals[i].SignalID < signals[j].SignalID })
			return c.ok(CompletionState(c.runtime, signals, c.runtime.SkillEvolutionEnabled(), c.runtime.TtseAdviceEnabled()))
		},
	}
}

// jsonOrdered 保持插入序的 JSON 序列化载体（Go map 无序，键序漂移见 D-22.4-6）。
func jsonOrdered(payload map[string]any) any {
	return payload
}

// toStringSlice any 转字符串切片。
func toStringSlice(value any) []string {
	if list, ok := value.([]string); ok {
		return list
	}
	return nil
}
