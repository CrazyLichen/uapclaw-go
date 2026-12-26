// fetchGitcode 单元测试。
// 对应 Python 锚：gitcode.py 各 helper 分支 + 服务类核心链。
package personal_context

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGitcodeValidateBranch_安全分支 非法形态拒绝。
func TestGitcodeValidateBranch_安全分支(t *testing.T) {
	for _, branch := range []string{"-lead", ".dot", "a..b", "a//b", "@{x}", "a\\b", "end.", "end.lock", "", strings.Repeat("a", 256)} {
		if _, err := gitcodeValidateBranch(branch); err == nil {
			t.Fatalf("非法分支 %q 应拒绝", branch)
		}
	}
	value, err := gitcodeValidateBranch("feature/x_1.0")
	if err != nil || value != "feature/x_1.0" {
		t.Fatalf("合法分支: %v %v", value, err)
	}
}

// TestGitcodeValidateGitPath_注入拒绝 注入/越界/保留名。
func TestGitcodeValidateGitPath_注入拒绝(t *testing.T) {
	for _, path := range []string{
		"", strings.Repeat("a", 4097), "a\\b", "/abs", "C:x", "a/../b", "a/./b",
		"trailing.", "trailing ", "bad<>pipe", ".git", "COM1", "aux.md",
	} {
		if err := gitcodeValidateGitPath(path); err == nil {
			t.Fatalf("非法路径 %q 应拒绝", path)
		}
	}
	if err := gitcodeValidateGitPath("src/main.go"); err != nil {
		t.Fatalf("合法路径: %v", err)
	}
}

// TestGitcodeValidateGitTree_解析与守卫 形态/特殊文件/重复/体积。
func TestGitcodeValidateGitTree_解析与守卫(t *testing.T) {
	sha := strings.Repeat("f", 40)
	tree := "100644 blob " + sha + " 12\tREADME.md\x00" +
		"100755 blob " + sha + " 3\tsrc/run.sh\x00"
	files, size, err := gitcodeValidateGitTree([]byte(tree))
	if err != nil {
		t.Fatal(err)
	}
	if files != 2 || size != 15 {
		t.Fatalf("计数: %d %d", files, size)
	}
	// 非常规 mode（symlink 120000）→ 拒绝
	bad := "120000 blob " + sha + " 5\tlink\x00"
	if _, _, err := gitcodeValidateGitTree([]byte(bad)); err == nil {
		t.Fatal("symlink 条目应拒绝")
	}
	// 重复路径（casefold）→ 拒绝
	dup := "100644 blob " + sha + " 1\tA.txt\x00100644 blob " + sha + " 1\ta.txt\x00"
	if _, _, err := gitcodeValidateGitTree([]byte(dup)); err == nil {
		t.Fatal("重复路径应拒绝")
	}
}

// TestGitcodeRewriteReadmeLinks_链接改写 相对链接对 revision 绝对化。
func TestGitcodeRewriteReadmeLinks_链接改写(t *testing.T) {
	sha := strings.Repeat("9", 40)
	markdown := "[docs](docs/guide.md) ![img](assets/p.png) [skip](#anchor) [abs](/root/x.md) [ext](https://e.com/a)"
	rewritten := gitcodeRewriteReadmeLinks(markdown, "o", "r", sha)
	if !strings.Contains(rewritten, "https://gitcode.com/o/r/blob/"+sha+"/docs/guide.md") {
		t.Fatalf("相对链接未改写: %s", rewritten)
	}
	if !strings.Contains(rewritten, "https://gitcode.com/o/r/raw/"+sha+"/assets/p.png") {
		t.Fatalf("图片链接应走 raw: %s", rewritten)
	}
	if !strings.Contains(rewritten, "](#anchor)") {
		t.Fatalf("锚点不应改写: %s", rewritten)
	}
	if !strings.Contains(rewritten, "https://e.com/a") {
		t.Fatalf("绝对 URL 不应改写: %s", rewritten)
	}
}

// TestGitcodeSelectFairCandidates_公平均分 单例 lane 保全 + 轮转配额。
func TestGitcodeSelectFairCandidates_公平均分(t *testing.T) {
	mk := func(lane, id string) map[string]any {
		title := lane + id
		content := "c"
		return map[string]any{
			"stable_id": id, "revision_id": id, "candidate_time": "2024-01-01T00:00:00Z",
			"resource_lane": lane, "locator": "loc", "item": &RawChangeItem{
				LogicalID: id, RevisionID: id, Operation: "upsert",
				Title: &title, Content: &content, OriginalRef: "loc",
			},
		}
	}
	candidates := []map[string]any{
		mk("readme", "r1"), mk("code", "c1"),
		mk("issue", "i1"), mk("issue", "i2"), mk("issue", "i3"),
		mk("commit", "k1"), mk("commit", "k2"),
	}
	selected, err := gitcodeSelectFairCandidates(candidates, nil, 4, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 4 {
		t.Fatalf("选择数: %d", len(selected))
	}
	lanes := map[string]int{}
	for _, candidate := range selected {
		lanes[candidate["resource_lane"].(string)]++
	}
	// 单例 lane（readme/code）保全 + issue/commit 轮转各一
	if lanes["readme"] != 1 || lanes["code"] != 1 || lanes["issue"] != 1 || lanes["commit"] != 1 {
		t.Fatalf("均分错误: %v", lanes)
	}
}

// TestGitcodeIsPullRequestIssue_PR判定 两种形态。
func TestGitcodeIsPullRequestIssue_PR判定(t *testing.T) {
	if !gitcodeIsPullRequestIssue(map[string]any{"pull_request": map[string]any{}}) {
		t.Fatal("pull_request 键应判定 true")
	}
	if !gitcodeIsPullRequestIssue(map[string]any{"type": "pull_request"}) {
		t.Fatal("type=pull_request 应判定 true")
	}
	if gitcodeIsPullRequestIssue(map[string]any{"type": "issue"}) {
		t.Fatal("type=issue 应判定 false")
	}
}

// TestGitcodeServicePrepareRun_发现面 httptest 上游 readme+issues+commits。
func TestGitcodeServicePrepareRun_发现面(t *testing.T) {
	sha := strings.Repeat("a", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v5/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"default_branch": "main", "sha": sha,
			"pushed_at": "2024-01-01T00:00:00Z",
		})
	})
	mux.HandleFunc("/api/v5/repos/o/r/contents/README.md", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": "[guide](docs/g.md)", "encoding": "none",
			"html_url": "https://gitcode.com/o/r/blob/main/README.md",
		})
	})
	mux.HandleFunc("/api/v5/repos/o/r/issues", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"number": 1, "title": "issue", "body": "b",
			"html_url":   "https://gitcode.com/o/r/issues/1",
			"updated_at": "2024-01-01T00:00:00Z",
		}})
	})
	mux.HandleFunc("/api/v5/repos/o/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/api/v5/repos/o/r/commits", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"id": sha, "title": "commit", "message": "msg",
			"html_url":       "https://gitcode.com/o/r/commit/" + sha,
			"committed_date": "2024-01-01T00:00:00Z",
		}})
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIRoot := gitcodeAPIRoot
	gitcodeAPIRoot = upstream.URL + "/api/v5"
	defer func() { gitcodeAPIRoot = originalAPIRoot }()

	maxItems := 25
	svc := &GitCodeFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-gitcode",
			MaxItemsPerRun: &maxItems,
			TimeRange:      map[string]any{"mode": "all"},
			Source:         map[string]any{"owner": "o", "repo": "r", "resources": toAnyList([]string{"readme", "issues", "pull_requests", "commits"})},
			Credentials:    map[string]string{"pat": "pat"},
		},
	}
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 3 {
		t.Fatalf("期望 readme+issue+commit 三候选，got %d", len(candidates))
	}
	lanes := map[string]bool{}
	for _, candidate := range candidates {
		lanes[candidate["resource_lane"].(string)] = true
	}
	if !lanes["readme"] || !lanes["issue"] || !lanes["commit"] {
		t.Fatalf("lane 缺失: %v", lanes)
	}
}

// TestGitcodeServiceFetch_空候选批与PAT缺失 空批形态。
func TestGitcodeServiceFetch_空候选批与PAT缺失(t *testing.T) {
	svc := &GitCodeFetchService{config: &PersonalContextFetchServiceConfig{ServiceID: "s"}}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, nil, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].BatchID != "batch-0" {
		t.Fatalf("空候选批: %+v", batches)
	}
}

// TestGitcodeServicePrepareRun_PAT缺失 无 PAT → 错误。
func TestGitcodeServicePrepareRun_PAT缺失(t *testing.T) {
	svc := &GitCodeFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID: "s",
			Source:    map[string]any{"owner": "o", "repo": "r"},
		},
	}
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false); err == nil {
		t.Fatal("无 PAT 应报错")
	}
}

// TestGitcodeFinishRun_清理 commit/abort 共享路径。
func TestGitcodeFinishRun_清理(t *testing.T) {
	svc := &GitCodeFetchService{
		home:   t.TempDir(),
		config: &PersonalContextFetchServiceConfig{ServiceID: "svc-fin"},
	}
	root, _ := gitcodeServiceRoot(svc.home, "svc-fin")
	candidate := filepath.Join(root, "candidate")
	if err := os.MkdirAll(candidate, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := gitcodeWriteMarker(candidate, "run-9", "o", "r", strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	// run 不匹配 → 不删
	if err := svc.CommitRun(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(candidate); err != nil {
		t.Fatal("run 不匹配不应删除")
	}
	// run 匹配 → 删除
	if err := svc.AbortRun(context.Background(), "run-9"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(candidate); !os.IsNotExist(err) {
		t.Fatalf("匹配后应删除: %v", err)
	}
}
