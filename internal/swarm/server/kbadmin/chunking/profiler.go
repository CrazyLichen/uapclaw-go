// Package chunker——profiler.go 对文档做一次扫描，收集驱动策略选择
// （标题感知 / 启发式 / 递归）的结构指标。画像开销很小
// （几趟正则加 rune 计数），并在任何切分决策之前运行。
package chunking

import (
	"math"
	"strings"
)

// DocProfile 承载用于选择切分档位的文档级信号。
//
// JSON 形状（struct tag 的 snake_case）属于预览端点的公开 API——
// 字段名保持稳定。内部调用方使用 Go 字段名；只有预览 handler 依赖线格式。
type DocProfile struct {
	TotalChars int     `json:"total_chars"`
	TotalLines int     `json:"total_lines"`
	AvgLineLen float64 `json:"avg_line_len"`
	StdLineLen float64 `json:"std_line_len"`

	// Markdown 结构
	MdHeadingCounts map[int]int `json:"md_heading_counts"` // 层级 (1..6) → 数量
	MdHeadingTotal  int         `json:"md_heading_total"`

	// 启发式指标
	NumberedSectionCount  int `json:"numbered_section_count"`
	AllCapsShortLineCount int `json:"all_caps_short_line_count"`
	BlankParagraphBreaks  int `json:"blank_paragraph_breaks"`
	FormFeedCount         int `json:"form_feed_count"`
	VisualSepCount        int `json:"visual_sep_count"`
	GermanChapterCount    int `json:"german_chapter_count"`
	EnglishChapterCount   int `json:"english_chapter_count"`
	ChineseChapterCount   int `json:"chinese_chapter_count"`
	RepeatedFooterCount   int `json:"repeated_footer_count"`

	// 内容特征
	HasTables bool    `json:"has_tables"`
	HasCode   bool    `json:"has_code"`
	CodeRatio float64 `json:"code_ratio"`

	// 检测到的语言提示（尽力而为）
	DetectedLangs []string `json:"detected_langs"`
}

// HeadingDensity 返回 Markdown 标题行占全部行的比例。
func (p *DocProfile) HeadingDensity() float64 {
	if p.TotalLines == 0 {
		return 0
	}
	return float64(p.MdHeadingTotal) / float64(p.TotalLines)
}

// DominantHeadingLevel 返回应当驱动章节切分的标题层级（1..6）。
// 偏好顺序：
//  1. 出现次数 ≥ 3 的最低层级（最接近根）——文档"真正"的结构主干。
//  2. 否则取出现过的最深层级——为只有 H1 + 少量 H2 的小文档提供
//     更细粒度的边界。
//
// 无 Markdown 标题时返回 0。
func (p *DocProfile) DominantHeadingLevel() int {
	if p.MdHeadingTotal == 0 {
		return 0
	}
	for level := 1; level <= 6; level++ {
		if p.MdHeadingCounts[level] >= 3 {
			return level
		}
	}
	for level := 6; level >= 1; level-- {
		if p.MdHeadingCounts[level] > 0 {
			return level
		}
	}
	return 0
}

// HeuristicMarkerTotal 汇总非 Markdown 的结构标记数。
func (p *DocProfile) HeuristicMarkerTotal() int {
	return p.NumberedSectionCount +
		p.GermanChapterCount + p.EnglishChapterCount + p.ChineseChapterCount +
		p.AllCapsShortLineCount + p.VisualSepCount + p.FormFeedCount
}

// ──────────────────────────── 枚举 ────────────────────────────
// StrategyTier 标识应运行哪个切分实现。
type StrategyTier string

// ──────────────────────────── 常量 ────────────────────────────
const (
	TierHeading   StrategyTier = "heading"
	TierHeuristic StrategyTier = "heuristic"
	TierLegacy    StrategyTier = "legacy"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// ProfileDocument 对文本做单趟扫描并返回其画像。
func ProfileDocument(text string) *DocProfile {
	p := &DocProfile{
		MdHeadingCounts: make(map[int]int),
	}
	if text == "" {
		return p
	}

	p.TotalChars = len([]rune(text))
	p.FormFeedCount = strings.Count(text, "\f")

	// Welford 在线总体方差：不必保留每一行的长度。
	var lineCount int
	var squaredDeviations float64
	var fence markdownFence
	codeChars := 0
	for line := range strings.SplitSeq(text, "\n") {
		p.TotalLines++
		trimmed := strings.TrimSpace(line)

		if code, delimiter := fence.consume(line); code {
			p.HasCode = true
			if !delimiter {
				codeChars += len([]rune(line))
			}
			continue
		}

		length := float64(len([]rune(line)))
		lineCount++
		delta := length - p.AvgLineLen
		p.AvgLineLen += delta / float64(lineCount)
		squaredDeviations += delta * (length - p.AvgLineLen)

		if matchHeading(line, &p.MdHeadingCounts) {
			p.MdHeadingTotal++
			continue
		}
		if NumberedSectionPattern.MatchString(line) {
			p.NumberedSectionCount++
		}
		if GermanChapterPattern.MatchString(line) {
			p.GermanChapterCount++
		}
		if EnglishChapterPattern.MatchString(line) {
			p.EnglishChapterCount++
		}
		if ChineseChapterPattern.MatchString(line) {
			p.ChineseChapterCount++
		}
		if AllCapsHeadingPattern.MatchString(line) {
			p.AllCapsShortLineCount++
		}
		if VisualSeparatorPattern.MatchString(line) {
			p.VisualSepCount++
		}
		if PageFooterPattern.MatchString(line) {
			p.RepeatedFooterCount++
		}
		if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
			p.HasTables = true
		}
	}

	if lineCount > 0 {
		p.StdLineLen = math.Sqrt(squaredDeviations / float64(lineCount))
	}

	if p.TotalChars > 0 {
		p.CodeRatio = float64(codeChars) / float64(p.TotalChars)
	}

	p.BlankParagraphBreaks = strings.Count(text, "\n\n\n")

	// 抽样做语言检测——超大输入不必付出 O(N) 扫描成本，
	// 信号依然稳定。
	sample := text
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	lang := DetectLanguage(sample)
	p.DetectedLangs = []string{lang}
	if lang == LangMixed {
		// 为下游模式选择提供全部三种语言。
		p.DetectedLangs = []string{LangEnglish, LangGerman, LangChinese}
	}

	return p
}

// SelectStrategy 返回本文档按序尝试的档位链条。第一个是首选；
// 校验拒绝前序输出时依次回退。"legacy" 档位作为最终兜底追加，
// 保证调用方总能拿到至少一组块。
func SelectStrategy(p *DocProfile) []StrategyTier {
	if p == nil {
		return []StrategyTier{TierLegacy}
	}
	var chain []StrategyTier

	// Tier 1 候选：Markdown 标题感知
	if p.MdHeadingTotal >= 3 && p.HeadingDensity() > 0.005 && p.DominantHeadingLevel() > 0 {
		chain = append(chain, TierHeading)
	}

	// Tier 2 候选：启发式边界检测
	if p.HeuristicMarkerTotal() >= 5 || p.FormFeedCount > 0 ||
		p.GermanChapterCount+p.EnglishChapterCount+p.ChineseChapterCount > 0 {
		chain = append(chain, TierHeuristic)
	}

	// legacy 是终极回退：即使校验失败也总能返回块，
	// 调用方永远不会拿到空结果。
	chain = append(chain, TierLegacy)
	return chain
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// matchHeading 判断 line 是否为 ATX 标题，命中时递增对应层级的计数器。
// 命中返回 true。
func matchHeading(line string, counts *map[int]int) bool {
	m := MarkdownHeadingPattern.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	level := len(m[1])
	if level < 1 || level > 6 {
		return false
	}
	(*counts)[level]++
	return true
}
