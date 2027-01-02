package ttse

import (
	"fmt"
	"strconv"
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

// ──────────────────────────── Dream prompts ────────────────────────────

// DreamMergeSystem Auto-dream 单簇合并系统提示词。
// Python: prompts.py:251 DREAM_MERGE_SYSTEM
const DreamMergeSystem = "You consolidate near-duplicate rules in a single track of an experience bank. " +
	"Reduce redundancy without dropping mutually exclusive conditions. " +
	"Always write a multi-line THINKING chain of thought first, then REASON, then the verdict. " +
	"Output the structured verdict format exactly."

// DreamClusterSystem Auto-dream Phase1 分组系统提示词。
// Python: prompts.py:259 DREAM_CLUSTER_SYSTEM
const DreamClusterSystem = "You partition near-duplicate rules within ONE business-scenario category of an " +
	"agent experience bank. You only ASSIGN indices into clusters. Do NOT merge, " +
	"rewrite, or invent rule text. Always write THINKING first, then REASON, then " +
	"GROUPS (and ATTACH when existing clusters are listed). Output the format exactly."

// DreamCategoryMergeSystem Auto-dream Phase2 类目合并系统提示词。
// Python: prompts.py:267 DREAM_CATEGORY_MERGE_SYSTEM
const DreamCategoryMergeSystem = "You consolidate near-duplicate rule clusters within ONE business-scenario " +
	"category of an agent experience bank. Reduce redundancy without dropping " +
	"mutually exclusive conditions. Clusters were proposed by a prior step; decide " +
	"MERGE, KEEP_DISTINCT, or REWRITE inside each cluster only. Do not merge across " +
	"clusters. Always write THINKING first, then REASON, then DECISIONS. Output the " +
	"format exactly."

// DreamPurgeSystem Auto-dream TIP 质量清理系统提示词。
// Python: prompts.py:497 DREAM_PURGE_SYSTEM
const DreamPurgeSystem = "You quality-check TIP rules in an agent experience bank. " +
	"Judge format validity and over-genericity only. " +
	"Do not require capabilities to appear on any whitelist. " +
	"Output one structured line per tip index exactly."

// DreamMergePrompt 构造单簇合并提示词。
// Python: prompts.py:277 dream_merge_prompt
func DreamMergePrompt(track, rulesBlock, simTable, capabilities string) string {
	trackU := strings.ToUpper(track)
	if trackU == "" {
		trackU = "FACT"
	}
	tipExtra := "\nFACT constraints:\n- CANONICAL must remain a DECLARATIVE environment statement (no \"you should\", no TIP form).\n- Never convert a FACT into a TIP.\n"
	if trackU == "TIP" {
		caps := capabilities
		if caps == "" {
			caps = "(none)"
		}
		tipExtra = "\nTIP constraints:\n- CANONICAL (for MERGE/REWRITE) MUST be exactly: When <condition>: use <capability> to <action>\n- <capability> MUST be ONE name from Available Capabilities below.\n- If conditions are mutually exclusive or meaningfully different, choose KEEP_DISTINCT\n  (or MERGE a subset and KEEP the rest via MERGE_INDICES/KEEP_INDICES).\n- Do NOT invent capabilities not listed.\n\nAvailable Capabilities:\n" + caps + "\n"
	}
	if simTable == "" {
		simTable = "(none)"
	}
	return "You are consolidating a cluster of near-duplicate " + trackU + " rules from an agent experience bank.\n\n" +
		"These rules already share the same business-scenario category. Goal: reduce redundancy while\n" +
		"preserving distinct conditions. Prefer MERGE or REWRITE when rules are paraphrases of the\n" +
		"same idea; KEEP_DISTINCT when conditions conflict or cover different cases. The count field\n" +
		"is only an importance hint — never override \"different conditions\" just because one count\n" +
		"is higher.\n\n" +
		"At most ONE merge per reply: fold one subset into a single CANONICAL; leave the rest\n" +
		"unchanged. Do not emit multiple canonicals.\n\n" +
		"Cluster rules (0-based index, text, count):\n" + rulesBlock + "\n\n" +
		"Pairwise cosine similarities (i, j, sim):\n" + simTable + "\n" + tipExtra +
		"\nReply in EXACTLY this format (field order mandatory):\n" +
		"THINKING:\n<multi-line chain of thought: compare members, similarities, and conditions; justify MERGE vs KEEP_DISTINCT vs REWRITE>\n" +
		"REASON: <one-sentence decision summary>\n" +
		"VERDICT: MERGE | KEEP_DISTINCT | REWRITE\n" +
		"CANONICAL: <single retained or rewritten text; empty allowed for KEEP_DISTINCT>\n" +
		"MERGE_INDICES: <comma-separated 0-based indices folded into CANONICAL when MERGE/REWRITE; empty = all>\n" +
		"KEEP_INDICES: <comma-separated 0-based indices left unchanged; for KEEP_DISTINCT audit-only; for MERGE/REWRITE empty = complement of MERGE_INDICES>\n\n" +
		"THINKING is the comparison/trade-off process (required, non-empty). REASON is the final conclusion sentence (required, non-empty).\n" +
		"For full-cluster MERGE/REWRITE leave MERGE_INDICES and KEEP_INDICES empty.\n" +
		"For subset MERGE (e.g. merge 0,1 keep 2): MERGE_INDICES: 0,1 and KEEP_INDICES: 2.\n"
}

// DreamClusterPrompt 构造 Phase1 类目内分组提示词。
// Python: prompts.py:337 dream_cluster_prompt
func DreamClusterPrompt(track, categoryID, rulesBlock string, minSize int, existingClustersBlock string) string {
	trackU := strings.ToUpper(track)
	if trackU == "" {
		trackU = "FACT"
	}
	trackExtra := "FACT note: cluster only declarative paraphrases; do not mix unrelated environment claims."
	if trackU == "TIP" {
		trackExtra = "TIP note: different capabilities or mutually exclusive When-conditions must NOT share a cluster."
	}
	attachSection := ""
	if strings.TrimSpace(existingClustersBlock) != "" {
		attachSection = "\nExisting clusters in this category (id + description only; members already clustered):\n" +
			strings.TrimSpace(existingClustersBlock) +
			"\n\nYou MAY attach new rule indices to an existing cluster when they clearly belong:\nATTACH:\n- cluster=<id> | ids=3,5\nOmit ATTACH (or write ATTACH:\\nNONE) when no attachment applies.\n"
	}
	return "You are clustering " + trackU + " rules that already share business-scenario category `" + categoryID + "`.\n\n" +
		"Goal: group rules that are paraphrases / near-duplicates of the SAME idea.\n" +
		"Each numbered rule is a separate stored record, even when its text is identical\n" +
		"to another rule. Group identical records by their distinct indices as well.\n" +
		"Do NOT put mutually exclusive conditions, different capabilities, or clearly\n" +
		"different cases in the same cluster.\n\n" +
		"Rules (0-based index, count, text):\n" + rulesBlock + "\n" + attachSection +
		"\nClustering rules:\n" +
		"- A cluster means \"these might be the same knowledge item\" (paraphrase,\n  subsumption, or trivial wording difference).\n" +
		"- Prefer SMALL, high-precision clusters over large mixed bags.\n" +
		"- Singleton rules may be omitted (recommended) or listed as size-1; the\n  server ignores groups with size < " + strconv.Itoa(minSize) + ".\n" +
		"- Every index appears in at most ONE group (or one ATTACH). Do not reuse an index.\n" +
		"- Do not invent indices. Only use indices present above.\n" +
		"- The count field is an importance hint only; do not cluster solely because\n  counts are high.\n" +
		"- Do NOT output CANONICAL, MERGE, REWRITE, or rewritten rule text.\n\n" +
		trackExtra + "\n\nReply in EXACTLY this format (field order mandatory):\n" +
		"THINKING:\n<multi-line: compare conditions/capabilities/scope; justify groups vs kept apart>\n" +
		"REASON: <one-sentence summary of the partition>\nGROUPS:\n- 0,3,5\n- 1,4\n\n" +
		"Each GROUPS line is one cluster: comma-separated 0-based indices.\nIf there are no near-duplicate groups, output:\nGROUPS:\nNONE\n"
}

// dreamTipOrFactMergeConstraints 构造 Phase2 轨约束段。
// Python: prompts.py:406 _tip_or_fact_merge_constraints
func dreamTipOrFactMergeConstraints(track, capabilities string) string {
	trackU := strings.ToUpper(track)
	if trackU == "TIP" {
		caps := capabilities
		if caps == "" {
			caps = "(none)"
		}
		return "\nTIP constraints:\n- CANONICAL (for MERGE/REWRITE) MUST be exactly: When <condition>: use <capability> to <action>\n" +
			"- <capability> MUST be ONE name from Available Capabilities below.\n" +
			"- If conditions are mutually exclusive or meaningfully different, choose KEEP_DISTINCT\n  or MERGE only the paraphrase subset (MERGE_INDICES) and KEEP the rest.\n" +
			"- Do NOT invent capabilities not listed.\n- KEEP_DISTINCT leaves all members in the bank unchanged; KEEP_INDICES is audit-only then.\n" +
			"- For MERGE/REWRITE: MERGE_INDICES lists members folded into CANONICAL (empty = all);\n  KEEP_INDICES lists members left unchanged (empty = complement of MERGE_INDICES).\n" +
			"  At most one merge subset per group (one CANONICAL).\n\nAvailable Capabilities:\n" + caps + "\n"
	}
	return "\nFACT constraints:\n- CANONICAL must remain a DECLARATIVE environment statement (no \"you should\", no TIP form).\n" +
		"- Never convert a FACT into a TIP.\n- KEEP_DISTINCT leaves all members in the bank unchanged; KEEP_INDICES is audit-only then.\n" +
		"- For MERGE/REWRITE: MERGE_INDICES lists members folded into CANONICAL (empty = all);\n  KEEP_INDICES lists members left unchanged (empty = complement of MERGE_INDICES).\n" +
		"  At most one merge subset per group (one CANONICAL).\n"
}

// DreamCategoryMergePrompt 构造 Phase2 类目合并提示词。
// Python: prompts.py:435 dream_category_merge_prompt
func DreamCategoryMergePrompt(track, categoryID, rulesBlock, clustersBlock, capabilities string, invalidTipHint bool) string {
	trackU := strings.ToUpper(track)
	if trackU == "" {
		trackU = "FACT"
	}
	retryHint := ""
	if invalidTipHint {
		retryHint = "\nPrevious CANONICAL was invalid for TIP shape; rewrite as a valid TIP\n(When <condition>: use <capability> to <action>) or KEEP_DISTINCT.\n"
	}
	return "You are consolidating " + trackU + " rules in category `" + categoryID + "`.\n\n" +
		"These rules already share the same business-scenario category. A prior clustering\n" +
		"step proposed the near-duplicate groups below. Your job:\n" +
		"- For EACH proposed group with 2+ members: choose MERGE | KEEP_DISTINCT | REWRITE.\n" +
		"- Different indices represent separate stored records, including identical text.\n" +
		"  Identical text at different indices is redundancy, not a repeated reference.\n" +
		"- Do NOT move indices across groups.\n" +
		"- Do NOT create new groups that mix indices from different proposed groups.\n" +
		"- You MAY KEEP_DISTINCT when a proposed group was over-merged.\n" +
		"- You MAY MERGE a subset: set MERGE_INDICES to the paraphrase members and\n" +
		"  KEEP_INDICES to the rest (at most one subset → one CANONICAL per group).\n" +
		"- Prefer MERGE or REWRITE when members are paraphrases of the same idea.\n" +
		"- The count field is only an importance hint — never override \"different\n" +
		"  conditions\" just because one count is higher.\n" + retryHint +
		"\nAll rules (0-based index, count, text):\n" + rulesBlock + "\n\n" +
		"Proposed clusters (0-based group id → member indices):\n" + clustersBlock + "\n" +
		dreamTipOrFactMergeConstraints(track, capabilities) +
		"\nReply in EXACTLY this format (field order mandatory):\n" +
		"THINKING:\n<multi-line: per group, compare members and justify verdict>\n" +
		"REASON: <one-sentence category-level summary>\nDECISIONS:\n" +
		"- group=0 | ids=0,3,5 | VERDICT: MERGE | CANONICAL: <text> | MERGE_INDICES: 0,3 | KEEP_INDICES: 5\n" +
		"- group=1 | ids=1,4 | VERDICT: KEEP_DISTINCT | CANONICAL: | MERGE_INDICES: | KEEP_INDICES: 1,4\n" +
		"- group=2 | ids=2,7 | VERDICT: REWRITE | CANONICAL: <text> | MERGE_INDICES: | KEEP_INDICES:\n\n" +
		"Field rules:\n- Include exactly one DECISIONS line per proposed group (same group ids as above).\n" +
		"- ids MUST equal the proposed member set for that group (order may differ).\n" +
		"- VERDICT is one of MERGE | KEEP_DISTINCT | REWRITE.\n" +
		"- CANONICAL required for MERGE/REWRITE (single retained or rewritten text);\n  empty allowed for KEEP_DISTINCT.\n" +
		"- MERGE_INDICES: members folded into CANONICAL for MERGE/REWRITE (subset of ids;\n  empty = merge all ids). Empty for KEEP_DISTINCT.\n" +
		"- KEEP_INDICES: members left unchanged. For KEEP_DISTINCT may list all ids\n  (audit). For MERGE/REWRITE must be a subset of ids disjoint from MERGE_INDICES;\n  empty = complement of MERGE_INDICES (or empty when merging all).\n" +
		"- THINKING and REASON are required and non-empty.\n"
}

// DreamPurgePrompt 构造 TIP 质量清理提示词。
// Python: prompts.py:505 dream_purge_prompt
func DreamPurgePrompt(tipsBlock string) string {
	return "You are reviewing TIP rules from an agent experience bank.\n\n" +
		"For each tip, decide KEEP or PURGE using ONLY these criteria:\n" +
		"1. Format: a valid TIP is shaped like\n   When <condition>: use <capability> to <action>\n" +
		"   Fullwidth colon (：) is acceptable. Declarative statements without this shape\n   are tip_fact_shaped. Broken When/use/to structure is tip_malformed.\n" +
		"2. Over-generic: purge when the condition is empty/vacuous (e.g. \"any task\",\n   \"always\", \"in general\") — tip_too_generic_condition — or the action is empty\n" +
		"   / vague with no concrete object (e.g. \"check\", \"handle it\") — tip_too_generic_action.\n" +
		"3. Do NOT purge merely because <capability> is unfamiliar or not on a list.\n\n" +
		"Tips (0-based index):\n" + tipsBlock + "\n\n" +
		"Reply with EXACTLY one line per tip, in index order, no other text:\n" +
		"INDEX: <i> | VERDICT: KEEP|PURGE | REASON: tip_malformed|tip_fact_shaped|tip_too_generic_condition|tip_too_generic_action|ok\n"
}
