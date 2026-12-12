package parser

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/unitedrhino/docling"
)

// Package docling_parser：老格式（.doc/.xls）解析桥。
// 上游 Python openjiuwen registry 不支持 .doc/.xls；WeKnora 走 LibreOffice
// 外部进程转换链（docreader/doc_parser.py doc→docx、excel_convert.py
// xls→xlsx）。为维持单体交付约束（零外部进程依赖），本文件改接
// github.com/unitedrhino/docling（MIT，纯 Go 零 cgo）直接解析：
//   - .doc（Word 97-2003 OLE）：提取段落与表格文字为 markdown；
//     版式/图片/完整表格边界不还原（库能力上限，已登记已知偏差）
//   - .xls（Excel 97-2003 BIFF8）：每 sheet 产出分组+整表（与 xlsx
//     方案 A 的 "## {sheet}" + GFM 表形态同构），公式取文件缓存值
//
// 与既有解析器的关键差异：**失败即 error 上抛**（不走 WordParser 的
// 空切片软失败语义）——老格式解析失败必须落 kb_task.error 而非静默
// 空结果（12-11 .doc 静默空切片缺陷的针对性修正）。
//
// 对应 Python 代码：无（WeKnora docreader/doc_parser.py、
// docreader/parser/excel_convert.py 的能力等价物，实现路线不同）

// ──────────────────────────── 结构体 ────────────────────────────

// LegacyParser 老格式（.doc/.xls）解析器，桥接 docling 纯 Go 解析库。
// 覆写 ParseContent（对齐 BaseParser 模板）；Supports 继承默认 false
// （路由靠 registry init 注册扩展名，同 word_parser.go 先例）。
type LegacyParser struct {
	// BaseParser 默认适配器
	*BaseParser
}

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期断言 LegacyParser 实现 Parser
var _ Parser = (*LegacyParser)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLegacyParser 构造 LegacyParser（对齐 NewWordParser 模板注入模式）。
func NewLegacyParser() (*LegacyParser, error) {
	p := &LegacyParser{}
	bp, err := NewBaseParser(p)
	if err != nil {
		return nil, err
	}
	p.BaseParser = bp
	return p, nil
}

// ParseContent 解析 .doc/.xls 为 markdown 文本（对齐 Python _parse 覆写点）。
// 读文件字节 → docling.ParseByExtToMarkdown（按扩展名内部分发
// ParseDOC/ParseXLS）→ 去首尾空白。解析失败 error 原样上抛
// （不做软失败——见文件头注释）。
func (p *LegacyParser) ParseContent(ctx context.Context, filePath string, llmClient *llm.Model) (string, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", filePath).
			Err(err).
			Msg("failed to read legacy document")
		return "", err
	}
	md, err := docling.ParseByExtToMarkdown(filePath, data)
	if err != nil {
		logger.Error(logComponent).
			Str("file_path", filePath).
			Str("origin_ext", strings.ToLower(filepath.Ext(filePath))).
			Err(err).
			Msg("failed to parse legacy document via docling")
		return "", err
	}
	return strings.TrimSpace(md), nil
}

// Parse 解析文档并在 metadata 注入 origin_ext（区分老格式来源）。
// 复刻 BaseParser.Parse 模板（非空内容包装为单文档），Metadata 额外携带
// origin_ext；错误上抛语义与 ParseContent 一致。
func (p *LegacyParser) Parse(ctx context.Context, doc string, opts ...ParseOption) ([]reranker.Document, error) {
	o := NewParseOptions(opts...)
	content, err := p.ParseContent(ctx, doc, o.LLMClient)
	if err != nil {
		return nil, err
	}
	if content == "" {
		return []reranker.Document{}, nil
	}
	return []reranker.Document{
		{
			ID:   o.DocID,
			Text: content,
			Metadata: map[string]any{
				// origin_ext 原始扩展名（小写），下游 chunking/检索链可区分老格式来源
				"origin_ext": strings.ToLower(filepath.Ext(doc)),
			},
		}}, nil
}

// init 注册到 registry（.doc/.DOC 与 .xls/.XLS；first-wins，无既有注册冲突）。
func init() {
	RegisterParser([]string{".doc", ".DOC", ".xls", ".XLS"}, func() Parser {
		p, _ := NewLegacyParser()
		return p
	})
}
