package flow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// newTestStore 临时 flow_dir 构造。
func newTestStore(t *testing.T) *FlowStore {
	t.Helper()
	return NewFlowStore(t.TempDir())
}

// validRecipe 形态合法的配方（recipe_id 12 位 hex）。
func validRecipe(id string, version int) *ExperienceRecipe {
	return &ExperienceRecipe{
		RecipeID:             id,
		Name:                 "combo",
		Version:              version,
		Status:               RecipeStatusDraft,
		Grade:                RecipeGradeCandidate,
		Applicability:        map[string]any{"task_description": "做海报"},
		CombinationStructure: map[string]any{"nodes": map[string]any{}, "edges": []any{}},
		SchemaVersion:        RecipeSchemaVersion,
	}
}

// TestFlowStore_AppendEvidence幂等 同 trace_id 二次追加返回 False。
func TestFlowStore_AppendEvidence幂等(t *testing.T) {
	store := newTestStore(t)
	evidence := &RecipeEvidence{TraceID: "t1", Query: "q", Outcome: OutcomeSuccess, Graph: map[string]any{}}
	if !store.AppendEvidence(evidence) {
		t.Fatalf("首次追加应成功")
	}
	if store.AppendEvidence(evidence) {
		t.Fatalf("重复追加应返回 False")
	}
	if len(store.ReadEvidence()) != 1 {
		t.Fatalf("证据数 = %d", len(store.ReadEvidence()))
	}
}

// TestFlowStore_AppendEvidence_ingested_at缺省补时间。
func TestFlowStore_AppendEvidence_ingested缺省(t *testing.T) {
	store := newTestStore(t)
	store.AppendEvidence(&RecipeEvidence{TraceID: "t1", Outcome: OutcomeSuccess})
	if store.ReadEvidence()[0].IngestedAt == "" {
		t.Fatalf("ingested_at 应自动补齐")
	}
}

// TestFlowStore_ReadEvidence坏行跳过 非法 JSON 行不中断。
func TestFlowStore_ReadEvidence坏行跳过(t *testing.T) {
	store := newTestStore(t)
	store.AppendEvidence(&RecipeEvidence{TraceID: "t1", Outcome: OutcomeSuccess})
	f, _ := os.OpenFile(store.EvidencePath(), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("not-json\n")
	_ = f.Close()
	store.AppendEvidence(&RecipeEvidence{TraceID: "t2", Outcome: OutcomeSuccess})
	if len(store.ReadEvidence()) != 2 {
		t.Fatalf("坏行应跳过，证据数 = %d", len(store.ReadEvidence()))
	}
}

// TestFlowStore_EvidenceFingerprint 只统计 success 且键序无关。
func TestFlowStore_EvidenceFingerprint(t *testing.T) {
	store := newTestStore(t)
	store.AppendEvidence(&RecipeEvidence{TraceID: "t1", Outcome: OutcomeSuccess, Graph: map[string]any{"a": 1.0}})
	store.AppendEvidence(&RecipeEvidence{TraceID: "t2", Outcome: OutcomeFailed})
	fp := store.EvidenceFingerprint(nil)
	if len(fp) != len("sha256:") + 64 {
		t.Fatalf("指纹长度异常 %q", fp)
	}
}

// TestFlowStore_RecipeDir逃逸拒绝 非法 recipe_id 报 invalid recipe_id。
func TestFlowStore_RecipeDir逃逸拒绝(t *testing.T) {
	store := newTestStore(t)
	for _, bad := range []string{"recipe_short", "../escape", "", "recipe_1234567890abc"} {
		if _, err := store.RecipeDir(bad); err == nil || err.Error() != "invalid recipe_id" {
			t.Fatalf("bad=%q err=%v", bad, err)
		}
	}
}

// TestFlowStore_RecipeVersionPath非正版本报错 对齐 store.py:128。
func TestFlowStore_RecipeVersionPath非正版本报错(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.RecipeVersionPath("recipe_000000000001", 0); err == nil || err.Error() != "recipe version must be a positive integer" {
		t.Fatalf("err = %v", err)
	}
}

// TestFlowStore_SaveRecipe版本化 current 指针与版本文件齐备。
func TestFlowStore_SaveRecipe版本化(t *testing.T) {
	store := newTestStore(t)
	id := "recipe_aaaaaaaaaaaa"
	if _, err := store.SaveRecipe(validRecipe(id, 1)); err != nil {
		t.Fatalf("save v1: %v", err)
	}
	if _, err := store.SaveRecipe(validRecipe(id, 2)); err != nil {
		t.Fatalf("save v2: %v", err)
	}
	v1 := store.ReadRecipe(id, 1)
	if v1 == nil || v1.Version != 1 {
		t.Fatalf("v1 读取异常: %v", v1)
	}
	// 无版本读取：current_state 优先（v2）
	current := store.ReadRecipe(id, 0)
	if current == nil || current.Version != 2 {
		t.Fatalf("current 应指向 v2: %+v", current)
	}
	if len(store.ListRecipeIDs()) != 1 || store.ListRecipeIDs()[0] != id {
		t.Fatalf("ListRecipeIDs = %v", store.ListRecipeIDs())
	}
	// current.json 指针内容
	data, _ := os.ReadFile(filepath.Join(store.Root, RecipesDirName, id, CurrentFilename))
	var pointer map[string]any
	_ = json.Unmarshal(data, &pointer)
	if pointer["version"] != float64(2) {
		t.Fatalf("current.json version = %v", pointer["version"])
	}
}

// TestFlowStore_UpdateRecipeCurrent 不产生新版本。
func TestFlowStore_UpdateRecipeCurrent(t *testing.T) {
	store := newTestStore(t)
	id := "recipe_bbbbbbbbbbbb"
	recipe := validRecipe(id, 1)
	if _, err := store.SaveRecipe(recipe); err != nil {
		t.Fatalf("save: %v", err)
	}
	recipe.Quality = map[string]any{"execution_count": 3.0}
	if _, err := store.UpdateRecipeCurrent(recipe); err != nil {
		t.Fatalf("update: %v", err)
	}
	versions := store.recipeVersionFiles(id)
	if len(versions) != 1 {
		t.Fatalf("版本文件数 = %d", len(versions))
	}
	if store.ReadRecipe(id, 0).Quality["execution_count"] != 3.0 {
		t.Fatalf("quality 未刷新")
	}
}

// TestFlowStore_Package与Review往返。
func TestFlowStore_Package与Review往返(t *testing.T) {
	store := newTestStore(t)
	pkg := map[string]any{"package_id": "cap-000000000001", "target_kind": "skill"}
	if _, err := store.SavePackage(pkg); err != nil {
		t.Fatalf("save package: %v", err)
	}
	if store.ReadPackage("cap-000000000001") == nil {
		t.Fatalf("read package 应命中")
	}
	if store.ReadPackage("cap-bad") != nil {
		t.Fatalf("非法 id 应返回 nil")
	}
	review := map[string]any{"package_id": "cap-000000000001", "review_id": "review_000000000001", "verdict": VerdictApproved}
	path, err := store.SaveReview(review)
	if err != nil {
		t.Fatalf("save review: %v", err)
	}
	if filepath.Base(filepath.Dir(filepath.Dir(path))) != "reviews" {
		t.Fatalf("review 路径异常: %s", path)
	}
	if len(store.ReadReviews("cap-000000000001")) != 1 {
		t.Fatalf("reviews 数异常")
	}
	if len(store.ListPackages()) != 1 {
		t.Fatalf("packages 数异常")
	}
}

// TestFlowStore_Acknowledge三态 add→duplicate False→release→is False。
func TestFlowStore_Acknowledge三态(t *testing.T) {
	store := newTestStore(t)
	id, version := "recipe_cccccccccccc", 1
	if !store.AcknowledgeCandidate(id, version) {
		t.Fatalf("首次确认应成功")
	}
	if store.AcknowledgeCandidate(id, version) {
		t.Fatalf("重复确认应 False")
	}
	if !store.IsCandidateAcknowledged(id, version) {
		t.Fatalf("确认态应真")
	}
	if !store.ReleaseCandidate(id, version) {
		t.Fatalf("释放应成功")
	}
	if store.IsCandidateAcknowledged(id, version) {
		t.Fatalf("释放后应假")
	}
	if store.AcknowledgeCandidate("recipe_bad", 1) || store.AcknowledgeCandidate(id, 0) {
		t.Fatalf("非法入参应 False")
	}
}

// TestFlowStore_ArtifactDir packages/<id>/<kind> 结构。
func TestFlowStore_ArtifactDir(t *testing.T) {
	store := newTestStore(t)
	dir, err := store.ArtifactDir("cap-000000000001", TargetKindSkill)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := filepath.Join(store.Root, PackagesDirName, "cap-000000000001", "skill")
	if dir != want {
		t.Fatalf("dir = %s want %s", dir, want)
	}
	if _, err := store.ArtifactDir("cap-000000000001", "Plugin"); err == nil {
		t.Fatalf("target_kind 应小写开头校验拒绝")
	}
}

// TestFlowStore_SafeChild符号链接逃逸拒绝 symlink 指向 root 外。
func TestFlowStore_SafeChild符号链接逃逸拒绝(t *testing.T) {
	store := newTestStore(t)
	outside := t.TempDir()
	link := filepath.Join(store.Root, RecipesDirName)
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	if os.Symlink(outside, link) != nil {
		t.Skip("symlink 不可用")
	}
	if _, err := safeChild(store.Root, RecipesDirName, "recipe_000000000001"); err == nil {
		t.Fatalf("符号链接逃逸应拒绝")
	}
}

// TestFlowStore_FileSha256 文件内容指纹。
func TestFlowStore_FileSha256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(path, []byte("hello"), 0o644)
	got := FileSha256(path)
	want := ContentHash("hello")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
