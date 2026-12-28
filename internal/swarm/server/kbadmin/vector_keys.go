package kbadmin

// vector_keys.go 向量库 metadata 固定键集（31.5r 对齐 WeKnora milvus/es
// payload schema——structs.go 十列：Content/Language/SourceID/SourceType/
// ChunkID/KnowledgeID/KnowledgeBaseID/TagID/IsEnabled/IsRecommended）。
// chroma documents=索引文本（Title+ContextHeader+Content 前缀增强，对齐 WK
// IndexInfo.Content——台账 Content 恒纯正文保 chunkRange 定位）；自由扩展键
// 全部移台账（ContextHeader/ImageInfo/MetadataJSON 列），检索富化走批量回查
//（对齐 WK 命中后 enrich）。

import (
	"strconv"
)

// 向量 metadata 固定键（对齐 WK payload 列名）
const (
	VectorKeySourceID      = "source_id"         // 索引行 ID（gq 行=chunkID-gqN，WK 同构）
	VectorKeySourceType    = "source_type"       // int 枚举（对齐 WK ChunkSourceType）
	VectorKeyChunkID       = "chunk_id"          // 原 chunk 主键
	VectorKeyKnowledgeID   = "knowledge_id"      // 旧键 doc_id 改名
	VectorKeyKnowledgeBase = "knowledge_base_id" // 旧键 kb_id 改名
	VectorKeyTagID         = "tag_id"
	VectorKeyLanguage      = "language"
	VectorKeyIsEnabled     = "is_enabled"
	VectorKeyIsRecommended = "is_recommended"
)

// WK ChunkSourceType int 枚举（types/embedding.go:7-15）：Chunk=0/Passage=1/
// Summary=2/Image=3
const (
	VectorSourceTypeChunk   int = 0
	VectorSourceTypePassage int = 1
	VectorSourceTypeSummary int = 2
	VectorSourceTypeImage   int = 3
)

// NormalizeVectorMetadata 把 TextChunk.Metadata 收敛为对齐键集（写入索引前
// 调用；旧键 doc_id/kb_id 同批删除——rule 8，存量索引重解析重建）
func NormalizeVectorMetadata(m map[string]any) map[string]any {
	st, _ := m["source_type"].(string)
	out := map[string]any{
		VectorKeyChunkID:       strVal(m, "chunk_id"),
		VectorKeyKnowledgeID:   strVal(m, "doc_id"),
		VectorKeyKnowledgeBase: strVal(m, "kb_id"),
		VectorKeyTagID:         "",
		VectorKeyLanguage:      strVal(m, "language"),
		VectorKeyIsEnabled:     true,
		VectorKeyIsRecommended: true,
	}
	// source_id：gq 行=自身 ID（chunkID-gqN 形态）；正文行=chunk_id
	if kind, _ := m["kind"].(string); kind == "generated_question" {
		out[VectorKeySourceID] = strVal(m, "vector_row_id")
		out[VectorKeyChunkID] = strVal(m, "chunk_id")
		out[VectorKeySourceType] = VectorSourceTypeChunk
	} else if st == "summary" {
		out[VectorKeySourceID] = strVal(m, "chunk_id")
		out[VectorKeySourceType] = VectorSourceTypeSummary
	} else if isImageSourceChunk(m) {
		out[VectorKeySourceID] = strVal(m, "chunk_id")
		out[VectorKeySourceType] = VectorSourceTypeImage
	} else {
		out[VectorKeySourceID] = strVal(m, "chunk_id")
		out[VectorKeySourceType] = VectorSourceTypeChunk
	}
	return out
}

// SourceIDIsGeneratedQuestion 生成问题行判定（WK IsGeneratedQuestionSource
// 同构：source_id != chunk_id 且前缀 = chunkID+"-"）
func SourceIDIsGeneratedQuestion(chunkID, sourceID string) bool {
	if chunkID == "" || sourceID == "" || sourceID == chunkID {
		return false
	}
	return len(sourceID) > len(chunkID)+1 && sourceID[:len(chunkID)+1] == chunkID+"-"
}

// strVal 取 map 中的字符串值（int 转字符串，其余返回空串）。
func strVal(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	if v, ok := m[k].(int); ok {
		return strconv.Itoa(v)
	}
	return ""
}
