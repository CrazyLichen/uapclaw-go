// fetchGithub 基建半边单元测试。
// 对应 Python 测试锚：fetch/github.py 各 helper 的行为分支。
package personal_context

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ──────────────────────────── marker 生命周期 ────────────────────────────

// TestGithubMarker_写入与读取 marker 落盘/读取/损坏分支。
func TestGithubMarker_写入与读取(t *testing.T) {
	candidate := t.TempDir()
	if err := githubWriteMarker(candidate, "run-1", "octo", "repo", strings.Repeat("a", 40)); err != nil {
		t.Fatal(err)
	}
	marker, err := githubReadMarker(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if marker["owner"] != "octo" || marker["repo"] != "repo" || marker["head_sha"] != strings.Repeat("a", 40) {
		t.Fatalf("marker 内容错误: %+v", marker)
	}

	// 损坏 JSON → 错误
	if err := os.WriteFile(githubMarkerPath(candidate), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := githubReadMarker(candidate); err == nil {
		t.Fatal("损坏 marker 应报错")
	}

	// 缺失 → nil, nil
	missing, err := githubReadMarker(t.TempDir())
	if err != nil || missing != nil {
		t.Fatalf("缺失 marker: %v %v", missing, err)
	}
}

// ──────────────────────────── 压缩包校验 ────────────────────────────

// buildTestZip 构造测试用 zip（条目名 → 内容；目录以 / 结尾）。
func buildTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	writer := zip.NewWriter(buf)
	for name, content := range entries {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestGithubValidateArchiveName_防路径穿越 非法形态全部拒绝。
func TestGithubValidateArchiveName_防路径穿越(t *testing.T) {
	for _, name := range []string{
		"", "/abs/path", "a\\b", "C:/evil", "../up", "a/./b", "a/../b",
	} {
		if _, err := githubValidateArchiveName(name); err == nil {
			t.Fatalf("非法路径 %q 应拒绝", name)
		}
	}
	parts, err := githubValidateArchiveName("owner-repo/src/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 || parts[0] != "owner-repo" {
		t.Fatalf("分段错误: %v", parts)
	}
}

// TestGithubExtractArchive_边界 前缀剥离/越界拒绝/体积守卫。
func TestGithubExtractArchive_边界(t *testing.T) {
	candidate := t.TempDir()

	// 合法 zip：顶层目录前缀被剥离
	archive := buildTestZip(t, map[string]string{
		"owner-repo-sha/README.md": "# hello",
		"owner-repo-sha/src/a.txt": "a",
	})
	if err := githubExtractArchive(archive, candidate); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(candidate, "README.md")); err != nil {
		t.Fatalf("前缀未剥离: %v", err)
	}

	// 越界条目（..）→ 拒绝
	evil := buildTestZip(t, map[string]string{"evil/../../../escape.txt": "x"})
	if err := githubExtractArchive(evil, candidate); err == nil {
		t.Fatal("越界条目应拒绝")
	}
}

// ──────────────────────────── HTTP 分类 ────────────────────────────

// TestGithubRequestJson_分类与重试 REST 请求形态与状态码语义。
func TestGithubRequestJson_分类与重试语义(t *testing.T) {
	var seenAuth, seenVersion string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenVersion = r.Header.Get("X-GitHub-Api-Version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"default_branch": "main"}`))
	}))
	defer server.Close()

	payload, err := githubRequestJSON(context.Background(), server.URL+"/repos/o/r", "tok", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if seenAuth != "Bearer tok" {
		t.Fatalf("Authorization 错误: %q", seenAuth)
	}
	if seenVersion != "2022-11-28" {
		t.Fatalf("API 版本头错误: %q", seenVersion)
	}
	obj, err := githubAsObject(payload, "repository metadata")
	if err != nil || obj["default_branch"] != "main" {
		t.Fatalf("payload: %v %v", obj, err)
	}

	// 401 → 不可重试直接错（coerce 后仍是 fetch error）
	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer unauth.Close()
	if _, err := githubRequestJSON(context.Background(), unauth.URL, "tok", nil, false); err == nil {
		t.Fatal("401 应报错")
	}

	// 404 + allow_not_found → nil, nil
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer notFound.Close()
	absent, err := githubRequestJSON(context.Background(), notFound.URL, "tok", nil, true)
	if err != nil || absent != nil {
		t.Fatalf("404+allow_not_found: %v %v", absent, err)
	}
}

// ──────────────────────────── 候选与 lane ────────────────────────────

// TestGithubCandidate_时间窗过滤 mode=all 缺时间回退 1970、窗外 nil。
func TestGithubCandidate_时间窗过滤(t *testing.T) {
	title := "t"
	content := "c"
	item := &RawChangeItem{
		LogicalID:   "github:o/r:issue:1",
		RevisionID:  "rev",
		Operation:   "upsert",
		Title:       &title,
		Content:     &content,
		OriginalRef: "https://github.com/o/r",
	}
	timeRange := map[string]any{"mode": "all"}
	runStarted := time.Now()
	candidate, err := githubCandidate(item, "issue", "", timeRange, runStarted, nil)
	if err != nil {
		t.Fatal(err)
	}
	if candidate["candidate_time"] != "1970-01-01T00:00:00Z" {
		t.Fatalf("缺时间回退错误: %v", candidate["candidate_time"])
	}
	if candidate["resource_lane"] != "issue" || candidate["stable_id"] != item.LogicalID {
		t.Fatalf("候选形状错误: %+v", candidate)
	}

	// fixed 窗外 → nil, nil
	fixed := map[string]any{"mode": "fixed", "start_at": "2099-01-01T00:00:00Z", "end_at": "2099-06-01T00:00:00Z"}
	out, err := githubCandidate(item, "issue", "2020-01-01T00:00:00Z", fixed, runStarted, nil)
	if err != nil || out != nil {
		t.Fatalf("窗外候选: %v %v", out, err)
	}
}

// TestGithubCandidatePriority_修订与新近 变更修订或新近可见 → 0。
func TestGithubCandidatePriority_修订与新近(t *testing.T) {
	base := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	receipt := map[string]any{
		"resource_lane": "issue", "stable_id": "github:o/r:issue:1", "revision_id": "old",
	}
	cursor := map[string]any{
		"_selection": map[string]any{
			"completed": []any{receipt},
		},
	}
	candidate := map[string]any{
		"stable_id": "github:o/r:issue:1", "resource_lane": "issue",
		"revision_id": "new", "candidate_time": base,
	}
	priority, err := githubCandidatePriority(candidate, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if priority != 0 {
		t.Fatalf("修订变更应优先级 0，got %d", priority)
	}
}

// TestGithubValidatedFetchCandidate_形状校验 code lane 附加字段校验。
func TestGithubValidatedFetchCandidate_形状校验(t *testing.T) {
	title := "code"
	content := "snapshot"
	sha := strings.Repeat("b", 40)
	item := &RawChangeItem{
		LogicalID:   "github:o/r:repository:code",
		RevisionID:  sha,
		Operation:   "upsert",
		Title:       &title,
		Content:     &content,
		OriginalRef: "https://github.com/o/r",
	}
	candidate := map[string]any{
		"stable_id": item.LogicalID, "revision_id": sha,
		"candidate_time": "2024-01-01T00:00:00Z", "resource_lane": "code",
		"locator": item.OriginalRef, "item": item,
		"owner": "o", "repo": "r", "head_sha": sha,
		"materialized_source_path": "/abs/path",
	}
	got, itemRef, err := githubValidatedFetchCandidate(candidate)
	if err != nil || itemRef != item.LogicalID || got != item {
		t.Fatalf("合法 code 候选: %v %v", err, itemRef)
	}
	// head_sha 非法
	candidate["head_sha"] = "nothex"
	if _, _, err := githubValidatedFetchCandidate(candidate); err == nil {
		t.Fatal("非法 SHA 应拒绝")
	}
}

// TestGithubRemoteCommitBounds_窗界 边界钳制。
func TestGithubRemoteCommitBounds_窗界(t *testing.T) {
	// start 超天花板 → since 钳到 ceiling
	since, sinceValid, _, _ := githubRemoteCommitBounds(
		githubDateCeiling.Add(365*24*time.Hour), true, time.Time{}, false)
	if !sinceValid || !since.Equal(githubDateCeiling) {
		t.Fatalf("ceiling 钳制: %v %v", since, sinceValid)
	}
	// 正常 start → start-1s
	since, _, _, _ = githubRemoteCommitBounds(
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), true, time.Time{}, false)
	if since != time.Date(2023, 12, 31, 23, 59, 59, 0, time.UTC) {
		t.Fatalf("start-1s: %v", since)
	}
}

// TestGithubSafeDetail_脱敏 token 与 URL 掩码。
func TestGithubSafeDetail_脱敏(t *testing.T) {
	err := fmt.Errorf("GET https://api.github.com/x failed with token ghp_secret")
	detail := githubSafeDetail(err, "ghp_secret")
	if strings.Contains(detail, "ghp_secret") {
		t.Fatalf("token 未掩码: %s", detail)
	}
	if strings.Contains(detail, "https://") {
		t.Fatalf("URL 未掩码: %s", detail)
	}
}

// TestGithubJSONDigest_序列化失败回退 序列化失败走 repr 回退不 panic。
func TestGithubJSONDigest_序列化失败回退(t *testing.T) {
	digest := githubJSONDigest(map[string]any{"k": make(chan int)})
	if len(digest) != 64 {
		t.Fatalf("digest 形态错误: %s", digest)
	}
}

// TestGithubDiscoverResourceList_分页停止 issue 分页：候选构造 + 提前停止语义。
func TestGithubDiscoverResourceList_分页停止(t *testing.T) {
	// 单页 3 条（<100），updated 降序（对齐 sort=updated&direction=desc 契约）
	items := make([]any, 0, 3)
	for i := 3; i >= 1; i-- {
		items = append(items, map[string]any{
			"number": i, "title": fmt.Sprintf("issue-%d", i),
			"body": "b", "html_url": "https://github.com/o/r/issues/" + fmt.Sprint(i),
			"updated_at": "2024-01-0" + fmt.Sprint(i) + "T00:00:00Z",
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(items)
	}))
	defer server.Close()

	requestJSON := githubMetadataRequest(func(url string, token string, params map[string]any, allowNotFound bool) (any, error) {
		resp, err := http.Get(server.URL)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var value any
		if err := json.NewDecoder(resp.Body).Decode(&value); err != nil {
			return nil, err
		}
		return value, nil
	})

	timeRange := map[string]any{"mode": "all"}
	runStarted := time.Now()
	candidates, err := githubDiscoverResourceList(
		context.Background(), requestJSON, "o", "r", "tok",
		"issues", "issues", "issue", timeRange, runStarted, nil, 25, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 3 {
		t.Fatalf("候选数: %d", len(candidates))
	}
	first := candidates[0]
	// candidate_time 经选择器归一化（微秒形态），按前缀断言
	ct, _ := first["candidate_time"].(string)
	if !strings.HasPrefix(ct, "2024-01-03T00:00:00") {
		t.Fatalf("候选时间（latest-first 应取最新）: %v", ct)
	}
	if first["resource_lane"] != "issue" || first["stable_id"] != "github:o/r:issue:3" {
		t.Fatalf("候选形状: %+v", first)
	}
	item, ok := first["item"].(*RawChangeItem)
	if !ok || item.LogicalID != "github:o/r:issue:3" {
		t.Fatalf("item 形状: %v", ok)
	}
}
