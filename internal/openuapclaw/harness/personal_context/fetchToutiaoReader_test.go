// fetchToutiaoReader 单元测试。
// 对应 Python 锚：toutiao_reader.py profile_url/wid/相对时间/列表/载荷双格式/全链。
package personal_context

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestToutiaoProfileToken_校验 四段路径 + token 形态（含 = 填充）。
func TestToutiaoProfileToken_校验(t *testing.T) {
	if token, err := toutiaoProfileToken("https://www.toutiao.com/c/user/token/MS4wLjABAAAAxabC=/"); err != nil || token != "MS4wLjABAAAAxabC=" {
		t.Fatalf("合法: %v %v", token, err)
	}
	for _, bad := range []string{
		"https://evil.com/c/user/token/tok/",
		"https://www.toutiao.com/c/user/tok/",
		"https://www.toutiao.com/c/user/token/bad token/",
		"https://www.toutiao.com/c/user/token/" + strings.Repeat("a", 257) + "/",
	} {
		if _, err := toutiaoProfileToken(bad); err == nil {
			t.Fatalf("非法 %q 应拒绝", bad)
		}
	}
}

// TestToutiaoWithWid_wid参数 无 wid 时补时间戳。
func TestToutiaoWithWid_wid参数(t *testing.T) {
	result := toutiaoWithWid("https://www.toutiao.com/c/user/token/tok/")
	if !strings.Contains(result, "wid=") {
		t.Fatalf("wid 缺失: %s", result)
	}
	already := toutiaoWithWid("https://www.toutiao.com/c/user/token/tok/?wid=123")
	if !strings.Contains(already, "wid=123") {
		t.Fatalf("已有 wid 应保留: %s", already)
	}
}

// TestToutiaoRelativeTimestamp_标签 相对标签锚定 run 起点。
func TestToutiaoRelativeTimestamp_标签(t *testing.T) {
	now := time.Date(2024, 1, 2, 12, 0, 0, 0, time.UTC)
	// 3小时前 → now-10800
	got := toutiaoRelativeTimestamp("3小时前", now)
	if got != float64(now.Unix()-10800) {
		t.Fatalf("3小时前: %v want %v", got, float64(now.Unix()-10800))
	}
	// 1天内 → 上界锚定 newest edge（age=0）
	if got := toutiaoRelativeTimestamp("1天内", now); got != float64(now.Unix()) {
		t.Fatalf("1天内: %v", got)
	}
	// 昨天
	if got := toutiaoRelativeTimestamp("昨天", now); got != float64(now.Unix()-86400) {
		t.Fatalf("昨天: %v", got)
	}
	if toutiaoRelativeTimestamp("无关", now) != 0 {
		t.Fatal("无关标签应 0")
	}
}

// TestToutiaoEffectiveTimestamp_绝对优先 绝对字段存在时忽略相对标签。
func TestToutiaoEffectiveTimestamp_绝对优先(t *testing.T) {
	now := time.Date(2024, 1, 2, 12, 0, 0, 0, time.UTC)
	article := map[string]any{
		"behot_time":   "3小时前",
		"publish_time": float64(1700000000),
	}
	if got := toutiaoEffectiveTimestamp(article, now); got != 1700000000 { // 绝对秒值不参与相对换算
		t.Fatalf("绝对优先: %v", got)
	}
	relative := map[string]any{"behot_time": "3小时前"}
	if got := toutiaoEffectiveTimestamp(relative, now); got != float64(now.Unix()-10800) {
		t.Fatalf("相对回退: %v", got)
	}
}

// TestToutiaoListPage_三形态 裸数组/data/data.data|list|items + next_token。
func TestToutiaoListPage_三形态(t *testing.T) {
	page, token, err := toutiaoListPage([]any{map[string]any{"id": "1"}})
	if err != nil || len(page) != 1 || token != "" {
		t.Fatalf("裸数组: %v %q %v", page, token, err)
	}
	wrapped := map[string]any{
		"data": []any{map[string]any{"id": "2"}},
		"next": map[string]any{"max_behot_time": "1700000000"},
	}
	page2, token2, err := toutiaoListPage(wrapped)
	if err != nil || len(page2) != 1 || token2 != "1700000000" {
		t.Fatalf("data+next: %v %q %v", page2, token2, err)
	}
}

// TestToutiaoPayload_双格式 JSON 直解 + RENDER_DATA 内嵌 + 验证页。
func TestToutiaoPayload_双格式(t *testing.T) {
	value, err := toutiaoPayload([]byte(`{"ok":1}`), true)
	if err != nil || value == nil {
		t.Fatalf("JSON: %v %v", value, err)
	}
	// RENDER_DATA 内容为 URL 编码后的 JSON（Python unquote 等价）
	renderData := url.QueryEscape("[]")
	html := fmt.Sprintf(`<html><script id="RENDER_DATA">%s</script></html>`, renderData)
	value2, err := toutiaoPayload([]byte(html), true)
	if err != nil {
		t.Fatalf("RENDER_DATA: %v", err)
	}
	if items, ok := value2.([]any); !ok || len(items) != 0 {
		t.Fatalf("内嵌解析: %v", value2)
	}
	if _, err := toutiaoPayload([]byte("captcha verify page"), true); err == nil ||
		!strings.Contains(err.Error(), "rejected by the public endpoint") {
		t.Fatalf("验证页: %v", err)
	}
	if _, err := toutiaoPayload([]byte("plain"), false); err == nil {
		t.Fatal("allow_html=false 纯文本应报 session 错")
	}
}

// TestToutiaoUnwrapRecord_嵌套 article/articleInfo 回退。
func TestToutiaoUnwrapRecord_嵌套(t *testing.T) {
	if record, err := toutiaoUnwrapRecord(map[string]any{"data": map[string]any{"article": map[string]any{"id": "1"}}}); err != nil || record["id"] != "1" {
		t.Fatalf("article: %v %v", record, err)
	}
	if record, err := toutiaoUnwrapRecord(map[string]any{"data": map[string]any{"articleInfo": map[string]any{"id": "2"}}}); err != nil || record["id"] != "2" {
		t.Fatalf("articleInfo: %v %v", record, err)
	}
}

// TestToutiaoIsSessionWideError_判定 scope/401/连接类。
func TestToutiaoIsSessionWideError_判定(t *testing.T) {
	if !toutiaoIsSessionWideError(toutiaoSessionError("会话", nil)) {
		t.Fatal("session scope 应 true")
	}
	statusErr := &httpStatusError{status: 401, err: fmt.Errorf("401")}
	if !toutiaoIsSessionWideError(statusErr) {
		t.Fatal("401 应 true")
	}
	statusErr404 := &httpStatusError{status: 404, err: fmt.Errorf("404")}
	if toutiaoIsSessionWideError(statusErr404) {
		t.Fatal("404 应 false")
	}
}

// TestToutiaoServicePrepareFetch_全链 httptest 上游 bootstrap+列表+正文。
func TestToutiaoServicePrepareFetch_全链(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/c/user/token/tok/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>profile bootstrap</html>"))
	})
	mux.HandleFunc("/api/pc/feed/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{
				"item_id": "it-1", "title": "文章一", "content": "<p>正文</p>",
				"article_url": "https://www.toutiao.com/article/it-1/", "publish_time": float64(1700000000),
			}},
		})
	})
	// Python _fetch_article_body 恒先拉文章页（inline 仅作失败回退）
	mux.HandleFunc("/article/it-1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"article": map[string]any{
			"id": "it-1", "content": "<p>页面正文</p>", "updated": float64(1700000001),
		}}})
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIBase := toutiaoAPIBase
	originalWebBase := toutiaoWebBase
	toutiaoAPIBase = upstream.URL
	toutiaoWebBase = upstream.URL
	defer func() {
		toutiaoAPIBase = originalAPIBase
		toutiaoWebBase = originalWebBase
	}()

	svc, err := NewToutiaoReaderFetchService(&PersonalContextFetchServiceConfig{
		ServiceID: "svc-tt",
		TimeRange: map[string]any{"mode": "all"},
		Source:    map[string]any{"profile_url": upstream.URL + "/c/user/token/tok/"},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0]["stable_id"] != "it-1" {
		t.Fatalf("候选: %+v", candidates)
	}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0].Items) != 1 {
		t.Fatalf("fetch: %+v", batches)
	}
	item := batches[0].Items[0]
	if item.LogicalID != "toutiao_reader:article:it-1" || *item.Content != "页面正文" {
		t.Fatalf("变更项: %+v", item)
	}
	if item.Metadata["platform"] != "toutiao" || item.Metadata["profile_token"] != "tok" {
		t.Fatalf("metadata: %+v", item.Metadata)
	}
}

// TestToutiaoServiceFetch_坏候选隔离同批 坏候选记失败、好候选照常产出。
func TestToutiaoServiceFetch_坏候选隔离同批(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/c/user/token/tok/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("bootstrap"))
	})
	mux.HandleFunc("/article/it-3/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"article": map[string]any{
			"id": "it-3", "content": "<p>页面正文</p>", "updated": float64(1700000001),
		}}})
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIBase := toutiaoAPIBase
	originalWebBase := toutiaoWebBase
	toutiaoAPIBase = upstream.URL
	toutiaoWebBase = upstream.URL
	defer func() {
		toutiaoAPIBase = originalAPIBase
		toutiaoWebBase = originalWebBase
	}()

	svc, err := NewToutiaoReaderFetchService(&PersonalContextFetchServiceConfig{
		ServiceID: "svc-tt3",
		TimeRange: map[string]any{"mode": "all"},
		Source:    map[string]any{"profile_url": upstream.URL + "/c/user/token/tok/"},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	candidates := []map[string]any{
		{
			"stable_id": "bad-1", "candidate_time": feishuEpoch,
			"resource_lane": "article", "locator": upstream.URL + "/article/bad-1/",
			"article": map[string]any{"item_id": "bad-1"},
		},
		{
			"stable_id": "it-3", "revision_id": "rev-3", "candidate_time": feishuEpoch,
			"resource_lane": "article", "locator": upstream.URL + "/article/it-3/",
			"article": map[string]any{"item_id": "it-3", "title": "好文章"},
		},
	}
	var batches []*FetchBatch
	err = svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 {
		t.Fatalf("批次数: %d", len(batches))
	}
	batch := batches[0]
	if batch.AttemptedCount != 2 || len(batch.Items) != 1 || len(batch.Failures) != 1 {
		t.Fatalf("batch: attempted=%d items=%d failures=%d", batch.AttemptedCount, len(batch.Items), len(batch.Failures))
	}
	if batch.Items[0].LogicalID != "toutiao_reader:article:it-3" {
		t.Fatalf("好候选未产出: %+v", batch.Items[0])
	}
	if _, ok := batch.Items[0].RawSnapshot.([]byte); !ok {
		t.Fatalf("raw_snapshot 应保持 []byte，实际 %T", batch.Items[0].RawSnapshot)
	}
	if len(batch.SuccessOffsets) != 1 || batch.SuccessOffsets[0] != 1 {
		t.Fatalf("success_offsets: %v", batch.SuccessOffsets)
	}
	failure := batch.Failures[0]
	if failure["offset"] != 0 || failure["item_ref"] != "bad-1" {
		t.Fatalf("failure: %+v", failure)
	}
}

// TestToutiaoServiceFetch_摘要回退 正文页失败 → abstract 回退 + content_fallback。
func TestToutiaoServiceFetch_摘要回退(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/c/user/token/tok/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("bootstrap"))
	})
	mux.HandleFunc("/article/it-2/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	originalAPIBase := toutiaoAPIBase
	originalWebBase := toutiaoWebBase
	toutiaoAPIBase = upstream.URL
	toutiaoWebBase = upstream.URL
	defer func() {
		toutiaoAPIBase = originalAPIBase
		toutiaoWebBase = originalWebBase
	}()

	svc, _ := NewToutiaoReaderFetchService(&PersonalContextFetchServiceConfig{
		ServiceID: "svc-tt2",
		TimeRange: map[string]any{"mode": "all"},
		Source:    map[string]any{"profile_url": upstream.URL + "/c/user/token/tok/"},
	}, t.TempDir())
	candidates := []map[string]any{{
		"stable_id": "it-2", "revision_id": "rev", "candidate_time": feishuEpoch,
		"resource_lane": "article", "locator": upstream.URL + "/article/it-2/",
		"article":       map[string]any{"item_id": "it-2", "title": "文章二", "abstract": "<p>摘要内容</p>"},
		"profile_token": "tok", "source_url": upstream.URL + "/c/user/token/tok/",
	}}
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0].Items) != 1 {
		t.Fatalf("fetch: %+v", batches)
	}
	item := batches[0].Items[0]
	if *item.Content != "摘要内容" {
		t.Fatalf("摘要回退: %q", *item.Content)
	}
	if item.Metadata["content_fallback"] != true {
		t.Fatalf("content_fallback: %v", item.Metadata["content_fallback"])
	}
}
