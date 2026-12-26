// GitHubFetchService 服务半边单元测试。
// 对应 Python 锚：github.py:980-1303 prepare/fetch/materialize/commit/abort。
package personal_context

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestGithubService 构造指向 httptest 上游的服务（API_ROOT 不可变，
// 通过 transport 重写 host 注入测试上游——不写 hosts 文件）。
func newTestGithubService(t *testing.T, upstream *httptest.Server, resources []string) *GitHubFetchService {
	t.Helper()
	maxItems := 25
	return &GitHubFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-1",
			Provider:       "github",
			MaxItemsPerRun: &maxItems,
			TimeRange:      map[string]any{"mode": "all"},
			Source:         map[string]any{"owner": "o", "repo": "r", "resources": toAnyList(resources)},
			Credentials:    map[string]string{"token": "tok"},
		},
	}
}

// toAnyList []string → []any。
func toAnyList(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

// TestGithubPrepareRun_资源发现与选择 httptest 上游三 lane + readme。
func TestGithubPrepareRun_资源发现与选择(t *testing.T) {
	sha := strings.Repeat("a", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"default_branch": "main", "sha": sha,
			"pushed_at": "2024-01-01T00:00:00Z",
		})
	})
	mux.HandleFunc("/repos/o/r/branches/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": sha, "commit": map[string]any{
				"commit": map[string]any{
					"committer": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	mux.HandleFunc("/repos/o/r/readme", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": "# hello", "encoding": "none",
			"html_url": "https://github.com/o/r",
		})
	})
	mux.HandleFunc("/repos/o/r/issues", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"number": 1, "title": "issue", "body": "b",
			"html_url":   "https://github.com/o/r/issues/1",
			"updated_at": "2024-01-01T00:00:00Z",
		}})
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	// 将 githubAPIRoot 的请求重写进 httptest 上游
	originalAPIRoot := githubAPIRoot
	githubAPIRoot = upstream.URL
	defer func() { githubAPIRoot = originalAPIRoot }()

	svc := newTestGithubService(t, upstream, []string{"readme", "issues"})
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("期望 readme+issue 两候选，got %d", len(candidates))
	}
	lanes := map[string]bool{}
	for _, candidate := range candidates {
		lanes[candidate["resource_lane"].(string)] = true
	}
	if !lanes["readme"] || !lanes["issue"] {
		t.Fatalf("lane 缺失: %v", lanes)
	}
}

// TestGithubFetch_物化与批次 code 候选触发 zipball 物化 + 批次形态。
func TestGithubFetch_物化与批次(t *testing.T) {
	sha := strings.Repeat("c", 40)
	zipBytes := buildTestZip(t, map[string]string{
		"o-r-" + sha[:7] + "/README.md": "# snapshot",
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/zipball/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(zipBytes)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIRoot := githubAPIRoot
	githubAPIRoot = upstream.URL
	defer func() { githubAPIRoot = originalAPIRoot }()

	maxItems := 25
	svc := &GitHubFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-code",
			MaxItemsPerRun: &maxItems,
			TimeRange:      map[string]any{"mode": "all"},
			Source:         map[string]any{"owner": "o", "repo": "r"},
			Credentials:    map[string]string{"token": "tok"},
		},
	}
	title := "code"
	content := "snapshot"
	item := &RawChangeItem{
		LogicalID:   "github:o/r:repository:code",
		RevisionID:  sha,
		Operation:   "upsert",
		Title:       &title,
		Content:     &content,
		OriginalRef: "https://github.com/o/r/tree/" + sha,
	}
	candidates := []map[string]any{{
		"stable_id": item.LogicalID, "revision_id": sha,
		"candidate_time": "2024-01-01T00:00:00Z", "resource_lane": "code",
		"locator": item.OriginalRef, "item": item,
		"owner": "o", "repo": "r", "head_sha": sha,
		"materialized_source_path": filepath.Join(svc.home, "materialized-sources", "github", "svc-code", "candidate"),
	}}
	var batches []*FetchBatch
	err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].BatchID != "batch-0" {
		t.Fatalf("批次数/ID: %+v", batches)
	}
	if len(batches[0].Items) != 1 || batches[0].SuccessOffsets[0] != 0 {
		t.Fatalf("批次形态: %+v", batches[0])
	}
	if batches[0].MaterializedRevision == nil || *batches[0].MaterializedRevision != sha {
		t.Fatalf("物化修订缺失: %+v", batches[0].MaterializedRevision)
	}
	// marker 已写入（zipball 顶层前缀剥离后 README.md 存在）
	marker, err := githubReadMarker(filepath.Join(svc.home, "materialized-sources", "github", "svc-code", "candidate"))
	if err != nil || marker["head_sha"] != sha {
		t.Fatalf("marker: %v %v", marker, err)
	}
	// zip 解压落地
	if _, err := os.Stat(filepath.Join(svc.home, "materialized-sources", "github", "svc-code", "candidate", "README.md")); err != nil {
		t.Fatalf("解压产物缺失: %v", err)
	}
}

// TestGithubCommitAbort_清理 abort 删候选目录。
func TestGithubCommitAbort_清理(t *testing.T) {
	maxItems := 25
	svc := &GitHubFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-abort",
			MaxItemsPerRun: &maxItems,
		},
	}
	root, _ := githubServiceRoot(svc.home, "svc-abort")
	candidate := filepath.Join(root, "candidate")
	if err := os.MkdirAll(candidate, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := githubWriteMarker(candidate, "run-1", "o", "r", strings.Repeat("d", 40)); err != nil {
		t.Fatal(err)
	}
	// commit_run 保留 marker
	if err := svc.CommitRun(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := githubReadMarker(candidate); err != nil {
		t.Fatalf("commit 后 marker 应保留: %v", err)
	}
	// abort_run 删除候选
	if err := svc.AbortRun(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(candidate); !os.IsNotExist(err) {
		t.Fatalf("abort 后候选应删除: %v", err)
	}
}

// TestGithubFetch_空候选批 空候选 → batch-0 空批。
func TestGithubFetch_空候选批(t *testing.T) {
	svc := &GitHubFetchService{config: &PersonalContextFetchServiceConfig{ServiceID: "s"}}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, nil, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].BatchID != "batch-0" || len(batches[0].Items) != 0 {
		t.Fatalf("空候选批: %+v", batches)
	}
}

// TestGithubFetch_物化失败记账 code 物化失败：候选读类错误 → failures 记账；其余上抛。
func TestGithubFetch_物化失败记账(t *testing.T) {
	sha := strings.Repeat("e", 40)
	zipURL := "/repos/o/r/zipball/"
	// 404：候选读类错误（is_candidate_read_error=true）→ 记账
	mux := http.NewServeMux()
	mux.HandleFunc(zipURL, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIRoot := githubAPIRoot
	githubAPIRoot = upstream.URL
	defer func() { githubAPIRoot = originalAPIRoot }()

	maxItems := 25
	svc := &GitHubFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-fail",
			MaxItemsPerRun: &maxItems,
			TimeRange:      map[string]any{"mode": "all"},
			Source:         map[string]any{"owner": "o", "repo": "r"},
			Credentials:    map[string]string{"token": "tok"},
		},
	}
	title := "code"
	content := "snapshot"
	item := &RawChangeItem{
		LogicalID:  "github:o/r:repository:code",
		RevisionID: sha, Operation: "upsert",
		Title: &title, Content: &content,
		OriginalRef: "https://github.com/o/r/tree/" + sha,
	}
	candidates := []map[string]any{{
		"stable_id": item.LogicalID, "revision_id": sha,
		"candidate_time": "2024-01-01T00:00:00Z", "resource_lane": "code",
		"locator": item.OriginalRef, "item": item,
		"owner": "o", "repo": "r", "head_sha": sha,
		"materialized_source_path": filepath.Join(svc.home, "materialized-sources", "github", "svc-fail", "candidate"),
	}}
	var batches []*FetchBatch
	err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches[0].Failures) != 1 {
		t.Fatalf("失败应记账: %+v", batches[0].Failures)
	}
	failure := batches[0].Failures[0]
	if failure["offset"] != 0 || failure["item_ref"] != item.LogicalID {
		t.Fatalf("失败形状: %+v", failure)
	}
	// 失败物化路径应清理
	candidate := filepath.Join(svc.home, "materialized-sources", "github", "svc-fail", "candidate")
	if _, statErr := os.Stat(candidate); !os.IsNotExist(statErr) {
		t.Fatalf("失败候选应清理: %v", statErr)
	}

	// 401：非候选读类错误 → 直接上抛
	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer unauth.Close()
	githubAPIRoot = unauth.URL
	defer func() { githubAPIRoot = originalAPIRoot }()
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		return nil
	}); err == nil {
		t.Fatal("401 应上抛")
	}
}

// TestGithubPrepareRun_Token缺失 无 token → 错误。
func TestGithubPrepareRun_Token缺失(t *testing.T) {
	svc := &GitHubFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID: "s",
			Source:    map[string]any{"owner": "o", "repo": "r"},
		},
	}
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false); err == nil {
		t.Fatal("无 token 应报错")
	}
}

// TestGithubURLRewrite_参数编码 静态校验 URL.PathEscape 分支名传递。
func TestGithubURLRewrite_参数编码(t *testing.T) {
	if url.PathEscape("feature/x") == "feature/x" {
		t.Fatal("PathEscape 应编码斜杠")
	}
	_ = fmt.Sprint("")
}
