// Package sourceloc 提供原文定位（source_locators）的共享类型定义。
//
// 30.3 WeKnora 对标新增能力域：parser（坐标生产者）与 chunker（区间映射
// 消费者）跨层传递 sidecar 的强类型载体。放在 internal/common 使
// foundation/store/reranker（Document.SourceMaps 承载方）与
// core/retrieval/common（TextChunk.SourceLocators 承载方）都能零环引用。
// 坐标语义：bbox 为 PDF points（左上原点，y 向下），pdf.js viewport 直接可用。
//
// 传递纪律：Document.SourceMaps 仅 parser→chunker 内部使用；chunker 消费后
// 产出 TextChunk.SourceLocators（分块粒度定位），最终由 kbadmin 序列化落
// kb_chunk_meta.locators_json。坐标不进向量库 metadata。
package sourceloc

// ──────────────────────────── 枚举 ────────────────────────────

// PageWord 页内单词：文本 + 词框 + 全文区间（parser 组装期计算）
type PageWord struct {
	// Text 单词文本
	Text string
	// BBox 词框
	BBox BBox
	// Line 词所属行号（gomupdf Word.Line，行级合并分组用）
	Line int
	// ByteStart/ByteEnd 词在全文中的字节区间（半开）——仅后端内部与 chunk
	// 字节区间求交用，不出 sidecar；31.5w-fix⑤ 命名澄清：与 SourceLocator
	// 的 CharStart（码点，跨前端契约）区分
	ByteStart int
	ByteEnd   int
}

// PageImage 页内展示图片：placement bbox + 提取字节
type PageImage struct {
	// BBox 页面 placement 矩形
	BBox BBox
	// Data 原始编码字节（PNG/JPEG）
	Data []byte
	// Ext 图片编码扩展名（png/jpeg/…）
	Ext string
}

// PageMap 单页映射（pdf sidecar 元素）
type PageMap struct {
	// PageNo 页号（1 起）
	PageNo int
	// PageText 该页拼装文本（与全文组装同语义）
	PageText string
	// Words 页内单词（含 bbox/行号/全文区间）
	Words []PageWord
	// Images 页内展示图片
	Images []PageImage
}

// ParagraphMap docx 段落映射 sidecar 元素
type ParagraphMap struct {
	// Paragraph 段落号（word_parser 既有 paragraphNum 语义）
	Paragraph int
	// Text 段落拼装文本（含 caption 追加段）
	Text string
	// Quoteless 无 quote 锚（2026-12-08 表格块定位修复）：表格块的 Text 是
	// markdown 渲染文本（| a | b | 形态），与 docx-preview DOM 文本不匹配，
	// quote 复核必然落空——锚不带 quote，前端走 wholeBlockRange 整块高亮
	Quoteless bool
	// ByteStart/ByteEnd 该块文本在最终 markdown 中的字节区间（半开；-1 =
	// 未回填）。2026-12-12 对齐 WeKnora sourceloc.Index.Locators 区间求交
	// 语义：chunk 与块区间相交即出锚（此前双向包含判定在"chunk 跨多个
	// 段落（表格片段+相邻文字）"场景全部落空，实测 75/153 块无定位）
	ByteStart int
	ByteEnd   int
}

// SlideMap pptx 幻灯片映射 sidecar 元素（31.5f 新增：slide 序号 + 全文区间）
type SlideMap struct {
	// Slide 幻灯片序号（1 起，演示顺序）
	Slide int
	// Text 该页拼装文本
	Text string
	// ByteStart/ByteEnd 该页在拼装全文中的字节区间（半开；仅后端内部与 chunk
	// 字节区间求交用——31.5w-fix⑤ 命名澄清，与 SourceLocator.CharStart 码点
	// 契约区分）
	ByteStart int
	ByteEnd   int
}

// SourceMaps 解析产物 sidecar 载体（Document.SourceMaps 字段类型）。
// 格式互斥：pdf 填 Pages、docx 填 Paragraphs、pptx 填 Slides、txt/md 置
// CharRange；其余格式为 nil（无定位）。
type SourceMaps struct {
	// Pages pdf 页-词映射（nil=非 pdf 或无坐标）
	Pages []PageMap
	// Paragraphs docx 段落映射（nil=非 docx）
	Paragraphs []ParagraphMap
	// Slides pptx 幻灯片映射（nil=非 pptx）
	Slides []SlideMap
	// CharRange txt/md char_range 标记（chunk 全文区间即原文区间）
	CharRange bool
}

// SourceLocator 单条原文定位（chunk 粒度，TextChunk.SourceLocators 元素）
type SourceLocator struct {
	// Type 定位类型（LocatorType* 常量）
	Type string `json:"type"`
	// Mapping 对齐质量标志（对齐 WeKnora mapping："exact"=块文本经归一化
	// 对齐在最终文本中精确放置，前端可放心做 quote 块内收窄复核；空=legacy
	// 未精确对齐，前端退 quote 兜底路径）
	Mapping string `json:"mapping,omitempty"`
	// Partial chunk 范围存在未被任何源块覆盖的文本时整组锚打 true
	// （对齐 WeKnora Index.Locators partial 语义；前端展示"非精确"定位）
	Partial bool `json:"partial,omitempty"`
	// PageNo pdf 页号（1 起），其余类型 0
	PageNo int `json:"page_no,omitempty"`
	// LineBBoxes pdf 锚：行级合并矩形
	LineBBoxes []BBox `json:"line_bboxes,omitempty"`
	// Block docx 正文块号（1 起，正文级段落+表格序——对齐 WeKnora
	// SourceLocatorDocx 的 block 字段；2026-12-12 前为 paragraph）
	Block int `json:"block,omitempty"`
	// CharStart/CharEnd txt/md 全文**码点**区间（半开）——前端 rangeForOffsets
	// 按 code point 消费的跨端契约（31.5w-fix⑤：此前误发字节偏移，CJK 错位）
	CharStart int `json:"char_start,omitempty"`
	CharEnd   int `json:"char_end,omitempty"`
	// Slide pptx 幻灯片序号（1 起；31.5f 对齐 WeKnora slide 锚）
	Slide int `json:"slide,omitempty"`
	// Sheet xlsx/csv 工作表名（31.5f 对齐 WeKnora sheet 锚）
	Sheet string `json:"sheet,omitempty"`
	// RowStart/RowEnd 表格行区间（1 起，与电子表格应用展示行号一致）
	RowStart int `json:"row_start,omitempty"`
	RowEnd   int `json:"row_end,omitempty"`
	// Quote 引用原文（WeKnora 同款：前端高亮时页内定位句子）
	Quote string `json:"quote,omitempty"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// BBox 页面矩形 [x0, y0, x1, y1]，PDF points（左上原点，y 向下）
type BBox [4]float64

// ──────────────────────────── 常量 ────────────────────────────
// SourceLocator 类型常量（对齐 WeKnora types.SourceLocator 语义子集）
const (
	// LocatorTypeText pdf 文本锚（页码+行级 bbox）
	LocatorTypeText = "text"
	// LocatorTypeImage 图片锚（caption 块宿主：pdf=图片 placement bbox）
	LocatorTypeImage = "image"
	// LocatorTypeDocx docx 正文块号锚（2026-12-12 对齐 WeKnora
	// SourceLocatorDocx："docx"；旧值 "paragraph" 摘除，不做历史库兼容）
	LocatorTypeDocx = "docx"
	// LocatorTypeCharRange 字符区间锚（txt/md）
	LocatorTypeCharRange = "char_range"
	// LocatorTypeSlide pptx 幻灯片页锚（31.5f：对齐 WeKnora SourceLocatorSlide）
	LocatorTypeSlide = "slide"
	// LocatorTypeSheet xlsx/csv 工作表行区间锚（31.5f：对齐 WeKnora SourceLocatorSheet）
	LocatorTypeSheet = "sheet"
)
