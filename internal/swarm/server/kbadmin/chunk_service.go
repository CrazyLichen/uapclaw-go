package kbadmin

// ChunkService 分块管理编排（30.6a 真实现，spec
// 2026-11-29-domain30-30.6a-chunk-mgmt §4-§8）。
// 编排层只做管理语义（乐观锁、revision 历史、DTO 组装）；
// 向量操作全部经 indexer.ChunkEditor（CreateIndexer 同源路径）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin/chunking"
)

// ──────────────────────────── 常量 ────────────────────────────

// ChunkService 分块管理编排（30.6a 真实现）
type ChunkService struct {
	// store kbadmin SQLite 台账
	store *Store
	// kbFactory collection/indexer 构造接线（具体类型直调，同 KBService 拍板）
	kbFactory *RetrievalKBFactory
}

// ChunkListItem kb.chunk.list 单条响应（台账管理字段 + 向量库正文拼装；
// 30.2 拍板台账不存正文，正文从向量库回查）
type ChunkListItem struct {
	KBChunkMeta
	// Text chunk 正文（向量库回查；台账残留时降级空串 + Warn）
	Text string `json:"text"`
	// Metadata 向量条目元数据透传（31.5b：含 WeKnora 切分面包屑 context_header）
	Metadata map[string]any `json:"metadata,omitempty"`
}

// PreviewRequest kb.chunker.preview 入参（无状态，与 chunker 配置同形）
type PreviewRequest struct {
	// Text 待切分文本
	Text string `json:"text"`
	// ChunkerType 切分器类型（本批仅 text）
	ChunkerType string `json:"chunker_type"`
	// ChunkSize 块大小
	ChunkSize int `json:"chunk_size"`
	// ChunkOverlap 块重叠
	ChunkOverlap int `json:"chunk_overlap"`
	// Separators 递归分隔符集（31.5m-ui：WeKnora separators 对齐）
	Separators []string `json:"separators,omitempty"`
	// TokenLimit token 上限（0 = 不启用）
	TokenLimit int `json:"token_limit,omitempty"`
	// Languages 切分语言集（de/en/zh）
	Languages []string `json:"languages,omitempty"`
	// EnableParentChild 父子分块（预览仅展示子块级粒度）
	EnableParentChild bool `json:"enable_parent_child,omitempty"`
	// ParentChunkSize 父块大小
	ParentChunkSize int `json:"parent_chunk_size,omitempty"`
}

// ──────────────────────────── 常量 ────────────────────────────
// 错误码（spec §10）
const (
	// ErrCodeChunkRevisionConflict 乐观锁冲突（响应附最新 revision）
	ErrCodeChunkRevisionConflict = "CHUNK_REVISION_CONFLICT"
	// ErrCodeChunkNotFound 分块不存在
	ErrCodeChunkNotFound = "CHUNK_NOT_FOUND"
	// ErrCodeChunkOpUnsupported 当前 store provider 不支持 chunk 级操作
	ErrCodeChunkOpUnsupported = "CHUNK_OP_UNSUPPORTED"
)

// listChunkDefaultLimit kb.chunk.list 默认分页大小
const listChunkDefaultLimit = 20

// ──────────────────────────── 全局变量 ────────────────────────────
// ErrRevisionConflict 乐观锁冲突哨兵（分发层映射 CHUNK_REVISION_CONFLICT
// 并附最新 revision）
var ErrRevisionConflict = errors.New("chunk revision conflict")

// chunkEmbedFactory embedding 装配钩子（单测替换装配面；生产恒为
// buildEmbedModel——对齐 enhance.go enhanceLLMHook 先例）
var chunkEmbedFactory = buildEmbedModel

// kbEmbedFactory 检索 KB 实例的 embedding 装配钩子（30.6b；同上先例）
var kbEmbedFactory = buildEmbedModel

// ──────────────────────────── 导出函数 ────────────────────────────
// NewChunkService 构造 ChunkService
func NewChunkService(store *Store, kbFactory *RetrievalKBFactory) *ChunkService {
	return &ChunkService{store: store, kbFactory: kbFactory}
}

// Meta 按 id 取台账元数据（分发层冲突响应附最新 revision 用）
func (s *ChunkService) Meta(chunkID string) (*KBChunkMeta, error) {
	return s.store.Chunk().GetMeta(chunkID)
}

// Update 编辑链（spec §4 固定顺序：revision 校验 → 旧文入 revision 表 →
// 向量库先行 → 台账 revision+1；②/③ 失败不写台账，幂等重试安全）。
// newText 非空触发重嵌替换；enabled 显式传值触发启停（不重嵌）。
// kbIDHint 为分块不存在时的库归属探测（请求可选 kb_id；sqlite/milvus KB
// 的 chunk.update 统一 CHUNK_OP_UNSUPPORTED，先于 CHUNK_NOT_FOUND）。
func (s *ChunkService) Update(ctx context.Context, chunkID, newText string,
	reqRevision int64, enabled *bool, kbIDHint string) (*KBChunkMeta, error) {
	// ① 先取台账（kbID 归属）；不存在暂存错误，待 provider 能力检查后放行
	meta, metaErr := s.store.Chunk().GetMeta(chunkID)
	kbID := kbIDHint
	if metaErr == nil {
		kbID = meta.KBID
	}
	editor, emb, err := s.chunkEditor(ctx, kbID)
	if err != nil {
		return nil, err
	}
	if metaErr != nil {
		return nil, metaErr
	}
	// 乐观锁校验（冲突响应附最新 revision，由分发层从 Meta 回查）
	if meta.Revision != reqRevision {
		return nil, fmt.Errorf("%w: latest=%d", ErrRevisionConflict, meta.Revision)
	}
	// ② 旧文入历史（快照取台账正文真相源——标题前缀进索引文本后，向量
	// 回查文本含 "标题\n正文" 前缀，与编辑写入的裸正文口径不一致，会把
	// 标题带进 ledger（2026-12-21 实测 chunk_mgmt revert 回归暴露）；
	// 台账 Content 空（存量行/中断）降级向量回查，与 chunk.list 兜底同序）
	oldText := meta.Content
	if oldText == "" {
		old, gerr := editor.GetChunk(ctx, chunkIndexName(kbID), chunkID)
		if gerr != nil {
			return nil, gerr
		}
		oldText = old.Text
	}
	rev := &KBChunkRevision{ID: uuid.NewString(), ChunkID: chunkID,
		Revision: meta.Revision, CreatedAt: time.Now().Unix(),
		ContentJSON: chunkSnapshotJSON(&common.TextChunk{ID: chunkID, Text: oldText, DocID: meta.DocID})}
	if err := s.store.Chunk().CreateRevision(rev); err != nil {
		return nil, err
	}
	// ③ 向量库先行（启停与编辑可同请求叠加）
	if enabled != nil {
		if _, err := editor.SetChunkEnabled(ctx, chunkIndexName(kbID), chunkID, *enabled, emb); err != nil {
			return nil, err
		}
		meta.Enabled = *enabled
	}
	if newText != "" {
		if _, err := editor.UpdateChunk(ctx, chunkIndexName(kbID), chunkID, newText, emb); err != nil {
			return nil, err
		}
		meta.ContentHash = hashChunkText(newText)
		// 31.5r：编辑同步台账正文（对齐 WeKnora chunk 表编辑双写——正文真相
		// 源收敛台账；向量库换文仍先行，失败回滚台账不变）
		meta.Content = newText
	}
	// ④ 台账 revision+1
	meta.Revision++
	if err := s.store.Chunk().UpdateMeta(meta); err != nil {
		return nil, err
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).
		Int64("revision", meta.Revision).
		Bool("enabled_changed", enabled != nil).
		Bool("text_changed", newText != "").
		Msg("kb chunk updated")
	return meta, nil
}

// Revert 回滚链（spec §5）：取目标版本正文快照 → 走同一条 Update 链
// （等效"把旧文再编辑一次"，产生新 revision，历史不断链）
func (s *ChunkService) Revert(ctx context.Context, chunkID string, targetRevision int64) (*KBChunkMeta, error) {
	meta, err := s.store.Chunk().GetMeta(chunkID)
	if err != nil {
		return nil, err
	}
	rev, err := s.store.Chunk().GetRevision(chunkID, targetRevision)
	if err != nil {
		return nil, err
	}
	var snap struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(rev.ContentJSON), &snap); err != nil {
		return nil, fmt.Errorf("解析版本快照失败: %w", err)
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).
		Int64("target_revision", targetRevision).
		Msg("kb chunk revert started")
	return s.Update(ctx, chunkID, snap.Text, meta.Revision, nil, "")
}

// SetEnabled 启停端点（spec §4：不触发重嵌）
func (s *ChunkService) SetEnabled(ctx context.Context, chunkID string, enabled bool) (*KBChunkMeta, error) {
	meta, err := s.store.Chunk().GetMeta(chunkID)
	if err != nil {
		return nil, err
	}
	return s.Update(ctx, chunkID, "", meta.Revision, &enabled, meta.KBID)
}

// Delete 删除链（spec §6）：向量库先行 → DAO 删行 → revision 历史保留可查
func (s *ChunkService) Delete(ctx context.Context, chunkID string) error {
	meta, err := s.store.Chunk().GetMeta(chunkID)
	if err != nil {
		return err
	}
	// 31.5c：父块不进向量索引——跳过向量删除直接删台账
	if meta.ChunkType == "parent_text" {
		if err := s.store.Chunk().DeleteMeta(chunkID); err != nil {
			return err
		}
		logger.Info(logComponent).Str("chunk_id", chunkID).Str("kb_id", meta.KBID).
			Msg("kb parent chunk deleted")
		return nil
	}
	editor, _, err := s.chunkEditor(ctx, meta.KBID)
	if err != nil {
		return err
	}
	// 向量库先行（设计文档 §7 操作顺序固定）
	if _, err := editor.DeleteChunk(ctx, chunkIndexName(meta.KBID), chunkID); err != nil {
		return err
	}
	if err := s.store.Chunk().DeleteMeta(chunkID); err != nil {
		return err
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).Str("kb_id", meta.KBID).
		Msg("kb chunk deleted")
	return nil
}

// Revisions 版本历史列表（DAO 倒序直传；limit<=0 取全部）
func (s *ChunkService) Revisions(chunkID string, limit int) ([]KBChunkRevision, error) {
	// 无 GetMeta 前置：chunk 删除后历史保留可查（spec §6）
	list, err := s.store.Chunk().ListRevisions(chunkID)
	if err != nil {
		return nil, err
	}
	if limit > 0 && limit < len(list) {
		list = list[:limit]
	}
	return list, nil
}

// List 分页 + 正文回查（spec §7）
func (s *ChunkService) List(ctx context.Context, kbID, docID string, offset, limit int) ([]ChunkListItem, int64, error) {
	if limit <= 0 {
		limit = listChunkDefaultLimit
	}
	metas, total, err := s.store.Chunk().ListByDocPaged(kbID, docID, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	editor, _, err := s.chunkEditor(ctx, kbID)
	if err != nil {
		return nil, 0, err
	}
	out := make([]ChunkListItem, 0, len(metas))
	for i := range metas {
		item := ChunkListItem{KBChunkMeta: metas[i]}
		// 31.5r：正文真相源收敛台账（对齐 WeKnora——全块正文落 Content 列；
		// 31.5c 时代父块直读/子块向量回查二分废止）；面包屑/图片等富字段
		// 从台账列透传 metadata（向量 payload 固定键集后不再持久化）
		item.Text = metas[i].Content
		mm := map[string]any{}
		if metas[i].ContextHeader != "" {
			mm["context_header"] = metas[i].ContextHeader
		}
		if metas[i].ImageInfo != "" {
			mm["image_info"] = metas[i].ImageInfo
		}
		if metas[i].MetadataJSON != "" {
			var extra map[string]any
			if json.Unmarshal([]byte(metas[i].MetadataJSON), &extra) == nil {
				for k, v := range extra {
					mm[k] = v
				}
			}
		}
		item.Metadata = mm
		if metas[i].Content == "" {
			// 台账正文缺失（存量行/中断）降级向量回查，不阻塞列表
			ch, err := editor.GetChunk(ctx, chunkIndexName(kbID), metas[i].ID)
			switch {
			case err == nil:
				item.Text = ch.Text
			case errors.Is(err, indexer.ErrChunkNotFound):
				logger.Warn(logComponent).Str("chunk_id", metas[i].ID).
					Msg("kb chunk list: vector entry missing, empty text fallback")
			default:
				return nil, 0, err
			}
		}
		out = append(out, item)
	}
	return out, total, nil
}

// ListQuestions 生成问题列表（30.4 落库的 questions_json 直读，不查库）
func (s *ChunkService) ListQuestions(chunkID string) ([]string, error) {
	meta, err := s.store.Chunk().GetMeta(chunkID)
	if err != nil {
		return nil, err
	}
	if meta.QuestionsJSON == "" {
		return []string{}, nil
	}
	var questions []string
	if err := json.Unmarshal([]byte(meta.QuestionsJSON), &questions); err != nil {
		return nil, fmt.Errorf("解析生成问题失败: %w", err)
	}
	return questions, nil
}

// Preview 无状态试切（spec §8）：13.x chunker 直接构造 → 切分 → 块列表；
// 不落任何库、不动 KB 实例。31.5h：返回诊断（实际胜出 tier），预览端点补
// tier/统计展示（KBChunkingDebug 对齐）。
func (s *ChunkService) Preview(ctx context.Context, req PreviewRequest) ([]common.TextChunk, *chunking.Diagnostics, error) {
	// 31.5b：WeKnora 切分器接线——策略全量透传（auto/heading/heuristic/recursive/
	// legacy），与解析管线共用 SplitDocText（预览所见 = 入库所得）
	if req.ChunkSize <= 0 {
		req.ChunkSize = defaultChunkerChunkSize
	}
	if req.ChunkOverlap <= 0 {
		req.ChunkOverlap = defaultChunkerChunkOverlap
	}
	chunks, diag := SplitDocTextWithDiagnostics([]reranker.Document{{Text: req.Text}},
		ChunkerConfig{Type: WeknoraStrategy(req.ChunkerType), ChunkSize: req.ChunkSize, ChunkOverlap: req.ChunkOverlap,
			Separators: req.Separators, TokenLimit: req.TokenLimit, Languages: req.Languages})
	return chunks, diag, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// chunkEditor 取 ChunkEditor 能力（CreateIndexer 同源路径；不支持 provider
// 统一哨兵 ErrChunkOpUnsupported，分发层映射 CHUNK_OP_UNSUPPORTED）
func (s *ChunkService) chunkEditor(ctx context.Context, kbID string) (indexer.ChunkEditor, fembedding.BaseEmbedding, error) {
	idx, err := s.kbFactory.CreateIndexer(ctx, kbID)
	if err != nil {
		return nil, nil, err
	}
	editor, ok := idx.(indexer.ChunkEditor)
	if !ok {
		return nil, nil, fmt.Errorf("%w: indexer %T", indexer.ErrChunkOpUnsupported, idx)
	}
	cfg, _ := s.kbFactory.Config(kbID)
	emb, err := chunkEmbedFactory(cfg)
	if err != nil {
		return nil, nil, err
	}
	return editor, emb, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// chunkIndexName kbadmin chunk collection 名约定（与 pipeline embedStep 同源）
func chunkIndexName(kbID string) string { return "kb_" + kbID + "_chunks" }

// hashChunkText chunk 正文 sha256 hex（对齐 doc content_hash 惯例）
func hashChunkText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// chunkSnapshotJSON 版本快照序列化（正文 + doc_id；序列化失败落空串不阻塞——
// 定位/快照属增强数据，同 marshalLocators 纪律）
func chunkSnapshotJSON(ch *common.TextChunk) string {
	if ch == nil {
		return "{}"
	}
	b, err := json.Marshal(map[string]any{"text": ch.Text, "doc_id": ch.DocID})
	if err != nil {
		logger.Warn(logComponent).Str("chunk_id", ch.ID).Err(err).
			Msg("marshal chunk snapshot failed")
		return "{}"
	}
	return string(b)
}
