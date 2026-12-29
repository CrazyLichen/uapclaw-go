package kbadmin

import (
	"errors"

	"gorm.io/gorm"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ChunkDAO kb_chunk_meta 与 kb_chunk_revision 表数据访问
type ChunkDAO struct {
	db *gorm.DB
}

// ──────────────────────────── 全局变量 ────────────────────────────
// ErrChunkNotFound 分块不存在
var ErrChunkNotFound = errors.New("chunk not found")

// ──────────────────────────── 导出函数 ────────────────────────────
// NewChunkDAO 构造 ChunkDAO
func NewChunkDAO(db *gorm.DB) *ChunkDAO { return &ChunkDAO{db: db} }

// CreateMeta 新建分块元数据
func (d *ChunkDAO) CreateMeta(m *KBChunkMeta) error { return d.db.Create(m).Error }

// GetMeta 按 ID 查询分块元数据；不存在返回 ErrChunkNotFound
func (d *ChunkDAO) GetMeta(id string) (*KBChunkMeta, error) {
	var m KBChunkMeta
	if err := d.db.First(&m, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return &m, nil
}

// ListByIDs 批量按 ID 查询分块元数据（31.5r 对齐 WeKnora
// listChunksByIDWithShared——检索命中富化/父块回捞共用；缺失 ID 不报错，
// 返回命中行）
func (d *ChunkDAO) ListByIDs(ids []string) (map[string]*KBChunkMeta, error) {
	if len(ids) == 0 {
		return map[string]*KBChunkMeta{}, nil
	}
	var list []KBChunkMeta
	if err := d.db.Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, err
	}
	out := make(map[string]*KBChunkMeta, len(list))
	for i := range list {
		out[list[i].ID] = &list[i]
	}
	return out, nil
}

// ListByKB 按 KB 全量列出分块（30.6c generateProfile 采样数据源）
func (d *ChunkDAO) ListByKB(kbID string) ([]KBChunkMeta, error) {
	var list []KBChunkMeta
	// 31.5j：按文档内序号排序（chunk UUID 主键序=随机，现场乱序根因）
	err := d.db.Where("kb_id = ?", kbID).
		Order("chunk_index ASC, rowid ASC").Find(&list).Error
	return list, err
}

// ListByDoc 按文档列出分块
func (d *ChunkDAO) ListByDoc(docID string) ([]KBChunkMeta, error) {
	var list []KBChunkMeta
	// 31.5j：文档内序号排序（同 ListByKB）
	err := d.db.Where("doc_id = ?", docID).
		Order("chunk_index ASC, rowid ASC").Find(&list).Error
	return list, err
}

// UpdateMeta 更新分块元数据
func (d *ChunkDAO) UpdateMeta(m *KBChunkMeta) error { return d.db.Save(m).Error }

// DeleteMeta 按 ID 删除分块元数据
func (d *ChunkDAO) DeleteMeta(id string) error {
	return d.db.Delete(&KBChunkMeta{}, "id = ?", id).Error
}

// DeleteByDoc 按 docID 删除全部 chunk 台账行（重解析前清旧分块：
// 向量库侧由 embedStep 先删后建对齐，两侧同步防陈旧 chunk 累积）
// DeleteByKB 删除库下全部分块台账 + 版本历史（删库台账清理；30.10 孤儿行缺陷修复）
func (d *ChunkDAO) DeleteByKB(kbID string) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("chunk_id IN (?)",
			tx.Model(&KBChunkMeta{}).Select("id").Where("kb_id = ?", kbID),
		).Delete(&KBChunkRevision{}).Error; err != nil {
			return err
		}
		return tx.Where("kb_id = ?", kbID).Delete(&KBChunkMeta{}).Error
	})
}

// DeleteByDoc 删除指定文档的全部知识块元数据记录。
func (d *ChunkDAO) DeleteByDoc(docID string) error {
	return d.db.Delete(&KBChunkMeta{}, "doc_id = ?", docID).Error
}

// CreateRevision 追加版本记录
func (d *ChunkDAO) CreateRevision(r *KBChunkRevision) error { return d.db.Create(r).Error }

// ListRevisions 按分块列出版本（版本号倒序）
func (d *ChunkDAO) ListRevisions(chunkID string) ([]KBChunkRevision, error) {
	var list []KBChunkRevision
	err := d.db.Where("chunk_id = ?", chunkID).Order("revision DESC").Find(&list).Error
	return list, err
}

// GetRevision 按 chunk+版本取单条（revert 数据源）；不存在返回 ErrChunkNotFound
func (d *ChunkDAO) GetRevision(chunkID string, revision int64) (*KBChunkRevision, error) {
	var r KBChunkRevision
	if err := d.db.First(&r, "chunk_id = ? AND revision = ?", chunkID, revision).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return &r, nil
}

// ListByDocPaged 按 KB/文档分页列出分块元数据 + 总数（kb.chunk.list 消费）
func (d *ChunkDAO) ListByDocPaged(kbID, docID string, offset, limit int) ([]KBChunkMeta, int64, error) {
	var total int64
	q := d.db.Model(&KBChunkMeta{})
	if kbID != "" {
		q = q.Where("kb_id = ?", kbID)
	}
	if docID != "" {
		q = q.Where("doc_id = ?", docID)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []KBChunkMeta
	if err := q.Order("chunk_index ASC, rowid ASC").Offset(offset).Limit(limit).Find(&list).Error; err != nil {
		return nil, 0, err
	}
	return list, total, nil
}
