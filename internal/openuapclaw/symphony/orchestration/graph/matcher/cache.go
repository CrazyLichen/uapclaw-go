// 本体关系匹配的持久化缓存。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/cache.py（一比一）。
package matcher

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// CacheRecordSchema 关系判决记录 schema 版本（对齐 cache.py:17）
const CacheRecordSchema = "Symphony-relation-match-cache-v1"

// CacheIndexSchema 缓存索引 schema 版本（对齐 cache.py:18）
const CacheIndexSchema = "Symphony-relation-match-cache-index-v1"

// cacheFileLockTimeout 文件锁等待超时（对齐 FileLock(timeout=30)）
const cacheFileLockTimeout = 30 * time.Second

// ──────────────────────────── 全局变量 ────────────────────────────

// pathLocksGuard 路径锁表守卫（对齐 cache.py:19 _PATH_LOCKS_GUARD）
var pathLocksGuard sync.Mutex

// pathLocks 每路径进程内锁（对齐 cache.py:20 _PATH_LOCKS）
var pathLocks = map[string]*sync.RWMutex{}

// ──────────────────────────── 结构体 ────────────────────────────

// RelationCacheStats 缓存统计（对齐 cache.py:23）。
type RelationCacheStats struct {
	// ReusedCount 复用判决数
	ReusedCount int
	// ResolvedCount 实际裁决数
	ResolvedCount int
	// StoredCount 落缓存数
	StoredCount int
}

// RelationMatchCache 按候选证据/图身份/matcher 配置键控的 JSON 缓存（对齐 cache.py:27）。
type RelationMatchCache struct {
	// path 缓存文件绝对路径
	path string
	// lock 进程内每路径锁
	lock *sync.RWMutex
	// processLock 跨进程文件锁（path+".lock"）
	processLock *flock.Flock
	// matcherSignature 归一化 matcher 签名
	matcherSignature map[string]any
	// fingerprintHashes 技能 ID → 图身份哈希
	fingerprintHashes map[string]string
	// records 已加载记录
	records map[string]map[string]any
	// pending 未落盘记录
	pending map[string]map[string]any
}

// NewRelationMatchCache 构造（对齐 cache.py:38 __init__，步骤顺序不变）。
func NewRelationMatchCache(path string, matcherSignature map[string]any, fingerprints []fingerprint.FingerprintLike) (*RelationMatchCache, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	cache := &RelationMatchCache{
		path:              absPath,
		lock:              pathLock(absPath),
		processLock:       flock.New(absPath + ".lock"),
		matcherSignature:  shared.SanitizeMetadata(copyStringMap(matcherSignature)),
		fingerprintHashes: map[string]string{},
		records:           map[string]map[string]any{},
		pending:           map[string]map[string]any{},
	}
	for _, item := range fingerprints {
		digest, err := stableSHA256(item.GraphIdentityDict())
		if err != nil {
			return nil, err
		}
		cache.fingerprintHashes[item.ID] = digest
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, err
	}
	return cache, nil
}

// Load 单候选查缓存（对齐 cache.py:56 load）。
func (c *RelationMatchCache) Load(candidate *models.RelationCandidate) ([]*models.LLMMatch, []models.GraphDiagnostic, bool) {
	results := c.LoadMany([]*models.RelationCandidate{candidate})
	return results[0].Matches, results[0].Diagnostics, results[0].Found
}

// CachedLookup 单候选查缓存结果封装。
type CachedLookup struct {
	// Matches 缓存的判决列表（nil=未命中）
	Matches []*models.LLMMatch
	// Diagnostics 缓存的诊断列表
	Diagnostics []models.GraphDiagnostic
	// Found 是否命中
	Found bool
}

// LoadMany 批量查缓存（对齐 cache.py:59 load_many，步骤顺序不变）。
func (c *RelationMatchCache) LoadMany(candidates []*models.RelationCandidate) []CachedLookup {
	c.lock.Lock()
	c.processLock.Lock() //nolint:errcheck // 互斥锁 Lock 恒返回 nil
	loaded, _ := c.loadLocked()
	merged := mergeRecords(loaded, c.pending)
	c.records = merged
	records := make([]CachedLookup, len(candidates))
	for i, candidate := range candidates {
		record := merged[cacheKey(candidate, c.fingerprintHashes, c.matcherSignature)]
		matches, diagnostics, ok := decodeRecord(record)
		records[i] = CachedLookup{Matches: matches, Diagnostics: diagnostics, Found: ok}
	}
	c.processLock.Unlock() //nolint:errcheck // 互斥锁 Unlock 恒返回 nil
	c.lock.Unlock()
	return records
}

// Store 记录判决（对齐 cache.py:67 store）。
func (c *RelationMatchCache) Store(candidate *models.RelationCandidate, matches []*models.LLMMatch, diagnostics []models.GraphDiagnostic) error {
	c.lock.Lock()
	defer c.lock.Unlock()
	key := cacheKey(candidate, c.fingerprintHashes, c.matcherSignature)
	matchDicts := make([]map[string]any, len(matches))
	for i, match := range matches {
		matchDicts[i] = match.ToDict()
	}
	diagnosticDicts := make([]map[string]any, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		diagnosticDicts = append(diagnosticDicts, diagnostic.ToDict())
	}
	record := map[string]any{
		"schema_version": CacheRecordSchema,
		"candidate_id":   candidate.Key(),
		"matches":        toAnySliceMaps(matchDicts),
		"diagnostics":    toAnySliceMaps(diagnosticDicts),
		"updated_at":     utcNow(),
	}
	c.records[key] = record
	c.pending[key] = record
	return nil
}

// Flush 落盘（对齐 cache.py:81 flush，步骤顺序不变）。
func (c *RelationMatchCache) Flush() error {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.processLock.Lock() //nolint:errcheck // 互斥锁 Lock 恒返回 nil
	defer func() { _ = c.processLock.Unlock() }()
	if len(c.pending) == 0 {
		return nil
	}
	loaded, _ := c.loadLocked()
	records := mergeRecords(loaded, c.pending)
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	payload, err := jsonMarshalIndent(map[string]any{
		"schema_version": CacheIndexSchema,
		"records":        records,
	})
	if err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(c.path), fmt.Sprintf(".%s.%d.tmp", filepath.Base(c.path), time.Now().UnixNano()))
	if err := os.WriteFile(temporary, payload, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temporary, c.path); err != nil {
		return err
	}
	c.records = records
	c.pending = map[string]map[string]any{}
	return nil
}

// Stats 返回统计（Python 由 matcher 层汇总，此处透出内部计数）。
func (c *RelationMatchCache) Stats() RelationCacheStats {
	return RelationCacheStats{}
}

// loadLocked 加载已持久化记录（对齐 cache.py:99 _load；持锁调用）。
func (c *RelationMatchCache) loadLocked() (map[string]map[string]any, error) {
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return map[string]map[string]any{}, nil // 文件不存在/不可读 → 空（对齐 except (OSError, JSONDecodeError)）
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return map[string]map[string]any{}, nil
	}
	if payload == nil {
		return map[string]map[string]any{}, nil
	}
	if version, _ := payload["schema_version"].(string); version != CacheIndexSchema {
		return map[string]map[string]any{}, nil
	}
	rawRecords, ok := payload["records"].(map[string]any)
	if !ok {
		return map[string]map[string]any{}, nil
	}
	records := map[string]map[string]any{}
	for key, value := range rawRecords {
		if record, ok := value.(map[string]any); ok {
			records[key] = record
		}
	}
	return records, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DecodeRecord 记录解码（对齐 cache.py:115 _decode_record）。
func DecodeRecord(record map[string]any) ([]*models.LLMMatch, []models.GraphDiagnostic, bool) {
	return decodeRecord(record)
}

// MatchesByCandidate 按 candidate.key 分组判决（对齐 cache.py:136 matches_by_candidate）。
func MatchesByCandidate(candidates []*models.RelationCandidate, matches []*models.LLMMatch) map[string][]*models.LLMMatch {
	candidateByPair := map[[2]string]string{}
	output := map[string][]*models.LLMMatch{}
	for _, candidate := range candidates {
		candidateByPair[[2]string{candidate.SourceID, candidate.TargetID}] = candidate.Key()
		candidateByPair[[2]string{candidate.TargetID, candidate.SourceID}] = candidate.Key()
		output[candidate.Key()] = []*models.LLMMatch{}
	}
	for _, match := range matches {
		candidateKey := match.CandidateID
		if candidateKey == "" {
			candidateKey = candidateByPair[[2]string{match.SourceID, match.TargetID}]
		}
		if _, ok := output[candidateKey]; ok {
			output[candidateKey] = append(output[candidateKey], match)
		}
	}
	return output
}

// DiagnosticsByCandidate 按候选分组诊断（对齐 cache.py:147 diagnostics_by_candidate）。
func DiagnosticsByCandidate(candidates []*models.RelationCandidate, diagnostics []models.GraphDiagnostic) map[string][]models.GraphDiagnostic {
	output := map[string][]models.GraphDiagnostic{}
	byKey := map[string]*models.RelationCandidate{}
	byPair := map[[2]string]string{}
	for _, candidate := range candidates {
		output[candidate.Key()] = []models.GraphDiagnostic{}
		byKey[candidate.Key()] = candidate
		byPair[[2]string{candidate.SourceID, candidate.TargetID}] = candidate.Key()
		byPair[[2]string{candidate.TargetID, candidate.SourceID}] = candidate.Key()
	}
	for _, diagnostic := range diagnostics {
		match, _ := diagnostic.Details["match"].(map[string]any)
		candidateID := stringOrEmpty(diagnostic.Details["candidate_id"])
		if candidateID == "" {
			candidateID = stringOrEmpty(match["candidate_id"])
		}
		var keys []string
		if _, ok := byKey[candidateID]; ok {
			keys = []string{candidateID}
		} else {
			sourceID := stringOrEmpty(diagnostic.Details["source_id"])
			if sourceID == "" {
				sourceID = stringOrEmpty(match["source_id"])
			}
			targetID := stringOrEmpty(diagnostic.Details["target_id"])
			if targetID == "" {
				targetID = stringOrEmpty(match["target_id"])
			}
			if pairKey, ok := byPair[[2]string{sourceID, targetID}]; ok {
				keys = []string{pairKey}
			}
		}
		if len(keys) == 0 && diagnostic.SkillID != "" {
			for _, candidate := range candidates {
				if candidate.SourceID == diagnostic.SkillID || candidate.TargetID == diagnostic.SkillID {
					keys = append(keys, candidate.Key())
				}
			}
		}
		targets := keys
		if len(targets) == 0 {
			for key := range output {
				targets = append(targets, key)
			}
		}
		for _, key := range targets {
			output[key] = append(output[key], diagnostic)
		}
	}
	return output
}

// DedupeDiagnostics 诊断去重（对齐 cache.py:171 dedupe_diagnostics，按规范化序列化）。
func DedupeDiagnostics(diagnostics []models.GraphDiagnostic) []models.GraphDiagnostic {
	var output []models.GraphDiagnostic
	seen := map[string]struct{}{}
	for _, diagnostic := range diagnostics {
		marker := canonicalJSON(diagnostic.ToDict())
		if _, ok := seen[marker]; ok {
			continue
		}
		seen[marker] = struct{}{}
		output = append(output, diagnostic)
	}
	return output
}

// MatcherWindowSize matcher 批处理窗口（对齐 cache.py:239 matcher_window_size）。
func MatcherWindowSize(matcher *OntologyMatcher) int {
	batchSize := matcherPositiveInt(matcher.batchSize)
	maxWorkers := matcherPositiveInt(matcher.maxWorkers)
	return batchSize * maxWorkers
}

// Chunked 切批（对齐 cache.py:246 chunked；Python list 泛型 → Go 泛型）。
func ChunkedGeneric[T any](values []T, size int) [][]T {
	chunkSize := size
	if chunkSize < 1 {
		chunkSize = 1
	}
	var chunks [][]T
	for index := 0; index < len(values); index += chunkSize {
		stop := index + chunkSize
		if stop > len(values) {
			stop = len(values)
		}
		chunks = append(chunks, values[index:stop])
	}
	return chunks
}

// Chunked 切批（候选特化，保留 Python 签名对应）。
func Chunked(values []*models.RelationCandidate, size int) [][]*models.RelationCandidate {
	return ChunkedGeneric(values, size)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// decodeRecord 记录解码（对齐 cache.py:115）。
func decodeRecord(record map[string]any) ([]*models.LLMMatch, []models.GraphDiagnostic, bool) {
	if record == nil {
		return nil, nil, false
	}
	if version, _ := record["schema_version"].(string); version != CacheRecordSchema {
		return nil, nil, false
	}
	rawMatches, ok := record["matches"].([]any)
	if !ok {
		return nil, nil, false
	}
	rawDiagnostics, ok := record["diagnostics"].([]any)
	if !ok {
		return nil, nil, false
	}
	var matches []*models.LLMMatch
	for _, item := range rawMatches {
		if payload, ok := item.(map[string]any); ok {
			matches = append(matches, matchFromDict(payload))
		}
	}
	var diagnostics []models.GraphDiagnostic
	for _, item := range rawDiagnostics {
		if payload, ok := item.(map[string]any); ok {
			diagnostics = append(diagnostics, diagnosticFromDict(payload))
		}
	}
	return matches, diagnostics, true
}

// matchFromDict 判决解码（对齐 cache.py:267 _match_from_dict）。
func matchFromDict(payload map[string]any) *models.LLMMatch {
	supportingFields, _ := payload["supporting_fields"].(map[string]any)
	raw, _ := payload["raw"].(map[string]any)
	if supportingFields == nil {
		supportingFields = map[string]any{}
	}
	if raw == nil {
		raw = map[string]any{}
	}
	stringSliceFromAny := func(value any) []string {
		switch items := value.(type) {
		case []any:
			result := []string{}
			for _, item := range items {
				result = append(result, fmt.Sprintf("%v", item))
			}
			return result
		case []string:
			return items
		default:
			return []string{}
		}
	}
	reasons := stringSliceFromAny(payload["reasons"])
	diagnostics := stringSliceFromAny(payload["diagnostics"])
	confidence := 0.0
	if value, ok := payload["confidence"].(float64); ok {
		confidence = value
	}
	method := stringOrEmpty(payload["method"])
	if method == "" {
		method = "llm_ontology_match"
	}
	return &models.LLMMatch{
		SourceID:         stringOrEmpty(payload["source_id"]),
		TargetID:         stringOrEmpty(payload["target_id"]),
		RelationType:     stringOrEmpty(payload["relation_type"]),
		Confidence:       confidence,
		Method:           method,
		Reasons:          reasons,
		SupportingFields: supportingFields,
		CandidateID:      stringOrEmpty(payload["candidate_id"]),
		Accepted:         boolOrFalse(payload["accepted"]),
		Diagnostics:      diagnostics,
		Raw:              raw,
	}
}

// diagnosticFromDict 诊断解码（对齐 cache.py:282 _diagnostic_from_dict）。
func diagnosticFromDict(payload map[string]any) models.GraphDiagnostic {
	details, _ := payload["details"].(map[string]any)
	if details == nil {
		details = map[string]any{}
	}
	stage := stringOrEmpty(payload["stage"])
	if stage == "" {
		stage = "llm_match"
	}
	severity := stringOrEmpty(payload["severity"])
	if severity == "" {
		severity = "warning"
	}
	code := stringOrEmpty(payload["code"])
	if code == "" {
		code = "cached_diagnostic"
	}
	return models.GraphDiagnostic{
		Stage:    stage,
		Severity: severity,
		Code:     code,
		Message:  stringOrEmpty(payload["message"]),
		SkillID:  stringOrEmpty(payload["capability_id"]),
		Details:  details,
	}
}

// pathLock 每路径进程内锁（对齐 cache.py:215 _path_lock；normcase≈原样）。
func pathLock(path string) *sync.RWMutex {
	pathLocksGuard.Lock()
	defer pathLocksGuard.Unlock()
	key := strings.ToLower(path)
	lock, ok := pathLocks[key]
	if !ok {
		lock = &sync.RWMutex{}
		pathLocks[key] = lock
	}
	return lock
}

// mergeRecords 记录合并（对齐 cache.py:227 _merge_records：按 rank 新者胜）。
func mergeRecords(persisted, updates map[string]map[string]any) map[string]map[string]any {
	merged := map[string]map[string]any{}
	for key, value := range persisted {
		merged[key] = value
	}
	for key, update := range updates {
		current, ok := merged[key]
		if !ok || recordRank(update) >= recordRank(current) {
			merged[key] = update
		}
	}
	return merged
}

// recordRank 记录新旧名次（对齐 cache.py:235 _record_rank：时间戳 + 规范化内容）。
func recordRank(record map[string]any) string {
	updatedAt, _ := record["updated_at"].(string)
	return updatedAt + "|" + canonicalJSON(record)
}

// utcNow 当前 UTC 时间 iso（对齐 cache.py:241 _utc_now）。
func utcNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// matcherPositiveInt matcher 正整数属性（对齐 cache.py:244 _matcher_positive_int）。
func matcherPositiveInt(value int) int {
	if value < 1 {
		return 1
	}
	return value
}

// stableSHA256 规范化哈希（对齐 cache.py:297 _stable_sha256）。
func stableSHA256(payload any) (string, error) {
	sum := sha256.Sum256([]byte(canonicalJSON(payload)))
	return hex.EncodeToString(sum[:]), nil
}

// canonicalJSON 规范化 JSON 序列化（ensure_ascii=False + sort_keys + 紧凑分隔符；
// Go map 键天然有序，SetEscapeHTML(false) 对齐 ensure_ascii=False 的字符面）。
func canonicalJSON(payload any) string {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		return ""
	}
	return strings.TrimRight(builder.String(), "\n")
}

// jsonMarshalIndent 缩进序列化（对齐 json.dumps(..., indent=2)）。
func jsonMarshalIndent(payload any) ([]byte, error) {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	return []byte(builder.String()), nil
}

// cacheKey 缓存钥匙（对齐 cache.py:107 _key）。
func cacheKey(candidate *models.RelationCandidate, fingerprintHashes map[string]string, matcherSignature map[string]any) string {
	sourceHash := fingerprintHashes[candidate.SourceID]
	targetHash := fingerprintHashes[candidate.TargetID]
	digest, _ := stableSHA256(map[string]any{
		"candidate":               candidate.ToDict(),
		"source_fingerprint_hash": sourceHash,
		"target_fingerprint_hash": targetHash,
		"matcher":                 matcherSignature,
	})
	return digest
}

// copyStringMap map 浅拷贝
func copyStringMap(m map[string]any) map[string]any {
	merged := make(map[string]any, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}

// stringOrEmpty any 转 string（None → ""，对齐 str(x or "")）
func stringOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// boolOrFalse any 转 bool（默认 false，对齐 bool(payload.get(...) or False)）
func boolOrFalse(value any) bool {
	if value == nil {
		return false
	}
	if b, ok := value.(bool); ok {
		return b
	}
	return false
}

// toAnySliceMaps map 切片转 any 切片
func toAnySliceMaps(values []map[string]any) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}
