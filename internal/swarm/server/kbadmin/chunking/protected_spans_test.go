package chunking

import (
	"strconv"
	"strings"
	"testing"
)

// buildOCRStrayBracketDoc 模拟本回归背后的 OCR 故障模式：
// 全角"【公章】"的开括号被误读为半角 '['（闭括号丢失），
// 随后出现一个不相关的半角 "](...)" 片段。CommonMark 禁止链接的
// 文本/目标跨空行，但此前无界的 `\[[^\]]*\]\([^)]+\)` 会把游离的
// '[' 与远处的 '](' 拼接，把整篇文档吞成一个受保护原子段。
func buildOCRStrayBracketDoc() string {
	var sb strings.Builder
	sb.WriteString("[公章】\n\n")
	for i := 0; i < 60; i++ {
		sb.WriteString("这是第")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("段用于测试切分的中文内容，包含常见标点符号。\n\n")
	}
	sb.WriteString("第三段（北京)\n\n")
	sb.WriteString("[引用](来源)")
	return sb.String()
}

func maxChunkRunes(chunks []Chunk) int {
	best := 0
	for _, c := range chunks {
		if n := len([]rune(c.Content)); n > best {
			best = n
		}
	}
	return best
}

// TestSplitText_OCRStrayBracketDoesNotSwallowDocument 是核心回归：
// 修复前畸形 '[' 把整篇文档变成单一受保护段（约 1700 rune），
// SplitText 返回一个超大的块。
func TestSplitText_OCRStrayBracketDoesNotSwallowDocument(t *testing.T) {
	doc := buildOCRStrayBracketDoc()
	if !strings.Contains(doc, "[公章】") || !strings.Contains(doc, "](来源)") {
		t.Fatalf("fixture missing malformed-bracket markers")
	}
	const chunkSize = 128
	cfg := SplitterConfig{ChunkSize: chunkSize, ChunkOverlap: 0, Separators: []string{"\n\n", "\n", "。"}}

	chunks := SplitText(doc, cfg)
	t.Logf("doc=%d runes chunkSize=%d -> chunks=%d max=%d runes",
		len([]rune(doc)), chunkSize, len(chunks), maxChunkRunes(chunks))
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d (max=%d runes)", len(chunks), maxChunkRunes(chunks))
	}
	if got := maxChunkRunes(chunks); got > 2*chunkSize {
		t.Fatalf("max chunk %d runes exceeds 2*chunkSize=%d: stray '[' swallowed the document", got, 2*chunkSize)
	}
}

// TestSplit_OCRStrayBracketDoesNotSwallowDocument 走策略感知入口并把档位
// 固定为 legacy，使被测对象是受保护模式行为而非画像器的档位选择。
func TestSplit_OCRStrayBracketDoesNotSwallowDocument(t *testing.T) {
	doc := buildOCRStrayBracketDoc()
	const chunkSize = 128
	cfg := SplitterConfig{
		ChunkSize:    chunkSize,
		ChunkOverlap: 0,
		Separators:   []string{"\n\n", "\n", "。"},
		Strategy:     StrategyLegacy,
	}

	chunks := Split(doc, cfg)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d (max=%d runes)", len(chunks), maxChunkRunes(chunks))
	}
	if got := maxChunkRunes(chunks); got > 2*chunkSize {
		t.Fatalf("max chunk %d runes exceeds 2*chunkSize=%d: stray '[' swallowed the document", got, 2*chunkSize)
	}
}

// TestProtectedSpans_NoCrossLineLinkOrImage 断言对畸形文档任何受保护段都
// 不得包含换行：链接文本与目标不能跨空行（CommonMark）。
func TestProtectedSpans_NoCrossLineLinkOrImage(t *testing.T) {
	doc := buildOCRStrayBracketDoc()
	for _, s := range protectedSpans(doc) {
		seg := doc[s.start:s.end]
		if strings.Contains(seg, "\n") {
			t.Fatalf("protected span spans a newline (%d runes): %q", len([]rune(seg)), seg)
		}
	}
}

// TestProtectedSpans_MarkdownLinksAndImagesStillProtected 是正向守卫：
// 有换行界定的模式必须继续识别规范的行内 Markdown 链接与图片。
func TestProtectedSpans_MarkdownLinksAndImagesStillProtected(t *testing.T) {
	cases := []string{
		"![alt](http://x/y.png)",
		"[文字](http://x.com)",
		`[link](url "title")`,
		"![](resource://abc)",
	}
	for _, c := range cases {
		spans := protectedSpans(c)
		if len(spans) == 0 {
			t.Errorf("expected %q to be protected, got no span", c)
			continue
		}
		if spans[0].start != 0 || spans[0].end != len(c) {
			t.Errorf("%q: protected span = [%d,%d), want [0,%d)", c, spans[0].start, spans[0].end, len(c))
		}
	}
}

// TestProtectedSpans_LiteralCrossLineExample 记录：孤立的畸形括号对在
// 没有完整 '](...)' 构造时，绝不作为受保护的链接/图片区域。
func TestProtectedSpans_MultilineLinkIntentionallyUnprotected(t *testing.T) {
	// CommonMark 允许链接文本中出现单个软换行。受保护模式仍然拒绝它，
	// 使游离的 OCR '[' 无法吞掉整段。
	doc := "[link\ntext](http://example.com)"
	if spans := protectedSpans(doc); len(spans) != 0 {
		t.Fatalf("expected multiline link to stay unprotected, got %v", spans)
	}
}

func TestProtectedSpans_LiteralCrossLineExample(t *testing.T) {
	doc := "[公章】\n\n第一段。\n\n第二段。\n\n第三段（北京)"
	if spans := protectedSpans(doc); len(spans) != 0 {
		t.Fatalf("expected no protected span, got %v", spans)
	}
}
