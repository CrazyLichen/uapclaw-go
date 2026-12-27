package fingerprint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// QualityEvaluator 质量评估窄依赖（对齐 service.py:57 QualityEvaluationSuite Protocol）。
// 实现方为 16.9 evaluation.EvaluationSuite（经 suiteQualityEvaluator 适配窄接口）。
type QualityEvaluator interface {
	// Evaluate 评估单个指纹及其显式提供的 trace 用例与可选事件时间窗口
	Evaluate(ctx context.Context, fingerprint *models.CapabilityFingerprint, cases []models.EvaluationCase, window *evaluation.EvaluationWindow) (*models.QualityResult, error)
}

// suiteQualityEvaluator 16.9 EvaluationSuite → QualityEvaluator 窄接口适配。
// Python 侧 QualityEvaluationSuite.evaluate(fingerprint, cases=()) 调用 EvaluationSuite.evaluate
// 的可选 keyword 参数默认；Go 适配层显式传 nil 窗口与全量指标集。
type suiteQualityEvaluator struct {
	suite *evaluation.EvaluationSuite
}

// Evaluate 实现 QualityEvaluator
func (s *suiteQualityEvaluator) Evaluate(ctx context.Context, fingerprint *models.CapabilityFingerprint,
	cases []models.EvaluationCase, window *evaluation.EvaluationWindow) (*models.QualityResult, error) {
	return s.suite.Evaluate(ctx, fingerprint, cases, window, nil)
}

// CacheSignature 转发套件缓存签名（对齐 Python 直接持有 EvaluationSuite 的 cache_signature）
func (s *suiteQualityEvaluator) CacheSignature() string {
	signature := s.suite.CacheSignature()
	if signature == nil {
		return ""
	}
	return *signature
}

// fingerprintServiceDeps 构造依赖束
type FingerprintService struct {
	provider        interfaces.CapabilityProvider
	llm             interfaces.SymphonyLLM
	settings        *FingerprintSettings
	store           *FingerprintArtifactStore
	cache           *FingerprintCache
	extractor       *CapabilityFingerprintExtractor
	evaluation      QualityEvaluator
	buildLock       sync.Mutex
	locked          bool
	cancelRequested bool
	cancelMutex     sync.Mutex
}

// processLock 进程锁句柄（对齐 FileLock：flock 语义，进程崩溃由内核自动释放）
// 偏差修复 D-16-1-k：初版 O_EXCL 锁文件在进程被 kill 后残留锁死后续构建，
// 审查发现后改 syscall.Flock 对齐 Python filelock 行为（锁文件残留无害）。
type processLock struct {
	path string
	file *os.File
}

// extractionCacheQuery 抽取缓存查询键（对齐 _ExtractionCacheQuery）
type extractionCacheQuery struct {
	contentHash            string
	descriptorSignature    string
	normalizationSignature *string
	ioNameVocabulary       *IONameVocabulary
}

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 组件日志
const serviceLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────
// NewFingerprintService 构造（对齐 service.py:71 __init__）。
// evaluationSuite 为 nil 时构造默认 EvaluationSuite 注入（对齐 service.py:101 EvaluationSuite.default）。
func NewFingerprintService(capabilityProvider interfaces.CapabilityProvider, artifactRoot string,
	llm interfaces.SymphonyLLM, settings *FingerprintSettings, evaluationSuite QualityEvaluator,
	modelResponseObserver interfaces.ModelResponseObserver) (*FingerprintService, error) {
	if capabilityProvider == nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonyConfigError,
			exception.WithParam("reason", "capability provider is required"))
	}
	if settings == nil {
		settings = DefaultFingerprintSettings()
	}
	if evaluationSuite == nil {
		defaultSuite, err := evaluation.DefaultEvaluationSuite(llm, settings.EnableLLMEvaluation,
			settings.EvidenceTextLimit)
		if err != nil {
			return nil, err
		}
		evaluationSuite = &suiteQualityEvaluator{suite: defaultSuite}
	}
	store, err := NewFingerprintArtifactStore(artifactRoot)
	if err != nil {
		return nil, err
	}
	extractor, err := NewCapabilityFingerprintExtractor(settings, llm, modelResponseObserver)
	if err != nil {
		return nil, err
	}
	return &FingerprintService{
		provider:   capabilityProvider,
		llm:        llm,
		settings:   settings,
		store:      store,
		cache:      NewFingerprintCache(store.Root),
		extractor:  extractor,
		evaluation: evaluationSuite,
	}, nil
}

// IsBuilding 本实例是否正持有构建（对齐 service.py:98 is_building）
func (s *FingerprintService) IsBuilding() bool {
	s.cancelMutex.Lock()
	defer s.cancelMutex.Unlock()
	return s.locked
}

// Read 读取最近发布的产物（对齐 service.py:252 read）
func (s *FingerprintService) Read() (*models.FingerprintArtifact, error) {
	return s.store.Read()
}

// CancelBuild 请求协作式取消（对齐 service.py:256 cancel_build）
func (s *FingerprintService) CancelBuild() bool {
	s.cancelMutex.Lock()
	defer s.cancelMutex.Unlock()
	if !s.locked {
		return false
	}
	s.cancelRequested = true
	return true
}

// Build 构建并发布 fingerprint.json（对齐 service.py:104 build 主链，步骤一比一）。
// traces/progressCallback 可为 nil。
func (s *FingerprintService) Build(ctx context.Context, force bool, traces []models.EvaluationCase,
	window *evaluation.EvaluationWindow, progressCallback func(map[string]any)) (*models.FingerprintArtifact, error) {
	// 步骤 1：配置校验 + 并发守卫
	if err := s.validateConfiguration(); err != nil {
		return nil, err
	}
	s.cancelMutex.Lock()
	if s.locked {
		s.cancelMutex.Unlock()
		return nil, exception.BuildError(exception.StatusComponentSymphonyBuildStateInvalid,
			exception.WithParam("reason", "a fingerprint build is already running in this service"))
	}
	s.locked = true
	s.cancelRequested = false
	s.cancelMutex.Unlock()
	release := func() {
		s.cancelMutex.Lock()
		s.locked = false
		s.cancelMutex.Unlock()
	}
	defer release()
	startedAt := time.Now()
	// 步骤 2：目录 + 进程锁
	if err := os.MkdirAll(s.store.Root, 0o755); err != nil {
		release()
		return nil, exception.BuildError(exception.StatusComponentSymphonyArtifactWriteCallFailed,
			exception.WithParam("reason", fmt.Sprintf("%T", err)))
	}
	lockFile := filepath.Join(s.store.Root, ".fingerprint.lock")
	lockHandle, lockErr := acquireProcessLock(lockFile)
	if lockErr != nil {
		release()
		return nil, exception.BuildError(exception.StatusComponentSymphonyBuildStateInvalid,
			exception.WithParam("reason", "another fingerprint builder owns the artifact root"))
	}
	defer func() { _ = releaseProcessLock(lockHandle) }()

	// 步骤 3：清单加载 + 用例校验
	snapshot, descriptors, invErr := s.loadInventory(ctx)
	if invErr != nil {
		release()
		return nil, invErr
	}
	cases, caseErr := validateCases(traces)
	if caseErr != nil {
		release()
		return nil, caseErr
	}
	descriptorVocabulary := BuildIONameVocabulary(descriptors)
	baseSignature := s.cacheBaseSignature()
	restoredVocabulary := EmptyIONameVocabulary()
	cached := map[string]map[string]any{}
	if s.settings.CacheEnabled && baseSignature != nil {
		cacheSnapshot := s.cache.Load(*baseSignature)
		restoredVocabulary = cacheSnapshot.IONameVocabulary
		if !force {
			cached = cacheSnapshot.Entries
		}
	}
	ioNameVocabulary := descriptorVocabulary.Merge(restoredVocabulary)
	normalizationSignature := normalizationCacheSignature(baseSignature, ioNameVocabulary)
	// 步骤 4：抽取
	outcomes, reusedCount, descriptorSignatures, finalVocabulary, extractErr := s.extract(ctx,
		descriptors, cached, ioNameVocabulary, normalizationSignature, progressCallback)
	if extractErr != nil {
		release()
		return nil, extractErr
	}
	fingerprints := make([]*models.CapabilityFingerprint, 0, len(outcomes))
	for _, outcome := range outcomes {
		fingerprints = append(fingerprints, outcome.Fingerprint)
	}
	if err := s.raiseIfCancelled(); err != nil {
		release()
		return nil, err
	}
	// 步骤 5：质量评估
	evaluated := []*models.CapabilityFingerprint{}
	evaluationSignatures := map[string]any{}
	qualityReusedCount := 0
	suiteSignature := extensionSignaturePtr(s.evaluation)
	for _, fingerprint := range fingerprints {
		if err := s.raiseIfCancelled(); err != nil {
			release()
			return nil, err
		}
		capabilityCases := filterCases(cases, fingerprint)
		evaluationSignature := evaluationCacheSignature(s.settings.EvaluationProtocolVersion, suiteSignature, fingerprint, capabilityCases, window)
		evaluationSignatures[fingerprint.CapabilityID] = signatureAny(evaluationSignature)
		cachedEvaluated := cachedEvaluatedFingerprint(cached[fingerprint.CapabilityID], fingerprint, evaluationSignature)
		if cachedEvaluated != nil {
			evaluated = append(evaluated, cachedEvaluated)
			qualityReusedCount++
			continue
		}
		quality := s.evaluateFingerprint(ctx, fingerprint, capabilityCases, window)
		evaluated = append(evaluated, withQuality(fingerprint, quality))
	}
	if err := s.raiseIfCancelled(); err != nil {
		release()
		return nil, err
	}
	// 步骤 6：产物发布
	sorted := append([]*models.CapabilityFingerprint{}, evaluated...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.CapabilityType != b.CapabilityType {
			return a.CapabilityType < b.CapabilityType
		}
		return a.CapabilityID < b.CapabilityID
	})
	generatedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	artifact, artErr := models.NewFingerprintArtifact("1.0", generatedAt, snapshot, derefFingerprints(sorted))
	if artErr != nil {
		release()
		return nil, artErr
	}
	if err := s.store.Publish(artifact); err != nil {
		release()
		return nil, err
	}
	// 步骤 7：缓存回写
	outcomesByID := map[string]*ExtractionOutcome{}
	for _, outcome := range outcomes {
		outcomesByID[outcome.Fingerprint.CapabilityID] = outcome
	}
	normalizationSignature = normalizationCacheSignature(baseSignature, finalVocabulary)
	cacheEntries := map[string]map[string]any{}
	for i := range artifact.Fingerprints {
		item := &artifact.Fingerprints[i]
		extraction := outcomesByID[item.CapabilityID]
		if extraction == nil {
			continue
		}
		cacheEntries[item.CapabilityID] = buildCacheEntry(item, extraction, descriptorSignatures[item.CapabilityID],
			normalizationSignature, evaluationSignatures[item.CapabilityID], finalVocabulary)
	}
	if s.settings.CacheEnabled && baseSignature != nil {
		if err := s.cache.Publish(*baseSignature, cacheEntries, finalVocabulary); err != nil {
			logger.Warn(serviceLogComponent).
				Str("error_type", fmt.Sprintf("%T", err)).
				Msg("Symphony fingerprint cache publish failed")
		}
	}
	elapsedMS := time.Since(startedAt).Milliseconds()
	failureCount := 0
	for i := range artifact.Fingerprints {
		failureCount += len(artifact.Fingerprints[i].Failures)
	}
	logger.Info(serviceLogComponent).
		Str("schema", artifact.SchemaVersion).
		Str("snapshot", snapshot.SnapshotID).
		Int("capabilities", len(artifact.Fingerprints)).
		Int("reused", reusedCount).
		Int("quality_reused", qualityReusedCount).
		Int("failures", failureCount).
		Int64("elapsed_ms", elapsedMS).
		Msg("Symphony fingerprint build completed")
	return artifact, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadInventory 清单加载（对齐 _load_inventory：原子/双读一致性/唯一性/计数一致）
func (s *FingerprintService) loadInventory(ctx context.Context) (*models.SourceSnapshot, []*models.CapabilityDescriptor, error) {
	var snapshot, snapshotAfter *models.SourceSnapshot
	var rawDescriptors []*models.CapabilityDescriptor
	if atomicProvider, ok := s.provider.(interfaces.AtomicCapabilityProvider); ok {
		snap, descs, err := atomicProvider.InventorySnapshot(ctx)
		if err != nil {
			return nil, nil, providerFailedError(err)
		}
		if snap == nil {
			return nil, nil, inventoryBuildError("inventory_snapshot must return a two-item tuple")
		}
		snapshot, rawDescriptors = snap, descs
		snapshotAfter = snap
	} else {
		snap, err := s.provider.SourceSnapshot(ctx)
		if err != nil {
			return nil, nil, providerFailedError(err)
		}
		descs, err := s.provider.Capabilities(ctx)
		if err != nil {
			return nil, nil, providerFailedError(err)
		}
		snapAfter, err := s.provider.SourceSnapshot(ctx)
		if err != nil {
			return nil, nil, providerFailedError(err)
		}
		snapshot, rawDescriptors, snapshotAfter = snap, descs, snapAfter
	}
	if snapshot == nil {
		return nil, nil, inventoryBuildError("provider returned an invalid capability inventory")
	}
	descriptors := make([]*models.CapabilityDescriptor, 0, len(rawDescriptors))
	for _, item := range rawDescriptors {
		if item == nil {
			return nil, nil, inventoryBuildError("provider returned an invalid capability inventory")
		}
		descriptors = append(descriptors, canonicalDescriptor(item))
	}
	if snapshotStabilityPayload(snapshot) != snapshotStabilityPayload(snapshotAfter) {
		return nil, nil, inventoryBuildError("provider snapshot changed while the capability inventory was being read")
	}
	identities := map[string]bool{}
	for _, item := range descriptors {
		if identities[item.CapabilityID] {
			return nil, nil, inventoryBuildError("capability_id must be unique within a provider snapshot")
		}
		identities[item.CapabilityID] = true
	}
	if snapshot.CapabilityCount != nil && *snapshot.CapabilityCount != len(descriptors) {
		return nil, nil, inventoryBuildError("source snapshot capability_count does not match the inventory")
	}
	return snapshot, descriptors, nil
}

// extract 抽取编排（对齐 _extract：缓存复用 + 进度 + 最终词汇表调和）
func (s *FingerprintService) extract(ctx context.Context, descriptors []*models.CapabilityDescriptor,
	cached map[string]map[string]any, ioNameVocabulary *IONameVocabulary, normalizationSignature *string,
	progressCallback func(map[string]any)) ([]*ExtractionOutcome, int, map[string]string, *IONameVocabulary, error) {
	resolved := map[string]*ExtractionOutcome{}
	changed := []*models.CapabilityDescriptor{}
	descriptorSignatures := map[string]string{}
	reusedCount := 0
	for _, descriptor := range descriptors {
		contentHash := descriptor.ContentHash
		if contentHash == "" {
			contentHash = CapabilityContentHash(descriptor)
		}
		descriptorSignature := CapabilityContentHash(descriptor)
		descriptorSignatures[descriptor.CapabilityID] = descriptorSignature
		cachedOutcome := cachedExtraction(cached[descriptor.CapabilityID], descriptor,
			contentHash, descriptorSignature, normalizationSignature, ioNameVocabulary)
		if cachedOutcome == nil {
			updated := *descriptor
			updated.ContentHash = contentHash
			changed = append(changed, &updated)
		} else {
			resolved[descriptor.CapabilityID] = cachedOutcome
			reusedCount++
		}
	}
	total := len(changed)
	if total > 0 {
		emitExtractionProgress(progressCallback, 0, total, "")
	}
	completed := 0
	var progressMutex sync.Mutex
	outcomes := s.extractor.ExtractMany(changed, ioNameVocabulary, func() bool {
		s.cancelMutex.Lock()
		defer s.cancelMutex.Unlock()
		return s.cancelRequested
	}, func(outcome *ExtractionOutcome) {
		progressMutex.Lock()
		defer progressMutex.Unlock()
		if s.isCancelled() {
			return
		}
		completed++
		capabilityID := outcome.Fingerprint.CapabilityID
		emitExtractionProgress(progressCallback, completed, total, capabilityID)
	})
	if len(outcomes) != len(changed) {
		if err := s.raiseIfCancelled(); err != nil {
			return nil, 0, nil, nil, err
		}
		return nil, 0, nil, nil, exception.BuildError(exception.StatusComponentSymphonyBuildRuntimeError,
			exception.WithParam("reason", "fingerprint extraction did not return one result per changed capability"))
	}
	for _, outcome := range outcomes {
		resolved[outcome.Fingerprint.CapabilityID] = outcome
	}
	// 最终词汇表调和（对齐 merge(*(outcome.io_name_vocabulary ...))）
	otherVocabs := make([]*IONameVocabulary, 0, len(outcomes))
	for _, outcome := range outcomes {
		otherVocabs = append(otherVocabs, outcome.IONameVocabulary)
	}
	finalVocabulary := ioNameVocabulary.Merge(otherVocabs...)
	reconciled := map[string]*ExtractionOutcome{}
	for capabilityID, outcome := range resolved {
		renormalized, err := Renormalize(outcome, finalVocabulary)
		if err != nil {
			return nil, 0, nil, nil, err
		}
		reconciled[capabilityID] = renormalized
	}
	ordered := make([]*ExtractionOutcome, 0, len(descriptors))
	for _, item := range descriptors {
		ordered = append(ordered, reconciled[item.CapabilityID])
	}
	return ordered, reusedCount, descriptorSignatures, finalVocabulary, nil
}

// evaluateFingerprint 评估单指纹（套件失败/身份不一致 → 错误降级；对齐 build 评估段）
func (s *FingerprintService) evaluateFingerprint(ctx context.Context, fingerprint *models.CapabilityFingerprint,
	cases []models.EvaluationCase, window *evaluation.EvaluationWindow) *models.QualityResult {
	var quality *models.QualityResult
	raw, err := s.evaluation.Evaluate(ctx, fingerprint, cases, window)
	if err != nil {
		quality = evaluationErrorQuality(fingerprint, err, "")
	} else {
		// 对齐 QualityResult.model_validate(raw_quality)：JSON 往返校验
		validated, validateErr := validateSuiteQuality(raw)
		if validateErr != nil {
			quality = evaluationErrorQuality(fingerprint, validateErr, "")
		} else {
			quality = validated
		}
	}
	if quality.CapabilityID != fingerprint.CapabilityID || quality.CapabilityType != fingerprint.CapabilityType {
		quality = evaluationErrorQuality(fingerprint, nil, "QualityIdentityMismatch")
	}
	return quality
}

// validateSuiteQuality 套件结果直接校验（对齐 QualityResult.model_validate）。
// 经 models.NewQualityResult 校验指标身份与字段，保留 Details 数字原始类型（不经 JSON 往返）。
func validateSuiteQuality(raw *models.QualityResult) (*models.QualityResult, error) {
	if raw == nil {
		return nil, fmt.Errorf("evaluation suite returned nil quality result")
	}
	validated, err := models.NewQualityResult(raw.CapabilityID, raw.CapabilityType, raw.Score,
		raw.Metrics, raw.Confidence, raw.SampleCount, raw.EvaluatedAt, raw.Details)
	if err != nil {
		return nil, err
	}
	return validated, nil
}

// validateConfiguration 配置校验（对齐 _validate_configuration）
func (s *FingerprintService) validateConfiguration() error {
	settings := s.settings
	if settings.BatchSize < 1 || settings.MaxConcurrency < 1 || settings.EvidenceTextLimit < 1 {
		return configError("batch, concurrency, and evidence limits must be positive integers")
	}
	if settings.LLMMaxTokens != nil && *settings.LLMMaxTokens < 1 {
		return configError("llm_max_tokens must be a positive integer or None")
	}
	if settings.BodyLimit < 0 {
		return configError("body_limit must be a non-negative integer")
	}
	if settings.LLMTimeout != nil && (*settings.LLMTimeout <= 0 || isInfOrNaN(*settings.LLMTimeout)) {
		return configError("llm_timeout must be a positive finite number when configured")
	}
	if (settings.EnableLLMExtraction || settings.EnableLLMEvaluation) && s.llm == nil {
		return configError("an LLM is required by the enabled fingerprint settings")
	}
	if strings.TrimSpace(settings.ExtractionProtocolVersion) == "" || strings.TrimSpace(settings.EvaluationProtocolVersion) == "" {
		return configError("extraction and evaluation protocol versions must be non-empty strings")
	}
	return nil
}

// cacheBaseSignature 缓存基础签名（对齐 _cache_base_signature）
func (s *FingerprintService) cacheBaseSignature() *string {
	settingsSignature := s.settings.Signature()
	llmSignature := "disabled"
	if s.settings.EnableLLMExtraction {
		config := strings.TrimSpace(s.settings.ConfigurationSignature)
		if config == "" {
			config = extensionSignature(s.llm)
		}
		if config == "" {
			return nil
		}
		llmSignature = config
	}
	canonical, _ := json.Marshal(map[string]any{
		"settings_signature": settingsSignature,
		"llm_signature":      llmSignature,
	})
	sum := sha256.Sum256(canonical)
	out := hex.EncodeToString(sum[:])
	return &out
}

// isCancelled 取消态读取
func (s *FingerprintService) isCancelled() bool {
	s.cancelMutex.Lock()
	defer s.cancelMutex.Unlock()
	return s.cancelRequested
}

// raiseIfCancelled 取消检查（对齐 _raise_if_cancelled）
func (s *FingerprintService) raiseIfCancelled() error {
	if s.isCancelled() {
		return exception.BuildError(exception.StatusComponentSymphonyBuildInterrupted,
			exception.WithParam("reason", "fingerprint build was cancelled before publication"))
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// acquireProcessLock/releaseProcessLock 按 GOOS 拆分：lock_unix.go（flock）/ lock_windows.go（LockFileEx）

// providerFailedError 提供方失败（对齐 COMPONENT_SYMPHONY_BUILD_RUNTIME_ERROR 分支）
func providerFailedError(err error) error {
	return exception.BuildError(exception.StatusComponentSymphonyBuildRuntimeError,
		exception.WithParam("reason", fmt.Sprintf("capability provider failed (%T)", err)))
}

// inventoryBuildError 清单非法（build 期）
func inventoryBuildError(reason string) error {
	return exception.BuildError(exception.StatusComponentSymphonyInventoryInvalid,
		exception.WithParam("reason", reason))
}

// snapshotStabilityPayload 快照稳定载荷（对齐 _snapshot_stability_payload：排除 captured_at）
func snapshotStabilityPayload(snapshot *models.SourceSnapshot) string {
	data, _ := json.Marshal(snapshot)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	delete(m, "captured_at")
	out, _ := json.Marshal(m)
	return string(out)
}

// canonicalDescriptor 描述符规范化（对齐 _canonical_descriptor：类型别名归一）
func canonicalDescriptor(descriptor *models.CapabilityDescriptor) *models.CapabilityDescriptor {
	capabilityType := NormalizeCapabilityType(descriptor.CapabilityType, "skill")
	if capabilityType == descriptor.CapabilityType {
		return descriptor
	}
	updated := *descriptor
	updated.CapabilityType = capabilityType
	return &updated
}

// validateCases 用例校验（对齐 _validate_cases：类型归一）
func validateCases(rawCases []models.EvaluationCase) ([]models.EvaluationCase, error) {
	cases := make([]models.EvaluationCase, 0, len(rawCases))
	for _, item := range rawCases {
		normalizedType := NormalizeCapabilityType(item.CapabilityType, "skill")
		item.CapabilityType = normalizedType
		cases = append(cases, item)
	}
	return cases, nil
}

// normalizationCacheSignature 归一化缓存签名（对齐 _normalization_cache_signature）
func normalizationCacheSignature(baseSignature *string, vocabulary *IONameVocabulary) *string {
	if baseSignature == nil {
		return nil
	}
	canonical, _ := json.Marshal(map[string]any{
		"base_signature":             *baseSignature,
		"io_name_vocabulary_version": vocabulary.Version,
		"io_name_vocabulary_hash":    vocabulary.ContentHash,
	})
	sum := sha256.Sum256(canonical)
	out := hex.EncodeToString(sum[:])
	return &out
}

// emitExtractionProgress 进度回调（对齐 _emit_extraction_progress：异常仅告警）
func emitExtractionProgress(callback func(map[string]any), current, total int, capabilityID string) {
	if callback == nil {
		return
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warn(serviceLogComponent).
					Str("error_type", fmt.Sprintf("%T", r)).
					Msg("Symphony fingerprint progress callback failed")
			}
		}()
		event := map[string]any{
			"event":   "fingerprint.extract.progress",
			"current": current,
			"total":   total,
		}
		if capabilityID != "" {
			event["capability_id"] = capabilityID
		}
		callback(event)
	}()
}

// cachedExtraction 缓存命中（对齐 _cached_extraction 逐条校验）
func cachedExtraction(entry map[string]any, descriptor *models.CapabilityDescriptor,
	contentHash, descriptorSignature string, normalizationSignature *string,
	vocabulary *IONameVocabulary) *ExtractionOutcome {
	if entry == nil || valueString(entry["content_hash"]) != contentHash {
		return nil
	}
	if valueString(entry["descriptor_signature"]) != descriptorSignature {
		return nil
	}
	if normalizationSignature == nil {
		return nil
	}
	if valueString(entry["normalization_signature"]) != *normalizationSignature {
		return nil
	}
	fpData, err := json.Marshal(entry["fingerprint"])
	if err != nil {
		return nil
	}
	fingerprint := &models.CapabilityFingerprint{}
	if err := json.Unmarshal(fpData, fingerprint); err != nil {
		return nil
	}
	if fingerprint.CapabilityID != descriptor.CapabilityID {
		return nil
	}
	if fingerprint.CapabilityType != NormalizeCapabilityType(descriptor.CapabilityType, "skill") {
		return nil
	}
	if fingerprint.Quality != nil {
		return nil
	}
	normalization, ok := entry["normalization"].(map[string]any)
	if !ok {
		return nil
	}
	if valueString(normalization["io_name_vocabulary_version"]) != vocabulary.Version {
		return nil
	}
	if valueString(normalization["io_name_vocabulary_hash"]) != vocabulary.ContentHash {
		return nil
	}
	rawDecisions, ok1 := normalization["decisions"].([]any)
	rawIssues, ok2 := normalization["issues"].([]any)
	if !ok1 || !ok2 {
		return nil
	}
	if _, hasInputs := normalization["inputs"]; !hasInputs {
		return nil
	}
	if _, hasOutputs := normalization["outputs"]; !hasOutputs {
		return nil
	}
	decisions := []models.NormalizationDecision{}
	for _, raw := range rawDecisions {
		data, _ := json.Marshal(raw)
		decision := &models.NormalizationDecision{}
		if err := json.Unmarshal(data, decision); err != nil {
			return nil
		}
		decisions = append(decisions, *decision)
	}
	issues := []models.NormalizationIssue{}
	for _, raw := range rawIssues {
		data, _ := json.Marshal(raw)
		issue := &models.NormalizationIssue{}
		if err := json.Unmarshal(data, issue); err != nil {
			return nil
		}
		issues = append(issues, *issue)
	}
	return &ExtractionOutcome{
		Fingerprint:            fingerprint,
		IONameVocabulary:       vocabulary,
		NormalizationDecisions: decisions,
		NormalizationIssues:    issues,
		NormalizationInputs:    normalization["inputs"],
		NormalizationOutputs:   normalization["outputs"],
	}
}

// isInfOrNaN 非有限判定
func isInfOrNaN(value float64) bool {
	return value != value || value > 1.7976931348623157e308 || value < -1.7976931348623157e308
}

// countSkippedMetrics 跳过指标计数（对齐 _count_skipped_metrics）
func countSkippedMetrics(fingerprints []*models.CapabilityFingerprint) int {
	skipped := 0
	for _, fingerprint := range fingerprints {
		if fingerprint.Quality == nil {
			continue
		}
		for i := range fingerprint.Quality.Metrics {
			if fingerprint.Quality.Metrics[i].Status == models.MetricStatusNotApplicable {
				skipped++
			}
		}
	}
	return skipped
}

// cachedEvaluatedFingerprint 评估缓存命中（对齐 _cached_evaluated_fingerprint）
func cachedEvaluatedFingerprint(entry map[string]any, fingerprint *models.CapabilityFingerprint,
	evaluationSignature *string) *models.CapabilityFingerprint {
	if evaluationSignature == nil || entry == nil {
		return nil
	}
	if valueString(entry["content_hash"]) != fingerprint.ContentHash {
		return nil
	}
	if valueString(entry["evaluation_signature"]) != *evaluationSignature {
		return nil
	}
	data, err := json.Marshal(entry["evaluated_fingerprint"])
	if err != nil {
		return nil
	}
	evaluated := &models.CapabilityFingerprint{}
	if err := json.Unmarshal(data, evaluated); err != nil {
		return nil
	}
	if evaluated.Quality == nil {
		return nil
	}
	if evaluated.CapabilityID != fingerprint.CapabilityID ||
		evaluated.CapabilityType != fingerprint.CapabilityType ||
		evaluated.ContentHash != fingerprint.ContentHash {
		return nil
	}
	return evaluated
}

// evaluationCacheSignature 评估缓存签名（对齐 _evaluation_cache_signature）
func evaluationCacheSignature(protocol string, suiteSignature *string,
	fingerprint *models.CapabilityFingerprint, cases []models.EvaluationCase, window *evaluation.EvaluationWindow) *string {
	if suiteSignature == nil {
		return nil
	}
	fpData, _ := json.Marshal(fingerprint)
	var fpMap any
	_ = json.Unmarshal(fpData, &fpMap)
	casesList := make([]any, 0, len(cases))
	for i := range cases {
		caseData, _ := json.Marshal(cases[i])
		var caseMap any
		_ = json.Unmarshal(caseData, &caseMap)
		casesList = append(casesList, caseMap)
	}
	payload := map[string]any{
		"protocol":        protocol,
		"suite_signature": *suiteSignature,
		"fingerprint":     fpMap,
		"cases":           casesList,
	}
	if window != nil {
		payload["window"] = window.Payload()
	}
	canonical, _ := json.Marshal(payload)
	sum := sha256.Sum256(canonical)
	out := hex.EncodeToString(sum[:])
	return &out
}

// signatureAny 签名转 any 存储（nil→nil）
func signatureAny(signature *string) any {
	if signature == nil {
		return nil
	}
	return *signature
}

// filterCases 按指纹过滤用例（对齐 _case_references）
func filterCases(cases []models.EvaluationCase, fingerprint *models.CapabilityFingerprint) []models.EvaluationCase {
	out := []models.EvaluationCase{}
	identityID := fingerprint.CapabilityID
	identityType := NormalizeCapabilityType(fingerprint.CapabilityType, "skill")
	for _, caseItem := range cases {
		if caseItem.CapabilityID == identityID && NormalizeCapabilityType(caseItem.CapabilityType, "skill") == identityType {
			out = append(out, caseItem)
			continue
		}
		if models.MessageReferencesFingerprint(caseItem.Message, models.FingerprintIdentity{
			CapabilityID: fingerprint.CapabilityID, Name: fingerprint.Name,
		}) {
			out = append(out, caseItem)
		}
	}
	return out
}

// withQuality 质量合入指纹（对齐 _with_quality：证据/失败/建议去重合并）
func withQuality(fingerprint *models.CapabilityFingerprint, quality *models.QualityResult) *models.CapabilityFingerprint {
	metrics := quality.Metrics
	evidence := append([]models.EvidenceRef{}, fingerprint.Evidence...)
	failures := append([]models.FailureReason{}, fingerprint.Failures...)
	suggestions := append([]models.ImprovementSuggestion{}, fingerprint.Suggestions...)
	for i := range metrics {
		evidence = append(evidence, metrics[i].Evidence...)
		failures = append(failures, metrics[i].Failures...)
		suggestions = append(suggestions, metrics[i].Suggestions...)
	}
	evidence = uniqueEvidence(evidence)
	failures = uniqueFailures(failures)
	suggestions = uniqueSuggestions(suggestions)
	fingerprint.Quality = quality
	fingerprint.Evidence = evidence
	fingerprint.Failures = failures
	fingerprint.Suggestions = suggestions
	return fingerprint
}

// evaluationErrorQuality 评估错误降级（对齐 _evaluation_error_quality）
func evaluationErrorQuality(fingerprint *models.CapabilityFingerprint, exc error, errorType string) *models.QualityResult {
	failureType := errorType
	if failureType == "" {
		if exc != nil {
			failureType = fmt.Sprintf("%T", exc)
		} else {
			failureType = "UnknownEvaluationError"
		}
	}
	evidence, _ := models.NewEvidenceRef("evaluation_error",
		fmt.Sprintf("capability:%s", fingerprint.CapabilityID),
		"The evaluation suite failed without exposing trace payloads.", nil)
	failure := models.FailureReason{
		Code: "EVALUATION_SUITE_FAILED", Message: "Capability evaluation failed.",
		Severity: models.FailureSeverityError,
		Evidence: []models.EvidenceRef{*evidence},
		Details:  map[string]any{"exception_type": failureType},
	}
	suggestion := models.ImprovementSuggestion{
		Code: "CHECK_EVALUATION_SUITE", Message: "Check registered evaluators and retry the fingerprint build.",
		Priority: models.SuggestionPriorityMedium, RelatedFailures: []string{failure.Code},
	}
	metric, _ := models.NewMetricResult("evaluation_suite", fingerprint.CapabilityID, fingerprint.CapabilityType,
		nil, models.MetricStatusError, "Capability evaluation failed.", nil,
		[]models.EvidenceRef{*evidence}, []models.FailureReason{failure}, []models.ImprovementSuggestion{suggestion}, "")
	quality, err := models.NewQualityResult(fingerprint.CapabilityID, fingerprint.CapabilityType,
		nil, []models.MetricResult{*metric}, "", 0, "", nil)
	if err != nil {
		panic(err)
	}
	return quality
}

// uniqueEvidence 证据去重（对齐 _unique_models：内容 JSON 键去重）
func uniqueEvidence(values []models.EvidenceRef) []models.EvidenceRef {
	out := []models.EvidenceRef{}
	seen := map[string]bool{}
	for _, value := range values {
		data, _ := json.Marshal(value)
		key := string(data)
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	return out
}

// uniqueFailures 失败去重
func uniqueFailures(values []models.FailureReason) []models.FailureReason {
	out := []models.FailureReason{}
	seen := map[string]bool{}
	for _, value := range values {
		data, _ := json.Marshal(value)
		key := string(data)
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	return out
}

// uniqueSuggestions 建议去重
func uniqueSuggestions(values []models.ImprovementSuggestion) []models.ImprovementSuggestion {
	out := []models.ImprovementSuggestion{}
	seen := map[string]bool{}
	for _, value := range values {
		data, _ := json.Marshal(value)
		key := string(data)
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	return out
}

// buildCacheEntry 缓存条目组装（对齐 build 段 cache_entries）
func buildCacheEntry(item *models.CapabilityFingerprint, extraction *ExtractionOutcome,
	descriptorSignature string, normalizationSignature *string, evaluationSignature any,
	vocabulary *IONameVocabulary) map[string]any {
	fpData, _ := json.Marshal(item)
	var fingerprintMap map[string]any
	_ = json.Unmarshal(fpData, &fingerprintMap)
	evaluatedData, _ := json.Marshal(item)
	var evaluatedMap map[string]any
	_ = json.Unmarshal(evaluatedData, &evaluatedMap)
	decisions := make([]any, 0, len(extraction.NormalizationDecisions))
	for i := range extraction.NormalizationDecisions {
		data, _ := json.Marshal(extraction.NormalizationDecisions[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		decisions = append(decisions, m)
	}
	issues := make([]any, 0, len(extraction.NormalizationIssues))
	for i := range extraction.NormalizationIssues {
		data, _ := json.Marshal(extraction.NormalizationIssues[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		issues = append(issues, m)
	}
	normSig := ""
	if normalizationSignature != nil {
		normSig = *normalizationSignature
	}
	return map[string]any{
		"content_hash":            item.ContentHash,
		"descriptor_signature":    descriptorSignature,
		"normalization_signature": normSig,
		"fingerprint":             fingerprintMap,
		"evaluated_fingerprint":   evaluatedMap,
		"evaluation_signature":    evaluationSignature,
		"normalization": map[string]any{
			"decisions":                  decisions,
			"issues":                     issues,
			"io_name_vocabulary_version": vocabulary.Version,
			"io_name_vocabulary_hash":    vocabulary.ContentHash,
			"inputs":                     extraction.NormalizationInputs,
			"outputs":                    extraction.NormalizationOutputs,
		},
	}
}

// extensionSignature 扩展签名（对齐 _extension_signature：CacheSignature() 协议）
func extensionSignature(extension any) string {
	if extension == nil {
		return ""
	}
	type signatureProvider interface {
		CacheSignature() string
	}
	if provider, ok := extension.(signatureProvider); ok {
		value := provider.CacheSignature()
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// extensionSignaturePtr 签名指针化（None→nil）
func extensionSignaturePtr(extension any) *string {
	value := extensionSignature(extension)
	if value == "" {
		return nil
	}
	return &value
}

// derefFingerprints 指针切片转换
func derefFingerprints(items []*models.CapabilityFingerprint) []models.CapabilityFingerprint {
	out := make([]models.CapabilityFingerprint, 0, len(items))
	for _, item := range items {
		if item != nil {
			out = append(out, *item)
		}
	}
	return out
}
