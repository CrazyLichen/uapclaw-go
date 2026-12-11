package knowledgebase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// fakeRerankServer 构造 vLLM 风格 /rerank 假端点（复用 standard_test.go 同款响应契约：
// results[].index + relevance_score）。scores 按 index 给分。
func fakeRerankServer(t *testing.T, scores map[int]float64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("请求方法: 期望 POST, 实际 %s", r.Method)
		}
		if r.URL.Path != "/rerank" {
			t.Errorf("请求路径: 期望 /rerank, 实际 %s", r.URL.Path)
		}
		results := make([]any, 0, len(scores))
		for idx, score := range scores {
			results = append(results, map[string]any{
				"index":           float64(idx),
				"relevance_score": score,
			})
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
}

// epFor 构造指向假端点的 RerankEndpoint
func epFor(url string) *common.RerankEndpoint {
	return &common.RerankEndpoint{APIKey: "test-key", BaseURL: url, Model: "test-model"}
}

func TestApplyRerankStage_重排序(t *testing.T) {
	// 端点判定 doc2（index=1）分最高 → 融合序 [doc1, doc2] 重排为 [doc2, doc1]
	srv := fakeRerankServer(t, map[int]float64{0: 0.30, 1: 0.95})
	defer srv.Close()

	in := []common.RetrievalResult{
		{Text: "doc1", Score: 0.9, DocID: "d1"},
		{Text: "doc2", Score: 0.5, DocID: "d2"},
	}
	out := applyRerankStage(context.Background(), epFor(srv.URL), "查询", in)
	if len(out) != 2 {
		t.Fatalf("长度不变: 期望 2, 实际 %d", len(out))
	}
	if out[0].Text != "doc2" || out[1].Text != "doc1" {
		t.Fatalf("重排序失败: got [%s, %s]", out[0].Text, out[1].Text)
	}
	// 断言2：rerank 分回写 Score（WeKnora scored.Score = r.Score 对齐），
	// 原融合分落 Annot.BaseScore——否则 FilterTopKStage 按 Score 重排
	// 会把 rerank 序打回融合序
	if out[0].Score != 0.95 || out[1].Score != 0.30 {
		t.Fatalf("出口分数应为 rerank 分: got %v/%v", out[0].Score, out[1].Score)
	}
	if out[0].Annot == nil || out[0].Annot.BaseScore != 0.5 || out[1].Annot.BaseScore != 0.9 {
		t.Fatalf("base_score 应保留原融合分（Annot 载体）: %+v", out)
	}
	if _, ok := out[0].Metadata["base_score"]; ok {
		t.Fatalf("base_score 不得写入 metadata: %+v", out[0].Metadata)
	}
}

func TestApplyRerankStage_失败降级原序(t *testing.T) {
	// 不可达端点 → 降级融合序原样返回（不阻塞检索）
	ep := &common.RerankEndpoint{APIKey: "k", BaseURL: "http://127.0.0.1:1", Model: "m"}
	in := []common.RetrievalResult{{Text: "a", Score: 1.0}, {Text: "b", Score: 0.8}}
	out := applyRerankStage(context.Background(), ep, "q", in)
	if len(out) != 2 || out[0].Text != "a" || out[1].Text != "b" {
		t.Fatalf("失败应降级原序: got %+v", out)
	}
}

func TestApplyRerankStage_未配置跳过(t *testing.T) {
	// nil 端点 / 配不齐 → 原样返回（无开关概念，配置存在性即开关）
	in := []common.RetrievalResult{{Text: "a", Score: 1.0}}
	if out := applyRerankStage(context.Background(), nil, "q", in); len(out) != 1 {
		t.Fatal("nil 端点应原样返回")
	}
	if out := applyRerankStage(context.Background(),
		&common.RerankEndpoint{BaseURL: "u", Model: "m"}, "q", in); len(out) != 1 {
		t.Fatal("配不齐应原样返回")
	}
}

func TestApplyRerankStage_空结果(t *testing.T) {
	// 空候选集直接返回，不调端点
	srv := fakeRerankServer(t, map[int]float64{})
	defer srv.Close()
	out := applyRerankStage(context.Background(), epFor(srv.URL), "q", nil)
	if len(out) != 0 {
		t.Fatal("空输入应返回空")
	}
}
