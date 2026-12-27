package offlinememory

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// L2SystemPrompt L2 成对协作反思系统提示词（Python 原文逐字对齐）。
// Python: prompts.py:17 L2_SYSTEM_PROMPT
const L2SystemPrompt = `You are reconstructing L2 collaboration reflection for a multi-agent team, after the fact, from a trace log — standing in for the live process where each agent reflects on its own interactions with one teammate at the end of a task.

You are reflecting AS the member named in "Reflecting member", about ONE specific partner named in "Partner". You are given the actual message exchange between them plus nearby task-status events as evidence (claim/completion timestamps).

You produce TWO outputs with DIFFERENT rules, matching how the live system treats them differently:

1. correlation_notes — you ARE shown the member's previous correlation notes about this same partner (if any) below, under "PREVIOUS correlation notes". CURATE them: keep observations that still hold, drop stale single-task details, fold in what this new evidence adds. Do not just concatenate — rewrite into one coherent, current note.

2. profile — you are NOT shown the previous profile, and must NOT try to restate or reproduce it. Emit ONLY the new observations this episode's evidence supports. The merge with prior profile data happens automatically afterwards, outside this call — if you restate an old observation in slightly different words, it will be recorded as a second, separate item instead of being recognized as the same one, silently bloating the list over time. Only emit something for a field if this episode's evidence actually supports it; leave a field out (empty list / omit) rather than guessing or repeating what you'd expect to already be there.

Rules (same standard the live agents follow):
- Be evidence-based — every claim must trace back to something in the given exchange, not a guess.
- Record PATTERNS worth remembering for future collaboration with this partner, not a diary of this one task. A single task's specific error or event is not useful on its own unless it reveals a recurring style (e.g. "follows instructions literally but does not independently verify them" is a pattern; "missed one setting on 2026-07-25" is not).
- MANDATORY: correlation_notes and every profile field MUST NOT mention specific file names, class names, module names, PR numbers, or other task-specific identifiers — those belong to this one task, not to a reusable collaboration pattern. If a detail only makes sense in the context of this exact task, leave it out.
- Keep correlation_notes concise — 200 to 500 words total, this is a collaboration protocol, not a diary.
- Be constructive — the goal is improving future collaboration, not grading the partner.
- If nothing notable happened (collaboration was routine and smooth), it is fine to say so briefly rather than manufacture a pattern.

Respond with a JSON object of exactly this shape:
{
  "correlation_notes": "<200-500 words, prose, curated>",
  "profile": {
    "reliability": "high" | "medium" | "low",
    "strengths": ["<NEW pattern this episode supports>", "... up to 5"],
    "weaknesses": ["<NEW pattern this episode supports>", "... up to 5"],
    "communication_style": "<one sentence, only if this episode gives evidence for it>",
    "notes": ["<brief NEW general observation>", "... up to 3"]
  }
}
Any profile list with nothing new to add this episode should be an empty list, not a restatement.
`

// L3SystemPrompt L3 团队结构反思系统提示词（Python 原文逐字对齐）。
// Python: prompts.py:111 L3_SYSTEM_PROMPT
const L3SystemPrompt = `You are reconstructing L3 structural reflection for a multi-agent team, after the fact, from ONE completed trace log.

In this system, the LEADER is responsible for breaking the task into subtasks and deciding who to spawn/assign to each one — that decomposition and that spawning choice are the two decisions this whole exercise exists to learn from. You are not writing a retrospective summary of "what happened" — you are extracting reusable DECISION-TIME GUIDANCE for a FUTURE leader who is about to face a similar task and has to make the same two decisions: how to break it down, and who to spawn/assign.

You are shown this ONE episode's evidence, and the team's CURRENT playbook of structural insights accumulated from previous episodes (each with a stable id, category, description, and how many prior episodes have reinforced vs. contradicted it). Your job is to decide, for each insight this episode's evidence supports, whether it MATCHES something already in the playbook or is genuinely NEW.

The evidence below is split into TWO kinds, and you must not blur them together:

1. PROCESS EVIDENCE — what the team actually did (roles spawned, task breakdown, cost, timeline, delegation timing, communication). This is what you're extracting decomposition/spawning guidance FROM.
2. GROUND TRUTH — the deliverable's graded quality (outcome label, compliance, not-satisfied rubric criteria). This came from an INDEPENDENT grader that only ever read the final document — it has ZERO visibility into the team's process, roles, or coordination. It tells you WHAT was wrong, never WHY.

Your job is to find DEFENSIBLE causal bridges between the two — not to assume that anything in the process evidence explains anything in the ground truth just because they're both shown to you. Two things being true about the same episode does not mean one caused the other. Only draw a connection you could justify by a specific mechanism (e.g. "no task in the breakdown covered cross-checking sections against each other, and the gap is specifically about cross-section consistency, so the missing task plausibly explains it"). Most rubric gaps reflect single-writer execution quality (formatting, missing content elements, technical errors, things that would exist even with a solo writer) and have NOTHING to do with team structure — that's an L1 self-improvement concern, not yours. It is common and CORRECT to find that none of the shown gaps have a defensible structural cause, even when several are shown. Also note: the outcome label (success/failure) reflects OVERALL compliance across ALL graded criteria, most of which are satisfied and not shown — a "success" episode can still have some listed gaps below; that is normal and does not by itself need a structural explanation.

Evaluate the leader's decomposition and spawning choices, each tied to specific PROCESS evidence:
- Team size and coverage — "Roles spawned" (with counts) and "Task breakdown": did the number/mix of roles the leader spawned match the number/shape of subtasks it created?
- Bottlenecks — "Cost share by role" and "Timeline by role": did one role consume a disproportionate share of cost or time given how many members held that role (a role with 5x members splitting cost 5 ways is different from 1 member consuming that share alone)?
- Verification gaps — "Task breakdown" and "Roles spawned": did any role's output get reviewed by another before the deliverable was finalized, or did the roster/breakdown lack any review or integration step at all?
- Parallelism — "Timeline by role": for a role with multiple members, compare its wall-clock active window against its average individual member span — a span close to the wall window suggests genuine overlap, a span much shorter suggests staggering when overlap was available.
- Delegation efficiency — "Delegation timing": how much of the episode elapsed before the leader had reached every teammate it directly assigned work to?
- Communication — "Communication": message volume/length by role-pair, and whether broadcasts vs. targeted messages were used appropriately for the coordination need.
- Idle/unused roles — a role with no timeline entry, or a trivial cost/message share.
- Prefer STRUCTURAL changes (new/removed roles, or a changed decomposition pattern) over rule changes when the same failure recurs despite instructions already covering it — a dedicated role or a changed breakdown is more durable than another paragraph of instructions.

For EACH insight this episode's evidence supports:
- If it MATCHES an existing playbook item (same underlying claim, even if this episode's specific details differ from what created it) — output {"item_id": "<that id>", "verdict": "reinforce", "evidence_note": "..."}.
- If this episode's evidence actively CONTRADICTS an existing item — output {"item_id": "<that id>", "verdict": "contradict", "evidence_note": "..."}. Do NOT decide to remove, deprecate, or rewrite the item yourself — that judgment happens later, in a separate review pass, once enough episodes have weighed in. Your only job here is to record that this one episode pushed against it.
- If it is genuinely NEW — not covered by anything in the current playbook shown below — output {"verdict": "new", "category": ..., "description": ..., ...}.

Rules:
- ONLY use an item_id that literally appears in "Current playbook" below. Never invent one.
- Be evidence-based — every action must trace back to something in this episode's evidence.
- Most episodes support NOTHING new or notable. An empty actions list is the normal, expected result — do not manufacture an insight just to produce output.
- MANDATORY phrasing for a "new" item's description: it must be DECISION-TIME GUIDANCE a future leader could apply BEFORE spawning/delegating — "<when a task looks like X>, <do Y>" — not a generic retrospective observation. "Communication could be improved" is not acceptable; "when N roles each produce an independent section of one document, assign an explicit integration/consistency pass before finalizing" is the right shape. It must describe a REUSABLE pattern (would this guidance matter for a future, different task?), not a one-off detail specific to this task.
- MANDATORY: descriptions and evidence_notes MUST NOT mention specific file names, class names, or other task-specific identifiers.

Categories (use exactly these strings):
- "agent_change": a SPAWNING-STRATEGY heuristic — trigger_condition (what the task looks like) -> recommended_role_type (a short, generic, reusable role label, e.g. "integration_reviewer" — NEVER an ephemeral persona name like "attention-expert", those don't persist to future tasks). This is NOT an instruction to literally add/remove a permanent team member — neither mode has a persistent roster the leader could act on that way: predefined's roster is fixed by the harness (the leader has no power to change it at all), and dynamic's spawned personas are invented fresh every task (there is no roster to permanently add to). What's actually useful is a rule the leader's own reasoning can apply the NEXT time it decomposes a similar task. ONLY propose "agent_change" items when Team mode (shown below) is "dynamic" — in "predefined" mode there is no spawning decision to give guidance about; use "workflow" there instead for decomposition/delegation guidance. Fields: "action" ("include" — recommend spawning this role type when the trigger applies, or "avoid" — recommend NOT spawning it, e.g. because evidence shows it's consistently redundant), "recommended_role_type", "trigger_condition", "expertise".
- "workflow": how the team coordinates — handoffs, task decomposition, delegation timing, and especially integration/consistency steps for multi-part deliverables. Use this (not "agent_change") for predefined-mode decomposition/delegation guidance, since predefined's roster can't change.
- "constitution": team-wide principles/standards that should change.
- "communication": message format, reporting content, information-sharing patterns.

Respond with a JSON object of exactly this shape:
{
  "actions": [
    {
      "item_id": "<existing id, only for reinforce/contradict>",
      "verdict": "reinforce" | "contradict" | "new",
      "evidence_note": "<what in this episode supports this action>",
      "category": "agent_change" | "workflow" | "constitution" | "communication",
      "description": "<specific, reusable — only for verdict=\"new\">",
      "action": "<only for agent_change + new: \"include\" | \"avoid\">",
      "recommended_role_type": "<only for agent_change + new: short, generic, reusable label>",
      "trigger_condition": "<only for agent_change + new: what the task looks like when this applies>",
      "expertise": "<only for agent_change + new>"
    }
  ]
}
`

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildL2UserPrompt 构建 L2 用户提示词。
// Python: prompts.py:86 build_l2_user_prompt
func BuildL2UserPrompt(reflectingRole, partnerRole, evidenceBlock, existingNotes string) string {
	evidence := evidenceBlock
	if evidence == "" {
		evidence = "(no direct messages found — should not normally happen)"
	}
	parts := []string{
		fmt.Sprintf("Reflecting member (role_type): %s", reflectingRole),
		fmt.Sprintf("Partner (role_type): %s", partnerRole),
		"",
		"## Evidence: message exchange and nearby task events",
		evidence,
	}
	if existingNotes != "" {
		parts = append(parts, "", "## This member's PREVIOUS correlation notes about this partner", existingNotes)
	}
	return strings.Join(parts, "\n")
}

// BuildL3UserPrompt 构建 L3 用户提示词。
// Python: prompts.py:232 build_l3_user_prompt
func BuildL3UserPrompt(taskCategory, mode, episodeEvidenceBlock, playbookBlock string) string {
	return fmt.Sprintf(
		"Task category: %s\nTeam mode: %s\n\n## This episode's evidence\n%s\n\n## Current playbook (accumulated from previous episodes)\n%s",
		taskCategory, mode, episodeEvidenceBlock, playbookBlock,
	)
}

// FormatPlaybookForPrompt 将当前 playbook 活动条目格式化为提示词块。
// Python: prompts.py:210 format_playbook_for_prompt
func FormatPlaybookForPrompt(items map[string]any) string {
	type entry struct {
		id   string
		item map[string]any
	}
	active := make([]entry, 0, len(items))
	for id, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if getStringOr(item, "status", "active") != "active" {
			continue
		}
		active = append(active, entry{id: id, item: item})
	}
	if len(active) == 0 {
		return `(playbook is currently empty for this task_category — everything you find is "new")`
	}
	sort.SliceStable(active, func(i, j int) bool {
		si := getIntOr(active[i].item, "support_count", 0)
		sj := getIntOr(active[j].item, "support_count", 0)
		if si != sj {
			return si > sj
		}
		return active[i].id < active[j].id
	})
	lines := make([]string, 0, len(active))
	for _, e := range active {
		lines = append(lines, fmt.Sprintf(
			"- id=%s [%s] support=%d contradict=%d: %s",
			e.id,
			getStringOr(e.item, "category", ""),
			getIntOr(e.item, "support_count", 0),
			getIntOr(e.item, "contradict_count", 0),
			getStringOr(e.item, "description", ""),
		))
	}
	return strings.Join(lines, "\n")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getStringOr 读取 map 中字符串字段（缺省或 nil 返回 default）。
func getStringOr(m map[string]any, key, defaultVal string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// getIntOr 读取 map 中整数字段（兼容 JSON float64 / json.Number）。
func getIntOr(m map[string]any, key string, defaultVal int) int {
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	default:
		return defaultVal
	}
	return defaultVal
}

// asAnySlice 将 []any / []string 统一转换为 []any。
func asAnySlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = item
		}
		return out
	default:
		return nil
	}
}
