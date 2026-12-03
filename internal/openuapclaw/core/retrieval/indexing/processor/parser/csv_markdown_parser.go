package parser

// csv_markdown_parser.go CSV → Markdown 表格 parser（31.5m 批 1：WeKnora
// csv_converter.py EscapedCSVConverter 一比一复刻）。
//
// WeKnora 口径（registry.py:28-33）：csv 走 markitdown 引擎（csv_converter.py
// 子类 EscapedCSVConverter）——产**一个 md 表格 Document**（首行表头 + `---`
// 分隔 + 数据行截断/补空到首行宽度），不走行/列 chunk 模型（xlsx 才走
// ExcelParser）。.tsv WeKnora 无支持——本仓维持既有 ExcelParser 行/列路径。
//
// 算法逐条对照（csv_converter.py:11-42）：
//  1. charset 探测失败回落 UTF-8（Python charset_normalizer.from_bytes().best()）
//  2. csv.reader 语义：Go encoding/csv FieldsPerRecord=-1（变列宽）
//  3. width = len(rows[0])；数据行 row[:width] + 补空到 width
//  4. _escape_cell：`\`→`\\`、`|`→`\|`、\r\n/\n/\r→`<br />`
//  5. 输出 "| c1 | c2 |" 行 + "| --- |" 分隔行，"\n" 连接

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CsvMarkdownParser CSV → Markdown 表格 parser（WeKnora csv 口径）。
type CsvMarkdownParser struct {
	*BaseParser
}

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCsvMarkdownParser 构造（BaseParser 适配器惯例）。
func NewCsvMarkdownParser() (*CsvMarkdownParser, error) {
	bp, err := NewBaseParser(&CsvMarkdownParser{})
	if err != nil {
		return nil, err
	}
	return &CsvMarkdownParser{BaseParser: bp}, nil
}

// Parse 解析 CSV → 单 md 表格 Document。
// 软失败：读取/解析失败 → Error 日志 + 空切片（对齐 Python except 语义）。
func (p *CsvMarkdownParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	rows, err := loadCsvRows(doc)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", doc).
			Err(err).
			Msg("failed to parse CSV")
		return []reranker.Document{}, nil
	}
	if len(rows) == 0 {
		// 对齐 Python：空输入 → DocumentConverterResult(markdown="")
		return []reranker.Document{{
			ID:       o.DocID,
			Text:     "",
			Metadata: map[string]any{},
		}}, nil
	}
	return []reranker.Document{{
		ID:       o.DocID,
		Text:     csvRowsToMarkdown(rows),
		Metadata: map[string]any{},
	}}, nil
}

// ParseContent 委托 Parse 的文本通道（BaseParser 接口惯例；与 word/ppt
// ParseContent 同签名）。
func (p *CsvMarkdownParser) ParseContent(ctx context.Context, filePath string, llmClient *llm.Model) (string, error) {
	docs, err := p.Parse(ctx, filePath)
	if err != nil || len(docs) == 0 {
		return "", nil
	}
	return docs[0].Text, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// init 注册到 registry（.csv 抢在 ExcelParser 之前——first-wins 小写归一，
// 对齐 WeKnora registry.py:28-33 "csv": markitdown 专属口径）
func init() {
	RegisterParser([]string{".csv", ".CSV"}, func() Parser {
		p, _ := NewCsvMarkdownParser()
		return p
	})
}

// loadCsvRows 读取 CSV 行（BOM 剥离 + UTF-8 校验 + 变列宽，复用 ExcelParser
// 同款防御——loadDelimitedRows 语义对齐 csv.reader）
func loadCsvRows(path string) ([][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read csv: %w", err)
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8 bytes in %s", path)
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1 // 行长度可变（对齐 Python csv.reader 默认宽松）
	return r.ReadAll()
}

// csvEscapeCell 对齐 csv_converter.py _escape_cell：`\`→`\\`、`|`→`\|`、
// 换行三形态→`<br />`
func csvEscapeCell(v string) string {
	v = strings.ReplaceAll(v, "\\", "\\\\")
	v = strings.ReplaceAll(v, "|", "\\|")
	v = strings.ReplaceAll(v, "\r\n", "<br />")
	v = strings.ReplaceAll(v, "\n", "<br />")
	v = strings.ReplaceAll(v, "\r", "<br />")
	return v
}

// csvRowsToMarkdown 对齐 csv_converter.py convert 主体：首行表头 + 分隔 +
// 数据行截断/补空到 width
func csvRowsToMarkdown(rows [][]string) string {
	if len(rows) == 0 {
		return ""
	}
	width := len(rows[0])
	var b strings.Builder
	writeRow := func(cells []string) {
		b.WriteString("| ")
		b.WriteString(strings.Join(cells, " | "))
		b.WriteString(" |")
	}
	writeRow(escapeAll(rows[0]))
	b.WriteString("\n")
	seps := make([]string, width)
	for i := range seps {
		seps[i] = "---"
	}
	writeRow(seps)
	b.WriteString("\n")
	for _, row := range rows[1:] {
		cells := make([]string, width)
		for i := range cells {
			if i < len(row) {
				cells[i] = csvEscapeCell(row[i])
			} // 越宽截断（不写）；过窄补空串
		}
		writeRow(cells)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// escapeAll 批量转义（表头行）
func escapeAll(cells []string) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = csvEscapeCell(c)
	}
	return out
}
