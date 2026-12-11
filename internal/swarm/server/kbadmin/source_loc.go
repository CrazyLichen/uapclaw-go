package kbadmin

import (
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// source_loc 30.3 source_locators 的 chunk 级映射。
// 架构对齐 WeKnora internal/sourceloc（区间索引 → chunk locators）：
// 解析端产类型化 sidecar（Document.SourceMaps，方案A2 独立包），本文件按
// chunk 全文区间 [start,end) 求交产出块级定位；偏差 D-30-3-2/3 已登记 spec。
// metadata 全程不携带坐标（SourceMaps 是类型化字段），无泄漏面。

// ──────────────────────────── 常量 ────────────────────────────

// lineMergeTol 行级合并的行判定容差（同页词按 bbox y0 相差 ≤ 2pt 视为同行）
const lineMergeTol = 2.0

// ──────────────────────────── 导出函数 ────────────────────────────

// MapChunkLocators 计算 chunk 全文区间 [start,end) 的定位（SourceMaps 为
// 解析产物类型化 sidecar；nil=无定位格式）。
// 返回可含多类锚（pdf text 锚与 image 锚并存）。
func MapChunkLocators(docText string, start, end int, sm *sourceloc.SourceMaps) []sourceloc.SourceLocator {
	if sm == nil {
		return nil
	}
	var out []sourceloc.SourceLocator
	if len(sm.Pages) > 0 {
		out = append(out, mapPDFLocators(docText, start, end, sm.Pages)...)
	}
	if len(sm.Paragraphs) > 0 {
		out = append(out, mapParagraphLocators(docText, start, end, sm.Paragraphs)...)
	}
	// 31.5f：pptx 幻灯片锚（全文区间求交 → slide 序号）
	if len(sm.Slides) > 0 {
		out = append(out, mapSlideLocators(docText, start, end, sm.Slides)...)
	}
	return out
}

// SynthesizeSheetLocator 从 Excel 行/列 chunk metadata 合成 sheet 定位
// （31.5f：ExcelParser 逐行/列产 Document，sheet_name/row_index/source_type
// 已在 metadata——对齐 WeKnora SourceLocatorSheet，行号 1 起、enumerate
// start=2 语义已在 parser 侧体现，这里只透传）。
// 非 Excel 行列 chunk 返回 ok=false。
func SynthesizeSheetLocator(metadata map[string]any) (sourceloc.SourceLocator, bool) {
	st, _ := metadata["source_type"].(string)
	if st != "row" && st != "column" {
		return sourceloc.SourceLocator{}, false
	}
	sheet, _ := metadata["sheet_name"].(string)
	rowIdx, _ := metadata["row_index"].(int)
	if sheet == "" || rowIdx <= 0 {
		return sourceloc.SourceLocator{}, false
	}
	return sourceloc.SourceLocator{
		Type:     sourceloc.LocatorTypeSheet,
		Sheet:    sheet,
		RowStart: rowIdx,
		RowEnd:   rowIdx,
	}, true
}

// MapCharRangeLocator 产出 char_range 型定位（txt/md 专用）。
func MapCharRangeLocator(start, end int, quote string) sourceloc.SourceLocator {
	return sourceloc.SourceLocator{
		Type:      sourceloc.LocatorTypeCharRange,
		CharStart: start,
		CharEnd:   end,
		Quote:     quote,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// chunkRange 前向游标定位 chunk 文本在全文中的区间（重叠段游标进 1 防
// 同位重复命中）。chunk 非精确子串（token 规整等）返回 ok=false。
func chunkRange(docText, text string, cursor *int) (int, int, bool) {
	if text == "" || *cursor < 0 || *cursor >= len(docText) {
		return 0, 0, false
	}
	rel := strings.Index(docText[*cursor:], text)
	if rel < 0 {
		return 0, 0, false
	}
	start := *cursor + rel
	end := start + len(text)
	if start+1 < len(docText) {
		*cursor = start + 1
	} else {
		*cursor = len(docText)
	}
	return start, end, true
}

// mapPDFLocators pdf 锚：词区间求交 → 行级合并；caption 宿主锚并存。
func mapPDFLocators(docText string, start, end int, pageMaps []sourceloc.PageMap) []sourceloc.SourceLocator {
	var out []sourceloc.SourceLocator
	for _, pm := range pageMaps {
		// 词求交
		var hit []sourceloc.PageWord
		for _, w := range pm.Words {
			if w.ByteStart < end && w.ByteEnd > start {
				hit = append(hit, w)
			}
		}
		if len(hit) > 0 {
			out = append(out, sourceloc.SourceLocator{
				Type:       sourceloc.LocatorTypeText,
				PageNo:     pm.PageNo,
				LineBBoxes: mergeLines(hit),
				Quote:      quoteOf(docText, start, end),
			})
		}
	}
	return out
}

// mapParagraphLocators docx 锚：块字节区间与 chunk 全文区间求交 → paragraph 锚。
// 对齐 WeKnora sourceloc.Index.Locators（2026-12-12）：所有与 chunk 相交的
// 源块都出锚（此前双向包含判定在"chunk 跨多个段落（表格片段+相邻文字）"
// 场景全部落空，真实接口规范文档实测 75/153 块无定位）。
// Quote=相交文本（WeKnora 语义：前端按块复核 quote 落在段落 DOM 内）；
// Quoteless（表格块）不带 quote，前端 wholeBlockRange 整块高亮。
// 无字节区间的 sidecar（测试构造/旧产物）回落双向包含判定。
func mapParagraphLocators(docText string, start, end int, paraMaps []sourceloc.ParagraphMap) []sourceloc.SourceLocator {
	var out []sourceloc.SourceLocator
	for _, pm := range paraMaps {
		if pm.Text == "" {
			continue
		}
		if pm.ByteStart >= 0 && pm.ByteEnd > pm.ByteStart {
			// 区间求交（WeKnora Locators 语义）
			lo, hi := pm.ByteStart, pm.ByteEnd
			if lo < start {
				lo = start
			}
			if hi > end {
				hi = end
			}
			if hi <= lo {
				continue
			}
			quote := ""
			if !pm.Quoteless {
				quote = capQuoteRunes(docText[lo:hi], sourceLocatorQuoteMax)
			}
			out = append(out, sourceloc.SourceLocator{
				Type: sourceloc.LocatorTypeParagraph,
				// WeKnora block 号 1 基（前端 blocks[paragraph-1] 索引渲染块）；
				// word_parser paragraphNum 0 基，出口 +1 对齐
				Paragraph: pm.Paragraph + 1,
				Quote:     quote,
			})
			continue
		}
		// 段落锚判定（回落路径）：chunk 文本与段落文本互含或相交
		// （chunk 是全文子串；段落文本也是全文子串——两者相交即命中）
		if chunksOverlap(docText, start, end, pm.Text) {
			// Quoteless（表格块）：md 表格文本与 docx-preview DOM 不匹配，
			// quote 复核必落空——锚不带 quote，前端 wholeBlockRange 整块高亮
			quote := ""
			if !pm.Quoteless {
				quote = pm.Text
			}
			out = append(out, sourceloc.SourceLocator{
				Type: sourceloc.LocatorTypeParagraph,
				// WeKnora block 号 1 基（前端 blocks[paragraph-1] 索引渲染块）；
				// word_parser paragraphNum 0 基，出口 +1 对齐
				Paragraph: pm.Paragraph + 1,
				Quote:     quote,
			})
		}
	}
	return out
}

// mapSlideLocators pptx 锚：slide 全文区间与 chunk 区间相交 → slide 锚
// （31.5f 新增；quote 取 chunk 区间原文）。
func mapSlideLocators(docText string, start, end int, slideMaps []sourceloc.SlideMap) []sourceloc.SourceLocator {
	var out []sourceloc.SourceLocator
	quote := quoteOf(docText, start, end)
	for _, sm := range slideMaps {
		if sm.ByteStart < end && sm.ByteEnd > start {
			out = append(out, sourceloc.SourceLocator{
				Type:  sourceloc.LocatorTypeSlide,
				Slide: sm.Slide,
				Quote: quote,
			})
		}
	}
	return out
}

// chunksOverlap 判定全文区间 [start,end) 与段落文本（全文子串）是否相交。
// 前向单遍定位段落文本首个出现位置（全文按段落顺序拼装，游标不回退），
// 找不到视为不命中（preprocessor 改写文本的防御路径）。
func chunksOverlap(docText string, start, end int, paraText string) bool {
	// 区间内直接查找（段落文本必为全文子串；chunk 覆盖段落任一字符即相交）
	lo := start
	if lo < 0 {
		lo = 0
	}
	if lo >= len(docText) || lo >= end {
		return false
	}
	window := docText[lo:end]
	if idx := strings.Index(window, paraText); idx >= 0 {
		return true
	}
	// 段落比 chunk 长时反向：段落起点在 chunk 前但尾部落入 chunk——
	// 用 chunk 文本反向查段落（chunk 为子串场景）
	return strings.Contains(paraText, docText[start:min(end, len(docText))])
}

// mergeLines 行级合并：同页词按（行号优先、bbox y0 相差 ≤ 容差）分组，
// 组内矩形并集，组序按 y 升序（行阅读序）。
func mergeLines(words []sourceloc.PageWord) []sourceloc.BBox {
	if len(words) == 0 {
		return nil
	}
	type seg struct {
		y0, y1 float64
		box    sourceloc.BBox
	}
	segs := make([]seg, 0, len(words))
	for _, w := range words {
		segs = append(segs, seg{y0: w.BBox[1], y1: w.BBox[3], box: w.BBox})
	}
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].y0 < segs[j].y0 })

	var out []sourceloc.BBox
	cur := segs[0]
	for _, s := range segs[1:] {
		// 同行判定：y 区间重叠或 y0 相差 ≤ 容差（gomupdf Word.Line 在
		// 提取层已带行号，此处几何容差兜底跨提取器差异）
		if s.y0 <= cur.y1+lineMergeTol || s.y0-cur.y0 <= lineMergeTol {
			cur.box = unionBox(cur.box, s.box)
			if s.y1 > cur.y1 {
				cur.y1 = s.y1
			}
			continue
		}
		out = append(out, cur.box)
		cur = s
	}
	out = append(out, cur.box)
	return out
}

// unionBox 两矩形并集
func unionBox(a, b sourceloc.BBox) sourceloc.BBox {
	return sourceloc.BBox{
		minF(a[0], b[0]), minF(a[1], b[1]),
		maxF(a[2], b[2]), maxF(a[3], b[3]),
	}
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// quoteOf 引用原文截取（WeKnora Quote 同款；防御越界）
func quoteOf(docText string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(docText) {
		end = len(docText)
	}
	if start >= end {
		return ""
	}
	return docText[start:end]
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ChunkRange 查找 text 在 docText 中的游标推进区间（31.5b：kbadmin WeKnora
// 切分接线 chunking.Split 产块后的原文定位复用；chunkRange 导出包装）。
func ChunkRange(docText, text string, cursor *int) (int, int, bool) {
	return chunkRange(docText, text, cursor)
}

// SynthesizeImageLocator 图片衍生 chunk 定位合成（31.5l：caption/OCR/vector
// 锚到宿主页 + 宿主图 placement bbox——metadata page_no/image_bbox 消费；
// pdf 宿主图有 bbox 产 image 锚，pptx/docx 无 bbox 产页/段落级文本锚或不产）
func SynthesizeImageLocator(metadata map[string]any) (sourceloc.SourceLocator, bool) {
	st, _ := metadata["source_type"].(string)
	if st != "image_caption" && st != "image_ocr" && st != "image_vector" {
		return sourceloc.SourceLocator{}, false
	}
	loc := sourceloc.SourceLocator{Type: sourceloc.LocatorTypeImage}
	if pn, ok := metadata["page_no"].(int); ok && pn > 0 {
		loc.PageNo = pn
	}
	if bb, ok := metadata["image_bbox"].([]float64); ok && len(bb) == 4 {
		loc.LineBBoxes = []sourceloc.BBox{{bb[0], bb[1], bb[2], bb[3]}}
	} else if loc.PageNo <= 0 {
		return sourceloc.SourceLocator{}, false // 无页无 bbox：无锚可合成
	}
	return loc, true
}

// isImageSourceChunk 图片衍生 chunk 判定（chunking_wire/pipeline 共享谓词）
func isImageSourceChunk(metadata map[string]any) bool {
	switch st, _ := metadata["source_type"].(string); st {
	case "image_caption", "image_ocr", "image_vector":
		return true
	default:
		return false
	}
}

// attachImageHostParents image 子 chunk 宿主精确关联（31.5n，WeKnora
// payload.ChunkID 语义对齐）：按宿主正文 chunk 的定位锚匹配——pdf 页号
// （LocatorTypePage）/docx 段落号（LocatorTypeParagraph）/pptx slide
// （LocatorTypeSlide）与 image 子文档 metadata page_no/para_no 对上即宿主；
// image_vector 之上不存在（合成在 embedStep）。宿主 ID 写 metadata
// kb_host_chunk_id。
func attachImageHostParents(chunks []common.TextChunk) {
	for i := range chunks {
		if !isImageSourceChunk(chunks[i].Metadata) {
			continue
		}
		hostIdx := -1
		pn, _ := chunks[i].Metadata["page_no"].(int)
		para, _ := chunks[i].Metadata["para_no"].(int)
		for j := range chunks {
			if j == i || isImageSourceChunk(chunks[j].Metadata) {
				continue
			}
			if chunkAnchorsMatch(chunks[j], pn, para) {
				hostIdx = j
				break
			}
		}
		if hostIdx >= 0 {
			chunks[i].Metadata["kb_host_chunk_id"] = chunks[hostIdx].ID
		}
	}
}

// chunkAnchorsMatch 正文 chunk 定位锚是否覆盖页号/段落号
func chunkAnchorsMatch(c common.TextChunk, pageNo, paraNo int) bool {
	for _, loc := range c.SourceLocators {
		switch loc.Type {
		case sourceloc.LocatorTypeText: // pdf 页锚=文本锚（页码+行 bbox）
			if pageNo > 0 && loc.PageNo == pageNo {
				return true
			}
		case sourceloc.LocatorTypeParagraph:
			// paragraph 锚 1 基（mapParagraphLocators 出口 +1）；metadata
			// para_no 为 word_parser 0 基段落号 → 锚-1 对齐
			if paraNo > 0 && loc.Paragraph == paraNo+1 {
				return true
			}
		case sourceloc.LocatorTypeSlide:
			if pageNo > 0 && loc.Slide == pageNo {
				return true
			}
		}
	}
	return false
}

// hostParentID 宿主 chunk 的父块 ID（父子模式：宿主的 _parent_index →
// parentIDs；单级模式：无父块台账 → 返回宿主 chunk 本体 ID——检索回捞
// 无台账行时跳过，等价 WeKnora 无 parent_text 场景）
func hostParentID(hostChunkID string, chunks []common.TextChunk, parentIDs []string) string {
	for j := range chunks {
		if chunks[j].ID == hostChunkID {
			if idx, ok := chunks[j].Metadata["_parent_index"].(int); ok && idx < len(parentIDs) {
				return parentIDs[idx]
			}
			return hostChunkID
		}
	}
	return ""
}

// LocateChunkSpan 首行/尾行跨度定位（2026-12-12）：heading 切分器对超预算
// 表格做行级裁剪后 chunk 内容非全文连续子串（整段 ChunkRange 搜索失败）。
// 取 chunk 首个非空行与最后一个非空行在全文中的位置，跨度 [首行起, 尾行止]
// 覆盖 chunk 实际覆盖的原文区间（中间可能含被裁剪掉的行——locator 消费端
// 区间求交语义下超集锚无害，对齐 WeKnora sourceloc.Locators）。
// 全文单调前向游标推进（游标不回退，与 ChunkRange 同纪律）。
func LocateChunkSpan(docText, content string, cursor *int) (int, int, bool) {
	lines := strings.Split(content, "\n")
	first, last := "", ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if first == "" {
			first = t
		}
		last = t
	}
	if first == "" {
		return 0, 0, false
	}
	lo := *cursor
	if lo < 0 {
		lo = 0
	}
	if lo >= len(docText) {
		return 0, 0, false
	}
	i1 := strings.Index(docText[lo:], first)
	if i1 < 0 {
		return 0, 0, false
	}
	s := lo + i1
	// 尾行从首行之后找（同 chunk 内尾行必在首行后方；LastIndex 取最后
	// 一次出现——重复行（表格头复用）取最靠后者，跨度不至于倒挂）
	i2 := strings.LastIndex(docText[s:], last)
	if i2 < 0 {
		return 0, 0, false
	}
	e := s + i2 + len(last)
	if e > len(docText) {
		e = len(docText)
	}
	if e <= s {
		return 0, 0, false
	}
	*cursor = e
	return s, e, true
}

// sourceLocatorQuoteMax quote 展示截断上限——对齐 WeKnora
// types.SourceLocatorQuoteMax=300（capRunes：码点截断，非字节）。
const sourceLocatorQuoteMax = 300

// capQuoteRunes 按码点截断 quote（对齐 WeKnora capRunes；字节切片直发会
// 在 CJK 多字节中间截断产生非法 UTF-8）。
func capQuoteRunes(q string, max int) string {
	r := []rune(q)
	if len(r) <= max {
		return q
	}
	return string(r[:max])
}
