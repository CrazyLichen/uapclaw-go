// Package chunker——heading_splitter.go 实现 Tier 1：Markdown 标题感知切分。
// 标题结构良好的文档在标题边界处切开，每个块前置一个由生效标题上下文
// 组成的面包屑（如 "# Chapter 1\n## Section 1.2"）。
package chunking

import (
	"strings"
	"unicode/utf8"
)

// headingBoundary 标记一个章节的起点。第一个边界位于 rune 偏移 0
// （覆盖首个标题之前的所有前置内容），后续边界位于层级 <= primaryLevel
// 的标题处。
type headingBoundary struct {
	runeStart int
	line      string // 原始标题行；此边界为首边界时为 ""
}

// sectionBreadcrumb 把一个 rune 偏移与自该偏移起生效的面包屑配对。
type sectionBreadcrumb struct {
	runeStart  int
	breadcrumb string
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// init 把本实现接入策略解析器。
func init() {
	splitByHeadings = splitByHeadingsImpl
}

// splitByHeadingsImpl 是 Tier-1 实现。文档没有可用的标题结构、或按标题
// 切分也只会产出单一章节时，回退到旧版切分器。
//
// profile 可能为 nil；此时按需计算。策略解析器已运行过画像时
// （auto 策略），同一份画像会透传到这里，避免整篇文档重扫。
// lastLineOf 取文本最后一个非空行（块尾标题判定用）。
func lastLineOf(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return lines[i]
		}
	}
	return ""
}

// splitByHeadingsImpl 按文档主标题层级切分文本，无标题时退回普通文本切分。
func splitByHeadingsImpl(text string, cfg SplitterConfig, profile *DocProfile) []Chunk {
	if text == "" {
		return nil
	}
	if profile == nil {
		profile = ProfileDocument(text)
	}
	primaryLevel := profile.DominantHeadingLevel()
	if primaryLevel == 0 {
		return SplitText(text, cfg)
	}

	bounds := findHeadingBoundaries(text, primaryLevel)
	if len(bounds) <= 1 {
		return SplitText(text, cfg)
	}

	runes := []rune(text)
	hierarchy := NewHeadingHierarchy()

	// 预遍历所有标题（不只是主层级），使层级状态反映每个章节起点处
	// 完整的嵌套上下文。只在章节边界处快照面包屑；章节内部更深的子标题
	// 会更新层级状态但不改变块的面包屑（同一章节内的块共享一个面包屑）。
	var out []Chunk
	seq := 0

	for i, b := range bounds {
		endRune := len(runes)
		if i+1 < len(bounds) {
			endRune = bounds[i+1].runeStart
		}
		if b.line != "" {
			hierarchy.Observe(b.line)
		}
		// 捕获本主边界与下一主边界之间出现的子标题，让层级状态对后续章节
		// 保持同步。刻意放在观察章节标题之后，使面包屑反映章节起始标题。
		breadcrumb := hierarchy.BreadcrumbWithHashes()
		sectionStart := *hierarchy
		observeSubHeadings(runes[b.runeStart:endRune], primaryLevel, hierarchy)

		sectionRunes := runes[b.runeStart:endRune]
		sectionContent := string(sectionRunes)
		secLen := len(sectionRunes)
		if secLen == 0 {
			continue
		}

		bcLen := utf8.RuneCountInString(breadcrumb)
		// 单块章节：原样产出，面包屑单独携带。
		// 面包屑经 Chunk.ContextHeader（而非 Content）传递，
		// 保住文档重建所依赖的 End-Start == len(Content) 不变量
		// （knowledge.go:2278+）。
		if bcLen+2+secLen <= cfg.ChunkSize {
			out = append(out, Chunk{
				Content:       sectionContent,
				ContextHeader: breadcrumb,
				Seq:           seq,
				Start:         b.runeStart,
				End:           endRune,
			})
			seq++
			continue
		}

		// 章节过大：交给旧版切分器做内部分段。这里不收缩内部 ChunkSize
		// 预算，因为面包屑已不计入 Content 大小。每个子块的面包屑反映
		// 其起始处最深生效的标题，长章节内的深层 `###`/`####` 子标题
		// 不会塌缩成章节级标题。
		subBreadcrumbs := sectionBreadcrumbs(sectionRunes, primaryLevel, sectionStart)
		subChunks := SplitText(sectionContent, cfg)
		// 2026-12-12 块尾标题切断修复（真实文档双侧审计：块尾=标题行、正文
		// 被推入下一块——pack 溢出点落在标题行后）。块尾行是标题时把该标题
		// 行移交给下一 sub-chunk 开头（offset 同步平移），标题永远与其正文
		// 同块。对齐方向：WK 同现象 5 处、我们收敛至 0（检索形态优于 WK）。
		for i := 0; i < len(subChunks); i++ {
			if i+1 >= len(subChunks) {
				break // 末块尾部标题无后继可移交（文档末尾标题属正常）
			}
			t := strings.TrimRight(subChunks[i].Content, "\n")
			if !strings.HasPrefix(lastLineOf(t), "#") {
				continue
			}
			// 标题行 = 尾行整行（含行首缩进）；Start/End 平移交接
			li := strings.LastIndex(subChunks[i].Content, lastLineOf(t))
			if li < 0 {
				continue
			}
			headLine := subChunks[i].Content[li:]
			subChunks[i].Content = subChunks[i].Content[:li]
			subChunks[i].End = subChunks[i].Start + li
			subChunks[i+1].Content = headLine + subChunks[i+1].Content
			subChunks[i+1].Start = subChunks[i].End
		}
		for _, sub := range subChunks {
			out = append(out, Chunk{
				Content:       sub.Content,
				ContextHeader: breadcrumbAtOffset(subBreadcrumbs, sub.Start, breadcrumb),
				Seq:           seq,
				Start:         b.runeStart + sub.Start,
				End:           b.runeStart + sub.End,
			})
			seq++
		}
	}

	return coalesceTinyChunks(out, cfg.ChunkSize)
}

// coalesceTinyChunks 在共享标题上下文下合并相邻的小块，避免主章节普遍偏短
// 的文档（FAQ、安装日志、变更清单）触发校验器的"碎块过多"规则而一路回退
// 到 legacy。合并后的面包屑取两输入共享的行前缀；由于 heading_splitter
// 会把标题行放进每个章节的 Content，原子标题仍可见。
//
// 安全性：
//   - 只在 cur.End == next.Start 时合并。这样保住文档重建依赖的
//     End-Start == len([]rune(Content)) 不变量，也自然跳过可能因
//     ChunkOverlap 而重叠的 legacy 子块。
//   - 累积块达到合并目标（≈ ChunkSize/2）后停止累积，
//     避免把块打包到超出校验器认可的范围。
func coalesceTinyChunks(in []Chunk, chunkSize int) []Chunk {
	if len(in) <= 1 || chunkSize <= 0 {
		return in
	}
	target := chunkSize / 2
	if target < 200 {
		target = 200
	}

	out := make([]Chunk, 0, len(in))
	cur := in[0]
	curLen := utf8.RuneCountInString(cur.Content)

	for i := 1; i < len(in); i++ {
		next := in[i]
		nextLen := utf8.RuneCountInString(next.Content)
		sharedHeader := commonHeadingPrefix(cur.ContextHeader, next.ContextHeader)
		// 相邻 + 仍偏小 + 不会突破大小预算 → 合并。
		if sharedHeader != "" && cur.End == next.Start && curLen < target && curLen+nextLen <= chunkSize {
			cur.Content += next.Content
			cur.ContextHeader = sharedHeader
			cur.End = next.End
			curLen += nextLen
			continue
		}
		out = append(out, cur)
		cur = next
		curLen = nextLen
	}
	out = append(out, cur)

	// 重新编号——下游代码（knowledge.go）要求 Seq 在返回切片上是
	// 0..N-1 的稠密区间。
	for i := range out {
		out[i].Seq = i
	}
	return out
}

// commonHeadingPrefix 返回两个面包屑字符串共享的最长按行对齐前缀。
// 标题层级以 "# Top\n## Section\n### Sub" 形式输出，逐行比较即可，
// 且避免破坏面包屑的半行截断。
func commonHeadingPrefix(a, b string) string {
	if a == b {
		return a
	}
	la := strings.Split(a, "\n")
	lb := strings.Split(b, "\n")
	n := len(la)
	if len(lb) < n {
		n = len(lb)
	}
	common := 0
	for i := 0; i < n; i++ {
		if la[i] != lb[i] {
			break
		}
		common = i + 1
	}
	if common == 0 {
		return ""
	}
	return strings.Join(la[:common], "\n")
}

// findHeadingBoundaries 返回偏移 0 处的一个边界，加上每个位于围栏代码块外、
// 层级 <= primaryLevel 的 Markdown 标题对应的边界。标题检测按行进行——
// 标题必须独占一整行才会被识别。
func findHeadingBoundaries(text string, primaryLevel int) []headingBoundary {
	runes := []rune(text)
	bounds := []headingBoundary{{runeStart: 0}}
	if len(runes) == 0 {
		return bounds
	}

	pos := 0
	var fence markdownFence
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if code, _ := fence.consume(line); !code {
			m := MarkdownHeadingPattern.FindStringSubmatch(line)
			if m != nil {
				level := len(m[1])
				if level >= 1 && level <= primaryLevel && pos > 0 {
					bounds = append(bounds, headingBoundary{
						runeStart: pos,
						line:      line,
					})
				}
				if level >= 1 && level <= primaryLevel && pos == 0 {
					// 首行即标题——替换首边界
					bounds[0].line = line
				}
			}
		}
		pos += utf8.RuneCountInString(line)
		if i < len(lines)-1 {
			pos++ // 补回 strings.Split 去掉的 \n
		}
	}
	return bounds
}

// observeSubHeadings 遍历章节内的行，把所有比 primaryLevel 更深的 Markdown
// 标题喂给层级状态。这样下一个主章节处的面包屑才能反映真实生效的标题栈。
func observeSubHeadings(runes []rune, primaryLevel int, h *HeadingHierarchy) {
	if len(runes) == 0 {
		return
	}
	text := string(runes)
	var fence markdownFence
	for _, line := range strings.Split(text, "\n") {
		if code, _ := fence.consume(line); code {
			continue
		}
		m := MarkdownHeadingPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		level := len(m[1])
		if level > primaryLevel {
			h.Observe(line)
		}
	}
}

// sectionBreadcrumbs 遍历章节内更深的子标题（层级 > primaryLevel），
// 记录每个子标题生效的 rune 偏移及其产生的面包屑。seed 是章节起点处的
// 层级状态（已含章节标题及其祖先）。返回切片按 runeStart 有序，且总以
// 偏移 0 处的 seed 面包屑开头——远离深层标题的子块也能解析到该标题的
// 路径而非章节标题。
func sectionBreadcrumbs(sectionRunes []rune, primaryLevel int, seed HeadingHierarchy) []sectionBreadcrumb {
	h := seed
	result := []sectionBreadcrumb{{runeStart: 0, breadcrumb: h.BreadcrumbWithHashes()}}
	pos := 0
	var fence markdownFence
	lines := strings.Split(string(sectionRunes), "\n")
	for i, line := range lines {
		if code, _ := fence.consume(line); !code {
			if m := MarkdownHeadingPattern.FindStringSubmatch(line); m != nil && len(m[1]) > primaryLevel {
				h.Observe(line)
				result = append(result, sectionBreadcrumb{
					runeStart:  pos,
					breadcrumb: h.BreadcrumbWithHashes(),
				})
			}
		}
		pos += utf8.RuneCountInString(line)
		if i < len(lines)-1 {
			pos++
		}
	}
	return result
}

// breadcrumbAtOffset 返回给定 rune 偏移处生效的面包屑——
// 即最后一个 runeStart <= offset 的条目。fallback 覆盖空切片场景
// （实践中不可达）。
func breadcrumbAtOffset(bcs []sectionBreadcrumb, offset int, fallback string) string {
	bc := fallback
	for _, e := range bcs {
		if e.runeStart > offset {
			break
		}
		bc = e.breadcrumb
	}
	return bc
}
