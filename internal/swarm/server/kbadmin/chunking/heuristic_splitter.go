// Package chunker——heuristic_splitter.go 实现 Tier 2：面向缺少规范 Markdown
// 标题、但含可识别结构线索的文档的边界驱动切分
// （分页符、编号小节、多语言章节标记、视觉分隔线、全大写章节标题、页脚）。
//
// 算法先找出所有候选边界位置，再做贪心装箱——把边界之间的块累积成块，
// 直到下一块会超出 cfg.ChunkSize。超过 ChunkSize 的块递归交给旧版切分器
// 做内部分段。
package chunking

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// boundary 标记文档中的一个候选切分点。
type boundary struct {
	runeStart int // 下一块应开始的 rune 偏移
	priority  int
}

// ──────────────────────────── 非导出函数 ────────────────────────────
func init() {
	splitByHeuristics = splitByHeuristicsImpl
}

// splitByHeuristicsImpl 是 Tier-2 实现。找不到启发式边界时回退旧版切分器。
//
// profile 目前未使用（本档位直接扫描边界），但保留参数使
// splitByHeadings / splitByHeuristics 签名一致——见 strategy.runTier。
func splitByHeuristicsImpl(text string, cfg SplitterConfig, _ *DocProfile) []Chunk {
	if text == "" {
		return nil
	}
	runes := []rune(text)
	totalRunes := len(runes)
	if totalRunes <= cfg.ChunkSize {
		return SplitText(text, cfg)
	}

	bounds := findHeuristicBoundaries(text, cfg.Languages)
	// 丢弃落在受保护区域（表格、围栏代码块、LaTeX 块等）内部的边界——
	// 在那里切分会破坏原子内容。落在受保护段边界上的边界保留，
	// 因为它们与保护区起点/终点对齐。
	if prot := protectedSpansRune(text, protectedSpans(text)); len(prot) > 0 {
		bounds = dropBoundsInsideSpans(bounds, prot)
	}
	if len(bounds) == 0 {
		return SplitText(text, cfg)
	}

	// 文档末尾追加哨兵边界，让装箱器能收尾。
	bounds = append(bounds, boundary{runeStart: totalRunes})
	// 偏移 0 处没有边界时补一个。
	if bounds[0].runeStart != 0 {
		bounds = append([]boundary{{runeStart: 0}}, bounds...)
	}

	// 贪心装箱。
	var out []Chunk
	seq := 0
	chunkStart := bounds[0].runeStart
	curEnd := chunkStart
	minChunkSize := cfg.ChunkSize / 4
	if minChunkSize < 50 {
		minChunkSize = 50
	}

	for i := 1; i < len(bounds); i++ {
		nextEnd := bounds[i].runeStart
		blockLen := nextEnd - curEnd

		if blockLen > cfg.ChunkSize {
			// 上一边界与本边界之间的块本身就大到任何块都装不下。
			// 先落盘当前累积，再用旧版切分器递归处理这个超大块。
			if curEnd-chunkStart > 0 {
				out = appendChunk(out, runes, chunkStart, curEnd, &seq)
				chunkStart = curEnd
			}
			out = appendOversizeBlock(out, runes, curEnd, nextEnd, cfg, &seq)
			curEnd = nextEnd
			chunkStart = nextEnd
			continue
		}

		// 加入本块是否会超预算？
		accumulated := nextEnd - chunkStart
		if accumulated > cfg.ChunkSize && curEnd-chunkStart >= minChunkSize {
			// 把累积内容落盘为一块，从 curEnd 重新开始。
			out = appendChunk(out, runes, chunkStart, curEnd, &seq)
			// 重叠起点对齐到最近的语义边界或换行，而不是在行中/词中切。
			chunkStart = applyOverlapAligned(runes, curEnd, cfg.ChunkOverlap, bounds)
		}
		curEnd = nextEnd
	}

	// 落盘剩余内容。
	if curEnd > chunkStart {
		out = appendChunk(out, runes, chunkStart, curEnd, &seq)
	}
	return out
}

// findHeuristicBoundaries 扫描文本并按升序返回边界位置。
// 同一偏移上优先级较低的重复边界被丢弃。
func findHeuristicBoundaries(text string, langs []string) []boundary {
	var bounds []boundary

	// 换页符——最强的单字符边界。
	for _, idx := range allRuneIndices(text, "\f") {
		bounds = append(bounds, boundary{runeStart: idx, priority: PrioFormFeed})
	}

	// 逐行模式只扫一遍文本，逐行处理。
	lines := strings.Split(text, "\n")
	chapterPatterns := ChapterPatternsForLangs(langs)
	pos := 0
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		} else if !inFence {
			runeStart := pos
			added := false
			for _, pat := range chapterPatterns {
				if pat.MatchString(line) {
					bounds = append(bounds, boundary{runeStart: runeStart, priority: PrioChapterMarker})
					added = true
					break
				}
			}
			if !added && NumberedSectionPattern.MatchString(line) {
				bounds = append(bounds, boundary{runeStart: runeStart, priority: PrioNumberedHead})
				added = true
			}
			if !added && AllCapsHeadingPattern.MatchString(line) {
				bounds = append(bounds, boundary{runeStart: runeStart, priority: PrioAllCapsHeading})
				added = true
			}
			if !added && VisualSeparatorPattern.MatchString(line) {
				bounds = append(bounds, boundary{runeStart: runeStart, priority: PrioVisualSep})
				added = true
			}
			if !added && PageFooterPattern.MatchString(line) {
				bounds = append(bounds, boundary{runeStart: runeStart, priority: PrioPageFooter})
			}
		}
		pos += utf8.RuneCountInString(line)
		if i < len(lines)-1 {
			pos++ // \n
		}
	}

	// 过多的连续空行（\n{3,}）。在连续段的*起点*匹配，以便干净地落入下一段。
	// 匹配结果有序且互不重叠。只累计自上一个匹配以来的字节量，
	// 而不是每段都重扫整个前缀。
	bytePos, runePos := 0, 0
	for _, idx := range ExcessiveBlanksPattern.FindAllStringIndex(text, -1) {
		runePos += utf8.RuneCountInString(text[bytePos:idx[1]])
		bytePos = idx[1]
		bounds = append(bounds, boundary{runeStart: runePos, priority: PrioBlankBlock})
	}

	if len(bounds) == 0 {
		return nil
	}

	// 按位置排序；丢弃近重复偏移，保留优先级最高者。
	sort.Slice(bounds, func(i, j int) bool {
		if bounds[i].runeStart != bounds[j].runeStart {
			return bounds[i].runeStart < bounds[j].runeStart
		}
		return bounds[i].priority > bounds[j].priority
	})
	deduped := bounds[:0]
	prev := -1
	for _, b := range bounds {
		if b.runeStart != prev {
			deduped = append(deduped, b)
			prev = b.runeStart
		}
	}
	return deduped
}

// dropBoundsInsideSpans 返回删除了严格落在任一（rune 偏移）受保护段内部的
// 条目后的边界集。位于段起点或终点的边界保留——它们与段边缘对齐，
// 不会切开受保护内容。spans 必须按 start 有序。
func dropBoundsInsideSpans(bounds []boundary, spans []span) []boundary {
	if len(spans) == 0 {
		return bounds
	}
	out := bounds[:0]
boundLoop:
	for _, b := range bounds {
		for _, s := range spans {
			if s.start >= b.runeStart {
				break // 剩余受保护段起点都在 b 之后——不可能包含 b
			}
			if b.runeStart < s.end {
				continue boundLoop
			}
		}
		out = append(out, b)
	}
	return out
}

// allRuneIndices 返回 needle 在 text 中每次出现处的 rune 偏移。
// 只用于换页符这类单 rune 的 needle。
func allRuneIndices(text, needle string) []int {
	var out []int
	if needle == "" {
		return out
	}
	pos := 0
	for _, r := range text {
		if string(r) == needle {
			out = append(out, pos)
		}
		pos++
	}
	return out
}

// appendChunk 把 runes[start:end] 切成 Chunk 并追加到 out。
// 纯空白切片跳过（边界聚集偶尔会产出）。存入的 Content 是原始切片——
// Start/End rune 偏移必须满足 utf8.RuneCountInString(Content) 以供下游
// 重建代码使用；向量化时的空白剥离在 Chunk.EmbeddingContent 中进行。
func appendChunk(out []Chunk, runes []rune, start, end int, seq *int) []Chunk {
	if end <= start {
		return out
	}
	raw := string(runes[start:end])
	if strings.TrimSpace(raw) == "" {
		return out
	}
	c := Chunk{Content: raw, Seq: *seq, Start: start, End: end}
	*seq++
	return append(out, c)
}

// appendOversizeBlock 递归切分一个本身超过 cfg.ChunkSize 的区域，
// 使用旧版切分器以继续遵守内部长度预算与受保护模式。
func appendOversizeBlock(out []Chunk, runes []rune, start, end int, cfg SplitterConfig, seq *int) []Chunk {
	if end <= start {
		return out
	}
	subText := string(runes[start:end])
	subs := SplitText(subText, cfg)
	for _, s := range subs {
		out = append(out, Chunk{
			Content: s.Content,
			Seq:     *seq,
			Start:   start + s.Start,
			End:     start + s.End,
		})
		*seq++
	}
	return out
}

// applyOverlapAligned 返回下一块应开始的 rune 偏移。目标是 `curEnd - overlap`，
// 但会对齐到之前最近的边界（2 倍 overlap 范围内）或上一个换行，
// 避免块从行中/词中开始。两者都不可用时才退回原始目标。
//
// curEnd 本身必是边界（装箱器在边界位置收尾），因此搜索时排除它——
// 选中它会得到零重叠，违背本函数的目的。
func applyOverlapAligned(runes []rune, curEnd, overlap int, bounds []boundary) int {
	if overlap <= 0 {
		return curEnd
	}
	target := curEnd - overlap
	if target < 0 {
		target = 0
	}
	// 允许的搜索窗口：[curEnd - 2*overlap, curEnd)
	windowStart := curEnd - 2*overlap
	if windowStart < 0 {
		windowStart = 0
	}

	// 优先选窗口内严格的语义边界。边界已排序；
	// curEnd 之前最后一个即是最近的候选；它在窗口之外时，更早的也都在外。
	idx := sort.Search(len(bounds), func(i int) bool { return bounds[i].runeStart >= curEnd }) - 1
	if idx >= 0 && bounds[idx].runeStart >= windowStart {
		return bounds[idx].runeStart
	}

	// 兜底：从 target 向前扫到上一个换行，但不越过 windowStart，
	// 保证 overlap 大体正确。
	for i := target; i > windowStart && i < len(runes); i-- {
		if runes[i] == '\n' {
			return i + 1
		}
	}
	return target
}
