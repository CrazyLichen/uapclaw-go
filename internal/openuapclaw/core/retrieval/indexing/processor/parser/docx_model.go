package parser

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	_ "golang.org/x/image/webp" // webp 解码器副作用注册
)

// ──────────────────────────── 结构体 ────────────────────────────

// docxModel DOCX 解析中间模型（stdlib 自研，非导出）。
// 持有 zip 解包后的部件字节与三张解析表，为 WordParser 提供四保真点数据：
//  1. 保序块遍历（parseBlocks）
//  2. 样式名（styleName + babelFishInternal2UI）
//  3. 合并单元格（rowCells 展开）
//  4. paragraph.text（paragraphText 拼装）
//
// 对齐 python-docx Document 的读侧子集（word_parser.py 实际消费面）。
type docxModel struct {
	// docBytes word/document.xml 原始字节
	docBytes []byte
	// styles styleId → w:name（styles.xml 的 w:style 表）
	styles map[string]string
	// styleOutline styleId → outlineLvl（styles.xml 的 w:outlineLvl；未定义不入表）
	styleOutline map[string]int
	// styleBased styleId → basedOn styleId（样式继承链）
	styleBased map[string]string
	// rels rId → target（word/_rels/document.xml.rels 的关系表）
	rels map[string]string
	// files zip 全部部件（图片按 rels target 查字节）
	files map[string][]byte
	// docDir document.xml 所在目录（media 路径拼接基准，通常 "word"）
	docDir string
}

// docxBlock 文档块（段落或表格）。
// 对齐 python-docx iter_inner_content 的保序产出（Paragraph|Table 交替）。
type docxBlock struct {
	// kind 块类型："para" | "table"
	kind string
	// text 段落文本（paragraph.text 语义；表格块为空）
	text string
	// styleID 段落样式 ID（w:pStyle@w:val；无样式空串）
	styleID string
	// styleUI 样式 UI 名（w:name 经 BabelFish；无样式空串）
	styleUI string
	// rows 表格行（合并单元格展开后的网格；段落块为 nil）
	rows [][]string
	// paraXML 段落原始 XML 字节（图片提取用，EncodeToken 重建）
	paraXML []byte
	// outlineLvl 段落自身 w:outlineLvl（pPr 直属；无 = -1）
	outlineLvl int
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// docxMainNS wml 主命名空间
	docxMainNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	// docxRelNS r 命名空间（r:id/r:embed 属性）
	docxRelNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	// docxDrawingNS a 命名空间（a:blip）
	docxDrawingNS = "http://schemas.openxmlformats.org/drawingml/2006/main"
	// docxRelTypeStyles styles 关系类型
	docxRelTypeStyles = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles"
	// docxStylesRelKey styles 关系 target 的表内专用键
	//（rels 表 rId 与 target 多对一共存，styles target 单独记一键便于按类型取）
	docxStylesRelKey = "__styles__"
)

// docxTextRun run 级文本段（2026-12-14 对齐 WeKnora markitdown 实际输出：
// 粗体 run 包 **、超链接保 [text](target)；此前纯文本提取丢失两 类格式）。
// Link 非空 = 该段整体是一个超链接（anchor → "#anchor"、外链 → rels target）。
type docxTextRun struct {
	// Text run 文本（w:t/w:tab/w:br 语义；br → "\n"、tab → "\t"）
	Text string
	// Bold 直接 run 粗体（w:rPr/w:b 且 val 非 false/0/off；不做样式继承解析）
	Bold bool
	// Link 超链接目标（空 = 普通文本段）
	Link string
}

// docxRunsBuilder 流式 run 收集器（parseParagraphBlock/parseTableBlock 共用）。
// 事件接口对应 w:r/w:b/w:hyperlink 生命周期；flushRun 按 run 边界切段，
// 相邻同格式段在 renderDocxRuns 出口合并（docx run 常按拼写检查/格式编辑
// 碎片化，逐 run 包 ** 会产出 **任务**​**编号** 连缀噪声）。
type docxRunsBuilder struct {
	// runs 已收段（含中性的 tab/br 分隔段）
	runs []docxTextRun
	// cur 当前 run 的累积文本
	cur strings.Builder
	// curBold 当前 run 是否粗体（w:rPr/w:b 直属；pPr 内的 b 不计入——由
	// 调用方 inRun 守卫）
	curBold bool
	// link 当前超链接目标（"" = 不在链接内）
	link string
	// linkStart 链接起始段下标（endLink 时回卷合并）
	linkStart int
	// inLink 是否在 w:hyperlink 内
	inLink bool
}

// startRun 进入新 w:r（重置粗体状态）。
func (b *docxRunsBuilder) startRun() {
	b.flushRun()
	b.curBold = false
}

// setBold 处理 w:b（w:val 缺省 = 粗体；false/0/off = 非粗体）。
func (b *docxRunsBuilder) setBold(te xml.StartElement) {
	val := ""
	for _, a := range te.Attr {
		if a.Name.Local == "val" {
			val = a.Value
		}
	}
	b.curBold = val != "false" && val != "0" && val != "off"
}

// addText 追加 w:t 文本（按当前 run 格式）。
func (b *docxRunsBuilder) addText(s string) { b.cur.WriteString(s) }

// addNeutral 追加中性分隔（tab → "\t"、br → "\n"）——独占一段不带粗体，
// 避免粗体包裹吞掉分隔符。
func (b *docxRunsBuilder) addNeutral(s string) {
	b.flushRun()
	b.runs = append(b.runs, docxTextRun{Text: s})
}

// addBreak cell 内段落分隔（原 cellText "\n" 语义）。
func (b *docxRunsBuilder) addBreak() {
	if b.hasContent() {
		b.addNeutral("\n")
	}
}

// hasContent 是否已有任何文本段。
func (b *docxRunsBuilder) hasContent() bool {
	return b.cur.Len() > 0 || len(b.runs) > 0
}

// startLink 进入 w:hyperlink（target 已由调用方解析：anchor → "#anchor"、
// r:id → rels target）。
func (b *docxRunsBuilder) startLink(target string) {
	b.flushRun()
	b.inLink, b.link, b.linkStart = true, target, len(b.runs)
}

// endLink 离开 w:hyperlink：链接内各段合并为单 Link 段（内层文本保留粗体
// 标记；markitdown TOC 输出为纯文本，粗体链接罕见，保留内层格式无损）。
func (b *docxRunsBuilder) endLink() {
	b.flushRun()
	if !b.inLink {
		return
	}
	inner := renderDocxRuns(b.runs[b.linkStart:])
	b.runs = append(b.runs[:b.linkStart], docxTextRun{Text: inner, Link: b.link})
	b.inLink, b.link = false, ""
}

// flushRun 收束当前 run 文本段。
func (b *docxRunsBuilder) flushRun() {
	if b.cur.Len() == 0 {
		return
	}
	t := b.cur.String()
	b.cur.Reset()
	b.runs = append(b.runs, docxTextRun{Text: t, Bold: b.curBold})
}

// render 收束并渲染为 markdown 文本。
func (b *docxRunsBuilder) render() string {
	b.flushRun()
	return renderDocxRuns(b.runs)
}

// renderDocxRuns 段列表渲染：相邻同 (Bold, Link) 段合并；Link 段 →
// [text](target)；Bold 段 → **text**（纯空白文本不包裹，避免 ** ** 噪声）。
func renderDocxRuns(runs []docxTextRun) string {
	var out strings.Builder
	for i := 0; i < len(runs); {
		j := i
		for j < len(runs) && runs[j].Bold == runs[i].Bold && runs[j].Link == runs[i].Link {
			j++
		}
		var text strings.Builder
		for k := i; k < j; k++ {
			text.WriteString(runs[k].Text)
		}
		t := text.String()
		switch {
		case runs[i].Link != "":
			out.WriteString("[" + t + "](" + runs[i].Link + ")")
		case runs[i].Bold && strings.TrimSpace(t) != "":
			out.WriteString("**" + t + "**")
		default:
			out.WriteString(t)
		}
		i = j
	}
	return out.String()
}

// hyperlinkTarget 解析 w:hyperlink 目标：w:anchor → "#anchor"（文档内锚，
// markitdown TOC 形态）；r:id → rels 表 target（外链 URL）；都缺 = 空串
// （空目标按普通文本渲染）。
func (dm *docxModel) hyperlinkTarget(te xml.StartElement) string {
	anchor, rID := "", ""
	for _, a := range te.Attr {
		switch a.Name.Local {
		case "anchor":
			anchor = a.Value
		case "id":
			rID = a.Value
		}
	}
	if anchor != "" {
		return "#" + anchor
	}
	if rID != "" {
		return dm.rels[rID]
	}
	return ""
}

// parseTableBlock 消费一个 w:tbl 元素到结束，产出网格展开的表格块。
// 对齐 python-docx Table.rows → row.cells 语义：
//   - gridSpan：cell 横向重复 N 次（同内容）
//   - vMerge restart：本格是纵向合并 master 起点
//   - vMerge 续格（无 val 或 val="continue"）：回填所在列上方最近 master
//     的已拼装文本（python-docx「续格 cell 与 master 指向同一 tc」+ WeKnora
//     fill_vertical_merged_cells_docx 同款填充语义，2026-12-14 拍板对齐
//     markitdown 实际输出——此前折叠哨兵口径作废）
func (dm *docxModel) parseTableBlock(dec *xml.Decoder, start xml.StartElement) docxBlock {
	_ = start // w:tbl 起始无属性消费
	blk := docxBlock{kind: "table"}
	// 行级状态
	var rows [][]string
	var curRow []string
	// 上一已保留行的格文本（vMerge 续格回填源）
	var prevRow []string
	// 列位置跟踪（gridSpan 展开后）
	curCol := 0

	depth := 1
	// cell 级状态
	var rb *docxRunsBuilder
	var gridSpan int
	var vMergeVal string
	var hasVMerge bool
	var inRun bool
	inCell := false

	endCell := func() {
		if !inCell {
			return
		}
		text := ""
		if rb != nil {
			text = rb.render()
		}
		span := gridSpan
		if span < 1 {
			span = 1
		}
		if hasVMerge && vMergeVal != "restart" {
			// vMerge 续格：回填所在列上方最近 master 文本（越界列回空串）
			val := ""
			if curCol < len(prevRow) {
				val = prevRow[curCol]
			}
			for i := 0; i < span; i++ {
				curRow = append(curRow, val)
				curCol++
			}
		} else {
			for i := 0; i < span; i++ {
				curRow = append(curRow, text)
			}
			curCol += span
		}
		inCell = false
		rb = nil
		gridSpan = 0
		vMergeVal = ""
		hasVMerge = false
		inRun = false
	}

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch te := tok.(type) {
		case xml.StartElement:
			depth++
			switch te.Name.Local {
			case "tr":
				curRow = []string{}
				curCol = 0
			case "tc":
				endCell()
				inCell = true
				rb = &docxRunsBuilder{}
				gridSpan = 0
				vMergeVal = ""
				hasVMerge = false
				inRun = false
			case "gridSpan":
				for _, a := range te.Attr {
					if a.Name.Local == "val" {
						if n, err := strconv.Atoi(a.Value); err == nil {
							gridSpan = n
						}
					}
				}
			case "p":
				// cell 内新段落：python-docx Cell.text = "\n".join(段落文本)
				if inCell {
					rb.addBreak()
				}
			case "r":
				if inCell {
					inRun = true
					rb.startRun()
				}
			case "b":
				if inCell && inRun {
					rb.setBold(te)
				}
			case "hyperlink":
				if inCell {
					rb.startLink(dm.hyperlinkTarget(te))
				}
			case "vMerge":
				hasVMerge = true
				for _, a := range te.Attr {
					if a.Name.Local == "val" {
						vMergeVal = a.Value
					}
				}
			case "t":
				if inCell {
					if txt, err := dec.Token(); err == nil {
						if cd, ok := txt.(xml.CharData); ok {
							rb.addText(string(cd))
						}
					}
				}
			case "tab":
				if inCell {
					rb.addNeutral("\t")
				}
			case "br":
				if inCell {
					rb.addNeutral("\n")
				}
			}
		case xml.EndElement:
			depth--
			switch te.Name.Local {
			case "r":
				if inCell {
					inRun = false
					rb.flushRun()
				}
			case "hyperlink":
				if inCell {
					rb.endLink()
				}
			case "tc":
				endCell()
			case "tr":
				if curRow != nil {
					rows = append(rows, curRow)
					prevRow = append([]string(nil), curRow...)
					curRow = nil
				}
			case "tbl":
				if depth == 0 {
					blk.rows = rows
					return blk
				}
			}
		}
	}
	blk.rows = rows
	return blk
}

// extractImages 从段落 XML 提取图片并落盘。
// 对齐 Python _extract_images_from_paragraph 逐字语义：
//  1. 段落元素内 findall(".//a:blip")——Go token 流扫描（blip 无嵌套 blip，等效）
//  2. r:embed 空 → continue
//  3. media 字节不存在 → Python related_parts.get 返回 None 跳过（不炸）
//  4. 解码失败 → error 向上传播（对齐 Image.open 抛异常炸整篇）
//  5. RGBA/P → RGB（PIL convert 语义；Go draw.Draw 到 RGBA 画布再 png.Encode）
//  6. 落盘命名 images/{filename}__para_{n}__img_{i}.png
func (dm *docxModel) extractImages(paraXML []byte, filename string, paragraphNum int, outputDir string) ([]string, error) {
	var images []string
	imagesPerParagraph := 0

	// token 流扫描找所有 a:blip 节点的 r:embed 属性
	dec := xml.NewDecoder(bytes.NewReader(paraXML))
	var blipEmbeds []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "blip" {
			for _, a := range se.Attr {
				if a.Name.Local == "embed" {
					blipEmbeds = append(blipEmbeds, a.Value)
				}
			}
		}
	}

	for _, rEmbed := range blipEmbeds {
		if rEmbed == "" {
			continue
		}
		data, ok := dm.mediaBytes(rEmbed)
		if !ok {
			// 对齐 Python image_part 为 None 跳过（不炸）
			continue
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			// 单图失败跳过不炸整篇（对齐 WeKnora docx_parser.py:443-467——
			// UnrecognizedImageError → warning "Skipping image" → return None，
			// Image.open 外层 except Exception 亦 return None；WMF/EMF 等
			// Go 不支持的格式丢一张图，其余内容照常解析）
			logger.Warn(logComponent).
				Str("r_embed", rEmbed).
				Str("file_name", filename).
				Int("paragraph_num", paragraphNum).
				Str("format_error", err.Error()).
				Msg("unrecognized image format, skipping image")
			continue
		}
		// RGBA/P → RGB：Go 统一转 RGBA 画布（png/jpeg/gif 注册由各包 init 完成）
		rgb := toRGBImage(img)
		if err := os.MkdirAll(outputDir, 0o755); err != nil {
			return nil, err
		}
		imagePath := filepath.Join(outputDir, fmt.Sprintf("%s__para_%d__img_%d.png", filename, paragraphNum, imagesPerParagraph))
		f, err := os.Create(imagePath)
		if err != nil {
			return nil, err
		}
		if err := png.Encode(f, rgb); err != nil {
			_ = f.Close()
			return nil, err
		}
		_ = f.Close()
		images = append(images, imagePath)
		imagesPerParagraph++
	}
	return images, nil
}

// ──────────────────────────── 全局变量 ────────────────────────────
// babelFishUI python-docx BabelFish 内部名 → UI 名转换表。
// Python: docx/styles/__init__.py BabelFish.ui_style_names（style_aliases
// 12 对反转，逐字复制：Caption/Footer/Header/Heading 1..9）
var babelFishUI = map[string]string{
	"caption":   "Caption",
	"footer":    "Footer",
	"header":    "Header",
	"heading 1": "Heading 1",
	"heading 2": "Heading 2",
	"heading 3": "Heading 3",
	"heading 4": "Heading 4",
	"heading 5": "Heading 5",
	"heading 6": "Heading 6",
	"heading 7": "Heading 7",
	"heading 8": "Heading 8",
	"heading 9": "Heading 9",
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// loadDocxModel 打开 DOCX zip 并解析三部件。
// 部件缺失容忍度对齐 python-docx：document.xml 缺失 → error（打开即失败，
// 外层软失败）；styles.xml/rels 缺失 → 空表（python-docx 容忍无样式文档）。
func loadDocxModel(filePath string) (*docxModel, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()

	dm := &docxModel{
		styles:       map[string]string{},
		styleOutline: map[string]int{},
		styleBased:   map[string]string{},
		rels:         map[string]string{},
		files:        map[string][]byte{},
	}

	// 全量解包到内存（fixture 级文档 KB 量级；python-docx 也是惰性但读侧等效）
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %s: %w", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read zip entry %s: %w", f.Name, err)
		}
		// zip 条目名统一正斜杠（Windows 产物容错）
		name := strings.ReplaceAll(f.Name, "\\", "/")
		dm.files[name] = data
	}

	docBytes, ok := dm.files["word/document.xml"]
	if !ok {
		return nil, fmt.Errorf("word/document.xml not found in docx")
	}
	dm.docBytes = docBytes
	dm.docDir = "word"

	// rels：word/_rels/document.xml.rels（缺失容忍）
	if relsBytes, ok := dm.files["word/_rels/document.xml.rels"]; ok {
		if err := dm.parseRels(relsBytes); err != nil {
			return nil, err
		}
	}

	// styles：rel target 解析（对齐 python-docx 经 document.xml.rels 找 styles part）
	if target, ok := dm.relsByType(docxRelTypeStyles); ok {
		stylePath := joinDocPath(dm.docDir, target)
		if styleBytes, ok := dm.files[stylePath]; ok {
			if err := dm.parseStyles(styleBytes); err != nil {
				return nil, err
			}
		}
	}
	return dm, nil
}

// parseRels 解析关系表。
// Python: docx.opc.package 惰性解析；Go 直接全量建表。
func (dm *docxModel) parseRels(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "Relationship" {
			id, target, relType := "", "", ""
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "Id":
					id = a.Value
				case "Target":
					target = a.Value
				case "Type":
					relType = a.Value
				}
			}
			if id != "" && target != "" {
				// rId → target（hyperlink 外链与 styles/image 关系共用表）
				dm.rels[id] = target
				if relType == docxRelTypeStyles {
					dm.rels[docxStylesRelKey] = target
				}
			}
		}
	}
}

// parseStyles 解析 styles.xml 的 w:style → styleId/w:name 表，
// 附带 outlineLvl 与 basedOn 继承表（标题提升用）。
func (dm *docxModel) parseStyles(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var inStyle bool
	var styleID, styleName, basedOn string
	var outline int
	hasOutline := false
	flush := func() {
		if inStyle && styleID != "" {
			if styleName != "" {
				dm.styles[styleID] = styleName
			}
			if hasOutline {
				dm.styleOutline[styleID] = outline
			}
			if basedOn != "" {
				dm.styleBased[styleID] = basedOn
			}
		}
		inStyle, styleID, styleName, basedOn = false, "", "", ""
		outline, hasOutline = 0, false
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			flush()
			return nil
		}
		if err != nil {
			return err
		}
		switch elem := tok.(type) {
		case xml.StartElement:
			switch elem.Name.Local {
			case "style":
				flush()
				inStyle = true
				for _, a := range elem.Attr {
					if a.Name.Local == "styleId" {
						styleID = a.Value
					}
				}
			case "name":
				if inStyle {
					for _, a := range elem.Attr {
						if a.Name.Local == "val" {
							styleName = a.Value
						}
					}
				}
			case "basedOn":
				if inStyle {
					for _, a := range elem.Attr {
						if a.Name.Local == "val" {
							basedOn = a.Value
						}
					}
				}
			case "outlineLvl":
				if inStyle {
					for _, a := range elem.Attr {
						if a.Name.Local == "val" {
							if n, err := strconv.Atoi(a.Value); err == nil {
								outline = n
								hasOutline = true
							}
						}
					}
				}
			}
		case xml.EndElement:
			if elem.Name.Local == "style" {
				flush()
			}
		}
	}
}

// styleOutlineLvl 解析段落的大纲级别：pPr 直属 outlineLvl 优先，否则沿
// 样式 basedOn 继承链找（WPS/Word 自定义标题样式的承载点）。无 = -1。
func (dm *docxModel) styleOutlineLvl(blk docxBlock) int {
	if blk.outlineLvl >= 0 {
		return blk.outlineLvl
	}
	styleID := blk.styleID
	for hop := 0; styleID != "" && hop < 8; hop++ {
		if lvl, ok := dm.styleOutline[styleID]; ok {
			return lvl
		}
		next, ok := dm.styleBased[styleID]
		if !ok {
			return -1
		}
		styleID = next
	}
	return -1
}

// styleName 返回 styleId 对应的原始 w:name（BabelFish 输入侧）。
func (dm *docxModel) styleName(styleID string) string {
	return dm.styles[styleID]
}

// relsByType 按 rel 类型取 target（仅 styles 用）。
func (dm *docxModel) relsByType(relType string) (string, bool) {
	_ = relType // 当前仅 styles 一类需要按类型取（表内专用键已建）
	if t, ok := dm.rels[docxStylesRelKey]; ok {
		return t, true
	}
	return "", false
}

// mediaTarget 返回 rId 的 media target（r:embed 查询）。
func (dm *docxModel) mediaTarget(rID string) string {
	return dm.rels[rID]
}

// mediaBytes 按 rels target 取图片字节（word/ 前缀拼接）。
func (dm *docxModel) mediaBytes(rID string) ([]byte, bool) {
	target := dm.rels[rID]
	if target == "" {
		return nil, false
	}
	data, ok := dm.files[joinDocPath(dm.docDir, target)]
	return data, ok
}

// joinDocPath 拼接 docDir 与 rel target（"/media/x.png" 与 "media/x.png" 均兼容）。
func joinDocPath(dir, target string) string {
	t := strings.TrimPrefix(target, "/")
	if dir == "" {
		return t
	}
	return dir + "/" + t
}

// parseBlocks 保序块遍历（对齐 python-docx iter_inner_content）。
// w:body 直接子元素中的 w:p/w:tbl 按文档序交替产出；嵌套在其他元素内
// 的段落/表格（如 textbox）不产出（python-docx 同款只遍历 body 直下块）。
func (dm *docxModel) parseBlocks() []docxBlock {
	var blocks []docxBlock
	dec := xml.NewDecoder(bytes.NewReader(dm.docBytes))
	// 手写深度跟踪（StartElement/EndElement 配对计数）
	depth := 0
	const bodyDepth = 2 // w:document(1) > w:body(2)
	for {
		tok, err := dec.Token()
		if err != io.EOF && err != nil {
			return blocks
		}
		if err == io.EOF {
			return blocks
		}
		switch te := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == bodyDepth+1 && te.Name.Local == "p" {
				blocks = append(blocks, dm.parseParagraphBlock(dec, te))
				// parseParagraphBlock 消费到 </w:p>，深度回到 bodyDepth
				depth = bodyDepth
			} else if depth == bodyDepth+1 && te.Name.Local == "tbl" {
				blocks = append(blocks, dm.parseTableBlock(dec, te))
				depth = bodyDepth
			}
		case xml.EndElement:
			depth--
		}
	}
}

// parseParagraphBlock 消费一个 w:p 元素到结束，产出段落块。
// 同遍历完成四件事：text 拼装（run 级收集——粗体包 **、hyperlink 保
// [text](target)，2026-12-14 对齐 WeKnora markitdown 实际输出）、
// styleID 提取（w:pStyle）、outlineLvl 提取、paraXML 重建（EncodeToken
// 重建原始字节，保证图片提取时能对 paraXML 再跑一次独立 xml.Decoder 找
// a:blip）。
func (dm *docxModel) parseParagraphBlock(dec *xml.Decoder, start xml.StartElement) docxBlock {
	blk := docxBlock{kind: "para", outlineLvl: -1}
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	_ = enc.EncodeToken(start)
	rb := &docxRunsBuilder{}
	// 段落深度（1 = w:p 自身）；inRun 守卫 pPr 内的 w:b 误入粗体状态
	depth := 1
	inRun := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch te := tok.(type) {
		case xml.StartElement:
			depth++
			_ = enc.EncodeToken(te)
			switch te.Name.Local {
			case "pStyle":
				for _, a := range te.Attr {
					if a.Name.Local == "val" {
						blk.styleID = a.Value
					}
				}
			case "outlineLvl":
				// 段落直属大纲级别（WPS/Word 自定义标题样式的承载点）
				for _, a := range te.Attr {
					if a.Name.Local == "val" {
						if n, err := strconv.Atoi(a.Value); err == nil {
							blk.outlineLvl = n
						}
					}
				}
			case "r":
				inRun = true
				rb.startRun()
			case "b":
				if inRun {
					rb.setBold(te)
				}
			case "hyperlink":
				rb.startLink(dm.hyperlinkTarget(te))
			case "t":
				// 文本节点：读 CharData（w:t 是叶子，StartElement 后紧跟
				// CharData 再 EndElement；空 <w:t></w:t> 时 cd 断言失败不追加，
				// 由通用 EndElement 分支处理闭合）
				if txt, err := dec.Token(); err == nil {
					if cd, ok := txt.(xml.CharData); ok {
						rb.addText(string(cd))
						_ = enc.EncodeToken(cd)
					}
				}
			case "tab":
				rb.addNeutral("\t")
			case "br":
				rb.addNeutral("\n")
			}
		case xml.EndElement:
			depth--
			_ = enc.EncodeToken(te)
			switch te.Name.Local {
			case "r":
				inRun = false
				rb.flushRun()
			case "hyperlink":
				rb.endLink()
			}
			if depth == 0 {
				_ = enc.Flush()
				blk.paraXML = buf.Bytes()
				blk.text = rb.render()
				// 样式名解析（BabelFish UI 名）
				blk.styleUI = dm.styleUI(blk.styleID)
				return blk
			}
		default:
			// CharData 等非结构 token（w:t 分支已消费其 CharData）
			_ = enc.EncodeToken(tok)
		}
	}
	return blk
}

// styleUI styleId → w:name → BabelFish UI 名（空 styleID 返回空串）。
// 对齐 python-docx paragraph.style.name：styles.xml 的内部名经
// BabelFish.internal2ui 转换（"heading 1" → "Heading 1"）。
func (dm *docxModel) styleUI(styleID string) string {
	if styleID == "" {
		return ""
	}
	internal := dm.styleName(styleID)
	if internal == "" {
		return ""
	}
	if ui, ok := babelFishUI[internal]; ok {
		return ui
	}
	return internal
}

// toRGBImage 转 RGBA 画布（≈ PIL RGBA/P convert("RGB")）。
// PIL convert("RGB") 是去 alpha；Go 解码已得具体 image 类型，统一
// draw.Draw 到 RGBA 画布（PNG 编码接受，语义等效"去模式标签"）。
func toRGBImage(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}
