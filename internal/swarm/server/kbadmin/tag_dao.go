package kbadmin

import (
	"errors"

	"gorm.io/gorm"
)

// tag_dao.go kb_tag 表数据访问（WeKnora tag 实体对齐：KB 内标签库 CRUD）。

// ──────────────────────────── 全局变量 ────────────────────────────

// ErrTagNotFound 标签不存在
var ErrTagNotFound = errors.New("kb tag not found")

// ErrTagDuplicate 同 KB 内标签名冲突
var ErrTagDuplicate = errors.New("kb tag duplicate")

// ──────────────────────────── 结构体 ────────────────────────────

// TagDAO kb_tag 表数据访问
type TagDAO struct {
	db *gorm.DB
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTagDAO 构造 TagDAO
func NewTagDAO(db *gorm.DB) *TagDAO { return &TagDAO{db: db} }

// List 按 KB 列出标签（名称序）
func (d *TagDAO) List(kbID string) ([]KBTag, error) {
	var tags []KBTag
	if err := d.db.Where("kb_id = ?", kbID).Order("name").Find(&tags).Error; err != nil {
		return nil, err
	}
	return tags, nil
}

// ListByIDs 按 ID 批量取（上传指派校验用）
func (d *TagDAO) ListByIDs(ids []string) ([]KBTag, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var tags []KBTag
	if err := d.db.Where("id IN ?", ids).Find(&tags).Error; err != nil {
		return nil, err
	}
	return tags, nil
}

// Create 新建标签；同 KB 同名返回 ErrTagDuplicate
func (d *TagDAO) Create(tag *KBTag) error {
	var n int64
	if err := d.db.Model(&KBTag{}).Where("kb_id = ? AND name = ?", tag.KBID, tag.Name).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return ErrTagDuplicate
	}
	return d.db.Create(tag).Error
}

// Delete 删除标签；不存在返回 ErrTagNotFound
func (d *TagDAO) Delete(id string) error {
	res := d.db.Delete(&KBTag{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrTagNotFound
	}
	return nil
}
