// LightRAG 实体/关系描述聚合摘要提示词（lightrag/prompt.py
// PROMPTS["summarize_entity_descriptions"] 逐字复制——提示词纪律：禁止
// 翻译或改写。原文含 markdown 反引号代码栅栏，raw string 以 ~FENCE~ 占位，
// 包级 var 构造时还原；{summary_length}/{language}/{description_type}/
// {description_name}/{description_list} 五个槽保持 .format 占位符）。
//
// 消费方：GraphKB.upsertGraphEntityRelationRows——聚合描述条数达
// defaultForceLLMSummaryOnMerge（operate.py DEFAULT_FORCE_LLM_SUMMARY_ON_MERGE=8）
// 时 LLM 摘要，不足阈值保持拼接（_summarize_descriptions 的短列表退出分支）。
//
// 文件目录：
//
//	（见 knowledgebase/doc.go）
package knowledgebase

import "strings"

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultSummaryMaxTokens LightRAG DEFAULT_SUMMARY_MAX_TOKENS（constants.py L42）
	defaultSummaryMaxTokens = 1200
	// defaultSummaryLanguage LightRAG DEFAULT_SUMMARY_LANGUAGE（constants.py L26）
	defaultSummaryLanguage = "English"
	// defaultForceLLMSummaryOnMerge LightRAG DEFAULT_FORCE_LLM_SUMMARY_ON_MERGE
	// （constants.py L40：聚合描述条数达到该值才走 LLM 摘要）
	defaultForceLLMSummaryOnMerge = 8
)

// rawSummarizeDescriptionsPrompt PROMPTS["summarize_entity_descriptions"]
// 逐字复制（~FENCE~ = 三反引号、~BQ~ = 单反引号占位）。
const rawSummarizeDescriptionsPrompt = `---Role---
You are a Knowledge Graph Specialist, proficient in data curation and synthesis.

---Task---
Your task is to synthesize a list of descriptions of a given entity or relation into a single, comprehensive, and cohesive summary.

---Instructions---
1. Input Format: The description list is provided in JSON format. Each JSON object (representing a single description) appears on a new line within the ~BQ~Description List~BQ~ section.
2. Output Format: The merged description will be returned as plain text, presented in multiple paragraphs, without any additional formatting or extraneous comments before or after the summary.
3. Comprehensiveness: The summary must integrate all key information from *every* provided description. Do not omit any important facts or details.
4. Context: Ensure the summary is written from an objective, third-person perspective; explicitly mention the name of the entity or relation for full clarity and context.
5. Context & Objectivity:
  - Write the summary from an objective, third-person perspective.
  - Explicitly mention the full name of the entity or relation at the beginning of the summary to ensure immediate clarity and context.
6. Conflict Handling:
  - In cases of conflicting or inconsistent descriptions, first determine if these conflicts arise from multiple, distinct entities or relationships that share the same name.
  - If distinct entities/relations are identified, summarize each one *separately* within the overall output.
  - If conflicts within a single entity/relation (e.g., historical discrepancies) exist, attempt to reconcile them or present both viewpoints with noted uncertainty.
7. Length Constraint: The summary's total length must not exceed {summary_length} tokens, while still maintaining depth and completeness.
8. Language: The entire output must be written in {language}. Proper nouns (e.g., personal names, place names, organization names) should be retained in their original language if a proper, widely accepted translation is not available or would cause ambiguity.

---Input---
{description_type} Name: {description_name}

Description List:

~FENCE~
{description_list}
~FENCE~

---Output---
`

// ──────────────────────────── 全局变量 ────────────────────────────

// summarizeDescriptionsPrompt 反引号还原后的完整提示词（包级只读形态）。
var summarizeDescriptionsPrompt = strings.NewReplacer(
	"~FENCE~", "```",
	"~BQ~", "`",
).Replace(rawSummarizeDescriptionsPrompt)
