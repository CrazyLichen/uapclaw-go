// fetchBrowserBookmarks 单元测试。
// 对应 Python 锚：browser_bookmarks.py URL 归一化/时间换算/树遍历/页面提取/fetch 全链。
package personal_context

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBookmarksNormalizeURL_安全归一 userinfo 哈希化 + 默认端口剥除。
func TestBookmarksNormalizeURL_安全归一(t *testing.T) {
	if got := bookmarksNormalizeURL("https://Example.com:443/a?b=1"); got != "https://example.com/a?b=1" {
		t.Fatalf("默认端口未剥除: %q", got)
	}
	if got := bookmarksNormalizeURL("https://example.com:8443/a"); got != "https://example.com:8443/a" {
		t.Fatalf("非默认端口保留: %q", got)
	}
	if bookmarksNormalizeURL("https://user:pass@example.com/a") != "" {
		t.Fatal("带凭据 URL 应拒绝")
	}
	if bookmarksNormalizeURL("ftp://example.com/x") == "" {
		t.Fatal("非 http scheme 应原样保留")
	}
	if redacted := bookmarksRedactUserinfoURL("https://user:pass@example.com/a"); !strings.HasPrefix(redacted, "redacted-url:") {
		t.Fatalf("凭据 URL 应哈希化: %q", redacted)
	}
}

// TestBookmarksCandidateTime_1601纪元 微秒换算。
func TestBookmarksCandidateTime_1601纪元(t *testing.T) {
	// 2024-01-01T00:00:00Z 距 1601-01-01 的微秒数
	expected := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	epoch := time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)
	// Duration 直减会溢出（1601 距今 > 292 年），用 UnixMicro 差值
	micros := expected.UnixMicro() - epoch.UnixMicro()
	got := bookmarksCandidateTime(fmt.Sprintf("%d", micros))
	if !strings.HasPrefix(got, "2024-01-01T00:00:00") {
		t.Fatalf("纪元换算: %q (micros=%d)", got, micros)
	}
	if bookmarksCandidateTime("not-a-number") != "" {
		t.Fatal("非法值应回空")
	}
}

// TestBookmarksReadTree_树遍历 folder/url 收集 + roots 名称回填。
func TestBookmarksReadTree_树遍历(t *testing.T) {
	payload := map[string]any{
		"roots": map[string]any{
			"bookmark_bar": map[string]any{
				"type": "folder", // 无 name 键 → _ROOT_NAMES 回填（Python root.get(name, default) 语义）
				"children": []any{
					map[string]any{"type": "url", "id": "1", "name": "站点甲", "url": "https://a.example.com/x", "date_added": "13350000000000000"},
					map[string]any{"type": "folder", "name": "子目录",
						"children": []any{
							map[string]any{"type": "url", "id": "2", "name": "站点乙", "url": "https://b.example.com/y", "date_added": "13350000000000001"},
						}},
				},
			},
			"other": map[string]any{"type": "folder", "name": "其他", "children": []any{}},
		},
	}
	bookmarks, err := bookmarksReadTree(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(bookmarks) != 2 {
		t.Fatalf("书签数: %d", len(bookmarks))
	}
	if bookmarks[0]["folder_path"] != "收藏夹栏" {
		t.Fatalf("根名回填: %q", bookmarks[0]["folder_path"])
	}
	if bookmarks[1]["folder_path"] != "收藏夹栏/子目录" {
		t.Fatalf("子目录路径: %q", bookmarks[1]["folder_path"])
	}
}

// TestBookmarksFolderMatches_过滤 过滤器 + 子目录 + 收藏栏别名。
func TestBookmarksFolderMatches_过滤(t *testing.T) {
	if !bookmarksFolderMatches("收藏栏/开发", []string{"收藏夹栏"}, true) {
		t.Fatal("收藏栏别名应匹配")
	}
	if bookmarksFolderMatches("其他", []string{"收藏夹栏"}, true) {
		t.Fatal("非匹配目录应排除")
	}
	if bookmarksFolderMatches("收藏夹栏/开发", []string{"收藏夹栏"}, false) {
		t.Fatal("含子目录关闭时深层应排除")
	}
	if !bookmarksFolderMatches("任意", nil, false) {
		t.Fatal("无过滤器应全放行")
	}
}

// TestBookmarksExtractPage_提取 标题/description/正文。
func TestBookmarksExtractPage_提取(t *testing.T) {
	html := `<html><head><title>页面标题</title><meta name="description" content="页面描述"></head>
	<body><script>ignore()</script><article><p>正文一行</p><p>正文两行</p></article></body></html>`
	page := bookmarksExtractPage(html, "https://e.com/final")
	if page["status"] != "ok" {
		t.Fatalf("status: %v", page["status"])
	}
	if page["title"] != "页面标题" {
		t.Fatalf("title: %v", page["title"])
	}
	if page["description"] != "页面描述" {
		t.Fatalf("description: %v", page["description"])
	}
	text := page["text"].(string)
	if !strings.Contains(text, "正文一行") || !strings.Contains(text, "正文两行") {
		t.Fatalf("正文: %q", text)
	}
	if strings.Contains(text, "ignore()") {
		t.Fatal("script 应剔除")
	}
}

// TestBookmarksFetchPageContent_非http跳过 非 http scheme → skipped 态。
func TestBookmarksFetchPageContent_非http跳过(t *testing.T) {
	page, err := bookmarksFetchPageContent(context.Background(), "javascript:void(0)")
	if err != nil {
		t.Fatal(err)
	}
	if page["status"] != "skipped" {
		t.Fatalf("skipped: %v", page["status"])
	}
	if page["error"] != "unsupported URL scheme" {
		t.Fatalf("error: %v", page["error"])
	}
}

// TestBookmarksFetchPageContent_重定向环 重定向环检测。
func TestBookmarksFetchPageContent_重定向环(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/loop")
		w.WriteHeader(302)
	}))
	defer server.Close()
	_, err := bookmarksFetchPageContent(context.Background(), server.URL+"/loop")
	if err == nil || !strings.Contains(err.Error(), "redirect loop") {
		t.Fatalf("重定向环: %v", err)
	}
}

// TestBookmarksFetchPageContent_成功抓取 200 + 提取。
func TestBookmarksFetchPageContent_成功抓取(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><title>T</title><body><p>文本</p></body></html>"))
	}))
	defer server.Close()
	page, err := bookmarksFetchPageContent(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if page["status"] != "ok" || page["title"] != "T" {
		t.Fatalf("page: %v", page)
	}
}

// TestBookmarksServicePrepareFetch_全链 TempDir 伪造 Edge 文件全链。
func TestBookmarksServicePrepareFetch_全链(t *testing.T) {
	home := t.TempDir()
	profileDir := filepath.Join(home, "edge")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bookmarksJSON := `{"roots": {"bookmark_bar": {"type": "folder", "name": "收藏夹栏",
		"children": [{"type": "url", "id": "1", "name": "站点甲", "url": "https://a.example.com/x",
		"date_added": "13350000000000000"}]}}}`
	bookmarksPath := filepath.Join(profileDir, "Bookmarks")
	if err := os.WriteFile(bookmarksPath, []byte(bookmarksJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	maxItems := 20
	svc := &BrowserBookmarksFetchService{
		home: home,
		config: &PersonalContextFetchServiceConfig{
			ServiceID:      "svc-bm",
			MaxItemsPerRun: &maxItems,
			TimeRange:      map[string]any{"mode": "all"},
			Source: map[string]any{
				"profile": "Default", "bookmarks_path": bookmarksPath,
				"include_subfolders": true, "fetch_page_content": false,
			},
		},
	}
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 {
		t.Fatalf("候选数: %d", len(candidates))
	}
	if candidates[0]["resource_lane"] != "bookmark" || candidates[0]["profile"] != "Default" {
		t.Fatalf("候选形状: %+v", candidates[0])
	}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0].Items) != 1 {
		t.Fatalf("fetch 批次: %+v", batches)
	}
	item := batches[0].Items[0]
	if !strings.HasPrefix(item.LogicalID, "browser_bookmarks:edge:") {
		t.Fatalf("logical_id: %s", item.LogicalID)
	}
	if item.Metadata["page_fetch_status"] != "disabled" {
		t.Fatalf("page 态: %v", item.Metadata["page_fetch_status"])
	}
	if !strings.Contains(*item.Content, "- Browser: Microsoft Edge") {
		t.Fatalf("markdown: %s", *item.Content)
	}
}

// TestBookmarksService_路径缺失 缺 bookmarks_path → 错。
func TestBookmarksService_路径缺失(t *testing.T) {
	svc := &BrowserBookmarksFetchService{
		home:   t.TempDir(),
		config: &PersonalContextFetchServiceConfig{ServiceID: "s", Source: map[string]any{"profile": "Default"}},
	}
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false); err == nil {
		t.Fatal("缺 path 应报错")
	}
}
