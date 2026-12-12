package parser

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/unitedrhino/docling"
)

// Package docling_parser：老格式（.doc/.xls）解析桥。
// 上游 Python openjiuwen registry 不支持 .doc/.xls；WeKnora 走 LibreOffice
// 外部进程转换链（docreader/doc_parser.py doc→docx、excel_convert.py
// xls→xlsx）。为维持单体交付约束（零外部进程依赖），本文件改接
// github.com/unitedrhino/docling（MIT，纯 Go 零 cgo）直接解析：
//   - .doc（Word 97-2003 OLE）：提取段落与表格文字为 markdown；
//     版式/图片/完整表格边界不还原（库能力上限，已登记已知偏差）
//   - .xls（Excel 97-2003 BIFF8）：每 sheet 产出分组+整表（与 xlsx
//     方案 A 的 "## {sheet}" + GFM 表形态同构），公式取文件缓存值
//
// 与既有解析器的关键差异：**失败即 error 上抛**（不走 WordParser 的
// 空切片软失败语义）——老格式解析失败必须落 kb_task.error 而非静默
// 空结果（12-11 .doc 静默空切片缺陷的针对性修正）。
//
// 对应 Python 代码：无（WeKnora docreader/doc_parser.py、
// docreader/parser/excel_convert.py 的能力等价物，实现路线不同）

// ──────────────────────────── 结构体 ────────────────────────────

// LegacyParser 老格式（.doc/.xls）解析器，桥接 docling 纯 Go 解析库。
// 覆写 ParseContent（对齐 BaseParser 模板）；Supports 继承默认 false
// （路由靠 registry init 注册扩展名，同 word_parser.go 先例）。
type LegacyParser struct {
	// BaseParser 默认适配器
	*BaseParser
}

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期断言 LegacyParser 实现 Parser
var _ Parser = (*LegacyParser)(nil)

// 启发式标题判定正则与停用词（31.5ab，仅 .doc 文本流使用）
var (
	// reNumHead 编号标题："1. X" / "1.1 X" / "12) X"（层深=点数+1）
	reNumHead = regexp.MustCompile(`^(\d+(?:\.\d+)*)[.):]?\s+\S+`)
	// reRomanHead 罗马数字编号标题："I. X" / "IV. X"
	reRomanHead = regexp.MustCompile(`^(?:[IVXLCivxlc]{1,7})[.)]\s+\S+`)
	// reLegalHead 法律/合同编号关键词标题："Section 4.1 ..." / "Article VII ..."
	reLegalHead = regexp.MustCompile(`^(?i)(Section|Article|Clause|Exhibit|Schedule|Annex|Appendix)\s+\S+`)
	// reWordSplit 词切分（Title Case 判定用）
	reWordSplit = regexp.MustCompile(`[\p{L}\p{N}']+`)
	// legacyHeadingStopwords Title Case 判定允许小写的虚词
	legacyHeadingStopwords = map[string]bool{
		"a": true, "an": true, "and": true, "or": true, "of": true, "the": true,
		"to": true, "for": true, "in": true, "on": true, "by": true, "with": true,
		"at": true, "from": true, "as": true, "per": true,
	}
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLegacyParser 构造 LegacyParser（对齐 NewWordParser 模板注入模式）。
func NewLegacyParser() (*LegacyParser, error) {
	p := &LegacyParser{}
	bp, err := NewBaseParser(p)
	if err != nil {
		return nil, err
	}
	p.BaseParser = bp
	return p, nil
}

// ParseContent 解析 .doc/.xls 为 markdown 文本（对齐 Python _parse 覆写点）。
// 读文件字节 → docling.ParseByExtToMarkdown（按扩展名内部分发
// ParseDOC/ParseXLS）→ .doc 附加启发式标题提升 → 去首尾空白。
// 解析失败 error 原样上抛（不做软失败——见文件头注释）。
func (p *LegacyParser) ParseContent(ctx context.Context, filePath string, llmClient *llm.Model) (string, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", filePath).
			Err(err).
			Msg("failed to read legacy document")
		return "", err
	}
	md, err := docling.ParseByExtToMarkdown(filePath, data)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", filePath).
			Str("origin_ext", strings.ToLower(filepath.Ext(filePath))).
			Err(err).
			Msg("failed to parse legacy document via docling")
		return "", err
	}
	// .doc 专属：启发式标题提升（31.5ab）。docling ParseDOC 丢样式/outlineLvl
	// → markdown 无标题行 → heading 切分层不生效（legacy 打包，粒度粗于 WK）。
	// WK 链（LibreOffice→docx→anydoc）保留样式产出标题；我们以文本形态启发式
	// 近似（对齐 pdf 批 promoteHeadings 先例），块数/粒度靠近 WK。
	// 已登记偏差：启发式可能误判/漏判，不能与 WK 样式级标题一一对应。
	if strings.EqualFold(filepath.Ext(filePath), ".doc") {
		md = promoteLegacyHeadings(md)
	}
	return strings.TrimSpace(md), nil
}

// Parse 解析文档并在 metadata 注入 origin_ext（区分老格式来源）。
// 复刻 BaseParser.Parse 模板（非空内容包装为单文档），Metadata 额外携带
// origin_ext；错误上抛语义与 ParseContent 一致。
func (p *LegacyParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	content, err := p.ParseContent(ctx, doc, o.LLMClient)
	if err != nil {
		return nil, err
	}
	if content == "" {
		return []reranker.Document{}, nil
	}
	return []reranker.Document{
		{
			ID:   o.DocID,
			Text: content,
			Metadata: map[string]any{
				// origin_ext 原始扩展名（小写），下游 chunking/检索链可区分老格式来源
				"origin_ext": strings.ToLower(filepath.Ext(doc)),
			},
		}}, nil
}

// promoteLegacyHeadings .doc markdown 启发式标题提升：对独立短行按编号/
// 罗马数字/法律关键词/全大写/Title Case 五类信号加 "## "（多级编号按层深
// 升级 ###），非标题行原样保留。仅作用于独立行（docling 段落不硬折行，
// 行即段落边界），表格行/既有标题/列表行跳过。
// 偏差登记：与 WK 样式级标题非一一对应（docling ParseDOC 不解析样式表）。
func promoteLegacyHeadings(md string) string {
	lines := strings.Split(md, "\n")
	promoted := make([]bool, len(lines))
	for i, line := range lines {
		lvl, ok := legacyHeadingLevel(line)
		// 括号整行（"(...)"）是表格标题/注记形态，跳过
		if ok && strings.HasPrefix(line, "(") && strings.HasSuffix(line, ")") {
			ok = false
		}
		// 连续提升行只保留后者（前者空 section 产碎块；后者才挂正文）
		if ok && i > 0 && promoted[i-1] {
			ok = false
		}
		promoted[i] = ok
		if ok {
			lines[i] = strings.Repeat("#", lvl) + " " + strings.TrimLeft(line, "# ")
		}
	}
	return strings.Join(lines, "\n")
}

// legacyHeadingLevel 判定单行是否为启发式标题，返回 markdown 标题级别。
func legacyHeadingLevel(line string) (int, bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "|") ||
		strings.HasPrefix(t, "-") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "+") {
		return 0, false
	}
	// 长度/标点门：标题短、不以句读结尾、不含冒号（"Buyer: X" 是字段行）
	runes := []rune(t)
	if len(runes) > 80 {
		return 0, false
	}
	switch runes[len(runes)-1] {
	case '.', '?', '!', ';', ',', ':', '。', '？', '！', '；', '，', '：':
		return 0, false
	}
	if strings.Contains(t, ":") {
		return 0, false
	}
	// 编号信号：层深 = 点数 + 1（"1." → ##；"1.1" → ###）
	if m := reNumHead.FindStringSubmatch(t); m != nil {
		return 2 + strings.Count(m[1], "."), true
	}
	if reRomanHead.MatchString(t) || reLegalHead.MatchString(t) {
		return 2, true
	}
	// 大小写形态信号：全大写行（≥1 个字母词，词数 ≤10）/ Title Case 行
	//（实词全首字母大写，虚词允许小写；词数 2..10）
	words := reWordSplit.FindAllString(t, -1)
	if len(words) == 0 || len(words) > 10 {
		return 0, false
	}
	alpha := 0
	upper := 0
	titleOK := 0
	for _, w := range words {
		lower := strings.ToLower(w)
		if strings.ToUpper(w) == w && strings.ToLower(w) != w {
			upper++
		}
		alpha++
		if legacyHeadingStopwords[lower] || (len([]rune(w)) > 0 && unicode.IsUpper([]rune(w)[0])) {
			titleOK++
		}
	}
	// 全大写行：多词全大写直接提升；单词全大写须词长 ≥4（"DRAFT" 留、
	// "PS"/"A" 等短标记排除）
	if alpha > 0 && upper == alpha && (alpha >= 2 || len([]rune(words[0])) >= 4) {
		return 2, true
	}
	if len(words) >= 3 && titleOK == len(words) {
		// Title Case 行还须至少一个实词大写（排除 "and of the" 纯虚词行）
		for _, w := range words {
			if !legacyHeadingStopwords[strings.ToLower(w)] && unicode.IsUpper([]rune(w)[0]) {
				return 2, true
			}
		}
	}
	return 0, false
}

// init 注册到 registry（.doc/.DOC 与 .xls/.XLS；first-wins，无既有注册冲突）。
func init() {
	RegisterParser([]string{".doc", ".DOC", ".xls", ".XLS"}, func() Parser {
		p, _ := NewLegacyParser()
		return p
	})
}
