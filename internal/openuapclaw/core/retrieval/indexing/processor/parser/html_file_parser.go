// Package parser html_file_parser.go：本地 .htm/.html 文件解析器（13.14）。
// 本文件对齐 Python html_file_parser.py 的模块级共享工具
// （_parse_html/_extract_title/_find_main_content/_text_length/_get_text_from_soup）
// 与 HTMLFileParser 本体（Task 4 追加解析器结构体）。
package parser

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/markusmobius/go-trafilatura"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/dlclark/regexp2"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 结构体 ────────────────────────────

// HTMLFileParser 本地 .htm/.html 文件解析器（对齐 Python HTMLFileParser(TxtMdParser)）。
// 嵌入 TxtMdParser 复用编码容错读文件（super()._parse 对应物：
// p.TxtMdParser.ParseContent 显式穿透）。覆写整体 Parse（非 ParseContent）
// 产出带 title/source_type metadata 的单 Document。
// 硬错误范式：读不到文件/找不到主内容/正文过短 → 155110。
// Python: html_file_parser.py HTMLFileParser
type HTMLFileParser struct {
	// TxtMdParser 父级（编码检测读文件）
	*TxtMdParser
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// htmlMainSelectorTextLength 主内容选择器文本门槛（对齐 Python _find_main_content > 100）。
	htmlMainSelectorTextLength = 100
	// htmlFallbackTextLength fallback 块文本门槛（对齐 Python > 200）。
	htmlFallbackTextLength = 200
	// htmlMinArticleLength 正文最小长度（对齐 Python len(text) < 50）。
	htmlMinArticleLength = 50
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// mainContentSelectors 主内容选择器列表（对齐 MAIN_CONTENT_SELECTORS 字面复制）。
	mainContentSelectors = []string{
		"article",
		"main",
		`[role="main"]`,
		".article-body",
		".post-content",
		".content",
		".entry-content",
		".post-body",
		"#content",
		".main-content",
	}
	// htmlSpaceRe 行内空白压缩（对齐 re.sub(r"[ \t]+", " ", text)；标准 regexp 无语义差异）。
	htmlSpaceRe = regexp.MustCompile(`[ \t]+`)
	// htmlBlankLineRe 空行压缩（对齐 re.sub(r"\n\s*\n", "\n\n", text)；
	// regexp2 对齐 Python \s 语义——含 \x1c-\x1f 等标准 Go regexp \s 不认的字符）。
	htmlBlankLineRe = regexp2.MustCompile(`\n\s*\n`, regexp2.None)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewHTMLFileParser 构造 HTMLFileParser。
// 零参数（对齐 Python __init__(**kwargs): super().__init__(**kwargs)）。
// 多级嵌入链构造：TxtMdParser 层的 BaseParser.self 注入最终实例——
// BaseParser 模板方法（LazyParse/Process/Supports）经 self 派发到
// HTMLFileParser 覆写版本。
// Python: html_file_parser.py HTMLFileParser.__init__
func NewHTMLFileParser() (*HTMLFileParser, error) {
	p := &HTMLFileParser{}
	// 重建 TxtMdParser 链（对齐 Python super().__init__ 链）
	tmp, err := NewTxtMdParser()
	if err != nil {
		return nil, err
	}
	p.TxtMdParser = tmp
	// 覆盖 BaseParser.self 为最终实例：多级链 self 指最终实例
	bp, err := NewBaseParser(p)
	if err != nil {
		return nil, err
	}
	p.TxtMdParser.BaseParser = bp
	return p, nil
}

// Parse 解析本地 HTML 文件（覆写整体，对齐 Python HTMLFileParser.parse）。
//  1. super()._parse 读文件（TxtMdParser 编码检测，软失败返回空串）
//     空串 → 155110 "Could not read HTML file or file is empty (source=%s)"
//  2. parseHTMLToDocs：title/findMainContent/getTextFromSoup/门槛校验
//     → 单 Document（对齐 Python parse 调 _parse_html classmethod）
//  3. DocID 未设回落 doc（对齐 doc_id=doc_id or doc）
//
// Python: html_file_parser.py HTMLFileParser.parse
func (p *HTMLFileParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	html, _ := p.TxtMdParser.ParseContent(ctx, doc, o.LLMClient)
	if html == "" {
		return nil, exception.BuildError(
			exception.StatusRetrievalIndexingFetchError,
			exception.WithMsg("Could not read HTML file or file is empty (source="+doc+")"),
		)
	}
	docID := o.DocID
	if docID == "" {
		docID = doc
	}
	return p.parseHTMLToDocs(html, docID, doc)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// init 注册 .htm/.html（对齐 @register_parser([".htm", ".HTM", ".html", ".HTML"])，
// 小写归一 first-wins 静默跳过——registry 既定语义，.HTM/.HTML 与 13.12/13.13 同款）。
func init() {
	RegisterParser([]string{".htm", ".HTM", ".html", ".HTML"}, func() Parser {
		p, _ := NewHTMLFileParser()
		return p
	})
}

// parseHTML 解析 HTML 字符串（对齐 _parse_html）。
// goquery 对应 BeautifulSoup（lxml 优先/HTMLParser 回落的 Go 等价物：
// goquery 统一 x/net/html 解析器）。解析失败返回空文档（web_tools 先例降级）。
// Python: html_file_parser.py _parse_html
func parseHTML(html string) *goquery.Document {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		doc, _ = goquery.NewDocumentFromReader(strings.NewReader(""))
		return doc
	}
	return doc
}

// extractTitle 提取标题（对齐 _extract_title）。
// og:title meta content 优先（TrimSpace；空串/缺属性回落——对齐 Python
// meta.get("content") falsy 判断），title 标签文本兜底（对齐 title_tag.string）。
// Python: html_file_parser.py _extract_title
func extractTitle(soup *goquery.Document) string {
	meta := soup.Find(`meta[property="og:title"]`)
	if meta.Length() > 0 {
		if content, ok := meta.Attr("content"); ok && content != "" {
			return strings.TrimSpace(content)
		}
	}
	title := soup.Find("title")
	if title.Length() > 0 {
		return strings.TrimSpace(title.Text())
	}
	return ""
}

// findMainContent 查找主内容节点（对齐 _find_main_content 两段式）。
// ①选择器列表逐一命中且 textLength > 100 即返；②fallback：body 内
// article/main/div/section 树序第一个 textLength > 200；③body 兜底返回
// （goquery 解析自动补全 body，Python 侧 body None 场景在 Go 不达）。
// Python: html_file_parser.py _find_main_content
func findMainContent(soup *goquery.Document) *goquery.Selection {
	for _, sel := range mainContentSelectors {
		node := soup.Find(sel)
		if node.Length() > 0 && textLength(node) > htmlMainSelectorTextLength {
			return node
		}
	}
	body := soup.Find("body")
	if body.Length() == 0 {
		return nil
	}
	found := body.Find("article,main,div,section").FilterFunction(func(i int, s *goquery.Selection) bool {
		return textLength(s) > htmlFallbackTextLength
	})
	if found.Length() > 0 {
		return found.First()
	}
	return body
}

// textLength 近似主文本长度（对齐 _text_length：排除 script/style，不改树）。
// 遍历选区内全部文本节点（含选区自身直接文本），跳过 script/style
// 子树，累加 TrimSpace 后长度——"without mutating the tree"字面对齐。
// Python: html_file_parser.py _text_length
func textLength(sel *goquery.Selection) int {
	total := 0
	collectTextLength(sel, &total)
	return total
}

// getTextFromSoup 从选区提取文本（对齐 _get_text_from_soup）。
// ①移除选区内 script/style（对齐 decompose——直接 Remove 修改树，
// 与 textLength 的不改树相反，Python 语义即如此）；②文本节点按文档序
// 收集 TrimSpace 后 "\n" 拼接（对齐 get_text(separator="\n", strip=True)）；
// ③[ \t]+→单空格；④\n\s*\n→\n\n；⑤TrimSpace。
// Python: html_file_parser.py _get_text_from_soup
func getTextFromSoup(sel *goquery.Selection) string {
	if sel == nil || sel.Length() == 0 {
		return ""
	}
	sel.Find("script,style").Remove()
	var parts []string
	appendTextNodes(sel, &parts)
	joined := strings.Join(parts, "\n")
	joined = htmlSpaceRe.ReplaceAllString(joined, " ")
	replaced, err := htmlBlankLineRe.Replace(joined, "\n\n", -1, -1)
	if err != nil { // regexp2 替换失败保持原串（防御，理论不达）
		replaced = joined
	}
	return strings.TrimSpace(replaced)
}

// ──────────────────────────── 31.5h：HTML → Markdown 结构转换 ────────────────────────────

// htmlToMarkdown DOM 结构保留转换（WeKnora markitdown html 分支对齐）：
// h1~h6→#、ul/ol→列表、table→GFM 表、pre/code→围栏块、img→![]()、a→[]()、
// p/br→换行、div/section/article 等容器递归；script/style 跳过。块间空行分隔。
func htmlToMarkdown(sel *goquery.Selection) string {
	var blocks []string
	htmlWalkBlocks(sel, &blocks)
	out := strings.Join(blocks, "\n\n")
	out = htmlSpaceRe.ReplaceAllString(out, " ")
	return strings.TrimSpace(out)
}

// blockTags 块级容器标签（递归下钻，不改变文档序）
var blockTags = map[string]bool{
	"div": true, "section": true, "article": true, "main": true, "header": true,
	"footer": true, "aside": true, "nav": true, "body": true, "figure": true,
}

// htmlWalkBlocks 选区子树按块级语义收集 Markdown 片段（保持文档序）
func htmlWalkBlocks(sel *goquery.Selection, blocks *[]string) {
	sel.Contents().Each(func(_ int, s *goquery.Selection) {
		name := strings.ToLower(goquery.NodeName(s))
		if name == "#text" {
			if t := strings.TrimSpace(s.Text()); t != "" {
				*blocks = append(*blocks, t)
			}
			return
		}
		switch {
		case name == "script" || name == "style" || name == "noscript":
			return
		case regexp.MustCompile(`^h[1-6]$`).MatchString(name):
			level := int(name[1] - '0')
			if t := htmlInline(s); t != "" {
				*blocks = append(*blocks, strings.Repeat("#", level)+" "+t)
			}
		case name == "p":
			if t := htmlInline(s); t != "" {
				*blocks = append(*blocks, t)
			}
		case name == "ul" || name == "ol":
			if md := htmlList(s, name, 0); md != "" {
				*blocks = append(*blocks, md)
			}
		case name == "table":
			if md := htmlTable(s); md != "" {
				*blocks = append(*blocks, md)
			}
		case name == "pre":
			*blocks = append(*blocks, "```\n"+strings.TrimSpace(s.Text())+"\n```")
		case name == "img":
			if src, ok := s.Attr("src"); ok {
				alt, _ := s.Attr("alt")
				*blocks = append(*blocks, fmt.Sprintf("![%s](%s)", alt, src))
			}
		case blockTags[name]:
			htmlWalkBlocks(s, blocks)
		default:
			// 行内/未知标签：有实质文本按块收集（span 内多行文本等）
			if t := htmlInline(s); strings.TrimSpace(t) != "" {
				*blocks = append(*blocks, strings.TrimSpace(t))
			}
		}
	})
}

// htmlInline 行内内容渲染（文本/链接/图片/br/加粗斜体；嵌套块标签降级为其文本）
func htmlInline(sel *goquery.Selection) string {
	var b strings.Builder
	sel.Contents().Each(func(_ int, s *goquery.Selection) {
		name := strings.ToLower(goquery.NodeName(s))
		if name == "#text" {
			b.WriteString(s.Text())
			return
		}
		switch name {
		case "br":
			b.WriteString("\n")
		case "strong", "b":
			b.WriteString("**" + strings.TrimSpace(htmlInline(s)) + "**")
		case "em", "i":
			b.WriteString("*" + strings.TrimSpace(htmlInline(s)) + "*")
		case "code":
			b.WriteString("`" + strings.TrimSpace(htmlInline(s)) + "`")
		case "a":
			href, ok := s.Attr("href")
			text := strings.TrimSpace(htmlInline(s))
			if ok && text != "" && !strings.HasPrefix(href, "javascript:") {
				b.WriteString("[" + text + "](" + href + ")")
			} else {
				b.WriteString(text)
			}
		case "img":
			if src, ok := s.Attr("src"); ok {
				alt, _ := s.Attr("alt")
				b.WriteString("![" + alt + "](" + src + ")")
			}
		case "script", "style", "noscript":
			return
		default:
			b.WriteString(htmlInline(s))
		}
	})
	// 行内空白折叠
	return strings.TrimSpace(htmlSpaceRe.ReplaceAllString(b.String(), " "))
}

// htmlList ul/ol → Markdown 列表（嵌套列表缩进两空格）
func htmlList(sel *goquery.Selection, tag string, depth int) string {
	ordered := tag == "ol"
	var b strings.Builder
	idx := 0
	sel.Contents().Each(func(_ int, s *goquery.Selection) {
		name := strings.ToLower(goquery.NodeName(s))
		switch {
		case name == "li":
			idx++
			marker := "- "
			if ordered {
				marker = fmt.Sprintf("%d. ", idx)
			}
			indent := strings.Repeat("  ", depth)
			liClone := s.Clone()
				liClone.Find("ul,ol").Remove()
				text := htmlInline(liClone)
			nested := ""
			s.Children().Each(func(_ int, c *goquery.Selection) {
				cn := strings.ToLower(goquery.NodeName(c))
				if cn == "ul" || cn == "ol" {
					if n := htmlList(c, cn, depth+1); n != "" {
						nested = "\n" + n
					}
				}
			})
			b.WriteString(indent + marker + text + nested + "\n")
		case name == "ul" || name == "ol":
			if n := htmlList(s, name, depth+1); n != "" {
				b.WriteString(n + "\n")
			}
		}
	})
	return strings.TrimRight(b.String(), "\n")
}

// htmlTable table → GFM 表（首行 th 或首个 tr 为表头；与 tableToMarkdown 同口径）
func htmlTable(sel *goquery.Selection) string {
	var rows [][]string
	sel.Find("tr").Each(func(_ int, tr *goquery.Selection) {
		var row []string
		tr.Children().Each(func(_ int, cell *goquery.Selection) {
			name := strings.ToLower(goquery.NodeName(cell))
			if name != "td" && name != "th" {
				return
			}
			row = append(row, htmlInline(cell))
		})
		if len(row) > 0 {
			rows = append(rows, row)
		}
	})
	return tableToMarkdown(rows)
}

// ──────────────────────────── 31.5k：trafilatura 正文抽取 ────────────────────────────

// htmlMainContentEnabled UAPCLAW_HTML_MAIN_CONTENT 开关（31.5x 对齐 WeKnora
// DOCREADER_HTML_MAIN_CONTENT 默认关——主内容抽取关闭=整页转换。检索对拍
// 实证：规范类大文档（RFC9110）主内容选择只出 7k 字 vs 整页 645k，404 定义
// 丢失致召回失败（spec §14 差异废止，默认值反转；env 显式开启仍走 trafilatura）
func htmlMainContentEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("UAPCLAW_HTML_MAIN_CONTENT")))
	return v == "1" || v == "true" || v == "on" || v == "yes"
}

// trafilaturaMainContent trafilatura 正文抽取（markusmobius/go-trafilatura 纯 Go
// 移植，与 Python trafilatura v2 同算法）。回退规则（WeKnora docreader 对齐）：
// 抽取 <250 字符、< 整页文本 15%、或正文段重复 → 返回 nil 走既有主内容选择路径。
func trafilaturaMainContent(html string, soup *goquery.Document) *goquery.Selection {
	fullText := htmlToMarkdown(soup.Find("body"))
	ex, err := trafilatura.Extract(strings.NewReader(html), trafilatura.Options{EnableFallback: true, IncludeLinks: true, IncludeImages: true})
	if err != nil || ex == nil || ex.ContentNode == nil {
		logger.Warn(logComponent).Err(err).Msg("trafilatura extract failed, fallback to selector path")
		return nil
	}
	extracted := htmlToMarkdown(goquery.NewDocumentFromNode(ex.ContentNode).Selection)
	// 回退规则①：过短（<250 字符，WeKnora 同款常量）
	if len([]rune(extracted)) < 250 {
		return nil
	}
	// 回退规则②：占整页文本 <15%（WeKnora 同款比例）
	fullRunes := len([]rune(fullText))
	if fullRunes > 0 && len([]rune(extracted))*100 < fullRunes*15 {
		return nil
	}
	// 回退规则④（31.5x）：规范类大文档——go-trafilatura 对多表格文档（如
	// RFC/规范）把表格压平成短文本，抽取/原始 HTML 比过低且原页表格多时
	// 判定抽取失真 → 走既有主内容选择路径（WeKnora python trafilatura 此类
	// 页面返回 None 走全页兜底，同语义；检索对拍实证 404 定义丢失，spec §30）
	tables := soup.Find("table")
	if tables != nil && tables.Length() >= 5 {
		rawRatio := float64(len([]rune(extracted))) / float64(len(html))
		if rawRatio < 0.30 {
			logger.Info(logComponent).
				Int("extracted", len([]rune(extracted))).
				Int("html_len", len(html)).
				Int("tables", tables.Length()).
				Msg("html trafilatura extraction distorted (table-heavy doc), fallback to full conversion")
			return nil
		}
	}
	// 回退规则③：抽取器额外重复正文段落（连续重复行占比 >30% 简化判定）
	if duplicatedLineRatio(extracted) > 0.3 {
		return nil
	}
	// ContentNode 是 *html.Node（x/net/html）——包一层 goquery 供 htmlToMarkdown 消费
	return goquery.NewDocumentFromNode(ex.ContentNode).Selection
}

// duplicatedLineRatio 非空行中重复行占比（回退规则③简化判定）
func duplicatedLineRatio(text string) float64 {
	lines := strings.Split(text, "\n")
	counts := map[string]int{}
	nonEmpty := 0
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		nonEmpty++
		counts[t]++
	}
	if nonEmpty == 0 {
		return 0
	}
	dup := 0
	for _, c := range counts {
		if c > 1 {
			dup += c - 1
		}
	}
	return float64(dup) / float64(nonEmpty)
}

// collectTextLength 递归收集文本节点长度（textLength 辅助）。
// 文本节点 TrimSpace 后计入；script/style 标签整体跳过（子树不递归）。
func collectTextLength(sel *goquery.Selection, total *int) {
	sel.Contents().Each(func(i int, s *goquery.Selection) {
		if goquery.NodeName(s) == "#text" {
			*total += len(strings.TrimSpace(s.Text()))
			return
		}
		name := strings.ToLower(goquery.NodeName(s))
		if name == "script" || name == "style" {
			return
		}
		collectTextLength(s, total)
	})
}

// appendTextNodes 递归收集文本节点（getTextFromSoup 辅助）。
// 文本节点 TrimSpace 后非空才收集（对齐 get_text strip=True）；
// script/style 已被 getTextFromSoup 前置移除，此处无跳过逻辑。
func appendTextNodes(sel *goquery.Selection, parts *[]string) {
	sel.Contents().Each(func(i int, s *goquery.Selection) {
		if goquery.NodeName(s) == "#text" {
			if t := strings.TrimSpace(s.Text()); t != "" {
				*parts = append(*parts, t)
			}
			return
		}
		appendTextNodes(s, parts)
	})
}

// parseHTMLToDocs 解析 HTML 字符串产出 Document（对齐 Python _parse_html classmethod）。
// title 提取 → findMainContent → getTextFromSoup → 门槛校验 → 单 Document。
// 门槛 htmlMinArticleLength=50（对齐 Python len(text) < 50；text 已 TrimSpace，
// not text 与 len<50 前者包含后者，两条件字面保留）。
// title 空串兜底 "(无标题)"（对齐 Python title or "(无标题)"——数据值保留中文）。
// Python: html_file_parser.py HTMLFileParser._parse_html
func (p *HTMLFileParser) parseHTMLToDocs(html string, docID string, source string) ([]reranker.Document, error) {
	soup := parseHTML(html)
	title := extractTitle(soup)
	// 31.5x 对齐 WeKnora html_parser.py:85-110——整页转换恒先算（_full_markdown
	// 同构），UAPCLAW_HTML_MAIN_CONTENT 默认关=直接返回整页（默认值反转，
	// spec §14 差异废止；检索对拍实证主内容选择把 RFC9110 缩到 7k/645k 致
	// 404 定义丢失召回失败）；开=trafilatura 抽取+守卫不过回退整页
	fullMarkdown := htmlToMarkdown(soup.Find("body"))
	text := fullMarkdown
	if htmlMainContentEnabled() {
		contentNode := findMainContent(soup)
		if contentNode == nil {
			return nil, exception.BuildError(
				exception.StatusRetrievalIndexingFetchError,
				exception.WithMsg("Could not find main content in HTML (source="+source+")"),
			)
		}
		if tfNode := trafilaturaMainContent(html, soup); tfNode != nil {
			contentNode = tfNode
		}
		if contentNode == nil {
			return nil, exception.BuildError(
				exception.StatusRetrievalIndexingFetchError,
				exception.WithMsg("Could not find main content in HTML (source="+source+")"),
			)
		}
		// 31.5h：结构保留转换（WeKnora markitdown/html 同语义）——标题/列表/表格/
		// 链接/图片转 Markdown，替换纯文本节点拼接（此前标题与表格全部丢失）
		text = htmlToMarkdown(contentNode)
	}
	if len(text) == 0 || len(text) < htmlMinArticleLength {
		return nil, exception.BuildError(
			exception.StatusRetrievalIndexingFetchError,
			exception.WithMsg("Article content too short or empty after parsing html (source="+source+")"),
		)
	}
	effectiveTitle := title
	if effectiveTitle == "" {
		effectiveTitle = "(无标题)"
	}
	return []reranker.Document{{
		ID:   docID,
		Text: text,
		Metadata: map[string]any{
			"title":       effectiveTitle,
			"source_type": "web_page",
		},
	}}, nil
}
