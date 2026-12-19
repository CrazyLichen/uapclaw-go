package kbadmin

// knowledge_index_content_test.go 索引输入文本构造单测（对齐 WeKnora
// knowledge_index_content.go + chunker Chunk.EmbeddingContent() 语义）。

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestBuildKnowledgeIndexContent 逐条对齐 WeKnora knowledge_index_content.go：
// title 空 → 原样返回；非空 → title + "\n" + content
func TestBuildKnowledgeIndexContent(t *testing.T) {
	if got := buildKnowledgeIndexContent("", "正文"); got != "正文" {
		t.Errorf("空 title 应原样返回，got %q", got)
	}
	if got := buildKnowledgeIndexContent("ESA9100手册", "正文"); got != "ESA9100手册\n正文" {
		t.Errorf("got %q", got)
	}
}

// TestEmbedIndexText_标题与面包屑进索引文本 对齐 WeKnora
// buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())：
// 面包屑在 Metadata["context_header"]（common.TextChunk 无独立 ContextHeader
// 字段），拼接 = title + "\n" + header + "\n\n" + body
func TestEmbedIndexText_标题与面包屑进索引文本(t *testing.T) {
	c := common.TextChunk{Text: "正文", Metadata: map[string]any{"context_header": "## 退款政策"}}
	got := embedIndexText("ESA9100手册", c)
	want := "ESA9100手册\n## 退款政策\n\n正文"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// 无标题无面包屑：正文原样
	c2 := common.TextChunk{Text: "正文"}
	if got := embedIndexText("", c2); got != "正文" {
		t.Errorf("无标题无面包屑应原样，got %q", got)
	}
	// 无标题有面包屑：面包屑仍拼（WeKnora EmbeddingContent 语义）
	c3 := common.TextChunk{Text: "正文", Metadata: map[string]any{"context_header": "## 章"}}
	if got := embedIndexText("", c3); got != "## 章\n\n正文" {
		t.Errorf("got %q", got)
	}
}
