package orchestration

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// writeTempGraph 写一个最小合法工件 payload
func minimalGraphPayload(version string) map[string]any {
	return map[string]any{
		"schema_version":        "1.0",
		"version":               version,
		"generated_at":          "2026-12-12T00:00:00Z",
		"capabilities":          []any{map[string]any{"capability_id": "s1", "capability_type": "skill", "name": "skill_one"}},
		"nodes":                 []any{map[string]any{"id": "skill:s1", "type": "skill"}},
		"edges":                 []any{},
		"lookup":                map[string]any{"by_output": map[string]any{"out1": []any{"skill:s1"}}, "by_text_term": map[string]any{"foo": []any{"skill:s1", "skill:s2"}}},
		"config":                map[string]any{"thresholds": map[string]any{}},
		"source_snapshot":       map[string]any{"snapshot_id": "snap1"},
		"capability_hashes":     map[string]any{"skill:s1": "h1"},
		"graph_identity_hashes": map[string]any{"skill:s1": "g1"},
		"build_protocol_hash":   "p1",
	}
}

// TestGraphArtifactStore_StageActivatePublish_原子切换 stage→activate→read 回读一致且不留 tmp
func TestGraphArtifactStore_StageActivatePublish_原子切换(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	payload := minimalGraphPayload("v1")
	staged, err := store.Stage(payload, "v1", false)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if staged.Version != "v1" {
		t.Fatalf("Version=%q", staged.Version)
	}
	// current 未切换
	if v, _ := store.CurrentVersion(); v != "" {
		t.Fatalf("Stage 后不应有 current: %q", v)
	}
	if _, err := store.Activate(staged); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if v, _ := store.CurrentVersion(); v != "v1" {
		t.Fatalf("CurrentVersion=%q", v)
	}
	got, err := store.Read("")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got["version"] != "v1" {
		t.Fatalf("回读 version=%v", got["version"])
	}
	// 无临时残留
	entries, _ := os.ReadDir(filepath.Join(root, "versions", "v1"))
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
	// Publish 兼容助手
	if _, err := store.Publish(minimalGraphPayload("v2"), "v2"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if v, _ := store.CurrentVersion(); v != "v2" {
		t.Fatalf("Publish 后 version=%q", v)
	}
}

// TestGraphArtifactStore_Stage_重复版本拒绝 reuse_existing=false 时同版本报错
func TestGraphArtifactStore_Stage_重复版本拒绝(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	if _, err := store.Stage(minimalGraphPayload("v1"), "v1", false); err != nil {
		t.Fatalf("首存: %v", err)
	}
	_, err := store.Stage(minimalGraphPayload("v1"), "v1", false)
	if err == nil {
		t.Fatal("重复版本应报错")
	}
}

// TestGraphArtifactStore_Stage_reuseExisting_同digest复用_异digest拒绝
func TestGraphArtifactStore_Stage_reuseExisting_同digest复用_异digest拒绝(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	mutated := minimalGraphPayload("mv")
	mutated["mutation"] = map[string]any{"request_id": "r1", "request_digest": "d1"}
	if _, err := store.Stage(mutated, "mv", false); err != nil {
		t.Fatalf("首存: %v", err)
	}
	// 同 digest 复用
	got, err := store.Stage(mutated, "mv", true)
	if err != nil {
		t.Fatalf("同 digest 复用: %v", err)
	}
	if got.GeneratedAt != "2026-12-12T00:00:00Z" {
		t.Fatalf("复用应返回已存工件: %+v", got)
	}
	// 异 digest 拒绝
	conflict := minimalGraphPayload("mv")
	conflict["mutation"] = map[string]any{"request_id": "r1", "request_digest": "d2"}
	_, err = store.Stage(conflict, "mv", true)
	if err == nil {
		t.Fatal("异 digest 应拒绝")
	}
}

// TestGraphArtifactStore_ActivateIfCurrent_版本冲突报stale
func TestGraphArtifactStore_ActivateIfCurrent_版本冲突报stale(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	staged1, _ := store.Stage(minimalGraphPayload("v1"), "v1", false)
	_, _ = store.Activate(staged1)
	staged2, _ := store.Stage(minimalGraphPayload("v2"), "v2", false)
	_, _ = store.Activate(staged2)
	// 期望 v1 但当前已是 v2
	_, err := store.ActivateIfCurrent(staged1, "v1")
	if err == nil {
		t.Fatal("版本冲突应报错")
	}
	var baseErr *exception.BaseError
	if !errors.As(err, &baseErr) {
		t.Fatalf("应为 BaseError: %v", err)
	}
	details, _ := baseErr.Details().(map[string]any)
	if details["mutation_code"] != "stale_graph_version" {
		t.Fatalf("details.mutation_code=%v", details["mutation_code"])
	}
}

// TestGraphArtifactStore_RecordMutationRequest_digest冲突与幂等回放
func TestGraphArtifactStore_RecordMutationRequest_digest冲突与幂等回放(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	result := map[string]any{"status": "noop"}
	if err := store.RecordMutationRequest("r1", "d1", result); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, err := store.ReadMutationRequest("r1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got["request_digest"] != "d1" {
		t.Fatalf("digest=%v", got["request_digest"])
	}
	if err := store.RecordMutationRequest("r1", "d2", result); err == nil {
		t.Fatal("digest 冲突应报错")
	}
	// 未知 request_id 返回 nil
	if rec, _ := store.ReadMutationRequest("unknown"); rec != nil {
		t.Fatalf("未知 id 应为 nil, got %v", rec)
	}
}

// TestGraphArtifactStore_artifactPath_非法版本拒绝
func TestGraphArtifactStore_artifactPath_非法版本拒绝(t *testing.T) {
	store := NewGraphArtifactStore(t.TempDir())
	for _, bad := range []string{"", ".", "..", "a/b", "../escape"} {
		if _, err := store.artifactPath(bad); err == nil {
			t.Fatalf("版本 %q 应拒绝", bad)
		}
	}
	if _, err := store.artifactPath("v1"); err != nil {
		t.Fatalf("合法版本: %v", err)
	}
}

// TestGraphArtifactStore_Status_无工件exists_false
func TestGraphArtifactStore_Status_无工件exists_false(t *testing.T) {
	store := NewGraphArtifactStore(t.TempDir())
	st, err := store.Status(nil, false)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Exists || st.Fresh {
		t.Fatalf("空存储应为 exists=false fresh=false: %+v", st)
	}
}

// TestGraphArtifactStore_Read_缺文件NotFound 语义对齐 FileNotFoundError
func TestGraphArtifactStore_Read_缺文件NotFound(t *testing.T) {
	store := NewGraphArtifactStore(t.TempDir())
	_, err := store.Read("missing")
	if err == nil {
		t.Fatal("缺工件应报错")
	}
}

// TestGraphArtifactStore_CurrentArtifact_无指针返回nil
func TestGraphArtifactStore_CurrentArtifact_无指针返回nil(t *testing.T) {
	store := NewGraphArtifactStore(t.TempDir())
	art, err := store.CurrentArtifact()
	if err != nil || art != nil {
		t.Fatalf("空存储 CurrentArtifact=(%v,%v)", art, err)
	}
}

// TestGraphArtifactStore_validateSchema 主版本校验
func TestGraphArtifactStore_validateSchema(t *testing.T) {
	if err := validateSchema(map[string]any{"schema_version": "1.0"}); err != nil {
		t.Fatalf("1.0 应通过: %v", err)
	}
	if err := validateSchema(map[string]any{"schema_version": "2.0"}); err == nil {
		t.Fatal("2.0 应拒绝")
	}
	if err := validateSchema(map[string]any{"schema_version": "abc"}); err == nil {
		t.Fatal("非法版本应拒绝")
	}
}

// TestFilterDisabledGraphArtifacts_lookup联动裁剪
func TestFilterDisabledGraphArtifacts_lookup联动裁剪(t *testing.T) {
	var arts *GraphArtifacts
	var err error
	_, err = LoadGraphArtifacts("", "")
	if err == nil {
		t.Fatal("空根应报错")
	}
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	payload := minimalGraphPayload("v1")
	payload["capabilities"] = []any{
		map[string]any{"capability_id": "s1", "capability_type": "skill", "name": "skill_one"},
		map[string]any{"capability_id": "s2", "capability_type": "skill", "name": "skill_two"},
	}
	payload["nodes"] = []any{
		map[string]any{"id": "skill:s1"},
		map[string]any{"id": "skill:s2"},
	}
	payload["edges"] = []any{
		map[string]any{"source": "skill:s1", "target": "skill:s2"},
	}
	payload["lookup"] = map[string]any{
		"by_output":    map[string]any{"out1": []any{"skill:s1"}, "out2": []any{"skill:s2"}},
		"by_text_term": map[string]any{"foo": []any{"skill:s1", "skill:s2"}},
	}
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatalf("publish: %v", err)
	}
	arts, err = LoadGraphArtifacts(root, "")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(arts.Skills) != 2 {
		t.Fatalf("加载 skills=%d", len(arts.Skills))
	}
	filtered := FilterDisabledGraphArtifacts(arts, []string{"Skill One"}) // 归一化 skill-one 命中 name
	if len(filtered.Skills) != 1 {
		t.Fatalf("过滤后 skills=%d", len(filtered.Skills))
	}
	byOutput := filtered.Lookup["by_output"].(map[string]any)
	// Python _filter_lookup：dict 键为输出名（非节点 id）保留，仅裁剪列表项
	out1, ok := byOutput["out1"].([]any)
	if !ok || len(out1) != 0 {
		t.Fatalf("out1 键保留但列表应裁空: %v", byOutput["out1"])
	}
	out2, ok := byOutput["out2"].([]any)
	if !ok || len(out2) != 1 {
		t.Fatalf("out2 列表应保留 1 项: %v", byOutput["out2"])
	}
	byText := filtered.Lookup["by_text_term"].(map[string]any)
	term := byText["foo"].([]any)
	if len(term) != 1 {
		t.Fatalf("列表项应裁剪至 1: %v", term)
	}
	edges := filtered.Graph["edges"].([]any)
	if len(edges) != 0 {
		t.Fatalf("边应全裁剪: %v", edges)
	}
}

// TestWriteJSONAtomic_roundtrip
func TestWriteJSONAtomic_roundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	if err := writeJSONAtomic(path, map[string]any{"a": 1}); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := readJSON(path)
	if err != nil || got["a"] != float64(1) {
		t.Fatalf("read=(%v,%v)", got, err)
	}
}

// TestSameStagedMutation 判定
func TestSameStagedMutation(t *testing.T) {
	mut := func(rid, dg string) map[string]any {
		return map[string]any{"mutation": map[string]any{"request_id": rid, "request_digest": dg}}
	}
	if !sameStagedMutation(mut("r", "d"), mut("r", "d")) {
		t.Fatal("相同应 true")
	}
	if sameStagedMutation(mut("r", "d"), mut("r", "x")) {
		t.Fatal("digest 不同应 false")
	}
	if sameStagedMutation(map[string]any{}, mut("r", "d")) {
		t.Fatal("缺 mutation 应 false")
	}
}

// TestNormalizeRef 归一化
func TestNormalizeRef(t *testing.T) {
	if normalizeRef("skill:Foo Bar!") != "foo-bar" {
		t.Fatalf("normalizeRef=%q", normalizeRef("skill:Foo Bar!"))
	}
	if nodeID("capability:x") != "x" {
		t.Fatalf("nodeID=%q", nodeID("capability:x"))
	}
}
