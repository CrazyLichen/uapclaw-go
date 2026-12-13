package orchestration

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 注入缝 ────────────────────────────

// Matcher 本体匹配器被协调器消费的最小能力面（对齐 OntologyMatcher.identity_metadata()）
type Matcher interface {
	// IdentityMetadata 匹配器身份元数据（16.3 加宽：错误随签名返回）
	IdentityMetadata() (map[string]any, error)
}

// BuildPayloadRequest GraphPayloadBuilder 实参面（对应 Python kwargs 四实参）
type BuildPayloadRequest struct {
	// TargetCapabilities 目标能力指纹
	TargetCapabilities []*fingerprint.Fingerprint
	// Matcher 本体匹配器
	Matcher Matcher
	// Snapshot 构建快照
	Snapshot map[string]any
	// ProviderSnapshot provider 源快照
	ProviderSnapshot *models.SourceSnapshot
}

// activeMutationState 激活图谱的变更前置状态（对齐 mutation_service.py:50 _ActiveMutationState）
type activeMutationState struct {
	currentVersion          string
	currentPayload          map[string]any
	currentProviderSnapshot *models.SourceSnapshot
	contentHashes           map[string]string
	graphIdentityHashes     map[string]string
}

// mutationState 单次变更的完整工作状态（对齐 mutation_service.py:59 _MutationState）
type mutationState struct {
	active              *activeMutationState
	targetCapabilities  []*fingerprint.Fingerprint
	targetSnapshot      *models.SourceSnapshot
	changes             map[string]map[string]bool
	matcher             Matcher
	targetBuildSnapshot map[string]any
}

// GraphMutationCoordinator 校验、构建并原子发布一次批次图谱变更。
// 对齐 mutation_service.py:68
type GraphMutationCoordinator struct {
	store           *GraphArtifactStore
	journal         *MutationJournal
	writeLock       *sync.Mutex
	modelAvailable  bool
	inventoryLoader InventoryLoader
	matcherFactory  MatcherFactory
	snapshotFactory SnapshotFactory
	graphBuilder    GraphPayloadBuilder
	prepareArtifact PrepareArtifactHook
}

// ──────────────────────────── 枚举 ────────────────────────────
// InventoryLoader 加载稳定 provider 库存（对齐 mutation_service.py:39 InventoryLoader；
// awaitable → 同步函数 + context，偏差 D-16-2-a）
type InventoryLoader func(ctx context.Context) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error)

// MatcherFactory 构建本体匹配器（对齐 mutation_service.py:43 MatcherFactory；
// 缝 1 之 MatcherFactory：⤴️16.3 实装，16.2 测试注入 fake，偏差 D-16-2-d）
type MatcherFactory func(ctx context.Context, capabilities []*fingerprint.Fingerprint, force bool) (Matcher, error)

// SnapshotFactory 构建快照工厂（对齐 mutation_service.py:44 SnapshotFactory）
type SnapshotFactory func(ctx context.Context, capabilities []*fingerprint.Fingerprint, identityMetadata map[string]any, providerSnapshot *models.SourceSnapshot) (map[string]any, error)

// GraphPayloadBuilder 图载荷构建（对齐 mutation_service.py:45 GraphPayloadBuilder；
// 即 spec 缝 1「GraphBuildFn」：⤴️16.3 实装，16.2 测试注入 fake，偏差 D-16-2-d）
type GraphPayloadBuilder func(ctx context.Context, req BuildPayloadRequest) (map[string]any, []map[string]any, error)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGraphMutationCoordinator 构造协调器（对齐 mutation_service.py:71 __init__）
func NewGraphMutationCoordinator(
	store *GraphArtifactStore,
	journal *MutationJournal,
	writeLock *sync.Mutex,
	modelAvailable bool,
	inventoryLoader InventoryLoader,
	matcherFactory MatcherFactory,
	snapshotFactory SnapshotFactory,
	graphBuilder GraphPayloadBuilder,
	prepareArtifact PrepareArtifactHook,
) *GraphMutationCoordinator {
	return &GraphMutationCoordinator{
		store:           store,
		journal:         journal,
		writeLock:       writeLock,
		modelAvailable:  modelAvailable,
		inventoryLoader: inventoryLoader,
		matcherFactory:  matcherFactory,
		snapshotFactory: snapshotFactory,
		graphBuilder:    graphBuilder,
		prepareArtifact: prepareArtifact,
	}
}

// Mutate 应用一次校验通过的全有或全无变更批（对齐 mutation_service.py:94 mutate）
func (c *GraphMutationCoordinator) Mutate(ctx context.Context, operation MutationOperation, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	request, err := PrepareMutationRequest(operation, changedSkillIDs, requestID, sourceRevision)
	if err != nil {
		return nil, err
	}
	c.writeLock.Lock()
	defer c.writeLock.Unlock()
	replay, err := c.journal.Read(request.RequestID, request.RequestDigest)
	if err != nil {
		return nil, err
	}
	if replay != nil {
		return replay, nil
	}
	state, err := c.prepareState(ctx, request)
	if err != nil {
		return nil, err
	}
	noop, err := c.noopResult(request, state)
	if err != nil {
		return nil, err
	}
	if noop != nil {
		if err := c.journal.Record(request.RequestDigest, noop); err != nil {
			return nil, err
		}
		return noop, nil
	}
	return c.buildAndPublish(ctx, request, state)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// readActiveState 读取激活图谱的变更前置状态（对齐 mutation_service.py:121）
func (c *GraphMutationCoordinator) readActiveState(request *MutationRequest) (*activeMutationState, error) {
	currentVersion, err := c.store.CurrentVersion()
	if err != nil {
		return nil, err
	}
	if currentVersion == "" {
		return nil, raiseMutationError("full_rebuild_required",
			"batch graph mutation requires an existing graph; call build() first",
			"", request.AffectedIDs, nil, nil, "")
	}
	if !c.modelAvailable {
		return nil, raiseMutationError("full_rebuild_required",
			"batch graph mutation requires a model for ontology matching",
			currentVersion, request.AffectedIDs, nil, nil, "")
	}
	payload, err := c.store.Read(currentVersion)
	if err != nil {
		return nil, err
	}
	contentHashes, graphHashes, err := ArtifactIdentityHashes(payload, currentVersion, request.AffectedIDs)
	if err != nil {
		return nil, err
	}
	providerSnapshot, err := ArtifactProviderSnapshot(payload, currentVersion, request.AffectedIDs)
	if err != nil {
		return nil, err
	}
	return &activeMutationState{
		currentVersion:          currentVersion,
		currentPayload:          payload,
		currentProviderSnapshot: providerSnapshot,
		contentHashes:           contentHashes,
		graphIdentityHashes:     graphHashes,
	}, nil
}

// prepareState 准备单次变更工作状态（对齐 mutation_service.py:155）
func (c *GraphMutationCoordinator) prepareState(ctx context.Context, request *MutationRequest) (*mutationState, error) {
	active, err := c.readActiveState(request)
	if err != nil {
		return nil, err
	}
	capabilities, snapshot, canonical, err := c.inventoryLoader(ctx)
	if err != nil {
		return nil, err
	}
	if snapshot == nil || canonical == nil {
		return nil, raiseMutationError("full_rebuild_required",
			"batch graph mutation requires AtomicCapabilityProvider.inventory_snapshot()",
			active.currentVersion, request.AffectedIDs, nil, nil, "")
	}
	if err := validateTargetSnapshot(request, snapshot, active.currentVersion); err != nil {
		return nil, err
	}
	targetByIdentity, err := CanonicalFingerprintsByIdentity(canonical, active.currentVersion, request.AffectedIDs)
	if err != nil {
		return nil, err
	}
	targetHashes := map[string]string{}
	for key, item := range targetByIdentity {
		targetHashes[key] = item.CapabilityDescriptor.ContentHash
	}
	targetGraphHashes := map[string]string{}
	for key, item := range targetByIdentity {
		digest, err := StableSha256(item.GraphIdentityDict())
		if err != nil {
			return nil, err
		}
		targetGraphHashes[key] = digest
	}
	if err := ValidateContentHashIdentity(active.contentHashes, active.graphIdentityHashes, targetHashes, targetGraphHashes, active.currentVersion, request.AffectedIDs); err != nil {
		return nil, err
	}
	changes := InventoryChanges(active.contentHashes, targetHashes)
	if err := ValidateMutationAgainstInventory(request.Operation, request.AffectedIDs, active.contentHashes, targetByIdentity, changes, active.currentVersion, request.AffectedIDs); err != nil {
		return nil, err
	}
	matcher, err := c.matcherFactory(ctx, capabilities, false)
	if err != nil {
		return nil, err
	}
	matcherIdentity, err := matcher.IdentityMetadata()
	if err != nil {
		return nil, err
	}
	buildSnapshot, err := c.snapshotFactory(ctx, capabilities, matcherIdentity, snapshot)
	if err != nil {
		return nil, err
	}
	currentProtocolHash := strOrEmpty(active.currentPayload["build_protocol_hash"])
	targetProtocolHash, err := BuildProtocolHash(buildSnapshot)
	if err != nil {
		return nil, err
	}
	if currentProtocolHash != targetProtocolHash {
		return nil, raiseMutationError("full_rebuild_required",
			"graph construction protocol changed; call build(force=True) before applying mutations",
			active.currentVersion, request.AffectedIDs, nil, nil, "")
	}
	return &mutationState{
		active:              active,
		targetCapabilities:  capabilities,
		targetSnapshot:      snapshot,
		changes:             changes,
		matcher:             matcher,
		targetBuildSnapshot: buildSnapshot,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// validateTargetSnapshot 校验目标快照（对齐 mutation_service.py:216 静态方法）
func validateTargetSnapshot(request *MutationRequest, targetSnapshot *models.SourceSnapshot, currentVersion string) error {
	if strings.TrimSpace(targetSnapshot.ContentHash) == "" {
		return raiseMutationError("source_snapshot_mismatch",
			"the target source snapshot must include content_hash",
			currentVersion, request.AffectedIDs, nil, nil, "")
	}
	if request.SourceRevision != targetSnapshot.SnapshotID {
		return raiseMutationError("source_snapshot_mismatch",
			"source_revision does not match the provider target snapshot",
			currentVersion, request.AffectedIDs,
			map[string]any{
				"requested_source_revision": request.SourceRevision,
				"provider_snapshot_id":      targetSnapshot.SnapshotID,
			}, nil, "")
	}
	return nil
}

// noopResult 判定 no-op 短路（对齐 mutation_service.py:241 静态方法）
func (c *GraphMutationCoordinator) noopResult(request *MutationRequest, state *mutationState) (*models.GraphMutationResult, error) {
	if request.Operation != MutationUpdate || anyChanges(state.changes) {
		return nil, nil
	}
	if !mapsEqualAny(SnapshotStabilityPayload(state.active.currentProviderSnapshot), SnapshotStabilityPayload(state.targetSnapshot)) {
		return nil, raiseMutationError("change_set_mismatch",
			"the source snapshot changed without a corresponding Skill content change",
			state.active.currentVersion, request.AffectedIDs, nil, nil, "")
	}
	return models.NewGraphMutationResult(
		request.RequestID, request.Operation, "noop",
		state.active.currentVersion, state.active.currentVersion,
		state.targetSnapshot.SnapshotID, request.AffectedIDs,
		models.GraphMutationDelta{}, nil,
	)
}

// buildAndPublish 构建并原子发布（对齐 mutation_service.py:267）
func (c *GraphMutationCoordinator) buildAndPublish(ctx context.Context, request *MutationRequest, state *mutationState) (*models.GraphMutationResult, error) {
	payload, diagnostics, err := c.graphBuilder(ctx, BuildPayloadRequest{
		TargetCapabilities: state.targetCapabilities,
		Matcher:            state.matcher,
		Snapshot:           state.targetBuildSnapshot,
		ProviderSnapshot:   state.targetSnapshot,
	})
	if err != nil {
		var baseErr *exception.BaseError
		if asBaseError(err, &baseErr) {
			return nil, err
		}
		return nil, raiseMutationError("matcher_failed",
			fmt.Sprintf("graph relation matching failed (%T)", err),
			state.active.currentVersion, request.AffectedIDs, nil, err, "runtime")
	}
	result, err := c.result(request, state, payload, diagnostics)
	if err != nil {
		return nil, err
	}
	changedIDs := make([]any, 0, len(request.AffectedIDs))
	for _, id := range request.AffectedIDs {
		changedIDs = append(changedIDs, id)
	}
	payload["mutation"] = map[string]any{
		"request_id":             request.RequestID,
		"request_digest":         request.RequestDigest,
		"operation":              request.Operation,
		"source_revision":        request.SourceRevision,
		"previous_version":       state.active.currentVersion,
		"changed_capability_ids": changedIDs,
		"result":                 MutationResultDict(result),
	}
	if err := c.publishPayload(request, state, payload, result); err != nil {
		return nil, err
	}
	if err := c.journal.Record(request.RequestDigest, result); err != nil {
		return nil, err
	}
	return result, nil
}

// result 汇总发布结果（对齐 mutation_service.py:305 静态方法）
func (c *GraphMutationCoordinator) result(request *MutationRequest, state *mutationState, payload map[string]any, diagnostics []map[string]any) (*models.GraphMutationResult, error) {
	delta, err := GraphDelta(state.active.currentPayload, payload)
	if err != nil {
		return nil, err
	}
	return models.NewGraphMutationResult(
		request.RequestID, request.Operation, "published",
		state.active.currentVersion,
		MutationVersion(state.targetSnapshot, request.RequestDigest),
		state.targetSnapshot.SnapshotID, request.AffectedIDs,
		*delta, diagnostics,
	)
}

// publishPayload 暂存并乐观激活发布（对齐 mutation_service.py:326）
func (c *GraphMutationCoordinator) publishPayload(request *MutationRequest, state *mutationState, payload map[string]any, result *models.GraphMutationResult) error {
	staged, err := c.store.Stage(payload, result.Version, true)
	if err != nil {
		return c.publishFailure(request, state, err)
	}
	if err := RunPrepareArtifact(c.prepareArtifact, dirOf(staged.GraphPath)); err != nil {
		return c.publishFailure(request, state, err)
	}
	published, err := c.store.ActivateIfCurrent(staged, state.active.currentVersion)
	if err != nil {
		return c.publishFailure(request, state, err)
	}
	if published.Version != result.Version {
		return raiseMutationError("artifact_invalid",
			"published graph version does not match the mutation result",
			c.store.currentVersionOrEmpty(), request.AffectedIDs, nil, nil, "")
	}
	return nil
}

// publishFailure 发布失败包装（对齐 mutation_service.py:345 except 分支）
func (c *GraphMutationCoordinator) publishFailure(request *MutationRequest, state *mutationState, err error) error {
	var baseErr *exception.BaseError
	if asBaseError(err, &baseErr) {
		return err
	}
	return raiseMutationError("publish_failed",
		fmt.Sprintf("graph mutation publish failed (%T)", err),
		c.store.currentVersionOrEmpty(), request.AffectedIDs, nil, err, "write")
}

// currentVersionOrEmpty 忽略读取错误的当前版本（对齐 Python self._store.current_version() 宽松取值）
func (s *GraphArtifactStore) currentVersionOrEmpty() string {
	version, _ := s.CurrentVersion()
	return version
}

// dirOf 取目录
func dirOf(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i]
		}
	}
	return path
}

// mapsEqualAny map[string]any 深相等
func mapsEqualAny(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || fmt.Sprint(v) != fmt.Sprint(bv) {
			return false
		}
	}
	return true
}
