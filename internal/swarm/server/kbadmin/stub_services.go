package kbadmin

import "errors"

// ──────────────────────────── 全局变量 ────────────────────────────

// ErrNotImplemented 方法待后续批次实现（分发层映射 KB_NOT_IMPLEMENTED）
var ErrNotImplemented = errors.New("kb method not implemented yet")

// ──────────────────────────── 结构体 ────────────────────────────

// SearchService 检索测试编排骨架（30.6b 回填：调 retrieval Retrieve + 召回来源徽标）
type SearchService struct {
	store *Store
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSearchService 构造 SearchService
func NewSearchService(store *Store) *SearchService { return &SearchService{store: store} }

// Test 检索测试（30.6 回填）
func (s *SearchService) Test() error { return ErrNotImplemented }
