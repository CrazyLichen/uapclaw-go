package indexer

// ChunkEditor 分块级向量操作能力接口（30.6a 侵入点，spec
// 2026-11-29-domain30-30.6a-chunk-mgmt §3 落点勘误：indexer 层而非
// knowledgebase 层——kbadmin 全链经 CreateIndexer 直调（embedStep/enhance
// 先例），kb 实例构造路径不存在；chroma 文档 id 即 chunk id（chroma.go
// BuildIndex `item["id"] = chunk.ID`），按 id 原位操作天然可行）。
//
// 独立小接口而非扩 Indexer：四个 Indexer 实现中仅 chroma_bleve（默认
// provider）支持按 chunk id 原位操作；扩大会迫使 sqlite/milvus 空实现。
// 调用方（kbadmin ChunkService）经 CreateIndexer 取得后类型断言到本接口，
// 断言失败统一映射 ErrChunkOpUnsupported（错误码 CHUNK_OP_UNSUPPORTED）。

import (
	"context"
	"errors"

	chromav2 "github.com/amikos-tech/chroma-go/pkg/api/v2"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ErrChunkOpUnsupported 当前 indexer provider 不支持 chunk 级操作
// （kbadmin 侧映射 CHUNK_OP_UNSUPPORTED；集成测试对 sqlite provider
// KB 断言该路径）
var ErrChunkOpUnsupported = errors.New("chunk-level ops unsupported by this indexer provider")

// ErrChunkNotFound 向量库中不存在指定 chunk 条目（台账残留时降级空正文，
// 非阻塞；Update/SetEnabled 前置取数失败则上抛）
var ErrChunkNotFound = errors.New("chunk not found in vector store")

// ──────────────────────────── 接口 ────────────────────────────

// ChunkEditor 分块级向量操作能力接口（kbadmin 分块管理编排骨架的向量半边）
type ChunkEditor interface {
	// GetChunk 按 chunk id 取回正文与元数据（kb.chunk.list 正文回查；
	// 返回的 TextChunk.Metadata 为普通 map，DocID 取 document_id 字段）。
	// indexName 为 collection 名（kbadmin 约定 kb_<kbID>_chunks；milvus 无
	// 持久 collection 字段，三 provider 签名对称）。
	GetChunk(ctx context.Context, indexName, chunkID string) (*common.TextChunk, error)
	// DeleteChunk 删除单个 chunk 条目（chroma 半边 + Bleve 半边双删）
	DeleteChunk(ctx context.Context, indexName, chunkID string) (bool, error)
	// UpdateChunk 以新文本替换 chunk 正文（保留原 metadata 与 doc_id，
	// 重嵌向量；向量库先行链的写半边）
	UpdateChunk(ctx context.Context, indexName, chunkID, newText string, embedModel embedding.BaseEmbedding) (bool, error)
	// SetChunkEnabled 更新 enabled 标记（store 不支持 metadata 原位更新，
	// 删 + 重插不改正文——spec 已知偏差 3）。chroma/sqlite 优先原向量重插
	// （不重嵌）；原向量不可得或 milvus（查询回读向量列类型不定）时以
	// embedModel 重嵌兜底，nil 且无原向量时报错。
	SetChunkEnabled(ctx context.Context, indexName, chunkID string, enabled bool, embedModel embedding.BaseEmbedding) (bool, error)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// metadataToMap DocumentMetadata → 普通 map（实现类型 DocumentMetadataImpl
// 持有 Keys()；注意其 GetRaw 返回 MetadataValue 包装体，须二次解包为裸值，
// 否则 NewDocumentMetadataFromMap 重入时会整条拒收静默丢元数据）
func metadataToMap(m chromav2.DocumentMetadata) map[string]any {
	out := map[string]any{}
	unwrap := func(v any) any {
		if mv, ok := v.(chromav2.MetadataValue); ok {
			if raw, ok := mv.GetRaw(); ok {
				return raw
			}
			return nil
		}
		return v
	}
	if impl, ok := m.(*chromav2.DocumentMetadataImpl); ok {
		for _, k := range impl.Keys() {
			if v, ok := impl.GetRaw(k); ok {
				out[k] = unwrap(v)
			}
		}
		return out
	}
	for _, k := range []string{"kb_id", "enabled", "chunk_id", "document_id", "kind"} {
		if v, ok := m.GetRaw(k); ok {
			out[k] = unwrap(v)
		}
	}
	return out
}

// ──────────────────────────── 导出函数 ────────────────────────────

// GetChunk 按 chunk id 取回（chroma id == chunk id，BuildIndex 建链）。
// document_id 存在 store 文档字段而非 metadata，取回后回填到 DocID。
func (ci *ChromaBleveIndexer) GetChunk(ctx context.Context, indexName, chunkID string) (*common.TextChunk, error) {
	res, err := ci.store.Inner().Collection().Get(ctx, chromav2.WithIDs(chromav2.DocumentID(chunkID)),
		chromav2.WithInclude(chromav2.IncludeDocuments, chromav2.IncludeMetadatas))
	if err != nil {
		logger.Error(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("get chunk failed")
		return nil, err
	}
	if res.Count() == 0 {
		return nil, ErrChunkNotFound
	}
	chunk := &common.TextChunk{ID: chunkID, Metadata: map[string]any{}}
	if docs := res.GetDocuments(); len(docs) > 0 && docs[0] != nil {
		chunk.Text = docs[0].ContentString()
	}
	if metas := res.GetMetadatas(); len(metas) > 0 && metas[0] != nil {
		chunk.Metadata = metadataToMap(metas[0])
	}
	// document_id 入库时写入 metadata（addBatch：metadata[docIDField]=str(docID)）
	if docID, ok := chunk.Metadata["document_id"].(string); ok {
		chunk.DocID = docID
	}
	return chunk, nil
}

// DeleteChunk 删除单个 chunk（Bleve 先删 → chroma 后删，store.Delete 双删咽喉）
func (ci *ChromaBleveIndexer) DeleteChunk(ctx context.Context, indexName, chunkID string) (bool, error) {
	return ci.store.Delete(ctx, []string{chunkID}, nil)
}

// UpdateChunk 新文重嵌替换：Get 老条目 → 保留 metadata/doc_id 换正文 → 先删后建。
// embedModel 由调用方（kbadmin，经 KB config 装配）传入；nil 时 BuildIndex
// 内嵌计算跳过（向量缺失由调用方语义保证，本接口不做二次校验）。
func (ci *ChromaBleveIndexer) UpdateChunk(ctx context.Context, indexName, chunkID, newText string, embedModel embedding.BaseEmbedding) (bool, error) {
	old, err := ci.GetChunk(ctx, indexName, chunkID)
	if err != nil {
		return false, err
	}
	if _, err := ci.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	ch := common.TextChunk{ID: chunkID, Text: newText, DocID: old.DocID, Metadata: old.Metadata}
	ok, err := ci.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: indexName, IndexType: common.IndexTypeVector}, embedModel)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).
		Msg("chunk updated")
	return true, nil
}

// SetChunkEnabled 启停：store 不支持 metadata 原位更新，删 + 按原向量重插
// （原 embedding 经 Get 带 IncludeEmbeddings 取回，vector 不降维、不重算
// ——spec 已知偏差 3）
func (ci *ChromaBleveIndexer) SetChunkEnabled(ctx context.Context, indexName, chunkID string, enabled bool, embedModel embedding.BaseEmbedding) (bool, error) {
	res, err := ci.store.Inner().Collection().Get(ctx, chromav2.WithIDs(chromav2.DocumentID(chunkID)),
		chromav2.WithInclude(chromav2.IncludeDocuments, chromav2.IncludeMetadatas, chromav2.IncludeEmbeddings))
	if err != nil {
		logger.Error(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("set chunk enabled: get failed")
		return false, err
	}
	if res.Count() == 0 {
		return false, ErrChunkNotFound
	}

	old := &common.TextChunk{ID: chunkID, Metadata: map[string]any{}}
	if docs := res.GetDocuments(); len(docs) > 0 && docs[0] != nil {
		old.Text = docs[0].ContentString()
	}
	if metas := res.GetMetadatas(); len(metas) > 0 && metas[0] != nil {
		old.Metadata = metadataToMap(metas[0])
	}
	if docID, ok := old.Metadata["document_id"].(string); ok {
		old.DocID = docID
	}
	if embs := res.GetEmbeddings(); len(embs) > 0 && embs[0] != nil && embs[0].Len() > 0 {
		// chroma 内部存 float32，TextChunk.Embedding 契约为 []float64（addBatch 断言），
		// 逐元素转换保真（不重算、不降维）
		f32 := embs[0].ContentAsFloat32()
		vec := make([]float64, len(f32))
		for i, v := range f32 {
			vec[i] = float64(v)
		}
		old.Embedding = vec
	}

	old.Metadata["enabled"] = enabled
	if _, err := ci.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	ch := common.TextChunk{ID: chunkID, Text: old.Text, DocID: old.DocID,
		Metadata: old.Metadata, Embedding: old.Embedding}
	ok, err := ci.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexType: common.IndexTypeVector}, nil)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).Bool("enabled", enabled).
		Msg("chunk enabled flag updated")
	return true, nil
}
