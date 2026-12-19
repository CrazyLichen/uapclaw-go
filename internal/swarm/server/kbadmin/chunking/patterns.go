// Package chunker——patterns.go 是标题感知与启发式切分器所用多语言正则
// 模式的唯一事实源。
//
// 模式按用途分组（章节标记、编号、分隔线），并附带优先级标签，
// 启发式切分器用它为候选块边界排序。
package chunking

import "regexp"

// BoundaryPriority 启发式块边界的优先级档位。数值越大边界越强。
const (
	PrioFormFeed       = 100
	PrioNumberedHead   = 90
	PrioChapterMarker  = 85
	PrioAllCapsHeading = 70
	PrioVisualSep      = 60
	PrioPageFooter     = 50
	PrioBlankBlock     = 40
)

// MarkdownHeadingPattern 匹配行首的 ATX 风格 Markdown 标题。
// 捕获组：(1) 井号串，(2) 标题文本。
// 行尾井号只有在前导空格/制表符时才视为定界符，否则属于标题本身
// （例如 C#、F#）。
var MarkdownHeadingPattern = regexp.MustCompile(`(?m)^(#{1,6})\s+(.+?)(?:[ \t]+#+)?\s*$`)

// FormFeedPattern 匹配换页控制字符——部分 PDF 转换器用它标记分页。
var FormFeedPattern = regexp.MustCompile(`\f`)

// NumberedSectionPattern 匹配以数字或罗马数字编号开头、后接非空标题的行，
// 如 "1. Intro"、"2.3 Methods"、"IV. Results"、"2.2.1 用户与权限"。
// 多级编号后的结尾句点是可选的，因为很多技术文档写 "1.1 Foo" 不带句点。
var NumberedSectionPattern = regexp.MustCompile(`(?m)^[ \t]*(?:\d+(?:\.\d+){1,3}\.?|(?:\d+|[IVX]{1,5})\.)[ \t]+\S.{0,200}$`)

// AllCapsHeadingPattern 匹配较短的全大写行（疑似未用 Markdown 标题渲染的
// 章节标题）。要求至少 4 个字母、至多约 10 个词；容忍结尾冒号。
var AllCapsHeadingPattern = regexp.MustCompile(`(?m)^[ \t]*([A-ZÄÖÜ][A-ZÄÖÜ \-]{3,80}):?\s*$`)

// VisualSeparatorPattern 匹配纯文本或前 Markdown 时代文档中用作章节分隔的
// 水平线/分隔线。
var VisualSeparatorPattern = regexp.MustCompile(`(?m)^[ \t]*(?:-{3,}|={3,}|\*{3,}|_{3,})[ \t]*$`)

// ExcessiveBlanksPattern 匹配三个及以上连续换行——通常意味着硬性章节分隔。
var ExcessiveBlanksPattern = regexp.MustCompile(`\n{3,}`)

// PageFooterPattern 匹配典型的 "Seite X von Y" / "Page X of Y" 页脚行。
var PageFooterPattern = regexp.MustCompile(`(?mi)^[ \t]*(?:Seite|Page|页码?)\s+\d+(?:\s*(?:von|of|/)\s*\d+)?[ \t]*$`)

// GermanChapterPattern 匹配德语章节/小节标记。
var GermanChapterPattern = regexp.MustCompile(`(?m)^[ \t]*(?:Kapitel|Abschnitt|Teil)\s+(?:[0-9]+|[IVX]{1,5})[\.: ].{0,200}$`)

// EnglishChapterPattern 匹配英语章节/小节标记。
var EnglishChapterPattern = regexp.MustCompile(`(?m)^[ \t]*(?:Chapter|Section|Part)\s+(?:[0-9]+|[IVX]{1,5})[\.: ].{0,200}$`)

// ChineseChapterPattern 匹配中日韩章节/小节标记，如 第一章、第3节、第 1 章
// （"第"/数字/单位之间的空白被容忍）。
var ChineseChapterPattern = regexp.MustCompile(`(?m)^[ \t]*第[ \t]*[一二三四五六七八九十百千零〇0-9]+[ \t]*(?:章|节|節|部分|篇)[ \t]?.{0,200}$`)

// SentenceSeparators 返回针对特定语言调优的句级分隔符。
// 章节仍过大时用于细粒度子切分。
func SentenceSeparators(lang string) []string {
	switch lang {
	case LangChinese:
		return []string{"。", "！", "？", "；", "\n"}
	case LangGerman, LangEnglish:
		return []string{". ", "! ", "? ", "; ", "\n"}
	default:
		return []string{"。", "！", "？", "；", ". ", "! ", "? ", "; ", "\n"}
	}
}

// ChapterPatternsForLangs 返回适用于给定语言提示的章节标记正则集合。
// 空列表/未知语言返回全部，保证自动检测语言的文档仍能命中。
func ChapterPatternsForLangs(langs []string) []*regexp.Regexp {
	if len(langs) == 0 {
		return []*regexp.Regexp{GermanChapterPattern, EnglishChapterPattern, ChineseChapterPattern}
	}
	var out []*regexp.Regexp
	for _, l := range langs {
		switch l {
		case LangGerman:
			out = append(out, GermanChapterPattern)
		case LangEnglish:
			out = append(out, EnglishChapterPattern)
		case LangChinese:
			out = append(out, ChineseChapterPattern)
		}
	}
	if len(out) == 0 {
		out = []*regexp.Regexp{GermanChapterPattern, EnglishChapterPattern, ChineseChapterPattern}
	}
	return out
}
