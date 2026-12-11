// LightRAG 关键词抽取提示词（lightrag/prompt.py PROMPTS["keywords_extraction"]
// 与 PROMPTS["keywords_extraction_examples"] 逐字复制——项目纪律：提示词
// 内容从源码直接复制，禁止自行翻译或改写。原文含 markdown 反引号，raw
// string 以 ~BQ~ 占位，包级 var 构造时还原；{language}/{examples}/{query}
// 三个槽保持 .format 占位符，运行时参数化；{{ }} 双花括号随原文保留——
// 渲染时经 renderKeywordsExtractionPrompt 压平为字面花括号）。
//
// 文件目录：
//
//	（见 retriever/doc.go）
package retriever

import "strings"

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultSummaryLanguage LightRAG DEFAULT_SUMMARY_LANGUAGE（constants.py L26）
	defaultSummaryLanguage = "English"
)

// rawKeywordsExtractionPrompt PROMPTS["keywords_extraction"] 逐字复制
// （~BQ~ = 原文反引号占位）。
const rawKeywordsExtractionPrompt = `---Role---
You are an expert keyword extractor, specializing in analyzing user queries for a Retrieval-Augmented Generation (RAG) system. Your purpose is to identify both high-level and low-level keywords in the user's query that will be used for effective document retrieval.

---Goal---
Given a user query, your task is to extract two distinct types of keywords:
1. **high_level_keywords**: for overarching concepts or themes, capturing user's core intent, the subject area, or the type of question being asked.
2. **low_level_keywords**: for specific entities or details, identifying the specific entities, proper nouns, technical jargon, product names, or concrete items.

---Instructions & Constraints---
1. **Output Format**: Your output MUST be a valid JSON object and nothing else. Do not include any explanatory text, markdown code fences (like ~FENCE~json), comments, or any other text before or after the JSON.
2. **Exact JSON Shape**: The JSON object must contain exactly these two keys:
   - ~BQ~"high_level_keywords"~BQ~: an array of strings
   - ~BQ~"low_level_keywords"~BQ~: an array of strings
3. **JSON Boundary**: The first character of your response must be ~BQ~{~BQ~ and the last character must be ~BQ~}~BQ~.
4. **Source of Truth**: All keywords must be explicitly derived only from the ~BQ~User Query~BQ~ in the ~BQ~---Real Data---~BQ~ section. Do not infer unsupported facts. Do not invent entities, products, organizations, dates, or technical terms that are not grounded in the query.
5. **Concise & Meaningful**: Keywords should be concise words or meaningful phrases. Prioritize multi-word phrases when they represent a single concept instead of splitting meaningful phrases into isolated words.
6. **Handle Edge Cases**: For queries that are too simple, vague, or nonsensical (e.g., "hello", "ok", "asdfghjkl"), return:
   ~BQ~{{"high_level_keywords": [], "low_level_keywords": []}}~BQ~
7. **No Duplicates**: Do not repeat the same keyword within a list. Keep the lists short and high-signal.
8. **Language**: All extracted keywords MUST be in {language}. Proper nouns (e.g., personal names, place names, organization names) should be kept in their original language.
9. **Output Format Template Safety**: The ~BQ~---Output Format Template---~BQ~ section contains an output JSON template only. It is never source text. Do not extract, infer, or copy keywords from the template. Angle-bracket tokens such as ~BQ~<high_level_keyword>~BQ~ are placeholders; replace them only with keywords derived from the current ~BQ~User Query~BQ~ and never output the placeholders literally.

---Output Format Template---
The following content is an output JSON format template only. It is not source text and must never be used as keyword extraction content.

{examples}

---Real Data---
User Query: {query}

---Output---
Output:`

// keywordsExtractionExamples PROMPTS["keywords_extraction_examples"] 逐字复制。
const keywordsExtractionExamples = `{
  "high_level_keywords": ["<high_level_keyword>"],
  "low_level_keywords": ["<low_level_keyword>"]
}
`

// ──────────────────────────── 全局变量 ────────────────────────────

// keywordPromptReplacer 反引号 + str.format 双花括号压平的一步还原器。
// 原文 {{ }} 是 Python .format 转义，本仓不用 str.format 渲染——槽位
// {language}/{examples}/{query} 保留单花括号由 renderKeywordsExtractionPrompt
// 替换，字面 JSON 样例的花括号在压平时还原为单层。
var keywordPromptReplacer = strings.NewReplacer(
	"~FENCE~", "```",
	"~BQ~", "`",
	"{{", "{",
	"}}", "}",
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// renderKeywordsExtractionPrompt 槽位渲染（对齐 PROMPTS[...].format(query,
// examples, language)）。
func renderKeywordsExtractionPrompt(query, language string) string {
	p := keywordPromptReplacer.Replace(rawKeywordsExtractionPrompt)
	p = strings.ReplaceAll(p, "{examples}", keywordsExtractionExamples)
	p = strings.ReplaceAll(p, "{language}", language)
	return strings.ReplaceAll(p, "{query}", query)
}
