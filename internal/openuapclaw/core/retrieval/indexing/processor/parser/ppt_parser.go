package parser

// ppt_parser.go PPTX 解析器（31.5d：WeKnora docparser/anydoc_pptx 能力对齐——
// 上游 openjiuwen Python registry 无 pptx 解析器，属新能力域；产物形态与
// word_parser 同款：标题占位符转 markdown 标题，正文段落保留，切分器
// heading 感知自然生效）。
//
// PPTX（OOXML）结构：zip → ppt/slides/slide{N}.xml（幻灯片顺序按数字排序）→
// p:sld/p:cSld/p:spTree/p:sp（形状）→ p:nvSpPr/p:nvPr/p:ph（占位符 type）+
// p:txBody/a:p（段落，a:r/a:t 文本 run，a:pPr@lvl 缩进级别）。
// 标题映射：ph type ∈ {title, ctrTitle} → "# 文本"；secTitle → "## 文本"；
// 正文段落按 lvl 前缀缩进 + 列表标记（对齐大纲语义）。

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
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

// slideXML p:sld 子集（只取文本骨架；命名空间前缀按 OOXML 原样小写）。
type slideXML struct {
	SpTree struct {
		Sp []shapeXML `xml:"sp"`
	} `xml:"cSld>spTree"`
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

// paraXML a:p 段落子集。
type paraXML struct {
	// PPr 段落属性（a:pPr@lvl 大纲缩进级别，0 基）
	PPr struct {
		Lvl int `xml:"lvl,attr"`
	} `xml:"pPr"`
	// Texts a:t 文本 run 集合（同段拼接）
	Texts []string `xml:"r>t"`
}

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期断言 PptParser 实现 Parser
var _ Parser = (*PptParser)(nil)

// slideFileRe 幻灯片文件名（ppt/slides/slide{N}.xml）
var slideFileRe = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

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
	content, _, err := parsePptx(filePath)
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
	content, slides, err := parsePptx(doc)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", doc).
			Err(err).
			Msg("failed to parse PPTX")
		return []reranker.Document{}, nil
	}
	if content == "" {
		return []reranker.Document{}, nil
	}
	return []reranker.Document{{
		ID:         o.DocID,
		Text:       content,
		Metadata:   map[string]any{},
		SourceMaps: &sourceloc.SourceMaps{Slides: slides, CharRange: true},
	}}, nil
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
// zip 展开 → 幻灯片按序号排序 → 逐形状提取（标题→# / secTitle→## / 正文段落
// lvl 缩进列表）→ "\n\n" 连接幻灯片块 → "\n".join 行。
// parsePptx 解析 pptx：拼装 markdown 全文 + 逐页 SlideMap（31.5f：记录每页
// 在全文中的字符区间，供 chunk 区间求交产出 slide 定位）。
func parsePptx(filePath string) (string, []sourceloc.SlideMap, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return "", nil, fmt.Errorf("open pptx zip: %w", err)
	}
	defer func() { _ = zr.Close() }()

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
		return "", nil, fmt.Errorf("no slides found in %s", filepath.Base(filePath))
	}
	sort.Slice(slideFiles, func(i, j int) bool { return slideFiles[i].n < slideFiles[j].n })

	lines := make([]string, 0, 64)
	// lineSlide 每行归属的幻灯片序号（0=分隔空行，不归属任何页）
	lineSlide := make([]int, 0, 64)
	for _, sf := range slideFiles {
		if len(lines) > 0 {
			lines = append(lines, "") // 幻灯片之间空行分隔（markdown 块语义）
			lineSlide = append(lineSlide, 0)
		}
		rc, err := sf.f.Open()
		if err != nil {
			return "", nil, fmt.Errorf("open slide %d: %w", sf.n, err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return "", nil, fmt.Errorf("read slide %d: %w", sf.n, err)
		}
		var sld slideXML
		if err := xml.Unmarshal(raw, &sld); err != nil {
			return "", nil, fmt.Errorf("unmarshal slide %d: %w", sf.n, err)
		}
		for _, sp := range sld.SpTree.Sp {
			phType := strings.ToLower(sp.NvSpPr.NvPr.Ph.Type)
			for _, para := range sp.TxBody.Paras {
				text := strings.Join(para.Texts, "")
				text = strings.TrimSpace(text)
				if text == "" {
					continue
				}
				var line string
				switch {
				case phType == "title" || phType == "ctrtitle":
					line = "# " + text
				case phType == "sectitle":
					line = "## " + text
				default:
					// 正文段落：大纲缩进级别 → 列表标记（lvl 0 原样，更深缩进层级）
					if para.PPr.Lvl > 0 {
						line = strings.Repeat("  ", para.PPr.Lvl) + "- " + text
					} else {
						line = text
					}
				}
				lines = append(lines, line)
				lineSlide = append(lineSlide, sf.n)
			}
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
			CharStart: s.start,
			CharEnd:   s.end,
		})
	}
	logger.Info(logComponent).
		Int("slide_count", len(slideFiles)).
		Msg("pptx parsing completed")
	return content, slideMaps, nil
}
