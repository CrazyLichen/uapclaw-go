package workflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// TestResolveBuildConfigDefaults 默认逐项与钳制
func TestResolveBuildConfigDefaults(t *testing.T) {
	resolved, err := ResolveBuildConfig(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Method != BuildMethodTree {
		t.Fatal("默认方法")
	}
	if resolved.TreeBranchingFactor != 128 || resolved.TreeMaxDepth != 6 || resolved.TreeMaxWorkers != 2 {
		t.Fatal("树默认漂移")
	}
	if resolved.TreeTimeoutSeconds != 420.0 || resolved.TreeClassifyBatchCap != 32 {
		t.Fatal("超时/批默认漂移")
	}
	if !resolved.TreePostprocessEnabled || resolved.TreePostprocessMaxPasses != 1 || resolved.TreePostprocessMinSkills != 6 {
		t.Fatal("后处理默认漂移")
	}
	if resolved.TreeEquivMaxGroupsPerParent != 6 || !resolved.TreeEquivAllowSingletonGroups || resolved.TreeEquivMinLexicalSimilarity != 0 {
		t.Fatal("等价默认漂移")
	}
	if !resolved.TreeDeterministicPrompts || resolved.TreeDiscoverySeed != 42 || resolved.TreePromptFingerprintVersion != "v1" {
		t.Fatal("确定性默认漂移")
	}
	if resolved.TreeSkillProfileBatchSize != 48 || resolved.TreeSkillProfileDescriptionLimit != 140 || resolved.TreeSkillProfileRuleLimit != 120 {
		t.Fatal("画像默认漂移")
	}
	if resolved.IncrementalMaxChangeRatio != 0.25 || resolved.IncrementalMinAddConfidence != 0.18 ||
		resolved.IncrementalMinAddConfidenceMargin != 0.04 || resolved.IncrementalBranchImbalanceRatio != 3.0 {
		t.Fatal("增量默认漂移")
	}
	if resolved.AllowFallbackTree != true || resolved.GenerateTreeHTML != false {
		t.Fatal("产物默认漂移")
	}
}

// TestResolveBuildConfigClamps 钳制语义
func TestResolveBuildConfigClamps(t *testing.T) {
	cfg := NewBuildConfig()
	cfg.TreeBranchingFactor = 0               // → 默认 8
	cfg.TreeMaxDepth = -1                     // → 1
	cfg.TreeEquivMinLexicalSimilarity = 5     // → 1.0
	cfg.IncrementalBranchImbalanceRatio = 0   // → 1.0
	cfg.TreeSkillProfileDescriptionLimit = 10 // → 40
	resolved, err := ResolveBuildConfig(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.TreeBranchingFactor != 8 || resolved.TreeMaxDepth != 1 {
		t.Fatalf("钳制漂移: %d %d", resolved.TreeBranchingFactor, resolved.TreeMaxDepth)
	}
	if resolved.TreeEquivMinLexicalSimilarity != 1.0 || resolved.IncrementalBranchImbalanceRatio != 1.0 {
		t.Fatal("浮点钳制漂移")
	}
	if resolved.TreeSkillProfileDescriptionLimit != 40 {
		t.Fatal("画像钳制漂移")
	}
	// 双源互斥
	_, err = ResolveBuildConfig(NewBuildConfig(), NewBuildConfig())
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("互斥漂移: %v", err)
	}
}

// TestResolveBuildMethod 仅 TREE
func TestResolveBuildMethod(t *testing.T) {
	if _, err := ResolveBuildConfig(&BuildConfig{Method: BuildMethodTree}, nil); err != nil {
		t.Fatal(err)
	}
}

// TestBuildCatalogRecordsFromNodes 物化双源优先级
func TestBuildCatalogRecordsFromNodes(t *testing.T) {
	nodes := []map[string]any{
		{"worker_id": "w1", "cid": "a.w1", "description": "tree desc", "source_description": "src"},
		{"worker_id": "w2", "cid": "a.w2"},
		{"worker_id": "", "cid": "a.w3"}, // 空 worker 跳过
		{"worker_id": "restricted", "cid": "a.r"},
	}
	scanned := map[string]map[string]any{
		"w1": {"name": "N1", "description": "scan desc", "content": "content1", "path": "/p1"},
		"w2": {"name": "", "description": "scan desc2"},
	}
	restrict := map[string]bool{"w1": true, "w2": true}
	records := BuildCatalogRecordsFromNodes(nodes, scanned, restrict)
	if len(records) != 2 {
		t.Fatalf("记录数=%d", len(records))
	}
	// w1：有树画像 → 节点描述优先
	if records[0].Description != "tree desc" {
		t.Fatalf("画像优先漂移: %q", records[0].Description)
	}
	if records[0].Name != "N1" || records[0].SkillPath != "/p1" {
		t.Fatal("扫描源漂移")
	}
	if records[0].Metadata["source_description"] != "src" {
		t.Fatal("源描述元数据漂移")
	}
	// w2：无画像 → 扫描描述优先
	if records[1].Description != "scan desc2" {
		t.Fatalf("扫描优先漂移: %q", records[1].Description)
	}
	if records[1].Category != "a" || records[1].BranchPath[0] != "a" {
		t.Fatal("分支路径漂移")
	}
	// 检索文本五段
	if !strings.Contains(records[0].RetrievalText, "content1") || !strings.Contains(records[0].RetrievalText, "a.w1") {
		t.Fatal("检索文本漂移")
	}
}

// TestWriteCatalog JSONL 落盘往返
func TestWriteCatalog(t *testing.T) {
	records := []build.CatalogRecord{
		{WorkerID: "w1", CID: "a.w1", Name: "N", BranchPath: []string{"a"}, Category: "a",
			RetrievalText: "t", Metadata: map[string]any{"k": "v"}},
	}
	path := filepath.Join(t.TempDir(), "catalog.jsonl")
	if err := WriteCatalog(records, path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("尾换行")
	}
	if !strings.Contains(string(raw), `"branch_path":["a"]`) {
		t.Fatalf("字段漂移: %s", raw)
	}
	if err := WriteCatalog(nil, path); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if len(raw) != 0 {
		t.Fatal("空记录应空文件")
	}
}

// TestBuildFallbackTreeNodesFromRecords 回退树稳定 cid
func TestBuildFallbackTreeNodesFromRecords(t *testing.T) {
	nodes := BuildFallbackTreeNodesFromRecords(map[string]string{
		"w.b": "desc b", // 点号不作层级
		"w.a": "desc a",
	})
	if len(nodes) != 3 {
		t.Fatalf("节点数=%d", len(nodes))
	}
	if nodes[0]["cid"] != "Skills" || nodes[0]["type"] != "branch" {
		t.Fatal("根形态漂移")
	}
	// 排序：w.a 先
	if nodes[1]["worker_id"] != "w.a" {
		t.Fatalf("排序漂移: %v", nodes[1]["worker_id"])
	}
	if nodes[1]["cid"] == nodes[2]["cid"] {
		t.Fatal("cid 应唯一")
	}
	if !strings.Contains(nodes[1]["cid"].(string), "w-a") {
		t.Fatalf("点号 slug 漂移: %v", nodes[1]["cid"])
	}
}

// TestBuildFallbackTreeNodes 聚合目录形态
func TestBuildFallbackTreeNodes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"sub1", "sub2"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	nodes, err := BuildFallbackTreeNodes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 {
		t.Fatalf("节点数=%d", len(nodes))
	}
}

// TestBuildRetrievalTextCompactText 五段与截断
func TestBuildRetrievalTextCompactText(t *testing.T) {
	text := BuildRetrievalText("w", "n", "d", "c", "a.w")
	parts := strings.Split(text, "\n")
	if len(parts) != 5 {
		t.Fatalf("段数=%d", len(parts))
	}
	long := strings.Repeat("字", 300)
	got := CompactText(long, 100)
	if len([]rune(got)) > 103 {
		t.Fatalf("截断漂移: %d", len([]rune(got)))
	}
}

// TestCanBuildTreeWithLLM 双形态判定
func TestCanBuildTreeWithLLM(t *testing.T) {
	if CanBuildTreeWithLLM(nil) {
		t.Fatal("空配置应 false")
	}
	if CanBuildTreeWithLLM(&BuildConfig{LLMModel: "m"}) {
		t.Fatal("无密钥应 false")
	}
	if !CanBuildTreeWithLLM(&BuildConfig{LLMModel: "m", LLMAPIKey: "k"}) {
		t.Fatal("密钥应 true")
	}
	if !CanBuildTreeWithLLM(&ResolvedBuildConfig{LLMModel: "m", TreeLLMAPIKey: "k"}) {
		t.Fatal("resolved 密钥应 true")
	}
}
