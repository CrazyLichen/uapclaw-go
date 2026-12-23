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

// TestSplitDocParentChild_多文档父块下标偏移 2026-12-21 修复回归：_parent_index
// 语义 = 全局父块数组下标（chunkStep 用跨文档 parents 装配 ParentChunkID）。
// 多 sheet xlsx 每 sheet 一个 Document，此前各文档子块下标都从 0 起算，全部
// 错挂到首文档父块（真机七 sheet 388 子块 202 错挂实证）。sheet 路径与
// row/column 单块保护路径都验：每个子块 _parent_index 指到的父块 sheet_name
// 必须与子块一致。
func TestSplitDocParentChild_多文档父块下标偏移(t *testing.T) {
	longSheet := func(name string) reranker.Document {
		var b strings.Builder
		b.WriteString("## " + name + "\n\n")
		// 散文段落（表格行是受保护原子段、child 切分器切不动会导致父子坍缩，
		// 不适合构造多父块场景；sheet 名入正文供错挂判定）
		body := "本节阐述" + name + "中采集器配置与性能指标口径的详细说明，覆盖部署形态、容量上限与规格约束。"
		for i := 0; i < 8; i++ {
			b.WriteString(body + "\n\n")
		}
		return reranker.Document{
			ID:   "d-" + name,
			Text: b.String(),
			Metadata: map[string]any{
				"sheet_name":  name,
				"source_type": "sheet",
			},
		}
	}
	// sheet 路径：三文档各产多父块 + 一个短文档（单子块即父，ParentIndex=-1）
	shortSheet := reranker.Document{
		ID:       "d-表丁",
		Text:     "## 表丁\n\n短表说明。",
		Metadata: map[string]any{"sheet_name": "表丁", "source_type": "sheet"},
	}
	docs := []reranker.Document{longSheet("表甲"), longSheet("表乙"), longSheet("表丙"), shortSheet}
	cfg := ChunkerConfig{ChunkSize: 60, ChunkOverlap: 0, Type: "legacy",
		EnableParentChild: true, ParentChunkSize: 120, ChildChunkSize: 60}
	parents, children := SplitDocParentChild(docs, cfg)
	if len(parents) < 3 {
		t.Fatalf("应产出多父块: %d", len(parents))
	}
	misattached := 0
	selfParent := 0
	for _, c := range children {
		idx, ok := c.Metadata["_parent_index"].(int)
		if !ok {
			t.Fatalf("子块 _parent_index 缺失: %v", c.Metadata["_parent_index"])
		}
		if idx < 0 {
			// -1 = 单子块即父（不建父块）；若错加 base 会变成前文档父块下标
			selfParent++
			if idx != -1 {
				t.Fatalf("自父块子块 _parent_index 应保留 -1: %d", idx)
			}
			continue
		}
		if idx >= len(parents) {
			t.Fatalf("子块 _parent_index 越界: %d (parents=%d)", idx, len(parents))
		}
		childSheet, _ := c.Metadata["sheet_name"].(string)
		parentSheet, _ := parents[idx].Metadata["sheet_name"].(string)
		if childSheet != parentSheet {
			misattached++
			t.Logf("[错挂] 子块 sheet=%q parent_index=%d → 父块 sheet=%q", childSheet, idx, parentSheet)
		}
	}
	if selfParent == 0 {
		t.Fatal("应存在 -1 自父块子块（短文档场景）")
	}
	if misattached != 0 {
		t.Fatalf("跨 sheet 错挂子块 %d 个（全局下标偏移未生效）", misattached)
	}

	// row/column 单块保护路径：三行文档各一父一子，第二/三行子块此前必挂首行父块
	rowDoc := func(id, marker string) reranker.Document {
		return reranker.Document{
			ID:   id,
			Text: marker,
			Metadata: map[string]any{
				"sheet_name":  "S",
				"row_index":   2,
				"source_type": "row",
			},
		}
	}
	rowParents, rowChildren := SplitDocParentChild(
		[]reranker.Document{rowDoc("r1", "标记甲"), rowDoc("r2", "标记乙"), rowDoc("r3", "标记丙")}, cfg)
	if len(rowParents) != 3 || len(rowChildren) != 3 {
		t.Fatalf("row 路径应一父一子: parents=%d children=%d", len(rowParents), len(rowChildren))
	}
	for i, c := range rowChildren {
		idx, _ := c.Metadata["_parent_index"].(int)
		if idx != i {
			t.Fatalf("row 子块 %d 应挂本文档父块（_parent_index=%d）", i, idx)
		}
		if rowParents[idx].Text != c.Text {
			t.Fatalf("row 子块 %d 父块正文不一致: %q != %q", i, rowParents[idx].Text, c.Text)
		}
	}
}
