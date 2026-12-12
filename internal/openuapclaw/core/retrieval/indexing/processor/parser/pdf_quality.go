package parser

// pdf_quality.go PDF 文本质量管线（31.5m 批 3：WeKnora docreader/parser/
// pdf_parser.py 默认开模块的一比一复刻）。
//
// 模块与 WeKnora env 开关对照（Go 侧 UAPCLAW_PDF_* 前缀，默认值同源）：
//   - 字号→md 标题提升  DETECT_HEADINGS（UAPCLAW_PDF_DETECT_HEADINGS，true）
//     阈值 r≥2.0→#/≥1.6→##/≥1.35→###（行字号/页中位行字号），拒绝 >80 字符、
//     <MIN_HEADING_LINE_CHARS(8)、句末标点结尾；>40% 行获级 → 全部重置
//     （_segments_to_markdown :1164-1198）
//   - XY-cut 分栏阅读序  LAYOUT_ORDERING（true）：min_gap=max(scale*2.5, width*0.04)、
//     depth≤10；artifact 列剔除（span/width<0.12 且单字行占比≥0.45；竖排水印）；
//     numeric table_pair 双列合并（_find_split :846-862 / _split_columns :865-879 /
//     _filter_reading_columns :920-944）
//   - 文本清理族        SANITIZE_PDF_TEXT / STRIP_CHART_TEXT_DEBRIS（均 true）：
//     U+FFFE/软连字符清洗（_sanitize_pdf_text :240）、arXiv/页码条（:329）、
//     图注上方行（:346）、图表碎屑（:263，numeric-table 保护 :365）
//   - 矢量图裁剪渲染    RENDER_VECTOR_FIGURES（true）：`Figure N` caption 行 bbox
//     上方矩形（高≤页高×0.38、≥0.08）→ Pixmap Clip 渲染 JPEG → 独立 image 文档
//     （31.5l 口径：不内联正文——WeKnora 内联 `![](path)`，偏差 spec §17 登记）
//
// 不移植（spec §17）：FILTER_HIDDEN_TEXT render-mode-3（gomupdf 无对象枚举）；
// 页外字符过滤；词间隙 advance-box 空格（MuPDF Words/Spans 已含空格语义）。

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/srijanmukherjee/gomupdf"
	"github.com/srijanmukherjee/gomupdf/geometry"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
)

// ──────────────────────────── 常量 ────────────────────────────

// 阈值常量（对齐 WeKnora pdf_parser.py :108-133 默认值；env 覆盖见 pdfEnv*）
const (
	pdfHeadingRatioH1       = 2.0
	pdfHeadingRatioH2       = 1.6
	pdfHeadingRatioH3       = 1.35
	pdfHeadingMaxChars      = 80
	pdfHeadingNoiseFrac     = 0.40
	pdfMinGapGlyphScale     = 2.5
	pdfMinGapWidthFrac      = 0.04
	pdfMarginColWidthRatio  = 0.12
	pdfMarginSingleFrac     = 0.45
	pdfMinChartRegionChars  = 18
	pdfChartRegionAreaMin   = 0.015
	pdfChartRegionAreaMax   = 0.42
	pdfMaxFigureHeightRatio = 0.38
	pdfMinFigureHeightRatio = 0.08
	pdfChartBBoxExpandFrac  = 0.06
	pdfXYCutMaxDepth        = 10
	pdfRenderJPEGQuality    = 85
	pdfRenderMaxEdge        = 2000
)

// pdfSentencePunctSuffixes 句末标点集合（:1179-1180）
const pdfSentencePunctSuffixes = ".。!！?？,，;；:："

// pdfWordGapWidthRatio 词间隙阈值系数（WeKnora WORD_GAP_WIDTH_RATIO=0.4，
// env UAPCLAW_PDF_WORD_GAP_WIDTH_RATIO 覆盖）
func pdfWordGapWidthRatio() float64 {
	return pdfEnvFloat("UAPCLAW_PDF_WORD_GAP_WIDTH_RATIO", 0.4)
}

// 正则族（对齐 WeKnora :150-179 字面）
var (
	// _PDF_ARTIFACT_RE / _PDF_ARTIFACT_JOIN_RE
	// Go regexp 无 \u 转义——字面 rune 写入
	pdfArtifactRe     = regexp.MustCompile(`[\x{00ad}\x{200b}-\x{200f}\x{feff}\x{fffe}\x{ffff}]`)
	pdfArtifactJoinRe = regexp.MustCompile(`(\w)[\x{00ad}\x{fffe}](\w)`)

	// _CHART_DEBRIS_LINE_RE（:152-161）
	pdfChartDebrisLineRe = regexp.MustCompile(
		`^(?:[-+]?[\d.,()\s%eE+-]+|[\w/]*-layer\b.*|iter\.\s*\(1e\d\)\s*[\d.,]*|.*training/test error \(%\).*)$`)
	// tick-label 运行（:258）：[\d\s.()-]+ ≤24 字符且含 ≥3 数字
	pdfTickLabelRunRe = regexp.MustCompile(`^[\d\s.()-]{1,24}$`)

	// _CHART_CONTEXT_RE（:171-175）
	pdfChartContextRe = regexp.MustCompile(`(?i)figure\s*\d|iter\.\s*\(1e\d\)|training|test error|(\d+\s*-layer|\d+-layer)`)

	// _NUMERIC_ROW_RE（:176-179）
	pdfNumericRowRe = regexp.MustCompile(`^\s*[^\d\s][^\n]{0,60}?[\s:]+[-+]?[\d.,]+\s*$`)

	// _FIGURE_CAPTION（:164）
	pdfFigureCaptionRe = regexp.MustCompile(`(?i)\bfigure\s*\d+`)
	pdfArxivLineRe     = regexp.MustCompile(`^#{0,6}[[:space:]]*arXiv:\s*\S+`) // 31.5w：允许 promote 注入的 # 前缀
	pdfArxivInlineRe   = regexp.MustCompile(`arXiv:\S+`)
	pdfPageNumCtxRe    = regexp.MustCompile(`(?i)\bpage\b|\bp\.\s*\d|\b\d+\s+of\s+\d+|\b\d+\s*/\s*\d+`)
	pdfPageNumOnlyRe   = regexp.MustCompile(`^\d{1,3}$`)
)

// ──────────────────────────── 结构体 ────────────────────────────

// spanItem span 聚合中间态（具名类型——anonymous struct 不可跨函数）
type spanItem struct {
	sp   gomupdf.Span
	ycen float64
}

// qline 质量管线行（span 聚合；坐标 = gomupdf 页面点，左上原点 y 向下）
type qline struct {
	text    string
	x0, x1  float64
	y0, y1  float64
	size    float64 // 行内最大字号
	heading int     // 提升级别 0-3
}

// spanInterval 行的水平区间（XY-cut 输入）
type spanInterval struct{ x0, x1 float64 }

// qWord 关联的原词（词重排消费；Words 顺序随行重排）
type qWord struct {
	text string
	bbox sourceloc.BBox
	idx  int // 原 pd.Words 下标
}

// ──────────────────────────── 导出函数 ────────────────────────────

// pdfQualityEnabled 质量管线总开关（全部子模块关 → 旧行为）
func pdfQualityEnabled() bool {
	return pdfEnvBool("UAPCLAW_PDF_DETECT_HEADINGS", true) ||
		pdfEnvBool("UAPCLAW_PDF_LAYOUT_ORDERING", true) ||
		pdfEnvBool("UAPCLAW_PDF_SANITIZE_TEXT", true) ||
		pdfEnvBool("UAPCLAW_PDF_STRIP_CHART_DEBRIS", true)
}

// pdfEnvBool / pdfEnvFloat / pdfEnvInt（对齐 WeKnora _env_bool/_env_float/_env_int）
func pdfEnvBool(name string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	}
	return def
}

func pdfEnvFloat(name string, def float64) float64 {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

func pdfEnvInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// qualityPageLinesForExtract pdfcoord 侧矢量图检测入口（Spans → 质量行）
func qualityPageLinesForExtract(page *gomupdf.Page) []qline {
	spans, err := page.Spans()
	if err != nil || len(spans) == 0 {
		return nil
	}
	return qualityLinesFromSpans(spans, spanXExtent(spans))
}

// qualityPageText 质量管线主入口（parseWithLocators 每文本页调用）：
// Spans → 行聚合 → 分栏排序 → 标题提升 → 清理族 → 页文本；同时返回按新文本
// 重排后的词序（词区间折算依赖序一致）。quality 关闭或页无 span → nil。
func qualityPageText(page *gomupdf.Page, words []sourceloc.PageWord) (string, []sourceloc.PageWord, bool) {
	if !pdfQualityEnabled() {
		return "", nil, false
	}
	spans, err := page.Spans()
	if err != nil || len(spans) == 0 {
		return "", nil, false
	}
	lines := qualityLinesFromSpans(spans, spanXExtent(spans))
	if len(lines) == 0 {
		return "", nil, false
	}
	if pdfEnvBool("UAPCLAW_PDF_DETECT_HEADINGS", true) {
		promoteHeadings(lines)
	}
	// 清理族（行级）：heading 前缀注入后统一处理（清理对 `#` 前缀行照常——
	// WeKnora 顺序为 postprocess 在 markdown 组装之后，同此）
	textLines := make([]string, 0, len(lines))
	for _, l := range lines {
		if l.heading > 0 {
			textLines = append(textLines, strings.Repeat("#", l.heading)+" "+l.text)
		} else {
			textLines = append(textLines, l.text)
		}
	}
	if pdfEnvBool("UAPCLAW_PDF_SANITIZE_TEXT", true) {
		textLines = sanitizePageLines(textLines)
	}
	if pdfEnvBool("UAPCLAW_PDF_STRIP_CHART_DEBRIS", true) {
		textLines = stripNoisePageLines(textLines)
	}

	// 词重排：按最终行序收集词（词中心落行 y 带内、x 行区间内）+ offset 重算
	// （清理删行不改相对序——全局前向游标按阅读序对齐，见 recomputeWordOffsets）
	orderedWords := reorderWords(words, lines)
	text := strings.Join(textLines, "\n")
	orderedWords = recomputeWordOffsets(orderedWords, text)
	return text, orderedWords, true
}

// qualityLinesFromSpans span 聚合 → 分栏排序后的行。
// 31.5m：XY-cut 在 **span interval** 上递归（WeKnora 用字符级 interval——
// 跨栏视觉行的字符区间在列间隙处天然断开，span 同理；行级合并会掩盖间隙）。
func qualityLinesFromSpans(spans []gomupdf.Span, pageW float64) []qline {
	if len(spans) == 0 {
		return nil
	}
	items := make([]spanItem, 0, len(spans))
	for _, sp := range spans {
		items = append(items, spanItem{sp: sp, ycen: sp.BBox.CenterY()})
	}
	if pdfEnvBool("UAPCLAW_PDF_LAYOUT_ORDERING", true) && pageW > 0 {
		groups := xySplitSpans(items, pageW, 0)
		var out []qline
		for _, g := range groups {
			out = append(out, groupToLines(g)...)
		}
		return out
	}
	return groupToLines(items)
}

// newQlineFromSpans 单行聚合（x 排序 + 拼接 + 最大字号）
func newQlineFromSpans(items []spanItem) qline {
	sorted := append([]spanItem{}, items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].sp.BBox.X < sorted[j].sp.BBox.X })
	// 31.5p：span 间隙空格插入（WeKnora WORD_GAP_WIDTH_RATIO 0.4 对齐——
	// 无空格字形的 PDF（arXiv 双栏等）span 间会被直接粘连成 "willbe"；
	// span 间隙 > 0.4×中位 span 高即插空格。行内 char 级 gap 需要 advance
	// box（RawDict 无），偏差 spec §21 登记）
	widths := make([]float64, 0, len(sorted))
	for _, it := range sorted {
		if w := it.sp.BBox.W; w > 0 {
			widths = append(widths, w)
		}
	}
	gapThresh := medianOf(widths) * pdfWordGapWidthRatio()
	var b strings.Builder
	l := qline{x0: sorted[0].sp.BBox.X}
	for i, it := range sorted {
		if i > 0 {
			l.x0 = math.Min(l.x0, it.sp.BBox.X)
			prev := sorted[i-1]
			if gap := it.sp.BBox.X - prev.sp.BBox.X1(); gap > gapThresh {
				b.WriteByte(' ')
			}
		}
		b.WriteString(it.sp.Text)
		l.x1 = math.Max(l.x1, it.sp.BBox.X1())
		l.y0 = math.Min(l.y0, it.sp.BBox.Y)
		l.y1 = math.Max(l.y1, it.sp.BBox.Y1())
		if it.sp.FontSize > l.size {
			l.size = it.sp.FontSize
		}
	}
	l.text = strings.TrimSpace(b.String())
	return l
}

// xySplitSpans span 递归 XY-cut（_split_columns :865-879 span 版）：全高干净
// 间隙 → 按 x 中心分左右递归；无间隙 → 单列
func xySplitSpans(items []spanItem, pageW float64, depth int) [][]spanItem {
	if depth >= pdfXYCutMaxDepth || len(items) < 2 {
		return [][]spanItem{items}
	}
	scale := medianOf(spanHeights(items))
	if scale <= 0 {
		return [][]spanItem{items}
	}
	minGap := math.Max(scale*pdfMinGapGlyphScale, pageW*pdfMinGapWidthFrac)
	iv := make([]spanInterval, 0, len(items))
	for _, it := range items {
		iv = append(iv, spanInterval{it.sp.BBox.X, it.sp.BBox.X1()})
	}
	if cut, ok := findSplit(iv, minGap); ok {
		var left, right []spanItem
		for _, it := range items {
			if (it.sp.BBox.X+it.sp.BBox.X1())/2 < cut {
				left = append(left, it)
			} else {
				right = append(right, it)
			}
		}
		if len(left) > 0 && len(right) > 0 {
			out := xySplitSpans(left, pageW, depth+1)
			return append(out, xySplitSpans(right, pageW, depth+1)...)
		}
	}
	return [][]spanItem{items}
}

// spanHeights span 高度列表
func spanHeights(items []spanItem) []float64 {
	hs := make([]float64, 0, len(items))
	for _, it := range items {
		if h := it.sp.BBox.H; h > 0 {
			hs = append(hs, h)
		}
	}
	return hs
}

// groupToLines 单列 span → y 聚合行（列内行序自上而下；容差 = 中位高 × 0.6）
func groupToLines(items []spanItem) []qline {
	if len(items) == 0 {
		return nil
	}
	sorted := append([]spanItem{}, items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ycen < sorted[j].ycen })
	tol := medianOf(spanHeights(sorted)) * 0.6
	if tol <= 0 {
		tol = 1
	}
	var out []qline
	cur := []spanItem{}
	curY := sorted[0].ycen
	flush := func() {
		if len(cur) > 0 {
			out = append(out, newQlineFromSpans(cur))
		}
		cur = cur[:0]
	}
	for _, it := range sorted {
		if len(cur) > 0 && math.Abs(it.ycen-curY) > tol {
			flush()
		}
		if len(cur) == 0 {
			curY = it.ycen
		}
		cur = append(cur, it)
	}
	flush()
	return out
}

// spanXExtent 全部 span 的 x 覆盖（页面宽近似）
func spanXExtent(spans []gomupdf.Span) float64 {
	var maxX float64
	for _, sp := range spans {
		maxX = math.Max(maxX, sp.BBox.X1())
	}
	return maxX
}

// medianOf 中位数（空集 0）
func medianOf(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]float64{}, vals...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/2]
}

// ──────────────────────────── XY-cut 分栏（:846-944） ────────────────────────────

// findSplit 全高干净间隙扫掠（_find_split :846-862）
func findSplit(iv []spanInterval, minGap float64) (float64, bool) {
	sorted := append([]spanInterval{}, iv...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].x0 < sorted[j].x0 })
	bestGap, bestCut := 0.0, 0.0
	for i := 0; i+1 < len(sorted); i++ {
		gap := sorted[i+1].x0 - sorted[i].x1
		if gap >= minGap && gap > bestGap {
			bestGap = gap
			bestCut = sorted[i].x1 + gap/2
		}
	}
	if bestGap > 0 {
		return bestCut, true
	}
	return 0, false
}

// lineHeights 行高列表
func lineHeights(lines []qline) []float64 {
	hs := make([]float64, 0, len(lines))
	for _, l := range lines {
		if h := l.y1 - l.y0; h > 0 {
			hs = append(hs, h)
		}
	}
	return hs
}

// filterReadingColumns artifact 列剔除（_filter_reading_columns :920-944 简化
// 保真：artifact/竖排水印剔除 + 全噪音保底最宽列；numeric table_pair 特例

// ──────────────────────────── 标题提升（:1164-1198） ────────────────────────────

// promoteHeadings 字号 → md 标题级别（就地写 l.heading）
func promoteHeadings(lines []qline) {
	heights := lineHeights(lines)
	body := medianOf(heights)
	if body <= 0 {
		return
	}
	minChars := pdfEnvInt("UAPCLAW_PDF_MIN_HEADING_LINE_CHARS", 8)
	promoted := 0
	for i := range lines {
		l := &lines[i]
		r := l.size / medianSpanSize(lines)
		if len([]rune(l.text)) > pdfHeadingMaxChars || len([]rune(l.text)) < minChars {
			continue
		}
		// 31.5w：arXiv 横幅水印不提升为标题（大字号陷阱，检索对拍实证）
		if pdfArxivBannerRe.MatchString(strings.TrimSpace(l.text)) {
			continue
		}
		if endsWithSentencePunct(l.text) {
			continue
		}
		// 2026-12-12 对齐 WeKnora anydoc PDF 形态（heading_tail 双侧审计：
		// WK pdf 672 块仅 3 个标题行、heading_tail=0；我们 64 个标题行导致
		// heading 切分层启用、块尾标题切断 13+4）。仅保留 H1 级提升（论文
		// 主标题），H2/H3 中标题不再提升为 md 标题（正文字号接近时误判率
		// 高且改变切分层口径）。偏离 Python :1175-1185 的 H2/H3 提升分支
		// （已登记偏差，回收条件=上游对齐 anydoc 口径）。
		if r >= pdfHeadingRatioH1 {
			l.heading = 1
		}
		if l.heading > 0 {
			promoted++
		}
	}
	// 噪音阻尼：>40% 行获级 → 全部重置（:1190-1193）
	if len(lines) > 0 && float64(promoted)/float64(len(lines)) > pdfHeadingNoiseFrac {
		for i := range lines {
			lines[i].heading = 0
		}
	}
}

// medianSpanSize 行字号中位数（body 的字号口径；WeKnora 用行高代理，
// Go Spans 直接有 FontSize——更直接的同语义实现，spec 登记为等价近似）
func medianSpanSize(lines []qline) float64 {
	sizes := make([]float64, 0, len(lines))
	for _, l := range lines {
		if l.size > 0 {
			sizes = append(sizes, l.size)
		}
	}
	return medianOf(sizes)
}

// endsWithSentencePunct 句末标点结尾拒绝（:1179-1180）
func endsWithSentencePunct(text string) bool {
	t := strings.TrimRight(text, " \t")
	if t == "" {
		return false
	}
	return strings.ContainsRune(pdfSentencePunctSuffixes, []rune(t)[len([]rune(t))-1])
}

// ──────────────────────────── 清理族（:240-435） ────────────────────────────

// sanitizePageLines U+FFFE/软连字符清洗（_sanitize_pdf_text :240-246）
func sanitizePageLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = pdfArtifactJoinRe.ReplaceAllString(l, "$1$2")
		l = pdfArtifactRe.ReplaceAllString(l, "")
		out = append(out, l)
	}
	return out
}

// injectFigureMarkdownBeforeCaptionsText 图标记注入页文本（WeKnora
// _inject_figure_markdown_before_captions :620-639 一比一——按 FigureItems
// 顺序，页文本中首个未标记的图注行前插 `![fname](ref_path)\n\n`）
func injectFigureMarkdownBeforeCaptionsText(pageText string, items []imageDocItem) string {
	if len(items) == 0 || pageText == "" {
		return pageText
	}
	lines := strings.Split(pageText, "\n")
	clipIdx := 0
	for i, ln := range lines {
		if clipIdx >= len(items) {
			break
		}
		if !pdfFigureCaptionRe.MatchString(ln) {
			continue
		}
		if i > 0 && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "![") {
			continue
		}
		refPath := items[clipIdx].Path
		fname := refPath[strings.LastIndex(refPath, "/")+1:]
		lines[i] = fmt.Sprintf("![%s](%s)\n\n%s", fname, refPath, ln)
		clipIdx++
	}
	return strings.Join(lines, "\n")
}

// stripNoisePageLines arXiv/页码条 + 图注上方行 + 图表碎屑（:329-397 复刻，
// 顺序对齐 _postprocess_pdf_text）
func stripNoisePageLines(lines []string) []string {
	lines = stripArxivAndPageNumLines(lines)
	lines = stripLinesAboveFigureCaptions(lines)
	lines = stripChartTextDebris(lines)
	return lines
}

// stripArxivAndPageNumLines（:329-343）
func stripArxivAndPageNumLines(lines []string) []string {
	nonEmptyIdx := func(src []string) []int {
		idx := make([]int, 0)
		for i, l := range src {
			if strings.TrimSpace(l) != "" {
				idx = append(idx, i)
			}
		}
		return idx
	}
	edgeSet := func(src []string) map[int]bool {
		ne := nonEmptyIdx(src)
		edge := map[int]bool{}
		if len(ne) > 0 {
			edge[ne[0]] = true
			edge[ne[len(ne)-1]] = true
		}
		return edge
	}
	edges := edgeSet(lines)
	out := make([]string, 0, len(lines))
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if pdfArxivLineRe.MatchString(t) {
			continue
		}
		// 31.5w：arXiv 页首横幅水印（"[cs.CL] 2 Aug 2023"——大字号会触发标题
		// 提升并前缀进每个 chunk，检索对拍实证污染嵌入/相似度；spec §28）
		if pdfArxivBannerRe.MatchString(t) {
			continue
		}
		if pdfPageNumOnlyRe.MatchString(t) {
			// _is_probable_page_num_line（:297-326）：边缘 + 邻近含
			// page/p. N/N of N 语境，或邻接 arXiv 行
			nearCtx := false
			for d := -2; d <= 2; d++ {
				j := i + d
				if j < 0 || j >= len(lines) || j == i {
					continue
				}
				if pdfPageNumCtxRe.MatchString(lines[j]) {
					nearCtx = true
				}
				if pdfArxivLineRe.MatchString(strings.TrimSpace(lines[j])) {
					nearCtx = true
				}
			}
			if (edges[i] && nearCtx) || nearCtx {
				// 相邻 arXiv 行本身即语境（:326 邻接 arXiv 判定）
				if nearCtx {
					continue
				}
			}
		}
		l = pdfArxivInlineRe.ReplaceAllString(l, "")
		out = append(out, l)
	}
	return out
}

// stripLinesAboveFigureCaptions（:346-362）
func stripLinesAboveFigureCaptions(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if pdfFigureCaptionRe.MatchString(l) {
			for len(out) > 0 && isFigureInteriorLine(out[len(out)-1]) {
				// numeric table 保护：表格可以合法地在 caption 前结束
				if tailLooksLikeNumericTable(append(append([]string{}, out[:len(out)-1]...), l)) {
					break
				}
				out = out[:len(out)-1]
			}
		}
		out = append(out, l)
	}
	return out
}

// stripChartTextDebris（:263-294）
func stripChartTextDebris(lines []string) []string {
	isDebris := func(l string) bool {
		t := strings.TrimSpace(l)
		if t == "" {
			return true // 空白行参与连续段
		}
		if pdfChartDebrisLineRe.MatchString(t) {
			return true
		}
		if pdfTickLabelRunRe.MatchString(t) && strings.Count(t, "0")+
			strings.Count(t, "1")+strings.Count(t, "2")+strings.Count(t, "3")+
			strings.Count(t, "4")+strings.Count(t, "5")+strings.Count(t, "6")+
			strings.Count(t, "7")+strings.Count(t, "8")+strings.Count(t, "9") >= 3 {
			return true
		}
		return false
	}
	hasChartContext := func(src []string, i int) bool {
		for d := -1; d <= 1; d++ {
			j := i + d
			if j >= 0 && j < len(src) && pdfChartContextRe.MatchString(src[j]) {
				return true
			}
		}
		return false
	}
	out := append([]string{}, lines...)
	i := 0
	for i < len(out) {
		if !isDebris(out[i]) {
			i++
			continue
		}
		j := i
		for j < len(out) && isDebris(out[j]) {
			j++
		}
		// 连续段 ≥3 + chart context + 尾部非 numeric table → 删
		if j-i >= 3 && hasChartContext(out, i) && !tailLooksLikeNumericTable(out[i-1:min2(j+1, len(out))]) {
			out = append(out[:i], out[j:]...)
			continue
		}
		i = j
	}
	return out
}

// min2 min（避免 go1.21 前 min 内建依赖——仓库 go1.26 有内建，直接用 min）
func min2(a, b int) int { return min(a, b) }

// isFigureInteriorLine 图注上方短行（_is_figure_interior_line :407-425）。
// 负向：正文行（≥48 字符且 ≥8 词）不剔；句末长句（≥15 字符且句末标点）不剔。
// 正向：<7 词 且 ≤40 字符。
func isFigureInteriorLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	runes := []rune(t)
	words := strings.Fields(t)
	if len(runes) >= 48 && len(words) >= 8 {
		return false
	}
	if len(runes) >= 15 && endsWithSentencePunct(t) {
		return false
	}
	return len(words) < 7 && len(runes) <= 40
}

// tailLooksLikeNumericTable 尾部数字表保护（_tail_looks_like_numeric_table
// :365-397 简化保真：连续 numeric-row 结构 + 字母表头数值列）
func tailLooksLikeNumericTable(lines []string) bool {
	nonEmpty := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			nonEmpty = append(nonEmpty, l)
		}
	}
	if len(nonEmpty) < 2 {
		return false
	}
	if len(nonEmpty) > 10 {
		nonEmpty = nonEmpty[len(nonEmpty)-10:]
	}
	numericRows := 0
	for _, l := range nonEmpty {
		if pdfNumericRowRe.MatchString(l) {
			numericRows++
		}
	}
	return numericRows >= 2
}

// ──────────────────────────── 词重排与 offset（侧car一致性） ────────────────────────────

// maxReorderLineBand 参与词重排匹配的最大行 y 带高（pt）。竖排横幅/水印行
// （31.5w：arXiv 竖排水印 y 跨全页）y 带远超此值——若参与匹配，会把 x 带内
// 散布全页的无关词（左缘公式片段等）收进同一组，词序前移打乱阅读序，全局
// 游标 offset 对齐雪崩（真实 arXiv PDF 实证 396 词仅剩 10 存活）。超带行自身
// 的词落入未匹配尾段，被清理文本删除后由 recomputeWordOffsets 剔除。
const maxReorderLineBand = 72.0

// reorderWords 词按质量行序重排（词中心落行 y 带 + x 行区间内）；未落入任何
// 行的词（噪音行被清理/超带行）尾段追加，由 recomputeWordOffsets 按文本对齐
// 剔除——保「词文本 ⊆ 页文本」不变式。
func reorderWords(words []sourceloc.PageWord, lines []qline) []sourceloc.PageWord {
	if len(lines) == 0 || len(words) == 0 {
		return words
	}
	consumed := make([]bool, len(words))
	out := make([]sourceloc.PageWord, 0, len(words))
	for _, l := range lines {
		if l.y1-l.y0 > maxReorderLineBand {
			continue // 超带行（竖排横幅/水印）不参与匹配
		}
		// 行内按 x 排序消费（保持阅读序）
		type cand struct {
			i int
			x float64
		}
		var row []cand
		for i, w := range words {
			if consumed[i] || w.Text == "" {
				continue
			}
			ycen := (w.BBox[1] + w.BBox[3]) / 2
			xcen := (w.BBox[0] + w.BBox[2]) / 2
			if ycen >= l.y0-0.5 && ycen <= l.y1+0.5 && xcen >= l.x0-1 && xcen <= l.x1+1 {
				row = append(row, cand{i: i, x: xcen})
			}
		}
		sort.Slice(row, func(a, b int) bool { return row[a].x < row[b].x })
		for _, c := range row {
			consumed[c.i] = true
			out = append(out, words[c.i])
		}
	}
	// 未匹配词（分栏容差外/超带行）：按原序追加（对齐 WeKnora 保底——正文
	// 不丢词；recomputeWordOffsets 按文本对齐剔除被清理词）
	for i, w := range words {
		if !consumed[i] {
			out = append(out, w)
		}
	}
	return out
}

// recomputeWordOffsets 清理后重算词的全文区间。
// 对齐策略两层：①全局前向游标（阅读序主对齐，清理只删不改序故相对序保持）；
// ②失败词回退「全文最近出现位置」——XY-cut 分栏排序下词序与文本序存在局部
// 交错（真实 arXiv PDF 实证：页脚作者块与摘要交错，纯游标对齐 396 词仅 47
// 存活），词锚只用于 chunk 区间求交、无单调性要求，就近回退保词不误删；
// 全文无出现的词（被清理删除的横幅/页码/碎屑）剔除——保「词文本 ⊆ 页文本」
// 不变式。
func recomputeWordOffsets(words []sourceloc.PageWord, text string) []sourceloc.PageWord {
	out := make([]sourceloc.PageWord, 0, len(words))
	cursor := 0
	for _, w := range words {
		if w.Text == "" || len(text) == 0 {
			continue
		}
		if cursor < len(text) {
			if rel := strings.Index(text[cursor:], w.Text); rel >= 0 {
				w.ByteStart = cursor + rel
				w.ByteEnd = w.ByteStart + len(w.Text)
				cursor = w.ByteEnd
				out = append(out, w)
				continue
			}
		}
		// 回退：全文最近出现（多处出现取离游标最近者）
		bestStart := -1
		bestDist := 1 << 30
		for start := 0; start < len(text); {
			idx := strings.Index(text[start:], w.Text)
			if idx < 0 {
				break
			}
			at := start + idx
			d := at - cursor
			if d < 0 {
				d = -d
			}
			if d < bestDist {
				bestDist, bestStart = d, at
			}
			start = at + 1
		}
		if bestStart < 0 {
			continue
		}
		w.ByteStart = bestStart
		w.ByteEnd = bestStart + len(w.Text)
		out = append(out, w)
	}
	return out
}

// ──────────────────────────── 矢量图裁剪渲染（:471-709 精选） ────────────────────────────

// extractVectorFigureItems 图注驱动矢量图区域 → 渲染 JPEG → 归档 → image 文档
// 条目（WeKnora _extract_vector_figure_clips :640-709 + _inject_figure_markdown
// :619-637 的 31.5l 化——不内联正文，产独立 image 文档）。
func extractVectorFigureItems(page *gomupdf.Page, lines []qline, pageNo int,
	baseDir, filename string) []imageDocItem {
	if !pdfEnvBool("UAPCLAW_PDF_RENDER_VECTOR_FIGURES", true) {
		return nil
	}
	var items []imageDocItem
	figIdx := 0
	// 31.5y：caption 定位用 span 级 bbox（图内词表文字会与图注行聚成巨行——
	// 行 bbox y 跨全页致渲染区域失效产空白图，对拍实证；span 高度正常且匹配
	// Figure N 的 span 才是干净 caption 锚点，WeKnora 行级 bbox 同语义）
	spanCaptions := captionSpansFromPage(page)
	usedSpan := 0
	for _, l := range lines {
		if !pdfFigureCaptionRe.MatchString(l.text) {
			continue
		}
		var capTop float64
		var capX0, capX1 float64
		if usedSpan < len(spanCaptions) {
			sc := spanCaptions[usedSpan]
			usedSpan++
			capTop, capX0, capX1 = sc.y0, sc.x0, sc.x1
		} else {
			capTop, capX0, capX1 = l.y0, l.x0, l.x1
		}
		maxH := pdfEnvFloat("UAPCLAW_PDF_MAX_FIGURE_HEIGHT_RATIO", pdfMaxFigureHeightRatio) * pageHeightOf(lines)
		// span 锚定区域：caption span 上方矩形（宽=span 水平范围）
		region := struct{ x0, x1, y0, y1 float64 }{capX0, capX1, capTop - maxH, capTop}
		h := region.y1 - region.y0
		// 6% 边距外扩（_expand_chart_bbox :491-500）
		mx := (region.x1 - region.x0) * pdfChartBBoxExpandFrac
		my := h * pdfChartBBoxExpandFrac
		clip := geometry.NewRect(region.x0-mx, region.y0-my, region.x1+mx, region.y1+my)
		png, err := renderPageClip(page, clip)
		if err != nil {
			logger.Warn(logComponent).Int("page", pageNo).Err(err).
				Msg("vector figure clip render failed")
			continue
		}
		path, err := archivePageFigure(baseDir, filename, pageNo, figIdx, png)
		if err != nil {
			continue
		}
		items = append(items, imageDocItem{
			Kind:   ImageSourceCaption,
			Text:   strings.TrimSpace(l.text),
			Path:   path,
			PageNo: pageNo,
		})
		figIdx++
	}
	return items
}

// captionSpanItem caption span 锚点（y0 顶、x0/x1 水平范围）
type captionSpanItem struct{ y0, x0, x1 float64 }

// captionSpansFromPage 从页 spans 提取干净的 Figure caption 锚点（31.5y——
// span 高度 <0.1 页高即正常单行；图内词表文字与图注聚成的巨行不采用）
func captionSpansFromPage(page *gomupdf.Page) []captionSpanItem {
	spans, err := page.Spans()
	if err != nil || len(spans) == 0 {
		return nil
	}
	var pageH float64
	for _, sp := range spans {
		pageH = math.Max(pageH, sp.BBox.Y1())
	}
	if pageH <= 0 {
		pageH = 842
	}
	out := make([]captionSpanItem, 0, 4)
	for _, sp := range spans {
		h := sp.BBox.Y1() - sp.BBox.Y
		if h <= 0 || h > pageH*0.1 {
			continue
		}
		if !pdfFigureCaptionRe.MatchString(sp.Text) {
			continue
		}
		out = append(out, captionSpanItem{y0: sp.BBox.Y, x0: sp.BBox.X, x1: sp.BBox.X1()})
	}
	return out
}

// pageHeightOf 页高近似（行 y 覆盖范围）
func pageHeightOf(lines []qline) float64 {
	if len(lines) == 0 {
		return 842
	}
	y0, y1 := math.MaxFloat64, 0.0
	for _, l := range lines {
		y0 = math.Min(y0, l.y0)
		y1 = math.Max(y1, l.y1)
	}
	if y1 <= y0 {
		return 842
	}
	return y1 - y0
}

// figureRegionAbove caption 上方矩形（_bbox_above_caption :575-607 对齐：
// 上探 maxH，水平扩展吞并区内 interior/debris 行；无吞并行时以 caption 行
// 水平范围 + 最小高度（0.08 页高）兜底——WK 有 caption 即渲染，同口径）
func figureRegionAbove(lines []qline, capIdx int, capTop, maxH float64) (r struct{ x0, x1, y0, y1 float64 }) {
	minH := pdfMinFigureHeightRatio * pageHeightOf(lines)
	r.x0, r.x1 = math.MaxFloat64, 0
	r.y0, r.y1 = capTop-maxH, capTop
	for i := capIdx - 1; i >= 0; i-- {
		l := lines[i]
		if l.y1 > capTop || l.y0 < capTop-maxH {
			continue // 不在候选带内
		}
		if isFigureInteriorLine(l.text) || isChartDebrisText(l.text) {
			r.x0 = math.Min(r.x0, l.x0)
			r.x1 = math.Max(r.x1, l.x1)
			r.y0 = math.Min(r.y0, l.y0)
		}
	}
	if r.x1 <= r.x0 {
		// 无吞并行：以 caption 行水平范围为基准 + 默认高度（capTop-minH）
		r.x0, r.x1 = lines[capIdx].x0, lines[capIdx].x1
		r.y0 = capTop - math.Max(minH, maxH*0.2)
	}
	if r.y1-r.y0 < minH {
		r.y0 = capTop - minH
	}
	return r
}

// isChartDebrisText 单行碎屑判定（:249-260）
func isChartDebrisText(t string) bool {
	t = strings.TrimSpace(t)
	if t == "" {
		return false
	}
	// 31.5w：arXiv 页首横幅水印（"[cs.CL] 2 Aug 2023" 形态）——检索对拍实证
	// 污染链：大字号 → 标题提升 → 前缀进每个 chunk → 嵌入/相似度被污染
	// （WeKnora plain 路径无标题提升故未暴露；spec §21/§28）
	if pdfArxivBannerRe.MatchString(t) {
		return true
	}
	if pdfChartDebrisLineRe.MatchString(t) {
		return true
	}
	if pdfTickLabelRunRe.MatchString(t) && digitCount(t) >= 3 {
		return true
	}
	return false
}

// pdfArxivBannerRe arXiv 页首横幅水印行（"[cs.CL] 2 Aug 2023" 及变体）
var pdfArxivBannerRe = regexp.MustCompile(`^#{0,6}[[:space:]]*\[\w+\.\w+\][[:space:]]+\d{1,2}[[:space:]]+[A-Za-z]+[[:space:]]+\d{4}[[:space:]]*$`)

// digitCount 数字字符计数
func digitCount(s string) int {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}

// renderPageClip 区域渲染 JPEG（_render_page_clip_jpeg :503-520 对齐：
// DPI 200 / JPEG 85 / max_edge 2000）
func renderPageClip(page *gomupdf.Page, clip geometry.Rect) ([]byte, error) {
	pm, err := page.Pixmap(gomupdf.PixmapOptions{
		Zoom: pdfEnvFloat("UAPCLAW_PDF_RENDER_DPI", 200) / 72,
		Clip: &clip,
	})
	if err != nil {
		return nil, err
	}
	img, err := pm.Image()
	if err != nil {
		return nil, err
	}
	return encodeJPEGClamped(img, pdfEnvInt("UAPCLAW_PDF_JPEG_QUALITY", pdfRenderJPEGQuality), pdfRenderMaxEdge)
}

// archivePageFigure 归档渲染图（{baseDir}/images/{filename}__page_{N}_fig_{i}.jpg）
func archivePageFigure(baseDir, filename string, pageNo, figIdx int, jpeg []byte) (string, error) {
	imageDir := joinImageDir(baseDir)
	full := fmt.Sprintf("%s__page_%d_fig_%d.jpg", filename, pageNo, figIdx)
	return writeFileToDir(imageDir, full, jpeg)
}
