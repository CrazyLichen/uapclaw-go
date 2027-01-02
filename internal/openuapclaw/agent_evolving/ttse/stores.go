package ttse

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CategoryAssignment 分类结果（text, rtype, category）。
// Python: stores.py set_categories 的 assignments 元素 (text, rtype, category)
type CategoryAssignment struct {
	// Text 规则正文
	Text string
	// RType 规则类型 fact/tip
	RType string
	// Category 闭集类目 id
	Category string
}

// SimilarityPair 两条规则的余弦相似度（i < j）。
// Python: stores.py:869 pairwise_sims 的 (i, j, sim) 三元组
type SimilarityPair struct {
	// I 左侧记录下标
	I int
	// J 右侧记录下标
	J int
	// Score 余弦相似度
	Score float64
}

// TTSERecordStore FACT/TIP 共享经验库（内存态 + JSON 持久化）。
// Python: stores.py TTSERecordStore
type TTSERecordStore struct {
	// config 不可变配置快照（原子发布；读侧每次取副本）
	config atomic.Pointer[TTSEConfig]
	// index 检索索引（Bind 时绑定）
	index *TTSEIndex
	// facts FACT 记录
	facts []map[string]any
	// tips TIP 记录
	tips []map[string]any
	// retired 已退役规则
	retired []map[string]any

	// mu 保护 records/retired 列表与注入时钟字段
	mu sync.Mutex
	// persistMu 保护保存/重载（防并发写盘覆盖）
	persistMu sync.Mutex
	// evolutionLock 跨会话诱导/dream 序列化锁
	evolutionLock sync.Mutex
	// loadedMtime 最近一次加载/保存的磁盘 mtime
	loadedMtime float64
	// injectDirty 是否存在未落盘的注入时钟
	injectDirty bool
	// injectUnsavedHits 自上次落盘以来的未保存命中数
	injectUnsavedHits int
	// lastPersistMono 最近一次落盘单调时刻
	lastPersistMono time.Time
	// injectTimer 注入时钟防抖定时器
	injectTimer *time.Timer
	// timerMu 保护 injectTimer
	timerMu sync.Mutex
	// embeddingMu 保护 embedding 探针/缓存/节流状态
	embeddingMu sync.Mutex
	// embeddingProbe embedding 可用性探针结论（nil 未探测）
	embeddingProbe *bool
	// embeddingProbeAt 最近一次探针单调时刻
	embeddingProbeAt time.Time
	// embeddingCache 规范化文本到向量的 LRU 缓存
	embeddingCache map[string][]float64
	// embeddingCacheOrder LRU 顺序（旧到新）
	embeddingCacheOrder []string
	// embeddingLastCall 最近一次 embedding API 调用单调时刻
	embeddingLastCall time.Time
	// bankSize 活跃库记录数（facts+tips，供缓存上限无锁读取）
	bankSize atomic.Int64
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// embeddingProbeText embedding 可用性探针文本（对齐 Python _EMBED_PROBE_TEXT）。
	embeddingProbeText = "ttse"
	// embeddingProbeRetrySecs 失败探针重试窗口（秒）。
	embeddingProbeRetrySecs = 300.0
	// embeddingCacheSlack 缓存容量超出活跃库规模的余量。
	embeddingCacheSlack = 100
	// embeddingDocBatch 批量 embedding 单批文本数。
	embeddingDocBatch = 32
)

// ──────────────────────────── 全局变量 ────────────────────────────

// sharedStores 进程级共享库单例（按 store_path 归一化键）。
// Python: stores.py _SHARED_STORES
var sharedStores = map[string]*TTSERecordStore{}

// sharedStoresGuard 保护 sharedStores。
var sharedStoresGuard sync.Mutex

// ──────────────────────────── 导出函数 ────────────────────────────

// SharedStore 返回进程级共享经验库（按规范化 store_path 复用）。
// 空 store_path 不缓存；同路径共享同一对象。
// Python: stores.py:251-279 shared_store
func SharedStore(config *TTSEConfig) *TTSERecordStore {
	if config == nil {
		config = NewTTSEConfig()
	}
	key := storeKey(config.StorePath)
	if key == "" {
		store := NewTTSERecordStore(config)
		return store
	}
	sharedStoresGuard.Lock()
	defer sharedStoresGuard.Unlock()
	if store, ok := sharedStores[key]; ok {
		if config.Embedding != nil {
			store.AttachEmbedding(config.Embedding)
		}
		return store
	}
	store := NewTTSERecordStore(config)
	sharedStores[key] = store
	logger.Info(logComponent).Str("path", key).Msg("[TTSERail] shared bank attached")
	return store
}

// ResetSharedStoresForTest 丢弃进程级共享库缓存（测试用）。
// Python: stores.py:282-288 reset_shared_stores
func ResetSharedStoresForTest() {
	sharedStoresGuard.Lock()
	stores := make([]*TTSERecordStore, 0, len(sharedStores))
	for _, store := range sharedStores {
		stores = append(stores, store)
	}
	sharedStores = map[string]*TTSERecordStore{}
	sharedStoresGuard.Unlock()
	for _, store := range stores {
		store.CancelInjectPersist()
	}
}

// NewTTSERecordStore 构造经验库（加载磁盘快照并绑定 BM25 索引）。
// Python: stores.py:291-356 TTSERecordStore.__init__
func NewTTSERecordStore(config *TTSEConfig) *TTSERecordStore {
	if config == nil {
		config = NewTTSEConfig()
	}
	cfgCopy := *config
	store := &TTSERecordStore{
		facts:           []map[string]any{},
		tips:            []map[string]any{},
		retired:         []map[string]any{},
		embeddingCache:  map[string][]float64{},
		lastPersistMono: time.Now(),
	}
	store.config.Store(&cfgCopy)
	store.loadSync()
	store.bankSize.Store(int64(len(store.facts) + len(store.tips)))
	BindTTSEIndex(store)
	return store
}

// Config 返回配置副本（不可变快照语义，调用方修改不影响 store）。
func (s *TTSERecordStore) Config() *TTSEConfig {
	cfg := s.config.Load()
	if cfg == nil {
		return nil
	}
	cp := *cfg
	return &cp
}

// SetConfig 原子发布新的配置快照（深拷贝值，供 rail 热重载使用）。
func (s *TTSERecordStore) SetConfig(cfg TTSEConfig) {
	cp := cfg
	s.config.Store(&cp)
}

// EvolutionLock 返回跨会话演化锁（调用方自行加锁/解锁）。
func (s *TTSERecordStore) EvolutionLock() *sync.Mutex { return &s.evolutionLock }

// AttachEmbedding 绑定或替换 embedding provider；指纹变化时重置探针并触发索引重建。
// Python: stores.py:329-352 attach_embedding
func (s *TTSERecordStore) AttachEmbedding(provider EmbeddingProvider) {
	if provider == nil {
		return
	}
	s.embeddingMu.Lock()
	cfg := s.Config()
	if cfg == nil {
		s.embeddingMu.Unlock()
		return
	}
	if cfg.Embedding != nil && sameEmbeddingFingerprint(cfg.Embedding, provider) {
		s.embeddingMu.Unlock()
		return
	}
	if cfg.Embedding != nil {
		s.embeddingCache = map[string][]float64{}
		s.embeddingCacheOrder = nil
	}
	s.embeddingProbe = nil
	s.embeddingProbeAt = time.Time{}
	cfg.Embedding = provider
	s.config.Store(cfg)
	s.embeddingMu.Unlock()
	if index := s.indexRef(); index != nil {
		index.NoteEmbedding(provider)
	}
}

// HasEmbeddingProvider 返回是否配置 embedding provider。
// Python: stores.py:718-720 has_embedding_provider
func (s *TTSERecordStore) HasEmbeddingProvider() bool {
	cfg := s.Config()
	return cfg != nil && cfg.Embedding != nil
}

func sameEmbeddingFingerprint(a, b EmbeddingProvider) bool {
	return a.ID() == b.ID() && a.Model() == b.Model()
}

// EmbeddingAvailable 探测 embedding 可用性并缓存结论（失败 300 秒后重试）。
// Python: stores.py:722-773 embedding_available
func (s *TTSERecordStore) EmbeddingAvailable(ctx context.Context) bool {
	s.embeddingMu.Lock()
	cfg := s.Config()
	provider := EmbeddingProvider(nil)
	if cfg != nil {
		provider = cfg.Embedding
	}
	if provider == nil {
		s.embeddingMu.Unlock()
		return false
	}
	if s.embeddingProbe != nil {
		if *s.embeddingProbe || time.Since(s.embeddingProbeAt).Seconds() < embeddingProbeRetrySecs {
			v := *s.embeddingProbe
			s.embeddingMu.Unlock()
			return v
		}
	}
	s.embeddingMu.Unlock()

	s.embeddingMu.Lock()
	defer s.embeddingMu.Unlock()
	if s.embeddingProbe != nil {
		if *s.embeddingProbe || time.Since(s.embeddingProbeAt).Seconds() < embeddingProbeRetrySecs {
			return *s.embeddingProbe
		}
	}
	s.waitEmbeddingSlotLocked()
	vec, err := provider.EmbedQuery(ctx, embeddingProbeText)
	verdict := err == nil && len(vec) > 0
	s.embeddingProbe = &verdict
	s.embeddingProbeAt = time.Now()
	if err != nil {
		logger.Warn(logComponent).Str("error", err.Error()).Msg("[TTSERail] embedding unavailable, skipping semantic index")
	} else if !verdict {
		logger.Warn(logComponent).Msg("[TTSERail] embedding unavailable, skipping semantic index: empty embedding")
	}
	return verdict
}

// waitEmbeddingSlotLocked 按 embedding_max_rps 节流 API 调用（summoner 必须持有 embeddingMu）。
// Python: stores.py:608-620 _wait_embedding_slot
func (s *TTSERecordStore) waitEmbeddingSlotLocked() {
	cfg := s.Config()
	if cfg == nil || cfg.EmbeddingMaxRPS <= 0 {
		return
	}
	interval := time.Duration(float64(time.Second) / cfg.EmbeddingMaxRPS)
	if !s.embeddingLastCall.IsZero() {
		if wait := interval - time.Since(s.embeddingLastCall); wait > 0 {
			time.Sleep(wait)
		}
	}
	s.embeddingLastCall = time.Now()
}

// EmbeddingOf 返回文本向量（规范化键缓存，探针失败返回 nil）。
// Python: stores.py:647-714 _embedding_of / embedding_of
func (s *TTSERecordStore) EmbeddingOf(ctx context.Context, text string) ([]float64, error) {
	key := normText(text)
	if key == "" {
		return nil, nil
	}
	s.embeddingMu.Lock()
	if vec, ok := s.embeddingCache[key]; ok {
		copyVec := append([]float64(nil), vec...)
		s.touchEmbeddingCacheLocked(key)
		s.embeddingMu.Unlock()
		return copyVec, nil
	}
	s.embeddingMu.Unlock()
	if !s.HasEmbeddingProvider() || !s.EmbeddingAvailable(ctx) {
		return nil, nil
	}
	cfg := s.Config()
	if cfg == nil || cfg.Embedding == nil {
		return nil, nil
	}
	s.embeddingMu.Lock()
	s.waitEmbeddingSlotLocked()
	s.embeddingMu.Unlock()
	vec, err := cfg.Embedding.EmbedQuery(ctx, text)
	if err != nil {
		logger.Warn(logComponent).Str("error", err.Error()).Msg("[TTSERail] embedding failed, falling back to substring dedup")
		return nil, err
	}
	if len(vec) == 0 {
		return nil, nil
	}
	s.embeddingMu.Lock()
	s.storeEmbeddingLocked(key, vec)
	s.embeddingMu.Unlock()
	return append([]float64(nil), vec...), nil
}

func (s *TTSERecordStore) touchEmbeddingCacheLocked(key string) {
	for i, k := range s.embeddingCacheOrder {
		if k == key {
			s.embeddingCacheOrder = append(append(s.embeddingCacheOrder[:i:i], s.embeddingCacheOrder[i+1:]...), key)
			return
		}
	}
}

func (s *TTSERecordStore) storeEmbeddingLocked(key string, vec []float64) {
	if key == "" || len(vec) == 0 {
		return
	}
	if _, exists := s.embeddingCache[key]; !exists {
		s.embeddingCacheOrder = append(s.embeddingCacheOrder, key)
	}
	s.embeddingCache[key] = append([]float64(nil), vec...)
	s.touchEmbeddingCacheLocked(key)
	// Python: stores.py:633-640 _store_embedding，上限为活跃 FACT+TIP+slack。
	limit := int(s.bankSize.Load()) + embeddingCacheSlack
	for len(s.embeddingCache) > limit && len(s.embeddingCacheOrder) > 0 {
		old := s.embeddingCacheOrder[0]
		s.embeddingCacheOrder = s.embeddingCacheOrder[1:]
		delete(s.embeddingCache, old)
	}
}

func (s *TTSERecordStore) fillEmbeddingCache(ctx context.Context, texts []string) {
	if !s.HasEmbeddingProvider() {
		return
	}
	if !s.EmbeddingAvailable(ctx) {
		return
	}
	missing := make([]string, 0, len(texts))
	seen := map[string]struct{}{}
	for _, text := range texts {
		key := normText(text)
		if key == "" {
			continue
		}
		s.embeddingMu.Lock()
		_, cached := s.embeddingCache[key]
		s.embeddingMu.Unlock()
		if cached {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		missing = append(missing, text)
	}
	cfg := s.Config()
	if cfg == nil || cfg.Embedding == nil || len(missing) == 0 {
		return
	}
	for i := 0; i < len(missing); i += embeddingDocBatch {
		end := i + embeddingDocBatch
		if end > len(missing) {
			end = len(missing)
		}
		chunk := missing[i:end]
		s.embeddingMu.Lock()
		s.waitEmbeddingSlotLocked()
		s.embeddingMu.Unlock()
		vecs, err := cfg.Embedding.EmbedDocuments(ctx, chunk)
		if err != nil {
			logger.Warn(logComponent).Str("error", err.Error()).Msg("[TTSERail] embedding batch failed, falling back to per-text")
			for _, text := range chunk {
				_, _ = s.embeddingOfInternal(ctx, text)
			}
			continue
		}
		for j, text := range chunk {
			if j < len(vecs) && len(vecs[j]) > 0 {
				s.embeddingMu.Lock()
				s.storeEmbeddingLocked(normText(text), vecs[j])
				s.embeddingMu.Unlock()
			}
		}
	}
}

func (s *TTSERecordStore) embeddingOfInternal(ctx context.Context, text string) ([]float64, error) {
	return s.EmbeddingOf(ctx, text)
}

// dropStaleEmbeddings 丢弃文本已不在活跃库中的缓存向量。
// Python: stores.py:642-648 _drop_stale_embeddings
func (s *TTSERecordStore) dropStaleEmbeddings() {
	live := map[string]struct{}{}
	s.mu.Lock()
	for _, record := range s.facts {
		if key := normText(getString(record, "text")); key != "" {
			live[key] = struct{}{}
		}
	}
	for _, record := range s.tips {
		if key := normText(getString(record, "text")); key != "" {
			live[key] = struct{}{}
		}
	}
	s.mu.Unlock()
	s.embeddingMu.Lock()
	for key := range s.embeddingCache {
		if _, ok := live[key]; !ok {
			delete(s.embeddingCache, key)
			for i, k := range s.embeddingCacheOrder {
				if k == key {
					s.embeddingCacheOrder = append(s.embeddingCacheOrder[:i], s.embeddingCacheOrder[i+1:]...)
					break
				}
			}
		}
	}
	s.embeddingMu.Unlock()
}

// Cosine 计算安全余弦相似度；空/维度不一致返回 0。
// Python: stores.py:59-61 _cosine
func Cosine(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// CosineClusters 按两两余弦 >= softLo 并查集聚类，仅返回大小达 minSize 的簇（按大小降序）。
// Python: stores.py:814-864 soft_cluster
func (s *TTSERecordStore) CosineClusters(ctx context.Context, records []map[string]any, softLo float64, minSize int) [][]map[string]any {
	if !s.HasEmbeddingProvider() || len(records) < minSize {
		return nil
	}
	vectors := make([][]float64, len(records))
	for i, record := range records {
		vectors[i], _ = s.EmbeddingOf(ctx, getString(record, "text"))
	}
	parent := make([]int, len(records))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := range records {
		if len(vectors[i]) == 0 {
			continue
		}
		for j := i + 1; j < len(records); j++ {
			if len(vectors[j]) == 0 {
				continue
			}
			if Cosine(vectors[i], vectors[j]) >= softLo {
				ri, rj := find(i), find(j)
				if ri != rj {
					parent[rj] = ri
				}
			}
		}
	}
	buckets := map[int][]map[string]any{}
	var order []int
	for i, record := range records {
		if len(vectors[i]) == 0 {
			continue
		}
		root := find(i)
		if _, ok := buckets[root]; !ok {
			order = append(order, root)
		}
		buckets[root] = append(buckets[root], record)
	}
	var clusters [][]map[string]any
	for _, root := range order {
		if len(buckets[root]) >= minSize {
			clusters = append(clusters, buckets[root])
		}
	}
	sort.SliceStable(clusters, func(i, j int) bool { return len(clusters[i]) > len(clusters[j]) })
	return clusters
}

// PairwiseSimilarities 返回 (i,j,cosine)，i<j，仅包含可嵌入记录。
// Python: stores.py:866-881 pairwise_sims
func (s *TTSERecordStore) PairwiseSimilarities(ctx context.Context, records []map[string]any) []SimilarityPair {
	vectors := make([][]float64, len(records))
	for i, record := range records {
		vectors[i], _ = s.EmbeddingOf(ctx, getString(record, "text"))
	}
	var out []SimilarityPair
	for i := range records {
		if len(vectors[i]) == 0 {
			continue
		}
		for j := i + 1; j < len(records); j++ {
			if len(vectors[j]) == 0 {
				continue
			}
			out = append(out, SimilarityPair{I: i, J: j, Score: Cosine(vectors[i], vectors[j])})
		}
	}
	return out
}

// attachIndex 绑定索引（由 BindTTSEIndex 调用）。
func (s *TTSERecordStore) attachIndex(index *TTSEIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index = index
}

// indexRef 读取索引引用。
func (s *TTSERecordStore) indexRef() *TTSEIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index
}

// Reload 从当前 store_path 重新加载快照。
// Python: stores.py reload（wrapper 同步 align 索引）
func (s *TTSERecordStore) Reload() {
	s.persistMu.Lock()
	s.loadSyncUnlocked()
	index := s.indexRef()
	if index != nil {
		index.Align(s.facts, s.tips, s.RecordCategory)
	}
	s.persistMu.Unlock()
}

// ReloadIfDiskNewer 当磁盘快照比内存新时重载，并合并未落盘的注入时钟。
// Python: stores.py:390-406 reload_if_disk_newer
func (s *TTSERecordStore) ReloadIfDiskNewer() bool {
	mtime := s.diskMtime()
	if mtime <= 0 || mtime <= s.loadedMtime {
		return false
	}
	cfg := s.configSnapshot()
	logger.Info(logComponent).
		Float64("mtime", mtime).
		Str("path", cfg.StorePath).
		Msg("[TTSERail] reloading bank from disk")
	clocks := s.captureInjectClocks()
	s.persistMu.Lock()
	s.loadSyncUnlocked()
	changed := s.overlayInjectClocks(clocks)
	s.persistMu.Unlock()
	if changed {
		s.mu.Lock()
		s.injectDirty = true
		s.mu.Unlock()
	}
	return true
}

// Save 原子持久化 bank 并同步索引。
// Python: stores.py:422-426 save（wrapper 同步 persist 索引）
func (s *TTSERecordStore) Save() {
	s.persistMu.Lock()
	s.cancelInjectTimer()
	data := s.bankSnapshot()
	s.saveBlocking(data)
	s.persistMu.Unlock()
	if index := s.indexRef(); index != nil {
		index.Persist()
	}
}

// FlushInjectMetadata 落盘未保存的注入时钟（先合并更新磁盘快照）。
// 返回是否实际写盘。
// Python: stores.py:428-453 flush_inject_metadata
func (s *TTSERecordStore) FlushInjectMetadata() bool {
	s.mu.Lock()
	dirty := s.injectDirty
	s.mu.Unlock()
	if !dirty || s.configSnapshot().StorePath == "" {
		return false
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	dirty = s.injectDirty
	s.mu.Unlock()
	if !dirty {
		return false
	}
	s.cancelInjectTimer()
	clocks := s.captureInjectClocks()
	mtime := s.diskMtime()
	if mtime > 0 && mtime > s.loadedMtime {
		s.loadSyncUnlocked()
		s.overlayInjectClocks(clocks)
	}
	data := s.bankSnapshot()
	s.saveBlocking(data)
	return true
}

// CancelInjectPersist 取消待触发的注入时钟防抖定时器。
// Python: stores.py:455-468 cancel_inject_persist
func (s *TTSERecordStore) CancelInjectPersist() {
	s.cancelInjectTimer()
}

// AddFact 新增或合并 FACT；返回值表示是否新增（合并返回 false）。
// Python: stores.py:908-916 add_fact
func (s *TTSERecordStore) AddFact(text string) bool {
	result, record := s.addByTrack("fact", text)
	if result == "" {
		return false
	}
	if result == "added" {
		s.notifyIndexAdded(record, "fact")
		logger.Info(logComponent).Str("text", clipText(text, 80)).Msg("[TTSERail] wrote new fact")
	}
	s.Save()
	return result == "added"
}

// AddTip 新增或合并 TIP；返回值表示是否新增（合并返回 false）。
// Python: stores.py:941-949 add_tip
func (s *TTSERecordStore) AddTip(text string) bool {
	result, record := s.addByTrack("tip", text)
	if result == "" {
		return false
	}
	if result == "added" {
		s.notifyIndexAdded(record, "tip")
		logger.Info(logComponent).Str("text", clipText(text, 80)).Msg("[TTSERail] wrote new tip")
	}
	s.Save()
	return result == "added"
}

// BumpCount 对精确规范化匹配的规则 count+=1（不插入）。返回新 count 或 0。
// Python: stores.py:918-939 bump_count
func (s *TTSERecordStore) BumpCount(rtype, text string) int {
	store := s.recordsByTrack(rtype)
	target := normText(text)
	if target == "" {
		return 0
	}
	newCount := 0
	s.mu.Lock()
	for _, record := range *store {
		if normText(getString(record, "text")) != target {
			continue
		}
		count := getInt(record, "count") + 1
		record["count"] = count
		record["updated_at"] = formatTS(nowEpoch())
		sortRecordsByCount(*store)
		newCount = count
		break
	}
	s.mu.Unlock()
	if newCount > 0 {
		s.Save()
	}
	return newCount
}

// AddRecordDirect 直接插入记录（不走在线去重，Auto-dream MERGE/REWRITE 使用）。
// Python: stores.py:957-976 add_record_direct
func (s *TTSERecordStore) AddRecordDirect(rtype, text string, count int, category *string, save bool) map[string]any {
	if count <= 0 {
		count = 1
	}
	record := newRecord(text, count)
	if category != nil {
		record["category"] = NormalizeCategory(*category)
	}
	track := trackName(rtype)
	store := s.recordsByTrack(track)
	s.mu.Lock()
	*store = append(*store, record)
	sortRecordsByCount(*store)
	s.bankSize.Store(int64(len(s.facts) + len(s.tips)))
	s.mu.Unlock()
	s.notifyIndexAdded(record, track)
	if index := s.indexRef(); index != nil {
		index.Persist()
	}
	if save {
		s.Save()
	}
	return record
}

// MarkInjected 刷新实际进入 prompt 的规则注入时钟（防抖落盘）。
// Python: stores.py:978-998 mark_injected
func (s *TTSERecordStore) MarkInjected(records []map[string]any) int {
	if len(records) == 0 {
		return 0
	}
	ts := formatTS(nowEpoch())
	updated := 0
	s.mu.Lock()
	for _, record := range records {
		if record == nil {
			continue
		}
		if _, ok := record["text"]; !ok {
			continue
		}
		record["last_injected_at"] = ts
		record["inject_hits"] = getInt(record, "inject_hits") + 1
		updated++
	}
	if updated > 0 {
		s.injectDirty = true
		s.injectUnsavedHits += updated
		s.mu.Unlock()
		s.maybeScheduleInjectSave()
		return updated
	}
	s.mu.Unlock()
	return updated
}

// Retire 将规则从活跃库移入 retired（记录原因/任务号）。
// Python: stores.py:1000-1015 retire
func (s *TTSERecordStore) Retire(text, rtype, reason, taskID string, save bool) int {
	store := s.recordsByTrack(rtype)
	target := normText(text)
	victims := s.matchRecords(rtype, target)
	removed := 0
	s.mu.Lock()
	kept := make([]map[string]any, 0, len(*store))
	for _, record := range *store {
		if normText(getString(record, "text")) == target {
			removed++
			continue
		}
		kept = append(kept, record)
	}
	if trackName(rtype) == "fact" {
		s.facts = kept
	} else {
		s.tips = kept
	}
	if removed > 0 {
		s.retired = append(s.retired, map[string]any{
			"text": text, "rtype": rtype, "reason": reason, "retired_at_task": taskID,
		})
	}
	s.bankSize.Store(int64(len(s.facts) + len(s.tips)))
	s.mu.Unlock()
	if removed > 0 {
		s.dropStaleEmbeddings()
	}
	if removed > 0 && save {
		s.Save()
	}
	s.notifyIndexDeleted(victims, rtype)
	if index := s.indexRef(); index != nil {
		index.Persist()
	}
	return removed
}

// DeleteRecord 从活跃库移除规则（不入 retired）。
// Python: stores.py:1017-1037 delete_record
func (s *TTSERecordStore) DeleteRecord(text, rtype string, save bool) int {
	store := s.recordsByTrack(rtype)
	target := normText(text)
	victims := s.matchRecords(rtype, target)
	removed := 0
	s.mu.Lock()
	kept := make([]map[string]any, 0, len(*store))
	for _, record := range *store {
		if normText(getString(record, "text")) == target {
			removed++
			continue
		}
		kept = append(kept, record)
	}
	if trackName(rtype) == "fact" {
		s.facts = kept
	} else {
		s.tips = kept
	}
	s.bankSize.Store(int64(len(s.facts) + len(s.tips)))
	s.mu.Unlock()
	if removed > 0 {
		s.dropStaleEmbeddings()
	}
	if removed > 0 && save {
		s.Save()
	}
	s.notifyIndexDeleted(victims, rtype)
	if index := s.indexRef(); index != nil {
		index.Persist()
	}
	return removed
}

// RemoveRecordsByRef 按记录身份移除选中记录，保留同文本未选中的其他记录。
// Python: dream.py:985 active[:] = [record for record in active if id(record) not in selected_ids]
func (s *TTSERecordStore) RemoveRecordsByRef(records []map[string]any, rtype string) int {
	selected := make(map[uintptr]struct{}, len(records))
	for _, record := range records {
		if record != nil {
			selected[recordIdentity(record)] = struct{}{}
		}
	}
	store := s.recordsByTrack(rtype)
	s.mu.Lock()
	kept := make([]map[string]any, 0, len(*store))
	removed := 0
	for _, record := range *store {
		if _, ok := selected[recordIdentity(record)]; ok {
			removed++
			continue
		}
		kept = append(kept, record)
	}
	if trackName(rtype) == "fact" {
		s.facts = kept
	} else {
		s.tips = kept
	}
	s.bankSize.Store(int64(len(s.facts) + len(s.tips)))
	s.mu.Unlock()
	return removed
}

// FactsRecords 返回按 count 降序的 FACT 记录副本切片（共享记录 map）。
func (s *TTSERecordStore) FactsRecords() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedRecordsLocked(s.facts)
}

// TipsRecords 返回按 count 降序的 TIP 记录副本切片。
func (s *TTSERecordStore) TipsRecords() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedRecordsLocked(s.tips)
}

// FactsTexts 返回按 count 降序的 FACT 文本。
func (s *TTSERecordStore) FactsTexts() []string { return recordTexts(s.FactsRecords()) }

// TipsTexts 返回按 count 降序的 TIP 文本。
func (s *TTSERecordStore) TipsTexts() []string { return recordTexts(s.TipsRecords()) }

// RetiredRecords 返回 retired 规则副本。
// 24.5b: TTSERail.synthesize_resolving 需要读取 retired（Python dict 直读）。
func (s *TTSERecordStore) RetiredRecords() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyRecords(s.retired)
}

// NormalizeRuleText 规则文本归一化（consulted rule 匹配/精确去重比较）。
func NormalizeRuleText(text string) string { return normText(text) }

// SnapshotFlat 返回 facts 后 tips 的编号条目（均为 count 降序）。
// Python: stores.py:1054-1059 snapshot_flat
func (s *TTSERecordStore) SnapshotFlat() []RuleEntry {
	facts := s.FactsRecords()
	tips := s.TipsRecords()
	out := make([]RuleEntry, 0, len(facts)+len(tips))
	for _, record := range facts {
		out = append(out, RuleEntry{Text: getString(record, "text"), RType: "fact"})
	}
	for _, record := range tips {
		out = append(out, RuleEntry{Text: getString(record, "text"), RType: "tip"})
	}
	return out
}

// RecordCategory 返回记录的闭集类目（缺失/非法归 other）。
// Python: stores.py:1061-1063 record_category
func (s *TTSERecordStore) RecordCategory(record map[string]any) string {
	if record == nil {
		return OtherCategory
	}
	return NormalizeCategory(getString(record, "category"))
}

// CatalogCounts 返回按类目统计的 FACT+TIP 条数（含 other）。
// Python: stores.py:1065-1071 catalog_counts
func (s *TTSERecordStore) CatalogCounts() map[string]int {
	counts := map[string]int{}
	s.mu.Lock()
	for _, record := range s.facts {
		cid := s.RecordCategory(record)
		counts[cid]++
	}
	for _, record := range s.tips {
		cid := s.RecordCategory(record)
		counts[cid]++
	}
	s.mu.Unlock()
	return counts
}

// recordsForCategoryLocked 返回类目下 FACT/TIP 记录（count 降序）。
func (s *TTSERecordStore) recordsForCategoryLocked(category string) ([]map[string]any, []map[string]any) {
	cid := NormalizeCategory(category)
	facts := make([]map[string]any, 0)
	for _, record := range s.facts {
		if s.RecordCategory(record) == cid {
			facts = append(facts, record)
		}
	}
	tips := make([]map[string]any, 0)
	for _, record := range s.tips {
		if s.RecordCategory(record) == cid {
			tips = append(tips, record)
		}
	}
	sortRecordsByCount(facts)
	sortRecordsByCount(tips)
	return facts, tips
}

// RecordsForCategory 返回类目匹配的 FACT/TIP 记录（count 降序）。
// Python: stores.py:1073-1078 records_for_category
func (s *TTSERecordStore) RecordsForCategory(category string) ([]map[string]any, []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordsForCategoryLocked(category)
}

// ConsultPool 返回 consult 候选池（category 为空表示全库）。
// Python: stores.py:1080-1088 consult_pool
func (s *TTSERecordStore) ConsultPool(category string) ([]map[string]any, []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(category) != "" {
		facts, tips := s.recordsForCategoryLocked(category)
		return facts, tips
	}
	return s.sortedRecordsLocked(s.facts), s.sortedRecordsLocked(s.tips)
}

// SetCategories 按 (text,rtype,category) 回写类目，返回更新条数。
// Python: stores.py:1090-1107 set_categories
func (s *TTSERecordStore) SetCategories(assignments []CategoryAssignment) int {
	if len(assignments) == 0 {
		return 0
	}
	type pendingMove struct {
		record      map[string]any
		rtype       string
		oldCategory string
	}
	var pending []pendingMove
	s.mu.Lock()
	for _, item := range assignments {
		store := s.facts
		if trackName(item.RType) == "tip" {
			store = s.tips
		}
		target := normText(item.Text)
		for _, record := range store {
			if normText(getString(record, "text")) == target {
				pending = append(pending, pendingMove{record: record, rtype: item.RType, oldCategory: s.RecordCategory(record)})
				break
			}
		}
	}
	updated := 0
	for _, item := range assignments {
		store := s.facts
		if trackName(item.RType) == "tip" {
			store = s.tips
		}
		target := normText(item.Text)
		for _, record := range store {
			if normText(getString(record, "text")) == target {
				record["category"] = NormalizeCategory(item.Category)
				updated++
				break
			}
		}
	}
	s.mu.Unlock()
	if updated > 0 {
		s.Save()
	}
	if index := s.indexRef(); index != nil {
		for _, move := range pending {
			newCategory := s.RecordCategory(move.record)
			if move.oldCategory != newCategory {
				index.Move(move.record, move.rtype, move.oldCategory, newCategory)
			}
		}
		index.Persist()
	}
	return updated
}

// Stats 返回 facts/tips/retired 数量。
// Python: stores.py:1109-1110 stats
func (s *TTSERecordStore) Stats() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]int{"facts": len(s.facts), "tips": len(s.tips), "retired": len(s.retired)}
}

// configSnapshot 返回当前配置副本（原子快照值）。
func (s *TTSERecordStore) configSnapshot() TTSEConfig {
	cfg := s.config.Load()
	if cfg == nil {
		return *NewTTSEConfig()
	}
	return *cfg
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// recordIdentity 返回记录 map 的身份标识（用于按对象身份比较）。
func recordIdentity(record map[string]any) uintptr {
	if record == nil {
		return 0
	}
	return reflect.ValueOf(record).Pointer()
}

// storeKey 归一化共享库缓存键。
// Python: stores.py:194-200 _store_key
func storeKey(storePath string) string {
	path := strings.TrimSpace(storePath)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	} else {
		path = filepath.Clean(path)
	}
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

// bankSnapshot 拷贝 bank 快照（供落盘，避免异步/并发修改）。
// Python: stores.py:408-420 _bank_snapshot
func (s *TTSERecordStore) bankSnapshot() map[string][]map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string][]map[string]any{
		"facts":   copyRecords(s.facts),
		"tips":    copyRecords(s.tips),
		"retired": copyRecords(s.retired),
	}
}

// diskMtime 返回 bank 文件 mtime（秒），不存在/失败返回 0。
func (s *TTSERecordStore) diskMtime() float64 {
	path := s.configSnapshot().StorePath
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return float64(info.ModTime().UnixNano()) / 1e9
}

// loadSync 加载磁盘快照（构造期无锁调用）。
func (s *TTSERecordStore) loadSync() { s.loadSyncUnlocked() }

// loadSyncUnlocked 加载磁盘快照与字段迁移。
// Python: stores.py:367-384 _load_sync
func (s *TTSERecordStore) loadSyncUnlocked() {
	path := s.configSnapshot().StorePath
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	defaultTS := s.diskMtime()
	if defaultTS <= 0 {
		defaultTS = nowEpoch()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank load failed")
		return
	}
	var payload map[string][]map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank load failed")
		return
	}
	facts := make([]map[string]any, 0, len(payload["facts"]))
	for _, record := range payload["facts"] {
		facts = append(facts, migrateRecord(record, defaultTS))
	}
	tips := make([]map[string]any, 0, len(payload["tips"]))
	for _, record := range payload["tips"] {
		tips = append(tips, migrateRecord(record, defaultTS))
	}
	retired := make([]map[string]any, 0, len(payload["retired"]))
	for _, record := range payload["retired"] {
		retired = append(retired, copyRecord(record))
	}
	s.mu.Lock()
	s.facts = facts
	s.tips = tips
	s.retired = retired
	s.mu.Unlock()
	s.loadedMtime = defaultTS
	s.bankSize.Store(int64(len(facts) + len(tips)))
	s.dropStaleEmbeddings()
}

// saveBlocking 原子写 bank.json（tmp + rename），best-effort 不返回错误。
// Python: stores.py:470-495 _save_blocking
func (s *TTSERecordStore) saveBlocking(data map[string][]map[string]any) {
	path := s.configSnapshot().StorePath
	if path == "" {
		return
	}
	if data == nil {
		data = s.bankSnapshot()
	}
	tmp := path + ".tmp"
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank save failed")
			return
		}
	}
	file, err := os.Create(tmp)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank save failed")
		return
	}
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank save failed")
		return
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank save failed")
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		logger.Warn(logComponent).Err(err).Str("path", path).Msg("[TTSERail] bank save failed")
		return
	}
	s.loadedMtime = s.diskMtime()
	s.mu.Lock()
	s.injectDirty = false
	s.injectUnsavedHits = 0
	s.lastPersistMono = time.Now()
	s.mu.Unlock()
}

// captureInjectClocks 捕获 (rtype, normalized text) → (last_injected_at, inject_hits)。
// Python: stores.py:497-509 _capture_inject_clocks
func (s *TTSERecordStore) captureInjectClocks() map[string]injectClock {
	clocks := map[string]injectClock{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pair := range []struct {
		rtype   string
		records []map[string]any
	}{{"fact", s.facts}, {"tip", s.tips}} {
		for _, record := range pair.records {
			text := getString(record, "text")
			if text == "" {
				continue
			}
			clocks[pair.rtype+"\x00"+normText(text)] = injectClock{
				LastInjectedAt: record["last_injected_at"],
				InjectHits:     getInt(record, "inject_hits"),
			}
		}
	}
	return clocks
}

// injectClock 注入时钟快照。
type injectClock struct {
	LastInjectedAt any
	InjectHits     int
}

// overlayInjectClocks 把内存注入时钟合并到重载后的记录列表。
// Python: stores.py:511-532 _overlay_inject_clocks
func (s *TTSERecordStore) overlayInjectClocks(clocks map[string]injectClock) bool {
	if len(clocks) == 0 {
		return false
	}
	changed := false
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pair := range []struct {
		rtype   string
		records []map[string]any
	}{{"fact", s.facts}, {"tip", s.tips}} {
		for _, record := range pair.records {
			prior, ok := clocks[pair.rtype+"\x00"+normText(getString(record, "text"))]
			if !ok {
				continue
			}
			mergedTS := laterTS(record["last_injected_at"], prior.LastInjectedAt)
			mergedHits := getInt(record, "inject_hits")
			if prior.InjectHits > mergedHits {
				mergedHits = prior.InjectHits
			}
			if fmt.Sprint(record["last_injected_at"]) != fmt.Sprint(mergedTS) {
				record["last_injected_at"] = mergedTS
				changed = true
			}
			if getInt(record, "inject_hits") != mergedHits {
				record["inject_hits"] = mergedHits
				changed = true
			}
		}
	}
	return changed
}

// maybeScheduleInjectSave 按阈值/时间防抖调度注入时钟落盘。
// Python: stores.py:582-606 _maybe_schedule_inject_save
func (s *TTSERecordStore) maybeScheduleInjectSave() {
	s.mu.Lock()
	dirty := s.injectDirty
	hits := s.injectUnsavedHits
	last := s.lastPersistMono
	s.mu.Unlock()
	cfg := s.configSnapshot()
	if !dirty || cfg.StorePath == "" {
		return
	}
	if s.shouldFlushInjectNow(hits, last) {
		s.cancelInjectTimer()
		_ = s.FlushInjectMetadata()
		return
	}
	s.timerMu.Lock()
	if s.injectTimer != nil {
		s.timerMu.Unlock()
		return
	}
	delay := time.Duration(cfg.InjectPersistMinSecs*float64(time.Second)) - time.Since(last)
	if delay <= 0 {
		s.timerMu.Unlock()
		_ = s.FlushInjectMetadata()
		return
	}
	s.injectTimer = time.AfterFunc(delay, func() {
		s.timerMu.Lock()
		s.injectTimer = nil
		s.timerMu.Unlock()
		_ = s.FlushInjectMetadata()
	})
	s.timerMu.Unlock()
}

// shouldFlushInjectNow 判断是否应立即触发注入时钟落盘。
func (s *TTSERecordStore) shouldFlushInjectNow(hits int, last time.Time) bool {
	cfg := s.configSnapshot()
	if cfg.InjectPersistMinHits > 0 && hits >= cfg.InjectPersistMinHits {
		return true
	}
	return cfg.InjectPersistMinSecs <= 0 || time.Since(last) >= time.Duration(cfg.InjectPersistMinSecs*float64(time.Second))
}

// cancelInjectTimer 取消防抖定时器。
func (s *TTSERecordStore) cancelInjectTimer() {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	if s.injectTimer != nil {
		s.injectTimer.Stop()
		s.injectTimer = nil
	}
}

// addByTrack 对指定轨执行去重新增/合并，返回结果与新/合并记录。
// Python: stores.py:885-906 _add / _find_duplicate
func (s *TTSERecordStore) addByTrack(track, text string) (string, map[string]any) {
	n := normText(text)
	if n == "" {
		return "", nil
	}
	store := s.recordsByTrack(track)
	s.mu.Lock()
	defer s.mu.Unlock()
	matched := s.findDuplicateLocked(context.Background(), text, *store)
	if matched != nil {
		matched["count"] = getInt(matched, "count") + 1
		matched["updated_at"] = formatTS(nowEpoch())
		sortRecordsByCount(*store)
		return "merged", matched
	}
	record := newRecord(text, 1)
	*store = append(*store, record)
	sortRecordsByCount(*store)
	s.bankSize.Store(int64(len(s.facts) + len(s.tips)))
	return "added", record
}

// findDuplicateLocked 库内去重：精确归一 → 子串包含（无 embedding 路径）。
// Python: stores.py:772-812 _find_duplicate
func (s *TTSERecordStore) findDuplicateLocked(ctx context.Context, text string, store []map[string]any) map[string]any {
	n := normText(text)
	if n == "" {
		return nil
	}
	for _, record := range store {
		if normText(getString(record, "text")) == n {
			return record
		}
	}
	if s.HasEmbeddingProvider() {
		texts := make([]string, 0, len(store)+1)
		texts = append(texts, text)
		for _, record := range store {
			texts = append(texts, getString(record, "text"))
		}
		s.fillEmbeddingCache(ctx, texts)
		s.embeddingMu.Lock()
		vec := append([]float64(nil), s.embeddingCache[n]...)
		s.embeddingMu.Unlock()
		if len(vec) > 0 {
			cfg := s.Config()
			threshold := 0.88
			if cfg != nil {
				threshold = cfg.DedupThreshold
			}
			var best map[string]any
			bestSim := threshold
			for _, record := range store {
				s.embeddingMu.Lock()
				other := append([]float64(nil), s.embeddingCache[normText(getString(record, "text"))]...)
				s.embeddingMu.Unlock()
				if len(other) == 0 {
					continue
				}
				sim := Cosine(vec, other)
				if sim >= bestSim {
					best, bestSim = record, sim
				}
			}
			return best
		}
	}
	for _, record := range store {
		rn := normText(getString(record, "text"))
		if rn != "" && (strings.Contains(n, rn) || strings.Contains(rn, n)) {
			return record
		}
	}
	return nil
}

// matchRecords 返回指定轨中规范化文本匹配的记录副本切片。
func (s *TTSERecordStore) matchRecords(rtype, target string) []map[string]any {
	store := s.recordsByTrack(rtype)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0)
	for _, record := range *store {
		if normText(getString(record, "text")) == target {
			out = append(out, record)
		}
	}
	return out
}

// recordsByTrack 返回对应轨列表指针。
func (s *TTSERecordStore) recordsByTrack(rtype string) *[]map[string]any {
	if trackName(rtype) == "tip" {
		return &s.tips
	}
	return &s.facts
}

// sortedRecordsLocked 无锁版排序副本。
func (s *TTSERecordStore) sortedRecordsLocked(records []map[string]any) []map[string]any {
	out := append([]map[string]any(nil), records...)
	sortRecordsByCount(out)
	return out
}

// notifyIndexAdded 通知索引新增记录。
func (s *TTSERecordStore) notifyIndexAdded(record map[string]any, track string) {
	index := s.indexRef()
	if index == nil || record == nil {
		return
	}
	index.Upsert(record, track, s.RecordCategory(record))
}

// notifyIndexDeleted 通知索引删除记录。
func (s *TTSERecordStore) notifyIndexDeleted(records []map[string]any, rtype string) {
	index := s.indexRef()
	if index == nil {
		return
	}
	for _, record := range records {
		index.DeleteRecord(record, rtype, s.RecordCategory(record))
	}
}

// recordTexts 提取记录文本。
func recordTexts(records []map[string]any) []string {
	out := make([]string, 0, len(records))
	for _, record := range records {
		out = append(out, getString(record, "text"))
	}
	return out
}

// copyRecords 复制记录切片与每条记录 map（浅拷贝）。
func copyRecords(records []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, record := range records {
		out = append(out, copyRecord(record))
	}
	return out
}

// copyRecord 浅拷贝 record map。
func copyRecord(record map[string]any) map[string]any {
	if record == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(record))
	for key, value := range record {
		out[key] = value
	}
	return out
}

// sortRecordsByCount 按 count 降序稳定排序。
func sortRecordsByCount(records []map[string]any) {
	sort.SliceStable(records, func(i, j int) bool {
		return getInt(records[i], "count") > getInt(records[j], "count")
	})
}

// newRecord 构造新记录（默认字段对齐 Python _new_record）。
func newRecord(text string, count int) map[string]any {
	ts := formatTS(nowEpoch())
	return map[string]any{
		"text":             text,
		"count":            count,
		"created_at":       ts,
		"updated_at":       ts,
		"last_injected_at": nil,
		"inject_hits":      0,
		"form_checked":     false,
	}
}

// migrateRecord 补齐 legacy 记录缺失字段并归一化时间戳。
// Python: stores.py:162-192 _migrate_record
func migrateRecord(record map[string]any, defaultTS float64) map[string]any {
	out := copyRecord(record)
	if _, ok := out["count"]; !ok {
		out["count"] = 1
	} else {
		out["count"] = getInt(out, "count")
	}
	defaultDisplay := formatTS(defaultTS)
	if _, ok := out["created_at"]; !ok {
		out["created_at"] = defaultDisplay
	} else {
		defaultEpoch := defaultTS
		out["created_at"] = normalizeTSValue(out["created_at"], &defaultEpoch)
	}
	if _, ok := out["updated_at"]; !ok {
		out["updated_at"] = out["created_at"]
	} else {
		defaultEpoch := defaultTS
		out["updated_at"] = normalizeTSValue(out["updated_at"], &defaultEpoch)
	}
	if _, ok := out["last_injected_at"]; !ok {
		out["last_injected_at"] = out["created_at"]
	} else if out["last_injected_at"] != nil {
		out["last_injected_at"] = normalizeTSValue(out["last_injected_at"], nil)
	}
	if _, ok := out["inject_hits"]; !ok {
		out["inject_hits"] = 0
	} else {
		out["inject_hits"] = getInt(out, "inject_hits")
	}
	if _, ok := out["form_checked"]; !ok {
		out["form_checked"] = false
	} else {
		out["form_checked"] = truthy(out["form_checked"])
	}
	return out
}

// normText 文本规范化：小写 + 空白折叠（Python _norm）。
func normText(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(text)), " ")
}

// trackName 归一轨名（tip/tips→tip，其余 fact）。
func trackName(rtype string) string {
	switch strings.ToLower(strings.TrimSpace(rtype)) {
	case "tip", "tips":
		return "tip"
	default:
		return "fact"
	}
}

// nowEpoch 当前 Unix 秒。
func nowEpoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// formatTS 本机时区格式化为 YYYY-MM-DD HH:MM:SS。
// Python: stores.py:82-84 format_ts
func formatTS(epoch float64) string {
	return time.Unix(int64(epoch), 0).In(time.Local).Format("2006-01-02 15:04:05")
}

// parseTS 解析持久化时间戳（legacy Unix 数或显示字符串）。返回 (epoch, ok)。
// Python: stores.py:87-114 parse_ts
func parseTS(value any) (float64, bool) {
	if value == nil || value == "" {
		return 0, false
	}
	switch v := value.(type) {
	case bool:
		return 0, false
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return 0, false
		}
		if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", text, time.Local); err == nil {
			return float64(parsed.UnixNano()) / 1e9, true
		}
		if f, err := parseFloat(text); err == nil {
			return f, true
		}
		return 0, false
	default:
		return 0, false
	}
}

// normalizeTSValue 归一化时间戳字段为显示字符串或保留原值。
// Python: stores.py:120-130 _normalize_ts_value
func normalizeTSValue(value any, defaultEpoch *float64) any {
	if value == nil {
		if defaultEpoch == nil {
			return nil
		}
		return formatTS(*defaultEpoch)
	}
	if parsed, ok := parseTS(value); ok {
		return formatTS(parsed)
	}
	return value
}

// laterTS 返回两个时间戳中较晚者（None 输给真实值）。
// Python: stores.py:132-145 _later_ts
func laterTS(left, right any) any {
	leftTS, leftOK := parseTS(left)
	rightTS, rightOK := parseTS(right)
	if !leftOK {
		if rightOK {
			return normalizeTSValue(right, nil)
		}
		return left
	}
	if !rightOK {
		return normalizeTSValue(left, nil)
	}
	if leftTS >= rightTS {
		return formatTS(leftTS)
	}
	return formatTS(rightTS)
}

// getString 读取 map 字符串字段（缺失/非串返回空）。
func getString(record map[string]any, key string) string {
	if record == nil {
		return ""
	}
	if text, ok := record[key].(string); ok {
		return text
	}
	return ""
}

// getInt 读取 map 整数字段（兼容 JSON float64/数字类型）。
func getInt(record map[string]any, key string) int {
	if record == nil {
		return 0
	}
	switch v := record[key].(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	case float32:
		return int(v)
	case json.Number:
		i, err := v.Int64()
		if err == nil {
			return int(i)
		}
		f, err := v.Float64()
		if err == nil {
			return int(f)
		}
	}
	return 0
}

// truthy 近似 Python bool(value) 语义（迁移 legacy 字段用）。
func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != ""
	case int:
		return v != 0
	case float64:
		return v != 0
	case nil:
		return false
	default:
		return true
	}
}

// clipText 按字符截断日志预览。
func clipText(text string, limit int) string {
	body := strings.Join(strings.Fields(text), " ")
	if runeLen(body) <= limit {
		return body
	}
	if limit <= 1 {
		return truncateRunes(body, limit)
	}
	return truncateRunes(body, limit-1) + "…"
}

// parseFloat 宽松解析十进制浮点（兼容空格）。
func parseFloat(text string) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(text), 64)
}
