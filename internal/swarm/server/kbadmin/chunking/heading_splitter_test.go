package chunking

import (
	"strings"
	"testing"
)

func TestSplitByHeadings_BasicSections(t *testing.T) {
	// 每个章节刻意大于合并目标（≈ ChunkSize/2），使切分后的合并趟
	// 把它们留作独立块。这里测试的是逐章节产出+面包屑，不是合并。
	body := strings.Repeat("Lorem ipsum dolor sit amet consectetur adipiscing elit. ", 4)
	doc := "# Top\n" + body + "\n\n## Section A\n" + body + "\n\n## Section B\n" + body + "\n\n## Section C\n" + body
	cfg := SplitterConfig{ChunkSize: 300, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) < 3 {
		t.Fatalf("expected ≥3 chunks (one per section), got %d", len(chunks))
	}

	// 面包屑经 ContextHeader 传递，不在 Content 内。
	for i, c := range chunks {
		if !strings.Contains(c.ContextHeader, "# Top") {
			t.Errorf("chunk %d missing H1 in ContextHeader:\n%q", i, c.ContextHeader)
		}
		// EmbeddingContent 为向量化合并表头与内容。
		if !strings.Contains(c.EmbeddingContent(), "# Top") {
			t.Errorf("chunk %d EmbeddingContent missing H1", i)
		}
	}

	found := false
	for _, c := range chunks {
		if strings.Contains(c.Content, "## Section B") && strings.Contains(c.Content, "Lorem ipsum") {
			found = true
		}
	}
	if !found {
		t.Error("no chunk contains Section B with its body")
	}
}

func TestSplitByHeadings_FallsThroughForUnstructuredDoc(t *testing.T) {
	doc := "Just a plain paragraph without any headings at all in this text."
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	// 无标题 → 回退 SplitText，整篇保留为一块
	if len(chunks) != 1 {
		t.Errorf("expected fallthrough single chunk, got %d", len(chunks))
	}
}

func TestSplitByHeadings_LargeSectionRecursesIntoLegacy(t *testing.T) {
	body := strings.Repeat("This is a long sentence repeated many times. ", 50)
	doc := "# Top\n## Big\n" + body
	cfg := SplitterConfig{ChunkSize: 300, ChunkOverlap: 30, Separators: []string{". "}}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) < 2 {
		t.Fatalf("large section should be sub-split, got %d chunks", len(chunks))
	}
	// 每个子块都应经 ContextHeader 携带面包屑。
	for i, c := range chunks {
		if !strings.Contains(c.ContextHeader, "# Top") {
			t.Errorf("sub-chunk %d missing H1 in ContextHeader", i)
		}
	}
}

func TestSplitByHeadings_BreadcrumbReflectsLatestPath(t *testing.T) {
	// 尺寸设计为小节合并趟之后每节仍是独立块——
	// 验证的是逐章节的面包屑分配，不是合并行为。
	body := strings.Repeat("Lorem ipsum dolor sit amet consectetur adipiscing elit. ", 4)
	doc := "# Chapter 1\n" + body + "\n\n## Section A\n" + body + "\n\n## Section B\n" + body
	cfg := SplitterConfig{ChunkSize: 300, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) < 3 {
		t.Fatalf("expected ≥3 chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if strings.Contains(c.Content, "text B") {
			if strings.Contains(c.ContextHeader, "## Section A") {
				t.Errorf("Section B chunk should not include Section A in breadcrumb:\n%s", c.ContextHeader)
			}
			if !strings.Contains(c.ContextHeader, "## Section B") {
				t.Errorf("Section B chunk should include its own heading in breadcrumb:\n%s", c.ContextHeader)
			}
		}
	}
}

func TestSplitByHeadings_IgnoresHeadingsInsideCodeFence(t *testing.T) {
	doc := "# Real\n\n```\n# Fake heading inside code\n```\n\nbody"
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	for _, c := range chunks {
		if strings.Contains(c.ContextHeader, "# Real") || strings.Contains(c.Content, "# Real") {
			return
		}
	}
	t.Error("expected real H1 breadcrumb on some chunk")
}

func TestSplitByHeadings_PreservesPositionRelativeToOriginal(t *testing.T) {
	doc := "# Top\nintro\n\n## A\nbody A\n\n## B\nbody B"
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	for i, c := range chunks {
		if c.Start < 0 {
			t.Errorf("chunk %d has negative Start", i)
		}
		if c.End < c.Start {
			t.Errorf("chunk %d End < Start", i)
		}
	}
}

// TestSplitByHeadings_PositionInvariant 确保每个产出块满足
// End-Start == len(Content) 且 runes[Start:End] == Content。
// knowledge.go:2278+ 的文档重建逻辑依赖该不变量。
func TestSplitByHeadings_PositionInvariant(t *testing.T) {
	doc := `# Top
intro paragraph here.

## Section A
content of A here, several sentences.

## Section B
content of B here.

## Section C
content of C here.`
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 20}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) == 0 {
		t.Fatal("expected chunks")
	}
	docRunes := []rune(doc)
	for i, c := range chunks {
		contentRuneLen := len([]rune(c.Content))
		span := c.End - c.Start
		if span != contentRuneLen {
			t.Errorf("chunk %d: span(%d) != content_runes(%d)\nContent:\n%q", i, span, contentRuneLen, c.Content)
		}
		if c.Start >= 0 && c.End <= len(docRunes) {
			if string(docRunes[c.Start:c.End]) != c.Content {
				t.Errorf("chunk %d: runes[Start:End] != Content", i)
			}
		}
	}
}

// TestSplitByHeadings_CoalescesTinyAdjacentSections 覆盖 FAQ / 安装日志场景：
// 一个父标题下挂许多短小节。不合并时每个 `##` 成为独立的 <50 字符块，
// 校验器以"碎块过多"拒绝该档位；合并后收敛为少量尺寸合理的块，
// 同时仍保留共享的父级面包屑。
func TestSplitByHeadings_CoalescesTinyAdjacentSections(t *testing.T) {
	doc := `# Install Log

## Docker镜像
使用 daocloud 部署 v0.3.1。

## 前端老版本
浏览器缓存了旧前端资源。

## 登录报错
ERROR: column missing.

## 解析失败
embedding 表缺列。`
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) == 0 {
		t.Fatal("expected at least one chunk")
	}
	if len(chunks) >= 5 {
		t.Errorf("expected coalesce to produce <5 chunks, got %d", len(chunks))
	}
	// 每个合并块都应在面包屑中携带共享父级，使检索仍能回答
	// "这段内容出自哪篇文档"。
	for i, c := range chunks {
		if !strings.Contains(c.ContextHeader, "# Install Log") {
			t.Errorf("chunk %d missing parent H1 in breadcrumb: %q", i, c.ContextHeader)
		}
	}
	// 全部四个小节标题都必须在合并内容中某处可见
	// （heading_splitter 把标题行保留在各章节的 Content 内）。
	for _, h := range []string{"## Docker镜像", "## 前端老版本", "## 登录报错", "## 解析失败"} {
		seen := false
		for _, c := range chunks {
			if strings.Contains(c.Content, h) {
				seen = true
				break
			}
		}
		if !seen {
			t.Errorf("merged chunks should still contain heading %q somewhere", h)
		}
	}
}

func TestSplitByHeadings_DoesNotCoalesceDistinctTopLevelHeadings(t *testing.T) {
	doc := `# Intro
short intro.

# Usage
short usage.

# FAQ
short faq.`
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	if len(chunks) != 3 {
		t.Fatalf("expected one chunk per top-level heading, got %d:\n%v", len(chunks), chunks)
	}
	for i, heading := range []string{"# Intro", "# Usage", "# FAQ"} {
		if !strings.Contains(chunks[i].Content, heading) {
			t.Errorf("chunk %d should contain heading %q, got:\n%s", i, heading, chunks[i].Content)
		}
	}
}

// TestSplitByHeadings_CoalescePreservesPositionInvariant 守护合并后的
// End-Start == len([]rune(Content)) 不变量。相邻块（cur.End == next.Start）
// 必须干净拼接；合并必须拒绝组合不相邻的块
// （例如过大章节切出的、彼此重叠的 legacy 子块）。
func TestSplitByHeadings_CoalescePreservesPositionInvariant(t *testing.T) {
	doc := `# Top

## A
short A.

## B
short B.

## C
short C.`
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	docRunes := []rune(doc)
	for i, c := range chunks {
		contentRuneLen := len([]rune(c.Content))
		if c.End-c.Start != contentRuneLen {
			t.Errorf("chunk %d: End-Start(%d) != content_runes(%d) after merge",
				i, c.End-c.Start, contentRuneLen)
		}
		if c.Start >= 0 && c.End <= len(docRunes) {
			if string(docRunes[c.Start:c.End]) != c.Content {
				t.Errorf("chunk %d: source[Start:End] != Content after merge", i)
			}
		}
	}
}

// TestSplitByHeadings_CoalesceRespectsChunkSize 确保合并目标不超出
// ChunkSize 预算——校验器对超大的块上限为 2 倍，
// 合并路径绝不应接近该线。
func TestSplitByHeadings_CoalesceRespectsChunkSize(t *testing.T) {
	const sections = 30
	var sb strings.Builder
	sb.WriteString("# Doc\n")
	for i := 0; i < sections; i++ {
		sb.WriteString("\n## Section ")
		sb.WriteString(strings.Repeat("X", 1)) // 大致唯一的标题
		sb.WriteString("\nshort body line.\n")
	}
	cfg := SplitterConfig{ChunkSize: 200, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(sb.String(), cfg, nil)
	for i, c := range chunks {
		if l := len([]rune(c.Content)); l > cfg.ChunkSize {
			t.Errorf("chunk %d exceeds ChunkSize: %d > %d", i, l, cfg.ChunkSize)
		}
	}
}

// TestCommonHeadingPrefix 直接演练面包屑前缀助手。
func TestCommonHeadingPrefix(t *testing.T) {
	cases := []struct {
		a, b, want string
	}{
		{"# Top\n## A", "# Top\n## B", "# Top"},
		{"# Top", "# Top", "# Top"},
		{"# X", "# Y", ""},
		{"# Top\n## A\n### x", "# Top\n## A\n### y", "# Top\n## A"},
		{"", "# Top", ""},
	}
	for _, tc := range cases {
		got := commonHeadingPrefix(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("commonHeadingPrefix(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestSplitByHeadings_NoBreadcrumbDuplication 确保章节自己的标题行不在块
// 内容中出现两次（一次作为面包屑的一部分，一次作为章节首行）。
func TestSplitByHeadings_NoBreadcrumbDuplication(t *testing.T) {
	doc := `# Chapter 1
intro.

## Section A
body A.

## Section B
body B.`
	cfg := SplitterConfig{ChunkSize: 500, ChunkOverlap: 0}
	chunks := splitByHeadingsImpl(doc, cfg, nil)
	for i, c := range chunks {
		// 统计 "## Section A" / "## Section B" 出现次数
		for _, heading := range []string{"## Section A", "## Section B"} {
			n := strings.Count(c.Content, heading)
			if n > 1 {
				t.Errorf("chunk %d contains %q %d times — duplicated by breadcrumb prepend:\n%s",
					i, heading, n, c.Content)
			}
		}
	}
}

// TestSplitByHeadings_DeepSubHeadingInLargeSection 覆盖 issue #1674：
// 浅层标题重复出现并成为主导切分主干时，长章节切出的子块仍必须携带
// 定义其含义的深层 `###`/`####` 标题，而不只是章节级标题。
// 标记行远离其深层标题，位于一个自身没有标题的后续子块中。
func TestSplitByHeadings_DeepSubHeadingInLargeSection(t *testing.T) {
	filler := strings.Repeat("clause body sentence that pads the section out. ", 20)
	doc := "# Standard XYZ\n" +
		"## Preface\n" + filler + "\n\n" +
		"## 5 Classification\n" + filler + "\n\n" +
		"### 5.9 Grade Nine\n" + filler + "\n\n" +
		"#### 5.9.2 Clause Series\n" + filler + "\n\n" +
		"the item users search for is MARKER_ITEM_23 graded here.\n\n" +
		"## Appendix A\n" + filler + "\n\n" +
		"## Appendix B\n" + filler + "\n\n" +
		"## Appendix C\n" + filler

	cfg := SplitterConfig{ChunkSize: 300, ChunkOverlap: 0, Separators: []string{". "}}
	chunks := splitByHeadingsImpl(doc, cfg, nil)

	var marker *Chunk
	for i := range chunks {
		if strings.Contains(chunks[i].Content, "MARKER_ITEM_23") {
			marker = &chunks[i]
			break
		}
	}
	if marker == nil {
		t.Fatal("no chunk contains the marker line")
	}
	if !strings.Contains(marker.ContextHeader, "#### 5.9.2 Clause Series") {
		t.Errorf("marker chunk lost its deep sub-heading in the breadcrumb:\nContextHeader=%q", marker.ContextHeader)
	}
	if !strings.Contains(marker.ContextHeader, "## 5 Classification") {
		t.Errorf("marker chunk lost its section heading in the breadcrumb:\nContextHeader=%q", marker.ContextHeader)
	}
}
