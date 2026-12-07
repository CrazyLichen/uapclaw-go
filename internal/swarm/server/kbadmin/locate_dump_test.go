package kbadmin

// locate_dump_test.go 真实链路定位验证（31.5w-fix⑤）：md 真文件走
// SplitDocTextWithDiagnostics 真切分，产物 dump 成 JSON 供前端渲染链测试
// 消费（运行：go test -run TestLocateDump_md ./internal/swarm/server/kbadmin/）。
// 同时后端自检：char_range 偏移切片必须还原 chunk 正文（偏移链正确性）。

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// TestLocateDump_md 真实 md 文件切分 + 偏移自检 + dump
func TestLocateDump_md(t *testing.T) {
	raw, err := os.ReadFile("/tmp/locate-test/sample.md")
	if err != nil {
		t.Skip("fixture 不存在")
	}
	doc := reranker.Document{
		Text:       string(raw),
		SourceMaps: &sourceloc.SourceMaps{CharRange: true},
	}
	chunks := SplitDocText([]reranker.Document{doc}, ChunkerConfig{Type: "auto"})
	if len(chunks) == 0 {
		t.Fatal("应产出 chunks")
	}
	type dumpChunk struct {
		Index    int    `json:"index"`
		Text     string `json:"text"`
		Locators any    `json:"locators"`
	}
	out := make([]dumpChunk, 0, len(chunks))
	for i, c := range chunks {
		// 后端自检：char_range 锚 = 码点偏移——按 rune 切片应还原 chunk 正文
		var verified bool
		for _, l := range c.SourceLocators {
			if l.Type == "char_range" {
				if l.CharStart < 0 || l.CharEnd > len([]rune(doc.Text)) || l.CharStart >= l.CharEnd {
					t.Fatalf("chunk[%d] char_range 偏移越界: [%d,%d)", i, l.CharStart, l.CharEnd)
				}
				seg := string([]rune(doc.Text)[l.CharStart:l.CharEnd])
				if seg != c.Text {
					t.Fatalf("chunk[%d] char_range 偏移切片与正文不一致:\n seg=%q\n text=%q", i, seg, c.Text)
				}
				verified = true
			}
		}
		if !verified {
			t.Fatalf("chunk[%d] 缺 char_range 锚（md 应恒产）", i)
		}
		out = append(out, dumpChunk{Index: i, Text: c.Text, Locators: c.SourceLocators})
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	if err := os.WriteFile("/tmp/locate-test/md_chunks.json", data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("chunks=%d dumped", len(chunks))
}

// TestLocateDump_txtCJK 纯文本 char_range 码点语义（31.5w-fix⑤）：CJK 文本
// 码点切片还原正文——字节偏移直发的回归（前端 rangeForOffsets 按 code point 消费）
func TestLocateDump_txtCJK(t *testing.T) {
	docText := "第一段介绍知识库功能，中文内容足够长以触发切分行为。\n\n第二段描述检索流程与向量召回。\n\n第三段说明上传约束与编码识别。"
	doc := reranker.Document{
		Text:       docText,
		SourceMaps: &sourceloc.SourceMaps{CharRange: true},
	}
	chunks := SplitDocText([]reranker.Document{doc}, ChunkerConfig{Type: "auto", ChunkSize: 30, ChunkOverlap: 0})
	if len(chunks) < 2 {
		t.Fatal("应切出多块")
	}
	runes := []rune(docText)
	for i, c := range chunks {
		var verified bool
		for _, l := range c.SourceLocators {
			if l.Type == "char_range" {
				seg := string(runes[l.CharStart:l.CharEnd])
				if seg != c.Text {
					t.Fatalf("chunk[%d] 码点切片与正文不一致（字节/码点错位回归）:\n seg=%q\n text=%q", i, seg, c.Text)
				}
				verified = true
			}
		}
		if !verified {
			t.Fatalf("chunk[%d] 缺 char_range 锚", i)
		}
	}
}
