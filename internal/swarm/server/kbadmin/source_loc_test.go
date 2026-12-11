package kbadmin

import (
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
)

// ──────────────────────────── source_loc 测试（30.3 Task6） ────────────────────────────

// TestMapChunkLocators_pdf行级合并 chunk 覆盖第一行两词 → 合并为一个行矩形。
func TestMapChunkLocators_pdf行级合并(t *testing.T) {
	pageText := "Alpha Bravo\nCharlie"
	pm := sourceloc.PageMap{PageNo: 1, PageText: pageText,
		Words: []sourceloc.PageWord{
			{Text: "Alpha", BBox: sourceloc.BBox{10, 100, 60, 112}, ByteStart: 0, ByteEnd: 5},
			{Text: "Bravo", BBox: sourceloc.BBox{70, 100, 120, 112}, ByteStart: 6, ByteEnd: 11},
			{Text: "Charlie", BBox: sourceloc.BBox{10, 120, 70, 132}, ByteStart: 12, ByteEnd: 19},
		}}
	docText := pageText
	start := strings.Index(docText, "Alpha")
	end := start + len("Alpha Bravo") // chunk 覆盖第一行两个词

	locs := MapChunkLocators(docText, start, end, &sourceloc.SourceMaps{Pages: []sourceloc.PageMap{pm}})
	if len(locs) != 1 || locs[0].Type != sourceloc.LocatorTypeText || locs[0].PageNo != 1 {
		t.Fatalf("locator 不符: %+v", locs)
	}
	if locs[0].Quote != "Alpha Bravo" {
		t.Fatalf("Quote 不符: %q", locs[0].Quote)
	}
	// 行级合并：同 y 的 Alpha/Bravo 合并为一个行矩形
	if len(locs[0].LineBBoxes) != 1 || locs[0].LineBBoxes[0] != (sourceloc.BBox{10, 100, 120, 112}) {
		t.Fatalf("行级合并不符: %+v", locs[0].LineBBoxes)
	}
}

// TestMapChunkLocators_跨行保留 chunk 覆盖两行 → 两个行矩形按 y 升序。
func TestMapChunkLocators_跨行保留(t *testing.T) {
	pm := sourceloc.PageMap{PageNo: 2, PageText: "Alpha Bravo\nCharlie",
		Words: []sourceloc.PageWord{
			{Text: "Alpha", BBox: sourceloc.BBox{10, 100, 60, 112}, ByteStart: 0, ByteEnd: 5},
			{Text: "Bravo", BBox: sourceloc.BBox{70, 100, 120, 112}, ByteStart: 6, ByteEnd: 11},
			{Text: "Charlie", BBox: sourceloc.BBox{10, 120, 70, 132}, ByteStart: 12, ByteEnd: 19},
		}}
	locs := MapChunkLocators(pm.PageText, 0, len(pm.PageText), &sourceloc.SourceMaps{Pages: []sourceloc.PageMap{pm}})
	if len(locs) != 1 {
		t.Fatalf("应 1 个 text 锚: %+v", locs)
	}
	if len(locs[0].LineBBoxes) != 2 {
		t.Fatalf("跨行应保留 2 个行矩形: %+v", locs[0].LineBBoxes)
	}
	if locs[0].LineBBoxes[0][1] > locs[0].LineBBoxes[1][1] {
		t.Fatalf("行矩形应按 y 升序: %+v", locs[0].LineBBoxes)
	}
}

// TestSynthesizeImageLocator 31.5l：image 子 chunk 定位合成（caption/OCR/vector
// → 宿主页 + 宿主图 bbox；无页无 bbox 不合成）。
func TestSynthesizeImageLocator(t *testing.T) {
	// caption：页码 + bbox
	loc, ok := SynthesizeImageLocator(map[string]any{
		"source_type": "image_caption", "page_no": 2,
		"image_bbox": []float64{100, 100, 200, 200},
	})
	if !ok || loc.Type != sourceloc.LocatorTypeImage || loc.PageNo != 2 ||
		len(loc.LineBBoxes) != 1 || loc.LineBBoxes[0] != (sourceloc.BBox{100, 100, 200, 200}) {
		t.Fatalf("caption 锚字段不符: %+v ok=%v", loc, ok)
	}
	// OCR 无 bbox：仅页锚
	loc2, ok2 := SynthesizeImageLocator(map[string]any{"source_type": "image_ocr", "page_no": 3})
	if !ok2 || loc2.PageNo != 3 || len(loc2.LineBBoxes) != 0 {
		t.Fatalf("OCR 页锚不符: %+v ok=%v", loc2, ok2)
	}
	// 无页无 bbox：不合成
	if _, ok3 := SynthesizeImageLocator(map[string]any{"source_type": "image_caption"}); ok3 {
		t.Fatal("无页无 bbox 应不合成")
	}
	// 非 image 类型：不合成
	if _, ok4 := SynthesizeImageLocator(map[string]any{"source_type": "row"}); ok4 {
		t.Fatal("row 不应合成 image 锚")
	}
}

// TestMapChunkLocators_paragraph docx 块锚（区间求交 + mapping exact）。
func TestMapChunkLocators_paragraph(t *testing.T) {
	// 全文 = "段落一文本\n段落二文本"；chunk 命中段落一
	docText := "段落一文本\n段落二文本"
	paraMaps := []sourceloc.ParagraphMap{
		{Paragraph: 3, ByteStart: 0, ByteEnd: len("段落一文本"), Text: "段落一文本"},
		{Paragraph: 7, ByteStart: len("段落一文本") + 1, ByteEnd: len(docText), Text: "段落二文本"},
	}
	locs := MapChunkLocators(docText, 0, len("段落一文本"), &sourceloc.SourceMaps{Paragraphs: paraMaps})
	if len(locs) != 1 || locs[0].Type != sourceloc.LocatorTypeDocx ||
		locs[0].Block != 4 { // 0 基段落号 3 → 锚 1 基
		t.Fatalf("paragraph 锚不符: %+v", locs)
	}
	if locs[0].Mapping != "exact" || locs[0].Partial {
		t.Fatalf("mapping/partial 不符: %+v", locs[0])
	}
	if locs[0].Quote != "段落一文本" {
		t.Fatalf("Quote 不符: %q", locs[0].Quote)
	}
}

// TestMapChunkLocators_partial 覆盖间隙含正文 → partial 整组打标
// （对齐 WeKnora Index.Locators partial 语义）。
func TestMapChunkLocators_partial(t *testing.T) {
	docText := "段落一文本\n未映射段落\n段落三文本"
	paraMaps := []sourceloc.ParagraphMap{
		{Paragraph: 0, ByteStart: 0, ByteEnd: len("段落一文本"), Text: "段落一文本"},
		{Paragraph: 2, ByteStart: len("段落一文本未映射段落") + 2, ByteEnd: len(docText), Text: "段落三文本"},
	}
	locs := MapChunkLocators(docText, 0, len(docText), &sourceloc.SourceMaps{Paragraphs: paraMaps})
	if len(locs) != 2 {
		t.Fatalf("应产出 2 锚: %+v", locs)
	}
	for _, l := range locs {
		if !l.Partial {
			t.Fatalf("存在未覆盖正文应整组 partial: %+v", locs)
		}
		if l.Mapping != "exact" {
			t.Fatalf("mapping 应为 exact: %+v", l)
		}
	}
}

// TestMapChunkLocators_charRange char_range 标记。
func TestMapChunkLocators_charRange(t *testing.T) {
	loc := MapCharRangeLocator(5, 20, "hello world")
	if loc.Type != sourceloc.LocatorTypeCharRange || loc.CharStart != 5 || loc.CharEnd != 20 ||
		loc.Quote != "hello world" {
		t.Fatalf("char_range 锚不符: %+v", loc)
	}
}

// TestMapChunkLocators_空sidecar 无 sidecar → 空切片。
func TestMapChunkLocators_空sidecar(t *testing.T) {
	locs := MapChunkLocators("text", 0, 4, nil)
	if len(locs) != 0 {
		t.Fatalf("无 sidecar 应空: %+v", locs)
	}
}

// TestMapChunkLocators_slide pptx 幻灯片锚：chunk 区间与 slide 全文区间求交（31.5f）。
func TestMapChunkLocators_slide(t *testing.T) {
	// 全文：页1 "标题A\n正文A"（0-9），空行，页2 "标题B"（11-14）
	docText := "标题A\n正文A\n\n标题B"
	slides := []sourceloc.SlideMap{
		{Slide: 1, Text: "标题A\n正文A", ByteStart: 0, ByteEnd: 9},
		{Slide: 2, Text: "标题B", ByteStart: 11, ByteEnd: 14},
	}
	locs := MapChunkLocators(docText, 0, 9, &sourceloc.SourceMaps{Slides: slides})
	if len(locs) != 1 || locs[0].Type != sourceloc.LocatorTypeSlide || locs[0].Slide != 1 {
		t.Fatalf("slide 锚不符: %+v", locs)
	}
	// 区间落在页 2
	locs = MapChunkLocators(docText, 11, 14, &sourceloc.SourceMaps{Slides: slides})
	if len(locs) != 1 || locs[0].Slide != 2 {
		t.Fatalf("页 2 定位不符: %+v", locs)
	}
	// 跨页区间 → 两锚并存
	locs = MapChunkLocators(docText, 0, 14, &sourceloc.SourceMaps{Slides: slides})
	if len(locs) != 2 || locs[0].Slide != 1 || locs[1].Slide != 2 {
		t.Fatalf("跨页应双锚: %+v", locs)
	}
}

// TestSynthesizeSheetLocator Excel 行/列 metadata → sheet 锚合成（31.5f）。
func TestSynthesizeSheetLocator(t *testing.T) {
	loc, ok := SynthesizeSheetLocator(map[string]any{
		"source_type": "row", "sheet_name": "Sheet1", "row_index": 7,
	})
	if !ok || loc.Type != sourceloc.LocatorTypeSheet || loc.Sheet != "Sheet1" ||
		loc.RowStart != 7 || loc.RowEnd != 7 {
		t.Fatalf("sheet 锚不符: %+v ok=%v", loc, ok)
	}
	// 非 Excel chunk → 不合成
	if _, ok := SynthesizeSheetLocator(map[string]any{"source_type": "text"}); ok {
		t.Fatalf("非行列 chunk 不应合成")
	}
	// 缺 sheet_name → 不合成
	if _, ok := SynthesizeSheetLocator(map[string]any{"source_type": "row", "row_index": 3}); ok {
		t.Fatalf("缺 sheet 名不应合成")
	}
}
