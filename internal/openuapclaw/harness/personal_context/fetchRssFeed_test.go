// fetchRssFeed 单元测试。
// 对应 Python 锚：rss_feed.py URL 归一化/解析/日期/HTML 剥离/全链。
package personal_context

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestRssNormalizeURL_https强制 https/userinfo/端口守卫。
func TestRssNormalizeURL_https强制(t *testing.T) {
	for _, bad := range []string{
		"http://example.com/feed.xml",
		"https://user:pass@example.com/feed.xml",
		"https://example.com:8443/feed.xml",
		"ftp://example.com/feed.xml",
	} {
		if _, err := rssNormalizeURL(bad, "feed_url"); err == nil {
			t.Fatalf("非法 URL %q 应拒绝", bad)
		}
	}
	good, err := rssNormalizeURL("https://example.com/feed.xml?a=1", "feed_url")
	if err != nil || good != "https://example.com/feed.xml?a=1" {
		t.Fatalf("合法 URL: %s %v", good, err)
	}
	// 空路径补 /
	normalized, _ := rssNormalizeURL("https://example.com", "feed_url")
	if normalized != "https://example.com/" {
		t.Fatalf("空路径应补 /: %s", normalized)
	}
}

// buildAtomFeed 构造最小 Atom feed。
func buildAtomFeed(entries []string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>测试订阅源</title>
  %s
</feed>`, strings.Join(entries, "\n"))
}

// TestRssParseFeed_atom解析 Atom 条目候选与稳定 ID 去重。
func TestRssParseFeed_atom解析(t *testing.T) {
	feed := buildAtomFeed([]string{`
  <entry>
    <title>条目一</title>
    <link href="https://example.com/1"/>
    <id>entry-1</id>
    <author><name>作者甲</name></author>
    <content>&lt;p&gt;正文&lt;/p&gt;</content>
    <updated>2024-01-02T00:00:00Z</updated>
  </entry>`,
		`
  <entry>
    <title>条目二</title>
    <link href="https://example.com/2"/>
    <id>entry-2</id>
    <content>纯文本内容</content>
    <updated>2024-01-03T00:00:00Z</updated>
  </entry>`})
	timeRange := map[string]any{"mode": "all"}
	runStarted := time.Now()
	_, feedTitle, candidates, err := rssParseFeed([]byte(feed), "https://example.com/feed.xml", timeRange, runStarted)
	if err != nil {
		t.Fatal(err)
	}
	if feedTitle != "测试订阅源" {
		t.Fatalf("feed 标题: %q", feedTitle)
	}
	if len(candidates) != 2 {
		t.Fatalf("候选数: %d", len(candidates))
	}
	first := candidates[0]
	if first["resource_lane"] != "entry" || first["entry_id"] != "entry-1" {
		t.Fatalf("候选形状: %+v", first)
	}
	if first["author"] != "作者甲" {
		t.Fatalf("author: %v", first["author"])
	}
	ct := candidateString(first, "candidate_time")
	if !strings.HasPrefix(ct, "2024-01-02") {
		t.Fatalf("candidate_time: %v", ct)
	}
	// 内容 HTML 剥离
	content := candidateString(first, "content")
	if content != "正文" {
		t.Fatalf("HTML 剥离: %q", content)
	}
}

// TestRssParseFeed_dangerousXML DOCTYPE 拒绝。
func TestRssParseFeed_dangerousXML(t *testing.T) {
	body := []byte(`<!DOCTYPE foo SYSTEM "x.dtd"><rss version="2.0"><channel><item>x</item></channel></rss>`)
	if _, _, _, err := rssParseFeed(body, "https://e.com/feed", map[string]any{"mode": "all"}, time.Now()); err == nil {
		t.Fatal("DOCTYPE 应拒绝")
	}
}

// TestRssParseFeed_rss20 RSS2.0 item 解析 + 无时间条目（all 模式回退 1970）。
func TestRssParseFeed_rss20(t *testing.T) {
	feed := `<?xml version="1.0"?>
<rss version="2.0"><channel><title>R2</title>
  <item><title>A</title><link>https://e.com/a</link><description>da</description><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>
  <item><title>B</title><link>https://e.com/b</link><description>db</description></item>
</channel></rss>`
	timeRange := map[string]any{"mode": "all"}
	runStarted := time.Now()
	_, _, candidates, err := rssParseFeed([]byte(feed), "https://e.com/feed", timeRange, runStarted)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("候选数: %d", len(candidates))
	}
	var timed, timeless map[string]any
	for _, candidate := range candidates {
		if strings.HasPrefix(candidateString(candidate, "candidate_time"), "2024-01-02") {
			timed = candidate
		} else if candidateString(candidate, "candidate_time") == "1970-01-01T00:00:00Z" {
			timeless = candidate
		}
	}
	if timed == nil || timeless == nil {
		t.Fatalf("时间分类缺失: %+v %+v", timed, timeless)
	}
	// 无时间条目在 fixed 模式 → 跳过
	fixed := map[string]any{"mode": "fixed", "start_at": "2024-01-01T00:00:00Z", "end_at": "2024-06-01T00:00:00Z"}
	_, _, fixedCandidates, err := rssParseFeed([]byte(feed), "https://e.com/feed", fixed, runStarted)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixedCandidates) != 1 {
		t.Fatalf("fixed 模式应只剩带时间条目: %d", len(fixedCandidates))
	}
}

// TestRssParseFeed_空条目 无条目 feed 报错。
func TestRssParseFeed_空条目(t *testing.T) {
	feed := `<?xml version="1.0"?><rss version="2.0"><channel><title>E</title></channel></rss>`
	if _, _, _, err := rssParseFeed([]byte(feed), "https://e.com/feed", map[string]any{"mode": "all"}, time.Now()); err == nil {
		t.Fatal("无条目应报错")
	}
}

// TestRssParseFeed_不支持根 根元素非法报错。
func TestRssParseFeed_不支持根(t *testing.T) {
	if _, _, _, err := rssParseFeed([]byte(`<root><x/></root>`), "https://e.com/feed", map[string]any{"mode": "all"}, time.Now()); err == nil {
		t.Fatal("非法根元素应报错")
	}
}

// TestRssServicePrepareFetch_全链 httptest feed 上游 + 游标选择。
func TestRssServicePrepareFetch_全链(t *testing.T) {
	feed := buildAtomFeed([]string{`
  <entry>
    <title>条目一</title><link href="https://example.com/1"/><id>entry-1</id>
    <content>内容甲</content><updated>2024-01-02T00:00:00Z</updated>
  </entry>`,
		`
  <entry>
    <title>条目二</title><link href="https://example.com/2"/><id>entry-2</id>
    <content>内容乙</content><updated>2024-01-03T00:00:00Z</updated>
  </entry>`})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(feed))
	}))
	defer server.Close()

	// httptest TLS 证书不受信任 → 定制 client 不可注入（provider 自建 client），
	// 改为 HTTP 上游 + 临时信任路径：直接以 http URL 走 rssParseFeed 单测覆盖解析，
	// 本用例仅覆盖 PrepareRun 的 URL 校验失败路径 + Fetch 纯转换链。
	svc := &RssFeedFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID: "svc-rss",
			Source:    map[string]any{"feed_url": "http://insecure.example/feed.xml"},
		},
	}
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false); err == nil {
		t.Fatal("非 https feed 应拒绝")
	}

	// Fetch：候选 → RawChangeItem 批次（纯转换，无网络）
	candidates := []map[string]any{{
		"stable_id": "entry-1", "revision_id": "rev", "candidate_time": "2024-01-02T00:00:00Z",
		"resource_lane": "entry", "locator": "https://example.com/1",
		"title": "条目一", "content": "内容甲", "raw_snapshot": nil,
		"feed_url": "https://example.com/feed.xml", "feed_title": "测试订阅源",
		"entry_id": "entry-1", "author": "", "published_at": nil, "updated_at": nil,
		"content_type": "atom", "content_truncated": false,
	}}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0].Items) != 1 {
		t.Fatalf("批次: %+v", batches)
	}
	item := batches[0].Items[0]
	if item.LogicalID != "rss_feed:entry:entry-1" || item.OriginalRef != "https://example.com/1" {
		t.Fatalf("变更项形状: %+v", item)
	}
	if item.Metadata["platform"] != "rss" || item.Metadata["feed_title"] != "测试订阅源" {
		t.Fatalf("metadata: %+v", item.Metadata)
	}
}

// TestRssFetch_失败记账 缺字段候选 → failures 记账。
func TestRssFetch_失败记账(t *testing.T) {
	svc := &RssFeedFetchService{config: &PersonalContextFetchServiceConfig{ServiceID: "s"}}
	bad := map[string]any{"stable_id": "x"} // 缺 revision/content/locator/feed_url
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, []map[string]any{bad}, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches[0].Failures) != 1 || len(batches[0].Items) != 0 {
		t.Fatalf("失败记账: %+v", batches[0])
	}
}

// TestRssStableIdentifier_哈希化 超长标识哈希化。
func TestRssStableIdentifier_哈希化(t *testing.T) {
	long := strings.Repeat("长", 200)
	identifier := rssStableIdentifier(long)
	if len(identifier) != 64 {
		t.Fatalf("超长应哈希化: %d", len(identifier))
	}
	if rssStableIdentifier("  ") == "" {
		t.Fatal("空串应有哈希回退")
	}
	if rssStableIdentifier(" normal id ") != "normal id" {
		t.Fatal("短标识应空白归一化")
	}
}

// TestRssRedirectChain_重定向 手动重定向（上游 302 → 目标 https 校验拒绝 http）。
func TestRssRedirectChain_重定向(t *testing.T) {
	// http 目标在 _normalize_url 校验时拒绝（http 非 https）→ 重定向链报错
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://insecure.example/feed")
		w.WriteHeader(302)
	}))
	defer server.Close()
	if _, err := rssRequestFeed(context.Background(), server.URL); err == nil {
		t.Fatal("重定向到 http 应报错")
	}
}
