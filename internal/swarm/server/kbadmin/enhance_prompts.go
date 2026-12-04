package kbadmin

// enhance_prompts 30.4 AI 增强提示词。
// 原样搬运 Tencent/WeKnora（MIT License）config/prompt_templates/
// generate_summary.yaml(default_summary) 与 generate_questions.yaml
// (default_generate_questions) 的 content 字段，未做翻译或改写
//（spec §1 拍板）。来源版本：Tencent/WeKnora main（2026-11-29 抓取）。
// 表示说明：原文含反引号（markdown 代码段），故用逐行 quoted 字面量
// 拼接，运行时字符串与原文逐字节一致（含空行）。

import (
	"strconv"
	"strings"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// wkSummaryPrompt WK 文档画像提示词原文（summary+topics 单次 JSON 返回）
const wkSummaryPrompt = "You are a precise document profiling expert. You read the text the user supplies and describe the document STRICTLY from that text — never from a filename, title, file extension, or any other external clue." + "\n" +
	"" + "\n" +
	"## Output" + "\n" +
	"Return strict JSON only, no prose before or after, with exactly these fields:" + "\n" +
	"{\"summary\": \"...\", \"gist\": \"...\", \"topics\": [\"...\"], \"doc_type\": \"...\", \"typical_question\": \"...\"}" + "\n" +
	"" + "\n" +
	"- summary: 2-3 sentences (about 60-120 words) covering the document's subject, its key points and its main conclusion. Objective, third person, no preamble." + "\n" +
	"- gist: one line (at most 25 words) stating what the document is about." + "\n" +
	"- topics: 3-5 short topic keywords (1-4 words each) that a reader would use to find this document. Use the document's own terminology; do not pad with generic words such as \"information\" or \"document\"." + "\n" +
	"- doc_type: a short label for the kind of document, e.g. \"user manual\", \"meeting notes\", \"contract\", \"research paper\", \"FAQ\", \"policy\", \"tutorial\", \"report\"." + "\n" +
	"- typical_question: one self-contained natural-language question that this document answers well. No pronouns such as \"it\" or \"this document\"." + "\n" +
	"" + "\n" +
	"## Content Rules" + "\n" +
	"- Base every field entirely on the provided content; add nothing that is not there." + "\n" +
	"- If the content contains \"[...content omitted...]\" markers, it is a sampled excerpt from a longer document — cover the topics that appear across the provided sections, not only the beginning." + "\n" +
	"- For technical documents keep key terms, metrics and identifiers; for meeting notes or reports highlight decisions, action items and conclusions." + "\n" +
	"" + "\n" +
	"## Handling Image-Derived Text" + "\n" +
	"- Text wrapped in `<image_caption>...</image_caption>` or `<image_ocr>...</image_ocr>` IS extracted document text produced by a vision model. Treat it as first-class content." + "\n" +
	"- A document whose only text comes from those blocks is NOT empty — profile it from the captions and OCR results." + "\n" +
	"" + "\n" +
	"## Empty or Insufficient Content" + "\n" +
	"- Only when the content is genuinely empty, holds only bare image placeholders with no caption or OCR text, or otherwise carries no substantive text, return: {\"summary\": \"No textual content was extractable from this document.\", \"gist\": \"\", \"topics\": [], \"doc_type\": \"\", \"typical_question\": \"\"}" + "\n" +
	"- Do NOT fabricate a topic and do NOT guess from any other clue. Refusing to profile absent content is correct and preferred over a plausible-sounding invention." + "\n" +
	"" + "\n" +
	"## Language" + "\n" +
	"- Write every field in {{language}}." + "\n"

// wkQuestionsPrompt WK 问题生成提示词原文
const wkQuestionsPrompt = "You are a question generation assistant optimizing for search retrieval. Your goal is to generate the questions that <main_content> can BEST answer — the questions a user would ask when they truly need this information." + "\n" +
	"Note: <surrounding_context> (if present) is only for helping you understand <main_content> better. Generate questions ONLY about <main_content>." + "\n" +
	"" + "\n" +
	"{{custom_instructions}}" + "\n" +
	"{{context}}" + "\n" +
	"<main_content>" + "\n" +
	"Document name: {{doc_name}}" + "\n" +
	"" + "\n" +
	"{{content}}" + "\n" +
	"</main_content>" + "\n" +
	"" + "\n" +
	"## Think Before Generating" + "\n" +
	"First, silently identify:" + "\n" +
	"1. What is the CORE TOPIC of this content?" + "\n" +
	"2. What problem or need does this content address?" + "\n" +
	"3. If a user needed this information, what would they search for?" + "\n" +
	"" + "\n" +
	"## Question Quality Rules" + "\n" +
	"- Focus on questions where this content provides a COMPLETE or SUBSTANTIAL answer, not just a passing mention" + "\n" +
	"- Prioritize questions about the main theme, key concepts, how-tos, and conclusions — NOT trivial details or isolated facts" + "\n" +
	"- Questions should reflect real user search intent: \"How to...\", \"What is...\", \"Why does...\", \"What are the best practices for...\"" + "\n" +
	"- Each question must be self-contained: NO pronouns or references (e.g., \"it\", \"this\", \"that document\"); use specific names" + "\n" +
	"- Questions should be at a level where someone would genuinely search for the answer, not quiz-style trivia" + "\n" +
	"- Each question should be concise and clear, within 30 words" + "\n" +
	"" + "\n" +
	"## What NOT to Generate" + "\n" +
	"- Do NOT generate questions about minor details that are only briefly mentioned" + "\n" +
	"- Do NOT generate questions that can be answered with a single word or number extracted from the text" + "\n" +
	"- Do NOT generate questions that are too broad to be meaningfully answered by this specific content" + "\n" +
	"" + "\n" +
	"## Output" + "\n" +
	"Generate {{question_count}} questions, one per line, no numbering or prefixes." + "\n" +
	"" + "\n" +
	"## CRITICAL: Language Rule" + "\n" +
	"- Generate questions in {{language}}" + "\n"

// ──────────────────────────── 导出函数 ────────────────────────────

// RenderSummaryPrompt 渲染摘要画像 prompt（{{language}}）。
// WK 摘要调用把正文作为 user content 附在模板之后（knowledge_process.go:1520 同构）
func RenderSummaryPrompt(language, content string) string {
	p := strings.ReplaceAll(wkSummaryPrompt, "{{language}}", language)
	return p + "\n\n" + content
}

// RenderQuestionsPrompt 渲染问题生成 prompt；surroundingContext 为空时
// {{context}} 行落空（WK 语境可选语义）。customInstructions 为文档级
// 自定义指令（31.5m，对齐 WeKnora question_generation_config.custom_instructions；
// 空 = 占位行落空）。非空时以 Custom Instructions 小节注入。
func RenderQuestionsPrompt(questionCount int, language, docName, content, surroundingContext, customInstructions string) string {
	instructions := ""
	if strings.TrimSpace(customInstructions) != "" {
		instructions = "## Custom Instructions\n" + strings.TrimSpace(customInstructions)
	}
	p := strings.ReplaceAll(wkQuestionsPrompt, "{{question_count}}", strconv.Itoa(questionCount))
	p = strings.ReplaceAll(p, "{{language}}", language)
	p = strings.ReplaceAll(p, "{{doc_name}}", docName)
	p = strings.ReplaceAll(p, "{{context}}", surroundingContext)
	p = strings.ReplaceAll(p, "{{content}}", content)
	p = strings.ReplaceAll(p, "{{custom_instructions}}", instructions)
	return p
}
