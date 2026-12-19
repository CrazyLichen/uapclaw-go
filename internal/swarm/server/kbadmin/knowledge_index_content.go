package kbadmin

// knowledge_index_content.go 索引输入文本构造（对齐 WeKnora
// internal/application/service/knowledge_index_content.go + chunker
// Chunk.EmbeddingContent()——标题最外层、面包屑次之、正文最内，裸文本拼接；
// 只进向量库 documents，台账 Content 恒纯正文保 chunkRange 定位不变量）。
//
// 对应 Python 代码：WeKnora internal/application/service/knowledge_index_content.go
// buildKnowledgeIndexContent / internal/infrastructure/chunker/splitter.go
// Chunk.EmbeddingContent

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// buildKnowledgeIndexContent 标题拼入可检索文本（title 空原样返回；
// WeKnora knowledge_index_content.go 一比一）
func buildKnowledgeIndexContent(title, content string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return content
	}
	return title + "\n" + content
}

// embedIndexText 索引输入文本（标题 + 面包屑 + 正文；面包屑取
// chunk.Metadata["context_header"]——common.TextChunk 无独立 ContextHeader
// 字段，列在台账。对齐 WeKnora Chunk.EmbeddingContent() 语义：
// header + "\n\n" + TrimSpace(body)，header 空返回 body）
func embedIndexText(title string, c common.TextChunk) string {
	body := strings.TrimSpace(c.Text)
	text := body
	if hdr, _ := c.Metadata["context_header"].(string); strings.TrimSpace(hdr) != "" {
		text = strings.TrimSpace(hdr) + "\n\n" + body
	}
	return buildKnowledgeIndexContent(title, text)
}
