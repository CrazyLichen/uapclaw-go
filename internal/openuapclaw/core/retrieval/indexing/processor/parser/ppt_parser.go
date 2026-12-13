package parser

// ppt_parser.go PPTX 解析器（31.5d：WeKnora docparser/anydoc_pptx 能力对齐——
// 上游 openjiuwen Python registry 无 pptx 解析器，属新能力域；产物形态与
// word_parser 同款：标题占位符转 markdown 标题，正文段落保留，切分器
// heading 感知自然生效）。
//
// 31.5h WeKnora 对齐扩展（pptx_converter/pptx_media 语义）：
//   - p:graphicFrame（表格）→ GFM md 表（与 docx tableToMarkdown 同口径）；
//   - p:pic（图片）→ 提取媒体二进制归档 → 视觉 LLM 描述 → <image_caption>
//     标签按形状文档序内联（WeKnora image-first 同语义；WMF/EMF 等不可直读
//     格式跳过并记日志——栅格化依赖 ImageMagick 不引入）。
//
// 2026-12-10 装饰图过滤（WeKnora pdf_parser EMBED_* 启发式对齐）：PPT 背景/
// 页眉 logo/小图标生出的 caption chunk 无检索价值，视觉 LLM 调用前先用免费
// 结构信号筛除——①显示面积占幻灯片比例 < pptEmbedMinAreaRatio；②像素宽高
// 任一 < pptEmbedMinPixels；③同一媒体字节 hash 出现在 ≥ pptEmbedRepeatPageFrac
// 比例的幻灯片（ceil、下限 2 页）= 跨页复用的模板装饰资产；④单文档保留上限
// pptEmbedMaxImages；⑤同页同 hash 去重。幻灯片背景（p:bg/blipFill）不是
// p:pic 形状，遍历天然不触达。
//
// PPTX（OOXML）结构：zip → ppt/slides/slide{N}.xml（幻灯片顺序按数字排序）→
// p:cSld/p:spTree 下 p:sp（形状）/p:graphicFrame（表格）/p:pic（图片）按文档
// 序混排 → rels（ppt/slides/_rels/slideN.xml.rels）解析 r:embed → ppt/media/*。
// 标题映射：ph type ∈ {title, ctrTitle} → "# 文本"；secTitle → "## 文本"；
// 正文段落按 lvl 前缀缩进 + 列表标记（对齐大纲语义）。

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 结构体 ────────────────────────────

// PptParser PPTX 解析器。
type PptParser struct {
	// BaseParser 默认适配器
	*BaseParser
}

// shapeXML p:sp 子集。
type shapeXML struct {
	NvSpPr struct {
		NvPr struct {
			Ph struct {
				Type string `xml:"type,attr"`
			} `xml:"ph"`
		} `xml:"nvPr"`
	} `xml:"nvSpPr"`
	TxBody struct {
		Paras []paraXML `xml:"p"`
	} `xml:"txBody"`
}

// graphicFrameXML p:graphicFrame 子集（表格；合并单元格 gridSpan/vMerge 拍平
// ——对齐 WeKnora markitdown 转换粒度）。
// 2026-12-12 真实文件缺陷修复：a:tbl 位于 graphicFrame > a:graphic >
// a:graphicData 三层之下（python-pptx/Office 真实产物），此前 xml:"tbl"
// 只匹配直接子元素 → 真实 pptx 表格全部静默丢失（fixture 无表格未暴露）。
type graphicFrameXML struct {
	Tbl struct {
		Tr []struct {
			Tc []struct {
				TxBody struct {
					Paras []paraXML `xml:"p"`
				} `xml:"txBody"`
			} `xml:"tc"`
		} `xml:"tr"`
	} `xml:"graphic>graphicData>tbl"`
}

// picXML p:pic 子集（图片；r:embed 指向 rels 中的媒体条目；spPr/xfrm/ext
// 提供显示尺寸 EMU——装饰图面积比过滤消费）。
type picXML struct {
	BlipFill struct {
		Blip struct {
			Embed string `xml:"embed,attr"`
		} `xml:"blip"`
	} `xml:"blipFill"`
	SpPr struct {
		Xfrm struct {
			Ext struct {
				Cx int `xml:"cx,attr"`
				Cy int `xml:"cy,attr"`
			} `xml:"ext"`
		} `xml:"xfrm"`
	} `xml:"spPr"`
}

// presXML ppt/presentation.xml 子集（sldSz 幻灯片画布尺寸 EMU——面积比分母）。
type presXML struct {
	SldSz struct {
		Cx int `xml:"cx,attr"`
		Cy int `xml:"cy,attr"`
	} `xml:"sldSz"`
}

// picPlacement 单个图片实例的过滤判定输入（对应 WeKnora _select_embedded_images
// 的 meta dict：page/width/height/area_ratio/hash）。
type picPlacement struct {
	slideN    int
	mediaPath string
	hash      string
	pixelW    int
	pixelH    int
	areaRatio float64 // 显示面积 / 幻灯片面积；画布或 xfrm 缺失时 0（不过滤）
	data      []byte  // 媒体字节（收集期读入，过滤后复用归档，避免二次 IO）
}

// paraXML a:p 段落子集。
type paraXML struct {
	// PPr 段落属性（a:pPr@lvl 大纲缩进级别，0 基）
	PPr struct {
		Lvl int `xml:"lvl,attr"`
	} `xml:"pPr"`
	// Texts a:t 文本 run 集合（同段拼接）
	Texts []string `xml:"r>t"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// slideRels 幻灯片 rels 映射（r:embed → zip 内媒体路径）
type slideRels map[string]string

// ──────────────────────────── 常量 ────────────────────────────
// 装饰图过滤阈值（WeKnora docreader/parser/pdf_parser.py EMBED_* 默认值对齐；
// 本仓不加 env 开关，值即对齐基准）。
const (
	// pptEmbedMinPixels 像素宽高任一低于此值视为装饰（图标/分隔线）
	pptEmbedMinPixels = 80
	// pptEmbedMinAreaRatio 显示面积占幻灯片画布比例低于此值视为装饰
	pptEmbedMinAreaRatio = 0.01
	// pptEmbedRepeatPageFrac 同一媒体出现在 ≥ 该比例的幻灯片（ceil、下限 2 页）
	// 视为跨页复用的模板资产（背景/页眉 logo）
	pptEmbedRepeatPageFrac = 0.5
	// pptEmbedMaxImages 单文档保留图片上限
	pptEmbedMaxImages = 50
)

// ──────────────────────────── 全局变量 ────────────────────────────
// 编译期断言 PptParser 实现 Parser
var _ Parser = (*PptParser)(nil)

// slideFileRe 幻灯片文件名（ppt/slides/slide{N}.xml）
var slideFileRe = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

// slideRelsRe 幻灯片 rels 文件名（ppt/slides/_rels/slideN.xml.rels）
var slideRelsRe = regexp.MustCompile(`^ppt/slides/_rels/(slide\d+\.xml)\.rels$`)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewPptParser 构造 PptParser。
func NewPptParser() (*PptParser, error) {
	p := &PptParser{}
	bp, err := NewBaseParser(p)
	if err != nil {
		return nil, err
	}
	p.BaseParser = bp
	return p, nil
}

// ParseContent 解析 PPTX 为 markdown 文本（标题占位符 → # 标记；整体软失败
// 对齐 word_parser 语义：error → Error 日志 + 空串）。
func (p *PptParser) ParseContent(ctx context.Context, filePath string, llmClient *llm.Model) (string, error) {
	content, _, _, err := parsePptx(ctx, filePath, NewImageCaptioner(llmClient), "")
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", filePath).
			Err(err).
			Msg("failed to parse PPTX")
		return "", nil
	}
	return content, nil
}

// Parse 解析文档并注入 slide sidecar（31.5f：幻灯片序号+全文区间，对齐 WeKnora
// slide 锚；char_range 保留兜底）。
func (p *PptParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	content, slides, imageDocs, err := parsePptx(ctx, doc, NewImageCaptioner(o.LLMClient, o.CaptionLanguage), o.DocID)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", doc).
			Err(err).
			Msg("failed to parse PPTX")
		return []reranker.Document{}, nil
	}
	// 31.5l：caption 独立 Document 并列返回
	docs := []reranker.Document{}
	if content != "" {
		docs = append(docs, reranker.Document{
			ID:         o.DocID,
			Text:       content,
			Metadata:   map[string]any{},
			SourceMaps: &sourceloc.SourceMaps{Slides: slides, CharRange: true},
		})
	}
	docs = append(docs, imageDocs...)
	return docs, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// init 注册到 registry（.ppt 旧版二进制格式不支持——明确留白，提示转存 pptx）。
func init() {
	RegisterParser([]string{".pptx", ".PPTX"}, func() Parser {
		p, _ := NewPptParser()
		return p
	})
}

// parsePptx PPTX 解析主体（非导出，便于单测直接驱动）：
// zip 展开 → 幻灯片按序号排序 → spTree 按**文档序**提取 p:sp（标题/正文）/
// p:graphicFrame（md 表）/p:pic（归档+视觉描述 <image_caption> 内联）→
// 后向游标按行归页产出 SlideMap。
func parsePptx(ctx context.Context, filePath string, captioner *ImageCaptioner, hostDocID string) (string, []sourceloc.SlideMap, []reranker.Document, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return "", nil, nil, fmt.Errorf("open pptx zip: %w", err)
	}
	defer func() { _ = zr.Close() }()

	// 媒体条目按名索引（p:pic r:embed 解引用）
	mediaByName := map[string]*zip.File{}
	relsBySlide := map[string]slideRels{}
	// 幻灯片画布尺寸 EMU（面积比过滤分母；缺失时面积过滤跳过）
	var slideW, slideH int
	for _, f := range zr.File {
		if f.Name == "ppt/presentation.xml" {
			raw, perr := readZipFile(f)
			if perr == nil {
				var pres presXML
				if uerr := xml.Unmarshal(raw, &pres); uerr == nil {
					slideW, slideH = pres.SldSz.Cx, pres.SldSz.Cy
				}
			}
			continue
		}
		if strings.HasPrefix(f.Name, "ppt/media/") {
			mediaByName[f.Name] = f
		}
		if m := slideRelsRe.FindStringSubmatch(f.Name); m != nil {
			rels, rerr := readSlideRels(f)
			if rerr != nil {
				logger.Warn(logComponent).Str("rels", f.Name).Err(rerr).Msg("slide rels parse failed")
				continue
			}
			// 键与幻灯片条目 zip 路径对齐（m[1] = slideN.xml）
			relsBySlide["ppt/slides/"+m[1]] = rels
		}
	}

	// 收集幻灯片文件并按序号排序
	type slideFile struct {
		n int
		f *zip.File
	}
	slideFiles := make([]slideFile, 0)
	for _, f := range zr.File {
		if m := slideFileRe.FindStringSubmatch(f.Name); m != nil {
			n := 0
			for _, ch := range m[1] {
				n = n*10 + int(ch-'0')
			}
			slideFiles = append(slideFiles, slideFile{n: n, f: f})
		}
	}
	if len(slideFiles) == 0 {
		return "", nil, nil, fmt.Errorf("no slides found in %s", filepath.Base(filePath))
	}
	sort.Slice(slideFiles, func(i, j int) bool { return slideFiles[i].n < slideFiles[j].n })

	baseName := filepath.Base(filePath)
	baseDir := filepath.Dir(filePath)
	lines := make([]string, 0, 64)
	// lineSlide 每行归属的幻灯片序号（0=分隔空行，不归属任何页）
	lineSlide := make([]int, 0, 64)
	// pendingCaptions 行下标 → 归档图片路径（描述二阶段回填，保持文档序）
	captionPaths := make([]string, 0)
	captionSlideNo := make([]int, 0)
	// picCandidates 图片实例清单（先收集后过滤：装饰图判定需要跨页复用
	// 统计，归档与 caption 延后到过滤后按文档序执行）
	picCandidates := make([]picPlacement, 0)

	for _, sf := range slideFiles {
		if len(lines) > 0 {
			lines = append(lines, "") // 幻灯片之间空行分隔（markdown 块语义）
			lineSlide = append(lineSlide, 0)
		}
		raw, err := readZipFile(sf.f)
		if err != nil {
			return "", nil, nil, fmt.Errorf("read slide %d: %w", sf.n, err)
		}
		rels := relsBySlide[sf.f.Name]
		addLine := func(line string) {
			lines = append(lines, line)
			lineSlide = append(lineSlide, sf.n)
		}
		// 文档序遍历 spTree 子元素（sp/graphicFrame/pic 混排保序）
		dec := xml.NewDecoder(bytes.NewReader(raw))
		for {
			tok, terr := dec.Token()
			if terr == io.EOF {
				break
			}
			if terr != nil {
				return "", nil, nil, fmt.Errorf("tokenize slide %d: %w", sf.n, terr)
			}
			se, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			switch se.Name.Local {
			case "sp":
				var sp shapeXML
				if err := dec.DecodeElement(&sp, &se); err != nil {
					logger.Warn(logComponent).Int("slide", sf.n).Err(err).Msg("slide shape decode failed")
					continue
				}
				phType := strings.ToLower(sp.NvSpPr.NvPr.Ph.Type)
				for _, para := range sp.TxBody.Paras {
					text := strings.TrimSpace(strings.Join(para.Texts, ""))
					if text == "" {
						continue
					}
					switch phType {
					case "title", "ctrtitle":
						addLine("# " + text)
					case "sectitle":
						addLine("## " + text)
					default:
						if para.PPr.Lvl > 0 {
							addLine(strings.Repeat("  ", para.PPr.Lvl) + "- " + text)
						} else {
							addLine(text)
						}
					}
				}
			case "graphicFrame":
				var gf graphicFrameXML
				if err := dec.DecodeElement(&gf, &se); err != nil {
					logger.Warn(logComponent).Int("slide", sf.n).Err(err).Msg("slide table decode failed")
					continue
				}
				rows := make([][]string, 0, len(gf.Tbl.Tr))
				for _, tr := range gf.Tbl.Tr {
					row := make([]string, 0, len(tr.Tc))
					for _, tc := range tr.Tc {
						cellParts := make([]string, 0, len(tc.TxBody.Paras))
						for _, para := range tc.TxBody.Paras {
							if text := strings.TrimSpace(strings.Join(para.Texts, "")); text != "" {
								cellParts = append(cellParts, text)
							}
						}
						row = append(row, strings.Join(cellParts, " "))
					}
					rows = append(rows, row)
				}
				if md := tableToMarkdown(rows); md != "" {
					for _, tl := range strings.Split(strings.TrimRight(md, "\n"), "\n") {
						addLine(tl)
					}
				}
			case "pic":
				var pic picXML
				if err := dec.DecodeElement(&pic, &se); err != nil {
					logger.Warn(logComponent).Int("slide", sf.n).Err(err).Msg("slide picture decode failed")
					continue
				}
				mediaPath, ok := resolveSlideMedia(rels, pic.BlipFill.Blip.Embed)
				if !ok {
					logger.Warn(logComponent).Int("slide", sf.n).Str("embed", pic.BlipFill.Blip.Embed).
						Msg("slide picture embed unresolved, skipping")
					continue
				}
				mf := mediaByName[mediaPath]
				if mf == nil {
					continue
				}
				// 收集判定元数据（hash/像素/面积比），归档延后到过滤后按文档序
				place := picPlacement{slideN: sf.n, mediaPath: mediaPath}
				data, derr := readZipFile(mf)
				if derr != nil {
					logger.Warn(logComponent).Str("media", mediaPath).Err(derr).Msg("slide media read failed")
					continue
				}
				place.data = data
				place.hash = fmt.Sprintf("%x", md5.Sum(data))
				if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(data)); cerr == nil {
					place.pixelW, place.pixelH = cfg.Width, cfg.Height
				} // 解码失败（WMF/EMF 等）→ 0，像素过滤跳过
				if slideW > 0 && slideH > 0 && pic.SpPr.Xfrm.Ext.Cx > 0 && pic.SpPr.Xfrm.Ext.Cy > 0 {
					place.areaRatio = float64(pic.SpPr.Xfrm.Ext.Cx*pic.SpPr.Xfrm.Ext.Cy) / float64(slideW*slideH)
				}
				picCandidates = append(picCandidates, place)
			}
		}
	}

	// 2026-12-10 装饰图过滤（WeKnora _select_embedded_images 对齐）：尺寸/
	// 面积/跨页复用三闸 + 同页同图去重 + 数量上限，仅保留内容图参与归档
	// 与视觉描述
	keptIdx := selectPptImages(picCandidates, len(slideFiles))
	for _, idx := range keptIdx {
		place := picCandidates[idx]
		archivePath, aerr := archiveSlideImage(baseDir, baseName, place.slideN, len(captionPaths), place.mediaPath, place.data)
		if aerr != nil {
			logger.Warn(logComponent).Str("media", place.mediaPath).Err(aerr).Msg("slide media archive failed")
			continue
		}
		// 31.5l：占位行机制废止——caption 收集为独立条目
		captionPaths = append(captionPaths, archivePath)
		captionSlideNo = append(captionSlideNo, place.slideN)
	}
	if dropped := len(picCandidates) - len(keptIdx); dropped > 0 {
		logger.Info(logComponent).
			Int("candidates", len(picCandidates)).
			Int("kept", len(keptIdx)).
			Int("dropped", dropped).
			Msg("pptx decorative images filtered")
	}

	// 31.5l：caption 独立化——批量生成后收集为 image 文档条目（不进正文行）
	var imageItems []imageDocItem
	if len(captionPaths) > 0 && captioner != nil {
		captions := captioner.CaptionImages(ctx, captionPaths)
		for i, c := range captions {
			if strings.TrimSpace(c) == "" || i >= len(captionSlideNo) {
				continue
			}
			imageItems = append(imageItems, imageDocItem{
				Kind:   ImageSourceCaption,
				Text:   strings.TrimSpace(c),
				Path:   captionPaths[i],
				PageNo: captionSlideNo[i],
			})
		}
	}

	// 后向游标按行归页：每页字符区间 = 该页首行起点 → 末行终点（行以 \n 连接）
	content := strings.Join(lines, "\n")
	slideMaps := make([]sourceloc.SlideMap, 0, len(slideFiles))
	pos := 0
	type span struct{ start, end int }
	spans := map[int]span{}
	for i, line := range lines {
		start, end := pos, pos+len(line)
		pos = end + 1 // "\n" 连接符
		if n := lineSlide[i]; n > 0 {
			if s, ok := spans[n]; ok {
				s.end = end
				spans[n] = s
			} else {
				spans[n] = span{start: start, end: end}
			}
		}
	}
	for _, sf := range slideFiles {
		s := spans[sf.n]
		slideMaps = append(slideMaps, sourceloc.SlideMap{
			Slide:     sf.n,
			Text:      content[s.start:s.end],
			ByteStart: s.start,
			ByteEnd:   s.end,
		})
	}
	logger.Info(logComponent).
		Int("slide_count", len(slideFiles)).
		Int("image_count", len(captionPaths)).
		Msg("pptx parsing completed")
	return content, slideMaps, newImageDocuments(hostDocID, imageItems), nil
}

// selectPptImages 图片保留判定（WeKnora pdf_parser._select_embedded_images
// 步骤对齐：跨页复用封禁 → 逐实例面积/像素/封禁/同页同图四闸 → 数量上限）。
// 返回保留实例在 meta 中的下标（文档序）。areaRatio/pixelW/H 为 0 表示信息
// 缺失，对应闸门跳过（不误杀）。
func selectPptImages(meta []picPlacement, numSlides int) []int {
	// 跨页复用统计：hash → 出现过的幻灯片集合
	hashPages := map[string]map[int]struct{}{}
	for _, m := range meta {
		if hashPages[m.hash] == nil {
			hashPages[m.hash] = map[int]struct{}{}
		}
		hashPages[m.hash][m.slideN] = struct{}{}
	}
	// 复用阈值 = ceil(frac × 页数) 且下限 2（WeKnora Decimal ROUND_CEILING 语义
	// ——比例是最低份额，向下取整会把恰好少于配置页数的图误判为复用）
	repeatThreshold := 2
	if numSlides > 0 {
		repeatThreshold = int(math.Ceil(pptEmbedRepeatPageFrac * float64(numSlides)))
		if repeatThreshold < 2 {
			repeatThreshold = 2
		}
	}
	banned := map[string]struct{}{}
	for h, pages := range hashPages {
		if len(pages) >= repeatThreshold {
			banned[h] = struct{}{}
		}
	}

	kept := make([]int, 0, len(meta))
	type seenKey struct {
		slide int
		hash  string
	}
	seen := map[seenKey]struct{}{} // 同页同图去重
	for idx, m := range meta {
		if m.areaRatio > 0 && m.areaRatio < pptEmbedMinAreaRatio {
			continue
		}
		if m.pixelW > 0 && m.pixelH > 0 && (m.pixelW < pptEmbedMinPixels || m.pixelH < pptEmbedMinPixels) {
			continue
		}
		if _, isBanned := banned[m.hash]; isBanned {
			continue
		}
		key := seenKey{slide: m.slideN, hash: m.hash}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		kept = append(kept, idx)
		if len(kept) >= pptEmbedMaxImages {
			break
		}
	}
	return kept
}

// readSlideRels 解析 rels XML（r:embed → Target；media 相对路径归一为 zip 根）
func readSlideRels(f *zip.File) (slideRels, error) {
	raw, err := readZipFile(f)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Relationships []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	rels := slideRels{}
	for _, r := range doc.Relationships {
		target := r.Target
		target = strings.TrimPrefix(target, "../") // ../media/x → media/x
		target = strings.TrimPrefix(target, "/")
		rels[r.ID] = "ppt/" + strings.TrimPrefix(target, "ppt/")
	}
	return rels, nil
}

// resolveSlideMedia r:embed → zip 媒体路径（rels 缺失/embed 无效返回 false）
func resolveSlideMedia(rels slideRels, embed string) (string, bool) {
	if embed == "" || rels == nil {
		return "", false
	}
	target, ok := rels[embed]
	if !ok || !strings.HasPrefix(target, "ppt/media/") {
		return "", false
	}
	return target, true
}

// archiveSlideImage 归档图片字节到 savedImageDir（与 pdf/word 归档同布局：
// images/{filename}__slide_{N}__img_{i}.{ext}）
func archiveSlideImage(baseDir, docName string, slideN, imgIdx int, mediaName string, data []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(mediaName))
	if ext == "" {
		ext = ".png"
	}
	// WMF/EMF 等不可直读格式：视觉模型无法消费，跳过（WeKnora 栅格化依赖
	// ImageMagick，本仓不引入）
	switch ext {
	case ".wmf", ".emf":
		return "", fmt.Errorf("unreadable media format %s", ext)
	}
	imageDir := filepath.Join(baseDir, imageSubDir)
	if err := os.MkdirAll(imageDir, 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s__slide_%d__img_%d%s", docName, slideN, imgIdx, ext)
	full := filepath.Join(imageDir, name)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", err
	}
	return full, nil
}

// readZipFile 读取 zip 条目全量字节
func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}
