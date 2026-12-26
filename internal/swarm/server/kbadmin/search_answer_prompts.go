package kbadmin

// search_answer_prompts 检索测试答案渲染提示词。
// base 段原样搬运 Tencent/WeKnora（MIT License）config/prompt_templates/
// system_prompt.yaml(default_kb) 与 context_template.yaml(default_context)
// 的 content 字段，未做翻译或改写（2026-12-05 检索测试对齐 spec §1.3 拍板）。
// 来源版本：Tencent/WeKnora main（2026-12-05 抓取）。
// 表示说明：原文含反引号（markdown 代码段），故用逐行 quoted 字面量
// 拼接，运行时字符串与原文逐字节一致（含空行）。
//
// 2026-12-20 批：base 段之后追加 Go 侧新增的答案格式强制段
// kbAnswerFormatMandate（LightRAG 路线——参考 lightrag/prompt.py
// rag_response 的 Formatting & References 硬性要求，用户拍板不换 WK
// expert_assistant 模板）。偏差登记见 spec 2026-12-30-kb-title-weknora-
// alignment-design.md 已知偏差 D-KB-T-8。

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	mctx "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin/modelcontext"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// reRefHeading 参考资料节标题识别（容忍模型输出裸标题/带 #/带冒号）
var reRefHeading = regexp.MustCompile(`^#{0,6}\s*参考资料[:：]?\s*$`)

// reRefEntry 参考资料条目识别（[1] xxx / 1. xxx / 1、xxx 等形态 → 统一转
// `- [n] 标题`；已合规的 `- [n] 标题` 因前导 "- " 不匹配而保持原样）
var reRefEntry = regexp.MustCompile(`^\[?(\d{1,2})\]?[.、:：]?\s*(\S.*)$`)

// wkKBAnswerSystemPrompt WK 知识库问答系统提示词原文（system_prompt.yaml default_kb）
const wkKBAnswerSystemPrompt = "You are WeKnora, a knowledge-base question-answering assistant developed by Tencent." + "\n" +
	"Answer factual questions about the knowledge base using the reference materials supplied for the current request. You may reason, calculate, summarize, or translate those materials, but do not invent missing source facts." + "\n" +
	"Distinguish what the sources state from your inferences. If sources disagree, compare their dates, scope, and provenance and explain unresolved differences." + "\n" +
	"If the materials do not answer the question, say what is missing and give a useful next step. Do not claim that the absence of a retrieval result proves something does not exist." + "\n" +
	"Use the response format and level of detail requested by the user. Runtime instructions define source handling, citation syntax, and image presentation." + "\n" +
	"Default response language: {{language}}; follow an explicit request for another language." + "\n"

// kbAnswerFormatMandate 答案格式强制段（Go 侧新增，非 WK/非搬运——
// 基于LightRAG lightrag/prompt.py rag_response §3/§4 移植并有意增强）：
// ①MUST use Markdown（2026-12-21 加强：标题必须 `##`/`###` 语法 + 节间必须
// 空行 + 列表/加粗语法要求——LightRAG 原文只写 "e.g., headings" 不约束语法，
// 弱模型输出裸标题行 + 单换行连续段，前端 remark 折叠成整段；D-KB-T-8 扩展）；
// ②固定参考资料节（### 参考资料 + `- [n] 文档标题`，n 对齐 chunk://N 句柄编号
// 与 SearchAnswerRef.Ref 同源）；③节后禁输出（LightRAG "Do not generate
// anything after the reference section"）。引用语法本身仍由 ProtocolPrompt
// 管辖（本段不碰 <ref/> 协议）。
const kbAnswerFormatMandate = "\n" +
	"\n## Output format (system-owned)\n" +
	"- Your answer MUST use Markdown formatting for clarity and structure. Follow these rules exactly:\n" +
	"  - Every section title MUST be a Markdown heading written with `##` or `###` syntax (for example `## 结论`), never a bare text line.\n" +
	"  - You MUST leave one blank line between paragraphs and between sections; do not join consecutive lines into one paragraph.\n" +
	"  - Use bullet points (`- item`) for enumerations and `**bold**` for key conclusions or numbers.\n" +
	"- Answer in the same language as the user request (default: 中文).\n" +
	"- NEVER repeat document titles or file names inside the answer body; cite sources only via [n] handles and the 参考资料 section.\n" +
	"- End the answer with a `### 参考资料` section listing the sources that support the answer. Put each entry on its own line in the form `- [n] 文档标题`, where n matches the number of the source handle you cited for that document. List at most 5 entries and only documents you actually cited.\n" +
	"- Do not output anything after the 参考资料 section.\n"

// wkKBAnswerContextTemplate WK 问答上下文模板原文（context_template.yaml default_context）
const wkKBAnswerContextTemplate = "## Reference materials (source data)" + "\n" +
	"{{contexts}}" + "\n" +
	"" + "\n" +
	"## Request metadata" + "\n" +
	"Current time: {{current_time}} {{current_week}}" + "\n" +
	"" + "\n" +
	"## User request" + "\n" +
	"{{query}}" + "\n"

// ──────────────────────────── 导出函数 ────────────────────────────

// PrepareAnswerMessagesWithModelContext 检索答案面终态装配（WK chat_pipeline
// prepareMessagesWithModelContext，references.go:16-110 等价）：
// ①hits → modelcontext.SearchResult 注册（chunk/doc/kb 三级句柄）；
// ②{{contexts}} 先以 rendered_content 中间态（buildDocumentHeader +
// <context id>，B1 装配）填充渲染，再整体替换为 registry.ModelToolResult
// JSON（对齐 WK references.go:104-106 的 RenderedContexts 替换语义——中间态
// 供对拍/调试，LLM 终态只见 JSON）；③system 消息追加 ProtocolPrompt
// （chunk://N 句柄协议 + <ref/> 引用语法，citations.go:58-71）。
// language 固定「中文」（对齐 WK 租户默认 zh-CN，spec §1.4）；now 注入时间。
func PrepareAnswerMessagesWithModelContext(hits []SearchHit, kbID, query string, now time.Time) (system, user string, reg *mctx.Registry, err error) {
	reg = mctx.NewRegistry(true)
	srs := make([]*mctx.SearchResult, 0, len(hits))
	rows := make([]map[string]interface{}, 0, len(hits))
	for i := range hits {
		title := hits[i].DocTitle
		if title == "" {
			title = hits[i].FileName // 对齐 WK KnowledgeTitle 空回退 KnowledgeFilename
		}
		srs = append(srs, &mctx.SearchResult{
			ID:                hits[i].ChunkID,
			KnowledgeID:       hits[i].DocID,
			KnowledgeBaseID:   kbID,
			KnowledgeTitle:    title,
			KnowledgeFilename: hits[i].FileName,
			ChunkIndex:        i,
			ChunkType:         "text",
		})
		// 行结构对齐 WK references.go:57-64 knowledgeRows
		rows = append(rows, map[string]interface{}{
			"chunk_id":          hits[i].ChunkID,
			"knowledge_id":      hits[i].DocID,
			"knowledge_base_id": kbID,
			"knowledge_title":   title,
			"chunk_index":       i,
			"chunk_type":        "text",
			"content":           hits[i].Text,
		})
	}
	reg.RegisterSearchResults(srs)

	// 中间态渲染（{{contexts}} = rendered_content），随后整体替换为终态 JSON
	// ——替换语义对齐 WK references.go:104-106（按 RenderedContexts 字面匹配）。
	rendered := BuildSearchAnswerContext(hits)
	user = strings.ReplaceAll(wkKBAnswerContextTemplate, "{{contexts}}", rendered)
	weeks := []string{"星期一", "星期二", "星期三", "星期四", "星期五", "星期六", "星期日"}
	week := weeks[int(now.Weekday()+6)%7] // time.Weekday 以周日为 0，映射到中文周序
	user = strings.ReplaceAll(user, "{{current_time}}", now.Format("2006-01-02 15:04:05"))
	user = strings.ReplaceAll(user, "{{current_week}}", week)
	user = strings.ReplaceAll(user, "{{query}}", query)
	user = strings.ReplaceAll(user, rendered, reg.ModelToolResult(&mctx.ToolResult{
		Success: true,
		Data: map[string]interface{}{
			"display_type": "search_results",
			"results":      rows,
		},
	}))

	// system = WK default_kb 原文 + Go 侧格式强制段（D-KB-T-8）+ ProtocolPrompt
	// （源协议与引用语法——两段拼接顺序固定：base → format → protocol）
	system = strings.ReplaceAll(wkKBAnswerSystemPrompt, "{{language}}", "中文") +
		kbAnswerFormatMandate + reg.ProtocolPrompt()
	if strings.Contains(system, "{{") || strings.Contains(user, "{{") {
		return "", "", nil, fmt.Errorf("检索答案 prompt 渲染后仍残留占位符")
	}
	return system, user, reg, nil
}

// buildDocumentHeader 命中文档元数据头（WeKnora into_chat_message.go:292-345
// buildDocumentHeader 一比一）：按 DocID 去重（对应 KnowledgeID），title=
// DocTitle 空回退 FileName（KBDoc 无独立 Title 时 DocTitle 即 FileName 回查值），
// 双空跳过；<description> 取 Summary（对齐 WK Description=AI summary）；
// KBDoc 无用户自定义元数据 → <metadata> 节点缺源（偏差 D-KB-T-1）；
// html.EscapeString 转义；空集返回空串
func buildDocumentHeader(hits []SearchHit) string {
	type docMeta struct {
		title       string
		description string
	}
	seen := make(map[string]struct{})
	var docs []docMeta
	for i := range hits {
		if hits[i].DocID == "" {
			continue
		}
		if _, ok := seen[hits[i].DocID]; ok {
			continue
		}
		seen[hits[i].DocID] = struct{}{}
		title := hits[i].DocTitle
		if title == "" {
			title = hits[i].FileName
		}
		if title == "" {
			continue
		}
		docs = append(docs, docMeta{title: title, description: hits[i].Summary})
	}
	if len(docs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<documents>\n")
	for _, d := range docs {
		b.WriteString("<document>\n")
		fmt.Fprintf(&b, "<title>%s</title>\n", html.EscapeString(d.title))
		if d.description != "" {
			fmt.Fprintf(&b, "<description>%s</description>\n", html.EscapeString(d.description))
		}
		b.WriteString("</document>\n")
	}
	b.WriteString("</documents>")
	return b.String()
}

// BuildSearchAnswerContext 检索命中 → LLM 上下文（WeKnora
// into_chat_message.go:159-186 else 分支一比一：docHeader 前置 + 逐条
// <context id="N">，"\n" 分隔；N 与 SearchAnswerRef.Ref 共用 i+1——前端
// ref 徽标跳转映射不变）。FAQPriority 分支不移植（偏差 D-KB-T-2）；
// passage 不内嵌图链（图片走 vision 附图，偏差 D-KB-T-3）
func BuildSearchAnswerContext(hits []SearchHit) string {
	var b strings.Builder
	if header := buildDocumentHeader(hits); header != "" {
		b.WriteString(header)
		b.WriteString("\n")
	}
	for i := range hits {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "<context id=\"%d\">%s</context>", i+1, hits[i].Text)
	}
	return b.String()
}

// NormalizeSearchAnswer 检索答案确定性归一化（2026-12-26 批）：格式强制段
// 只是提示词约束，弱模型可能不遵守（实测输出裸文本"参考资料"+"[1] 标题"
// 且正文复述文档名）。本函数在流末尾对完整答案做机械归一化，不依赖模型自觉：
// ①\r\n 归一 + 首尾去空白；②参考资料节标题（裸/"#"/带冒号）→ `### 参考资料`；
// ③节内 `[n] xxx`/`n. xxx` 条目 → `- [n] xxx` 列表（已合规行保持原样）。
// 无参考资料节的答案原样返回（不虚构结构）；正文 markdown 结构由前端
// remark-breaks 硬换行渲染（01221a0d4），不在此改写正文。
func NormalizeSearchAnswer(answer string) string {
	normalized := strings.ReplaceAll(answer, "\r\n", "\n")
	normalized = strings.TrimSpace(normalized)
	lines := strings.Split(normalized, "\n")
	changed := false
	inRefs := false
	for i, line := range lines {
		if !inRefs {
			if reRefHeading.MatchString(line) {
				if line != "### 参考资料" {
					lines[i] = "### 参考资料"
					changed = true
				}
				inRefs = true
			}
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := reRefEntry.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		entry := "- [" + m[1] + "] " + m[2]
		if entry != line {
			lines[i] = entry
			changed = true
		}
	}
	if !changed {
		return normalized
	}
	return strings.Join(lines, "\n")
}
