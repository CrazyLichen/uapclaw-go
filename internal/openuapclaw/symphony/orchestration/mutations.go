package orchestration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"maps"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// MutationRequest 归一化校验后的批次请求。
// 对齐 mutations.py:30
type MutationRequest struct {
	// Operation 操作（add|update|delete）
	Operation MutationOperation
	// RequestID 幂等键
	RequestID string
	// SourceRevision 请求源版本
	SourceRevision string
	// AffectedIDs 稳定排序后的受影响 Skill 标识
	AffectedIDs []string
	// RequestDigest 顺序无关摘要
	RequestDigest string
}

// MutationJournal 持久化幂等查找（索引 + 当前工件恢复双源）。
// 对齐 mutations.py:71
type MutationJournal struct {
	// store 工件存储
	store *artifactstore.GraphArtifactStore
}

// AtomicInventoryProvider 原子库存提供方（对齐 provider.inventory_snapshot）。
// D-16-2-i 收窄（16.3 拍板兑现）：真身（指纹工件）落地后，any 返回收窄为具体
// 类型——类型错误从运行时 coercion 提前到编译期。
type AtomicInventoryProvider interface {
	// InventorySnapshot 返回 (snapshot, capabilities, err)
	InventorySnapshot() (*models.SourceSnapshot, []*fingerprint.Fingerprint, error)
}

// CapabilitiesProvider 兼容路径能力加载（对齐 provider.capabilities；D-16-2-i 收窄）
type CapabilitiesProvider interface {
	Capabilities() ([]*fingerprint.Fingerprint, error)
}

// SnapshotProvider 兼容路径快照加载（对齐 provider.source_snapshot；D-16-2-i 收窄）
type SnapshotProvider interface {
	SourceSnapshot() (*models.SourceSnapshot, error)
}

// ──────────────────────────── 枚举 ────────────────────────────
// MutationOperation 变更操作字面量（对齐 mutations.py:26 Literal）
type MutationOperation = string

// PrepareArtifactHook 预发布钩子（对齐 mutation_service.py:46 PrepareArtifactHook）
type PrepareArtifactHook func(versionDir string) error

// ──────────────────────────── 常量 ────────────────────────────
const (
	// mutationRequestSchemaVersion 幂等摘要 schema（对齐 mutations.py:239）
	mutationRequestSchemaVersion = "Symphony-skill-graph-mutation-request-v2"
)

// 操作常量
const (
	// MutationAdd 新增
	MutationAdd = "add"
	// MutationUpdate 更新
	MutationUpdate = "update"
	// MutationDelete 删除
	MutationDelete = "delete"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// nonAlnumPattern 版本派生时剥离的非字母数字字符（对齐 mutations.py:652）
var nonAlnumPattern = regexp.MustCompile(`[^A-Za-z0-9]+`)

// ──────────────────────────── 导出函数 ────────────────────────────
// PrepareMutationRequest 归一化并校验一次公开变更调用（对齐 mutations.py:40）
func PrepareMutationRequest(operation MutationOperation, changedSkillIDs []string, requestID, sourceRevision string) (*MutationRequest, error) {
	normalizedRequestID := strings.TrimSpace(requestID)
	normalizedSourceRevision := strings.TrimSpace(sourceRevision)
	affectedIDs, err := ValidateMutationBatch(changedSkillIDs, normalizedRequestID, normalizedSourceRevision)
	if err != nil {
		return nil, err
	}
	digest, err := MutationRequestDigest(operation, affectedIDs, normalizedRequestID, normalizedSourceRevision)
	if err != nil {
		return nil, err
	}
	return &MutationRequest{
		Operation:      operation,
		RequestID:      normalizedRequestID,
		SourceRevision: normalizedSourceRevision,
		AffectedIDs:    affectedIDs,
		RequestDigest:  digest,
	}, nil
}

// NewMutationJournal 构造 journal（对齐 mutations.py:74）
func NewMutationJournal(store *artifactstore.GraphArtifactStore) *MutationJournal {
	return &MutationJournal{store: store}
}

// Read 返回先前结果或拒绝幂等键复用（对齐 mutations.py:77）
func (j *MutationJournal) Read(requestID, requestDigest string) (*models.GraphMutationResult, error) {
	record, err := j.store.ReadMutationRequest(requestID)
	if err != nil {
		return nil, err
	}
	if record != nil {
		if err := j.validateDigest(record["request_digest"], requestDigest); err != nil {
			return nil, err
		}
		return MutationResultFromDict(record["result"])
	}
	currentPayload, err := j.store.Read("")
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	mutation, ok := currentPayload["mutation"].(map[string]any)
	if !ok || strOrEmpty(mutation["request_id"]) != requestID {
		return nil, nil
	}
	if err := j.validateDigest(mutation["request_digest"], requestDigest); err != nil {
		return nil, err
	}
	result, err := MutationResultFromDict(mutation["result"])
	if err != nil {
		return nil, err
	}
	if err := j.store.RecordMutationRequest(requestID, requestDigest, MutationResultDict(result)); err != nil {
		return nil, err
	}
	return result, nil
}

// Record 持久化一条成功发布或 noop 的结果（对齐 mutations.py:100）
func (j *MutationJournal) Record(requestDigest string, result *models.GraphMutationResult) error {
	err := j.store.RecordMutationRequest(result.RequestID, requestDigest, MutationResultDict(result))
	if err == nil {
		return nil
	}
	var baseErr *exception.BaseError
	if asBaseError(err, &baseErr) {
		return err
	}
	version, _ := j.store.CurrentVersion()
	return raiseError(exception.StatusComponentSymphonyArtifactWriteCallFailed,
		fmt.Sprintf("failed to persist graph mutation idempotency state (%T)", err),
		map[string]any{
			"mutation_code":           "publish_failed",
			"current_graph_version":   version,
			"affected_capability_ids": toAnySlice(result.ChangedCapabilityIDs),
		},
		exception.WithCause(err))
}

// validateDigest 校验已存摘要（对齐 mutations.py:121）
func (j *MutationJournal) validateDigest(storedDigest any, requestedDigest string) error {
	if strOrEmpty(storedDigest) != requestedDigest {
		version, _ := j.store.CurrentVersion()
		return raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
			"request_id already refers to a different graph mutation",
			map[string]any{
				"mutation_code":         "request_id_conflict",
				"current_graph_version": version,
			})
	}
	return nil
}

// LoadInventory 加载稳定的 provider 库存，优先原子扩展（对齐 mutations.py:130）
//
// provider 形态（窄接口探测，对应 Python getattr 三分支）：
//   - AtomicInventoryProvider：inventory_snapshot 原子快照路径
//   - CapabilitiesProvider + SnapshotProvider：兼容路径（读取前后快照一致性校验）
//   - 直接 []any 值：无快照兼容路径
//
// 偏差 D-16-2-a：Python awaitable 探测在 Go 无对应物，全部折叠为同步接口。
func LoadInventory(provider any, requireAtomic bool, currentVersion string) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
	var providerSnapshot *models.SourceSnapshot
	var rawCapabilities []*fingerprint.Fingerprint
	if atomicProvider, ok := provider.(AtomicInventoryProvider); ok {
		snapshot, caps, err := atomicProvider.InventorySnapshot()
		if err != nil {
			return nil, nil, nil, raiseError(exception.StatusComponentSymphonyBuildRuntimeError,
				fmt.Sprintf("capability provider failed (%T)", err), nil, exception.WithCause(err))
		}
		if snapshot == nil || caps == nil {
			return nil, nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
				"inventory_snapshot must return a two-item tuple", nil)
		}
		providerSnapshot = snapshot
		rawCapabilities = caps
	} else if requireAtomic {
		return nil, nil, nil, raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
			"batch graph mutation requires AtomicCapabilityProvider.inventory_snapshot()",
			map[string]any{
				"mutation_code":         "full_rebuild_required",
				"current_graph_version": currentVersion,
			})
	} else {
		var err error
		rawCapabilities, providerSnapshot, err = loadCompatibleInventory(provider)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return normalizeInventory(rawCapabilities, providerSnapshot, requireAtomic)
}

// LoadSyncInventory 加载旧式同步 provider 供状态新鲜度检查（对齐 mutations.py:179）
func LoadSyncInventory(provider any) ([]*fingerprint.Fingerprint, error) {
	if _, ok := provider.(AtomicInventoryProvider); ok {
		return nil, fmt.Errorf("status() requires a synchronous capability_provider or an explicit expected_snapshot.")
	}
	if _, ok := provider.(CapabilitiesProvider); ok {
		return nil, fmt.Errorf("status() requires a synchronous capability_provider or an explicit expected_snapshot.")
	}
	var raw []any
	switch p := provider.(type) {
	case []any:
		raw = p
	case func() ([]any, error):
		items, err := p()
		if err != nil {
			return nil, err
		}
		raw = items
	default:
		return nil, fmt.Errorf("status() requires a synchronous capability_provider or an explicit expected_snapshot.")
	}
	out := make([]*fingerprint.Fingerprint, 0, len(raw))
	for _, item := range raw {
		fp, err := fingerprint.CoerceFingerprint(item)
		if err != nil {
			return nil, err
		}
		out = append(out, fp)
	}
	return out, nil
}

// ValidateMutationBatch 校验操作形态并返回稳定排序的 Skill 标识（对齐 mutations.py:197）
func ValidateMutationBatch(changedSkillIDs []string, requestID, sourceRevision string) ([]string, error) {
	if requestID == "" || len(requestID) > 256 {
		return nil, raiseMutationError("invalid_request", "request_id must contain between 1 and 256 characters", "", nil, nil, nil, "")
	}
	if sourceRevision == "" || len(sourceRevision) > 512 {
		return nil, raiseMutationError("invalid_request", "source_revision must contain between 1 and 512 characters", "", nil, nil, nil, "")
	}
	if len(changedSkillIDs) == 0 {
		return nil, raiseMutationError("empty_batch", "a Skill graph mutation batch must not be empty", "", nil, nil, nil, "")
	}
	capabilityIDs := make([]string, 0, len(changedSkillIDs))
	for _, item := range changedSkillIDs {
		if strings.TrimSpace(item) == "" {
			return nil, raiseMutationError("invalid_request", "changed_skill_ids must contain non-empty strings", "", nil, nil, nil, "")
		}
		capabilityIDs = append(capabilityIDs, strings.TrimSpace(item))
	}
	seen := map[string]bool{}
	for _, id := range capabilityIDs {
		if seen[id] {
			unique := dedupSorted(capabilityIDs)
			return nil, raiseMutationError("duplicate_capability",
				"a Skill graph mutation batch must not contain duplicate capability IDs", "",
				unique, nil, nil, "")
		}
		seen[id] = true
	}
	sorted := make([]string, len(capabilityIDs))
	copy(sorted, capabilityIDs)
	sort.Strings(sorted)
	return sorted, nil
}

// MutationRequestDigest 顺序无关摘要供幂等校验（对齐 mutations.py:228）
func MutationRequestDigest(operation MutationOperation, affectedIDs []string, requestID, sourceRevision string) (string, error) {
	ids := make([]any, 0, len(affectedIDs))
	for _, id := range affectedIDs {
		ids = append(ids, id)
	}
	return StableSha256(map[string]any{
		"schema_version":    mutationRequestSchemaVersion,
		"request_id":        requestID,
		"operation":         operation,
		"source_revision":   sourceRevision,
		"changed_skill_ids": ids,
	})
}

// ArtifactIdentityHashes 从激活图谱读取并校验变更身份元数据（对齐 mutations.py:248）
func ArtifactIdentityHashes(payload map[string]any, currentVersion string, affectedIDs []string) (map[string]string, map[string]string, error) {
	rawContent, okContent := payload["capability_hashes"].(map[string]any)
	rawGraph, okGraph := payload["graph_identity_hashes"].(map[string]any)
	if !okContent || !okGraph {
		return nil, nil, raiseMutationError("full_rebuild_required",
			"the active graph predates mutation metadata; call build(force=True)", currentVersion, affectedIDs, nil, nil, "")
	}
	contentHashes := toStringMap(rawContent)
	graphHashes := toStringMap(rawGraph)
	if len(contentHashes) != len(graphHashes) || !allNonEmpty(contentHashes) || !allNonEmpty(graphHashes) {
		return nil, nil, raiseMutationError("artifact_invalid",
			"the active graph contains incomplete capability identity metadata", currentVersion, affectedIDs, nil, nil, "")
	}
	if strOrEmpty(payload["build_protocol_hash"]) == "" {
		return nil, nil, raiseMutationError("full_rebuild_required",
			"the active graph has no build protocol identity; call build(force=True)", currentVersion, affectedIDs, nil, nil, "")
	}
	return contentHashes, graphHashes, nil
}

// ArtifactProviderSnapshot 读取产出激活图谱的 provider 快照（对齐 mutations.py:284）
func ArtifactProviderSnapshot(payload map[string]any, currentVersion string, affectedIDs []string) (*models.SourceSnapshot, error) {
	snapshot, err := sourceSnapshotFromValue(payload["provider_source_snapshot"])
	if err != nil {
		return nil, raiseMutationError("full_rebuild_required",
			"the active graph has no atomic provider snapshot; call build(force=True)",
			currentVersion, affectedIDs, nil, err, "")
	}
	if strings.TrimSpace(snapshot.ContentHash) == "" {
		return nil, raiseMutationError("full_rebuild_required",
			"the active graph provider snapshot has no content_hash; call build(force=True)",
			currentVersion, affectedIDs, nil, nil, "")
	}
	return snapshot, nil
}

// CanonicalFingerprintsByIdentity 强制稳定内容身份后索引目标库存（对齐 mutations.py:312）
func CanonicalFingerprintsByIdentity(capabilityFingerprints []*models.CapabilityFingerprint, currentVersion string, affectedIDs []string) (map[string]*models.CapabilityFingerprint, error) {
	output := map[string]*models.CapabilityFingerprint{}
	for _, item := range capabilityFingerprints {
		if strings.TrimSpace(item.CapabilityDescriptor.ContentHash) == "" {
			return nil, raiseMutationError("source_snapshot_mismatch",
				fmt.Sprintf("target fingerprint %q has no content_hash", item.CapabilityDescriptor.CapabilityID),
				currentVersion, affectedIDs, nil, nil, "")
		}
		key := CapabilityIdentity(item.CapabilityDescriptor.CapabilityType, item.CapabilityDescriptor.CapabilityID)
		if _, exists := output[key]; exists {
			return nil, raiseMutationError("duplicate_capability",
				fmt.Sprintf("target inventory contains duplicate capability identity %q", key),
				currentVersion, affectedIDs, nil, nil, "")
		}
		output[key] = item
	}
	return output, nil
}

// ValidateContentHashIdentity 拒绝隐藏在未变内容哈希后的图谱变更（对齐 mutations.py:342）
func ValidateContentHashIdentity(currentHashes, currentGraphHashes, targetHashes, targetGraphHashes map[string]string, currentVersion string, affectedIDs []string) error {
	var inconsistent []string
	for key := range currentHashes {
		if _, ok := targetHashes[key]; !ok {
			continue
		}
		if currentHashes[key] == targetHashes[key] && currentGraphHashes[key] != targetGraphHashes[key] {
			inconsistent = append(inconsistent, key)
		}
	}
	if len(inconsistent) > 0 {
		sort.Strings(inconsistent)
		ids := make([]any, 0, len(inconsistent))
		for _, item := range inconsistent {
			ids = append(ids, IdentityCapabilityID(item))
		}
		return raiseMutationError("source_snapshot_mismatch",
			"graph-affecting fields changed without a corresponding content_hash change",
			currentVersion, affectedIDs,
			map[string]any{"inconsistent_capability_ids": ids},
			nil, "inventory_invalid")
	}
	return nil
}

// InventoryChanges 计算精确的 provider 级 add/update/delete 集合（对齐 mutations.py:369）
func InventoryChanges(currentHashes, targetHashes map[string]string) map[string]map[string]bool {
	changes := map[string]map[string]bool{
		"added":   {},
		"updated": {},
		"removed": {},
	}
	for key := range targetHashes {
		if _, ok := currentHashes[key]; !ok {
			changes["added"][key] = true
		}
	}
	for key := range currentHashes {
		target, ok := targetHashes[key]
		if !ok {
			changes["removed"][key] = true
		} else if currentHashes[key] != target {
			changes["updated"][key] = true
		}
	}
	return changes
}

// ValidateMutationAgainstInventory 要求请求批次与 provider 变更集完全一致（对齐 mutations.py:384）
func ValidateMutationAgainstInventory(operation MutationOperation, requestedIDs []string, currentHashes map[string]string, targetByIdentity map[string]*models.CapabilityFingerprint, changes map[string]map[string]bool, currentVersion string, affectedIDs []string) error {
	requestedKeys := map[string]bool{}
	for _, id := range requestedIDs {
		requestedKeys[CapabilityIdentity("skill", id)] = true
	}
	currentKeys := toKeySet(currentHashes)
	targetKeys := toKeySetByIdentity(targetByIdentity)
	switch operation {
	case MutationAdd:
		if err := validateAddMembership(requestedKeys, currentKeys, targetKeys, currentVersion, affectedIDs); err != nil {
			return err
		}
	case MutationUpdate:
		if err := validateUpdateMembership(requestedKeys, currentKeys, targetKeys, currentVersion, affectedIDs); err != nil {
			return err
		}
	default:
		if err := validateDeleteMembership(requestedKeys, currentKeys, targetKeys, currentVersion, affectedIDs); err != nil {
			return err
		}
	}
	expectedChangeName := map[MutationOperation]string{
		MutationAdd: "added", MutationUpdate: "updated", MutationDelete: "removed",
	}[operation]
	if operation == MutationUpdate && !anyChanges(changes) {
		return nil
	}
	unrelated := map[string]bool{}
	for name, values := range changes {
		if name == expectedChangeName {
			continue
		}
		maps.Copy(unrelated, values)
	}
	if setEqual(changes[expectedChangeName], requestedKeys) && len(unrelated) == 0 {
		return nil
	}
	return raiseMutationError("change_set_mismatch",
		"the requested batch does not exactly describe the provider inventory change set",
		currentVersion, affectedIDs,
		map[string]any{
			"requested_capability_ids": identitySorted(requestedKeys),
			"actual_added_ids":         identitySorted(changes["added"]),
			"actual_updated_ids":       identitySorted(changes["updated"]),
			"actual_removed_ids":       identitySorted(changes["removed"]),
		}, nil, "")
}

// GraphDelta 汇总物化的节点与边变化（对齐 mutations.py:533）
func GraphDelta(current, target map[string]any) (*models.GraphMutationDelta, error) {
	currentNodes := map[string]string{}
	for _, item := range toMapSlice(current["nodes"]) {
		if id := strOrEmpty(item["id"]); id != "" {
			currentNodes[id] = CanonicalJSON(item)
		}
	}
	targetNodes := map[string]string{}
	for _, item := range toMapSlice(target["nodes"]) {
		if id := strOrEmpty(item["id"]); id != "" {
			targetNodes[id] = CanonicalJSON(item)
		}
	}
	currentEdges := map[string]bool{}
	for _, item := range toMapSlice(current["edges"]) {
		currentEdges[CanonicalJSON(item)] = true
	}
	targetEdges := map[string]bool{}
	for _, item := range toMapSlice(target["edges"]) {
		targetEdges[CanonicalJSON(item)] = true
	}
	addedNode, updatedNode, removedNode := 0, 0, 0
	for id := range targetNodes {
		if _, ok := currentNodes[id]; !ok {
			addedNode++
		}
	}
	for id := range currentNodes {
		target, ok := targetNodes[id]
		if !ok {
			removedNode++
		} else if currentNodes[id] != target {
			updatedNode++
		}
	}
	addedEdge, removedEdge := 0, 0
	for key := range targetEdges {
		if !currentEdges[key] {
			addedEdge++
		}
	}
	for key := range currentEdges {
		if !targetEdges[key] {
			removedEdge++
		}
	}
	return models.NewGraphMutationDelta(addedNode, updatedNode, removedNode, addedEdge, removedEdge)
}

// MutationResultDict 序列化公开变更结果为稳定工件记录（对齐 mutations.py:562）
func MutationResultDict(result *models.GraphMutationResult) map[string]any {
	diagnostics := make([]any, 0, len(result.Diagnostics))
	for _, item := range result.Diagnostics {
		diagnostics = append(diagnostics, item)
	}
	changed := make([]any, 0, len(result.ChangedCapabilityIDs))
	for _, item := range result.ChangedCapabilityIDs {
		changed = append(changed, item)
	}
	return map[string]any{
		"request_id":             result.RequestID,
		"operation":              result.Operation,
		"status":                 result.Status,
		"previous_version":       result.PreviousVersion,
		"version":                result.Version,
		"source_snapshot_id":     result.SourceSnapshotID,
		"changed_capability_ids": changed,
		"delta": map[string]any{
			"added_node_count":   result.Delta.AddedNodeCount,
			"updated_node_count": result.Delta.UpdatedNodeCount,
			"removed_node_count": result.Delta.RemovedNodeCount,
			"added_edge_count":   result.Delta.AddedEdgeCount,
			"removed_edge_count": result.Delta.RemovedEdgeCount,
		},
		"diagnostics": diagnostics,
	}
}

// MutationResultFromDict 校验并反序列化幂等记录（对齐 mutations.py:584）
func MutationResultFromDict(value any) (*models.GraphMutationResult, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, nil, "")
	}
	operation := strOrEmpty(m["operation"])
	status := strOrEmpty(m["status"])
	if operation != MutationAdd && operation != MutationUpdate && operation != MutationDelete {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, nil, "")
	}
	if status != "published" && status != "noop" {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, nil, "")
	}
	rawDelta, ok := m["delta"].(map[string]any)
	if !ok {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, nil, "")
	}
	rawDiagnostics, ok := m["diagnostics"].([]any)
	if !ok {
		rawDiagnostics = []any{}
	}
	diagnostics := make([]map[string]any, 0, len(rawDiagnostics))
	for _, item := range rawDiagnostics {
		dm, ok := item.(map[string]any)
		if !ok {
			return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, nil, "")
		}
		diagnostics = append(diagnostics, dm)
	}
	changed := make([]string, 0)
	if rawChanged, ok := m["changed_capability_ids"].([]any); ok {
		for _, item := range rawChanged {
			changed = append(changed, strOrEmpty(item))
		}
	}
	delta, err := models.NewGraphMutationDelta(
		toInt(rawDelta["added_node_count"]),
		toInt(rawDelta["updated_node_count"]),
		toInt(rawDelta["removed_node_count"]),
		toInt(rawDelta["added_edge_count"]),
		toInt(rawDelta["removed_edge_count"]),
	)
	if err != nil {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, err, "")
	}
	result, err := models.NewGraphMutationResult(
		strOrEmpty(m["request_id"]), operation, status,
		strOrEmpty(m["previous_version"]), strOrEmpty(m["version"]),
		strOrEmpty(m["source_snapshot_id"]), changed, *delta, diagnostics,
	)
	if err != nil {
		return nil, raiseMutationError("artifact_invalid", "stored graph mutation result is invalid", "", nil, nil, err, "")
	}
	return result, nil
}

// CoerceCanonicalFingerprint 将受支持值收敛为规范指纹模型（对齐 mutations.py:621）
//
// 偏差 D-16-2-f：Python model_dump/to_dict duck-typing 两分支折叠为 ToDict-er 接口。
func CoerceCanonicalFingerprint(value any) (*models.CapabilityFingerprint, error) {
	switch v := value.(type) {
	case *models.CapabilityFingerprint:
		return v, v.Validate()
	case models.CapabilityFingerprint:
		return &v, v.Validate()
	case map[string]any:
		out := &models.CapabilityFingerprint{}
		data, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
		return out, nil
	case interface{ ToDict() map[string]any }:
		out := &models.CapabilityFingerprint{}
		data, err := json.Marshal(v.ToDict())
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, fmt.Errorf("Unsupported capability fingerprint: %T", value)
	}
}

// FingerprintContentHash 使用 provider 内容身份，附确定性旧版构建兜底（对齐 mutations.py:637）
func FingerprintContentHash(fp *fingerprint.Fingerprint) string {
	hash := strings.TrimSpace(fp.ContentHash)
	if hash != "" {
		return hash
	}
	digest, _ := StableSha256(fp.ToInternalDict())
	return digest
}

// BuildProtocolHash 仅哈希图构建协议字段（对齐 mutations.py:643）
func BuildProtocolHash(snapshot map[string]any) (string, error) {
	protocol, _ := snapshot["symphony_graph_build"].(map[string]any)
	if protocol == nil {
		protocol = map[string]any{}
	}
	return StableSha256(protocol)
}

// MutationVersion 派生重试稳定的不可变工件版本（对齐 mutations.py:649）
func MutationVersion(sourceSnapshot *models.SourceSnapshot, requestDigest string) string {
	sourceDigest := nonAlnumPattern.ReplaceAllString(sourceSnapshot.ContentHash, "")
	if len(sourceDigest) > 16 {
		sourceDigest = sourceDigest[:16]
	}
	digestPrefix := requestDigest
	if len(digestPrefix) > 16 {
		digestPrefix = digestPrefix[:16]
	}
	return fmt.Sprintf("mutation-%s-%s", sourceDigest, digestPrefix)
}

// CapabilityIdentity 返回工件元数据使用的无碰撞身份（对齐 mutations.py:656）
func CapabilityIdentity(capabilityType, capabilityID string) string {
	return fmt.Sprintf("%s:%s", capabilityType, capabilityID)
}

// SnapshotStabilityPayload 比较 provider 快照身份时忽略采集时间（对齐 mutations.py:662）
func SnapshotStabilityPayload(snapshot *models.SourceSnapshot) map[string]any {
	data, _ := json.Marshal(snapshot)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	delete(m, "captured_at")
	return m
}

// StableSha256 以规范化编码哈希 JSON 兼容值（对齐 mutations.py:668）
func StableSha256(value any) (string, error) {
	sum := sha256.Sum256([]byte(CanonicalJSON(value)))
	return hex.EncodeToString(sum[:]), nil
}

// RunPrepareArtifact 运行可选的发布前钩子（对齐 mutations.py:674；awaitable 分支 Go 无对应物）
func RunPrepareArtifact(hook PrepareArtifactHook, versionDir string) error {
	if hook == nil {
		return nil
	}
	return hook(versionDir)
}

// RaiseMutationError 抛出带变更恢复元数据的统一 Symphony 错误（对齐 mutations.py:684）
//
// status 参数为空串时取默认 BuildStateInvalid；"inventory_invalid" 映射 InventoryInvalid。
func RaiseMutationError(mutationCode, reason, currentVersion string, affectedIDs []string, details map[string]any, cause error, status string) error {
	return raiseMutationError(mutationCode, reason, currentVersion, affectedIDs, details, cause, status)
}

// CanonicalJSON 确定性序列化供哈希与等值判定（对齐 mutations.py:787）
//
// 偏差 D-16-2-g：Python json.dumps 区分 int/float 字面量，Go 统一数值渲染——
// 哈希仅要求 Go 内自洽，不跨语言比对。
func CanonicalJSON(value any) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// IdentityCapabilityID 解析身份键中的能力标识（对齐 mutations.py:781）
func IdentityCapabilityID(identity string) string {
	if idx := strings.Index(identity, ":"); idx >= 0 {
		return identity[idx+1:]
	}
	return identity
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// coerceValueInventory 值形态库存 coerce（[]any 或 func() ([]any, error) → 类型化列表；
// 对齐 Python Sequence/Callable 分支的 model_validate 语义）
func coerceValueInventory(provider any) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, error) {
	var raw []any
	switch p := provider.(type) {
	case []any:
		raw = p
	case func() ([]any, error):
		items, err := p()
		if err != nil {
			return nil, nil, providerFailed(err)
		}
		raw = items
	default:
		return nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
			"provider returned an invalid capability inventory", nil)
	}
	capabilities := make([]*fingerprint.Fingerprint, 0, len(raw))
	for _, item := range raw {
		fp, err := fingerprint.CoerceFingerprint(item)
		if err != nil {
			return nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
				"provider returned an invalid capability inventory", nil, exception.WithCause(err))
		}
		capabilities = append(capabilities, fp)
	}
	return capabilities, nil, nil
}

// raiseMutationError raiseMutationError 的内部实现（对齐 mutations.py:684 主体）
func raiseMutationError(mutationCode, reason, currentVersion string, affectedIDs []string, details map[string]any, cause error, status string) error {
	affected := make([]any, 0, len(affectedIDs))
	for _, item := range affectedIDs {
		affected = append(affected, item)
	}
	errorDetails := map[string]any{
		"mutation_code":           mutationCode,
		"current_graph_version":   currentVersion,
		"affected_capability_ids": affected,
	}
	for k, v := range details {
		errorDetails[k] = v
	}
	code := exception.StatusComponentSymphonyBuildStateInvalid
	switch status {
	case "inventory_invalid":
		code = exception.StatusComponentSymphonyInventoryInvalid
	case "runtime":
		code = exception.StatusComponentSymphonyBuildRuntimeError
	case "write":
		code = exception.StatusComponentSymphonyArtifactWriteCallFailed
	}
	opts := []exception.ErrorOption{exception.WithMsg(reason), exception.WithDetails(errorDetails)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return exception.BuildError(code, opts...)
}

// loadCompatibleInventory 兼容路径库存加载（对齐 mutations.py:706）
func loadCompatibleInventory(provider any) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, error) {
	capabilitiesProvider, hasCapabilities := provider.(CapabilitiesProvider)
	if !hasCapabilities {
		// 值形态（对齐 Python Sequence/Callable 分支）：就地 coerce 为类型化列表
		return coerceValueInventory(provider)
	}
	snapshotProvider, hasSnapshot := provider.(SnapshotProvider)
	var snapshotBefore *models.SourceSnapshot
	if hasSnapshot {
		raw, err := snapshotProvider.SourceSnapshot()
		if err != nil {
			return nil, nil, providerFailed(err)
		}
		snapshotBefore = raw
	}
	rawCaps, err := capabilitiesProvider.Capabilities()
	if err != nil {
		return nil, nil, providerFailed(err)
	}
	if snapshotBefore == nil {
		return rawCaps, nil, nil
	}
	var snapshotAfter *models.SourceSnapshot
	if hasSnapshot {
		raw, err := snapshotProvider.SourceSnapshot()
		if err != nil {
			return nil, nil, providerFailed(err)
		}
		snapshotAfter = raw
	} else {
		snapshotAfter = snapshotBefore
	}
	if snapshotAfter == nil {
		return rawCaps, nil, nil
	}
	if !maps.Equal(SnapshotStabilityPayload(snapshotBefore), SnapshotStabilityPayload(snapshotAfter)) {
		return nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
			"provider snapshot changed while the capability inventory was being read", nil)
	}
	return rawCaps, snapshotBefore, nil
}

// normalizeInventory 归一化库存（对齐 mutations.py:739）
func normalizeInventory(rawCapabilities []*fingerprint.Fingerprint, providerSnapshot *models.SourceSnapshot, requireAtomic bool) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
	rawItems := make([]any, 0, len(rawCapabilities))
	for _, item := range rawCapabilities {
		rawItems = append(rawItems, item)
	}
	capabilities := make([]*fingerprint.Fingerprint, 0, len(rawCapabilities))
	for _, item := range rawCapabilities {
		fp, err := fingerprint.CoerceFingerprint(item)
		if err != nil {
			return nil, nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
				"provider returned an invalid capability inventory", nil, exception.WithCause(err))
		}
		capabilities = append(capabilities, fp)
	}
	identities := map[string]bool{}
	for _, item := range capabilities {
		if identities[item.ID] {
			return nil, nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
				"capability_id must be unique within a provider snapshot", nil)
		}
		identities[item.ID] = true
	}
	if providerSnapshot != nil && providerSnapshot.CapabilityCount != nil &&
		*providerSnapshot.CapabilityCount != len(capabilities) {
		return nil, nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
			"source snapshot capability_count does not match the inventory", nil)
	}
	var canonical []*models.CapabilityFingerprint
	canonicalFailed := false
	for _, item := range rawItems {
		fp, err := CoerceCanonicalFingerprint(item)
		if err != nil {
			canonicalFailed = true
			break
		}
		canonical = append(canonical, fp)
	}
	if canonicalFailed && requireAtomic {
		return nil, nil, nil, raiseError(exception.StatusComponentSymphonyInventoryInvalid,
			"atomic inventory must contain complete CapabilityFingerprint values", nil)
	}
	if canonicalFailed {
		canonical = nil
	}
	return capabilities, providerSnapshot, canonical, nil
}

// validateAddMembership 新增 Skill 必须不在当前且在目标（对齐 mutations.py:443）
func validateAddMembership(requestedKeys, currentKeys, targetKeys map[string]bool, currentVersion string, affectedIDs []string) error {
	for key := range requestedKeys {
		if currentKeys[key] {
			return raiseMutationError("already_exists",
				fmt.Sprintf("Skill %q already exists in the active graph", IdentityCapabilityID(key)),
				currentVersion, affectedIDs, nil, nil, "")
		}
	}
	var missing []string
	for key := range requestedKeys {
		if !targetKeys[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return raiseMutationError("change_set_mismatch",
			"added Skills are missing from the target inventory",
			currentVersion, affectedIDs,
			map[string]any{"missing_target_ids": identitySorted(toSet(missing))}, nil, "")
	}
	return nil
}

// validateUpdateMembership 更新 Skill 必须同时在当前与目标（对齐 mutations.py:473）
func validateUpdateMembership(requestedKeys, currentKeys, targetKeys map[string]bool, currentVersion string, affectedIDs []string) error {
	var missingCurrent []string
	for key := range requestedKeys {
		if !currentKeys[key] {
			missingCurrent = append(missingCurrent, key)
		}
	}
	if len(missingCurrent) > 0 {
		minKey := minString(missingCurrent)
		return raiseMutationError("not_found",
			fmt.Sprintf("Skill %q does not exist in the active graph", IdentityCapabilityID(minKey)),
			currentVersion, affectedIDs, nil, nil, "")
	}
	var missingTarget []string
	for key := range requestedKeys {
		if !targetKeys[key] {
			missingTarget = append(missingTarget, key)
		}
	}
	if len(missingTarget) > 0 {
		return raiseMutationError("change_set_mismatch",
			"updated Skills are missing from the target inventory",
			currentVersion, affectedIDs,
			map[string]any{"missing_target_ids": identitySorted(toSet(missingTarget))}, nil, "")
	}
	return nil
}

// validateDeleteMembership 删除 Skill 必须在当前且不在目标（对齐 mutations.py:503）
func validateDeleteMembership(requestedKeys, currentKeys, targetKeys map[string]bool, currentVersion string, affectedIDs []string) error {
	var missingCurrent []string
	for key := range requestedKeys {
		if !currentKeys[key] {
			missingCurrent = append(missingCurrent, key)
		}
	}
	if len(missingCurrent) > 0 {
		minKey := minString(missingCurrent)
		return raiseMutationError("not_found",
			fmt.Sprintf("Skill %q does not exist in the active graph", IdentityCapabilityID(minKey)),
			currentVersion, affectedIDs, nil, nil, "")
	}
	var stillPresent []string
	for key := range requestedKeys {
		if targetKeys[key] {
			stillPresent = append(stillPresent, key)
		}
	}
	if len(stillPresent) > 0 {
		return raiseMutationError("change_set_mismatch",
			"deleted Skills are still present in the target inventory",
			currentVersion, affectedIDs,
			map[string]any{"present_target_ids": identitySorted(toSet(stillPresent))}, nil, "")
	}
	return nil
}

// sourceSnapshotFromValue 从任意值解析 SourceSnapshot（对齐 SourceSnapshot.model_validate）
func sourceSnapshotFromValue(value any) (*models.SourceSnapshot, error) {
	switch v := value.(type) {
	case *models.SourceSnapshot:
		return v, nil
	case models.SourceSnapshot:
		return &v, nil
	case map[string]any:
		data, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out := &models.SourceSnapshot{}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, fmt.Errorf("invalid source snapshot: %T", value)
	}
}

// providerFailed provider 失败包装（对齐 COMPONENT_SYMPHONY_BUILD_RUNTIME_ERROR 分支）
func providerFailed(err error) error {
	return raiseError(exception.StatusComponentSymphonyBuildRuntimeError,
		fmt.Sprintf("capability provider failed (%T)", err), nil, exception.WithCause(err))
}

// toMapSlice any → []map[string]any
func toMapSlice(value any) []map[string]any {
	raw, _ := value.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// toStringMap map[string]any → map[string]string（对齐 {str(k): str(v or "")}）
func toStringMap(raw map[string]any) map[string]string {
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = strOrEmpty(v)
	}
	return out
}

// allNonEmpty 全值非空
func allNonEmpty(m map[string]string) bool {
	for _, v := range m {
		if v == "" {
			return false
		}
	}
	return true
}

// toKeySet map[string]string → set
func toKeySet(m map[string]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// toKeySetByIdentity map[string]*CapabilityFingerprint → set
func toKeySetByIdentity(m map[string]*models.CapabilityFingerprint) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// toSet 列表 → set
func toSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

// setEqual 集合相等
func setEqual(a, b map[string]bool) bool {
	return maps.Equal(a, b)
}

// anyChanges 任一变更集非空
func anyChanges(changes map[string]map[string]bool) bool {
	for _, values := range changes {
		if len(values) > 0 {
			return true
		}
	}
	return false
}

// identitySorted 身份集升序 capability_id 列表
func identitySorted(keys map[string]bool) []any {
	ids := make([]string, 0, len(keys))
	for key := range keys {
		ids = append(ids, IdentityCapabilityID(key))
	}
	sort.Strings(ids)
	out := make([]any, 0, len(ids))
	for _, item := range ids {
		out = append(out, item)
	}
	return out
}

// dedupSorted 去重升序
func dedupSorted(items []string) []string {
	set := toSet(items)
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// minString 最小字符串（对齐 Python min(...)）
func minString(items []string) string {
	out := items[0]
	for _, item := range items[1:] {
		if item < out {
			out = item
		}
	}
	return out
}

// toInt any → int（对齐 int(v or 0)）
func toInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return 0
	}
}

// toAnySlice string 列表 → any 列表
func toAnySlice(items []string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

// asBaseError BaseError 断言（对齐 fingerprint 包同名助手）
func asBaseError(err error, target **exception.BaseError) bool {
	base, ok := err.(*exception.BaseError)
	if ok {
		*target = base
	}
	return ok
}

// isNotFound 缺工件判定（对齐 FileNotFoundError 分支）
func isNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Missing Symphony graph artifact")
}
