// fetchZhihuReader 单元测试。
// 对应 Python 锚：zhihu_reader.py column_url/分页/时间戳/正文/错误隔离/fetch 全链。
package personal_context

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestZhihuColumnID_校验 https+host+两段路径+ID 形态。
func TestZhihuColumnID_校验(t *testing.T) {
	if id, err := zhihuColumnID("https://www.zhihu.com/column/c_123456"); err != nil || id != "c_123456" {
		t.Fatalf("合法: %v %v", id, err)
	}
	for _, bad := range []string{
		"http://zhuanlan.zhihu.com/column/c_1",
		"https://evil.com/column/c_1",
		"https://www.zhihu.com/column/",
		"https://www.zhihu.com/column/a/b",
		"https://www.zhihu.com/column/bad id!",
	} {
		if _, err := zhihuColumnID(bad); err == nil {
			t.Fatalf("非法 URL %q 应拒绝", bad)
		}
	}
}

// TestZhihuListPage_双形态 裸数组/data/data.items+paging。
func TestZhihuListPage_双形态(t *testing.T) {
	bare := []any{map[string]any{"id": "1"}}
	page, isEnd, err := zhihuListPage(bare)
	if err != nil || len(page) != 1 || !isEnd {
		t.Fatalf("裸数组: %v %v %v", page, isEnd, err)
	}
	wrapped := map[string]any{
		"data":   map[string]any{"items": []any{map[string]any{"id": "2"}}},
		"paging": map[string]any{"is_end": false},
	}
	page2, isEnd2, err := zhihuListPage(wrapped)
	if err != nil || len(page2) != 1 || isEnd2 {
		t.Fatalf("data.items: %v %v %v", page2, isEnd2, err)
	}
}

// TestZhihuTimestampNumber_归一 多单位链式 /1000 + ISO 解析。
func TestZhihuTimestampNumber_归一(t *testing.T) {
	// 秒级
	if got := zhihuTimestampNumber(float64(1700000000)); got != 1700000000 {
		t.Fatalf("秒级: %v", got)
	}
	// 毫秒 → 秒
	if got := zhihuTimestampNumber(float64(1700000000000)); got != 1700000000 {
		t.Fatalf("毫秒: %v", got)
	}
	// ISO 字符串
	if got := zhihuTimestampNumber("2024-01-01T00:00:00Z"); got <= 0 {
		t.Fatalf("ISO: %v", got)
	}
	if zhihuTimestampNumber(nil) != 0 || zhihuTimestampNumber(true) != 0 {
		t.Fatal("nil/bool 应 0")
	}
}

// TestZhihuHTMLToText_剥离 换行标签与标签剥离。
func TestZhihuHTMLToText_剥离(t *testing.T) {
	html := "<p>第一段</p><br/>第二<b>行</b>&amp;符号"
	text := zhihuHTMLToText(html)
	if !strings.Contains(text, "第一段") || !strings.Contains(text, "第二 行 &符号") {
		t.Fatalf("text: %q", text)
	}
	if strings.Contains(text, "<") {
		t.Fatal("标签未剥离")
	}
}

// TestZhihuArticleID_形态 多键回退与非法形态。
func TestZhihuArticleID_形态(t *testing.T) {
	if got := zhihuArticleID(map[string]any{"id": float64(12345)}); got != "12345" {
		t.Fatalf("数字 ID: %q", got)
	}
	if got := zhihuArticleID(map[string]any{"articleId": "abc-1_2"}); got != "abc-1_2" {
		t.Fatalf("驼峰键: %q", got)
	}
	if zhihuArticleID(map[string]any{"id": "bad id!"}) != "" {
		t.Fatal("非法形态应回空")
	}
}

// TestZhihuIsIsolatableArticleError_scope article 隔离/session 致命。
func TestZhihuIsIsolatableArticleError_scope(t *testing.T) {
	articleErr := zhihuArticleError("文章错误", nil)
	if !zhihuIsIsolatableArticleError(articleErr) {
		t.Fatal("article scope 应可隔离")
	}
	sessionErr := zhihuSessionError("会话错误", nil)
	if zhihuIsIsolatableArticleError(sessionErr) {
		t.Fatal("session scope 应致命")
	}
}

// TestZhihuArticleURL_回退 https 白名单清洗 + zhuanlan 回退。
func TestZhihuArticleURL_回退(t *testing.T) {
	cleaned := zhihuArticleURL(map[string]any{"url": "https://zhuanlan.zhihu.com/p/1?utm=x"}, "2")
	if cleaned != "https://zhuanlan.zhihu.com/p/1" {
		t.Fatalf("query 清洗: %q", cleaned)
	}
	fallback := zhihuArticleURL(map[string]any{}, "42")
	if fallback != "https://zhuanlan.zhihu.com/p/42" {
		t.Fatalf("回退: %q", fallback)
	}
}

// TestZhihuServicePrepareFetch_全链 httptest 上游列表+正文全链。
func TestZhihuServicePrepareFetch_全链(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/columns/c_1/articles", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"id": "art-1", "title": "文章一", "content": "<p>正文内容</p>",
			"url": "https://zhuanlan.zhihu.com/p/art-1", "updated": float64(1700000000),
		}})
	})
	mux.HandleFunc("/api/v4/articles/art-1", func(w http.ResponseWriter, r *http.Request) {
		t.Error("inline content 不应二次拉取")
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	// zhihu 端点常量不可重写（字面量 URL）→ transport 注入重写 host
	originalAPIBase := zhihuAPIBase
	zhihuAPIBase = upstream.URL
	defer func() { zhihuAPIBase = originalAPIBase }()

	svc := &ZhihuReaderFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID: "svc-zh",
			TimeRange: map[string]any{"mode": "all"},
			Source:    map[string]any{"column_url": "https://www.zhihu.com/column/c_1"},
		},
	}
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0]["stable_id"] != "art-1" {
		t.Fatalf("候选: %+v", candidates)
	}
	ct := candidateString(candidates[0], "candidate_time")
	if !strings.HasPrefix(ct, "2023-11-14") {
		t.Fatalf("candidate_time: %v", ct)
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
	if item.LogicalID != "zhihu_reader:article:art-1" || *item.Content != "正文内容" {
		t.Fatalf("变更项: %+v", item)
	}
}

// TestZhihuServiceFetch_坏候选隔离同批 坏候选记失败、好候选照常产出。
func TestZhihuServiceFetch_坏候选隔离同批(t *testing.T) {
	svc := &ZhihuReaderFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID: "svc-zh",
			TimeRange: map[string]any{"mode": "all"},
			Source:    map[string]any{"column_url": "https://www.zhihu.com/column/c_1"},
		},
	}
	candidates := []map[string]any{
		{
			"stable_id": "bad-1", "candidate_time": feishuEpoch,
			"resource_lane": "article", "locator": "https://zhuanlan.zhihu.com/p/bad-1",
			"article": map[string]any{"id": "bad-1"},
		},
		{
			"stable_id": "art-1", "revision_id": "rev-1", "candidate_time": feishuEpoch,
			"resource_lane": "article", "locator": "https://zhuanlan.zhihu.com/p/art-1",
			"article": map[string]any{
				"id": "art-1", "title": "文章一", "content": "<p>正文内容</p>",
				"url": "https://zhuanlan.zhihu.com/p/art-1", "updated": float64(1700000000),
			},
		},
	}
	var batches []*FetchBatch
	err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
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
	if batch.Items[0].LogicalID != "zhihu_reader:article:art-1" {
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

// TestZhihuServicePrepare_游标校验 非法游标字段拒绝。
func TestZhihuServicePrepare_游标校验(t *testing.T) {
	svc := &ZhihuReaderFetchService{
		config: &PersonalContextFetchServiceConfig{
			Source: map[string]any{"column_url": "https://www.zhihu.com/column/c_1"},
		},
	}
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), map[string]any{"bogus": 1}, false); err == nil {
		t.Fatal("非法游标应拒绝")
	}
}
