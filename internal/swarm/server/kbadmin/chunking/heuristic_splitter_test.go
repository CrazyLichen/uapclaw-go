package chunking

import (
	"strings"
	"testing"
)

func TestSplitByHeuristics_FormFeedBoundary(t *testing.T) {
	doc := strings.Repeat("page one body text. ", 30) + "\f" + strings.Repeat("page two body. ", 30)
	cfg := SplitterConfig{ChunkSize: 400, ChunkOverlap: 20, Separators: []string{". "}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("form feed should produce ≥2 chunks, got %d", len(chunks))
	}
}

func TestSplitByHeuristics_NumberedSections(t *testing.T) {
	body := strings.Repeat("body sentence. ", 8)
	doc := "1. Introduction\n" + body + "\n\n2. Methods\n" + body + "\n\n3. Results\n" + body
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 20, Separators: []string{". "}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("numbered sections should split: got %d chunks", len(chunks))
	}
}

func TestSplitByHeuristics_GermanChapterMarkers(t *testing.T) {
	body := strings.Repeat("Beispieltext. ", 10)
	doc := "Kapitel 1: Einführung\n" + body + "\n\nKapitel 2: Hauptteil\n" + body
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 20, Separators: []string{". "}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("German chapter markers should split: got %d", len(chunks))
	}
}

func TestSplitByHeuristics_ChineseChapterMarkers(t *testing.T) {
	body := strings.Repeat("内容内容内容。", 60)
	doc := "第一章 引言\n" + body + "\n\n第二章 方法\n" + body
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 20, Separators: []string{"。"}, Languages: []string{LangChinese}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("Chinese chapter markers should split: got %d", len(chunks))
	}
}

func TestSplitByHeuristics_FallsThroughForUnstructuredDoc(t *testing.T) {
	doc := strings.Repeat("plain prose without structure. ", 5)
	cfg := SplitterConfig{ChunkSize: 1000, ChunkOverlap: 20}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) != 1 {
		t.Errorf("unstructured short doc should be one chunk, got %d", len(chunks))
	}
}

func TestSplitByHeuristics_OversizeBlockRecursesIntoLegacy(t *testing.T) {
	huge := strings.Repeat("This is a long sentence. ", 200) // ~5000 chars
	doc := "1. Intro\n" + huge
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 50, Separators: []string{". "}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 5 {
		t.Errorf("oversize block should produce many sub-chunks, got %d", len(chunks))
	}
	// 没有单块应大幅超出预算。
	for i, c := range chunks {
		if len([]rune(c.Content)) > 2*cfg.ChunkSize {
			t.Errorf("chunk %d exceeds 2x size: %d runes", i, len([]rune(c.Content)))
		}
	}
}

func TestSplitByHeuristics_BoundariesAreOrdered(t *testing.T) {
	doc := "Kapitel 1: A\nbody\n\n---\n\n2. Section B\nbody\n\nPage 3 of 10\n\n第三章 C\nbody"
	bounds := findHeuristicBoundaries(doc, nil)
	if len(bounds) < 2 {
		t.Fatalf("expected multiple boundaries, got %d", len(bounds))
	}
	for i := 1; i < len(bounds); i++ {
		if bounds[i].runeStart < bounds[i-1].runeStart {
			t.Errorf("bounds not sorted: %d before %d", bounds[i].runeStart, bounds[i-1].runeStart)
		}
	}
}

func TestSplitByHeuristics_EmptyText(t *testing.T) {
	if got := splitByHeuristicsImpl("", DefaultConfig(), nil); got != nil {
		t.Errorf("empty doc should be nil, got %v", got)
	}
}

// 回归：applyOverlapAligned 此前把 curEnd 本身纳入了边界搜索，
// 而 curEnd 恒是边界之一（装箱器在边界位置收尾）。
// 因此该函数总是返回 curEnd，无论 cfg.ChunkOverlap 如何都产出零重叠。
func TestSplitByHeuristics_OverlapActuallyOverlaps(t *testing.T) {
	// 构造大量小编号小节，使装箱器在文档中部收尾，
	// 且重叠窗口内至少有一个更早的边界。
	var sb strings.Builder
	for i := 1; i <= 12; i++ {
		sb.WriteString("\n\n")
		sb.WriteByte(byte('0' + i%10))
		sb.WriteString(". ")
		sb.WriteString(strings.Repeat("alpha beta gamma. ", 4)) // ~72 chars / section
	}
	doc := sb.String()

	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 80, Separators: []string{". "}}
	chunks := splitByHeuristicsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("need >=2 chunks to test overlap, got %d", len(chunks))
	}

	// 至少一对相邻块须共享非平凡的后缀/前缀。不要求*每一*对都重叠
	// （超大块经 legacy 短路并重置 chunkStart），但至少一个常规收尾边界
	// 应产出真实重叠。
	saw := false
	for i := 1; i < len(chunks); i++ {
		prev := strings.TrimSpace(chunks[i-1].Content)
		cur := strings.TrimSpace(chunks[i].Content)
		// 回退 prev 的最长后缀，使其同时是 cur 的前缀。
		match := 0
		maxScan := len(prev)
		if len(cur) < maxScan {
			maxScan = len(cur)
		}
		for n := 1; n <= maxScan; n++ {
			if strings.HasPrefix(cur, prev[len(prev)-n:]) {
				match = n
			}
		}
		if match >= 20 {
			saw = true
			break
		}
	}
	if !saw {
		t.Fatalf("expected at least one chunk pair to overlap by >=20 chars, none did. chunk sizes: %v",
			chunkLengths(chunks))
	}
}

// 落在受保护区域（LaTeX 块、表格、链接等）内部的启发式边界必须被丢弃，
// 使装箱器不会破坏原子内容。没有受保护段过滤时，$$...$$ 数学块内
// 形似编号小节的行会被选为边界。
func TestSplitByHeuristics_DropsBoundariesInsideProtectedSpans(t *testing.T) {
	body := strings.Repeat("filler. ", 30)
	// LaTeX 块，其中间行匹配 NumberedSectionPattern。过滤器应丢弃该边界，
	// 使数学块保持完整。
	doc := body + "\n\n$$\nx = 1\n1. equation step one\ny = 2\n$$\n\n" + body

	bounds := findHeuristicBoundaries(doc, nil)
	prot := protectedSpansRune(doc, protectedSpans(doc))
	if len(prot) == 0 {
		t.Fatalf("expected protected spans for doc, got none")
	}
	filtered := dropBoundsInsideSpans(bounds, prot)
	for _, b := range filtered {
		for _, s := range prot {
			if b.runeStart > s.start && b.runeStart < s.end {
				t.Errorf("boundary %d still inside protected span [%d,%d)", b.runeStart, s.start, s.end)
			}
		}
	}
	// 并且它确实至少删除了一个边界。
	if len(filtered) >= len(bounds) {
		t.Errorf("filter removed nothing: before=%d after=%d", len(bounds), len(filtered))
	}
}

func chunkLengths(chunks []Chunk) []int {
	out := make([]int, len(chunks))
	for i, c := range chunks {
		out[i] = len([]rune(c.Content))
	}
	return out
}
