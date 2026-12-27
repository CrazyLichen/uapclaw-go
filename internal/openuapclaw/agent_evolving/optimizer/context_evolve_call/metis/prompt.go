package metis

import (
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CodifiedPlanTools 本轮 plan 提炼出的 (plan, tools) 对。
// Python: prompt.py:62 Sequence[Tuple[BaseTip, Sequence[CodeTool]]]
type CodifiedPlanTools struct {
	// Plan 执行方案 Tip
	Plan Tip
	// Tools 由该 plan 提炼出的代码工具
	Tools []*CodeTool
}

// TextReflectPromptOptions 文本反思提示词构建参数。
type TextReflectPromptOptions struct {
	// Query 当前任务 query
	Query string
	// Trajectory 轨迹文本
	Trajectory string
	// ExistingTips 现有经验 Tip（渲染存活项）
	ExistingTips []Tip
	// ExistingTools 现有代码工具
	ExistingTools []*CodeTool
	// RecentQueries 最近任务 query FIFO
	RecentQueries []string
	// RecentlyCodified 本轮刚提炼的 plan->tools
	RecentlyCodified []CodifiedPlanTools
	// Outcome 任务结果（缺省 Unknown）
	Outcome string
	// ExecutorContext 执行环境附加说明
	ExecutorContext string
}

// CodeReflectPromptOptions Plan 级代码提炼提示词构建参数。
type CodeReflectPromptOptions struct {
	// PlanContent plan 内容
	PlanContent string
	// CandidateQueries 触发提炼的候选 query
	CandidateQueries []string
	// RelatedQueries 同 plan 的关联 query
	RelatedQueries []string
	// ExistingTools 现有工具库
	ExistingTools []*CodeTool
	// ExecutorContext 执行环境附加说明
	ExecutorContext string
}

// ──────────────────────────── 常量 ────────────────────────────

// categoryOrder 渲染分类顺序。
// Python: prompt.py:20 _CATEGORY_ORDER
var categoryOrder = []string{
	TipCategoryEnvironment,
	TipCategoryExecutionPlan,
	TipCategoryExecutionPitfall,
}

// TextReflectorPrompt 文本反思提示词模板。
// Python: prompt.py:74 TEXT_REFLECTOR_PROMPT
const TextReflectorPrompt = `You analyze an agent's execution trajectory on a task and extract reusable knowledge entries that will be injected into the agent's prompt for future tasks.

Extract 1-3 high-quality reusable entries when the trajectory contains real reusable signal (efficient sub-procedures, avoidable mistakes, API/tool behavior, hidden constraints, reasoning patterns). Return an empty list [] when nothing passes the quality bar — a vague or generic entry wastes prompt space and can mislead a future agent. You get ONE turn: reason, then emit the final JSON array.
@@EXECUTOR_CONTEXT_SECTION@@
## Knowledge Entry Categories (each entry is exactly one)

1. ENVIRONMENT — a fact about the system, a tool/API's behavior, or a runtime constraint that holds regardless of the task.
   GOOD: "Paginated listing calls default to a small page size; always read the actual default before writing a pagination loop."
   BAD: "Be careful with pagination." (vague, no mechanism)

2. EXECUTION_PLAN — a procedure template for a reusable sub-routine that lets a future agent skip exploration or avoid a wrong path. Prefer a coherent workflow with clear numbered substeps; keep it general and flexible (do not hardcode whole-task scripts or termination policy). Begin with a "When ..." clause naming the sub-goal it applies to.
   GOOD: "When asked for 'the most recent' item from a filtered set: (1) push the filter into the retrieval call, (2) sort by date descending, (3) take the first. Fetching everything and scanning risks missing the target when results paginate."
   BAD: "Plan your steps carefully." (generic, no behavioral change)@@DEPENDENT_TOOLS_CLAUSE@@

3. EXECUTION_PITFALL — a generalizable warning from a failure or inefficiency. Name the TRIGGER (when it applies), the MISTAKE (what goes wrong), and the CONSEQUENCE. Must apply to a class of tasks, not just this instance.
   GOOD: "When searching a paginated source using only the first page, the target may be absent; loop all pages — stopping early risks missing it entirely."
   BAD: "Be careful with API calls." (vague)

@@EXISTING_TIPS_SECTION@@
@@EXISTING_TOOLS_SECTION@@
@@RECENT_QUERIES_SECTION@@
@@RECENTLY_CODIFIED_HINT@@

## Trajectory
Task: @@QUERY@@
Outcome: @@OUTCOME@@

@@TRAJECTORY@@

## Analysis (write this out before the JSON)
1. READING: take the Outcome as authoritative; locate the CAUSE. List the query's constraints/subgoals and map each to the step(s) that handled it. On failure, pinpoint the first diverging step and the concrete reason.
2. CANDIDATES: propose 1-3 distinct reusable candidates (a correct subroutine, a discovered behavior, an avoidable failed call, a hidden constraint, an inefficient detour). Bias to EXECUTION_PLAN for reusable subroutines, EXECUTION_PITFALL for tempting mistakes. Reject any plan whose correctness or scope is uncertain.
3. UPDATES: if a candidate only refines/extends an existing entry above (a near-twin adding a new scope), do NOT create a duplicate — emit an ` + "`update`" + ` that invalidates the target(s) and replaces them with one merged entry.
4. QUALITY GATES (drop any candidate that fails): generalizes beyond this instance; not redundant with an existing entry; concrete trigger + named mechanism anchored to the trajectory; correctly scoped (do not overstate); changes a future agent's behavior.

## Output Format
A single JSON array. Every entry needs an ` + "`action`" + ` discriminator (` + "`create`" + ` or ` + "`update`" + `); malformed ` + "`action`" + ` is rejected. We take the LAST ` + "```json" + ` block.

` + "```json" + `
[
  {
    "action": "create",
    "id": "short_snake_case_name",
    "label": "ENVIRONMENT | EXECUTION_PLAN | EXECUTION_PITFALL",
    "content": "When [condition]... <actionable advice, 1-4 sentences>",
    "source": "success | failure | inefficiency",
    "dependent_tools": ["existing_tool_function_name", ...]
  },
  {
    "action": "update",
    "target_ids": ["existing_tip_id_1", "existing_tip_id_2"],
    "id": "new_snake_case_name",
    "content": "<new merged tip body>",
    "source": "success | failure | inefficiency",
    "dependent_tools": ["existing_tool_function_name", ...]
  }
]
` + "```" + `
If nothing is worth generating, return ` + "```json\\n[]\\n```" + `.

` + "`dependent_tools`" + ` is OPTIONAL and EXECUTION_PLAN-only (omit when no existing tool applies; ignored on ENV/PITFALL). For ` + "`update`" + `, all ` + "`target_ids`" + ` must resolve to existing tips of the SAME category — the new tip inherits that category.
`

// DependentToolsClause 带工具能力时的 dependent_tools 说明段。
// Python: prompt.py:167 _DEPENDENT_TOOLS_CLAUSE
const DependentToolsClause = `
   Dependent tools: if a plan's procedure would call any existing distilled tool listed below, add its exact function name(s) to the plan's optional ` + "`dependent_tools`" + ` field so the tool is surfaced alongside the plan. Only list a tool the plan actually calls; omit the field when none applies.`

// CodeReflectorPlanOnlyPrompt Plan 级代码提炼提示词模板。
// Python: prompt.py:210 CODE_REFLECTOR_PLAN_ONLY_PROMPT
const CodeReflectorPlanOnlyPrompt = `You distill reusable Python helper tools that accelerate an agent's future work.

You are shown a Plan that has already recurred across several distinct tasks (a shared pattern), the task queries that applied it, and the existing tool library. Identify high-reuse routines shared across the queries that are worth being callable helper functions. Returning [] is fully acceptable and often correct if the existing library already suffices. You get ONE turn: reason, then emit the final JSON array.
@@EXECUTOR_CONTEXT_SECTION@@
## Quality bar (a tool earns its place only if it meets ALL)
1. Generality across the class: name at least two structurally different queries that would call it. A tool fitting only one query is an instance solution, not a tool.
2. Fully parameterized: every dimension the underlying operation can vary is a parameter (ids, filters, formats, keys, counts, tokens ...). Default to MORE parameters; silence in the queries is not evidence a dimension is fixed. If you must hardcode a value, say so in the docstring.
3. Real work, not a rename: the body adds logic beyond a single call (lookup, multi-step composition, transformation, error normalization, a calculation). Pure pass-through is discarded.
4. Modularity: prefer atomic helpers that each cover a partial, reusable step over one function that solves a whole query end-to-end. Treat tools as helpers, not solvers.

GOOD: a helper that resolves an entity by name, handles collisions, and returns its id (the search -> resolve -> fetch chain is brittle done step-by-step).
BAD: a function that solves one visible query end-to-end or covers the entire plan.

## Implementation rules (violations crash the tool factory)
1. Required parameters omit ` + "`default`" + `; optional parameters MUST include ` + "`default`" + ` with a concrete JSON value (null, 0, "", false ...). Docstring and schema must agree.
2. NEVER use ` + "`**kwargs`" + ` in the body — the signature is built from ` + "`parameters`" + `. Forward optional args explicitly and assemble a local dict if needed.
3. Reflect on edge cases and RAISE on each (empty result, missing key, unexpected value, failure payload) — never return None/[] on a real error; that looks like success to the agent. The exception message should name what was attempted.
4. Docstring is the agent's only surface when deciding to call — include: one-line summary; a WHEN clause (trigger / query shapes); Returns; behavior on errors/edge cases; per-parameter meaning (valid values, what default/null means). Keep it tight; do not overstate scope — if a tool is narrow, add a "NOT FOR" note.

## Output schema
A single JSON array (we take the LAST ` + "```json" + ` block). Each entry:
` + "```json" + `
[
  {
    "function_name": "verb_noun (e.g. resolve_contact, fetch_all_pages)",
    "docstring": "One-line summary.\\n\\nWhen to use: ...\\nReturns: ...\\nEdge cases: raises X when Y.",
    "parameters": {
      "required_input": {"type": "str", "description": "..."},
      "optional_filter": {"type": "str", "description": "keyword filter; null = no filter", "default": null}
    },
    "return_annotation": "str | int | list | dict | Any",
    "implementation": "Function BODY only (no def line); a plain Python function body."
  }
]
` + "```" + `
Return ` + "```json\\n[]\\n```" + ` if no candidate passes the bar.

@@EXISTING_TOOLS_SECTION@@

## The Plan
@@PLAN_CONTENT@@

## Candidate queries (triggered this codification)
@@CANDIDATE_QUERIES_SECTION@@

## Related queries (same plan, broader scope)
@@RELATED_QUERIES_SECTION@@

Now reason briefly, then emit the final JSON array.
`

// ──────────────────────────── 导出函数 ────────────────────────────

// FormatExistingTips 按分类渲染存活 Tip 供反射模型使用。
// Python: prompt.py:27 format_existing_tips
func FormatExistingTips(tips []Tip, excludeIDs []string) string {
	exclude := make(map[string]struct{}, len(excludeIDs))
	for _, id := range excludeIDs {
		exclude[id] = struct{}{}
	}
	live := make([]Tip, 0, len(tips))
	for _, tip := range tips {
		if tip == nil {
			continue
		}
		b := tip.Base()
		if b.IsInvalidated {
			continue
		}
		if _, skip := exclude[b.ID]; skip {
			continue
		}
		live = append(live, tip)
	}
	lines := []string{"## Existing Knowledge Library"}
	if len(live) == 0 {
		lines = append(lines, "(empty)")
		return strings.Join(lines, "\n") + "\n"
	}
	for _, category := range categoryOrder {
		categoryTips := make([]Tip, 0)
		for _, tip := range live {
			if tip.Base().Category == category {
				categoryTips = append(categoryTips, tip)
			}
		}
		if len(categoryTips) == 0 {
			continue
		}
		lines = append(lines, "\n### "+categoryLabelMap[category])
		for _, tip := range categoryTips {
			lines = append(lines, "- ["+tip.Base().ID+"] "+tip.Base().Content)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// FormatExistingTools 按函数名与首行 docstring 渲染已提炼工具。
// Python: prompt.py:44 format_existing_tools
func FormatExistingTools(tools []*CodeTool) string {
	if len(tools) == 0 {
		return "## Existing Distilled Tools\n(none)\n"
	}
	lines := []string{"## Existing Distilled Tools"}
	for _, tool := range tools {
		head := ""
		if stripped := strings.TrimSpace(tool.Docstring); stripped != "" {
			head = strings.Split(stripped, "\n")[0]
		}
		line := "- `" + tool.FunctionName + "`"
		if head != "" {
			line += ": " + head
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n"
}

// FormatRecentQueries 渲染最近任务 query FIFO。
// Python: prompt.py:55 format_recent_queries
func FormatRecentQueries(queries []string) string {
	if len(queries) == 0 {
		return ""
	}
	lines := []string{"## Recent Task Queries"}
	for _, query := range queries {
		lines = append(lines, "- "+query)
	}
	return strings.Join(lines, "\n") + "\n"
}

// FormatRecentlyCodified 渲染本轮刚提炼的工具。
// Python: prompt.py:62 format_recently_codified
func FormatRecentlyCodified(pairs []CodifiedPlanTools) string {
	live := make([]CodifiedPlanTools, 0, len(pairs))
	for _, pair := range pairs {
		if len(pair.Tools) > 0 {
			live = append(live, pair)
		}
	}
	if len(live) == 0 {
		return ""
	}
	lines := []string{"## Recently Codified Tools"}
	for _, pair := range live {
		names := make([]string, 0, len(pair.Tools))
		for _, tool := range pair.Tools {
			names = append(names, "`"+tool.FunctionName+"`")
		}
		planID := ""
		if pair.Plan != nil {
			planID = pair.Plan.Base().ID
		}
		lines = append(lines, "- plan ["+planID+"] -> "+strings.Join(names, ", "))
	}
	return strings.Join(lines, "\n") + "\n"
}

// BuildTextReflectPrompt 填充文本反思提示词骨架。
// Python: prompt.py:184 build_text_reflect_prompt
func BuildTextReflectPrompt(opts TextReflectPromptOptions) string {
	codeEnabled := len(opts.ExistingTools) > 0 || len(opts.RecentlyCodified) > 0
	dependentClause := ""
	existingToolsSection := ""
	if codeEnabled {
		dependentClause = DependentToolsClause
		existingToolsSection = FormatExistingTools(opts.ExistingTools)
	}
	outcome := opts.Outcome
	if outcome == "" {
		outcome = "Unknown"
	}
	prompt := strings.ReplaceAll(TextReflectorPrompt, "@@EXECUTOR_CONTEXT_SECTION@@", executorContextSection(opts.ExecutorContext))
	prompt = strings.ReplaceAll(prompt, "@@DEPENDENT_TOOLS_CLAUSE@@", dependentClause)
	prompt = strings.ReplaceAll(prompt, "@@EXISTING_TIPS_SECTION@@", FormatExistingTips(opts.ExistingTips, nil))
	prompt = strings.ReplaceAll(prompt, "@@EXISTING_TOOLS_SECTION@@", existingToolsSection)
	prompt = strings.ReplaceAll(prompt, "@@RECENT_QUERIES_SECTION@@", FormatRecentQueries(opts.RecentQueries))
	prompt = strings.ReplaceAll(prompt, "@@RECENTLY_CODIFIED_HINT@@", FormatRecentlyCodified(opts.RecentlyCodified))
	prompt = strings.ReplaceAll(prompt, "@@QUERY@@", opts.Query)
	prompt = strings.ReplaceAll(prompt, "@@OUTCOME@@", outcome)
	prompt = strings.ReplaceAll(prompt, "@@TRAJECTORY@@", opts.Trajectory)
	return prompt
}

// BuildCodeReflectPrompt 填充 Plan 级代码提炼提示词骨架。
// Python: prompt.py:287 build_code_reflect_prompt
func BuildCodeReflectPrompt(opts CodeReflectPromptOptions) string {
	prompt := strings.ReplaceAll(CodeReflectorPlanOnlyPrompt, "@@EXECUTOR_CONTEXT_SECTION@@", executorContextSection(opts.ExecutorContext))
	prompt = strings.ReplaceAll(prompt, "@@EXISTING_TOOLS_SECTION@@", FormatExistingTools(opts.ExistingTools))
	prompt = strings.ReplaceAll(prompt, "@@PLAN_CONTENT@@", opts.PlanContent)
	prompt = strings.ReplaceAll(prompt, "@@CANDIDATE_QUERIES_SECTION@@", bulletQueries(opts.CandidateQueries))
	prompt = strings.ReplaceAll(prompt, "@@RELATED_QUERIES_SECTION@@", bulletQueries(opts.RelatedQueries))
	return prompt
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// executorContextSection 渲染可选执行环境知识段。
// Python: prompt.py:174 _executor_context_section
func executorContextSection(executorContext string) string {
	trimmed := strings.TrimSpace(executorContext)
	if trimmed == "" {
		return ""
	}
	return "\n## Executor Environment\n" + trimmed + "\n"
}

// bulletQueries 渲染 query 列表或 "(none)"。
// Python: prompt.py:283 _bullet_queries
func bulletQueries(queries []string) string {
	if len(queries) == 0 {
		return "(none)"
	}
	lines := make([]string, 0, len(queries))
	for _, q := range queries {
		lines = append(lines, "- "+q)
	}
	return strings.Join(lines, "\n")
}
