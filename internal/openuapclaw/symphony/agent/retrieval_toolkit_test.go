package agent

import (
	"context"
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeSkillDirs 造技能目录集。
func makeSkillDirs(t *testing.T, root string, names []string) {
	for _, name := range names {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: " + name + "\ndescription: Skill for " + name + "\n---\nbody of " + name
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestScanSkillRecords 扫描形态
func TestScanSkillRecords(t *testing.T) {
	root := t.TempDir()
	makeSkillDirs(t, root, []string{"alpha", "beta"})
	records := ScanSkillRecords(root)
	if len(records) != 2 {
		t.Fatalf("记录数=%d", len(records))
	}
	if records[0].WorkerID != "alpha" || records[0].Name != "alpha" {
		t.Fatalf("字段漂移: %+v", records[0])
	}
	if records[0].Description != "Skill for alpha" {
		t.Fatalf("描述漂移: %q", records[0].Description)
	}
	if records[0].ContentHash == "" {
		t.Fatal("内容哈希缺失")
	}
	if len(ScanSkillRecords(filepath.Join(t.TempDir(), "missing"))) != 0 {
		t.Fatal("缺目录应空")
	}
}

// TestToolkitBuildIndexFallback 无 LLM 回退全链（fresh→reuse/强制重建→发布）
func TestToolkitBuildIndexFallback(t *testing.T) {
	root := t.TempDir()
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha", "beta"})
	toolkit, err := NewAgenticSkillRetrievalToolkit(root, nil, skillsDir, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 首次构建（无 LLM → 回退树，strict_failure=false）
	result := toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")
	if result["success"] != true {
		t.Fatalf("回退构建应成功: %v", result)
	}
	if !isCompleteIndex(toolkit.IndexDir) {
		t.Fatal("索引产物不完整")
	}
	// 二次构建 → fresh reuse
	result2 := toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")
	data := result2["data"].(map[string]any)
	buildState := data["build"].(map[string]any)
	if buildState["stage"] != "reuse" {
		t.Fatalf("应复用: %v", buildState["stage"])
	}
	// force 重建：基线存在+preserve → allow_fallback_tree=False → 无 LLM 失败
	// （对齐 Python：成功的扁平回退不得在无 LLM 时顶替可用分类树）
	result3 := toolkit.BuildIndex(nil, "", true, nil, nil, nil, nil, nil, "")
	if result3["success"] != false {
		t.Fatalf("对齐 Python：应失败: %v", result3)
	}
}

// TestToolkitBuildIndexNoSkills 空记录失败态
func TestToolkitBuildIndexNoSkills(t *testing.T) {
	toolkit, err := NewAgenticSkillRetrievalToolkit(t.TempDir(), nil, "", nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")
	if result["success"] != false {
		t.Fatal("空记录应失败")
	}
	if !strings.Contains(result["result"].(string), "no enabled skills") {
		t.Fatalf("文案漂移: %v", result["result"])
	}
}

// TestToolkitStrictFailureNoLLM 严格失败模式无 LLM
func TestToolkitStrictFailureNoLLM(t *testing.T) {
	cfg := NewSkillIndexBuildConfig()
	cfg.StrictFailure = true
	cfg.PreservePreviousIndexOnFailure = false
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha"})
	toolkit, err := NewAgenticSkillRetrievalToolkit(t.TempDir(), nil, "", cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := toolkit.BuildIndex(nil, skillsDir, false, nil, nil, nil, nil, nil, "")
	if result["success"] != false {
		t.Fatal("严格无 LLM 应失败")
	}
	if errPayload, ok := result["error"].(map[string]any); !ok || errPayload["code"] != "llm_config_missing" {
		t.Fatalf("错误码漂移: %v", result["error"])
	}
}

// TestToolkitLoadIndexStatus 状态装载
func TestToolkitLoadIndexStatus(t *testing.T) {
	root := t.TempDir()
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha"})
	toolkit, _ := NewAgenticSkillRetrievalToolkit(root, nil, skillsDir, nil, nil, nil, nil)
	status := toolkit.LoadIndexStatus("", true, false, false)
	if status["status"] != "idle" {
		t.Fatalf("初始态漂移: %v", status["status"])
	}
	if toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")["success"] != true {
		t.Fatal("构建失败")
	}
	status = toolkit.LoadIndexStatus("", true, false, false)
	if status["status"] != "success" || status["fresh"] != true {
		t.Fatalf("构建后态漂移: %v %v", status["status"], status["fresh"])
	}
	if status["indexed_count"].(int) != 1 {
		t.Fatalf("计数漂移: %v", status["indexed_count"])
	}
}

// TestToolkitLoadIndexTree 树大纲
func TestToolkitLoadIndexTree(t *testing.T) {
	root := t.TempDir()
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha", "beta"})
	toolkit, _ := NewAgenticSkillRetrievalToolkit(root, nil, skillsDir, nil, nil, nil, nil)
	toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")
	result := toolkit.LoadIndexTree("en", 400, true, false)
	if result["success"] != true {
		t.Fatalf("树装载失败: %v", result)
	}
	outline := result["result"].(string)
	if !strings.Contains(outline, "Skills") {
		t.Fatalf("大纲漂移: %s", outline)
	}
}

// TestToolkitBranchPeek 查看
func TestToolkitBranchPeek(t *testing.T) {
	root := t.TempDir()
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha"})
	toolkit, _ := NewAgenticSkillRetrievalToolkit(root, nil, skillsDir, nil, nil, nil, nil)
	toolkit.BuildIndex(nil, "", false, nil, nil, nil, nil, nil, "")
	result := toolkit.BranchPeek([]string{"ROOT"}, nil)
	if result["success"] != true {
		t.Fatalf("peek 失败: %v", result)
	}
	detailed := result["detailed_output"].(map[string]any)
	tree := detailed["skill_tree"].(map[string]any)
	if len(tree["steps"].([]map[string]any)) != 1 {
		t.Fatal("步骤漂移")
	}
}

// TestToolkitAsyncBuildAndCancel 异步构建与取消
func TestToolkitAsyncBuildAndCancel(t *testing.T) {
	root := t.TempDir()
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha", "beta"})
	toolkit, _ := NewAgenticSkillRetrievalToolkit(root, nil, skillsDir, nil, nil, nil, nil)
	result := toolkit.BuildIndexAsync(nil, "", false, nil, nil, false)
	if result["success"] != true {
		t.Fatal("异步启动失败")
	}
	// 等待完成
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status := toolkit.LoadIndexStatus("", true, false, false)
		if status["status"] != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// cancel 无活跃任务 → idle 文案
	cancelResult := toolkit.CancelBuild("", false, 0.1)
	if cancelResult["success"] != true {
		t.Fatal("取消应答漂移")
	}
}

// TestSelectBuildPlan 计划差分
func TestSelectBuildPlan(t *testing.T) {
	toolkit, _ := NewAgenticSkillRetrievalToolkit(t.TempDir(), nil, "", nil, nil, nil, nil)
	records := []SkillRecord{
		{Name: "a", WorkerID: "a", Enabled: true},
		{Name: "b", WorkerID: "b", Enabled: true},
	}
	// force → build
	if got := toolkit.selectBuildPlan(records, true, "", nil); got.Operation != "build" {
		t.Fatalf("force 漂移: %s", got.Operation)
	}
	// 无基线 → build
	if got := toolkit.selectBuildPlan(records, false, "", nil); got.Operation != "build" {
		t.Fatalf("无基线漂移: %s", got.Operation)
	}
	// 有基线（相同哈希）→ 需经 committed_state
	committed := map[string]any{
		"record_hashes": recordHashesAny(recordHashes(records)),
	}
	// 基线目录需含完整三件套（Python is_complete_index 判定）
	baseDir := t.TempDir()
	for _, name := range []string{build.TreeIndexFilename, build.CatalogFilename, build.IndexManifestFilename} {
		if err := os.WriteFile(filepath.Join(baseDir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := toolkit.selectBuildPlan(records, false, baseDir, committed); got.Operation != "build" {
		t.Fatalf("无差分应 build: %s", got.Operation)
	}
	// 纯新增 → add
	newRecords := append(records, SkillRecord{Name: "c", WorkerID: "c", Enabled: true})
	plan := toolkit.selectBuildPlan(newRecords, false, baseDir, committed)
	if plan.Operation != "add" || len(plan.Records) != 1 {
		t.Fatalf("add 漂移: %s %d", plan.Operation, len(plan.Records))
	}
	// 纯删除 → delete
	plan = toolkit.selectBuildPlan(records[:1], false, baseDir, committed)
	if plan.Operation != "delete" || len(plan.Records) != 1 {
		t.Fatalf("delete 漂移: %s %d", plan.Operation, len(plan.Records))
	}
}

// TestWriteRecordsJSONL 七键包装
func TestWriteRecordsJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills.jsonl")
	records := []SkillRecord{{Name: "Alpha", WorkerID: "alpha", Description: "d", SkillMDPath: "/p", Content: "c"}}
	if err := writeRecordsJSONL(records, path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var payload struct {
		ContentExtendParam map[string]any `json:"contentExtendParam"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ContentExtendParam["skillId"] != "alpha" {
		t.Fatalf("包装漂移: %v", payload.ContentExtendParam)
	}
}

// TestRenderTreeOutline 大纲渲染
func TestRenderTreeOutline(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "Skills", "type": "branch"},
		{"cid": "Skills.grp", "type": "branch"},
		{"cid": "Skills.grp.w1", "type": "leaf", "worker_id": "w1"},
	}
	outline := renderTreeOutline(nodes, 10)
	if !strings.Contains(outline, "`Skills`") || !strings.Contains(outline, "-> `w1`") {
		t.Fatalf("大纲漂移: %s", outline)
	}
	truncated := renderTreeOutline(nodes, 2)
	if !strings.Contains(truncated, "truncated at 2 nodes") {
		t.Fatal("截断漂移")
	}
}

// TestFirstDescriptionLine 首行过滤
func TestFirstDescriptionLine(t *testing.T) {
	got := firstDescriptionLine("Select when: x\ncore line\nDon't select when: y")
	if got != "core line" {
		t.Fatalf("过滤漂移: %q", got)
	}
}

// TestCoerceProgress 钳制
func TestCoerceProgress(t *testing.T) {
	if coerceProgress(1.5) != 1 || coerceProgress(-0.5) != 0 || coerceProgress(0.5) != 0.5 {
		t.Fatal("钳制漂移")
	}
}

// slowLLMClient 慢速 fake LLM（2.5s 延迟，模拟真实构建时长）。
type slowLLMClient struct{}

// ChatCompletion 慢速应答。
func (slowLLMClient) ChatCompletion(ctx context.Context, req *tree.ChatRequest) (*tree.ChatResponse, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(2500 * time.Millisecond):
	}
	return &tree.ChatResponse{Choices: []tree.ChatChoice{{MessageContent: "{}"}}}, nil
}

// TestAsyncBuildStatusNotBlocked 异步构建期间状态轮询不阻塞（批四锁对齐回归：
// Python build 线程不持实例锁——Status 须在构建进行中即时返回 running，
// 而非阻塞到构建结束）。
func TestAsyncBuildStatusNotBlocked(t *testing.T) {
	cfg := NewSkillIndexBuildConfig()
	cfg.StrictFailure = true
	cfg.PreservePreviousIndexOnFailure = false
	toolkit, err := NewAgenticSkillRetrievalToolkit(t.TempDir(), nil, "", cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	skillsDir := t.TempDir()
	makeSkillDirs(t, skillsDir, []string{"alpha"})
	llmCfg := &LLMConfig{Model: "fake", APIKey: "k", Client: slowLLMClient{}}
	start := time.Now()
	result := toolkit.BuildIndexAsync(nil, skillsDir, true, nil, llmCfg, false)
	if result["success"] != true {
		t.Fatalf("异步启动应成功: %v", result)
	}
	// 轮询 Status：须在远小于构建时长内返回（锁对齐前会阻塞 2.5s+）
	deadline := time.Now().Add(800 * time.Millisecond)
	observed := ""
	for time.Now().Before(deadline) {
		result := toolkit.CheckBuildStatus("", false, false, false)
		if data, ok := result["data"].(map[string]any); ok {
			observed = pyStrAny(data["status"])
			if observed != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if observed == "" {
		t.Fatalf("状态轮询被构建阻塞（elapsed=%v）：锁未对齐", elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("首次状态返回过慢 elapsed=%v", elapsed)
	}
	// 取消并等待 goroutine 退出（避免泄漏）
	toolkit.CancelBuild("", true, 3)
}
