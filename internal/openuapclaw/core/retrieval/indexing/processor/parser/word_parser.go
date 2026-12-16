package parser

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 结构体 ────────────────────────────

// WordParser DOCX 文件解析器。
// 仅覆写 ParseContent（对齐 Python WordParser 仅覆写 _parse）；
// Supports 继承 BaseParser 默认 false（Python word_parser.py 无 supports
// 覆写——路由靠 registry init 注册 .docx/.DOCX）。LazyParse/Process 经
// self 动态派发继承。
// 软失败语义（对齐 Python 整体 except → return None）：任何内部错误 →
// Error 日志 + 空串返回 → BaseParser.Parse 包装为空切片。
// Python: openjiuwen/core/retrieval/indexing/processor/parser/word_parser.py (WordParser)
type WordParser struct {
	// BaseParser 默认适配器
	*BaseParser
}

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期断言 WordParser 实现 Parser
var _ Parser = (*WordParser)(nil)

// wsCollapse cell 文本空白折叠（对齐 WeKnora _gfm_cell_text 的 \s+→' '）
var wsCollapse = regexp.MustCompile(`\s+`)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewWordParser 构造 WordParser。
// 零参数（对齐 Python __init__(**kwargs): pass）。
func NewWordParser() (*WordParser, error) {
	p := &WordParser{}
	bp, err := NewBaseParser(p)
	if err != nil {
		return nil, err
	}
	p.BaseParser = bp
	return p, nil
}

// ParseContent 对齐 Python _parse：解析 DOCX 为 markdown 文本。
// 链路：构造 captioner → loadDocxModel → parseBlocks 保序遍历 →
// 逐块 parseWordBlock（段落 markdown/图片 caption + 表格 markdown）→
// "\n".join(strip 过滤行) → 空串对齐 None。
// 整体软失败：内部 error → Error 日志 + 空串（对齐 except → return None）。
// Python: word_parser.py WordParser._parse
func (p *WordParser) ParseContent(ctx context.Context, filePath string, llmClient *llm.Model) (string, error) {
	captioner := NewImageCaptioner(llmClient)

	result, _, _, err := parseWordDocx(ctx, filePath, filepath.Base(filePath), captioner)
	if err != nil {
		// 对齐 Python: logger.error(f"Failed to parse DOCX {file_path}: {e}")
		logger.Error(logComponent).
			Str("file_path", filePath).
			Err(err).
			Msg("failed to parse DOCX")
		return "", nil
	}
	return result, nil
}

// Parse 解析文档并注入段落映射 sidecar（30.3 覆写点）。
// 复刻 BaseParser.Parse 模板（非空内容包装为单文档），Metadata 额外携带
// MetaKeySourceParagraphMap（仅 parser→chunker 内部传递，chunker 消费后剔除）。
// 软失败语义与 ParseContent 一致：err → Error 日志 + 空切片。
func (p *WordParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	captioner := NewImageCaptioner(o.LLMClient, o.CaptionLanguage)
	content, paraMaps, imageItems, err := parseWordDocx(ctx, doc, filepath.Base(doc), captioner)
	if err != nil {
		// 对齐 Python: logger.error(f"Failed to parse DOCX {file_path}: {e}")
		logger.Error(logComponent).
			Str("file_path", doc).
			Err(err).
			Msg("failed to parse DOCX")
		return []reranker.Document{}, nil
	}
	// 31.5l：caption 独立 Document 并列返回（空正文仍产 image 文档——图片型 docx）
	docs := []reranker.Document{}
	if content != "" {
		docs = append(docs, reranker.Document{
			ID:         o.DocID,
			Text:       content,
			Metadata:   map[string]any{},
			SourceMaps: &sourceloc.SourceMaps{Paragraphs: paraMaps},
		})
	}
	docs = append(docs, newImageDocuments(o.DocID, imageItems)...)
	return docs, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseWordDocx DOCX 解析主体（非导出，便于单测直接驱动）。
// Python: word_parser.py WordParser._parse 的 try 块主体（不含软失败包装）。
func parseWordDocx(ctx context.Context, filePath, filename string, captioner *ImageCaptioner) (string, []sourceloc.ParagraphMap, []imageDocItem, error) {
	dm, err := loadDocxModel(filePath)
	if err != nil {
		return "", nil, nil, err
	}
	blocks := dm.parseBlocks()
	// 31.5l：归档目录 = 源 docx 同级 images/（kb_uploads/{文档目录}/images/）
	baseDir := filepath.Dir(filePath)

	var content []string
	paraMaps := make([]sourceloc.ParagraphMap, 0)
	var imageItems []imageDocItem
	budget := &inlineImageBudget{}
	for paragraphNum, blk := range blocks {
		lines, err := parseWordBlock(ctx, dm, blk, paragraphNum, filename, baseDir, captioner, &imageItems, budget)
		if err != nil {
			return "", nil, nil, err
		}
		if len(lines) == 0 {
			continue
		}
		// 表格块前后保留空行分隔（WeKnora docx 解析的块间空行语义）：
		// 此前表格与相邻文字直接粘连，切分器在 512 上限处只能切进表格行——
		// 真实接口规范文档实测每张"URI/请求示例/返回示例"小表被劈成两块，
		// 召回任何一侧都只有半张表。空行让切分边界落在表格之外。
		if blk.kind == "table" && len(content) > 0 {
			content = append(content, "")
		}
		// 2026-12-12：标题块前后同样补空行——WeKnora anydoc 的 markdown
		// 所有块间均以空行分隔（join "\n\n"），标题行与正文粘连时 heading
		// 切分层的子切分（SplitText "\n\n" 递归 pack）在 512 上限处只能
		// 回退到表格行间隙，接口示例表仍被切进（真实文档实测 chunk 与
		// 下一节标题、表头同块）。空行让节边界成为子切分首选断点。
		isHeading := len(lines) > 0 && strings.HasPrefix(lines[0], "#")
		if isHeading && len(content) > 0 {
			content = append(content, "")
		}
		content = append(content, lines...)
		if blk.kind == "table" || isHeading {
			content = append(content, "")
		}
		// 表格块尾部空行由 tableToMarkdown 自带（末尾 "" 行），不再重复追加
		// 30.3：段落映射（非空文本入 sidecar）。2026-12-08 表格定位修复：
		// 表格块同样入映射（Quoteless=true）——此前表格块无锚，真实合同类
		// 文档（大半内容是表格）绝大多数 chunk 不可定位（实测 1734 块仅 190 有锚）
		if blk.kind == "para" || blk.kind == "table" {
			paraMaps = append(paraMaps, sourceloc.ParagraphMap{
				Paragraph: paragraphNum,
				Text:      strings.Join(lines, "\n"),
				Quoteless: blk.kind == "table",
			})
		}
	}
	// 对齐 Python: result = "\n".join([line for line in content if line.strip()])
	// 偏差（对齐 WeKnora 块间空行语义）：Python 的全量 strip 过滤会把表格
	// 自带的分隔空行一并滤掉（word_parser.py:_parse）；Go 改为仅丢弃空白行
	// 中的纯空格行、保留作为块分隔的 "" 标记行，并在收尾折叠连续空行。
	var kept []string
	prevBlank := false
	for _, line := range content {
		if strings.TrimSpace(line) == "" {
			if !prevBlank && len(kept) > 0 {
				kept = append(kept, "")
			}
			prevBlank = true
			continue
		}
		kept = append(kept, line)
		prevBlank = false
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	final := strings.Join(kept, "\n")
	// 回填各块的最终文本字节区间（对齐 WeKnora sourceloc：块按文档序在
	// 最终文本中单调出现，游标前向定位即精确区间；区间求交见 kbadmin
	// mapParagraphLocators）。定位失败置 -1（消费端回落包含判定）。
	cursor := 0
	for i := range paraMaps {
		if paraMaps[i].Text == "" {
			continue
		}
		paraMaps[i].ByteStart = -1
		paraMaps[i].ByteEnd = -1
		idx := strings.Index(final[cursor:], paraMaps[i].Text)
		if idx < 0 {
			continue
		}
		s := cursor + idx
		paraMaps[i].ByteStart = s
		paraMaps[i].ByteEnd = s + len(paraMaps[i].Text)
		cursor = paraMaps[i].ByteEnd
	}
	return final, paraMaps, imageItems, nil
}

// parseWordBlock 对齐 Python _parse_block：段落 → markdown；表格 → markdown。
// 31.5l：caption 脱离正文流——图片提取+描述收集为独立 image 条目（原文档文本
// 不再追加 caption；此前 docx 侧连标签都没有的裸文本漏网一并修复）。
// Python: word_parser.py WordParser._parse_block
func parseWordBlock(ctx context.Context, dm *docxModel, blk docxBlock, paragraphNum int, filename, baseDir string, captioner *ImageCaptioner, items *[]imageDocItem, budget *inlineImageBudget) ([]string, error) {
	if blk.kind == "para" {
		var paraText []string
		if md := paragraphToMarkdown(blk.text, blk.styleUI, dm.styleOutlineLvl(blk)); md != "" {
			paraText = append(paraText, md)
		}
		// 图片提取（坏图炸整篇：error 向上传播）
		images, err := dm.extractImages(blk.paraXML, filename, paragraphNum, filepath.Join(baseDir, imageSubDir))
		if err != nil {
			return nil, err
		}
		if len(images) > 0 {
			// 对齐 Python: captions = await image_captioner.caption_images(extracted_images)
			// 31.5l：captioner 禁用态也产 image 子文档（空文本 caption+vector——
			// 13.4 isImageChunk 纯图片嵌入兜底，禁用态≠解析失败）
			captions := make([]string, len(images))
			if captioner != nil {
				captions = captioner.CaptionImages(ctx, images)
			}
			for i, caption := range captions {
				if i >= len(images) {
					continue
				}
				// 图标过滤（对齐 WeKnora isIconImage：<64px/<512B 删除，
				// 不落 image 子文档也不产正文占位）
				if isIconImageFile(images[i]) {
					continue
				}
				*items = append(*items, imageDocItem{
					Kind:   ImageSourceCaption,
					Text:   caption,
					Path:   images[i],
					ParaNo: paragraphNum,
				})
				// 2026-12-14 批：正文内联 kbimg:// 占位（回收 spec §17 偏差，
				// 对齐 WeKnora provider:// 原地改写语义——占位与 caption 开关
				// 无关，检索命中后 vision 模型可回读原图、前端可渲染）
				if ref := kbimgRefFromPath(images[i]); ref != "" && budget.allow(fileSizeOf(images[i])) {
					paraText = append(paraText, fmt.Sprintf("![%s](%s)", filepath.Base(images[i]), ref))
				}
			}
		}
		return paraText, nil
	}
	if blk.kind == "table" {
		if md := tableToMarkdown(blk.rows); md != "" {
			// 去掉 tableToMarkdown 自带的尾部空行——块尾分隔空行由
			// parseWordDocx 的表格块统一追加（避免与块间空行叠加出双空行）
			return []string{strings.TrimRight(md, "\n")}, nil
		}
	}
	return nil, nil
}

// paragraphToMarkdown 段落 → markdown（标题样式提升 + 大纲级别提升）。
// Title → "#"、Heading N → N+1 个 "#"（1≤N≤9）；解析失败 Error 日志回落原文
// （对齐 except (IndexError, ValueError) 分支）。
// Python: word_parser.py _paragraph_to_markdown（Title/Heading N 样式名提升）。
// 偏差（对齐 WeKnora anydoc 引擎的标题语义，已登记）：outlineLvl 大纲级别
// 同样提升为标题（WPS/Word 自定义标题样式不走 Heading 名，只带
// w:outlineLvl——附录章标题 outlineLvl=1 → "##"，实测 WeKnora 服务同文档
// 输出一致）；Python 真相源无此分支。
func paragraphToMarkdown(text, styleName string, outlineLvl int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if styleName == "" && outlineLvl < 0 {
		return text
	}
	if styleName != "" {
		styleName = strings.TrimSpace(styleName)
		if styleName == "Title" {
			return "# " + text
		}
		if strings.HasPrefix(styleName, "Heading ") {
			parts := strings.Fields(styleName)
			if len(parts) >= 2 {
				if level, err := strconv.Atoi(parts[1]); err == nil && level >= 1 && level <= 9 {
					return strings.Repeat("#", level+1) + " " + text
				}
			}
			// 对齐 Python: logger.error("Error while parsing docx paragraph with style %s: %r", ...)
			logger.Error(logComponent).
				Str("style_name", styleName).
				Msg("error while parsing docx paragraph style level")
		}
	}
	// 大纲级别提升：outlineLvl 0 → h1（附录章标题 outlineLvl=1 → "##"，与
	// WeKnora anydoc 服务端对该文档的实测输出一致）
	if outlineLvl >= 0 && outlineLvl <= 8 {
		return strings.Repeat("#", outlineLvl+1) + " " + text
	}
	return text
}

// tableToMarkdown 对齐 WeKnora markitdown 实际输出形态（2026-12-14 拍板
// P0 对齐，回收 31.5 时代 `<br>` 口径）：
//   - esc：cell 文本空白折叠（\s+→' '，cell 内换行折为空格）+ "|" 转义——
//     对齐 WeKnora docx_parser._gfm_cell_text 与 markitdown 双侧（此前
//     多段落/软换行折 `<br>` 会在 BM25 倒排引入 br 噪声词）；
//   - 粗体保留由模型层 run 解析注入（docxTextRun.Bold → **text**，
//     对齐 markitdown `**序号**` 表头形态；Python word_parser.py 真相源
//     无此语义，属 WeKnora 质量对齐登记偏差，2026-12-14 用户拍板）。
//
// Python: word_parser.py _table_to_markdown（结构骨架）
func tableToMarkdown(rows [][]string) string {
	if len(rows) == 0 {
		return ""
	}
	// esc cell 文本转 GFM 单元格：空白折叠（换行折叠为单空格，单元格
	// 保持单列）+ "|" 转义。
	esc := func(c string) string {
		return strings.ReplaceAll(wsCollapse.ReplaceAllString(strings.TrimSpace(c), " "), "|", "\\|")
	}
	var lines []string
	head := make([]string, len(rows[0]))
	for i, c := range rows[0] {
		head[i] = esc(c)
	}
	lines = append(lines, "| "+strings.Join(head, " | ")+" |")
	dashes := make([]string, len(rows[0]))
	for i := range dashes {
		dashes[i] = "---"
	}
	lines = append(lines, "| "+strings.Join(dashes, " | ")+" |")
	for _, row := range rows[1:] {
		cells := make([]string, len(row))
		for i, c := range row {
			cells[i] = esc(c)
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
	}
	lines = append(lines, "") // Markdown 表格前后需空行分隔
	return strings.Join(lines, "\n")
}

// init 注册到 registry（对齐 Python @register_parser([".docx", ".DOCX"]) import 时执行）。
func init() {
	RegisterParser([]string{".docx", ".DOCX"}, func() Parser {
		p, _ := NewWordParser()
		return p
	})
}
