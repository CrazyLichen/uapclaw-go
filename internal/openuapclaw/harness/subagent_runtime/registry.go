package subagent_runtime

import (
	"sort"
	"sync"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SpawnReservation 一次待创建子代理实例的容量预留占位。
// Python: SpawnReservation (registry.py:17)
type SpawnReservation struct {
	// registry 所属注册表
	registry *SubagentRegistry
	// active 预留是否仍有效
	active bool
}

// SubagentRegistry 活跃子代理实例的配额账本与元数据索引。
// Python: SubagentRegistry (registry.py:39)
type SubagentRegistry struct {
	// mu 保护表与待创建计数
	mu sync.Mutex
	// config 运行时配置
	config SubagentRuntimeConfig
	// table 活跃实例元数据表
	table map[string]*SubagentMetadata
	// pending 已预留但尚未注册的实例数
	pending int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentRegistry 创建注册表。
// Python: SubagentRegistry.__init__ (registry.py:42)
func NewSubagentRegistry(config SubagentRuntimeConfig) *SubagentRegistry {
	return &SubagentRegistry{
		config: config,
		table:  map[string]*SubagentMetadata{},
	}
}

// Count 返回活跃实例数加待创建预留数。
// Python: SubagentRegistry.count (registry.py:49)
func (r *SubagentRegistry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.table) + r.pending
}

// ReserveSlot 预留一个实例槽位；超限时返回容量无效错误（123030）。
// Python: SubagentRegistry.reserve_slot (registry.py:52)
func (r *SubagentRegistry) ReserveSlot() (*SpawnReservation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := r.config.MaxSubagents
	count := len(r.table) + r.pending
	if count >= limit {
		return nil, RaiseSubagentCapacityInvalid(count, limit)
	}
	r.pending++
	return &SpawnReservation{registry: r, active: true}, nil
}

// Register 注册活跃实例元数据。
// Python: SubagentRegistry.register (registry.py:59)
func (r *SubagentRegistry) Register(metadata SubagentMetadata) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := metadata
	r.table[metadata.SubagentID] = &cp
}

// Release 移除活跃实例元数据。
// Python: SubagentRegistry.release (registry.py:62)
func (r *SubagentRegistry) Release(subagentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.table, subagentID)
}

// Touch 刷新实例最近使用时间（单调时钟秒）。
// Python: SubagentRegistry.touch (registry.py:65)
func (r *SubagentRegistry) Touch(subagentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if metadata, ok := r.table[subagentID]; ok {
		metadata.LastUsedAt = monotonicNow()
	}
}

// FindMetadata 按 ID 查找活跃实例元数据（返回副本指针，不存在返回 nil）。
// Python: SubagentRegistry.find_metadata (registry.py:71)
func (r *SubagentRegistry) FindMetadata(subagentID string) *SubagentMetadata {
	r.mu.Lock()
	defer r.mu.Unlock()
	metadata, ok := r.table[subagentID]
	if !ok {
		return nil
	}
	cp := *metadata
	return &cp
}

// UpdateMetadata 就地更新表中元数据（Go 侧适配：Python 直接改 metadata 对象字段，
// Go 返回值是副本，需要显式写回）。
func (r *SubagentRegistry) UpdateMetadata(subagentID string, mutate func(metadata *SubagentMetadata)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if metadata, ok := r.table[subagentID]; ok {
		mutate(metadata)
	}
}

// ListLive 返回按创建时间排序的活跃实例元数据列表。
// Python: SubagentRegistry.list_live (registry.py:74)
func (r *SubagentRegistry) ListLive() []SubagentMetadata {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]SubagentMetadata, 0, len(r.table))
	for _, metadata := range r.table {
		list = append(list, *metadata)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt < list[j].CreatedAt })
	return list
}

// LRUCandidates 返回按最近使用时间升序排列的候选 ID（最久未用在前）。
// Python: SubagentRegistry.lru_candidates (registry.py:77)
func (r *SubagentRegistry) LRUCandidates() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]SubagentMetadata, 0, len(r.table))
	for _, metadata := range r.table {
		list = append(list, *metadata)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].LastUsedAt < list[j].LastUsedAt })
	ids := make([]string, 0, len(list))
	for _, metadata := range list {
		ids = append(ids, metadata.SubagentID)
	}
	return ids
}

// Register 提交预留并注册实例元数据。
// Python: SpawnReservation.commit (registry.py:23)
func (r *SpawnReservation) Commit(metadata SubagentMetadata) {
	if r == nil || !r.active {
		return
	}
	r.registry.Register(metadata)
	r.registry.releasePending()
	r.active = false
}

// Rollback 回滚预留（释放待创建计数）。
// Python: SpawnReservation.rollback (registry.py:31)
func (r *SpawnReservation) Rollback() {
	if r == nil || !r.active {
		return
	}
	r.registry.releasePending()
	r.active = false
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// releasePending 释放一个待创建预留计数。
// Python: SubagentRegistry.release_pending (registry.py:82)
func (r *SubagentRegistry) releasePending() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending > 0 {
		r.pending--
	}
}
