package ttse

import (
	"fmt"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ExistingBank 诱导 prompt 的现有 bank 区块。
// Python: prompts.py ExistingBank dataclass
type ExistingBank struct {
	// Facts 现有 FACT 文本块
	Facts string
	// Tips 现有 TIP 文本块
	Tips string
}

// InduceTaskEvidence 单任务诱导证据槽位。
// Python: prompts.py InduceTaskEvidence dataclass
type InduceTaskEvidence struct {
	// TaskQuery 任务目标
	TaskQuery string
	// ConversationSnippet 对话片段
	ConversationSnippet string
	// ToolCallChain 工具调用链
	ToolCallChain string
	// GraderNote 维度分提示
	GraderNote string
}

// InduceBatchEntry 批量诱导的单个任务条目。
// Python: prompts.py induce_batch_prompt 的 group 元素 (task_id, evidence, lbl)
type InduceBatchEntry struct {
	// TaskID 任务标识
	TaskID string
	// Evidence 任务证据
	Evidence InduceTaskEvidence
	// OutcomeLabel 结果标签（SOLVED SUCCESSFULLY 等）
	OutcomeLabel string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// OutcomeLabel success/partial/fail 对应的结果标签。
// Python: prompts.py _OUTCOME_LBL
var OutcomeLabel = map[string]string{
	"success": "SOLVED SUCCESSFULLY",
	"partial": "PARTIALLY SOLVED",
	"fail":    "FAILED COMPLETELY",
}

// FactTipDefinition FACT/TIP 双轨判定核心定义（冻结文本）。
// Python: prompts.py FACT_TIP_DEFINITION
const FactTipDefinition = `Each rule is either a FACT or a TIP, with DIFFERENT grammatical forms.

A FACT is a DECLARATIVE statement about what the environment is like — a latent
regularity of the environment that was verified in this trajectory and is stable
across similar tasks. Typical sources: object/data state, actual API or tool
semantics, domain constraints. Its subject is the world/things, NOT you.
It states how things ARE, with no instruction.

A FACT is NOT a restatement of the system prompt, a skill's SKILL.md, or documented
tool usage. If the knowledge is already written there, do not extract it.

Examples: "objects inside closed containers are not visible until the container is opened",
"this CRM CSV export uses semicolon delimiters, not commas",
"the search API silently truncates queries longer than 200 characters".
A FACT must NOT contain "you should", "must do", or "in order to" — if it does, it's a TIP.

A TIP is a PROCEDURAL rule about what YOU should do, written EXACTLY as:
    When <condition>: use <capability> to <action>
where <capability> is ONE name copied EXACTLY from the Available Capabilities list
(a skill or basic tool such as ` + "`bash`, `python_exec`, `grep`, `read_file`" + `).
Examples:
    When the task analyzes a large log file: use grep to extract matching lines first
    When a csv task needs row counts by group: use python_exec to load and group the csv
    When you need the contents of an existing file: use read_file to inspect it before editing
A TIP without a condition, or whose capability is not in the list, is malformed.

Classify with BOTH tests:
- SUBJECT TEST: about a property of the world -> FACT; about what you do -> TIP.
- NECESSITY TEST: going against it FAILS the task (hard constraint) -> FACT;
  going against it only makes you slower/suboptimal (soft heuristic) -> TIP.
When unsure, default to TIP.

Do NOT extract:
- this turn's user request restated as a rule
- names, secrets, account ids, one-off URLs, or ticket numbers
- guesses not verified in the conversation snippet or tool call chain`

// BlameSystem 失败规则归因系统提示。
// Python: prompts.py BLAME_SYSTEM
const BlameSystem = "You are diagnosing why an agent FAILED a task. The agent had a set of rules " +
	"(facts/tips) in its context during the task. Attribute the failure to AT MOST ONE rule " +
	"that was WRONG or MISLED the agent (caused a wrong action or made it miss the right one). " +
	"If no rule is at fault, say NONE. Be strict: only blame a rule you can tie to a concrete " +
	"wrong step in the trajectory."

// SynthSystem 冲突/近重复消解系统提示。
// Python: prompts.py SYNTH_SYSTEM
const SynthSystem = "You review RETIRED rules removed from the active bank for CONTRADICTIONS " +
	"(two rules that conflict) or near-DUPLICATES. " +
	"If you find a contradiction, propose AT MOST ONE synthesized TIP that resolves it. " +
	"If there are no contradictions, output NONE."

// ──────────────────────────── 导出函数 ────────────────────────────

// InducePrompt 构造单任务诱导 prompt。
// Python: prompts.py:80-152 induce_prompt
func InducePrompt(evidence InduceTaskEvidence, capabilities string, bank ExistingBank, outcome string) string {
	outcomeLbl := "FAILED COMPLETELY"
	guidance := "This task FAILED. Extract LESSONS: (1) FACTS about the environment that CAUSED " +
		"or contributed to the failure (a tool that errored, a missing file, an " +
		"environmental constraint the agent missed) - only verified observations from " +
		"the conversation snippet and tool call chain, not guesses; (2) TIPs about what " +
		"the agent SHOULD have done instead, reframing the mistake as the correct " +
		"positive action: 'When <cond>: use <capability> to <correct action>'. Do NOT " +
		"extract the wrong actions themselves as tips."
	switch outcome {
	case "success":
		outcomeLbl = "SOLVED SUCCESSFULLY"
		guidance = "Extract the tactics and environment facts that LED to this success."
	case "partial":
		outcomeLbl = "PARTIALLY SOLVED"
		guidance = "Extract rules that would help a future agent finish similar tasks fully."
	}
	graderBlock := "\n"
	if evidence.GraderNote != "" {
		graderBlock = "\n" + evidence.GraderNote + "\n"
	}
	taskQuery := evidence.TaskQuery
	if taskQuery == "" {
		taskQuery = "(none)"
	}
	snippet := evidence.ConversationSnippet
	if snippet == "" {
		snippet = "(none)"
	}
	chain := evidence.ToolCallChain
	if chain == "" {
		chain = "(none)"
	}
	capText := capabilities
	if capText == "" {
		capText = "(none)"
	}
	facts := bank.Facts
	if facts == "" {
		facts = "(none)"
	}
	tips := bank.Tips
	if tips == "" {
		tips = "(none)"
	}
	return fmt.Sprintf(`You are extracting reusable knowledge from an agent task that was %s.

%s

How to use the evidence sections below:
- User query = the task goal (do NOT restate it as a rule).
- Conversation snippet = dialogue intent and reasoning.
- Tool call chain = verifiable tool evidence; prefer it when checking facts.
- Existing FACTS / TIPS = dedup boundary; do not repeat or subsume them.

User query (task):
%s

Conversation snippet:
%s

Tool call chain:
%s

Available Capabilities (TIPs may only reference these names):
%s

Existing FACTS:
%s

Existing TIPS:
%s

Outcome: %s
%s%s

Extract NEW rules that would help a future agent on SIMILAR tasks in THIS environment.
Write each rule in the same language as the User query.
Prefer specific, verified observations over vague generalities. Output ONLY new rules,
each on its own line, prefixed [FACT] or [TIP]:
[FACT] <declarative fact about this environment>
[FACT] ...
[TIP] When <condition>: use <capability> to <action>
[TIP] ...
If you have nothing new (everything is already in the existing bank), output exactly: NONE
`, outcomeLbl, FactTipDefinition, taskQuery, snippet, chain, capText, facts, tips, outcomeLbl, graderBlock, guidance)
}

// InduceBatchPrompt 构造批量任务诱导 prompt（一次调用覆盖整批）。
// Python: prompts.py:155-200 induce_batch_prompt
func InduceBatchPrompt(group []InduceBatchEntry, capabilities, existingFacts, existingTips string) string {
	n := len(group)
	blocks := make([]string, 0, n)
	for i, entry := range group {
		grader := ""
		if entry.Evidence.GraderNote != "" {
			grader = "\n" + entry.Evidence.GraderNote
		}
		taskQuery := entry.Evidence.TaskQuery
		if taskQuery == "" {
			taskQuery = "(none)"
		}
		snippet := entry.Evidence.ConversationSnippet
		if snippet == "" {
			snippet = "(none)"
		}
		chain := entry.Evidence.ToolCallChain
		if chain == "" {
			chain = "(none)"
		}
		blocks = append(blocks, fmt.Sprintf("=== Task %d/%d [%s] — %s ===\n"+
			"User query (task):\n%s\n\n"+
			"Conversation snippet:\n%s\n\n"+
			"Tool call chain:\n%s\n"+
			"Outcome: %s%s",
			i+1, n, entry.TaskID, entry.OutcomeLabel,
			taskQuery, snippet, chain, entry.OutcomeLabel, grader))
	}
	tasksBlock := strings.Join(blocks, "\n\n")
	capText := capabilities
	if capText == "" {
		capText = "(none)"
	}
	facts := existingFacts
	if facts == "" {
		facts = "(none)"
	}
	tips := existingTips
	if tips == "" {
		tips = "(none)"
	}
	return fmt.Sprintf(`You are extracting reusable knowledge from a BATCH of %d agent tasks.

%s

How to use the evidence sections below:
- User query = the task goal (do NOT restate it as a rule).
- Conversation snippet = dialogue intent and reasoning.
- Tool call chain = verifiable tool evidence; prefer it when checking facts.
- Existing FACTS / TIPS = dedup boundary; do not repeat or subsume them.

Available Capabilities (TIPs may only reference these names):
%s

Existing FACTS:
%s

Existing TIPS:
%s

The %d tasks in this batch (each with User query, conversation snippet, tool call chain, outcome):
%s

Extract NEW rules that would help a future agent on SIMILAR tasks in THIS environment.
Write each rule in the same language as the User query.
Prioritize rules that GENERALIZE across tasks. For FAILED tasks, extract the lesson (what
the environment required or what the agent SHOULD have done), not the wrong action itself.

Output ONLY new rules, each on its own line, prefixed [FACT] or [TIP]:
[FACT] <declarative fact about this environment>
[TIP] When <condition>: use <capability> to <action>
If you have nothing new, output exactly: NONE
`, n, FactTipDefinition, capText, facts, tips, n, tasksBlock)
}

// BlamePrompt 构造失败归因 prompt。
// Python: prompts.py:212-225 blame_prompt
func BlamePrompt(taskPrompt, trajText, rulesNumbered string) string {
	_ = taskPrompt
	return fmt.Sprintf(`Rules that were in the agent's context during this task (numbered, facts then tips):
%s

The agent FAILED this task. Its trajectory (USER turn is the task; then what it did):
%s

Which ONE rule (by its number) most contributed to the failure by being wrong or misleading?
If none of the rules are at fault (the failure was due to something else), say NONE.

Reply in EXACTLY this format:
VERDICT: <single number from the list above, or NONE>
REASON: <one sentence tying the rule to a concrete wrong step, or why none apply>
`, rulesNumbered, trajText)
}

// SynthesizePrompt 构造冲突消解 prompt。
// Python: prompts.py:236-248 synthesize_prompt
func SynthesizePrompt(rulesNumbered, capabilities string) string {
	return fmt.Sprintf(`Retired rules removed from the active bank (numbered, facts then tips):
%s

Available Capabilities (a synthesized TIP may only reference these):
%s

Find a contradiction or a pair of conflicting/duplicating rules. If one exists, propose
ONE resolving TIP in the form 'When <condition>: use <capability> to <action>'.
Output exactly one line:
[TIP] When <condition>: use <capability> to <action>
If there is no contradiction or duplication, output exactly: NONE
`, rulesNumbered, capabilities)
}

// DetectJudgePrompt 构造一次性回复判分 Judge prompt。
// Python: prompts.py:527-569 detect_judge_prompt
func DetectJudgePrompt(query, finalReply string) string {
	query = truncateRunes(query, 1500)
	if finalReply == "" {
		finalReply = "(empty)"
	}
	return fmt.Sprintf(`You are an advanced AI system serving as an impartial judge for an agent's text reply.
Your primary role is to rigorously evaluate whether the final assistant reply satisfies the user query.
Evaluate objectively, based solely on the evidence in the query and the reply. There is NO file/artifact delivery — only the final assistant reply.

Follow this process strictly:
1. Positioning: treat yourself as a neutral judge; do not rewrite the reply or invent missing content.
2. Goal decomposition: break the user query into concrete, checkable goals/requirements (atomic where possible).
3. Per-goal judgment: for each goal, decide whether the reply meets it, citing brief evidence from the reply (or noting omission).
4. Aggregate outcome from the per-goal results:
   - success: every goal is satisfied; reply is not empty, not a refusal, not a stall.
   - partial: at least one goal is satisfied, but some are unmet or only partly met.
   - fail: no goal is satisfied, or the reply is empty / a refusal / clearly failed.

User query:
%s

Final assistant reply:
%s

For each goal use verdict SATISFIED or UNSATISFIED with a concise justification.
Output ONLY a single JSON object (no markdown fence):
{"goals":[{"goal":"<short goal>","verdict":"SATISFIED|UNSATISFIED","reason":"<brief evidence>"}],"delivery":"answer","outcome":"success|partial|fail","reason":"<one-sentence overall justification>"}
`, query, finalReply)
}

// DedupJudgePrompt 构造规则同义判断 prompt。
// Python: prompts.py:572-590 dedup_judge_prompt
func DedupJudgePrompt(kind, existingBlock, newText string) string {
	return fmt.Sprintf("You decide whether a newly extracted %s is the SAME reusable "+
		"experience as exactly one existing rule, only worded differently.\n"+
		"\n"+
		"SAME means the claim is the same: same condition and same fact or action. "+
		"Wording, language, and minor phrasing may differ.\n"+
		"NOT the same when the topic is merely related, or when names, numbers, "+
		"paths, or one-off details change what the rule asserts.\n"+
		"\n"+
		"Existing rules (0-based index):\n"+
		"%s\n"+
		"\n"+
		"New rule:\n"+
		"%s\n"+
		"\n"+
		"Reply with EXACTLY one line and no other text:\n"+
		"MATCH: <index>\n"+
		"or\n"+
		"MATCH: NONE\n", kind, existingBlock, newText)
}
