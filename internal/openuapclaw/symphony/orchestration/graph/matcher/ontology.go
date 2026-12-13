// 内部本体关系匹配器（持久候选缓存 + 共识 + 快失败并发）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/ontology.py（一比一）。
package matcher

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"golang.org/x/sync/errgroup"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	orchmodel "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/model"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// MatcherParams 构造参数（对齐 ontology.py:60 __init__ kwargs 显式化）。
type MatcherParams struct {
	// ModelResponseObserver 响应观察者
	ModelResponseObserver interfaces.ModelResponseObserver
	// Fingerprints 参与键控的指纹集
	Fingerprints []fingerprint.FingerprintLike
	// CachePath 关系缓存路径（nil 禁缓存）
	CachePath string
	// HasCache 是否启用缓存
	HasCache bool
	// BatchSize 批大小（默认 12）
	BatchSize int
	// MaxWorkers 并发 worker 数（默认 1）
	MaxWorkers int
	// RequireConsensus 是否双签共识（默认 true）
	RequireConsensus bool
	// PromptVersion 提示词版本
	PromptVersion string
	// SchemaVersion 匹配 schema 版本
	SchemaVersion string
	// GraphConfig 图谱配置
	GraphConfig map[string]any
	// Thresholds 关系阈值
	Thresholds map[string]float64
	// Progress 进度回调（对齐 Python progress 属性赋值，构造时传入等价）
	Progress MatchProgress
}

// OntologyMatcher 关系裁决器（对齐 ontology.py:60 OntologyMatcher）。
type OntologyMatcher struct {
	// batchSize 批大小
	batchSize int
	// maxWorkers 并发数
	maxWorkers int
	// requireConsensus 是否共识
	requireConsensus bool
	// promptVersion 提示词版本
	promptVersion string
	// schemaVersion schema 版本
	schemaVersion string
	// graphConfig 图谱配置
	graphConfig map[string]any
	// thresholds 阈值
	thresholds map[string]float64
	// progress 进度回调
	progress   MatchProgress
	progressMu sync.Mutex
	// model 语义模型（对齐 Python ontology.py model: Model 具体类型）
	model *corellm.Model
	// modelResponseObserver 观察者
	modelResponseObserver interfaces.ModelResponseObserver
	// Diagnostics 匹配诊断
	Diagnostics []models.GraphDiagnostic
	// Stats 缓存统计
	Stats RelationCacheStats
	// cache 持久缓存（nil 禁用）
	cache *RelationMatchCache
}

// cacheMissWindow miss 窗口（index + candidate）
type cacheMissWindow struct {
	index     int
	candidate *models.RelationCandidate
}

// combinedEntry 合并条目
type combinedEntry struct {
	index int
	match *models.LLMMatch
}

// ──────────────────────────── 枚举 ────────────────────────────
// MatchProgress 匹配进度回调（对齐 ontology.py:32 MatchProgress Protocol）。
type MatchProgress func(event string, current int, total int, details map[string]any)

// ──────────────────────────── 常量 ────────────────────────────
// MatcherVersion 匹配器版本（对齐 ontology.py:27 MATCHER_VERSION）
const MatcherVersion = "Symphony-ontology-matcher-v2"

// DefaultPromptVersion 默认提示词版本（对齐 ontology.py:28）
const DefaultPromptVersion = "Orchestration-graph-match-v2"

// MatchSchemaVersion 匹配 schema 版本（对齐 ontology.py:29）
const MatchSchemaVersion = "Symphony-ontology-match-schema-v1"

// ──────────────────────────── 导出函数 ────────────────────────────
// NewOntologyMatcher 构造（对齐 ontology.py:63 __init__，步骤顺序不变）。
func NewOntologyMatcher(model *corellm.Model, params MatcherParams) (*OntologyMatcher, error) {
	matcher := &OntologyMatcher{
		batchSize:             params.BatchSize,
		maxWorkers:            params.MaxWorkers,
		requireConsensus:      params.RequireConsensus,
		promptVersion:         params.PromptVersion,
		schemaVersion:         params.SchemaVersion,
		graphConfig:           params.GraphConfig,
		thresholds:            params.Thresholds,
		progress:              params.Progress,
		model:                 model,
		modelResponseObserver: params.ModelResponseObserver,
		Diagnostics:           []models.GraphDiagnostic{},
		Stats:                 RelationCacheStats{},
	}
	if matcher.batchSize == 0 {
		matcher.batchSize = 12
	}
	if matcher.maxWorkers < 1 {
		matcher.maxWorkers = 1
	}
	if matcher.promptVersion == "" {
		matcher.promptVersion = DefaultPromptVersion
	}
	if matcher.schemaVersion == "" {
		matcher.schemaVersion = MatchSchemaVersion
	}
	if matcher.graphConfig == nil {
		matcher.graphConfig = map[string]any{}
	}
	if matcher.thresholds == nil {
		matcher.thresholds = DefaultThresholds
	}
	if params.HasCache && params.CachePath != "" {
		identity, err := matcher.IdentityMetadata()
		if err != nil {
			return nil, err
		}
		cache, err := NewRelationMatchCache(params.CachePath, identity, params.Fingerprints)
		if err != nil {
			return nil, err
		}
		matcher.cache = cache
	}
	return matcher, nil
}

// SetProgress 进度回调注入（对齐 Python matcher.progress = ... 属性赋值）。
func (m *OntologyMatcher) SetProgress(progress MatchProgress) {
	m.progressMu.Lock()
	defer m.progressMu.Unlock()
	m.progress = progress
}

// Match 解析候选关系（对齐 ontology.py:101 match，步骤顺序不变）。
func (m *OntologyMatcher) Match(ctx context.Context, registry *models.SkillRegistry, candidateList []*models.RelationCandidate) ([]*models.LLMMatch, error) {
	m.Diagnostics = []models.GraphDiagnostic{}
	m.Stats = RelationCacheStats{}
	if m.cache == nil {
		matches, err := m.resolve(ctx, registry, candidateList, 0, len(candidateList), 0)
		if err != nil {
			return nil, err
		}
		m.Stats = RelationCacheStats{ResolvedCount: len(candidateList)}
		return matches, nil
	}

	// 批量查缓存
	type indexedMatch struct {
		index   int
		matches []*models.LLMMatch
	}
	var cachedMatches []indexedMatch
	diagnosticsByIndex := map[int][]models.GraphDiagnostic{}
	var misses []cacheMissWindow
	cachedRecords := m.cache.LoadMany(candidateList)
	for index, candidate := range candidateList {
		record := cachedRecords[index]
		if !record.Found {
			misses = append(misses, cacheMissWindow{index, candidate})
			continue
		}
		cachedMatches = append(cachedMatches, indexedMatch{index, record.Matches})
		diagnosticsByIndex[index] = record.Diagnostics
	}

	resolvedByIndex := map[int][]*models.LLMMatch{}
	reusedCandidateCount := len(cachedMatches)
	completedCandidateCount := reusedCandidateCount
	for _, window := range ChunkedGeneric(misses, MatcherWindowSize(m)) {
		missCandidates := missCandidatesOf(window)
		resolved, err := m.resolve(ctx, registry, missCandidates,
			completedCandidateCount, len(candidateList), reusedCandidateCount)
		if err != nil {
			return nil, err
		}
		completedCandidateCount += len(window)
		resolvedDiagnostics := append([]models.GraphDiagnostic{}, m.Diagnostics...)
		groupedDiagnostics := DiagnosticsByCandidate(missCandidates, resolvedDiagnostics)
		resolvedByCandidate := MatchesByCandidate(missCandidates, resolved)
		for _, entry := range window {
			candidateMatches := resolvedByCandidate[entry.candidate.Key()]
			candidateDiagnostics := groupedDiagnostics[entry.candidate.Key()]
			resolvedByIndex[entry.index] = candidateMatches
			diagnosticsByIndex[entry.index] = candidateDiagnostics
			if err := m.cache.Store(entry.candidate, candidateMatches, candidateDiagnostics); err != nil {
				return nil, err
			}
		}
		if err := m.cache.Flush(); err != nil {
			return nil, err
		}
	}

	var combined []combinedEntry
	for _, entry := range cachedMatches {
		for _, match := range entry.matches {
			combined = append(combined, combinedEntry{entry.index, match})
		}
	}
	for index, resolved := range resolvedByIndex {
		for _, match := range resolved {
			combined = append(combined, combinedEntry{index, match})
		}
	}
	sortCombined(combined)
	var allDiagnostics []models.GraphDiagnostic
	for index := range candidateList {
		allDiagnostics = append(allDiagnostics, diagnosticsByIndex[index]...)
	}
	m.Diagnostics = DedupeDiagnostics(allDiagnostics)
	m.Stats = RelationCacheStats{
		ReusedCount:   len(cachedMatches),
		ResolvedCount: len(misses),
		StoredCount:   len(misses),
	}
	result := make([]*models.LLMMatch, 0, len(combined))
	for _, entry := range combined {
		result = append(result, entry.match)
	}
	return result, nil
}

// resolve 单轮解析（对齐 ontology.py:170 _resolve，步骤顺序不变）。
func (m *OntologyMatcher) resolve(
	ctx context.Context,
	registry *models.SkillRegistry,
	candidateList []*models.RelationCandidate,
	completedCandidateCount int,
	totalCandidateCount int,
	reusedCandidateCount int,
) ([]*models.LLMMatch, error) {
	var matches []*models.LLMMatch
	m.Diagnostics = []models.GraphDiagnostic{}
	totalBatches := 0
	if len(candidateList) > 0 {
		totalBatches = (len(candidateList) + m.batchSize - 1) / m.batchSize
	}
	consensusRuns := 1
	if m.requireConsensus {
		consensusRuns = 2
	}
	m.emitProgress("matching_start", 0, totalBatches, map[string]any{
		"candidate_count":           len(candidateList),
		"batch_size":                m.batchSize,
		"max_workers":               m.maxWorkers,
		"consensus_runs":            consensusRuns,
		"completed_candidate_count": completedCandidateCount,
		"total_candidate_count":     totalCandidateCount,
		"reused_candidate_count":    reusedCandidateCount,
	})
	type batchEntry struct {
		index int
		batch []*models.RelationCandidate
	}
	var batches []batchEntry
	for batchIndex, start := 0, 0; start < len(candidateList); start += m.batchSize {
		batchIndex++
		stop := start + m.batchSize
		if stop > len(candidateList) {
			stop = len(candidateList)
		}
		batches = append(batches, batchEntry{batchIndex, candidateList[start:stop]})
	}
	batchSizes := map[int]int{}
	for _, entry := range batches {
		batchSizes[entry.index] = len(entry.batch)
	}

	// 并发批处理：errgroup SetLimit 即信号量（对齐 request_semaphore）+ 快失败（拍板④）
	var mu sync.Mutex
	results := make(map[int][]*models.LLMMatch)
	resultDiagnostics := make(map[int][]models.GraphDiagnostic)
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(m.maxWorkers)
	for _, entry := range batches {
		entry := entry
		groupCtx := groupCtx
		group.Go(func() error {
			batchIndex, batchMatches, batchDiagnostics, err := m.matchBatch(
				groupCtx, registry, entry.batch, entry.index, totalBatches,
				completedCandidateCount, totalCandidateCount, reusedCandidateCount)
			if err != nil {
				return err
			}
			mu.Lock()
			results[batchIndex] = batchMatches
			resultDiagnostics[batchIndex] = batchDiagnostics
			mu.Unlock()
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	completedInWindow := 0
	for _, sortedIndex := range sortedInts(mapKeysInt(results)) {
		batchMatches := results[sortedIndex]
		batchDiagnostics := resultDiagnostics[sortedIndex]
		m.Diagnostics = append(m.Diagnostics, batchDiagnostics...)
		matches = append(matches, batchMatches...)
		completedInWindow += batchSizes[sortedIndex]
		acceptedCount := 0
		for _, match := range batchMatches {
			if match.Accepted {
				acceptedCount++
			}
		}
		m.emitProgress("batch_done", sortedIndex, totalBatches, map[string]any{
			"candidate_count":           batchSizes[sortedIndex],
			"match_count":               len(batchMatches),
			"accepted_count":            acceptedCount,
			"diagnostics_count":         len(batchDiagnostics),
			"completed_candidate_count": completedCandidateCount + completedInWindow,
			"total_candidate_count":     totalCandidateCount,
			"reused_candidate_count":    reusedCandidateCount,
		})
	}
	acceptedTotal := 0
	for _, match := range matches {
		if match.Accepted {
			acceptedTotal++
		}
	}
	m.emitProgress("matching_done", totalBatches, totalBatches, map[string]any{
		"match_count":               len(matches),
		"accepted_count":            acceptedTotal,
		"diagnostics_count":         len(m.Diagnostics),
		"completed_candidate_count": completedCandidateCount + len(candidateList),
		"total_candidate_count":     totalCandidateCount,
		"reused_candidate_count":    reusedCandidateCount,
	})
	return matches, nil
}

// IdentityMetadata 稳定身份元数据（对齐 ontology.py:259 identity_metadata）。
func (m *OntologyMatcher) IdentityMetadata() (map[string]any, error) {
	metadata := map[string]any{}
	for key, value := range orchmodel.ModelIdentity(m.model) {
		metadata[key] = value
	}
	metadata["matcher_version"] = MatcherVersion
	metadata["prompt_version"] = m.promptVersion
	metadata["match_schema_version"] = m.schemaVersion
	metadata["cache_record_schema_version"] = CacheRecordSchema
	metadata["cache_index_schema_version"] = CacheIndexSchema
	metadata["graph_config"] = m.graphConfig
	metadata["batch_size"] = m.batchSize
	metadata["max_workers"] = m.maxWorkers
	metadata["require_consensus"] = m.requireConsensus
	consensusRuns := 1
	if m.requireConsensus {
		consensusRuns = 2
	}
	metadata["consensus_runs"] = consensusRuns
	metadata["thresholds"] = copyFloatMap(m.thresholds)
	return SanitizeMatcherMetadata(metadata), nil
}

// ManifestMetadata manifest 元数据（对齐 ontology.py:276 manifest_metadata）。
func (m *OntologyMatcher) ManifestMetadata() (map[string]any, error) {
	metadata, err := m.IdentityMetadata()
	if err != nil {
		return nil, err
	}
	metadata["relation_cache"] = map[string]any{
		"schema_version": CacheRecordSchema,
		"reused_count":   m.Stats.ReusedCount,
		"resolved_count": m.Stats.ResolvedCount,
	}
	return metadata, nil
}

// matchBatch 单批裁决（对齐 ontology.py:285 _match_batch，步骤顺序不变）。
func (m *OntologyMatcher) matchBatch(
	ctx context.Context,
	registry *models.SkillRegistry,
	batch []*models.RelationCandidate,
	batchIndex int,
	totalBatches int,
	completedCandidateCount int,
	totalCandidateCount int,
	reusedCandidateCount int,
) (int, []*models.LLMMatch, []models.GraphDiagnostic, error) {
	consensusRuns := 1
	if m.requireConsensus {
		consensusRuns = 2
	}
	var candidateKeys []any
	for _, candidate := range batch {
		candidateKeys = append(candidateKeys, candidate.Key())
	}
	m.emitProgress("batch_start", batchIndex, totalBatches, map[string]any{
		"candidate_count":           len(batch),
		"candidate_ids":             candidateKeys,
		"consensus_runs":            consensusRuns,
		"completed_candidate_count": completedCandidateCount,
		"total_candidate_count":     totalCandidateCount,
		"reused_candidate_count":    reusedCandidateCount,
	})

	request := func(callCtx context.Context, reverseSkillOrder bool) ([]*models.LLMMatch, []models.GraphDiagnostic, error) {
		return m.requestAndValidateBatch(callCtx, registry, batch, reverseSkillOrder)
	}

	if !m.requireConsensus {
		firstMatches, firstDiagnostics, err := request(ctx, false)
		if err != nil {
			return 0, nil, nil, err
		}
		return batchIndex, firstMatches, firstDiagnostics, nil
	}

	// 两次请求并发 + 快失败（对齐 _gather_cancel_on_error(request(...), request(...))）
	var (
		firstMatches, secondMatches         []*models.LLMMatch
		firstDiagnostics, secondDiagnostics []models.GraphDiagnostic
	)
	group, groupCtx := errgroup.WithContext(ctx)
	runRequest := func(reverse bool) func() error {
		return func() error {
			matches, diagnostics, err := request(groupCtx, reverse)
			if err != nil {
				return err
			}
			if reverse {
				secondMatches, secondDiagnostics = matches, diagnostics
			} else {
				firstMatches, firstDiagnostics = matches, diagnostics
			}
			return nil
		}
	}
	group.Go(runRequest(false))
	group.Go(runRequest(true))
	if err := group.Wait(); err != nil {
		return 0, nil, nil, err
	}
	agreedMatches, consensusDiagnostics := ConsensusMatches(firstMatches, secondMatches)
	allDiagnostics := append(append([]models.GraphDiagnostic{}, firstDiagnostics...), secondDiagnostics...)
	allDiagnostics = append(allDiagnostics, consensusDiagnostics...)
	return batchIndex, agreedMatches, allDiagnostics, nil
}

// requestAndValidateBatch 单批请求与校验（对齐 ontology.py:344，步骤顺序不变）。
func (m *OntologyMatcher) requestAndValidateBatch(
	ctx context.Context,
	registry *models.SkillRegistry,
	batch []*models.RelationCandidate,
	reverseSkillOrder bool,
) ([]*models.LLMMatch, []models.GraphDiagnostic, error) {
	payload := BuildMatchRequest(registry, batch, reverseSkillOrder)
	operation := "ontology_matching_forward"
	if reverseSkillOrder {
		operation = "ontology_matching_reverse"
	}
	ctx = orchmodel.WithModelUsageContext(ctx, "graph_construction", operation)
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	content, err := orchmodel.InvokeJSON(
		ctx,
		m.model,
		SystemPrompt,
		string(payloadJSON),
		nil,
		"LLM graph matching",
		m.modelResponseObserver,
	)
	if err != nil {
		return nil, nil, err
	}
	var rawPayload map[string]any
	if err := json.Unmarshal([]byte(content), &rawPayload); err != nil {
		prefix := content
		if len(prefix) > 1000 {
			prefix = prefix[:1000]
		}
		return nil, nil, fmt.Errorf("LLM graph matching response is not valid JSON. content_prefix=%q", prefix)
	}
	batchMatches, batchDiagnostics := ParseMatchResponse(rawPayload, registry, batch, m.thresholds)
	return batchMatches, batchDiagnostics, nil
}

// emitProgress 进度事件（对齐 ontology.py:384 _emit_progress）。
func (m *OntologyMatcher) emitProgress(event string, current, total int, details map[string]any) {
	m.progressMu.Lock()
	progress := m.progress
	m.progressMu.Unlock()
	if progress == nil {
		return
	}
	progress(event, current, total, details)
}

// SanitizeMatcherMetadata matcher 元数据脱敏（对齐 cache.py import sanitize_matcher_metadata；
// 复用 16.1 identity）。
func SanitizeMatcherMetadata(metadata map[string]any) map[string]any {
	return shared.SanitizeMetadata(metadata)
}

// GraphConfigPublic 图配置访问（service.go 构建载荷用）。
func (m *OntologyMatcher) GraphConfigPublic() map[string]any {
	return m.graphConfig
}

// ResolverThresholds 阈值访问（对齐 Python resolver.thresholds 属性；
// 命名加前缀避开同名 Go 方法与字段冲突）。
func (m *OntologyMatcher) ResolverThresholds() map[string]float64 {
	return m.thresholds
}

// ResolverDiagnostics 诊断访问（对齐 Python resolver.diagnostics 属性）。
func (m *OntologyMatcher) ResolverDiagnostics() []models.GraphDiagnostic {
	return m.Diagnostics
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// missCandidatesOf miss 列表提取候选
func missCandidatesOf(misses []cacheMissWindow) []*models.RelationCandidate {
	result := make([]*models.RelationCandidate, 0, len(misses))
	for _, entry := range misses {
		result = append(result, entry.candidate)
	}
	return result
}

// sortCombined 合并结果排序（对齐 combined.sort(key=(index, source_id, target_id))）
func sortCombined(combined []combinedEntry) {
	sort.SliceStable(combined, func(i, j int) bool {
		if combined[i].index != combined[j].index {
			return combined[i].index < combined[j].index
		}
		if combined[i].match.SourceID != combined[j].match.SourceID {
			return combined[i].match.SourceID < combined[j].match.SourceID
		}
		return combined[i].match.TargetID < combined[j].match.TargetID
	})
}

// mapKeysInt map 键列表
func mapKeysInt(m map[int][]*models.LLMMatch) []int {
	keys := make([]int, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

// sortedInts 整型排序
func sortedInts(values []int) []int {
	sorted := append([]int{}, values...)
	sort.Ints(sorted)
	return sorted
}

// copyFloatMap map 拷贝
func copyFloatMap(m map[string]float64) map[string]float64 {
	merged := make(map[string]float64, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}
