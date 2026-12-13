package parser

// image_docs.go 图片衍生文档统一构造（31.5l：caption/OCR 脱离原文流——
// WeKnora image_caption/image_ocr/image_vector 独立 chunk 语义）。
// parser 各格式把图片衍生物收集为 imageDocItem，统一转 reranker.Document：
// metadata 携带 source_type（kbadmin 单块保护 + chunk_type 判定键）、image_path
// （归档路径，isImageChunk/EmbedMultimodal 与前端取图消费键）、宿主定位键
// page_no/image_bbox（kbadmin SynthesizeImageLocator 消费）。

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// imageDocItem 图片衍生条目（parser 内部收集态）
type imageDocItem struct {
	// Kind 来源类型：ImageSourceCaption / ImageSourceOCR
	Kind string
	// Text caption/OCR 文本
	Text string
	// Path 归档图片路径
	Path string
	// PageNo 宿主页码（pdf/pptx；docx=0）
	PageNo int
	// ParaNo 宿主段落号（docx；其他=0）
	ParaNo int
	// BBox 宿主图 placement（pdf 有；pptx/docx= nil）
	BBox *sourceloc.BBox
}

// ──────────────────────────── 常量 ────────────────────────────
// 图片衍生 source_type 值（与 kbadmin chunking_wire 单块保护谓词、pipeline
// chunk_type 判定共享字面量）
const (
	ImageSourceCaption = "image_caption"
	ImageSourceOCR     = "image_ocr"
	ImageSourceVector  = "image_vector"
)

// ──────────────────────────── 非导出函数 ────────────────────────────
// newImageDocuments 条目 → 独立 reranker.Document 列表（ID=宿主 docID__img_N__kind；
// 文本为空仍产出——禁用态≠解析失败，13.4 isImageChunk 消费 image_path）
func newImageDocuments(docID string, items []imageDocItem) []reranker.Document {
	docs := make([]reranker.Document, 0, len(items))
	for i, it := range items {
		meta := map[string]any{
			"source_type": it.Kind,
			"image_path":  it.Path,
			"image_index": i,
		}
		if it.PageNo > 0 {
			meta["page_no"] = it.PageNo
		}
		if it.ParaNo > 0 {
			meta["para_no"] = it.ParaNo
		}
		if it.BBox != nil {
			meta["image_bbox"] = []float64{it.BBox[0], it.BBox[1], it.BBox[2], it.BBox[3]}
		}
		docs = append(docs, reranker.Document{
			ID:       fmt.Sprintf("%s__img_%d__%s", docID, i, it.Kind),
			Text:     it.Text,
			Metadata: meta,
		})
	}
	return docs
}

// imageBBoxOf placement 辅助（pdf 页图 → BBox 指针）
func imageBBoxOf(img sourceloc.PageImage) *sourceloc.BBox {
	b := img.BBox
	return &b
}
