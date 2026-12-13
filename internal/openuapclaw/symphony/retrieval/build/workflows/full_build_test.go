package workflows

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// makeSkillEntries 预扫条目。
func makeSkillEntries(names []string) map[string]map[string]any {
	scanned := map[string]map[string]any{}
	for _, n := range names {
		scanned[n] = map[string]any{"id": n, "name": n, "description": "Skill for " + n, "path": "/p/" + n}
	}
	return scanned
}

// TestNewIndexBuildWorkflow 构造归一
func TestNewIndexBuildWorkflow(t *testing.T) {
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	w, err := NewIndexBuildWorkflow([]string{" /a ", "", "/b"}, "/tmp/out", resolved, "skill", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.itemPaths) != 2 || w.manifestItemPaths[0] != "/a" {
		t.Fatalf("归一漂移: %v", w.itemPaths)
	}
	if !filepath.IsAbs(w.outputDir) {
		t.Fatal("输出应绝对化")
	}
	// 非法类型
	_, err = NewIndexBuildWorkflow(nil, "/tmp/out", resolved, "bogus", nil, nil)
	if err == nil {
		t.Fatal("非法类型应报错")
	}
}

// TestIndexBuildWorkflowPreScannedFallback 无 LLM 回退树全流程
func TestIndexBuildWorkflowPreScannedFallback(t *testing.T) {
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil) // 无 LLM → 回退
	outDir := t.TempDir()
	w, err := NewIndexBuildWorkflow(nil, outDir, resolved, "skill",
		makeSkillEntries([]string{"alpha", "beta"}), []string{"/src/items"})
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
	// 产物三件：tree_index/catalog/manifest
	for _, name := range []string{build.TreeIndexFilename, build.CatalogFilename, build.IndexManifestFilename} {
		if _, err := os.Stat(filepath.Join(outDir, name)); err != nil {
			t.Fatalf("产物缺失: %s", name)
		}
	}
	// HTML 未开启 → 无产物且无残留
	if _, err := os.Stat(filepath.Join(outDir, build.TreeHTMLFilename)); !os.IsNotExist(err) {
		t.Fatal("HTML 应被清理")
	}
	// catalog 两记录
	raw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	if !strings.Contains(string(raw), `"worker_id":"alpha"`) || !strings.Contains(string(raw), `"worker_id":"beta"`) {
		t.Fatalf("catalog 漂移: %s", raw)
	}
	// manifest
	manifestRaw, _ := os.ReadFile(filepath.Join(outDir, build.IndexManifestFilename))
	if !strings.Contains(string(manifestRaw), `"mode": "full"`) {
		t.Fatalf("manifest 漂移: %s", manifestRaw)
	}
}

// TestIndexBuildWorkflowAggregateDir 聚合目录回退全流程
func TestIndexBuildWorkflowAggregateDir(t *testing.T) {
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	// item_paths 传各技能根目录（Python detect_item_root 语义：目录自身含
	// SKILL.md 才是根，父目录被跳过）
	skillA := filepath.Join(t.TempDir(), "alpha")
	makeSkillRoot(t, skillA)
	skillB := filepath.Join(t.TempDir(), "beta")
	makeSkillRoot(t, skillB)
	outDir := t.TempDir()
	w, err := NewIndexBuildWorkflow([]string{skillA, skillB}, outDir, resolved, "skill", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Build(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	t.Logf("CATALOG=%s", raw)
	if !strings.Contains(string(raw), "alpha") {
		t.Fatalf("聚合目录记录漂移: %s", raw)
	}
}

// TestBuildTreeViaBuilder 递归构建转发装配
func TestBuildTreeViaBuilder(t *testing.T) {
	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "Routing pass") {
			return map[string]any{"assignments": map[string]any{
				"a-a0": "search-research", "b-b1": "writing-content",
				"c-a2": "search-research", "d-b3": "writing-content"}}
		}
		return map[string]any{}
	})
	defer server.Close()
	resolved, _ := ResolveBuildConfig(NewBuildConfig(), nil)
	resolved.LLMModel = "m"
	resolved.TreeLLMAPIKey = "k"
	resolved.TreeLLMBaseURL = server.srv.URL
	outDir := t.TempDir()
	preset, err := buildTreeViaBuilder(outDir, filepath.Join(outDir, build.TreeIndexFilename),
		resolved, nil, makeSkillEntries([]string{"a-a0", "b-b1", "c-a2", "d-b3"}), "skill")
	if err != nil {
		t.Fatal(err)
	}
	if preset["nodes"] == nil {
		t.Fatal("预设空")
	}
}

// TestTreeManagerConfigAssembly 管理配置装配
func TestTreeManagerConfigAssembly(t *testing.T) {
	cfg := NewBuildConfig()
	cfg.TreeSkillProfilesEnabled = true
	resolved, _ := ResolveBuildConfig(cfg, nil)
	mcfg := treeManagerConfig(resolved)
	if mcfg.Build.MaxWorkers != resolved.TreeMaxWorkers || mcfg.Build.SkillProfilesEnabled != true {
		t.Fatal("装配漂移")
	}
	// 展示目录推断
	parent := t.TempDir()
	makeSkillRoot(t, filepath.Join(parent, "a"))
	paths := []ResolvedItemPath{{SourceType: "local_dir", MaterializedDir: filepath.Join(parent, "a")}}
	if got := inferDisplaySkillsDir(paths); got != parent {
		t.Fatalf("展示目录漂移: %s", got)
	}
	if got := inferDisplaySkillsDir([]ResolvedItemPath{{SourceType: "local_zip"}}); got != "" {
		t.Fatalf("zip 无展示目录: %s", got)
	}
}

// closeableServer 可关停测试端点。
type closeableServer struct {
	srv *httptest.Server
}

func (s *closeableServer) Close() { s.srv.Close() }

// httptestServerFor 阶段化 fake 端点（OpenAI 兼容信封）。
func httptestServerFor(respond func(prompt string) map[string]any) *closeableServer {
	handler := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				prompt = m.Content
			}
		}
		body, _ := json.Marshal(respond(prompt))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": string(body)}}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}
	return &closeableServer{srv: httptest.NewServer(http.HandlerFunc(handler))}
}
