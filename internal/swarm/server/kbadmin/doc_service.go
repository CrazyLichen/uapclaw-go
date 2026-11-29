package kbadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ErrDocDuplicate 同 KB 内 content_hash 冲突（spec §4 DOC_DUPLICATE）
var ErrDocDuplicate = errors.New("doc duplicate in kb")

// ErrDocParseActive 文档解析在途（pending/processing 不可 reparse）
var ErrDocParseActive = errors.New("doc parse in progress")

// ──────────────────────────── 结构体 ────────────────────────────

// DocService 文档管理编排（30.2 真实现：解析任务/重解析/取消/列表；
// 上传分帧编排见 doc_upload.go，数据面见 upload_store.go）
type DocService struct {
	// store kbadmin SQLite 存储
	store *Store
	// uploads 30.5 上传槽位表
	uploads *UploadStore
	// enqueue 解析任务提交口（worker 装配期接线；nil 时任务仅落库不入队——测试用）
	enqueue func(taskID string)
	// cancelFn 取消在途任务的回调（worker 装配期接线；nil 走 DAO 直接标 cancelled）
	cancelFn func(taskID string) bool
	// kbFactory chunk 级向量操作接线（30.6c 删除链；具体类型直调同域拍板）
	kbFactory *RetrievalKBFactory
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDocService 构造 DocService（kbFactory 可空——删除链以外的调用方零感知）
func NewDocService(store *Store, kbFactory *RetrievalKBFactory) *DocService {
	return &DocService{store: store, kbFactory: kbFactory}
}

// SetEnqueue 注入任务唤醒回调（worker 装配期调用）
func (s *DocService) SetEnqueue(fn func(taskID string)) { s.enqueue = fn }

// SetCancelFn 注入在途取消回调（worker 装配期调用）
func (s *DocService) SetCancelFn(fn func(taskID string) bool) { s.cancelFn = fn }

// SubmitParseTask 建解析任务：KB 存在校验 → hash 去重 → 建 kb_doc(pending) +
// kb_task(pending) → 唤醒 worker（spec §3 数据流入口）
func (s *DocService) SubmitParseTask(kbID, fileName, finalPath string, size int64, contentHash string) (*KBTask, *KBDoc, error) {
	if _, err := s.store.KB().Get(kbID); err != nil {
		return nil, nil, ErrKBNotFound
	}
	// 去重判据：同 KB 内已存在同 hash 且非 failed/cancelled 的文档（可重传修复）
	existing, err := s.store.Doc().ListByKB(kbID)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range existing {
		if d.ContentHash == contentHash && d.ParseStatus != "failed" && d.ParseStatus != "cancelled" {
			return nil, nil, ErrDocDuplicate
		}
	}
	// contentHash 为空时现场计算（upload 链已在 Complete 复算过，此为兜底）
	if contentHash == "" {
		var herr error
		if contentHash, herr = fileSha256(finalPath); herr != nil {
			return nil, nil, herr
		}
	}
	now := time.Now().Unix()
	doc := &KBDoc{ID: uuid.NewString(), KBID: kbID, FileName: fileName,
		ParseStatus: "pending", ContentHash: contentHash,
		MetaJSON:       mustJSONString(map[string]any{"size": size, "final_path": finalPath}),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}
	if err := s.store.Doc().Create(doc); err != nil {
		return nil, nil, err
	}
	task := &KBTask{ID: uuid.NewString(), DocID: doc.ID, KBID: kbID,
		Status: "pending", CreatedAt: now}
	if err := s.store.Task().Create(task); err != nil {
		_ = s.store.Doc().Delete(doc.ID) // 回滚
		return nil, nil, err
	}
	if s.enqueue != nil {
		s.enqueue(task.ID)
	}
	return task, doc, nil
}

// Reparse 重解析：failed/cancelled/completed 文档建新任务行（旧行保留作历史，spec §3）
func (s *DocService) Reparse(docID string) (*KBTask, error) {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return nil, ErrDocNotFound
	}
	if doc.ParseStatus == "pending" || doc.ParseStatus == "processing" {
		return nil, ErrDocParseActive
	}
	now := time.Now().Unix()
	doc.ParseStatus = "pending"
	doc.RetryCount++
	doc.ErrorMsg = ""
	doc.StallState = "normal"
	doc.UpdatedAt = now
	if err := s.store.Doc().Update(doc); err != nil {
		return nil, err
	}
	// 清旧 chunk 台账行（向量库侧由 embedStep 先删后建对齐；两侧同步防陈旧累积）
	if err := s.store.Chunk().DeleteByDoc(docID); err != nil {
		return nil, err
	}
	task := &KBTask{ID: uuid.NewString(), DocID: doc.ID, KBID: doc.KBID,
		Status: "pending", CreatedAt: now}
	if err := s.store.Task().Create(task); err != nil {
		return nil, err
	}
	if s.enqueue != nil {
		s.enqueue(task.ID)
	}
	return task, nil
}

// CancelParse 取消解析：worker 在途走 ctx 取消（收尾落 cancelled 终态）；
// 否则 DAO 直接标 cancelled（pending 任务无执行体）
func (s *DocService) CancelParse(taskID string) error {
	task, err := s.store.Task().Get(taskID)
	if err != nil {
		return ErrTaskNotFound
	}
	if task.Status == "pending" || task.Status == "processing" {
		if s.cancelFn != nil && s.cancelFn(taskID) {
			return nil // worker 收尾统一落终态（含推送）
		}
		task.Status = "cancelled"
		task.CancelReason = "user_cancel"
		task.FinishedAt = time.Now().Unix()
		if err := s.store.Task().Update(task); err != nil {
			return err
		}
		doc, derr := s.store.Doc().Get(task.DocID)
		if derr == nil {
			doc.ParseStatus = "cancelled"
			doc.UpdatedAt = time.Now().Unix()
			_ = s.store.Doc().Update(doc)
		}
	}
	return nil
}

// List 文档列表（kb.doc.list；status 非空走状态过滤）
func (s *DocService) List(kbID, status string) ([]KBDoc, error) {
	if status != "" {
		return s.store.Doc().ListByKBAndStatus(kbID, status)
	}
	return s.store.Doc().ListByKB(kbID)
}

// Get 文档详情（kb.doc.get）
func (s *DocService) Get(docID string) (*KBDoc, error) { return s.store.Doc().Get(docID) }

// ──────────────────────────── 非导出函数 ────────────────────────────

// mustJSONString map→JSON 字符串（失败返回 "{}"，仅元数据展示字段）
func mustJSONString(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// DeleteCtx 文档删除链（30.6c spec §1；chunk.delete 同语义：向量库先行 →
// DAO 删 kb_chunk_meta + kb_doc，revision 历史保留可查）。
// ctx 命名避让方法集内既有 Delete（历史签名，转发见下）。
func (s *DocService) Delete(ctx context.Context, docID string) error {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return err
	}
	metas, err := s.store.Chunk().ListByDoc(docID)
	if err != nil {
		return err
	}
	if s.kbFactory != nil && len(metas) > 0 {
		idx, err := s.kbFactory.CreateIndexer(ctx, doc.KBID)
		if err != nil {
			return err
		}
		editor, ok := idx.(indexer.ChunkEditor)
		if !ok {
			return fmt.Errorf("%w: indexer %T", indexer.ErrChunkOpUnsupported, idx)
		}
		indexName := "kb_" + doc.KBID + "_chunks"
		// 向量库先行（设计文档 §7 操作顺序固定）
		for i := range metas {
			if _, err := editor.DeleteChunk(ctx, indexName, metas[i].ID); err != nil {
				return err
			}
		}
	}
	// DAO 半边（文档删除清台账行；revision 历史保留）
	if err := s.store.Chunk().DeleteByDoc(docID); err != nil {
		return err
	}
	return s.store.Doc().Delete(docID)
}

// BatchDelete 批量删除：逐条独立执行，单失败不中断，返回逐条结果
func (s *DocService) BatchDelete(ctx context.Context, docIDs []string) ([]BatchItem, error) {
	out := make([]BatchItem, 0, len(docIDs))
	for _, id := range docIDs {
		err := s.Delete(ctx, id)
		out = append(out, BatchItem{ID: id, OK: err == nil, Error: errString(err)})
	}
	return out, nil
}

// UpdateDoc 文档改名/移动（30.6c；纯 DAO，已入库 chunk 不受影响）
func (s *DocService) UpdateDoc(docID, fileName, folderPath string) (*KBDoc, error) {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return nil, err
	}
	if fileName != "" {
		doc.FileName = fileName
	}
	if folderPath != "" {
		doc.FolderPath = folderPath
	}
	doc.UpdatedAt = time.Now().Unix()
	if err := s.store.Doc().Update(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// BatchReparse 批量重解析：逐条 Reparse，单失败不中断，返回逐条结果
func (s *DocService) BatchReparse(docIDs []string) ([]BatchItem, error) {
	out := make([]BatchItem, 0, len(docIDs))
	for _, id := range docIDs {
		task, err := s.Reparse(id)
		if err != nil {
			out = append(out, BatchItem{ID: id, OK: false, Error: errString(err)})
			continue
		}
		out = append(out, BatchItem{ID: id, OK: true, TaskID: task.ID})
	}
	return out, nil
}

// BatchItem 批量操作单条结果（30.6c 响应契约）
type BatchItem struct {
	// ID 目标条目标识
	ID string `json:"id"`
	// OK 单条成败
	OK bool `json:"ok"`
	// Error 失败原因（成功为空）
	Error string `json:"error,omitempty"`
	// TaskID 重解析成功时的新任务标识
	TaskID string `json:"task_id,omitempty"`
}

// errString 错误转串（nil → 空）
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
