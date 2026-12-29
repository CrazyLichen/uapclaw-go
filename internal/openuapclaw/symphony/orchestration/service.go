// 能力图谱生命周期的公开构建/变更/在线计划服务。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/service.py（一比一）。
// plan 方法保持 D-16-2-c 转发（⤴️16.6）。
package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	matcher "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph/matcher"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// logComponent 编排包日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// ServiceParams OrchestrationService 构造参数（对齐 service.py:57 __init__ kwargs 显式化）。
type ServiceParams struct {
	// GraphArtifactRoot 工件根目录
	GraphArtifactRoot string
	// CapabilityProvider 能力提供方（对齐 CapabilityProvider | Sequence | Callable 联合）
	CapabilityProvider any
	// Model 语义模型（nil 时构建/计划报错；对齐 Python model: Model 具体类型）
	Model *corellm.Model
	// ModelResponseObserver 响应观察者
	ModelResponseObserver interfacesModelResponseObserver
	// Config 编排配置
	Config *OrchestrationConfig
	// SourceSnapshot 静态快照（map 或 func(capabilities) map 双形态）
	SourceSnapshot any
	// GraphConfig 图谱配置
	GraphConfig map[string]any
	// PrepareArtifact 发布前钩子
	PrepareArtifact PrepareArtifactHook
	// FingerprintService 指纹服务（nil 时走 provider 裸加载）
	FingerprintService FingerprintServiceLike
}

// FingerprintServiceLike 指纹服务最小消费面（真身 = 16.1 shared/fingerprint.FingerprintService）。
type FingerprintServiceLike interface {
	// Build 构建指纹工件（force 透传）
	Build(ctx context.Context, force bool) (FingerprintArtifactLike, error)
}

// FingerprintArtifactLike 指纹工件最小消费面。
type FingerprintArtifactLike interface {
	// Fingerprints 归一化指纹列表
	Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint)
	// SourceSnapshot 源快照
	SourceSnapshot() *models.SourceSnapshot
}

// OrchestrationService 能力图谱生命周期与在线计划真身（对齐 service.py:56 OrchestrationService）。
type OrchestrationService struct {
	// graphArtifactRoot 工件根目录
	graphArtifactRoot string
	// capabilityProvider 能力提供方
	capabilityProvider any
	// model 语义模型
	model *symphonyLLM
	// modelResponseObserver 观察者
	modelResponseObserver interfacesModelResponseObserver
	// config 编排配置
	config *OrchestrationConfig
	// staticSourceSnapshot 静态快照（Python self.source_snapshot）
	staticSourceSnapshot any
	// graphConfig 图谱配置
	graphConfig map[string]any
	// prepareArtifact 发布前钩子
	prepareArtifact PrepareArtifactHook
	// fingerprintService 指纹服务
	fingerprintService FingerprintServiceLike
	// store 工件存储
	store *artifactstore.GraphArtifactStore
	// mutationJournal 变更台账
	mutationJournal *MutationJournal
	// writeLock 写锁（与 16.2 Coordinator 共享同一实例）
	writeLock *sync.Mutex
	// buildMu 构建单飞状态守卫
	buildMu sync.Mutex
	// building 单飞标记（对齐 _build_task）
	building bool
	// cancelCurrent 当前构建取消函数
	cancelCurrent context.CancelFunc
}

// buildProgressDispatcher 单 worker 序列化派发器。
type buildProgressDispatcher struct {
	callback ProgressCallback
	queue    chan queuedBuildProgress
	done     chan struct{}
	workerWG sync.WaitGroup
	mu       sync.Mutex
	workerOn bool
}

// queuedBuildProgress 队列条目（对齐 _QueuedBuildProgress）。
type queuedBuildProgress struct {
	item       OrchestrationProgress
	completion chan error
}

// shortCircuitResult 快短路结果哨兵（Build 内部控制流用）。
type shortCircuitResult struct {
	result *artifactstore.GraphBuildResult
}

// Error 返回短路错误标记文本（实现 error 接口）。
func (e shortCircuitResult) Error() string { return "short-circuit" }

// matcherResolverAdapter OntologyMatcher → graph.RelationResolver 适配。
type matcherResolverAdapter struct{ inner *matcher.OntologyMatcher }

// Match 委托内部匹配器执行候选匹配。
func (a matcherResolverAdapter) Match(ctx context.Context, registry *graph.SkillRegistry, candidates []*graph.RelationCandidate) ([]*graph.LLMMatch, error) {
	return a.inner.Match(ctx, registry, candidates)
}

// ManifestMetadata 返回匹配器的清单元数据。
func (a matcherResolverAdapter) ManifestMetadata() (map[string]any, error) {
	return a.inner.ManifestMetadata()
}

// ResolverThresholds 返回解析器使用的阈值配置。
func (a matcherResolverAdapter) ResolverThresholds() map[string]float64 {
	return a.inner.ResolverThresholds()
}

// ResolverDiagnostics 返回解析器诊断信息。
func (a matcherResolverAdapter) ResolverDiagnostics() []graph.GraphDiagnostic {
	return a.inner.ResolverDiagnostics()
}

// ──────────────────────────── 枚举 ────────────────────────────
// interfacesModelResponseObserver 观察者别名
type interfacesModelResponseObserver = interfaces.ModelResponseObserver

// symphonyLLM 语义模型（对齐 Python Model 具体类型；适配器已取消——16.3 审查拍板）
type symphonyLLM = corellm.Model

// ──────────────────────────── 导出函数 ────────────────────────────
// NewOrchestrationService 构造（对齐 service.py:57 __init__，步骤顺序不变）。
func NewOrchestrationService(params ServiceParams) (*OrchestrationService, error) {
	config := params.Config
	if config == nil {
		defaultConfig, err := DefaultOrchestrationConfig()
		if err != nil {
			return nil, err
		}
		config = defaultConfig
	}
	graphConfig := params.GraphConfig
	if graphConfig == nil {
		graphConfig = map[string]any{}
	}
	store := artifactstore.NewGraphArtifactStore(params.GraphArtifactRoot)
	var model *symphonyLLM
	if params.Model != nil {
		model = params.Model
	}
	return &OrchestrationService{
		graphArtifactRoot:     params.GraphArtifactRoot,
		capabilityProvider:    params.CapabilityProvider,
		model:                 model,
		modelResponseObserver: params.ModelResponseObserver,
		config:                config,
		staticSourceSnapshot:  params.SourceSnapshot,
		graphConfig:           graphConfig,
		prepareArtifact:       params.PrepareArtifact,
		fingerprintService:    params.FingerprintService,
		store:                 store,
		mutationJournal:       NewMutationJournal(store),
		writeLock:             &sync.Mutex{},
	}, nil
}

// Status 工件状态（对齐 service.py:115 status；expected_snapshot nil 时同步刷新）。
func (s *OrchestrationService) Status(expectedSnapshot map[string]any, building bool) (*artifactstore.GraphArtifactStatus, error) {
	if expectedSnapshot == nil {
		capabilities, err := s.SyncCapabilities()
		if err != nil {
			return nil, err
		}
		identity, err := s.matcherIdentity()
		if err != nil {
			return nil, err
		}
		snapshot, err := s.sourceSnapshot(capabilities, identity, nil)
		if err != nil {
			return nil, err
		}
		expectedSnapshot = snapshot
	} else {
		// 对齐 service.py:119-120 else 分支：expected 与当前 matcher 身份合并
		// 后再判定（构建产物 source_snapshot 恒含 symphony_graph_build 身份键）。
		identity, err := s.matcherIdentity()
		if err != nil {
			return nil, err
		}
		merged, err := s.mergeBuildIdentity(expectedSnapshot, identity)
		if err != nil {
			return nil, err
		}
		expectedSnapshot = merged
	}
	return s.store.Status(expectedSnapshot, building)
}

// Read 读取当前或指定版本（对齐 service.py:126 read）。
func (s *OrchestrationService) Read(version string) (CapabilityGraph, error) {
	payload, err := s.store.Read(version)
	if err != nil {
		return nil, err
	}
	return CapabilityGraph(payload), nil
}

// Build 全量/增量构建发布（对齐 service.py:129 build，步骤顺序不变）。
func (s *OrchestrationService) Build(ctx context.Context, force bool, progress, progressCallback ProgressCallback, prepareArtifact PrepareArtifactHook) (*artifactstore.GraphBuildResult, error) {
	callback := resolveProgressCallback(progress, progressCallback)
	dispatcher := newBuildProgressDispatcher(callback)
	// 单飞互斥（对齐 _build_task 判定）
	s.buildMu.Lock()
	if s.building {
		s.buildMu.Unlock()
		return nil, fmt.Errorf("A Symphony graph build is already running.")
	}
	s.building = true
	ctx, cancel := context.WithCancel(ctx)
	s.cancelCurrent = cancel
	s.buildMu.Unlock()
	release := func() {
		s.buildMu.Lock()
		s.building = false
		s.cancelCurrent = nil
		s.buildMu.Unlock()
		cancel()
	}

	defer release()
	if err := func() error {
		s.writeLock.Lock()
		defer s.writeLock.Unlock()
		if s.model == nil {
			return fmt.Errorf("Graph build requires a model for internal ontology matching.")
		}
		expectedVersion, err := s.store.CurrentVersion()
		if err != nil && !os.IsNotExist(underlyingFileNotFound(err)) {
			return err
		}
		capabilities, providerSnapshot, _, err := s.loadInventory(ctx, force)
		if err != nil {
			return err
		}
		matcherInst, err := s.createMatcher(ctx, capabilities, force)
		if err != nil {
			return err
		}
		identity, err := matcherInst.IdentityMetadata()
		if err != nil {
			return err
		}
		snapshot, err := s.sourceSnapshot(capabilities, identity, providerSnapshot)
		if err != nil {
			return err
		}
		if !force {
			existing, readErr := s.store.Read("")
			if readErr == nil && canonicalJSONEqual(existing["source_snapshot"], snapshot) {
				status, statusErr := s.store.Status(nil, false)
				if statusErr != nil {
					return statusErr
				}
				return shortCircuitResult{
					result: &artifactstore.GraphBuildResult{
						Version:     status.Version,
						GraphPath:   filepath.Join(s.graphArtifactRoot, "versions", status.Version, "graph.json"),
						GeneratedAt: status.GeneratedAt,
					},
				}
			}
		}
		dispatcher.start()
		if err := dispatcher.emit(ctx, "build_started", map[string]any{"capability_count": len(capabilities)}); err != nil {
			return err
		}
		payload, _, err := s.constructGraphPayload(ctx, capabilities, matcherInst, snapshot, providerSnapshot, dispatcher)
		if err != nil {
			return err
		}
		version, err := versionID(stringOrEmptyValue(payload["generated_at"]), snapshot)
		if err != nil {
			return err
		}
		staged, err := s.store.Stage(payload, version, false)
		if err != nil {
			return err
		}
		hook := prepareArtifact
		if hook == nil {
			hook = s.prepareArtifact
		}
		if err := RunPrepareArtifact(hook, filepath.Dir(staged.GraphPath)); err != nil {
			return err
		}
		published, err := s.store.ActivateIfCurrent(staged, expectedVersion)
		if err != nil {
			return err
		}
		if emitErr := dispatcher.emit(ctx, "build_published", map[string]any{"version": published.Version}); emitErr != nil {
			// 对齐 Python except asyncio.CancelledError: await dispatcher.close()
			_ = dispatcher.close(ctx)
			return shortCircuitResult{result: published}
		}
		if err := dispatcher.close(ctx); err != nil {
			return err
		}
		return shortCircuitResult{result: published}
	}(); err != nil {
		var sc shortCircuitResult
		if asShortCircuit(err, &sc) {
			return sc.result, nil
		}
		// 取消路径（对齐 except asyncio.CancelledError）
		if ctx.Err() != nil {
			_ = dispatcher.cancel(ctx)
			_ = dispatcher.deliver(ctx, "build_cancelled", nil)
			return nil, err
		}
		// 其他异常（对齐 except Exception）
		_ = dispatcher.drain(ctx)
		_ = dispatcher.emit(ctx, "build_failed", map[string]any{"error": err.Error()})
		_ = dispatcher.close(ctx)
		logger.Error(logComponent).Err(err).Msg("Symphony graph build failed.")
		return nil, err
	}
	return nil, fmt.Errorf("unreachable")
}

// ApplySkillGraphMutation 应用同质变更批（对齐 service.py:204）。
func (s *OrchestrationService) ApplySkillGraphMutation(ctx context.Context, operation MutationOperation, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	coordinator := NewGraphMutationCoordinator(
		s.store,
		s.mutationJournal,
		s.writeLock,
		s.model != nil,
		s.inventoryLoaderForCoordinator(),
		s.matcherFactoryForCoordinator(),
		s.snapshotFactoryForCoordinator(),
		s.payloadBuilderForCoordinator(),
		s.prepareArtifact,
	)
	return coordinator.Mutate(ctx, operation, changedSkillIDs, requestID, sourceRevision)
}

// CancelBuild 取消进行中的构建（对齐 service.py:232 cancel_build）。
func (s *OrchestrationService) CancelBuild(ctx context.Context) (*artifactstore.GraphArtifactStatus, error) {
	s.buildMu.Lock()
	building := s.building
	if building && s.cancelCurrent != nil {
		s.cancelCurrent()
	}
	s.buildMu.Unlock()
	return s.store.Status(nil, building && !s.buildDone())
}

// Plan 在线编排真身见 service_plan.go（对齐 service.py:238 plan；D-16-2-c 已回收）。

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadInventory 库存加载（对齐 service.py:479 _load_inventory）。
func (s *OrchestrationService) loadInventory(ctx context.Context, forceFingerprint bool) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
	if s.fingerprintService != nil {
		artifact, err := s.fingerprintService.Build(ctx, forceFingerprint)
		if err != nil {
			return nil, nil, nil, err
		}
		fps, capabilityFps := artifact.Fingerprints()
		return fps, artifact.SourceSnapshot(), capabilityFps, nil
	}
	currentVersion, _ := s.store.CurrentVersion()
	return LoadInventory(s.capabilityProvider, false, currentVersion)
}

// SyncCapabilities 同步库存（对齐 service.py:494 _sync_capabilities）。
func (s *OrchestrationService) SyncCapabilities() ([]*fingerprint.Fingerprint, error) {
	return LoadSyncInventory(s.capabilityProvider)
}

// sourceSnapshot 构建快照（对齐 service.py:499 _source_snapshot，分支顺序逐字）。
func (s *OrchestrationService) sourceSnapshot(capabilities []*fingerprint.Fingerprint, matcherIdentity map[string]any, providerSnapshot *models.SourceSnapshot) (map[string]any, error) {
	var base map[string]any
	if providerSnapshot != nil {
		supplemental := map[string]any{}
		providerDict := sourceSnapshotToDict(providerSnapshot)
		if s.staticSourceSnapshot != nil {
			switch typed := s.staticSourceSnapshot.(type) {
			case func([]*fingerprint.Fingerprint) map[string]any:
				supplemental = typed(capabilities)
			case map[string]any:
				supplemental = copyStringMap(typed)
			}
		}
		base = mergeStringMaps(supplemental, providerDict)
	} else if callableSnapshot, ok := s.staticSourceSnapshot.(func([]*fingerprint.Fingerprint) map[string]any); ok {
		base = callableSnapshot(capabilities)
	} else if staticSnapshot, ok := s.staticSourceSnapshot.(map[string]any); ok {
		base = copyStringMap(staticSnapshot)
	} else {
		// fallback：canonical 排序 JSON sha256（对齐 json.dumps sort_keys 分支）
		type capabilityIdentity struct {
			id   string
			dict map[string]any
		}
		identities := make([]capabilityIdentity, 0, len(capabilities))
		for _, item := range capabilities {
			identities = append(identities, capabilityIdentity{item.ID, item.ToInternalDict()})
		}
		sort.Slice(identities, func(i, j int) bool { return identities[i].id < identities[j].id })
		dicts := make([]any, 0, len(identities))
		for _, item := range identities {
			dicts = append(dicts, item.dict)
		}
		serialized, err := json.Marshal(dicts)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(serialized)
		base = map[string]any{
			"capability_count": len(capabilities),
			"sha256":           hex.EncodeToString(sum[:]),
		}
	}
	return s.mergeBuildIdentity(base, matcherIdentity)
}

// mergeBuildIdentity 合并构建身份（对齐 service.py:554 _merge_build_identity）。
func (s *OrchestrationService) mergeBuildIdentity(snapshot, matcherIdentity map[string]any) (map[string]any, error) {
	normalized, err := normalizedGraphConfig(s.graphConfig)
	if err != nil {
		return nil, err
	}
	candidateGeneration := map[string]any{
		"max_candidates_per_skill_relation": normalized["max_candidates_per_skill_relation"],
		"max_port_mappings_per_candidate":   normalized["max_port_mappings_per_candidate"],
		"max_exact_io_pair_fanout":          normalized["max_exact_io_pair_fanout"],
	}
	merged := copyStringMap(snapshot)
	merged["symphony_graph_build"] = map[string]any{
		"matcher":              matcherIdentity,
		"candidate_generation": candidateGeneration,
	}
	return SanitizeMatcherMetadataPublic(merged), nil
}

// matcherIdentity matcher 身份（对齐 service.py:577 _matcher_identity，model nil 分支逐字）。
func (s *OrchestrationService) matcherIdentity() (map[string]any, error) {
	if s.model == nil {
		normalized, err := normalizedGraphConfig(s.graphConfig)
		if err != nil {
			return nil, err
		}
		requireConsensus, err := graphBool(s.graphConfig, "require_consensus", true)
		if err != nil {
			return nil, err
		}
		consensusRuns := 1
		if requireConsensus {
			consensusRuns = 2
		}
		batchSize, err := positiveGraphInt(s.graphConfig, "batch_size", 12)
		if err != nil {
			return nil, err
		}
		maxWorkers, err := graphWorkers(s.graphConfig)
		if err != nil {
			return nil, err
		}
		identity := map[string]any{
			"matcher_version":             matcher.MatcherVersion,
			"prompt_version":              matcher.DefaultPromptVersion,
			"match_schema_version":        matcher.MatchSchemaVersion,
			"cache_record_schema_version": matcher.CacheRecordSchema,
			"cache_index_schema_version":  matcher.CacheIndexSchema,
			"graph_config":                normalized,
			"batch_size":                  batchSize,
			"max_workers":                 maxWorkers,
			"require_consensus":           requireConsensus,
			"consensus_runs":              consensusRuns,
			"thresholds":                  map[string]any{"can_feed": s.config.MinEdgeConfidence},
		}
		// 从已发布工件合并存储身份（对齐 try: self._store.read() except FileNotFoundError）
		existing, readErr := s.store.Read("")
		if readErr == nil {
			sourceSnapshot, _ := existing["source_snapshot"].(map[string]any)
			if sourceSnapshot != nil {
				buildIdentity, _ := sourceSnapshot["symphony_graph_build"].(map[string]any)
				if buildIdentity != nil {
					storedIdentity, _ := buildIdentity["matcher"].(map[string]any)
					for key, value := range storedIdentity {
						if _, exists := identity[key]; !exists {
							identity[key] = value
						}
					}
				}
			}
		}
		// identity.update(current_identity) 后 setdefault 三键
		if _, ok := identity["model"]; !ok {
			identity["model"] = nil
		}
		if _, ok := identity["backend"]; !ok {
			identity["backend"] = nil
		}
		if _, ok := identity["temperature"]; !ok {
			identity["temperature"] = nil
		}
		return identity, nil
	}
	// 有模型：构造 matcher 取身份（对齐 _create_matcher([], force=True).identity_metadata()）
	matcherInst, err := s.createMatcher(context.Background(), nil, true)
	if err != nil {
		return nil, err
	}
	return matcherInst.IdentityMetadata()
}

// createMatcher 构造本体匹配器（对齐 service.py:635 _create_matcher）。
func (s *OrchestrationService) createMatcher(ctx context.Context, capabilities []*fingerprint.Fingerprint, force bool) (*matcher.OntologyMatcher, error) {
	if s.model == nil {
		return nil, fmt.Errorf("Graph build requires a model for internal ontology matching.")
	}
	normalized, err := normalizedGraphConfig(s.graphConfig)
	if err != nil {
		return nil, err
	}
	cachePath := ""
	hasCache := false
	if !force {
		cachePath = filepath.Join(s.graphArtifactRoot, "cache", "relation_matches.json")
		hasCache = true
	}
	consensus := true
	if value, ok := normalized["require_consensus"].(bool); ok {
		consensus = value
	}
	batchSize, _ := normalized["batch_size"].(int)
	maxWorkers, _ := normalized["max_workers"].(int)
	graphConfig := copyStringMap(normalized)
	var fingerprints []fingerprint.FingerprintLike
	for _, item := range capabilities {
		fingerprints = append(fingerprints, *item)
	}
	return matcher.NewOntologyMatcher(s.model, matcher.MatcherParams{
		ModelResponseObserver: observerFromAny(s.modelResponseObserver),
		Fingerprints:          fingerprints,
		CachePath:             cachePath,
		HasCache:              hasCache,
		BatchSize:             batchSize,
		MaxWorkers:            maxWorkers,
		RequireConsensus:      consensus,
		GraphConfig:           graphConfig,
		Thresholds:            map[string]float64{"can_feed": s.config.MinEdgeConfidence},
	})
}

// constructGraphPayload 构建图载荷（对齐 service.py:316 _construct_graph_payload，
// 即 GraphPayloadBuilder 缝真身）。
func (s *OrchestrationService) constructGraphPayload(
	ctx context.Context,
	capabilities []*fingerprint.Fingerprint,
	matcherInst *matcher.OntologyMatcher,
	snapshot map[string]any,
	providerSnapshot *models.SourceSnapshot,
	dispatcher *buildProgressDispatcher,
) (map[string]any, []map[string]any, error) {
	// 进度中继（对齐 graph_progress/matcher_progress 闭包）
	matcherInst.SetProgress(func(event string, current, total int, details map[string]any) {
		if dispatcher == nil {
			return
		}
		candidateProgress := map[string]any{}
		for _, key := range []string{"completed_candidate_count", "total_candidate_count", "reused_candidate_count"} {
			if value, ok := details[key]; ok {
				candidateProgress[key] = value
			}
		}
		dispatcher.enqueue("graph.resolve.progress", mergeStringMaps(map[string]any{
			"matcher_event": event,
			"current":       current,
			"total":         total,
			"details":       details,
		}, candidateProgress))
	})
	normalized, err := normalizedGraphConfig(s.graphConfig)
	if err != nil {
		return nil, nil, err
	}
	generator := graph.NewCandidateGenerator(
		intFromAny(normalized["max_candidates_per_skill_relation"], 32),
		intFromAny(normalized["max_port_mappings_per_candidate"], 12),
		intFromAny(normalized["max_exact_io_pair_fanout"], 64),
	)
	var progress graph.GraphProgress
	if dispatcher != nil {
		progress = func(stage string, details map[string]any) {
			dispatcher.enqueue(stage, details)
		}
	}
	buildResult, err := graph.NewGraphBuildPipeline(matcherResolverAdapter{matcherInst}, generator).Build(ctx, capabilities, progress)
	if err != nil {
		return nil, nil, err
	}
	if dispatcher != nil {
		if err := dispatcher.drain(ctx); err != nil {
			return nil, nil, err
		}
	}
	diagnostics := make([]map[string]any, 0, len(buildResult.Diagnostics))
	for _, item := range buildResult.Diagnostics {
		diagnostics = append(diagnostics, item.ToDict())
	}
	generatedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	capabilityDicts := make([]any, 0, len(buildResult.Skills))
	for _, item := range buildResult.Skills {
		capabilityDicts = append(capabilityDicts, item.ToInternalDict())
	}
	nodeDicts := make([]any, 0, len(buildResult.Graph.Nodes))
	for _, item := range buildResult.Graph.Nodes {
		nodeDicts = append(nodeDicts, item.ToDict())
	}
	edgeDicts := make([]any, 0, len(buildResult.Graph.Edges))
	for _, item := range buildResult.Graph.Edges {
		edgeDicts = append(edgeDicts, item.ToDict())
	}
	capabilityHashes := map[string]any{}
	graphIdentityHashes := map[string]any{}
	for _, item := range capabilities {
		identityKey := CapabilityIdentity(item.Type, item.ID)
		capabilityHashes[identityKey] = FingerprintContentHash(item)
		identityHash, hashErr := StableSha256(item.GraphIdentityDict())
		if hashErr != nil {
			return nil, nil, hashErr
		}
		graphIdentityHashes[identityKey] = identityHash
	}
	buildProtocolHash, err := BuildProtocolHash(snapshot)
	if err != nil {
		return nil, nil, err
	}
	manifest := buildResult.Manifest
	payload := map[string]any{
		"schema_version":        schemaVersion,
		"generated_at":          generatedAt,
		"source_snapshot":       snapshot,
		"capabilities":          capabilityDicts,
		"nodes":                 nodeDicts,
		"edges":                 edgeDicts,
		"lookup":                buildResult.Lookup.ToDict(),
		"diagnostics":           dictsToAnySlice(diagnostics),
		"capability_hashes":     capabilityHashes,
		"graph_identity_hashes": graphIdentityHashes,
		"build_protocol_hash":   buildProtocolHash,
		"config": map[string]any{
			"orchestration":        s.config.ToDict(),
			"graph":                matcherGraphConfig(matcherInst),
			"thresholds":           thresholdsToAny(manifest.Thresholds),
			"candidate_generation": manifest.CandidateGeneration,
			"llm":                  manifest.LLM,
		},
	}
	if providerSnapshot != nil {
		payload["provider_source_snapshot"] = sourceSnapshotToDict(providerSnapshot)
	}
	return payload, diagnostics, nil
}

// inventoryLoaderForCoordinator Coordinator 库存加载真身（对齐 lambda: self._load_inventory(require_atomic=True)）。
func (s *OrchestrationService) inventoryLoaderForCoordinator() InventoryLoader {
	return func(ctx context.Context) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
		if s.fingerprintService != nil {
			artifact, err := s.fingerprintService.Build(ctx, false)
			if err != nil {
				return nil, nil, nil, err
			}
			fps, capabilityFps := artifact.Fingerprints()
			return fps, artifact.SourceSnapshot(), capabilityFps, nil
		}
		currentVersion, _ := s.store.CurrentVersion()
		return LoadInventory(s.capabilityProvider, true, currentVersion)
	}
}

// matcherFactoryForCoordinator Coordinator matcher 工厂真身（对齐 self._create_matcher）。
func (s *OrchestrationService) matcherFactoryForCoordinator() MatcherFactory {
	return func(ctx context.Context, capabilities []*fingerprint.Fingerprint, force bool) (Matcher, error) {
		return s.createMatcher(ctx, capabilities, force)
	}
}

// snapshotFactoryForCoordinator Coordinator 快照工厂真身（对齐 self._source_snapshot）。
func (s *OrchestrationService) snapshotFactoryForCoordinator() SnapshotFactory {
	return func(ctx context.Context, capabilities []*fingerprint.Fingerprint, identityMetadata map[string]any, providerSnapshot *models.SourceSnapshot) (map[string]any, error) {
		return s.sourceSnapshot(capabilities, identityMetadata, providerSnapshot)
	}
}

// payloadBuilderForCoordinator Coordinator 载荷构建真身（对齐 self._construct_graph_payload）。
func (s *OrchestrationService) payloadBuilderForCoordinator() GraphPayloadBuilder {
	return func(ctx context.Context, req BuildPayloadRequest) (map[string]any, []map[string]any, error) {
		matcherInst, ok := req.Matcher.(*matcher.OntologyMatcher)
		if !ok {
			return nil, nil, fmt.Errorf("payload builder requires an OntologyMatcher")
		}
		return s.constructGraphPayload(ctx, req.TargetCapabilities, matcherInst, req.Snapshot, req.ProviderSnapshot, nil)
	}
}

// buildDone 构建是否已结束（CancelBuild 用）。
func (s *OrchestrationService) buildDone() bool {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	return !s.building
}

// SanitizeMatcherMetadataPublic matcher 元数据脱敏公开入口（复用 16.1 shared identity）。
func SanitizeMatcherMetadataPublic(metadata map[string]any) map[string]any {
	return shared.SanitizeMetadata(metadata)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// resolveProgressCallback 进度回调二选一（对齐 service.py:594 _resolve_progress_callback）。
func resolveProgressCallback(progress, progressCallback ProgressCallback) ProgressCallback {
	// Python 互斥校验省略（Go 无法比较函数值等价性；同传两非 nil 回调取 progress）
	if progress != nil {
		return progress
	}
	return progressCallback
}

// inputCandidateSummary 候选解析（对齐 service.py:559 _input_candidate_summary）。
func inputCandidateSummary(values []string, capabilities []map[string]any) ([]string, map[string]any) {
	// 去重保序（对齐 dict.fromkeys）
	seenValues := map[string]struct{}{}
	var normalized []string
	for _, value := range values {
		text := strings.TrimSpace(value)
		if text == "" {
			continue
		}
		if _, ok := seenValues[text]; ok {
			continue
		}
		seenValues[text] = struct{}{}
		normalized = append(normalized, text)
	}
	known := map[string]struct{}{}
	byName := map[string][]string{}
	for _, item := range capabilities {
		id := stringOrEmptyValue(item["id"])
		known[id] = struct{}{}
		name := stringOrEmptyValue(item["name"])
		byName[name] = append(byName[name], id)
	}
	var selected []string
	for _, value := range normalized {
		resolved := ""
		if _, ok := known[value]; ok {
			resolved = value
		}
		matchingIDs := byName[value]
		if resolved == "" && len(matchingIDs) == 1 {
			resolved = matchingIDs[0]
		}
		if resolved != "" && !containsStringValue(selected, resolved) {
			selected = append(selected, resolved)
		}
	}
	fallbackReason := ""
	if values == nil {
		fallbackReason = "candidate_ids not provided"
	} else if len(normalized) == 0 {
		fallbackReason = "candidate_ids is empty"
	} else if len(selected) == 0 {
		fallbackReason = "candidate_ids did not match current graph"
	}
	summary := map[string]any{
		"source":          "input",
		"used":            len(selected) > 0,
		"candidate_ids":   toAnySliceStringsValue(selected),
		"candidate_count": len(selected),
		"fallback_reason": fallbackReason,
	}
	return selected, summary
}

// positiveGraphInt 正整数校验（对齐 service.py:620 _positive_graph_int）。
func positiveGraphInt(config map[string]any, key string, defaultValue int) (int, error) {
	raw, ok := config[key]
	if !ok {
		return defaultValue, nil
	}
	if boolValue, isBool := raw.(bool); isBool {
		_ = boolValue
		return 0, fmt.Errorf("graph_config[%q] must be a positive integer.", key)
	}
	switch value := raw.(type) {
	case int:
		if value < 1 {
			return 0, fmt.Errorf("graph_config[%q] must be a positive integer.", key)
		}
		return value, nil
	case float64:
		if value < 1 {
			return 0, fmt.Errorf("graph_config[%q] must be a positive integer.", key)
		}
		return int(value), nil
	default:
		return 0, fmt.Errorf("graph_config[%q] must be a positive integer.", key)
	}
}

// graphWorkers worker 数（对齐 service.py:638 _graph_workers：max_workers/workers 双键）。
func graphWorkers(config map[string]any) (int, error) {
	key := "workers"
	if _, ok := config["max_workers"]; ok {
		key = "max_workers"
	}
	return positiveGraphInt(config, key, 1)
}

// graphBool 布尔校验（对齐 service.py:646 _graph_bool）。
func graphBool(config map[string]any, key string, defaultValue bool) (bool, error) {
	raw, ok := config[key]
	if !ok {
		return defaultValue, nil
	}
	value, isBool := raw.(bool)
	if !isBool {
		return false, fmt.Errorf("graph_config[%q] must be a boolean.", key)
	}
	return value, nil
}

// normalizedGraphConfig 图配置归一（对齐 service.py:654 _normalized_graph_config，六键）。
func normalizedGraphConfig(config map[string]any) (map[string]any, error) {
	batchSize, err := positiveGraphInt(config, "batch_size", 12)
	if err != nil {
		return nil, err
	}
	maxWorkers, err := graphWorkers(config)
	if err != nil {
		return nil, err
	}
	requireConsensus, err := graphBool(config, "require_consensus", true)
	if err != nil {
		return nil, err
	}
	maxCandidates, err := positiveGraphInt(config, "max_candidates_per_skill_relation", 32)
	if err != nil {
		return nil, err
	}
	maxPortMappings, err := positiveGraphInt(config, "max_port_mappings_per_candidate", 12)
	if err != nil {
		return nil, err
	}
	maxFanout, err := positiveGraphInt(config, "max_exact_io_pair_fanout", 64)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"batch_size":                        batchSize,
		"max_workers":                       maxWorkers,
		"require_consensus":                 requireConsensus,
		"max_candidates_per_skill_relation": maxCandidates,
		"max_port_mappings_per_candidate":   maxPortMappings,
		"max_exact_io_pair_fanout":          maxFanout,
	}, nil
}

// versionID 版本标识（对齐 service.py:670 _version_id）。
func versionID(generatedAt string, snapshot map[string]any) (string, error) {
	stamp := strings.ReplaceAll(generatedAt, "+00:00", "Z")
	stamp = strings.ReplaceAll(stamp, ":", "")
	stamp = strings.ReplaceAll(stamp, "-", "")
	stamp = strings.ReplaceAll(stamp, ".", "")
	serialized, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(serialized)
	digest := hex.EncodeToString(sum[:])[:10]
	return stamp + "-" + digest, nil
}

// newBuildProgressDispatcher 构造（对齐 __init__；队列容量对齐 asyncio.Queue 无界 → 大缓冲）。
func newBuildProgressDispatcher(callback ProgressCallback) *buildProgressDispatcher {
	return &buildProgressDispatcher{
		callback: callback,
		queue:    make(chan queuedBuildProgress, 4096),
		done:     make(chan struct{}),
	}
}

// start 启动 worker（对齐 start）。
func (d *buildProgressDispatcher) start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.callback != nil && !d.workerOn {
		d.workerOn = true
		d.workerWG.Add(1)
		go d.run()
	}
}

// run worker 主循环（对齐 _run）。
func (d *buildProgressDispatcher) run() {
	defer d.workerWG.Done()
	for {
		select {
		case queued, ok := <-d.queue:
			if !ok || queued.item == nil {
				return
			}
			_ = d.deliverSync(queued.item)
			if queued.completion != nil {
				queued.completion <- nil
			}
		case <-d.done:
			return
		}
	}
}

// enqueue 入队不等待（对齐 enqueue）。
func (d *buildProgressDispatcher) enqueue(event string, details map[string]any) {
	if d.callback == nil {
		return
	}
	select {
	case d.queue <- queuedBuildProgress{item: NewOrchestrationProgress(event, details)}:
	default:
		logger.Warn(logComponent).Str("event", event).Msg("Symphony build progress queue full; event dropped.")
	}
}

// drain 等队列排空（对齐 drain）。
func (d *buildProgressDispatcher) drain(ctx context.Context) error {
	// Go 无 join 语义；以空轮询等价实现（有界尝试后返回）
	for {
		d.mu.Lock()
		size := len(d.queue)
		d.mu.Unlock()
		if size == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// emit 等待派发完成（对齐 emit）。
func (d *buildProgressDispatcher) emit(ctx context.Context, event string, details map[string]any) error {
	d.mu.Lock()
	workerOn := d.workerOn
	d.mu.Unlock()
	if !workerOn {
		return d.deliver(ctx, event, details)
	}
	completion := make(chan error, 1)
	select {
	case d.queue <- queuedBuildProgress{item: NewOrchestrationProgress(event, details), completion: completion}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-completion:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// close 关闭 worker（对齐 close）。
func (d *buildProgressDispatcher) close(ctx context.Context) error {
	d.mu.Lock()
	workerOn := d.workerOn
	if workerOn {
		d.workerOn = false
	}
	d.mu.Unlock()
	if !workerOn {
		return nil
	}
	select {
	case d.queue <- queuedBuildProgress{}: // nil 哨兵（对齐 put None）
	default:
	}
	waitDone := make(chan struct{})
	go func() {
		d.workerWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cancel 取消 worker 并清理未完成 completion（对齐 cancel）。
func (d *buildProgressDispatcher) cancel(ctx context.Context) error {
	d.mu.Lock()
	workerOn := d.workerOn
	if workerOn {
		d.workerOn = false
	}
	d.mu.Unlock()
	if workerOn {
		close(d.done)
	}
	d.workerWG.Wait()
	// 清空队列并取消 completion（对齐 while not self._queue.empty() 分支）
	for {
		select {
		case queued := <-d.queue:
			if queued.completion != nil {
				select {
				case queued.completion <- fmt.Errorf("cancelled"):
				default:
				}
			}
		default:
			return nil
		}
	}
}

// deliver 直发（对齐 deliver）。
func (d *buildProgressDispatcher) deliver(ctx context.Context, event string, details map[string]any) error {
	return d.deliverSync(NewOrchestrationProgress(event, details))
}

// deliverSync 同步派发（对齐 _deliver：异常吞掉记 Warn）。
func (d *buildProgressDispatcher) deliverSync(item OrchestrationProgress) error {
	if d.callback == nil {
		return nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			event, _ := item.Event()
			logger.Warn(logComponent).Str("event", event).Msg("Symphony build progress callback panicked.")
		}
	}()
	d.callback(item)
	return nil
}

// asShortCircuit 哨兵解包
func asShortCircuit(err error, target *shortCircuitResult) bool {
	sc, ok := err.(shortCircuitResult)
	if ok {
		*target = sc
	}
	return ok
}

// underlyingFileNotFound 提取底层 not-found 判定
func underlyingFileNotFound(err error) error {
	return err
}

// canonicalJSONEqual 规范化 JSON 等价（对齐 existing.get("source_snapshot") == snapshot）
func canonicalJSONEqual(left, right any) bool {
	leftMap, _ := left.(map[string]any)
	rightMap, ok := right.(map[string]any)
	if !ok {
		return false
	}
	return canonicalJSONValue(leftMap) == canonicalJSONValue(rightMap)
}

// canonicalJSONValue 规范化序列化（对齐 sort_keys 紧凑）
func canonicalJSONValue(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// planNotImplemented D-16-2-c 转发桩已由 service_plan.go 真实现回收（16.6a 批一）。

// matcherGraphConfig matcher 图配置（对齐 matcher.graph_config）
func matcherGraphConfig(inst *matcher.OntologyMatcher) map[string]any {
	return inst.GraphConfigPublic()
}

// observerFromAny any → 观察者（nil 安全）
func observerFromAny(observer interfacesModelResponseObserver) interfaces.ModelResponseObserver {
	return observer
}

// mergeStringMaps map 合并（right 覆盖 left）
func mergeStringMaps(left, right map[string]any) map[string]any {
	merged := copyStringMap(left)
	for key, value := range right {
		merged[key] = value
	}
	return merged
}

// copyStringMap map 浅拷贝
func copyStringMap(m map[string]any) map[string]any {
	merged := make(map[string]any, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}

// intFromAny any → int（默认值）
func intFromAny(value any, defaultValue int) int {
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	default:
		return defaultValue
	}
}

// stringOrEmptyValue any → string（nil→""）
func stringOrEmptyValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// containsStringValue 列表包含
func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// toAnySliceStringsValue 字符串切片转 any（nil → 空切片）
func toAnySliceStringsValue(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

// dictsToAnySlice map 切片转 any
func dictsToAnySlice(values []map[string]any) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

// thresholdsToAny 阈值 map 转 any
func thresholdsToAny(values map[string]float64) map[string]any {
	result := make(map[string]any, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

// progressReflectSame 占位（Go 无法比较函数值等价性）
func progressReflectSame(a, b ProgressCallback) bool { return false }

// sourceSnapshotToDict 源快照转字典（models.SourceSnapshot 无 ToDict；JSON 序列化对齐 model_dump）
func sourceSnapshotToDict(snapshot *models.SourceSnapshot) map[string]any {
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return map[string]any{}
	}
	var result map[string]any
	if err := json.Unmarshal(encoded, &result); err != nil {
		return map[string]any{}
	}
	return result
}

// GraphArtifactRoot 返回图谱工件根目录（对齐 Python graph_artifact_root 属性）。
func (s *OrchestrationService) GraphArtifactRoot() string { return s.graphArtifactRoot }

// Config 返回编排配置（对齐 Python config 属性只读读取）。
func (s *OrchestrationService) Config() *OrchestrationConfig { return s.config }
