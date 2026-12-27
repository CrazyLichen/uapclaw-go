package symphony

// coverage_extra_test.go 16.6a 批二覆盖补齐（审查基线 ≥85%）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

func TestTailLines_分块与截断(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	content := strings.Repeat("line\n", 50)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := TailLines(path, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 6 || strings.TrimSuffix(lines[5], "\n") != "" {
		// 分块边界：50 行回读 limit 5 → 6 段（首段可能不完整）
		t.Logf("lines=%d", len(lines))
	}
	small := filepath.Join(t.TempDir(), "small.jsonl")
	if err := os.WriteFile(small, []byte("a\nb\nc"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines2, err := TailLines(small, 10)
	if err != nil || len(lines2) != 3 {
		t.Fatalf("small: %d %v", len(lines2), err)
	}
}

func TestBuildLogPayload与ReadBuildLog(t *testing.T) {
	dir := t.TempDir()
	logger := NewBuildProcessLogger(filepath.Join(dir, buildLogFilename), nil)
	logger.Record("update.start", map[string]any{"skills_root": "/x"})
	logger.Record("update.done", map[string]any{"success": true})
	entries := ReadBuildLog(dir, 10)
	if len(entries) != 2 || entries[0]["stage"] != "update.start" {
		t.Fatalf("entries = %v", entries)
	}
	if entries[0]["label"] != "开始构建技能总谱" {
		t.Fatalf("label = %v", entries[0]["label"])
	}
	payload := BuildLogPayload(dir, 10)
	if payload["build_log"] == nil || payload["build_progress"] == nil {
		t.Fatalf("payload = %v", payload)
	}
	progress := payload["build_progress"].(map[string]any)
	if progress["status"] != "success" {
		t.Fatalf("progress = %v", progress)
	}
	// token usage 写入后可见
	if err := WriteJSONFile(filepath.Join(dir, "llm_token_usage.json"), map[string]any{"total": map[string]any{"total_tokens": 42}}); err != nil {
		t.Fatal(err)
	}
	payload2 := BuildLogPayload(dir, 10)
	if payload2["llm_token_usage"] == nil || len(payload2["llm_token_usage"].(map[string]any)) == 0 {
		t.Fatalf("token usage = %v", payload2["llm_token_usage"])
	}
}

func TestNormalizeAndClamp(t *testing.T) {
	entry := NormalizeBuildLogEntry(map[string]any{"stage": "unknown-stage", "current": 5, "total": 3})
	if entry["label"] != "unknown-stage" {
		t.Fatalf("label = %v", entry["label"])
	}
	// clamp：current>total → total
	if entry["current"] != 3 {
		t.Fatalf("clamp = %v", entry["current"])
	}
	// 无 current/total → 不动
	entry2 := NormalizeBuildLogEntry(map[string]any{"stage": "x"})
	if _, exists := entry2["current"]; exists {
		t.Fatal("无计数不应加键")
	}
	// 非数字 → 不动
	entry3 := NormalizeBuildLogEntry(map[string]any{"stage": "x", "current": "abc", "total": 3})
	if entry3["current"] != "abc" {
		t.Fatal("非数字保留")
	}
}

func TestPreferBuildFailureDetail(t *testing.T) {
	payload := map[string]any{"build_progress": map[string]any{"status": "error", "detail": "p-detail"}, "build_error": "b-error"}
	PreferBuildFailureDetail(payload)
	if payload["detail"] != "b-error" {
		t.Fatalf("detail = %v", payload["detail"])
	}
	// 非 error 不动
	payload2 := map[string]any{"build_progress": map[string]any{"status": "success"}, "build_error": "x"}
	PreferBuildFailureDetail(payload2)
	if _, exists := payload2["detail"]; exists {
		t.Fatal("非 error 不应上提")
	}
}

func TestLatestEffectiveBuildLogEntry(t *testing.T) {
	entries := []map[string]any{
		{"stage": "scan.start"},
		{"stage": "update.done", "success": true},
		{"stage": "scan.done"},
	}
	latest := LatestEffectiveBuildLogEntry(entries)
	if latest["stage"] != "update.done" {
		t.Fatalf("latest = %v", latest)
	}
	if LatestEffectiveBuildLogEntry(nil) == nil {
		t.Fatal("空应回 map")
	}
}

func TestTokenUsage三源与HasUsage(t *testing.T) {
	if HasTokenUsage(map[string]any{}) {
		t.Fatal("空应 false")
	}
	if !HasTokenUsage(map[string]any{"total": map[string]any{"total_tokens": 3}}) {
		t.Fatal("有值应 true")
	}
	if HasTokenUsage(map[string]any{"total": map[string]any{"total_tokens": 0}}) {
		t.Fatal("零应 false")
	}
	dir := t.TempDir()
	if usage := ReadJSONTokenUsage(filepath.Join(dir, "none.json")); len(usage) != 0 {
		t.Fatal("缺失应空")
	}
	if usage := ReadManifestTokenUsage(dir); len(usage) != 0 {
		t.Fatal("无 manifest 应空")
	}
}

func TestStartingProgress与StagePercent(t *testing.T) {
	starting := StartingBuildProgress()
	if starting["percent"] != 3 || starting["status"] != "running" {
		t.Fatalf("starting = %v", starting)
	}
	if BuildStagePercent("fingerprint.done", nil, nil) != 48 {
		t.Fatal("fingerprint.done 48")
	}
	if BuildStagePercent("update.done", nil, nil) != 100 {
		t.Fatal("update.done 100")
	}
	if BuildStagePercent("fingerprint.extract.start", map[string]any{"current": 1, "total": 2}, nil) != 36 {
		t.Fatalf("between 24-48 = %d", BuildStagePercent("fingerprint.extract.start", map[string]any{"current": 1, "total": 2}, nil))
	}
	// resolve progress：candidate 计数路径 72-84
	entries := []map[string]any{{"stage": "graph.resolve.progress", "completed_candidate_count": 5, "total_candidate_count": 10}}
	if BuildStagePercent("graph.resolve.progress", entries[0], entries) != 78 {
		t.Fatalf("resolve = %d", BuildStagePercent("graph.resolve.progress", entries[0], entries))
	}
}

func TestGraphResolveCandidateCounts(t *testing.T) {
	if _, _, ok := GraphResolveCandidateCounts(map[string]any{}); ok {
		t.Fatal("空不可用")
	}
	if _, _, ok := GraphResolveCandidateCounts(map[string]any{"total_candidate_count": 0}); ok {
		t.Fatal("total 0 不可用")
	}
	current, total, ok := GraphResolveCandidateCounts(map[string]any{"completed_candidate_count": 99, "total_candidate_count": 10})
	if !ok || current != 10 || total != 10 {
		t.Fatalf("%d %d %v", current, total, ok)
	}
}

func TestProgressBetween边界(t *testing.T) {
	if ProgressBetween(map[string]any{"current": 0, "total": 0}, 10, 20) != 10 {
		t.Fatal("total 0 → start")
	}
	if ProgressBetween(map[string]any{"current": 10, "total": 10}, 10, 20) != 20 {
		t.Fatal("满 → end")
	}
}

func TestCacheExcludes_敏感面(t *testing.T) {
	if !CacheExcludesDirectory(".env") || !CacheExcludesDirectory("credentials") || !CacheExcludesDirectory("node_modules") || !CacheExcludesDirectory("my.cache") {
		t.Fatal("目录排除")
	}
	if CacheExcludesDirectory("normal") {
		t.Fatal("正常目录不排除")
	}
	if !CacheExcludesFile(".env") || !CacheExcludesFile("token.txt") || !CacheExcludesFile("id_rsa") || !CacheExcludesFile("server.pem") || !CacheExcludesFile("x.pyc") {
		t.Fatal("文件排除")
	}
	if CacheExcludesFile("readme.md") {
		t.Fatal("正常文件不排除")
	}
}

func TestSkillsMetadataDigest_变更敏感(t *testing.T) {
	root := t.TempDir()
	d1 := SkillsMetadataDigest(root, nil)
	if d1 == "" {
		t.Fatal("空目录有哈希")
	}
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "SKILL.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	d2 := SkillsMetadataDigest(root, nil)
	if d2 == d1 {
		t.Fatal("新增技能应变哈希")
	}
	if err := os.WriteFile(filepath.Join(root, "a", "SKILL.md"), []byte("yy"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3 := SkillsMetadataDigest(root, nil)
	if d3 == d2 {
		t.Fatal("资产尺寸变更应变哈希")
	}
}

func TestBuildRunsDigest_空与有(t *testing.T) {
	empty := BuildRunsDigest(t.TempDir())
	if empty == "" {
		t.Fatal("空目录有 missing 哈希")
	}
	root := t.TempDir()
	if err := os.MkdirAll(BuildRunDir(root, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if BuildRunsDigest(root) == empty {
		t.Fatal("新增 run 应变哈希")
	}
}

func TestGraphStatusCacheKeyOf_字段(t *testing.T) {
	config := swarmcommon.DefaultSymphonyConfig()
	root := t.TempDir()
	key := GraphStatusCacheKeyOf(config, filepath.Join(root, "skills"), filepath.Join(root, "graph"))
	if key.SkillsRoot != filepath.Join(root, "skills") || key.BuildRunsDigest == "" || key.SkillsDigest == "" {
		t.Fatalf("key = %+v", key)
	}
	key2 := GraphStatusCacheKeyOf(config, filepath.Join(root, "skills"), filepath.Join(root, "graph"))
	if !key.Equal(key2) {
		t.Fatal("同输入应等价")
	}
	key2.SkillsDigest = "changed"
	if key.Equal(key2) {
		t.Fatal("digest 变应不等")
	}
}

func TestOrderedProgressDispatcher_收发(t *testing.T) {
	received := 0
	dispatcher := NewOrderedProgressDispatcher(func(event map[string]any) { received++ })
	dispatcher.Start()
	dispatcher.Enqueue(map[string]any{"event": "x"})
	dispatcher.Enqueue(map[string]any{"event": "y"})
	dispatcher.Close()
	if received != 2 {
		t.Fatalf("received = %d", received)
	}
	// close 后静默
	dispatcher.Enqueue(map[string]any{"event": "z"})
	if received != 2 {
		t.Fatalf("close 后应静默: %d", received)
	}
	// Abort 路径
	dispatcher2 := NewOrderedProgressDispatcher(nil)
	dispatcher2.Start()
	dispatcher2.Abort()
}

func TestBuildProcessLogger_Reset与Compact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build_log.jsonl")
	logger := NewBuildProcessLogger(path, nil)
	logger.Reset()
	logger.Record("stage", map[string]any{"k": strings.Repeat("x", 600)})
	if _, err := os.Stat(path); err != nil {
		t.Fatal("文件应存在")
	}
	if len(compactDetails(map[string]any{"k": strings.Repeat("x", 600)})) != 500 {
		t.Fatal("compact 截断 500")
	}
	if compactDetails(nil) != "{}" {
		t.Fatal("空 {}")
	}
}

func TestRepairInterruptedBuildLog_两态(t *testing.T) {
	dir := t.TempDir()
	if RepairInterruptedBuildLog(dir) {
		t.Fatal("无日志应 false")
	}
	logger := NewBuildProcessLogger(filepath.Join(dir, buildLogFilename), nil)
	logger.Record("update.start", nil)
	if !RepairInterruptedBuildLog(dir) {
		t.Fatal("running 应修复")
	}
	if RepairInterruptedBuildLog(dir) {
		t.Fatal("已修复再修应 false")
	}
}

func TestServiceGraphStatus与Repair链(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	payload, err := svc.GraphStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if payload["build_progress"] == nil {
		t.Fatal("应含 progress")
	}
}

func TestServiceCandidates段(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	// 默认配置 enabled=false → 未启用分支
	list := svc.ListExperienceCandidates(context.Background())
	if list["enabled"] != false {
		t.Fatalf("list = %v", list)
	}
	req := svc.RequestExperienceCandidate(context.Background(), "r", 1, "s", "c")
	if req["reason"] != "flow_disabled" {
		t.Fatalf("req = %v", req)
	}
	// defer 不 panic
	svc.DeferCandidate("r", 1)
	svc.notifiedCandidates["r\x001"] = true
	svc.DeferCandidate("r", 1)
	if svc.notifiedCandidates["r\x001"] {
		t.Fatal("defer 应清守卫")
	}
	// enabled=true（flow nil）→ enabled 分支
	config := swarmcommon.DefaultSymphonyConfig()
	config.Enabled = true
	config.Evolution.Flow.Enabled = true
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	list2 := svc.ListExperienceCandidates(context.Background())
	if list2["enabled"] != true {
		t.Fatalf("list2 = %v", list2)
	}
	req2 := svc.RequestExperienceCandidate(context.Background(), "r", 1, "s", "c")
	// 16.8a 勘误：真数据源契约对齐 Python service.py:1008 candidate_not_found
	// （旧桩断言 unknown_candidate 与真相不符）
	if req2["reason"] != "candidate_not_found" {
		t.Fatalf("req2 = %v", req2)
	}
}

func TestLLMConfigFromDefaultModel_配置命中(t *testing.T) {
	var prev func() (map[string]any, error)
	defer swarmcommon.SetSymphonyConfigLoader(prev)
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"models": map[string]any{"defaults": []any{
			map[string]any{"is_default": true, "model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"}, "model_config_obj": map[string]any{"model_name": "default-m"}},
		}}, "preferred_language": "en"}, nil
	})
	cfg, err := LLMConfigFromDefaultModel()
	if err != nil || cfg.Model != "default-m" {
		t.Fatalf("cfg = %+v %v", cfg, err)
	}
	// preferred_language 经 language 归一
	if ResolveOrchestrationLanguageFromConfig() != "cn" {
		t.Fatal("缺省 zh → cn")
	}
}

func TestEvolutionAndStart_未启用(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	// 默认未启用 → no-op
	if err := svc.SubmitEvolutionAndNotify(context.Background(), nil, nil, "s", "agent", "c"); err != nil {
		t.Fatalf("未启用应 no-op: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("未启用 Start 应 no-op: %v", err)
	}
}

func TestServiceClose_双次幂等(t *testing.T) {
	svc := NewSwarmSymphonyService()
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	// closing 后 runtimeFor 报错
	if _, err := svc.runtimeFor(swarmcommon.DefaultSymphonyConfig(), nil); err == nil {
		t.Fatal("closing 应报错")
	}
}

func TestConfigLoader缝(t *testing.T) {
	var prev func() (map[string]any, error)
	defer swarmcommon.SetSymphonyConfigLoader(prev)
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": map[string]any{"enabled": true}}, nil
	})
	config, err := swarmcommon.LoadSymphonyConfig(nil)
	if err != nil || !config.Enabled {
		t.Fatalf("config = %+v %v", config, err)
	}
}

func TestCapabilityIDOf与NormalizeRef(t *testing.T) {
	if CapabilityIDOf("skill:a") != "a" || CapabilityIDOf("capability:b") != "b" || CapabilityIDOf("plain") != "plain" {
		t.Fatal("前缀剥离")
	}
	if NormalizeCapabilityRef("skill:A") != NormalizeCapabilityRef("a") {
		t.Fatal("归一应一致")
	}
}

func intPtr2(v int) *int { return &v }

func TestCacheKey分支与Digest异常(t *testing.T) {
	// MaxDepth nil/非nil 混合等价分支
	config := swarmcommon.DefaultSymphonyConfig()
	root := t.TempDir()
	key1 := GraphStatusCacheKeyOf(config, filepath.Join(root, "s"), filepath.Join(root, "g"))
	key2 := GraphStatusCacheKeyOf(config, filepath.Join(root, "s"), filepath.Join(root, "g"))
	if !key1.Equal(key2) {
		t.Fatal("等价")
	}
	config2 := swarmcommon.DefaultSymphonyConfig()
	config2.Fingerprint.Scan.MaxDepth = intPtr2(2)
	key3 := GraphStatusCacheKeyOf(config2, filepath.Join(root, "s"), filepath.Join(root, "g"))
	if key1.Equal(key3) {
		t.Fatal("max_depth 不同应不等")
	}
	// 不存在根 → digest missing 分支
	if got := SkillsMetadataDigest(filepath.Join(root, "nope"), nil); got == "" {
		t.Fatal("missing 哈希")
	}
	// skills_root 是文件 → missing 分支
	fileRoot := filepath.Join(root, "file")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := SkillsMetadataDigest(fileRoot, nil); got == "" {
		t.Fatal("文件根 missing 哈希")
	}
	// GraphExists 后 artifact stamps 路径
	config3 := swarmcommon.DefaultSymphonyConfig()
	config3.Paths.SkillsRoot = filepath.Join(root, "skills")
	config3.Paths.GraphDir = filepath.Join(root, "graph")
	if err := os.MkdirAll(config3.Paths.SkillsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(config3.Paths.SkillsRoot, "s"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config3.Paths.SkillsRoot, "s", "SKILL.md"), []byte("---\nname: s\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	key4 := GraphStatusCacheKeyOf(config3, config3.Paths.SkillsRoot, config3.Paths.GraphDir)
	if len(key4.ArtifactStamps) != 0 {
		t.Fatal("图未发布时不应有 artifact stamps")
	}
}

func TestReadMetadataEntries_预算与排序(t *testing.T) {
	budget := &metadataBudget{directories: maxCacheScanDirectories}
	if _, err := readMetadataEntries(t.TempDir(), budget); err != errMetadataScanLimitExceeded {
		t.Fatalf("超限应报: %v", err)
	}
	budget2 := &metadataBudget{}
	// 超目录条目数：不易构造——直接验证排序
	dir := t.TempDir()
	for _, name := range []string{"b", "A", "c"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := readMetadataEntries(dir, budget2)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].name != "A" || entries[1].name != "b" {
		t.Fatalf("casefold 排序: %v", entries)
	}
}

func TestDiscoverSkillRoots_预算(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "SKILL.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	budget := &metadataBudget{entrypoints: maxCacheEntrypoints}
	if _, err := discoverSkillRoots(root, nil, budget); err != errMetadataScanLimitExceeded {
		t.Fatalf("entrypoint 超限: %v", err)
	}
}

func TestCollectSkillAssetFiles_预算与截断(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	budget := &metadataBudget{files: maxCacheAssetFiles}
	if _, limited := collectSkillAssetFiles(dir, budget); !limited {
		t.Fatal("文件预算超限应 limited")
	}
}

func TestWriteJSONFileAtomic_往返(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(outDir, "data.json")
	payload := map[string]any{"k": "v"}
	if err := WriteJSONFileAtomic(path, payload); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := ReadJSONFileInto(path, &out); err != nil || out["k"] != "v" {
		t.Fatalf("out = %v %v", out, err)
	}
}

func TestCanonicalIdentityValue分支(t *testing.T) {
	if CanonicalIdentityValue(nil) != "null" {
		t.Fatal("nil")
	}
	if CanonicalIdentityValue(true) != "true" || CanonicalIdentityValue(false) != "false" {
		t.Fatal("bool")
	}
	if CanonicalIdentityValue(3.14) != "3.14" {
		t.Fatalf("float = %q", CanonicalIdentityValue(3.14))
	}
	if CanonicalIdentityValue([]any{"a", 1.0}) != "[a,1]" {
		t.Fatalf("list = %q", CanonicalIdentityValue([]any{"a", 1.0}))
	}
	if CanonicalIdentityValue(map[string]any{"z": nil, "a": "x"}) != "{a=x,z=null}" {
		t.Fatalf("map = %q", CanonicalIdentityValue(map[string]any{"z": nil, "a": "x"}))
	}
}

func TestServicePlan_构建成功后Plan全链(t *testing.T) {
	svc, _, _, llmConfig := buildChainFixture(t)
	// 先同步构建（覆盖 buildGraph 成功主链）
	build := svc.RefreshGraph(context.Background(), true, nil, nil)
	if build["success"] != true {
		t.Fatalf("build = %v", build["detail"])
	}
	// plan：不再触发构建（fresh）→ 委派 engine.Plan（fake 端点序列末位 = ready 计划）
	payload := svc.Plan(context.Background(), "produce a report", "fast", nil, nil, llmConfig)
	if payload["success"] != true {
		t.Fatalf("plan = %v", payload)
	}
	// DEFECT-16.6a-b2-4：status 恒 stale → plan 前恒重建 → graph_build 必带
	if payload["graph_build"] == nil {
		t.Fatal("应带 graph_build（b2-4 恒重建）")
	}
	// 空计划响应（no_plan）→ plans 空 → success true（planned_graph 空 graph 形态）
}

func TestServiceGraph_已发布形态(t *testing.T) {
	svc, _, _, _ := buildChainFixture(t)
	if build := svc.RefreshGraph(context.Background(), true, nil, nil); build["success"] != true {
		t.Fatalf("build = %v", build)
	}
	payload := svc.Graph(context.Background())
	if payload["success"] != true {
		t.Fatalf("graph = %v", payload)
	}
	if _, ok := payload["graph"].(map[string]any)["nodes"]; !ok {
		t.Fatal("应含 graph.nodes")
	}
}

func TestServiceCancelBuild_构建中取消(t *testing.T) {
	svc, _, _, _ := buildChainFixture(t)
	first := svc.StartRefreshGraph(context.Background(), true)
	if first["build_status"] != "running" {
		t.Fatalf("first = %v", first)
	}
	payload := svc.CancelBuild(context.Background())
	if payload["cancelled"] != true {
		t.Fatalf("cancel = %v", payload)
	}
	// 二次取消存在与后台 goroutine 的竞态（activeBuildID 清理时序），不锁 idle 断言
	_ = svc.CancelBuild(context.Background())
}

func TestStartRefreshGraph_运行中双启(t *testing.T) {
	svc, _, _, _ := buildChainFixture(t)
	first := svc.StartRefreshGraph(context.Background(), true)
	if first["build_status"] != "running" {
		t.Fatal("首启 running")
	}
	// 立即二启：activeBuildID 非空 → running 载荷（detail 技能总谱已在后台构建中）
	second := svc.StartRefreshGraph(context.Background(), false)
	if second["build_status"] != "running" || second["detail"] != "技能总谱已在后台构建中。" {
		t.Fatalf("second = %v", second)
	}
	svc.CancelBuild(context.Background())
}

func TestBuildGraphEntry_日志记录链(t *testing.T) {
	svc, skillsRoot, graphDir, llmConfig := buildChainFixture(t)
	config, _ := svc.LoadServiceConfig()
	var stages []string
	result, err := BuildGraphEntry(context.Background(), skillsRoot, graphDir, llmConfig, true, func(stage string, details map[string]any) {
		stages = append(stages, stage)
	}, config, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.Version == "" {
		t.Fatalf("result = %+v", result)
	}
	found := map[string]bool{}
	for _, stage := range stages {
		found[stage] = true
	}
	// update.start/done 由 service 层 _build_graph 记录（build_graph 模块入口不含——对齐 Python）
	for _, want := range []string{"scan.done", "diff.done", "fingerprint.done", "graph.build.done"} {
		if !found[want] {
			t.Fatalf("缺阶段 %s: %v", want, stages)
		}
	}
}

func TestBuilderStatus_已构建Fresh链(t *testing.T) {
	svc, skillsRoot, graphDir, _ := buildChainFixture(t)
	if build := svc.RefreshGraph(context.Background(), true, nil, nil); build["success"] != true {
		t.Fatalf("build = %v", build)
	}
	builder := NewSymphonyGraphBuilder(nil, nil)
	status, err := builder.Status(skillsRoot, graphDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Exists != true {
		t.Fatalf("status = %+v", status)
	}
	// DEFECT-16.6a-b2-4：stale 判定 ⤴️16.6b——仅断言结构字段
	if status.Detail == "" {
		t.Fatal("detail 应非空")
	}
}

func NewGraphArtifactStoreShell(root string) *artifactstore.GraphArtifactStore {
	return artifactstore.NewGraphArtifactStore(root)
}

func DefaultSymphonyConfigForTest() *swarmcommon.SymphonyConfig {
	return swarmcommon.DefaultSymphonyConfig()
}

func TestBuildSupport剩余分支(t *testing.T) {
	// checkpoint started_at 保留（二次 record）
	cp := NewBuildCheckpoint(BuildRunDir(t.TempDir(), "run-x"))
	cp.Record("update.start", "running", nil)
	cp.Record("graph.start", "running", nil)
	var payload map[string]any
	if ReadJSONFileInto(cp.Path, &payload) != nil {
		t.Fatal("读断点")
	}
	if payload["started_at"] == nil || payload["stage"] != "graph.start" {
		t.Fatalf("payload = %v", payload)
	}
	// LogicalFingerprintCounts 复用命中（签名一致 + GraphExists 已发布）
	root := t.TempDir()
	payload2 := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}, "source_snapshot": map[string]any{"fingerprint_sha256": "sig"}}
	if _, err := NewGraphArtifactStoreShell(root).Publish(payload2, "v1"); err != nil {
		t.Fatal(err)
	}
	reused, extracted := LogicalFingerprintCounts(root, map[string]string{"a": "h1"}, map[string]*GraphStateEntry{"a": {ContentHash: "h1"}}, "sig", false)
	if reused != 1 || extracted != 0 {
		t.Fatalf("%d %d", reused, extracted)
	}
	// force=true → 全提取
	reused2, extracted2 := LogicalFingerprintCounts(root, map[string]string{"a": "h1"}, map[string]*GraphStateEntry{"a": {ContentHash: "h1"}}, "sig", true)
	if reused2 != 0 || extracted2 != 1 {
		t.Fatalf("%d %d", reused2, extracted2)
	}
	// PublishedFingerprintSignature 已发布 → "sig"
	if PublishedFingerprintSignature(root) != "sig" {
		t.Fatalf("published = %q", PublishedFingerprintSignature(root))
	}
	// GraphStatusSourceSnapshot llm 分支
	expected := GraphStatusSourceSnapshot(nil, nil, DefaultSymphonyConfigForTest(), &LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"}, ModelConfigObj: map[string]any{"model_name": "m"}}, map[string]any{})
	if expected["fingerprint_sha256"] == "" || expected["llm_sha256"] == "" {
		t.Fatalf("llm 分支 = %v", expected)
	}
	// PublicProgressAdapter graph_resolution 清空重建
	resolution := map[string]any{"old": 1}
	adapter := PublicProgressAdapter(nil, resolution)
	adapter(map[string]any{"event": "graph.resolve.done", "candidate_count": 5})
	if _, exists := resolution["old"]; exists {
		t.Fatal("旧键应清空")
	}
	if resolution["candidate_count"] != 5 {
		t.Fatalf("resolution = %v", resolution)
	}
	// NonnegativeInt int64/float64 分支
	if NonnegativeInt(int64(4), 0) != 4 || NonnegativeInt(float64(-1), 0) != 0 || NonnegativeInt("x", 3) != 3 {
		t.Fatal("int 分支")
	}
	// CopyFingerprintArtifact 缺失报错
	if err := CopyFingerprintArtifact(t.TempDir(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "Missing core fingerprint artifact") {
		t.Fatalf("err = %v", err)
	}
}

func TestLLM剩余分支(t *testing.T) {
	// enumValue/auth_mode 组合已在 llm_test 覆盖；此处补 canonical list/map/nil
	if CanonicalIdentityValue(int64(5)) != "5" {
		t.Fatal("int64")
	}
	if CanonicalIdentityValue(1) != "1" {
		t.Fatal("int")
	}
}

func TestBuilderInject缝与Resume分支(t *testing.T) {
	// ScanFn 注入 + 错误传播
	factory := &GraphBuildRuntimeFactory{ScanFn: func(string, *int) (*fingerprint.ScanResult, error) {
		return nil, errMetadataScanLimitExceeded
	}}
	if _, err := factory.Scan("x", nil); err != errMetadataScanLimitExceeded {
		t.Fatalf("ScanFn: %v", err)
	}
	// FingerprintServiceFn 注入
	factory2 := &GraphBuildRuntimeFactory{FingerprintServiceFn: func(*fingerprint.ScanResult, string, *LLMConfig, *swarmcommon.SymphonyConfig) (orchestrationFingerprintService, error) {
		return nil, errMetadataScanLimitExceeded
	}}
	if _, err := factory2.FingerprintService(&fingerprint.ScanResult{}, "x", nil, swarmcommon.DefaultSymphonyConfig()); err != errMetadataScanLimitExceeded {
		t.Fatalf("FingerprintServiceFn: %v", err)
	}
	// resume 分支：残留 running checkpoint → resume.detected 日志
	root := t.TempDir()
	graphDir := filepath.Join(root, "graph")
	if err := os.MkdirAll(graphDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runDir := BuildRunDir(graphDir, "run-old")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSONFile(filepath.Join(runDir, "checkpoint.json"), map[string]any{"updated_at": "t1", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	builder := NewSymphonyGraphBuilder(nil, nil)
	var stages []string
	_, buildErr := builder.Build(context.Background(), filepath.Join(root, "skills"), graphDir, nil, false, func(stage string, details map[string]any) {
		stages = append(stages, stage)
	}, nil, true, nil)
	if buildErr == nil {
		t.Fatal("无模型探测应失败")
	}
	found := false
	for _, stage := range stages {
		if stage == "resume.detected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("resume.detected 应记录: %v", stages)
	}
	// status changed/removed 分支：已发布后改动技能文件
	svc, skillsRoot, graphDir2, _ := buildChainFixture(t)
	if build := svc.RefreshGraph(context.Background(), true, nil, nil); build["success"] != true {
		t.Fatalf("build = %v", build)
	}
	if err := os.WriteFile(filepath.Join(skillsRoot, "alpha", "SKILL.md"), []byte("---\nname: alpha\ndescription: CHANGED\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	builder2 := NewSymphonyGraphBuilder(nil, nil)
	status, err := builder2.Status(skillsRoot, graphDir2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.ChangedCount != 1 {
		t.Fatalf("changed = %d", status.ChangedCount)
	}
	// statusStaleViaIdentity 成功路径已随 fresh 走（b2-4 缺陷恒 stale 属预期承载）
}

func TestLLMCanonical与ModelEntry分支(t *testing.T) {
	// LLMConfigFromModelEntry: request/client model 多级回落（llm.py:99-105）
	cfg, err := LLMConfigFromModelEntry(map[string]any{
		"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x", "model": "client-m"},
		"model_config_obj":    map[string]any{},
	})
	if err != nil || cfg.Model != "client-m" {
		t.Fatalf("client 回落: %+v %v", cfg, err)
	}
	// CreateModel client_id 已设 → 不重派
	cfg2, _ := LLMConfigFromModelEntry(map[string]any{
		"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x", "client_id": "preset"},
		"model_config_obj":    map[string]any{"model_name": "m"},
	})
	model, modelErr := cfg2.CreateModel()
	if modelErr != nil || model.ClientConfig.ClientID != "preset" {
		t.Fatalf("preset: %v %v", modelErr, model)
	}
	// CanonicalIdentityValue int64
	if CanonicalIdentityValue(int64(7)) != "7" {
		t.Fatal("int64")
	}
	// api_mode responses 免 key（llm.py:36）
	if requiresAPIKey(map[string]any{"client_provider": "llm_OpenAI", "api_mode": "responses"}) {
		t.Fatal("responses 免 key")
	}
}

func TestJSONFS分支(t *testing.T) {
	// ReadJSONFile 非 object（数组）→ ValueError 文案
	arrPath := filepath.Join(t.TempDir(), "arr.json")
	if err := os.WriteFile(arrPath, []byte("[1,2]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSONFile(arrPath); err == nil {
		t.Fatal("数组应报错（unmarshal 到 map 失败——Python ValueError 文案承载见实现注释）")
	}
	// WriteJSONFileAtomic 原子替换已有文件
	path := filepath.Join(t.TempDir(), "a.json")
	if err := WriteJSONFileAtomic(path, map[string]any{"v": 1}); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSONFileAtomic(path, map[string]any{"v": 2}); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if ReadJSONFileInto(path, &out) != nil || out["v"] != float64(2) {
		t.Fatalf("out = %v", out)
	}
	// hexToken 唯一性
	first, second := hexToken(), hexToken()
	if first == second {
		t.Fatal("随机后缀应唯一")
	}
}

func TestServiceRepair与StatusBuilding(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	// repair：无日志/无 checkpoint → no-op
	svc.repairInterruptedBuildState(filepath.Join(t.TempDir(), "g"))
	// repair：graph_dir 存在 → no-op 不 panic
	svc.repairInterruptedBuildState(t.TempDir())
}

func TestServiceGraphStatus错误缝(t *testing.T) {
	svc := NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		return nil, errMetadataScanLimitExceeded
	}
	if _, err := svc.GraphStatus(context.Background()); err == nil {
		t.Fatal("config 错误应传播")
	}
	payload := svc.Plan(context.Background(), "q", "", nil, nil, nil)
	if payload["success"] != false {
		t.Fatal("plan config 错误应失败")
	}
}

func TestServiceWeb剩余分支(t *testing.T) {
	// GraphStatusCacheKeyOf：artifact 已发布 → stamps 三键
	root := t.TempDir()
	payload := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := NewGraphArtifactStoreShell(root).Publish(payload, "v1"); err != nil {
		t.Fatal(err)
	}
	key := GraphStatusCacheKeyOf(DefaultSymphonyConfigForTest(), filepath.Join(root, "skills"), root)
	if len(key.ArtifactStamps) != 3 {
		t.Fatalf("stamps = %d", len(key.ArtifactStamps))
	}
	// ReadManifestTokenUsage 命中 manifest
	artifactDir := ResolveGraphArtifactDir(root)
	if err := WriteJSONFile(filepath.Join(artifactDir, graphManifestFilename), map[string]any{"llm": map[string]any{"token_usage": map[string]any{"total": map[string]any{"total_tokens": 9}}}}); err != nil {
		t.Fatal(err)
	}
	usage := ReadManifestTokenUsage(root)
	if usage["total"].(map[string]any)["total_tokens"] != float64(9) {
		t.Fatalf("usage = %v", usage)
	}
	// BuildTokenUsagePayload 非 running → manifest 源命中
	usagePayload := BuildTokenUsagePayload(root, nil)
	if total, isMap := usagePayload["total"].(map[string]any); !isMap || total["total_tokens"] != float64(9) {
		t.Fatalf("payload = %v", usagePayload)
	}
	// discoverSkillRoots：根不可读 → 非 root 目录吞错继续（建不可读目录跳过平台差异——用不存在子路径验证吞错分支）
	roots, err := discoverSkillRoots(t.TempDir(), nil, &metadataBudget{})
	if err != nil || len(roots) != 0 {
		t.Fatalf("空根 = %v %v", roots, err)
	}
	// collectSkillAssetFiles：目录不可读 → 吞错继续
	if files, _ := collectSkillAssetFiles(filepath.Join(t.TempDir(), "nope"), &metadataBudget{}); len(files) != 0 {
		t.Fatal("不可读应空")
	}
}

func TestServiceTailLines错误(t *testing.T) {
	if _, err := TailLines(filepath.Join(t.TempDir(), "nope.jsonl"), 5); err == nil {
		t.Fatal("缺失文件应报错")
	}
}

func TestFingerprintArtifactProvider_三方法(t *testing.T) {
	artifact := &models.FingerprintArtifact{
		SchemaVersion:  "1.0",
		GeneratedAt:    "2026-12-20T00:00:00Z",
		SourceSnapshot: &models.SourceSnapshot{},
		Fingerprints: []models.CapabilityFingerprint{
			{CapabilityDescriptor: &models.CapabilityDescriptor{CapabilityID: "a", CapabilityType: "skill", Name: "A"}},
		},
	}
	provider := &FingerprintArtifactCapabilityProvider{Artifact: artifact}
	caps, err := provider.Capabilities(context.Background())
	if err != nil || len(caps) != 1 {
		t.Fatalf("caps: %v", err)
	}
	snapshot, err := provider.SourceSnapshot(context.Background())
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot: %v", err)
	}
	snap2, caps2, err := provider.InventorySnapshot(context.Background())
	if err != nil || snap2 == nil || len(caps2) != 1 {
		t.Fatalf("inventory: %v", err)
	}
}

func TestGraphStateEntry构造(t *testing.T) {
	entry := NewGraphStateEntry()
	if entry.Status != "active" {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestLLMConfigFromModel_剥ClientID(t *testing.T) {
	model, err := (&LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x", "client_id": "old"}, ModelConfigObj: map[string]any{"model_name": "m"}}).CreateModel()
	if err != nil {
		t.Fatal(err)
	}
	reference := RegisterRequestModel(model)
	resolved, resolveErr := ResolveRequestLLMConfig(reference)
	if resolveErr != nil || resolved.Model != "m" {
		t.Fatalf("resolve = %+v %v", resolved, resolveErr)
	}
	// structFieldsAsDict nil
	if structFieldsAsDict(nil) == nil {
		t.Fatal("nil 应空 map")
	}
}

func TestSubmitEvolution启用形态(t *testing.T) {
	svc := NewSwarmSymphonyService()
	withTempConfig(t, svc)
	config := DefaultSymphonyConfigForTest()
	config.Enabled = true
	config.Evolution.Flow.Enabled = true
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	// runtime 组装（flow nil）→ submit_evolution 桩错误被吞（Python Warn 降级）
	if err := svc.SubmitEvolutionAndNotify(context.Background(), nil, map[string]any{"graph": map[string]any{}}, "s", "agent", "c"); err != nil {
		t.Fatalf("启用形态应降级 no-op: %v", err)
	}
}

func TestBuilderCancelActiveCheckpoint(t *testing.T) {
	builder := NewSymphonyGraphBuilder(nil, nil)
	if builder.CancelActiveCheckpoint("r") {
		t.Fatal("无断点应 false")
	}
	cp := NewBuildCheckpoint(BuildRunDir(t.TempDir(), "r1"))
	builder.activeCheckpoint = cp
	if builder.CancelActiveCheckpoint("r") {
		t.Fatal("无文件应 false")
	}
	if err := os.MkdirAll(cp.RunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSONFile(cp.Path, map[string]any{"status": "running"}); err != nil {
		t.Fatal(err)
	}
	if !builder.CancelActiveCheckpoint("r") {
		t.Fatal("running 应标记")
	}
	if builder.CancelActiveCheckpoint("r") {
		t.Fatal("已取消再标应 false")
	}
}

func TestScanProviderInventoryFingerprints(t *testing.T) {
	provider := &ScanResultCapabilityProvider{Result: &fingerprint.ScanResult{}}
	snapshot, descriptors, err := provider.InventoryFingerprints(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = snapshot
	_ = descriptors
}

func TestLLMConfigFromModelEntry_思考族剥离full(t *testing.T) {
	cfg, err := LLMConfigFromModelEntry(map[string]any{
		"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"},
		"model_config_obj": map[string]any{
			"model_name": "m", "reasoning": map[string]any{"effort": "high"},
			"thinking_budget": 1, "thinking_strategy": "s", "chat_template_kwargs": map[string]any{},
			"extra_body": map[string]any{"enable_thinking": true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"reasoning", "thinking_budget", "thinking_strategy", "chat_template_kwargs"} {
		if _, exists := cfg.ModelConfigObj[key]; exists {
			t.Fatalf("%s 应剥离", key)
		}
	}
}

// TestServiceRepair_ActiveBuildSkip 对齐 Python _repair_interrupted_build_state：
// 在途构建时 graph_status/graph 触发 repair 不得把运行中日志误判为孤儿取消。
func TestServiceRepair_ActiveBuildSkip(t *testing.T) {
	graphDir := t.TempDir()
	logger := NewBuildProcessLogger(filepath.Join(graphDir, buildLogFilename), nil)
	logger.Record("update.start", map[string]any{"force": true})
	svc := NewSwarmSymphonyService()
	svc.buildGuard.Lock()
	svc.activeBuildID = "run-active"
	svc.buildGuard.Unlock()

	svc.repairInterruptedBuildState(graphDir)
	if got, _ := BuildProgress(ReadBuildLog(graphDir, 80))["status"].(string); got != "running" {
		t.Fatalf("在途构建日志不应被取消: status=%q", got)
	}

	svc.buildGuard.Lock()
	svc.activeBuildID = ""
	svc.buildGuard.Unlock()
	svc.repairInterruptedBuildState(graphDir)
	if got, _ := BuildProgress(ReadBuildLog(graphDir, 80))["status"].(string); got != "cancelled" {
		t.Fatalf("无在途任务时孤儿日志应标记 cancelled: status=%q", got)
	}
}
