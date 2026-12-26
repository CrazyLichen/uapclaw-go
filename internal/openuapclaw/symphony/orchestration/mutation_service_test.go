package orchestration

import (
	"context"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"sync"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// fakeMatcher 匹配器替身（缝：MatcherFactory）
type fakeMatcher struct{}

func (f *fakeMatcher) IdentityMetadata() (map[string]any, error) {
	return map[string]any{"model": "fake"}, nil
}

// fakeBuilder GraphPayloadBuilder 替身（缝 1：GraphBuildFn）
type fakeBuilder struct {
	payload map[string]any
	err     error
}

func (f *fakeBuilder) build(_ context.Context, req BuildPayloadRequest) (map[string]any, []map[string]any, error) {
	if f.err != nil {
		return nil, nil, f.err
	}
	return f.payload, []map[string]any{{"stage": "match"}}, nil
}

// fakeInventory 原子库存替身（缝：InventoryLoader）
type fakeInventory struct {
	caps      []*fingerprint.Fingerprint
	snapshot  *models.SourceSnapshot
	canonical []*models.CapabilityFingerprint
}

func (f *fakeInventory) load(context.Context) ([]*fingerprint.Fingerprint, *models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
	return f.caps, f.snapshot, f.canonical, nil
}

// testProtocolHash 测试工厂构建协议的稳定哈希
func testProtocolHash() string {
	// BuildProtocolHash 仅哈希 symphony_graph_build 内层（对齐 mutations.py:646）
	digest, _ := StableSha256(map[string]any{"matcher": map[string]any{"model": "fake"}})
	return digest
}

// buildInitialArtifact 预置含完整变更元数据的初始工件
func buildInitialArtifact(t *testing.T, root string, skills []string) {
	t.Helper()
	store := artifactstore.NewGraphArtifactStore(root)
	nodes := []any{}
	hashes := map[string]any{}
	graphHashes := map[string]any{}
	caps := []any{}
	for _, id := range skills {
		nodes = append(nodes, map[string]any{"id": "skill:" + id, "type": "skill", "label": id})
		hashes["skill:"+id] = "hash-" + id
		// 与 CanonicalFingerprintsByIdentity 的 GraphIdentityDict 哈希保持一致
		digest, _ := StableSha256(buildFingerprint(id, "hash-"+id).GraphIdentityDict())
		graphHashes["skill:"+id] = digest
		caps = append(caps, map[string]any{
			"capability_id": id, "capability_type": "skill", "name": "Skill " + id,
		})
	}
	payload := map[string]any{
		"schema_version":           "1.0",
		"version":                  "base",
		"generated_at":             "2026-12-12T00:00:00Z",
		"nodes":                    nodes,
		"edges":                    []any{},
		"capabilities":             caps,
		"lookup":                   map[string]any{},
		"capability_hashes":        hashes,
		"graph_identity_hashes":    graphHashes,
		"build_protocol_hash":      testProtocolHash(),
		"provider_source_snapshot": map[string]any{"snapshot_id": "snap-base", "content_hash": "ch-base"},
	}
	if _, err := store.Publish(payload, "base"); err != nil {
		t.Fatalf("预置工件: %v", err)
	}
}

// newTestCoordinator 组装真实链协调器
func newTestCoordinator(t *testing.T, root string, inv *fakeInventory, builder *fakeBuilder) *GraphMutationCoordinator {
	t.Helper()
	store := artifactstore.NewGraphArtifactStore(root)
	journal := NewMutationJournal(store)
	return NewGraphMutationCoordinator(
		store, journal, &sync.Mutex{}, true,
		inv.load,
		func(context.Context, []*fingerprint.Fingerprint, bool) (Matcher, error) { return &fakeMatcher{}, nil },
		func(_ context.Context, _ []*fingerprint.Fingerprint, identityMetadata map[string]any, _ *models.SourceSnapshot) (map[string]any, error) {
			return map[string]any{"symphony_graph_build": map[string]any{"matcher": identityMetadata}}, nil
		},
		builder.build,
		nil,
	)
}

// buildCanonicalFingerprints 由 id 列表构造规范指纹（graph_identity 与预置工件一致）
func buildCanonicalFingerprints(skills []string) []*models.CapabilityFingerprint {
	out := make([]*models.CapabilityFingerprint, 0, len(skills))
	for _, id := range skills {
		out = append(out, buildFingerprint(id, "hash-"+id))
	}
	return out
}

// fingerprintListFromIDs 转归一化指纹列表
func fingerprintListFromIDs(skills []string) []*fingerprint.Fingerprint {
	out := make([]*fingerprint.Fingerprint, 0, len(skills))
	for _, id := range skills {
		out = append(out, &fingerprint.Fingerprint{ID: id, Type: "skill", Name: "Skill " + id, ContentHash: "hash-" + id})
	}
	return out
}

// TestGraphMutationCoordinator_Mutate_真实发布全链
func TestGraphMutationCoordinator_Mutate_真实发布全链(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{payload: map[string]any{
		"nodes": []any{
			map[string]any{"id": "skill:a", "type": "skill", "label": "a"},
			map[string]any{"id": "skill:b", "type": "skill", "label": "b"},
		},
		"edges": []any{map[string]any{"source": "skill:a", "target": "skill:b", "type": "can_feed"}},
	}}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a", "b"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a", "b"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	result, err := c.Mutate(context.Background(), MutationAdd, []string{"b"}, "req-1", "snap-base")
	if err != nil {
		t.Fatalf("mutate: %v", err)
	}
	if result.Status != "published" {
		t.Fatalf("status=%q", result.Status)
	}
	if result.PreviousVersion != "base" || result.Version == "base" {
		t.Fatalf("版本推进不符: %q → %q", result.PreviousVersion, result.Version)
	}
	if result.Delta.AddedNodeCount != 1 || result.Delta.AddedEdgeCount != 1 {
		t.Fatalf("delta=%+v", result.Delta)
	}
	// 幂等回放：同 request_id 同 digest
	replay, err := c.Mutate(context.Background(), MutationAdd, []string{"b"}, "req-1", "snap-base")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if replay.Version != result.Version || replay.Status != "published" {
		t.Fatalf("回放不符: %+v", replay)
	}
	// 同 request_id 异 digest 拒绝
	_, err = c.Mutate(context.Background(), MutationAdd, []string{"c"}, "req-1", "snap-base")
	assertMutationCode(t, err, "request_id_conflict")
}

// TestGraphMutationCoordinator_noop短路
func TestGraphMutationCoordinator_noop短路(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	result, err := c.Mutate(context.Background(), MutationUpdate, []string{"a"}, "req-n", "snap-base")
	if err != nil {
		t.Fatalf("mutate: %v", err)
	}
	if result.Status != "noop" || result.Version != "base" {
		t.Fatalf("noop 结果=%+v", result)
	}
}

// TestGraphMutationCoordinator_sourceRevision不匹配
func TestGraphMutationCoordinator_sourceRevision不匹配(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	_, err := c.Mutate(context.Background(), MutationUpdate, []string{"a"}, "req-x", "snap-other")
	assertMutationCode(t, err, "source_snapshot_mismatch")
}

// TestGraphMutationCoordinator_buildProtocolHash变更要求全量重建
func TestGraphMutationCoordinator_buildProtocolHash变更要求全量重建(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	_ = newTestCoordinator(t, root, inv, builder)
	// 替换工厂产出的构建协议 → 与激活工件 proto-1 不一致
	store := artifactstore.NewGraphArtifactStore(root)
	journal := NewMutationJournal(store)
	protoChanged := NewGraphMutationCoordinator(
		store, journal, &sync.Mutex{}, true,
		inv.load,
		func(context.Context, []*fingerprint.Fingerprint, bool) (Matcher, error) { return &fakeMatcher{}, nil },
		func(context.Context, []*fingerprint.Fingerprint, map[string]any, *models.SourceSnapshot) (map[string]any, error) {
			return map[string]any{"symphony_graph_build": map[string]any{"version": "changed"}}, nil
		},
		builder.build,
		nil,
	)
	_, err := protoChanged.Mutate(context.Background(), MutationUpdate, []string{"a"}, "req-p", "snap-base")
	assertMutationCode(t, err, "full_rebuild_required")
}

// TestGraphMutationCoordinator_add_membership_already_exists
func TestGraphMutationCoordinator_add_membership_already_exists(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	_, err := c.Mutate(context.Background(), MutationAdd, []string{"a"}, "req-e", "snap-base")
	assertMutationCode(t, err, "already_exists")
}

// TestGraphMutationCoordinator_delete_membership_not_found
func TestGraphMutationCoordinator_delete_membership_not_found(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	_, err := c.Mutate(context.Background(), MutationDelete, []string{"zz"}, "req-d", "snap-base")
	assertMutationCode(t, err, "not_found")
}

// TestGraphMutationCoordinator_无激活图要求全量重建
func TestGraphMutationCoordinator_无激活图要求全量重建(t *testing.T) {
	root := t.TempDir()
	builder := &fakeBuilder{}
	inv := &fakeInventory{
		snapshot:  &models.SourceSnapshot{SnapshotID: "s", ContentHash: "c"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	_, err := c.Mutate(context.Background(), MutationAdd, []string{"a"}, "req-nf", "s")
	assertMutationCode(t, err, "full_rebuild_required")
}

// TestGraphMutationCoordinator_模型不可用要求全量重建
func TestGraphMutationCoordinator_模型不可用要求全量重建(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	store := artifactstore.NewGraphArtifactStore(root)
	journal := NewMutationJournal(store)
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a"}),
	}
	c := NewGraphMutationCoordinator(store, journal, &sync.Mutex{}, false, inv.load,
		func(context.Context, []*fingerprint.Fingerprint, bool) (Matcher, error) { return &fakeMatcher{}, nil },
		func(context.Context, []*fingerprint.Fingerprint, map[string]any, *models.SourceSnapshot) (map[string]any, error) {
			return map[string]any{}, nil
		},
		(&fakeBuilder{}).build, nil)
	_, err := c.Mutate(context.Background(), MutationUpdate, []string{"a"}, "req-m", "snap-base")
	assertMutationCode(t, err, "full_rebuild_required")
}

// TestGraphMutationCoordinator_builder非BaseError分类为matcher_failed
func TestGraphMutationCoordinator_builder非BaseError分类为matcher_failed(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{err: context.DeadlineExceeded}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a", "b"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a", "b"}),
	}
	c := newTestCoordinator(t, root, inv, builder)
	_, err := c.Mutate(context.Background(), MutationAdd, []string{"b"}, "req-f", "snap-base")
	assertMutationCode(t, err, "matcher_failed")
}

// TestGraphMutationCoordinator_activateIfCurrent并发冲突
func TestGraphMutationCoordinator_activateIfCurrent并发冲突(t *testing.T) {
	root := t.TempDir()
	buildInitialArtifact(t, root, []string{"a"})
	builder := &fakeBuilder{payload: map[string]any{
		"nodes": []any{
			map[string]any{"id": "skill:a", "type": "skill"},
			map[string]any{"id": "skill:b", "type": "skill"},
		},
		"edges": []any{},
	}}
	inv := &fakeInventory{
		caps:      fingerprintListFromIDs([]string{"a", "b"}),
		snapshot:  &models.SourceSnapshot{SnapshotID: "snap-base", ContentHash: "ch-base"},
		canonical: buildCanonicalFingerprints([]string{"a", "b"}),
	}
	// 构建期间他方推进版本：注入 SnapshotFactory 钩子中途 publish
	store := artifactstore.NewGraphArtifactStore(root)
	journal := NewMutationJournal(store)
	hijack := NewGraphMutationCoordinator(
		store, journal, &sync.Mutex{}, true,
		inv.load,
		func(context.Context, []*fingerprint.Fingerprint, bool) (Matcher, error) { return &fakeMatcher{}, nil },
		func(ctx context.Context, caps []*fingerprint.Fingerprint, identityMetadata map[string]any, providerSnapshot *models.SourceSnapshot) (map[string]any, error) {
			_ = ctx
			_ = caps
			_ = providerSnapshot
			// 他方抢先发布新版本
			other, _ := store.Publish(map[string]any{
				"schema_version": "1.0", "version": "v-hijack", "generated_at": "2026-12-12T01:00:00Z",
				"nodes": []any{}, "edges": []any{}, "capabilities": []any{}, "lookup": map[string]any{},
			}, "v-hijack")
			_ = other
			return map[string]any{"symphony_graph_build": map[string]any{"matcher": identityMetadata}}, nil
		},
		builder.build,
		nil,
	)
	_, err := hijack.Mutate(context.Background(), MutationAdd, []string{"b"}, "req-h", "snap-base")
	assertMutationCode(t, err, "stale_graph_version")
}
