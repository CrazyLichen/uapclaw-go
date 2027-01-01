package ttse

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	recall "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor/forked/compressor/recall"
	storequery "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/query"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	retrievalcommon "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	vectorstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RetrieveRulesResult consult 检索结果（FACT/TIP 两条轨及各自模式）。
// Python: index.py RetrieveRulesResult dataclass
type RetrieveRulesResult struct {
	// Facts 命中的 FACT 记录
	Facts []map[string]any
	// Tips 命中的 TIP 记录
	Tips []map[string]any
	// FactMode FACT 轨最终模式（dump/bm25/embed/hybrid）
	FactMode string
	// TipMode TIP 轨最终模式
	TipMode string
}

// bm25Doc 单文档的 BM25 统计（长度与词频）。
type bm25Doc struct {
	// DL 文档长度（token 数）
	DL int `json:"dl"`
	// TF 词频表
	TF map[string]int `json:"tf"`
}

// bm25Posting 倒排项（文档 id + 词频）。
type bm25Posting struct {
	// ID 文档 id
	ID string
	// Freq 词频
	Freq int
}

// bm25Index 增量 Okapi BM25 索引（持久化原始统计，查询时计算 IDF）。
// Python: index.py _BM25Index
type bm25Index struct {
	docCount  int
	sumDL     float64
	df        map[string]int
	docs      map[string]bm25Doc
	postings  map[string][]bm25Posting
	k1        float64
	b         float64
	tokenizer string
}

// TTSEIndex 经验库检索索引（BM25 sidecar；Chroma 在 24.5c 追加）。
// Python: index.py TTSEIndex
type TTSEIndex struct {
	// rootDir 索引根目录（bank 所在目录）
	rootDir string
	// bm25Dir BM25 sidecar 目录
	bm25Dir string
	// chromaDir Chroma 持久化目录
	chromaDir string
	// chromaStale 是否需要全量重建语义索引
	chromaStale bool
	// chromaMu 保护 Chroma 客户端/指纹/stale 状态
	chromaMu sync.Mutex
	// chroma Chroma 向量存储客户端
	chroma *vectorstore.ChromaVectorStore
	// chromaFailed 构造级永久不可用
	chromaFailed bool
	// chromaRetryAt transient 失败后下次重试时间
	chromaRetryAt time.Time
	// chromaFingerprint 已写入/已加载的 provider 指纹
	chromaFingerprint string
	// store 绑定经验库（语义写入读取 provider）
	store *TTSERecordStore
	// bm25 缓存 key → 索引
	bm25 map[string]*bm25Index
	// dirty 待落盘 key 集合
	dirty map[string]bool
	// mu 保护 bm25/dirty 与 bm25Index 内部 map 的并发访问（读写分离）
	mu sync.RWMutex
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// tokenizerVersion BM25 分词器版本（版本不匹配重建）。
	tokenizerVersion = "ttse-bm25-v1"
	// defaultK1 BM25 默认饱和参数
	defaultK1 = 1.5
	// defaultB BM25 默认长度归一参数
	defaultB = 0.75
	// defaultRRFK RRF 默认常数
	defaultRRFK = 60
	// retrieveModeDump 直接返回候选池
	retrieveModeDump = "dump"
	// retrieveModeBM25 仅 BM25
	retrieveModeBM25 = "bm25"
	// retrieveModeEmbed 仅向量（24.5c）
	retrieveModeEmbed = "embed"
	// retrieveModeHybrid 混合融合（24.5c）
	retrieveModeHybrid = "hybrid"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// safeNameRe 类目 key 文件名非法字符替换正则。
// Python: index.py _SAFE_NAME
var safeNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// modeRank 检索模式强度排序（hybrid > embed > bm25 > dump）。
var modeRank = map[string]int{
	retrieveModeHybrid: 3,
	retrieveModeEmbed:  2,
	retrieveModeBM25:   1,
	retrieveModeDump:   0,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Mode 返回两轨中较强模式（hybrid>embed>bm25>dump）。
func (r RetrieveRulesResult) Mode() string {
	if modeRank[r.FactMode] >= modeRank[r.TipMode] {
		return r.FactMode
	}
	return r.TipMode
}

// MakeID 计算规则稳定 id：sha1(track + "\0" + norm(text))。
// Python: index.py:115-118 make_id
func MakeID(track, text string) string {
	payload := trackName(track) + "\x00" + normText(text)
	sum := sha1.Sum([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// EnsureID 取记录已有 id 或写入新生成的稳定 id。
// Python: index.py:120-126 ensure_id
func EnsureID(record map[string]any, track string) string {
	if record == nil {
		return ""
	}
	if existing, ok := record["id"].(string); ok && strings.TrimSpace(existing) != "" {
		return strings.TrimSpace(existing)
	}
	id := MakeID(track, getString(record, "text"))
	record["id"] = id
	return id
}

// NewBM25Index 构造空 BM25 索引。
// Python: index.py:141-154 _BM25Index.__init__
func NewBM25Index() *bm25Index {
	return &bm25Index{
		df:        map[string]int{},
		docs:      map[string]bm25Doc{},
		postings:  map[string][]bm25Posting{},
		k1:        defaultK1,
		b:         defaultB,
		tokenizer: tokenizerVersion,
	}
}

// AddDocument 新增/替换文档并更新倒排统计。
// Python: index.py:156-169 _BM25Index.add_document
func (idx *bm25Index) AddDocument(docID, text string) {
	if _, exists := idx.docs[docID]; exists {
		idx.RemoveDocument(docID)
	}
	tokens := recall.Tokenize(text)
	tf := map[string]int{}
	for _, token := range tokens {
		tf[token]++
	}
	dl := len(tokens)
	idx.docs[docID] = bm25Doc{DL: dl, TF: tf}
	idx.docCount++
	idx.sumDL += float64(dl)
	for term, freq := range tf {
		idx.df[term]++
		idx.postings[term] = append(idx.postings[term], bm25Posting{ID: docID, Freq: freq})
	}
}

// RemoveDocument 删除文档并回收倒排统计。
// Python: index.py:171-189 _BM25Index.remove_document
func (idx *bm25Index) RemoveDocument(docID string) bool {
	doc, ok := idx.docs[docID]
	if !ok {
		return false
	}
	delete(idx.docs, docID)
	idx.docCount--
	if idx.docCount < 0 {
		idx.docCount = 0
	}
	idx.sumDL -= float64(doc.DL)
	if idx.sumDL < 0 {
		idx.sumDL = 0
	}
	for term := range doc.TF {
		remaining := idx.df[term] - 1
		if remaining <= 0 {
			delete(idx.df, term)
		} else {
			idx.df[term] = remaining
		}
		pairs := idx.postings[term]
		kept := make([]bm25Posting, 0, len(pairs))
		for _, pair := range pairs {
			if pair.ID != docID {
				kept = append(kept, pair)
			}
		}
		if len(kept) > 0 {
			idx.postings[term] = kept
		} else {
			delete(idx.postings, term)
		}
	}
	return true
}

// Score 对查询打分，返回 doc_id → 分数（仅 >0）。
// Python: index.py:191-220 _BM25Index.score
func (idx *bm25Index) Score(query string) map[string]float64 {
	scores := map[string]float64{}
	if idx.docCount <= 0 || idx.sumDL <= 0 {
		return scores
	}
	queryTokens := recall.Tokenize(query)
	if len(queryTokens) == 0 {
		return scores
	}
	avgDL := idx.sumDL / float64(idx.docCount)
	if avgDL <= 0 {
		return scores
	}
	seen := map[string]bool{}
	for _, token := range queryTokens {
		if seen[token] {
			continue
		}
		seen[token] = true
		docFreq := idx.df[token]
		if docFreq <= 0 {
			continue
		}
		numerator := float64(idx.docCount-docFreq) + 0.5
		idf := math.Log(1.0 + numerator/(float64(docFreq)+0.5))
		for _, pair := range idx.postings[token] {
			if pair.Freq <= 0 {
				continue
			}
			doc, exists := idx.docs[pair.ID]
			if !exists {
				continue
			}
			frequency := float64(pair.Freq)
			docLength := float64(doc.DL)
			denominator := frequency + idx.k1*(1.0-idx.b+idx.b*docLength/avgDL)
			if denominator <= 0 {
				continue
			}
			scores[pair.ID] += idf * frequency * (idx.k1 + 1.0) / denominator
		}
	}
	for id, score := range scores {
		if score <= 0 {
			delete(scores, id)
		}
	}
	return scores
}

// ToJSON 序列化 BM25 索引为 Python 兼容 JSON 形状。
// Python: index.py:222-236 _BM25Index.to_dict
func (idx *bm25Index) ToJSON() map[string]any {
	docs := make(map[string]any, len(idx.docs))
	for key, value := range idx.docs {
		tf := make(map[string]int, len(value.TF))
		for term, freq := range value.TF {
			tf[term] = freq
		}
		docs[key] = map[string]any{"dl": value.DL, "tf": tf}
	}
	postings := make(map[string]any, len(idx.postings))
	for term, pairs := range idx.postings {
		rows := make([][]any, 0, len(pairs))
		for _, pair := range pairs {
			rows = append(rows, []any{pair.ID, pair.Freq})
		}
		postings[term] = rows
	}
	return map[string]any{
		"N":         idx.docCount,
		"sum_dl":    idx.sumDL,
		"df":        idx.df,
		"docs":      docs,
		"postings":  postings,
		"k1":        idx.k1,
		"b":         idx.b,
		"tokenizer": idx.tokenizer,
	}
}

// BM25IndexFromJSON 从持久化 JSON 恢复 BM25 索引（版本不匹配返回空索引）。
// Python: index.py:238-262 _BM25Index.from_dict
func BM25IndexFromJSON(payload map[string]any) *bm25Index {
	if payload == nil {
		return NewBM25Index()
	}
	idx := NewBM25Index()
	if k1, ok := toFloat64(payload["k1"]); ok && k1 != 0 {
		idx.k1 = k1
	}
	if b, ok := toFloat64(payload["b"]); ok && b != 0 {
		idx.b = b
	}
	if n := getInt(payload, "N"); n == 0 {
		n = getInt(payload, "doc_count")
		idx.docCount = n
	} else {
		idx.docCount = n
	}
	if sumDL, ok := toFloat64(payload["sum_dl"]); ok {
		idx.sumDL = sumDL
	}
	if dfMap, ok := payload["df"].(map[string]any); ok {
		for term, raw := range dfMap {
			if n, ok := toFloat64(raw); ok {
				idx.df[term] = int(n)
			}
		}
	}
	if docsMap, ok := payload["docs"].(map[string]any); ok {
		for docID, raw := range docsMap {
			body, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			doc := bm25Doc{DL: getInt(body, "dl"), TF: map[string]int{}}
			if tfMap, ok := body["tf"].(map[string]any); ok {
				for term, freq := range tfMap {
					if n, ok := toFloat64(freq); ok {
						doc.TF[term] = int(n)
					}
				}
			}
			idx.docs[docID] = doc
		}
	}
	if postingsMap, ok := payload["postings"].(map[string]any); ok {
		for term, raw := range postingsMap {
			rows, ok := raw.([]any)
			if !ok {
				continue
			}
			pairs := make([]bm25Posting, 0, len(rows))
			for _, rawPair := range rows {
				row, ok := rawPair.([]any)
				if !ok || len(row) < 2 {
					continue
				}
				id := fmt.Sprint(row[0])
				freq := 0
				if n, ok := toFloat64(row[1]); ok {
					freq = int(n)
				}
				pairs = append(pairs, bm25Posting{ID: id, Freq: freq})
			}
			idx.postings[term] = pairs
		}
	}
	if stored, ok := payload["tokenizer"]; ok && stored != nil && fmt.Sprint(stored) != tokenizerVersion {
		return NewBM25Index()
	}
	idx.tokenizer = tokenizerVersion
	return idx
}

// BindTTSEIndex 为 store 构造并绑定检索索引（对齐构造尾自动 bind）。
// Python: index.py:272-291 TTSEIndex.bind
func BindTTSEIndex(store *TTSERecordStore) *TTSEIndex {
	path := ""
	if store != nil && store.Config() != nil {
		path = store.Config().StorePath
	}
	root := rootDirOf(path)
	index := NewTTSEIndex(root)
	if store != nil {
		index.store = store
		store.attachIndex(index)
		index.Align(store.facts, store.tips, store.RecordCategory)
	}
	loggerInfo("index bound", root, fmt.Sprintf("bm25_keys=%d", len(index.bm25)))
	return index
}

// NewTTSEIndex 构造指定根目录的索引（BM25 目录 `<root>/bm25`）。
// Python: index.py:266-278 TTSEIndex.__init__
func NewTTSEIndex(rootDir string) *TTSEIndex {
	if rootDir == "" {
		rootDir = ".ttse"
	}
	return &TTSEIndex{
		rootDir:   rootDir,
		bm25Dir:   filepath.Join(rootDir, "bm25"),
		chromaDir: filepath.Join(rootDir, "chroma"),
		bm25:      map[string]*bm25Index{},
		dirty:     map[string]bool{},
	}
}

const (
	// ttseChromaCollection 语义索引 collection 名
	ttseChromaCollection = "ttse_rules"
	// ttseChromaFingerprintFile 语义索引指纹文件
	ttseChromaFingerprintFile = "fingerprint.json"
	// ttseChromaRetrySecs transient 失败重试间隔（秒）
	ttseChromaRetrySecs = 30.0
)

// embeddingFingerprint 计算 provider 指纹（对齐 Python _fingerprint 回退）。
func embeddingFingerprint(provider EmbeddingProvider) string {
	if provider == nil {
		return ""
	}
	model := provider.Model()
	if model == "" {
		model = provider.ID()
	}
	return fmt.Sprintf("%s:%s", provider.ID(), model)
}

func (idx *TTSEIndex) readChromaFingerprint() string {
	raw, err := os.ReadFile(filepath.Join(idx.chromaDir, ttseChromaFingerprintFile))
	if err != nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	value, _ := payload["fingerprint"].(string)
	return value
}

func (idx *TTSEIndex) writeChromaFingerprint(fp string) {
	if err := os.MkdirAll(idx.chromaDir, 0o755); err != nil {
		loggerWarn("chroma fingerprint save failed", err, idx.chromaDir)
		return
	}
	payload, _ := json.Marshal(map[string]string{"fingerprint": fp})
	if err := writeJSONAtomic(filepath.Join(idx.chromaDir, ttseChromaFingerprintFile), map[string]string{"fingerprint": fp}); err != nil {
		_ = payload
		loggerWarn("chroma fingerprint save failed", err, idx.chromaDir)
		return
	}
	idx.chromaFingerprint = fp
}

// NoteEmbedding 通知索引 provider 指纹变化；不同则标记待重建。
// Python: index.py:580-589 note_embedding
func (idx *TTSEIndex) NoteEmbedding(provider EmbeddingProvider) {
	expected := embeddingFingerprint(provider)
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	if expected != "" && expected != idx.chromaFingerprint {
		loggerInfo("chroma marked stale", idx.chromaDir, expected)
		idx.chromaStale = true
	}
}

// getChromaStoreLocked 获取或懒创建本地 Chroma；失败按 Python 记 unavailable/transient。
// Python: index.py:729-762 _chroma_store
func (idx *TTSEIndex) getChromaStoreLocked() *vectorstore.ChromaVectorStore {
	if idx.chromaFailed {
		return nil
	}
	if !idx.chromaRetryAt.IsZero() && time.Now().Before(idx.chromaRetryAt) {
		return nil
	}
	if idx.chroma != nil {
		return idx.chroma
	}
	if err := os.MkdirAll(idx.chromaDir, 0o755); err != nil {
		loggerWarn("chroma open failed", err, idx.chromaDir)
		idx.chromaRetryAt = time.Now().Add(ttseChromaRetrySecs * time.Second)
		return nil
	}
	store, err := vectorstore.NewChromaVectorStore(
		retrievalcommon.VectorStoreConfig{
			StoreProvider:  retrievalcommon.StoreTypeChroma,
			CollectionName: ttseChromaCollection,
			DistanceMetric: retrievalcommon.DistanceMetricCosine,
		},
		idx.chromaDir,
		"content",
		vector_fields.NewChromaVectorFieldFromName("embedding"),
		"sparse_vector",
		"metadata",
		"document_id",
	)
	if err != nil {
		loggerWarn("chroma open failed", err, idx.chromaDir)
		idx.chromaRetryAt = time.Now().Add(ttseChromaRetrySecs * time.Second)
		return nil
	}
	idx.chroma = store
	return store
}

func (idx *TTSEIndex) markChromaTransientLocked(err error) {
	idx.chroma = nil
	idx.chromaRetryAt = time.Now().Add(ttseChromaRetrySecs * time.Second)
	loggerWarn("chroma transient failure", err, idx.chromaDir)
}

// EnsureChroma 在 provider 到达或指纹变化时重建语义索引。
// Python: index.py:603-619 ensure_chroma
func (idx *TTSEIndex) EnsureChroma(ctx context.Context, store *TTSERecordStore) error {
	if store == nil || store.Config() == nil {
		return nil
	}
	provider := store.Config().Embedding
	if provider == nil {
		return nil
	}
	if !store.EmbeddingAvailable(ctx) {
		return nil
	}
	expected := embeddingFingerprint(provider)
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	if !idx.chromaStale && expected == idx.chromaFingerprint {
		return nil
	}
	provider = store.Config().Embedding
	expected = embeddingFingerprint(provider)
	if expected == "" {
		return nil
	}
	if !store.EmbeddingAvailable(ctx) {
		return nil
	}
	if !idx.chromaStale && expected == idx.chromaFingerprint {
		return nil
	}
	return idx.rebuildChromaLocked(ctx, store, expected)
}

// RebuildChroma 清空 collection 并批量重建当前 bank。
// Python: index.py:620-714 rebuild_chroma
func (idx *TTSEIndex) RebuildChroma(ctx context.Context, store *TTSERecordStore) error {
	expected := ""
	if store != nil && store.Config() != nil && store.Config().Embedding != nil {
		expected = embeddingFingerprint(store.Config().Embedding)
	}
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	return idx.rebuildChromaLocked(ctx, store, expected)
}

func (idx *TTSEIndex) rebuildChromaLocked(ctx context.Context, store *TTSERecordStore, expected string) error {
	if store == nil || store.Config() == nil || store.Config().Embedding == nil {
		idx.chromaStale = false
		return nil
	}
	if expected == "" {
		expected = embeddingFingerprint(store.Config().Embedding)
	}
	if !store.EmbeddingAvailable(ctx) {
		return nil
	}
	chroma := idx.getChromaStoreLocked()
	if chroma == nil {
		return nil
	}
	if err := chroma.DeleteTable(ctx, ttseChromaCollection); err != nil {
		loggerWarn("chroma delete table failed", err, ttseChromaCollection)
	}
	if idx.chroma != nil {
		_ = idx.chroma.Close()
	}
	idx.chroma = nil
	chroma = idx.getChromaStoreLocked()
	if chroma == nil {
		return nil
	}
	type bankItem struct {
		record   map[string]any
		track    string
		category string
	}
	var items []bankItem
	for _, rec := range store.FactsRecords() {
		items = append(items, bankItem{record: rec, track: "fact", category: store.RecordCategory(rec)})
	}
	for _, rec := range store.TipsRecords() {
		items = append(items, bankItem{record: rec, track: "tip", category: store.RecordCategory(rec)})
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		texts = append(texts, getString(item.record, "text"))
	}
	store.fillEmbeddingCache(ctx, texts)
	var payload []map[string]any
	for _, item := range items {
		vec, err := store.EmbeddingOf(ctx, getString(item.record, "text"))
		if err != nil || len(vec) == 0 {
			logger.Warn(logComponent).Err(err).Str("text", getString(item.record, "text")).Msg("[TTSERail] chroma rebuild embed failed")
			continue
		}
		id := EnsureID(item.record, item.track)
		payload = append(payload, map[string]any{
			"id": id, "document_id": id, "content": getString(item.record, "text"), "embedding": vec,
			"metadata": map[string]any{"track": item.track, "category": item.category},
		})
	}
	complete := len(payload) == len(items)
	if len(payload) > 0 {
		if err := chroma.Add(ctx, payload); err != nil {
			idx.chromaStale = true
			idx.markChromaTransientLocked(err)
			logger.Warn(logComponent).Err(err).Msg("[TTSERail] chroma rebuild add failed")
			if err == nil {
				return nil
			}
			return err
		}
	}
	if complete {
		idx.writeChromaFingerprint(expected)
		idx.chromaStale = false
	} else {
		idx.chromaStale = true
		logger.Warn(logComponent).Int("records", len(payload)).Int("total", len(items)).Msg("[TTSERail] chroma rebuilt incomplete; fingerprint not written")
	}
	fpLog := expected
	if !complete {
		fpLog = "(skipped)"
	}
	logger.Info(logComponent).Str("fingerprint", fpLog).Int("records", len(payload)).Int("total", len(items)).Bool("complete", complete).Msg("[TTSERail] chroma rebuilt")
	return nil
}

// Upsert 记录写入索引（24.5a：仅 BM25；24.5c 追加向量）。
// Python: index.py:893-897 TTSEIndex.upsert
func (idx *TTSEIndex) Upsert(record map[string]any, track, category string) {
	idx.UpsertBM25(record, track, category)
	if idx.store != nil {
		_ = idx.UpsertVector(context.Background(), idx.store, record, track, category)
	}
}

// DeleteRecord 记录从索引移除（24.5a：仅 BM25；24.5c 追加向量）。
// Python: index.py:899-902 TTSEIndex.delete
func (idx *TTSEIndex) DeleteRecord(record map[string]any, track, category string) {
	idx.DeleteBM25(record, track, category)
	idx.DeleteVector(context.Background(), record, track)
}

// UpsertBM25 将记录写入 category/track 与 all/track 两个 BM25 sidecar 并落盘。
// Python: index.py:474-481 upsert_bm25
func (idx *TTSEIndex) UpsertBM25(record map[string]any, track, category string) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	recordID := EnsureID(record, track)
	text := getString(record, "text")
	idx.loadBM25KeyLocked(idx.key(category, track)).AddDocument(recordID, text)
	idx.loadBM25KeyLocked(idx.key("", track)).AddDocument(recordID, text)
	idx.dirty[idx.key(category, track)] = true
	idx.dirty[idx.key("", track)] = true
	idx.persistLocked()
}

// DeleteBM25 从 category/track 与 all/track 两个 BM25 sidecar 删除记录并落盘。
// Python: index.py:483-491 delete_bm25
func (idx *TTSEIndex) DeleteBM25(record map[string]any, track, category string) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	recordID := EnsureID(record, track)
	if idx.loadBM25KeyLocked(idx.key(category, track)).RemoveDocument(recordID) {
		idx.dirty[idx.key(category, track)] = true
	}
	if idx.loadBM25KeyLocked(idx.key("", track)).RemoveDocument(recordID) {
		idx.dirty[idx.key("", track)] = true
	}
	idx.persistLocked()
}

// Move 规则类目迁移：旧类目键删文档、新类目键加文档（all 键不变）。
// Python: index.py:904-925 TTSEIndex.move
func (idx *TTSEIndex) Move(record map[string]any, track, oldCategory, newCategory string) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	recordID := EnsureID(record, track)
	text := getString(record, "text")
	if idx.loadBM25KeyLocked(idx.key(oldCategory, track)).RemoveDocument(recordID) {
		idx.dirty[idx.key(oldCategory, track)] = true
	}
	idx.loadBM25KeyLocked(idx.key(newCategory, track)).AddDocument(recordID, text)
	idx.dirty[idx.key(newCategory, track)] = true
	idx.persistLocked()
	// move 后刷新向量元数据（对齐 Python move 末尾 upsert_vector）
	if idx.store != nil {
		_ = idx.MoveVector(context.Background(), idx.store, record, track, newCategory)
	}
}

// ScoreBM25 返回指定 scope 下 BM25 分数表。
// Python: index.py:927-928 score_bm25
func (idx *TTSEIndex) ScoreBM25(query, track, category string) map[string]float64 {
	key := idx.key(category, track)
	for {
		idx.mu.RLock()
		if cached := idx.bm25[key]; cached != nil {
			scores := cached.Score(query)
			idx.mu.RUnlock()
			return scores
		}
		idx.mu.RUnlock()
		// 缓存未命中需要写缓存，升级为写锁加载后重新读取。
		idx.mu.Lock()
		idx.loadBM25KeyLocked(key)
		idx.mu.Unlock()
	}
}

// Persist 把 dirty BM25 sidecar 原子写入磁盘。
// Python: index.py:493-511 persist
func (idx *TTSEIndex) Persist() {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.persistLocked()
}

// persistLocked 在已持有 idx.mu 写锁时落盘 dirty sidecar。
func (idx *TTSEIndex) persistLocked() {
	if len(idx.dirty) == 0 {
		return
	}
	if err := os.MkdirAll(idx.bm25Dir, 0o755); err != nil {
		loggerWarn("bm25 mkdir failed", err, idx.bm25Dir)
		return
	}
	keys := make([]string, 0, len(idx.dirty))
	for key := range idx.dirty {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var saved []string
	for _, key := range keys {
		index := idx.bm25[key]
		if index == nil {
			continue
		}
		path := filepath.Join(idx.bm25Dir, key+".json")
		if err := writeJSONAtomic(path, index.ToJSON()); err != nil {
			loggerWarn("bm25 save failed", err, path)
			continue
		}
		delete(idx.dirty, key)
		saved = append(saved, fmt.Sprintf("%s:%d", key, index.docCount))
	}
	if len(saved) > 0 {
		loggerInfo("bm25 persisted", idx.bm25Dir, strings.Join(saved, ","))
	}
}

// Align 使磁盘 BM25 sidecar 与当前 bank 对齐（不一致则重建并清理 stale）。
// Python: index.py:513-558 align
func (idx *TTSEIndex) Align(facts, tips []map[string]any, categoryOf func(map[string]any) string) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	expected := idx.expectedBM25Docs(facts, tips, categoryOf)
	if idx.bm25MatchesBank(expected) {
		return
	}
	type docItem struct {
		id   string
		text string
	}
	grouped := map[string][]docItem{}
	var allFacts, allTips []docItem
	for _, record := range facts {
		item := docItem{id: EnsureID(record, "fact"), text: getString(record, "text")}
		grouped[idx.key(categoryOf(record), "fact")] = append(grouped[idx.key(categoryOf(record), "fact")], item)
		allFacts = append(allFacts, item)
	}
	for _, record := range tips {
		item := docItem{id: EnsureID(record, "tip"), text: getString(record, "text")}
		grouped[idx.key(categoryOf(record), "tip")] = append(grouped[idx.key(categoryOf(record), "tip")], item)
		allTips = append(allTips, item)
	}
	idx.bm25 = map[string]*bm25Index{}
	idx.dirty = map[string]bool{}
	for key, items := range grouped {
		index := NewBM25Index()
		for _, item := range items {
			index.AddDocument(item.id, item.text)
		}
		idx.bm25[key] = index
		idx.dirty[key] = true
	}
	for _, pair := range []struct {
		track string
		items []docItem
	}{{"fact", allFacts}, {"tip", allTips}} {
		index := NewBM25Index()
		for _, item := range pair.items {
			index.AddDocument(item.id, item.text)
		}
		key := idx.key("", pair.track)
		idx.bm25[key] = index
		idx.dirty[key] = true
	}
	idx.persistLocked()
	idx.purgeStaleSidecars()
}

type chromaHit struct {
	ID    string
	Score float64
}

// UpsertVector 写入单条语义向量（必要时先重建）。
// Python: index.py:872-876 upsert（向量半区）
func (idx *TTSEIndex) UpsertVector(ctx context.Context, store *TTSERecordStore, record map[string]any, track, category string) error {
	if store == nil || store.Config() == nil || store.Config().Embedding == nil {
		return nil
	}
	if err := idx.EnsureChroma(ctx, store); err != nil {
		return err
	}
	vec, err := store.EmbeddingOf(ctx, getString(record, "text"))
	if err != nil || len(vec) == 0 {
		return nil
	}
	idx.upsertVectorWithVec(ctx, store, record, track, category, vec)
	return nil
}

// upsertVectorWithVec 以已算好的向量写入语义索引（对齐 Python _upsert_vector）。
// Python: index.py:765-810 _upsert_vector
func (idx *TTSEIndex) upsertVectorWithVec(ctx context.Context, store *TTSERecordStore, record map[string]any, track, category string, vec []float64) {
	if store == nil || len(vec) == 0 {
		return
	}
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	chroma := idx.getChromaStoreLocked()
	if chroma == nil {
		return
	}
	expected := embeddingFingerprint(store.Config().Embedding)
	fingerprintChanged := expected != "" && idx.chromaFingerprint != "" && idx.chromaFingerprint != expected
	if idx.chromaStale || fingerprintChanged {
		idx.chromaStale = true
		return
	}
	id := EnsureID(record, track)
	if _, err := chroma.Delete(ctx, []string{id}, nil); err != nil {
		// 删除旧向量失败不阻断后续写入（Python 同样忽略）。
	}
	payload := []map[string]any{{
		"id": id, "document_id": id, "content": getString(record, "text"), "embedding": vec,
		"metadata": map[string]any{"track": trackName(track), "category": category},
	}}
	if err := chroma.Add(ctx, payload); err != nil {
		idx.markChromaTransientLocked(err)
		loggerWarn("chroma upsert failed", err, id)
		return
	}
	if expected != "" && idx.chromaFingerprint == "" {
		idx.writeChromaFingerprint(expected)
	}
	logger.Info(logComponent).Str("track", trackName(track)).Str("category", category).Str("id", clipText(id, 12)).Msg("[TTSERail] chroma upsert")
}

// MoveVector 类目迁移后更新语义元数据。
// Python: index.py:882-901 move 的向量半区
func (idx *TTSEIndex) MoveVector(ctx context.Context, store *TTSERecordStore, record map[string]any, track, category string) error {
	if store == nil || store.Config() == nil || store.Config().Embedding == nil {
		return nil
	}
	if err := idx.EnsureChroma(ctx, store); err != nil {
		return err
	}
	vec, err := store.EmbeddingOf(ctx, getString(record, "text"))
	if err != nil || len(vec) == 0 {
		idx.chromaMu.Lock()
		idx.chromaStale = true
		idx.chromaMu.Unlock()
		return nil
	}
	idx.upsertVectorWithVec(ctx, store, record, track, category, vec)
	return nil
}

// DeleteVector 从语义索引删除记录；失败只告警不回写 stale（对齐 Python）。
// Python: index.py:812-825 _delete_vector
func (idx *TTSEIndex) DeleteVector(ctx context.Context, record map[string]any, track string) {
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	chroma := idx.getChromaStoreLocked()
	if chroma == nil {
		return
	}
	id := EnsureID(record, track)
	if _, err := chroma.Delete(ctx, []string{id}, nil); err != nil {
		loggerWarn("chroma delete failed", err, id)
		return
	}
	logger.Info(logComponent).Str("track", trackName(track)).Str("id", clipText(id, 12)).Msg("[TTSERail] chroma deleted")
}

// SearchChroma 查询向量并返回按分数降序的 id/score。
// Python: index.py:827-857 _search_ann
func (idx *TTSEIndex) SearchChroma(ctx context.Context, store *TTSERecordStore, query, track, category string, topK int) ([]chromaHit, error) {
	if store == nil || store.Config() == nil || store.Config().Embedding == nil {
		return nil, nil
	}
	if err := idx.EnsureChroma(ctx, store); err != nil {
		return nil, err
	}
	queryVec, err := store.EmbeddingOf(ctx, query)
	if err != nil || len(queryVec) == 0 {
		return nil, err
	}
	return idx.searchANN(ctx, store, queryVec, track, category, topK), nil
}

// searchANN 以查询向量执行 ANN 检索并返回 hits（失败返回空，标记 transient）。
// Python: index.py:827-857 _search_ann
func (idx *TTSEIndex) searchANN(ctx context.Context, store *TTSERecordStore, queryVec []float64, track, category string, topK int) []chromaHit {
	idx.chromaMu.Lock()
	defer idx.chromaMu.Unlock()
	chroma := idx.getChromaStoreLocked()
	if chroma == nil {
		return nil
	}
	expected := ""
	if store != nil && store.Config() != nil && store.Config().Embedding != nil {
		expected = embeddingFingerprint(store.Config().Embedding)
	}
	if expected != "" && idx.chromaFingerprint != "" && idx.chromaFingerprint != expected {
		return nil
	}
	filters := map[string]any{"track": trackName(track)}
	if category != "" {
		filters["category"] = category
	}
	if topK < 1 {
		topK = 1
	}
	results, err := chroma.Search(ctx, queryVec, topK, storequery.EqMap(filters))
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] chroma search failed")
		idx.markChromaTransientLocked(err)
		return nil
	}
	out := make([]chromaHit, 0, len(results))
	for _, result := range results {
		if result.ID == "" {
			continue
		}
		out = append(out, chromaHit{ID: result.ID, Score: result.Score})
	}
	return out
}

// RankTrack 对单条轨的候选池打分/裁剪（hybrid RRF / embed / bm25 / dump）。
// Python: index.py:906-1087 rank_track
func (idx *TTSEIndex) RankTrack(
	records []map[string]any,
	query string,
	topK int,
	rrfK int,
	category string,
	track string,
	retrieveMode string,
) ([]map[string]any, string) {
	pool := append([]map[string]any(nil), records...)
	scope := category
	if scope == "" {
		scope = "all"
	}
	trackStr := trackName(track)
	prefer := string(NormalizeConsultRetrieveMode(retrieveMode))
	rankLog := func(mode, reason string, hits []map[string]any, bm25N, embedN int, bm25Top, embedTop, rrfTop string) {
		logger.Info(logComponent).
			Str("category", scope).Str("track", trackStr).Str("want", prefer).
			Str("mode", mode).Str("reason", reason).Int("pool", len(pool)).Int("hits", len(hits)).
			Int("bm25", bm25N).Int("embed", embedN).Str("query", clipText(query, 80)).
			Msg(fmt.Sprintf("[TTSERail] consult rank category=%s track=%s want=%s mode=%s reason=%s pool=%d hits=%d bm25=%d embed=%d query=%s",
				scope, trackStr, prefer, mode, reason, len(pool), len(hits), bm25N, embedN, clipText(query, 80)))
		if reason == "empty_pool" || reason == "pool_le_topk" {
			return
		}
		logger.Info(logComponent).
			Str("category", scope).Str("track", trackStr).Str("mode", mode).
			Str("bm25", bm25Top).Str("embed", embedTop).Str("rrf", rrfTop).
			Msg(fmt.Sprintf("[TTSERail] consult scores category=%s track=%s mode=%s bm25=[%s] embed=[%s] rrf=[%s]",
				scope, trackStr, mode, bm25Top, embedTop, rrfTop))
	}
	if len(pool) == 0 {
		rankLog(retrieveModeDump, "empty_pool", nil, 0, 0, "-", "-", "-")
		return []map[string]any{}, retrieveModeDump
	}
	if len(pool) <= topK {
		rankLog(retrieveModeDump, "pool_le_topk", pool, 0, 0, "-", "-", "-")
		return pool, retrieveModeDump
	}
	byID := make(map[string]map[string]any, len(pool))
	for _, record := range pool {
		byID[EnsureID(record, track)] = record
	}
	wantEmbed := prefer == string(ConsultRetrieveHybrid) || prefer == string(ConsultRetrieveEmbed)
	bm25Scores := map[string]float64{}
	rawBM25 := idx.ScoreBM25(query, track, category)
	for _, id := range sortedIDsDesc(rawBM25) {
		score := rawBM25[id]
		if score > 0 {
			if _, ok := byID[id]; ok {
				bm25Scores[id] = score
			}
		}
	}
	bm25Rank := sortedIDsDesc(bm25Scores)
	var queryVec []float64
	if wantEmbed && idx.store != nil && idx.store.HasEmbeddingProvider() {
		ctx := context.Background()
		_ = idx.EnsureChroma(ctx, idx.store)
		if idx.store.EmbeddingAvailable(ctx) {
			vec, err := idx.store.EmbeddingOf(ctx, query)
			if err != nil {
				logger.Warn(logComponent).Err(err).Msg("[TTSERail] consult query embedding failed")
			} else if len(vec) > 0 {
				queryVec = vec
			}
		}
	}
	var embedRank []string
	embedScores := map[string]float64{}
	if len(queryVec) > 0 {
		annTopK := topK * 4
		if annTopK < 16 {
			annTopK = 16
		}
		rawANN := idx.searchANN(context.Background(), idx.store, queryVec, track, category, annTopK)
		for _, hit := range rawANN {
			if hit.ID == "" {
				continue
			}
			embedRank = append(embedRank, hit.ID)
			embedScores[hit.ID] = hit.Score
		}
		filteredRank := make([]string, 0, len(embedRank))
		filteredScores := map[string]float64{}
		for _, id := range embedRank {
			if _, ok := byID[id]; !ok {
				continue
			}
			filteredRank = append(filteredRank, id)
			filteredScores[id] = embedScores[id]
		}
		embedRank = filteredRank
		embedScores = filteredScores
	}
	previewLimit := topK
	if previewLimit < 8 {
		previewLimit = 8
	}
	bm25Top := rankedPreview(bm25Rank, bm25Scores, byID, previewLimit)
	embedTop := rankedPreview(embedRank, embedScores, byID, previewLimit)
	if prefer == string(ConsultRetrieveEmbed) {
		if len(embedRank) > 0 {
			hits := pickRecords(byID, embedRank, topK)
			rankLog(retrieveModeEmbed, "config", hits, len(bm25Rank), len(embedRank), bm25Top, embedTop, "-")
			return hits, retrieveModeEmbed
		}
		if len(bm25Rank) > 0 {
			hits := pickRecords(byID, bm25Rank, topK)
			rankLog(retrieveModeBM25, "embed_empty", hits, len(bm25Rank), len(embedRank), bm25Top, embedTop, "-")
			return hits, retrieveModeBM25
		}
		hits := pool[:minInt(topK, len(pool))]
		rankLog(retrieveModeDump, "no_scores", hits, 0, 0, bm25Top, embedTop, "-")
		return hits, retrieveModeDump
	}
	if prefer == string(ConsultRetrieveBM25) {
		if len(bm25Rank) > 0 {
			hits := pickRecords(byID, bm25Rank, topK)
			rankLog(retrieveModeBM25, "config", hits, len(bm25Rank), 0, bm25Top, embedTop, "-")
			return hits, retrieveModeBM25
		}
		hits := pool[:minInt(topK, len(pool))]
		rankLog(retrieveModeDump, "no_scores", hits, 0, 0, bm25Top, embedTop, "-")
		return hits, retrieveModeDump
	}
	if len(bm25Rank) > 0 && len(embedRank) > 0 {
		rrfOrder, rrfScores := rrfScored([][]string{bm25Rank, embedRank}, rrfK)
		hits := pickRecords(byID, rrfOrder, topK)
		rankLog(retrieveModeHybrid, "rrf", hits, len(bm25Rank), len(embedRank), bm25Top, embedTop, rankedPreview(rrfOrder, rrfScores, byID, previewLimit))
		return hits, retrieveModeHybrid
	}
	if len(embedRank) > 0 && len(bm25Rank) == 0 {
		hits := pickRecords(byID, embedRank, topK)
		rankLog(retrieveModeEmbed, "bm25_empty", hits, 0, len(embedRank), bm25Top, embedTop, "-")
		return hits, retrieveModeEmbed
	}
	if len(bm25Rank) > 0 {
		hits := pickRecords(byID, bm25Rank, topK)
		rankLog(retrieveModeBM25, "embed_empty", hits, len(bm25Rank), len(embedRank), bm25Top, embedTop, "-")
		return hits, retrieveModeBM25
	}
	hits := pool[:minInt(topK, len(pool))]
	rankLog(retrieveModeDump, "no_scores", hits, 0, 0, bm25Top, embedTop, "-")
	return hits, retrieveModeDump
}

// Retrieve 执行一次 consult 检索（FACT/TIP 独立排序）。
// Python: index.py:1089-1154 retrieve
func (idx *TTSEIndex) Retrieve(
	store *TTSERecordStore,
	query string,
	category string,
	topK int,
	rrfK int,
	retrieveMode string,
) RetrieveRulesResult {
	facts, tips := store.ConsultPool(category)
	cleaned := strings.TrimSpace(query)
	scope := category
	if scope == "" {
		scope = "all"
	}
	if cleaned == "" {
		logger.Info(logComponent).Str("category", scope).Int("facts", len(facts)).Int("tips", len(tips)).
			Msg(fmt.Sprintf("[TTSERail] consult retrieve category=%s fact_mode=dump tip_mode=dump reason=empty_query fact=%d/%d tip=%d/%d",
				scope, len(facts), len(facts), len(tips), len(tips)))
		return RetrieveRulesResult{Facts: facts, Tips: tips, FactMode: retrieveModeDump, TipMode: retrieveModeDump}
	}
	prefer := retrieveMode
	if prefer == "" && store.Config() != nil {
		prefer = store.Config().ConsultRetrieveMode
	}
	prefer = string(NormalizeConsultRetrieveMode(prefer))
	if prefer != string(ConsultRetrieveBM25) {
		_ = idx.EnsureChroma(context.Background(), store)
	}
	factHits, factMode := idx.RankTrack(facts, cleaned, topK, rrfK, category, "fact", prefer)
	tipHits, tipMode := idx.RankTrack(tips, cleaned, topK, rrfK, category, "tip", prefer)
	logger.Info(logComponent).Str("category", scope).Str("fact_mode", factMode).Str("tip_mode", tipMode).
		Msg(fmt.Sprintf("[TTSERail] consult retrieve category=%s fact_mode=%s fact=%d/%d tip_mode=%s tip=%d/%d query=%s",
			scope, factMode, len(factHits), len(facts), tipMode, len(tipHits), len(tips), clipText(cleaned, 80)))
	return RetrieveRulesResult{Facts: factHits, Tips: tipHits, FactMode: factMode, TipMode: tipMode}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadBM25 读取或加载指定 category/track 的 BM25 索引（加读锁查询缓存）。
// Python: index.py:400-417 _load_bm25 / _load_bm25_key
func (idx *TTSEIndex) loadBM25(category, track string) *bm25Index {
	key := idx.key(category, track)
	for {
		idx.mu.RLock()
		if cached := idx.bm25[key]; cached != nil {
			idx.mu.RUnlock()
			return cached
		}
		idx.mu.RUnlock()
		idx.mu.Lock()
		if cached := idx.bm25[key]; cached != nil {
			idx.mu.Unlock()
			return cached
		}
		loaded := idx.loadBM25KeyLocked(key)
		idx.mu.Unlock()
		return loaded
	}
}

// loadBM25KeyLocked 在已持有 idx.mu 写锁时按 key 读取缓存或磁盘 sidecar。
func (idx *TTSEIndex) loadBM25KeyLocked(key string) *bm25Index {
	if cached, ok := idx.bm25[key]; ok && cached != nil {
		return cached
	}
	path := filepath.Join(idx.bm25Dir, key+".json")
	var payload map[string]any
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &payload); err != nil {
			loggerWarn("bm25 load failed", err, path)
			payload = nil
		}
	}
	index := BM25IndexFromJSON(payload)
	idx.bm25[key] = index
	return index
}

// knownBM25Keys 返回内存缓存键 + 磁盘已有 sidecar 键集合。
// Python: index.py:419-427 _known_bm25_keys
func (idx *TTSEIndex) knownBM25Keys() map[string]bool {
	keys := make(map[string]bool, len(idx.bm25))
	for key := range idx.bm25 {
		keys[key] = true
	}
	entries, err := os.ReadDir(idx.bm25Dir)
	if err != nil {
		return keys
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".json") {
			keys[strings.TrimSuffix(name, ".json")] = true
		}
	}
	return keys
}

// expectedBM25Docs 计算每个 key 应有的文档 id 集合。
// Python: index.py:429-446 _expected_bm25_docs
func (idx *TTSEIndex) expectedBM25Docs(facts, tips []map[string]any, categoryOf func(map[string]any) string) map[string]map[string]bool {
	expected := map[string]map[string]bool{}
	add := func(key, id string) {
		if expected[key] == nil {
			expected[key] = map[string]bool{}
		}
		expected[key][id] = true
	}
	for _, record := range facts {
		id := EnsureID(record, "fact")
		category := categoryOf(record)
		if category == "" {
			category = OtherCategory
		}
		add(idx.key(category, "fact"), id)
		add(idx.key("", "fact"), id)
	}
	for _, record := range tips {
		id := EnsureID(record, "tip")
		category := categoryOf(record)
		if category == "" {
			category = OtherCategory
		}
		add(idx.key(category, "tip"), id)
		add(idx.key("", "tip"), id)
	}
	return expected
}

// bm25MatchesBank 检查磁盘/缓存 sidecar 是否与 bank 完全一致。
// Python: index.py:448-457 _bm25_matches_bank
func (idx *TTSEIndex) bm25MatchesBank(expected map[string]map[string]bool) bool {
	keys := idx.knownBM25Keys()
	for key := range expected {
		keys[key] = true
	}
	for key := range keys {
		index := idx.loadBM25KeyLocked(key)
		if index.tokenizer != tokenizerVersion {
			return false
		}
		if len(index.docs) != len(expected[key]) {
			return false
		}
		for id := range index.docs {
			if !expected[key][id] {
				return false
			}
		}
	}
	return true
}

// purgeStaleSidecars 删除不在当前 bank 中的 BM25 sidecar 文件。
// Python: index.py:459-472 _purge_stale_sidecars
func (idx *TTSEIndex) purgeStaleSidecars() {
	entries, err := os.ReadDir(idx.bm25Dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		key := strings.TrimSuffix(name, ".json")
		if _, keep := idx.bm25[key]; keep {
			continue
		}
		path := filepath.Join(idx.bm25Dir, name)
		if err := os.Remove(path); err != nil {
			loggerWarn("bm25 sidecar cleanup failed", err, path)
		}
	}
}

// key 生成 BM25 sidecar key（`all_<track>` 或 `<safeCategory>_<track>`）。
// Python: index.py:397-405 _key
func (idx *TTSEIndex) key(category, track string) string {
	trackName := trackName(track)
	if strings.TrimSpace(category) == "" {
		return "all_" + trackName
	}
	cleaned := safeNameRe.ReplaceAllString(strings.TrimSpace(category), "_")
	if cleaned == "" {
		cleaned = OtherCategory
	}
	return cleaned + "_" + trackName
}

// minInt 返回较小整数。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// rankedPreview 生成排名预览串（对齐 Python _ranked_preview）。
// Python: index.py:87-108 _ranked_preview
func rankedPreview(orderedIDs []string, scores map[string]float64, byID map[string]map[string]any, limit int) string {
	parts := make([]string, 0)
	upper := limit
	if upper > len(orderedIDs) {
		upper = len(orderedIDs)
	}
	for rank, docID := range orderedIDs[:upper] {
		short := docID
		if len(short) > 8 {
			short = short[:8]
		}
		piece := fmt.Sprintf("%d:%s", rank+1, short)
		if score, ok := scores[docID]; ok {
			piece += fmt.Sprintf("=%.4f", score)
		}
		if record := byID[docID]; record != nil {
			if text := clipText(getString(record, "text"), 24); text != "" {
				piece += ":" + text
			}
		}
		parts = append(parts, piece)
	}
	if extra := len(orderedIDs) - limit; extra > 0 {
		parts = append(parts, fmt.Sprintf("+%d", extra))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ",")
}

// rrfScored RRF 融合并返回排序 id 与分数（同分保持首次出现顺序）。
// Python: index.py:1157-1164 _rrf_scored
func rrfScored(rankedLists [][]string, k int) ([]string, map[string]float64) {
	if k <= 0 {
		k = defaultRRFK
	}
	scores := map[string]float64{}
	var order []string
	for _, ranked := range rankedLists {
		for rank, key := range ranked {
			if _, ok := scores[key]; !ok {
				order = append(order, key)
			}
			scores[key] += 1.0 / float64(k+rank+1)
		}
	}
	sorted := append([]string(nil), order...)
	sort.SliceStable(sorted, func(i, j int) bool { return scores[sorted[i]] > scores[sorted[j]] })
	return sorted, scores
}

// sortedIDsDesc 按分数降序返回 id（同分按 id 升序稳定）。
func sortedIDsDesc(scores map[string]float64) []string {
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.SliceStable(ids, func(i, j int) bool {
		if scores[ids[i]] == scores[ids[j]] {
			return ids[i] < ids[j]
		}
		return scores[ids[i]] > scores[ids[j]]
	})
	return ids
}

// recordIDs 返回候选池记录的 id 顺序（依赖 EnsureID 保证 id 存在）。
func recordIDs(pool []map[string]any, track string) []string {
	ids := make([]string, 0, len(pool))
	for _, record := range pool {
		ids = append(ids, EnsureID(record, track))
	}
	return ids
}

// pickRecords 按有序 id 取记录并去重截断 topK。
// Python: index.py:1177-1190 _pick_ids
func pickRecords(byID map[string]map[string]any, ordered []string, topK int) []map[string]any {
	out := make([]map[string]any, 0, topK)
	seen := map[string]bool{}
	for _, id := range ordered {
		if seen[id] {
			continue
		}
		seen[id] = true
		record, ok := byID[id]
		if !ok {
			continue
		}
		out = append(out, record)
		if topK > 0 && len(out) >= topK {
			break
		}
	}
	return out
}

// rrfOrderOf 等权 RRF 融合排序。
// Python: index.py:1167-1169 _rrf
func rrfOrderOf(rankedLists [][]string, k int) []string {
	ordered, _ := rrfScored(rankedLists, k)
	return ordered
}

// rootDirOf 从 store_path 推导索引根目录。
func rootDirOf(storePath string) string {
	path := strings.TrimSpace(storePath)
	if path == "" {
		return ".ttse"
	}
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return ".ttse"
	}
	return dir
}

// writeJSONAtomic 原子写 JSON（tmp + rename）。
func writeJSONAtomic(path string, payload any) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// loggerInfo 索引日志（简化字段对齐 Python 关键可观测字段）。
func loggerInfo(event, label, detail string) {
	logger.Info(logComponent).
		Str("event", event).
		Str("detail", label).
		Str("info", detail).
		Msg("[TTSERail] " + event)
}

// loggerWarn 索引告警日志。
func loggerWarn(event string, err error, path string) {
	logger.Warn(logComponent).
		Str("event", event).
		Err(err).
		Str("path", path).
		Msg("[TTSERail] " + event)
}
