package kbadmin

// chunking_wire_test.go 31.5v 修复①单测：切分器自带源区间直取（Chunk.Start/End
// rune 偏移 → 字节区间）与回落语义；SplitDocTextWithDiagnostics docx 段落锚
// 端到端（CJK 多字节偏移换算正确性）。

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin/chunking"
)

// TestSplitterByteRange_直取合法区间 内容与 rune 切片一致时换算出正确字节区间
// （含 CJK 多字节——偏移表按 utf8.RuneLen 累计）
func TestSplitterByteRange_直取合法区间(t *testing.T) {
	docText := "段落甲内容。\n\n段落乙内容。"
	runes := []rune(docText)
	byteOffsets := make([]int, len(runes)+1)
	for i, r := range runes {
		byteOffsets[i+1] = byteOffsets[i] + utf8.RuneLen(r)
	}
	// 取 "段落乙内容。" 段（rune 8..14，前段含中文与换行——字节偏移 ≠ rune 偏移）
	start, end := 8, 14
	c := chunking.Chunk{Content: string(runes[start:end]), Start: start, End: end}
	bStart, bEnd, ok := splitterByteRange(byteOffsets, runes, c)
	if !ok {
		t.Fatal("合法源区间应直取成功")
	}
	if docText[bStart:bEnd] != c.Content {
		t.Fatalf("字节区间回读不一致: %q != %q", docText[bStart:bEnd], c.Content)
	}
	if bStart != strings.Index(docText, c.Content) {
		t.Fatalf("字节起点错位: %d", bStart)
	}
}

// TestSplitterByteRange_合成内容回落 内容与 rune 切片不一致（表格头注入/裁剪
// 改写等合成形态）返回 false，由调用方回落 ChunkRange
func TestSplitterByteRange_合成内容回落(t *testing.T) {
	docText := "段落甲内容。\n\n段落乙内容。"
	runes := []rune(docText)
	byteOffsets := make([]int, len(runes)+1)
	for i, r := range runes {
		byteOffsets[i+1] = byteOffsets[i] + utf8.RuneLen(r)
	}
	// 内容 = 切片 + 合成头（不等于原文切片）
	c := chunking.Chunk{Content: "| 表头 |\n" + string(runes[8:14]), Start: 8, End: 14}
	if _, _, ok := splitterByteRange(byteOffsets, runes, c); ok {
		t.Fatal("合成内容应回落（返回 false）")
	}
	// 越界 / 空区间
	if _, _, ok := splitterByteRange(byteOffsets, runes, chunking.Chunk{Content: "x", Start: 0, End: len(runes) + 1}); ok {
		t.Fatal("越界区间应返回 false")
	}
	if _, _, ok := splitterByteRange(byteOffsets, runes, chunking.Chunk{Content: "x", Start: 3, End: 3}); ok {
		t.Fatal("空区间应返回 false")
	}
}

// TestSplitDocTextWithDiagnostics_docx段落锚偏移直取 docx sidecar 全链：
// 切分出的每个块都换算出与切分器偏移一致的字节区间，段落锚（LocatorTypeDocx）
// 全覆盖——chunk_locator_miss 不再出现于原文连续块
func TestSplitDocTextWithDiagnostics_docx段落锚偏移直取(t *testing.T) {
	docText := "第一段介绍知识库功能。\n\n第二段描述检索流程。\n\n第三段说明上传约束。"
	doc := reranker.Document{
		Text: docText,
		SourceMaps: &sourceloc.SourceMaps{Paragraphs: []sourceloc.ParagraphMap{
			{Paragraph: 0, ByteStart: 0, ByteEnd: len("第一段介绍知识库功能。"), Text: "第一段介绍知识库功能。"},
			{Paragraph: 1, ByteStart: len("第一段介绍知识库功能。") + 2, ByteEnd: len("第一段介绍知识库功能。") + 2 + len("第二段描述检索流程。"), Text: "第二段描述检索流程。"},
			{Paragraph: 2, ByteStart: len("第一段介绍知识库功能。第二段描述检索流程。") + 4, ByteEnd: len(docText), Text: "第三段说明上传约束。"},
		}},
	}
	chunks, _ := SplitDocTextWithDiagnostics([]reranker.Document{doc},
		ChunkerConfig{ChunkSize: 12, ChunkOverlap: 0, Type: "legacy"})
	if len(chunks) == 0 {
		t.Fatal("应产出 chunks")
	}
	for _, c := range chunks {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		if len(c.SourceLocators) == 0 {
			t.Fatalf("chunk %q 缺段落锚（chunk_locator_miss 回归）", c.Text)
		}
		var hasPara bool
		for _, l := range c.SourceLocators {
			if l.Type == sourceloc.LocatorTypeDocx {
				hasPara = true
			}
		}
		if !hasPara {
			t.Fatalf("chunk %q 应含 paragraph 锚: %+v", c.Text, c.SourceLocators)
		}
	}
}
