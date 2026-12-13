package workflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
)

// makeBaseIndex 构造基线索引（tree_index+catalog）。
func makeBaseIndex(t *testing.T, dir string, workers []string) {
	var nodes []map[string]any
	nodes = append(nodes, map[string]any{"cid": "Skills", "type": "branch", "description": "root"})
	nodes = append(nodes, map[string]any{"cid": "Skills.grp", "type": "branch", "description": "group"})
	var records []build.CatalogRecord
	for _, worker := range workers {
		cid := "Skills.grp." + worker
		nodes = append(nodes, map[string]any{
			"cid": cid, "type": "leaf", "worker_id": worker, "description": "desc " + worker})
		records = append(records, build.CatalogRecord{
			WorkerID: worker, CID: cid, Name: worker, Description: "desc " + worker,
			SkillPath: "/src/" + worker, BranchPath: []string{"Skills", "grp"}, Category: "Skills.grp",
			RetrievalText: "text " + worker, Metadata: map[string]any{},
		})
	}
	if err := buildioWriteTreePreset(map[string]any{"nodes": nodes}, filepath.Join(dir, build.TreeIndexFilename)); err != nil {
		t.Fatal(err)
	}
	if err := WriteCatalog(records, filepath.Join(dir, build.CatalogFilename)); err != nil {
		t.Fatal(err)
	}
}

func buildioWriteTreePreset(payload map[string]any, path string) error {
	return buildio.WriteTreePreset(payload, path)
}

// TestIncrementalAddPatch 新增补丁全流程（无 LLM：rebuilder nil）
func TestIncrementalAddPatch(t *testing.T) {
	baseDir := t.TempDir()
	// 基线 4 条：变更比 1/4=0.25 ≤ 阈值（不升级全量）
	makeBaseIndex(t, baseDir, []string{"w1", "w2", "w4", "w5"})
	outDir := t.TempDir()
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil) // 无 LLM
	addedDir := filepath.Join(t.TempDir(), "w3")
	makeSkillRoot(t, addedDir)
	// item_paths = 存量全集（kept 过滤依据），added_paths = 新增
	w, err := NewIncrementalIndexBuildWorkflow(
		[]string{"/src/w1", "/src/w2", "/src/w4", "/src/w5", addedDir}, outDir, resolved, baseDir,
		[]string{addedDir}, []string{}, "skill", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := w.Build()
	if err != nil {
		t.Fatal(err)
	}
	if got != outDir {
		t.Fatalf("输出漂移: %s", got)
	}
	// 增量模式 manifest
	manifestRaw, _ := os.ReadFile(filepath.Join(outDir, build.IndexManifestFilename))
	if !strings.Contains(string(manifestRaw), `"mode": "incremental"`) {
		t.Fatalf("模式漂移: %s", manifestRaw)
	}
	// catalog 含新技能（低置信回退会挂某分支）
	catalogRaw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	t.Logf("CATALOG=%s", catalogRaw)
	if !strings.Contains(string(catalogRaw), "w3") {
		t.Fatalf("新增记录缺失: %s", catalogRaw)
	}
	// 存量保留
	if !strings.Contains(string(catalogRaw), "w1") {
		t.Fatal("存量丢失")
	}
}

// TestIncrementalDeletePatch 删除补丁
func TestIncrementalDeletePatch(t *testing.T) {
	baseDir := t.TempDir()
	makeBaseIndex(t, baseDir, []string{"w1", "w2", "w4", "w5"})
	outDir := t.TempDir()
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	w, err := NewIncrementalIndexBuildWorkflow(
		[]string{"/src/w1", "/src/w4", "/src/w5"}, outDir, resolved, baseDir,
		[]string{}, []string{"/src/w2"}, "skill", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Build(); err != nil {
		t.Fatal(err)
	}
	catalogRaw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	if strings.Contains(string(catalogRaw), `"worker_id":"w2"`) {
		t.Fatalf("w2 应被删: %s", catalogRaw)
	}
	if !strings.Contains(string(catalogRaw), `"worker_id":"w1"`) {
		t.Fatal("w1 应保留")
	}
	// 树节点同步裁叶
	treeRaw, _ := os.ReadFile(filepath.Join(outDir, build.TreeIndexFilename))
	if strings.Contains(string(treeRaw), "w2") {
		t.Fatal("树节点 w2 残留")
	}
}

// TestIncrementalFullRebuildEscalation 变更比超阈值升级全量
func TestIncrementalFullRebuildEscalation(t *testing.T) {
	baseDir := t.TempDir()
	makeBaseIndex(t, baseDir, []string{"w1"}) // 基线 1 条
	outDir := t.TempDir()
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	added := filepath.Join(t.TempDir(), "a1")
	makeSkillRoot(t, added)
	added2 := filepath.Join(t.TempDir(), "a2")
	makeSkillRoot(t, added2)
	w, err := NewIncrementalIndexBuildWorkflow([]string{}, outDir, resolved, baseDir,
		[]string{added, added2}, []string{}, "skill", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 变更比 2/1=2.0 > 0.25 → 升级全量（无 LLM → 回退树、mode=full）
	if _, err := w.Build(); err != nil {
		t.Fatal(err)
	}
	manifestRaw, _ := os.ReadFile(filepath.Join(outDir, build.IndexManifestFilename))
	if !strings.Contains(string(manifestRaw), `"mode": "full"`) {
		t.Fatalf("应升级全量: %s", manifestRaw)
	}
}

// TestIncrementalNoBaseIndex 无基线走全量
func TestIncrementalNoBaseIndex(t *testing.T) {
	outDir := t.TempDir()
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	w, err := NewIncrementalIndexBuildWorkflow([]string{}, outDir, resolved, t.TempDir(),
		[]string{}, []string{}, "skill", makeSkillEntries([]string{"s1"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Build(); err != nil {
		t.Fatal(err)
	}
	manifestRaw, _ := os.ReadFile(filepath.Join(outDir, build.IndexManifestFilename))
	if !strings.Contains(string(manifestRaw), `"mode": "full"`) {
		t.Fatal("无基线应 full")
	}
}

// TestBranchAndAncestors 祖先集
func TestBranchAndAncestors(t *testing.T) {
	got := BranchAndAncestors("a.b.c")
	if !got["a"] || !got["a.b"] || !got["a.b.c"] || len(got) != 3 {
		t.Fatalf("祖先漂移: %v", got)
	}
	if len(BranchAndAncestors("")) != 0 {
		t.Fatal("空 cid")
	}
}

// TestParentBranchesForWorkers 父分支集
func TestParentBranchesForWorkers(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "a.b.w1", "worker_id": "w1"},
		{"cid": "x.w2", "worker_id": "w2"},
	}
	got := ParentBranchesForWorkers(nodes, map[string]bool{"w1": true})
	if !got["a"] || !got["a.b"] {
		t.Fatalf("祖先漂移: %v", got)
	}
	if got["x"] {
		t.Fatal("w2 不应计入")
	}
}

// TestRecordMatchesManifestPaths 双形态匹配
func TestRecordMatchesManifestPaths(t *testing.T) {
	record := build.CatalogRecord{WorkerID: "w1", SkillPath: "/src/w1"}
	if !recordMatchesManifestPaths(record, map[string]bool{"/src/w1": true}) {
		t.Fatal("路径匹配漂移")
	}
	if !recordMatchesManifestPaths(build.CatalogRecord{WorkerID: "w1"}, map[string]bool{"jsonl://skill/w1": true}) {
		t.Fatal("jsonl 形态匹配漂移")
	}
}
