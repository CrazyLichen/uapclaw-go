package knowledgebase

// passage.go rerank 模型 passage 构造（31.5o：WeKnora reranking/passage.go
// ModelPassage + CleanPassage 复刻）。
//
// ModelPassage 结构（逐条对齐）：
//	文档标题（metadata file_name——每个 chunk 带所属文档标题；无则跳过）
//	面包屑 ContextHeader（metadata context_header——索引时随 chunk 记录的
//	 markdown 标题层级路径；有才拼）
//	chunk 本体正文（CleanPassage 清洗 markdown 结构噪音，保留语义文本）
// enrichments 偏差登记（spec §19）：WeKnora 在 passage 内拼图片 caption/OCR
// （result.ImageInfo）与该 chunk 全部生成问题串（docMeta.GetQuestionStrings）；
// 我们的 caption/OCR 与生成问题是独立 chunk（31.5l/30.4），各自作为独立命中
// 参与召回与打分——召回面等价，passage 内不重复拼。

import (
	"regexp"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"strings"
)

var (
	passageLatexBlockRe  = regexp.MustCompile(`(?s)\$\$(.*?)\$\$`)
	passageHTMLTagRe     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	passageLinkedImageRe = regexp.MustCompile(`\[!\[([^\]]*)\]\([^)]*\)\]\([^)]*\)`)
	passageMarkdownImgRe = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	passageMarkdownLink  = regexp.MustCompile(`\[([^\]]+)\]\([^()\s]*(?:\([^()\s]*\)[^()\s]*)*\)`)
	passageRawURLRe      = regexp.MustCompile(`https?://[^\s)\]>]+`)
	passageTableSepRe    = regexp.MustCompile("(?m)^[ \\t]*\\|[ \\t:|-]+\\|[ \\t]*$")
	passageTableRowRe    = regexp.MustCompile("(?m)^[ \\t]*\\|(.+?)\\|[ \\t]*$")
	passageHeadingRe     = regexp.MustCompile("(?m)^#{1,6}\\s+")
	passageBlockquoteRe  = regexp.MustCompile("(?m)^>[ \\t]?")
	passageBoldItalic3Re = regexp.MustCompile(`\*{3}(.+?)\*{3}`)
	passageBoldItalic2Re = regexp.MustCompile(`\*{2}(.+?)\*{2}`)
	passageBoldItalic1Re = regexp.MustCompile(`\*(.+?)\*`)
	passageListMarkerRe  = regexp.MustCompile("(?m)^[\\t ]*(?:[-*+]|\\d+\\.)\\s+")
	passageExcessNLRe    = regexp.MustCompile(`\n{3,}`)
)

// modelPassage rerank 打分文本（标题 + 面包屑 + 清洗正文 + enrichments；
// 与 WeKnora ModelPassage 同序：正文在中间，标题最先、面包屑次之）。
// enrichments = 该 chunk 的全部生成问题串（31.5r 对齐 WeKnora
// includeGeneratedQuestions——enrichStage 从台账 QuestionsJSON 取全量，
// 无论命中哪一条问题行；kb_questions metadata）
func modelPassage(r common.RetrievalResult) string {
	p := cleanPassage(r.Text)
	// enrichments（对齐 WeKnora EnrichedPassage——图片 caption/OCR 各一条在前，
	// 生成问题串一条在后，join "\n"）
	var enrichments []string
	body := strings.TrimSpace(r.Text)
	addText := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && t != body {
			enrichments = append(enrichments, t)
		}
	}
	for _, t := range imageTexts(r) {
		addText(t)
	}
	if qs := questionStrings(r); len(qs) > 0 {
		enrichments = append(enrichments, strings.Join(qs, "; "))
	}
	if len(enrichments) > 0 {
		if strings.TrimSpace(p) != "" {
			p += "\n\n"
		}
		p += strings.Join(enrichments, "\n")
	}
	if strings.TrimSpace(p) == "" {
		return p
	}
	if header := metaStr(r, "context_header"); header != "" {
		p = header + "\n\n" + p
	}
	if title := metaStr(r, "file_name"); title != "" {
		p = title + "\n\n" + p
	}
	return p
}

// questionStrings 命中的全部生成问题串（enrichStage 富化的 kb_questions）
func questionStrings(r common.RetrievalResult) []string {
	raw, ok := r.Metadata["kb_questions"].([]string)
	if !ok || len(raw) == 0 {
		return nil
	}
	return raw
}

// imageTexts 命中关联图片的 caption/OCR 文本（enrichStage 富化的 kb_image_texts）
func imageTexts(r common.RetrievalResult) []string {
	raw, ok := r.Metadata["kb_image_texts"].([]string)
	if !ok {
		return nil
	}
	return raw
}

// metaStr metadata 字符串读取（nil 安全）
func metaStr(r common.RetrievalResult, key string) string {
	if r.Metadata == nil {
		return ""
	}
	v, _ := r.Metadata[key].(string)
	return strings.TrimSpace(v)
}

// passageFence 行首围栏识别（对齐 WeKnora passageFence——返回围栏字符与长度；
// 围栏内的代码块逐字保留不清洗）
func passageFence(line string) (marker byte, length int) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) == 0 {
		return 0, 0
	}
	marker = trimmed[0]
	if marker != '`' && marker != '~' {
		return 0, 0
	}
	for length < len(trimmed) && trimmed[length] == marker {
		length++
	}
	return marker, length
}

// cleanPassage markdown/结构噪音清洗（WeKnora CleanPassage 复刻，顺序一致：
// LaTeX 解包 → HTML 标签 → 嵌套图片解包 → 图片引用删 → 链接转显示文本 →
// 裸 URL 删 → 表格分隔行删 → 表格行转逗号文本 → 标题符剥 → 引用符剥 →
// 粗斜体解包 → 列表符剥 → 连续空行折叠）
func cleanPassage(text string) string {
	// 围栏分段（对齐 WeKnora CleanPassage 结构——代码围栏内逐字保留，围栏外
	// 逐段清洗；空围栏（```) 开合切换）
	var out strings.Builder
	prose := strings.Builder{}
	flush := func() {
		if prose.Len() == 0 {
			return
		}
		out.WriteString(cleanPassageProse(prose.String()))
		prose.Reset()
	}
	var fenceChar byte
	fenceLength := 0
	for _, line := range strings.Split(text, "\n") {
		marker, length := passageFence(line)
		switch {
		case fenceChar == 0 && marker != 0 && length >= 3:
			// 开围栏：先清洗围栏前的 prose
			flush()
			fenceChar, fenceLength = marker, length
			out.WriteString(line)
			out.WriteString("\n")
		case fenceChar != 0 && marker == fenceChar && length >= fenceLength &&
			strings.TrimSpace(strings.TrimLeft(line, " ")[length:]) == "":
			// 闭围栏：逐字保留后回到 prose 清洗
			fenceChar = 0
			out.WriteString(line)
			out.WriteString("\n")
		case fenceChar != 0:
			out.WriteString(line) // 围栏内逐字
			out.WriteString("\n")
		default:
			prose.WriteString(line)
			prose.WriteString("\n")
		}
	}
	flush()
	return passageExcessNLRe.ReplaceAllString(out.String(), "\n\n")
}

// cleanPassageProse 单段清洗（围栏外；WeKnora 11 步顺序一致）
func cleanPassageProse(text string) string {
	text = passageLatexBlockRe.ReplaceAllString(text, "$1")
	text = passageHTMLTagRe.ReplaceAllString(text, "")
	text = passageLinkedImageRe.ReplaceAllString(text, "![$1]($1)")
	text = passageMarkdownImgRe.ReplaceAllString(text, "")
	text = passageMarkdownLink.ReplaceAllString(text, "$1")
	text = passageRawURLRe.ReplaceAllString(text, "")
	text = passageTableSepRe.ReplaceAllString(text, "")
	text = passageTableRowRe.ReplaceAllStringFunc(text, func(m string) string {
		inner := passageTableRowRe.FindStringSubmatch(m)[1]
		cells := strings.Split(inner, "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		return strings.Join(cells, ", ")
	})
	text = passageHeadingRe.ReplaceAllString(text, "")
	text = passageBlockquoteRe.ReplaceAllString(text, "")
	text = passageBoldItalic3Re.ReplaceAllString(text, "$1")
	text = passageBoldItalic2Re.ReplaceAllString(text, "$1")
	text = passageBoldItalic1Re.ReplaceAllString(text, "$1")
	text = passageListMarkerRe.ReplaceAllString(text, "")
	return strings.Trim(text, "\n")
}
