package parser

// pdfcoord gomupdf 提取门面（30.3 Task2）。
// 单点收敛 gomupdf API 调用：词框/图片字节/placement 均经本文件出包，
// 后续库 API 变动只在此单点修正（spec §4 门面纪律）。

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	imagepng "image/png"
	xdraw "golang.org/x/image/draw"
	"path/filepath"

	"github.com/srijanmukherjee/gomupdf"
	"github.com/srijanmukherjee/gomupdf/experimental"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
)

// ──────────────────────────── 结构体 ────────────────────────────

// pdfPageData 单页提取产物（gomupdf 词框 + 图片）
type pdfPageData struct {
	// PageNo 页号（1 起）
	PageNo int
	// Words 词列表（读取序）
	Words []sourceloc.PageWord
	// Images 展示图片（fill order）
	Images []sourceloc.PageImage
	// RenderPNG 无文字层页渲染缓存（31.5k 扫描页 OCR 消费；nil=未渲染/有文字层）
	RenderPNG []byte
	// QualityText/QualityWords 31.5m 批 3 质量管线产物（非空时 parseWithLocators
	// 用其替代 assemblePageText——分栏/标题/清理后的页文本与重排词）
	QualityText  string
	QualityWords []sourceloc.PageWord
	// FigureItems 矢量图区域渲染产物（31.5m 批 3；RENDER_VECTOR_FIGURES）
	FigureItems []imageDocItem
}

// ──────────────────────────── 导出函数 ────────────────────────────

// extractPDFPages 用 gomupdf 逐页提取词框与嵌入图片（placement + 字节）。
// Document 独占 MuPDF context，用后即关（gomupdf 并发纪律：每 goroutine
// 一个 Document）。
func extractPDFPages(path string) ([]pdfPageData, error) {
	doc, err := gomupdf.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open pdf: %w", err)
	}
	defer doc.Close() // 关闭失败仅资源回收语义，不覆盖主错误

	pages := make([]pdfPageData, 0, doc.PageCount())
	for i, page := range doc.Pages() {
		pd := pdfPageData{PageNo: i + 1}

		words, werr := page.Words() // 词框 = 字符 quad 并集（PDF points）
		if werr != nil {
			return nil, fmt.Errorf("page %d words: %w", i+1, werr)
		}
		for _, w := range words {
			pd.Words = append(pd.Words, sourceloc.PageWord{
				Text: w.Text,
				// gomupdf.Rect 为 {X,Y,W,H}（左上原点，y 向下）；折算为
				// [x0,y0,x1,y1] 四元组（同左上原点，pdf.js viewport 直接可用）
				BBox: sourceloc.BBox{w.BBox.X, w.BBox.Y, w.BBox.X1(), w.BBox.Y1()},
				Line: w.Line,
			})
		}

		infos, ierr := page.GetImages() // placement bbox + 原始尺寸（fill order）
		if ierr != nil {
			return nil, fmt.Errorf("page %d images: %w", i+1, ierr)
		}
		for _, info := range infos {
			extracted, derr := page.ExtractImage(info.Index)
			if derr != nil {
				return nil, fmt.Errorf("page %d image %d: %w", i+1, info.Index, derr)
			}
			if extracted == nil {
				continue
			}
			pd.Images = append(pd.Images, sourceloc.PageImage{
				BBox: sourceloc.BBox{info.BBox.X0, info.BBox.Y0, info.BBox.X1, info.BBox.Y1},
				Data: extracted.Bytes,
				Ext:  extracted.Ext,
			})
		}
		// 31.5m 批 3：质量管线（默认开；env 全关或页无 span → nil 旧行为）
		if pdfQualityEnabled() {
			if qText, qWords, _ := qualityPageText(page, pd.Words); qText != "" {
				pd.QualityText = qText
				pd.QualityWords = qWords
			}
			if lines := qualityPageLinesForExtract(page); len(lines) > 0 {
				pd.FigureItems = extractVectorFigureItems(page, lines, pd.PageNo,
					filepath.Dir(path), filepath.Base(path))
			}
			// 31.5y：图标记注入正文流（WeKnora _inject_figure_markdown_before_
			// captions 对齐——渲染完成、路径已知后注入 caption 行前）
			pd.QualityText = injectFigureMarkdownBeforeCaptionsText(pd.QualityText, pd.FigureItems)
		}
		pages = append(pages, pd)
	}
	// 31.5k：无文字层页 → 渲染 PNG 备 OCR（WeKnora 扫描页语义：渲染图片交
	// Go App VLM 提取文字；gomupdf 渲染 API 位于 experimental 子包且其 Page
	// 无导出构造器——单开一个 experimental 句柄渲染，spec §14 登记偏差）
	textless := make([]int, 0)
	for i := range pages {
		if len(pages[i].Words) == 0 {
			textless = append(textless, pages[i].PageNo-1)
		}
	}
	if len(textless) > 0 {
		if err := renderTextlessPages(path, textless, pages); err != nil {
			// 渲染整体失败软失败：无字页保持空文本（不阻塞解析）
			fmt.Printf("[pdfcoord] textless pages render failed: %v\n", err)
		}
	}
	return pages, nil
}

// renderTextlessPages 渲染指定页（0 基）为 PNG（200 DPI，long-edge 2000px 上限
// 等比缩小——WeKnora DOCREADER_PDF_RENDER_DPI/MAX_EDGE 默认值对齐）。
// experimental.Open 独占 MuPDF context（gomupdf 并发纪律：每 goroutine 一个）。
func renderTextlessPages(path string, pageIdxs []int, pages []pdfPageData) error {
	edoc, err := experimental.Open(path)
	if err != nil {
		return fmt.Errorf("experimental open: %w", err)
	}
	defer edoc.Close()
	for _, idx := range pageIdxs {
		epage, ok := pageAt(edoc, idx)
		if !ok {
			continue
		}
			pngBytes, rerr := epage.PNG(experimental.DPI(200))
		if rerr != nil {
			continue // 单页失败软失败
		}
		pngBytes, rerr = clampLongEdgePNG(pngBytes, 2000)
		if rerr != nil {
			continue
		}
		pages[idx].RenderPNG = pngBytes
	}
	return nil
}

// pageAt 按 0 基页号取 experimental.Page（Pages 返回 iter.Seq2，逐页遍历）
func pageAt(edoc *experimental.Doc, idx int) (*experimental.Page, bool) {
	i := 0
	for _, p := range edoc.Pages() {
		if i == idx {
			return p, true
		}
		i++
	}
	return nil, false
}

// clampLongEdgePNG 最长边超限时等比缩小并重编码 PNG（解码失败原样返回）
func clampLongEdgePNG(png []byte, maxEdge int) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(png))
	if err != nil {
		return png, nil // 解码失败回原图（渲染已成功，仅超限裁剪降级）
	}
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	long := w
	if h > long {
		long = h
	}
	if long <= maxEdge {
		return png, nil
	}
	scale := float64(maxEdge) / float64(long)
	nw := int(float64(w)*scale + 0.5)
	nh := int(float64(h)*scale + 0.5)
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	if err := imagepng.Encode(&buf, dst); err != nil {
		return png, nil
	}
	return buf.Bytes(), nil
}
