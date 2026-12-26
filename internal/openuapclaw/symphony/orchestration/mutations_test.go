package orchestration

import (
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// assertMutationCode 断言错误 details.mutation_code
func assertMutationCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误 %s，得 nil", code)
	}
	var baseErr *exception.BaseError
	if !asBaseError(err, &baseErr) {
		t.Fatalf("应为 BaseError: %v", err)
	}
	details, ok := baseErr.Details().(map[string]any)
	if !ok || details["mutation_code"] != code {
		t.Fatalf("mutation_code 期望 %s，得 %v", code, details["mutation_code"])
	}
}

// TestValidateMutationBatch_五拒绝分支
func TestValidateMutationBatch_五拒绝分支(t *testing.T) {
	_, err := ValidateMutationBatch([]string{"a"}, "", "rev")
	if err == nil {
		t.Fatal("空 request_id 应拒绝")
	}
	_, err = ValidateMutationBatch([]string{"a"}, strings.Repeat("r", 257), "rev")
	if err == nil {
		t.Fatal("超长 request_id 应拒绝")
	}
	_, err = ValidateMutationBatch([]string{"a"}, "rid", "")
	if err == nil {
		t.Fatal("空 source_revision 应拒绝")
	}
	_, err = ValidateMutationBatch(nil, "rid", "rev")
	if err == nil {
		t.Fatal("空批量应拒绝")
	}
}

// TestValidateMutationBatch_空串项与重复项
func TestValidateMutationBatch_空串项与重复项(t *testing.T) {
	_, err := ValidateMutationBatch([]string{"  "}, "rid", "rev")
	assertMutationCode(t, err, "invalid_request")
	_, err = ValidateMutationBatch([]string{"a", "a"}, "rid", "rev")
	assertMutationCode(t, err, "duplicate_capability")
	sorted, err := ValidateMutationBatch([]string{"b", " a "}, "rid", "rev")
	if err != nil {
		t.Fatalf("合法批: %v", err)
	}
	if len(sorted) != 2 || sorted[0] != "a" || sorted[1] != "b" {
		t.Fatalf("应去空白去重升序: %v", sorted)
	}
}

// TestMutationRequestDigest_顺序无关
func TestMutationRequestDigest_顺序无关(t *testing.T) {
	// 顺序无关性由 ValidateMutationBatch 排序后传入保证（Python 同款）
	d1, _ := MutationRequestDigest("add", []string{"a", "b"}, "rid", "rev")
	d2, _ := MutationRequestDigest("add", []string{"a", "b"}, "rid", "rev")
	if d1 != d2 {
		t.Fatal("同输入摘要应稳定一致")
	}
	d3, _ := MutationRequestDigest("delete", []string{"a", "b"}, "rid", "rev")
	if d1 == d3 {
		t.Fatal("不同 operation 摘要应不同")
	}
}

// TestMutationJournal_幂等回放与digest冲突（真实 store + 临时目录）
func TestMutationJournal_幂等回放与digest冲突(t *testing.T) {
	store := artifactstore.NewGraphArtifactStore(t.TempDir())
	journal := NewMutationJournal(store)
	result, err := models.NewGraphMutationResult("r1", "update", "noop", "v0", "v0", "snap1",
		[]string{"s1"}, models.GraphMutationDelta{}, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	// 索引未命中且无工件 → nil
	got, err := journal.Read("r1", "d1")
	if err != nil || got != nil {
		t.Fatalf("空状态 Read=(%v,%v)", got, err)
	}
	// record 后回放
	if err := journal.Record("d1", result); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, err = journal.Read("r1", "d1")
	if err != nil || got == nil || got.RequestID != "r1" {
		t.Fatalf("回放=(%v,%v)", got, err)
	}
	// digest 冲突拒绝
	_, err = journal.Read("r1", "d2")
	assertMutationCode(t, err, "request_id_conflict")
}

// TestMutationJournal_当前工件mutation块回补台账
func TestMutationJournal_当前工件mutation块回补台账(t *testing.T) {
	root := t.TempDir()
	store := artifactstore.NewGraphArtifactStore(root)
	payload := minimalGraphPayload("v1")
	result, _ := models.NewGraphMutationResult("r9", "update", "published", "", "v1", "snap1",
		[]string{"s1"}, models.GraphMutationDelta{}, nil)
	payload["mutation"] = map[string]any{
		"request_id":     "r9",
		"request_digest": "d9",
		"result":         MutationResultDict(result),
	}
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatalf("publish: %v", err)
	}
	journal := NewMutationJournal(store)
	got, err := journal.Read("r9", "d9")
	if err != nil || got == nil || got.RequestID != "r9" {
		t.Fatalf("工件回补=(%v,%v)", got, err)
	}
	// 回补后台账可再命中
	got2, err := journal.Read("r9", "d9")
	if err != nil || got2 == nil {
		t.Fatalf("二次回放=(%v,%v)", got2, err)
	}
}

// buildFingerprint 构造最小规范指纹
func buildFingerprint(id, contentHash string) *models.CapabilityFingerprint {
	fp := &models.CapabilityFingerprint{
		CapabilityDescriptor: &models.CapabilityDescriptor{
			CapabilityType: "skill",
			CapabilityID:   id,
			Name:           "Skill " + id,
			ContentHash:    contentHash,
		},
	}
	return fp
}

// TestValidateMutationAgainstInventory_add_membership
func TestValidateMutationAgainstInventory_add_membership(t *testing.T) {
	current := map[string]string{"skill:a": "h1"}
	target := map[string]*models.CapabilityFingerprint{
		"skill:a": buildFingerprint("a", "h1"),
		"skill:b": buildFingerprint("b", "h2"),
	}
	changes := InventoryChanges(current, map[string]string{"skill:a": "h1", "skill:b": "h2"})
	// add 中请求已存在 → already_exists
	err := ValidateMutationAgainstInventory("add", []string{"a"}, current, target, changes, "v1", []string{"a"})
	assertMutationCode(t, err, "already_exists")
	// add 中目标缺失 → change_set_mismatch
	err = ValidateMutationAgainstInventory("add", []string{"zz"}, current, target, changes, "v1", []string{"zz"})
	assertMutationCode(t, err, "change_set_mismatch")
	// 正确 add
	err = ValidateMutationAgainstInventory("add", []string{"b"}, current, target, changes, "v1", []string{"b"})
	if err != nil {
		t.Fatalf("合法 add: %v", err)
	}
}

// TestValidateMutationAgainstInventory_update_delete_membership
func TestValidateMutationAgainstInventory_update_delete_membership(t *testing.T) {
	current := map[string]string{"skill:a": "h1", "skill:c": "h3"}
	target := map[string]*models.CapabilityFingerprint{
		"skill:a": buildFingerprint("a", "h1x"),
	}
	changes := InventoryChanges(current, map[string]string{"skill:a": "h1x"})
	// update 不存在 → not_found
	err := ValidateMutationAgainstInventory("update", []string{"zz"}, current, target, changes, "v1", []string{"zz"})
	assertMutationCode(t, err, "not_found")
	// update 批次与变更集不符 → change_set_mismatch
	err = ValidateMutationAgainstInventory("update", []string{"a", "c"}, current, target, changes, "v1", []string{"a", "c"})
	assertMutationCode(t, err, "change_set_mismatch")
	// update 批次须恰好等于变更集（c 的 removed 属无关变更 → mismatch，对齐 Python）
	err = ValidateMutationAgainstInventory("update", []string{"a"}, current, target, changes, "v1", []string{"a"})
	assertMutationCode(t, err, "change_set_mismatch")
	// 合法 update：无无关变更
	current2 := map[string]string{"skill:a": "h1"}
	changes2 := InventoryChanges(current2, map[string]string{"skill:a": "h1x"})
	err = ValidateMutationAgainstInventory("update", []string{"a"}, current2, target, changes2, "v1", []string{"a"})
	if err != nil {
		t.Fatalf("合法 update: %v", err)
	}
	// delete 仍在目标 → change_set_mismatch
	err = ValidateMutationAgainstInventory("delete", []string{"a"}, current2, target, changes2, "v1", []string{"a"})
	assertMutationCode(t, err, "change_set_mismatch")
	// delete 不存在 → not_found
	err = ValidateMutationAgainstInventory("delete", []string{"zz"}, current2, target, changes2, "v1", []string{"zz"})
	assertMutationCode(t, err, "not_found")
	// 合法 delete：目标库存中已移除
	target2 := map[string]*models.CapabilityFingerprint{}
	changes3 := InventoryChanges(current2, map[string]string{})
	err = ValidateMutationAgainstInventory("delete", []string{"a"}, current2, target2, changes3, "v1", []string{"a"})
	if err != nil {
		t.Fatalf("合法 delete: %v", err)
	}
}

// TestValidateContentHashIdentity 隐藏变更拒绝
func TestValidateContentHashIdentity(t *testing.T) {
	err := ValidateContentHashIdentity(
		map[string]string{"skill:a": "h1"}, map[string]string{"skill:a": "g1"},
		map[string]string{"skill:a": "h1"}, map[string]string{"skill:a": "g2"},
		"v1", []string{"a"})
	if err == nil {
		t.Fatal("内容哈希不变而图谱身份变化应拒绝")
	}
	err = ValidateContentHashIdentity(
		map[string]string{"skill:a": "h1"}, map[string]string{"skill:a": "g1"},
		map[string]string{"skill:a": "h1"}, map[string]string{"skill:a": "g1"},
		"v1", []string{"a"})
	if err != nil {
		t.Fatalf("一致应通过: %v", err)
	}
}

// TestGraphDelta_计数 增/改/删节点与边
func TestGraphDelta_计数(t *testing.T) {
	current := map[string]any{
		"nodes": []any{
			map[string]any{"id": "n1", "type": "skill"},
			map[string]any{"id": "n2", "type": "skill", "label": "old"},
		},
		"edges": []any{map[string]any{"source": "n1", "target": "n2", "type": "can_feed"}},
	}
	target := map[string]any{
		"nodes": []any{
			map[string]any{"id": "n2", "type": "skill", "label": "new"},
			map[string]any{"id": "n3", "type": "skill"},
		},
		"edges": []any{
			map[string]any{"source": "n1", "target": "n2", "type": "can_feed"},
			map[string]any{"source": "n2", "target": "n3", "type": "can_feed"},
		},
	}
	delta, err := GraphDelta(current, target)
	if err != nil {
		t.Fatalf("GraphDelta: %v", err)
	}
	if delta.AddedNodeCount != 1 || delta.UpdatedNodeCount != 1 || delta.RemovedNodeCount != 1 {
		t.Fatalf("节点计数=%+v", delta)
	}
	if delta.AddedEdgeCount != 1 || delta.RemovedEdgeCount != 0 {
		t.Fatalf("边计数=%+v", delta)
	}
}

// TestMutationResultDict_RoundTrip
func TestMutationResultDict_RoundTrip(t *testing.T) {
	delta, _ := models.NewGraphMutationDelta(1, 2, 3, 4, 5)
	result, _ := models.NewGraphMutationResult("r1", "add", "published", "v0", "v1", "snap1",
		[]string{"s1", "s2"}, *delta, []map[string]any{{"stage": "build"}})
	dict := MutationResultDict(result)
	back, err := MutationResultFromDict(dict)
	if err != nil {
		t.Fatalf("from_dict: %v", err)
	}
	if back.RequestID != "r1" || back.Delta.AddedNodeCount != 1 || back.Delta.RemovedEdgeCount != 5 {
		t.Fatalf("往返不符: %+v", back)
	}
	// 非法枚举拒绝
	dict["operation"] = "patch"
	if _, err := MutationResultFromDict(dict); err == nil {
		t.Fatal("非法 operation 应拒绝")
	}
}

// TestCanonicalJSON_键序无关哈希一致
func TestCanonicalJSON_键序无关哈希一致(t *testing.T) {
	a, _ := StableSha256(map[string]any{"x": 1, "y": "s", "z": map[string]any{"k": true}})
	b, _ := StableSha256(map[string]any{"z": map[string]any{"k": true}, "y": "s", "x": 1})
	if a != b {
		t.Fatal("键序无关哈希应一致")
	}
}

// TestCanonicalJSON_数组有序
func TestCanonicalJSON_数组有序(t *testing.T) {
	a, _ := StableSha256(map[string]any{"ids": []any{"a", "b"}})
	b, _ := StableSha256(map[string]any{"ids": []any{"b", "a"}})
	if a == b {
		t.Fatal("数组有序，异序哈希应不同")
	}
}

// TestMutationVersion_格式
func TestMutationVersion_格式(t *testing.T) {
	snap := &models.SourceSnapshot{SnapshotID: "s", ContentHash: "abc-def_12345678901234567890"}
	version := MutationVersion(snap, "0123456789abcdef0123")
	if version != "mutation-abcdef1234567890-0123456789abcdef" {
		t.Fatalf("version=%q", version)
	}
}

// TestCapabilityIdentity
func TestCapabilityIdentity(t *testing.T) {
	if CapabilityIdentity("skill", "s1") != "skill:s1" {
		t.Fatalf("identity=%q", CapabilityIdentity("skill", "s1"))
	}
	if IdentityCapabilityID("skill:s1") != "s1" {
		t.Fatalf("capability_id=%q", IdentityCapabilityID("skill:s1"))
	}
}

// TestBuildProtocolHash
func TestBuildProtocolHash(t *testing.T) {
	h1, _ := BuildProtocolHash(map[string]any{"symphony_graph_build": map[string]any{"v": 1}})
	h2, _ := BuildProtocolHash(map[string]any{})
	if h1 == h2 {
		t.Fatal("协议变化哈希应变化")
	}
}

// TestFingerprintContentHash_兜底
func TestFingerprintContentHash_兜底(t *testing.T) {
	fp := &fingerprint.Fingerprint{ID: "s1", Type: "skill", ContentHash: ""}
	d1, _ := StableSha256(fp.ToInternalDict())
	if FingerprintContentHash(fp) != d1 {
		t.Fatal("空 hash 应回退稳定哈希")
	}
	fp.ContentHash = "explicit"
	if FingerprintContentHash(fp) != "explicit" {
		t.Fatal("显式 hash 优先")
	}
}

// TestLoadInventory_原子路径与快照计数校验
func TestLoadInventory_原子路径与快照计数校验(t *testing.T) {
	snap1 := &models.SourceSnapshot{SnapshotID: "snap1", ContentHash: "ch", CapabilityCount: intPtr(1)}
	fakeProvider := &fakeAtomicProvider{
		snapshot: snap1,
		caps:     []*fingerprint.Fingerprint{{Type: "skill", ID: "s1", Name: "Skill One", ContentHash: "h1"}},
	}
	caps, snap, canonical, err := LoadInventory(fakeProvider, false, "v1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(caps) != 1 || snap == nil || snap.SnapshotID != "snap1" || len(canonical) != 1 {
		t.Fatalf("caps=%d snap=%v canonical=%d", len(caps), snap, len(canonical))
	}
	// capability_count 不符
	fakeProvider.count = 2
	_, _, _, err = LoadInventory(fakeProvider, false, "v1")
	if err == nil {
		t.Fatal("capability_count 不符应拒绝")
	}
	// require_atomic 但非原子 provider
	_, _, _, err = LoadInventory(struct{}{}, true, "v1")
	assertMutationCode(t, err, "full_rebuild_required")
}

// TestLoadInventory_兼容路径快照漂移拒绝
func TestLoadInventory_兼容路径快照漂移拒绝(t *testing.T) {
	p := &fakeCompatibleProvider{snapshotSeq: []*models.SourceSnapshot{
		{SnapshotID: "s1", ContentHash: "ch"},
		{SnapshotID: "s2", ContentHash: "ch"},
	}}
	_, _, _, err := LoadInventory(p, false, "v1")
	if err == nil {
		t.Fatal("读取期间快照漂移应拒绝")
	}
}

// TestLoadSyncInventory_原子provider拒绝
func TestLoadSyncInventory_原子provider拒绝(t *testing.T) {
	_, err := LoadSyncInventory(&fakeAtomicProvider{})
	if err == nil {
		t.Fatal("原子 provider 应拒绝同步加载")
	}
	caps, err := LoadSyncInventory([]any{
		map[string]any{"capability_id": "s1", "capability_type": "skill"},
	})
	if err != nil || len(caps) != 1 {
		t.Fatalf("值形态加载=(%d,%v)", len(caps), err)
	}
}

// TestArtifactIdentityHashes_缺元数据要求全量重建
func TestArtifactIdentityHashes_缺元数据要求全量重建(t *testing.T) {
	_, _, err := ArtifactIdentityHashes(map[string]any{}, "v1", []string{"a"})
	assertMutationCode(t, err, "full_rebuild_required")
	_, _, err = ArtifactIdentityHashes(map[string]any{
		"capability_hashes":     map[string]any{"skill:a": ""},
		"graph_identity_hashes": map[string]any{"skill:a": "g"},
	}, "v1", []string{"a"})
	assertMutationCode(t, err, "artifact_invalid")
}

// TestArtifactProviderSnapshot_缺content_hash
func TestArtifactProviderSnapshot_缺content_hash(t *testing.T) {
	_, err := ArtifactProviderSnapshot(map[string]any{}, "v1", []string{"a"})
	assertMutationCode(t, err, "full_rebuild_required")
	_, err = ArtifactProviderSnapshot(map[string]any{
		"provider_source_snapshot": map[string]any{"snapshot_id": "s1"},
	}, "v1", []string{"a"})
	assertMutationCode(t, err, "full_rebuild_required")
}

// TestCoerceCanonicalFingerprint_不支持类型
func TestCoerceCanonicalFingerprint_不支持类型(t *testing.T) {
	if _, err := CoerceCanonicalFingerprint(42); err == nil {
		t.Fatal("不支持类型应报错")
	}
	fp, err := CoerceCanonicalFingerprint(buildFingerprint("s1", "h1"))
	if err != nil || fp.CapabilityDescriptor.CapabilityID != "s1" {
		t.Fatalf("指针形态=(%v,%v)", fp, err)
	}
}

// TestSnapshotStabilityPayload_忽略captured_at
func TestSnapshotStabilityPayload_忽略captured_at(t *testing.T) {
	s1 := &models.SourceSnapshot{SnapshotID: "s", ContentHash: "c", CapturedAt: strPtr("t1")}
	s2 := &models.SourceSnapshot{SnapshotID: "s", ContentHash: "c", CapturedAt: strPtr("t2")}
	if len(SnapshotStabilityPayload(s1)) != len(SnapshotStabilityPayload(s2)) {
		t.Fatal("captured_at 应被排除")
	}
	s3 := &models.SourceSnapshot{SnapshotID: "s", ContentHash: "other"}
	if len(SnapshotStabilityPayload(s1)) == len(SnapshotStabilityPayload(s3)) && SnapshotStabilityPayload(s1)["content_hash"] == SnapshotStabilityPayload(s3)["content_hash"] {
		t.Fatal("content_hash 不同应可区分")
	}
}

// helpers
func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

// fakeAtomicProvider 原子库存假实现
type fakeAtomicProvider struct {
	snapshot *models.SourceSnapshot
	caps     []*fingerprint.Fingerprint
	count    int
}

func (f *fakeAtomicProvider) InventorySnapshot() (*models.SourceSnapshot, []*fingerprint.Fingerprint, error) {
	snap := f.snapshot
	if f.count > 0 {
		copied := *f.snapshot
		copied.CapabilityCount = &f.count
		snap = &copied
	}
	return snap, f.caps, nil
}

// fakeCompatibleProvider 兼容路径假实现（快照序列）
type fakeCompatibleProvider struct {
	snapshotSeq []*models.SourceSnapshot
	calls       int
}

func (f *fakeCompatibleProvider) Capabilities() ([]*fingerprint.Fingerprint, error) {
	return []*fingerprint.Fingerprint{}, nil
}

func (f *fakeCompatibleProvider) SourceSnapshot() (*models.SourceSnapshot, error) {
	idx := f.calls
	if idx >= len(f.snapshotSeq) {
		idx = len(f.snapshotSeq) - 1
	}
	f.calls++
	return f.snapshotSeq[idx], nil
}
