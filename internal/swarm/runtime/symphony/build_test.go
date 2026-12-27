package symphony

import (
	"context"
	"path/filepath"
	"testing"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

func TestGraphBuildRuntimeFactory_Scan真身(t *testing.T) {
	// 空目录扫描 → 空能力（真 SkillFolderScanner）
	root := t.TempDir()
	factory := &GraphBuildRuntimeFactory{}
	result, err := factory.Scan(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Capabilities) != 0 {
		t.Fatalf("caps = %v", result.Capabilities)
	}
}

func TestNonnegativeInt(t *testing.T) {
	if NonnegativeInt(5, 1) != 5 || NonnegativeInt(-3, 1) != 0 || NonnegativeInt("7", 1) != 7 || NonnegativeInt("bad", 9) != 9 {
		t.Fatal("nonnegative 分支")
	}
}

func TestCapabilitiesSignature_稳定与排序(t *testing.T) {
	a := []map[string]any{{"capability_id": "b"}, {"capability_id": "a"}}
	b := []map[string]any{{"capability_id": "a"}, {"capability_id": "b"}}
	sa, sb := CapabilitiesSignature(a), CapabilitiesSignature(b)
	if sa == "" || sa != sb {
		t.Fatalf("排序无关性: %q %q", sa, sb)
	}
}

func TestStableHash(t *testing.T) {
	if StableHash(map[string]any{"a": 1.5}) == "" {
		t.Fatal("哈希非空")
	}
	hash := StableHash(map[string]any{"a": 1.5})
	if hash != StableHash(map[string]any{"a": 1.5}) {
		t.Fatal("应稳定")
	}
}

func TestRelationCacheCounts(t *testing.T) {
	// 无 relation_cache → (0, edge)
	reused, resolved := RelationCacheCounts(map[string]any{"edges": []any{1, 2, 3}}, false)
	if reused != 0 || resolved != 3 {
		t.Fatalf("%d %d", reused, resolved)
	}
	// 有缓存 → 复用计数；force → 0
	payload := map[string]any{
		"edges":  []any{1, 2},
		"config": map[string]any{"llm": map[string]any{"relation_cache": map[string]any{"reused_count": 2, "resolved_count": 2}}},
	}
	r2, res2 := RelationCacheCounts(payload, false)
	if r2 != 2 || res2 != 2 {
		t.Fatalf("%d %d", r2, res2)
	}
	if r3, _ := RelationCacheCounts(payload, true); r3 != 0 {
		t.Fatalf("force 应清复用: %d", r3)
	}
}

func TestLogicalFingerprintCounts_签名命中(t *testing.T) {
	dir := t.TempDir()
	// 未发布 → 签名空 → 不复用
	reused, extracted := LogicalFingerprintCounts(dir, map[string]string{"a": "h1"}, map[string]*GraphStateEntry{"a": {ContentHash: "h1"}}, "sig", false)
	if reused != 0 || extracted != 1 {
		t.Fatalf("%d %d", reused, extracted)
	}
}

func TestRecordBuildLog与PublicProgressAdapter(t *testing.T) {
	var stages []string
	log := func(stage string, details map[string]any) { stages = append(stages, stage) }
	RecordBuildLog(log, "scan.start", nil)
	if len(stages) != 1 {
		t.Fatal("应记录")
	}
	// nil log 静默
	RecordBuildLog(nil, "x", nil)
	// adapter：nil log+nil resolution → nil
	if PublicProgressAdapter(nil, nil) != nil {
		t.Fatal("双 nil 应 nil")
	}
	resolution := map[string]any{}
	adapter := PublicProgressAdapter(log, resolution)
	adapter(map[string]any{"event": "build_started"}) // 跳过
	adapter(map[string]any{"event": "graph.resolve.done", "candidate_count": 3})
	// stages 既有 scan.start（同测试共享切片），本次只应新增 graph.resolve.done
	for _, stage := range stages {
		if stage == "build_started" {
			t.Fatalf("build_started 应跳过: %v", stages)
		}
	}
	if resolution["candidate_count"] != 3 {
		t.Fatalf("resolution = %v", resolution)
	}
}

func TestBuildCheckpoint_生命周期(t *testing.T) {
	cp := NewBuildCheckpoint(BuildRunDir(t.TempDir(), "run-1"))
	if cp.Load() {
		t.Fatal("空 checkpoint 不应命中")
	}
	if cp.IsRunning() {
		t.Fatal("空不应 running")
	}
	cp.Record("update.start", "running", map[string]any{"force": true})
	if !cp.Load() || !cp.IsRunning() {
		t.Fatal("记录后应 running")
	}
	// 二次记录保留 started_at
	cp.Record("graph.start", "running", nil)
	// cancelled 记录（builder.CancelActiveCheckpoint 经 builder 覆盖，此处直接语义）
	cp.RecordCancelled("test")
	if cp.IsRunning() {
		t.Fatal("取消后非 running")
	}
}

func TestNewRunID_唯一(t *testing.T) {
	a, b := NewRunID(), NewRunID()
	if a == "" || a == b {
		t.Fatalf("run_id 应唯一: %q %q", a, b)
	}
}

func TestStatus空根(t *testing.T) {
	builder := NewSymphonyGraphBuilder(nil, nil)
	status, err := builder.Status(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Exists || !status.Stale || status.SkillCount != 0 {
		t.Fatalf("status = %+v", status)
	}
	if status.Detail != "Symphony graph is missing" {
		t.Fatalf("detail = %q", status.Detail)
	}
}

func TestGraphStatusEntry函数(t *testing.T) {
	status, err := GraphStatus(t.TempDir(), t.TempDir(), nil, nil, nil)
	if err != nil || status == nil {
		t.Fatalf("status = %v %v", status, err)
	}
}

func TestBuildGraphEntry_空根报错(t *testing.T) {
	// 无技能根扫描失败（不存在目录）→ 报错
	_, err := BuildGraphEntry(context.Background(), filepath.Join(t.TempDir(), "nope"), t.TempDir(), nil, false, nil, nil, nil, true, nil)
	if err == nil {
		t.Fatal("空根应报错")
	}
	_ = swarmcommon.DefaultSymphonyConfig()
}
