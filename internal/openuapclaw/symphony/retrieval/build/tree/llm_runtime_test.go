package tree

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newTestBuilder 构造挂 fake 客户端的最小 builder（测试共用）。
func newTestBuilder(handler http.HandlerFunc) (*TreeBuilder, func()) {
	server := httptest.NewServer(handler)
	closeSrv := server.Close
	cfg := NewTreeManagerConfig()
	b := &TreeBuilder{
		model:      "test-model",
		apiKey:     "sk-test",
		baseURL:    server.URL,
		maxWorkers: 1,
		settings:   NewTreeBuildSettings(cfg, nil),
		state:      NewTreeBuildState(NewOpenAIClient("sk-test", server.URL), 1),
	}
	b.llmRuntime = NewTreeLLMRuntime(b)
	b.presetWriter = NewTreePresetWriter(b)
	return b, closeSrv
}

// TestAutoBatchSize 估算与钳制
func TestAutoBatchSize(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	got := b.llmRuntime.AutoBatchSize()
	want := (DefaultContextWindow - PromptOverheadTokens - OutputReserveTokens) / AvgTokensPerSkill
	if want > 1000 {
		want = 1000
	}
	if got != want {
		t.Fatalf("got %d want %d", got, want)
	}
	// 缓存命中
	b.state.BatchSizeCache = nil
	again := b.llmRuntime.AutoBatchSize()
	if again != got {
		t.Fatal("缓存语义漂移")
	}
}

// TestGetMaxOutputTokens override 优先与 4096 上限
func TestGetMaxOutputTokens(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	if got := b.llmRuntime.GetMaxOutputTokens(); got != 4096 {
		t.Fatalf("默认应 min(32768,4096)=%d, got %d", 4096, got)
	}
	b.settings.ManagerConfig.Build.MaxOutputTokens = 8192
	b.state.MaxOutputTokensCache = nil
	if got := b.llmRuntime.GetMaxOutputTokens(); got != 8192 {
		t.Fatalf("override 应直用, got %d", got)
	}
}

// TestModelLimits 配置优先/大上下文标记/gpt-5/默认
func TestModelLimits(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	b.settings.ManagerConfig.Build.ContextWindow = 32000
	b.settings.ManagerConfig.Build.MaxOutputTokens = 4096
	if ctx, out := b.llmRuntime.ModelLimits(); ctx != 32000 || out != 4096 {
		t.Fatalf("配置双正应直返: %d %d", ctx, out)
	}
	b.settings.ManagerConfig.Build.ContextWindow = 0
	b.model = "doubao-pro"
	if ctx, out := b.llmRuntime.ModelLimits(); ctx != 128000 || out != 32768 {
		t.Fatalf("大上下文标记漂移: %d %d", ctx, out)
	}
	b.model = "gpt-5-mini"
	if ctx, out := b.llmRuntime.ModelLimits(); ctx != 200000 || out != 65536 {
		t.Fatalf("gpt-5 漂移: %d %d", ctx, out)
	}
	b.model = "other"
	if ctx, out := b.llmRuntime.ModelLimits(); ctx != DefaultContextWindow || out != DefaultMaxOutputTokens {
		t.Fatalf("默认回退漂移: %d %d", ctx, out)
	}
}

// TestMergedExtraBody 固定键与 seed 条目
func TestMergedExtraBody(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	merged := b.llmRuntime.MergedExtraBody()
	if _, ok := merged["thinking"]; !ok {
		t.Fatal("thinking 缺失")
	}
	seed := 42
	b.settings.LLMSeed = &seed
	merged = b.llmRuntime.MergedExtraBody()
	if v, ok := merged["seed"].(int); !ok || v != 42 {
		t.Fatalf("seed 漂移: %v", merged["seed"])
	}
}

// TestPromptFingerprint 归一与长度
func TestPromptFingerprint(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	norm := b.llmRuntime.NormalizePromptForFingerprint("a  \r\n  b\r c\n")
	if strings.Contains(norm, "\r") || strings.HasSuffix(norm, " ") {
		t.Fatalf("归一漂移: %q", norm)
	}
	fp := b.llmRuntime.PromptFingerprint("x")
	if len(fp) != 16 {
		t.Fatalf("指纹长度=%d", len(fp))
	}
	if fp != b.llmRuntime.PromptFingerprint("x") {
		t.Fatal("同输入指纹应一致")
	}
}

// TestCallLLM成功 fake 端点正常响应
func TestCallLLM成功(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"ok\":1}"}}]}`)
	})
	defer closeSrv()
	got := b.llmRuntime.CallLLM("hi", false, nil)
	if got != `{"ok":1}` {
		t.Fatalf("got %q", got)
	}
	if b.state.LLMCalls != 1 || b.state.ConsecutiveFailures != 0 {
		t.Fatalf("计数漂移: %d %d", b.state.LLMCalls, b.state.ConsecutiveFailures)
	}
}

// TestCallLLM瞬态重试 429 后重试成功
func TestCallLLM瞬态重试(t *testing.T) {
	calls := 0
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":"rate limited"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
	})
	defer closeSrv()
	retryLeft := 2
	got := b.llmRuntime.CallLLM("hi", false, &retryLeft)
	if got != "ok" || calls != 2 {
		t.Fatalf("重试漂移: got=%q calls=%d", got, calls)
	}
	if b.state.RetryCalls != 1 {
		t.Fatalf("retry_calls=%d", b.state.RetryCalls)
	}
}

// TestCallLLM截断 finish_reason=length 置位截断标记
func TestCallLLM截断(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"length","message":{"content":"{\"a\":"}}]}`)
	})
	defer closeSrv()
	got := b.llmRuntime.CallLLM("hi", false, nil)
	if !b.state.GetTruncated() {
		t.Fatal("截断标记未置位")
	}
	_ = got
}

// TestCallLLM上下文超限 半批回退并返回 {}
func TestCallLLM上下文超限(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"maximum context length exceeded"}`)
	})
	defer closeSrv()
	hundred := 100
	b.state.BatchSizeCache = &hundred
	got := b.llmRuntime.CallLLM("hi", false, nil)
	if got != "{}" {
		t.Fatalf("应返回 {}, got %q", got)
	}
	if *b.state.BatchSizeCache != 50 {
		t.Fatalf("批量应减半至 50, got %d", *b.state.BatchSizeCache)
	}
}

// TestCallLLM鉴权失败 401 上抛 panic
func TestCallLLM鉴权失败(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"bad key"}`)
	})
	defer closeSrv()
	defer func() {
		if recover() == nil {
			t.Fatal("401 应 panic 上抛")
		}
	}()
	b.llmRuntime.CallLLM("hi", false, nil)
}

// TestCallLLM熔断 连续失败达阈值 panic
func TestCallLLM熔断(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"bad request"}`)
	})
	defer closeSrv()
	defer func() {
		if recover() == nil {
			t.Fatal("熔断应 panic")
		}
	}()
	for i := 0; i < 5; i++ {
		b.llmRuntime.CallLLM("hi", false, nil)
	}
}

// TestCallLLMJSON 解析重试与耗尽
func TestCallLLMJSON(t *testing.T) {
	rounds := 0
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		rounds++
		w.Header().Set("Content-Type", "application/json")
		if rounds < 2 {
			fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":"[1,2]"}}]}`)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}]}`)
	})
	defer closeSrv()
	got := b.llmRuntime.CallLLMJSON("hi", 3, false)
	if got["ok"] != true {
		t.Fatalf("got %v", got)
	}
	if rounds != 2 {
		t.Fatalf("rounds=%d", rounds)
	}
}

// TestCallLLMJSON耗尽 全部非 dict 返回空 dict
func TestCallLLMJSON耗尽(t *testing.T) {
	b, closeSrv := newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":"[1]"}}]}`)
	})
	defer closeSrv()
	got := b.llmRuntime.CallLLMJSON("hi", 2, false)
	if len(got) != 0 {
		t.Fatalf("应返回空 dict, got %v", got)
	}
}

// TestOpenAIClient_请求体与鉴权 验证 Bearer 头与 body 组装
func TestOpenAIClient_请求体与鉴权(t *testing.T) {
	var gotAuth, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":"hi"}}]}`)
	}))
	defer server.Close()
	client := NewOpenAIClient("sk-x", server.URL)
	resp, err := client.ChatCompletion(context.Background(), &ChatRequest{
		Model:     "m",
		Messages:  []ChatMessage{{Role: "user", Content: "q"}},
		MaxTokens: 100,
		ExtraBody: map[string]any{"temperature": 0.0},
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if gotAuth != "Bearer sk-x" {
		t.Fatalf("auth=%q", gotAuth)
	}
	if !strings.Contains(gotBody, `"max_tokens":100`) || !strings.Contains(gotBody, `"temperature":0`) {
		t.Fatalf("body 漂移: %s", gotBody)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].MessageContent != "hi" {
		t.Fatalf("choices 漂移: %v", resp.Choices)
	}
}

// TestExtractCacheHitFromMapping 别名递归与 coerce
func TestExtractCacheHitFromMapping(t *testing.T) {
	if got := extractCacheHitFromMapping(map[string]any{"cache_hit": "yes"}); got == nil || *got != true {
		t.Fatalf("got %v", got)
	}
	if got := extractCacheHitFromMapping(map[string]any{"nested": map[string]any{"is_cached": 0}}); got == nil || *got != false {
		t.Fatalf("嵌套漂移: %v", got)
	}
	if got := extractCacheHitFromMapping(map[string]any{"other": 1}); got != nil {
		t.Fatalf("无关键应 nil, got %v", got)
	}
}

// TestCoerceCacheFlag 各类型强转
func TestCoerceCacheFlag(t *testing.T) {
	if v := coerceCacheFlag(true); v == nil || !*v {
		t.Fatal("bool 漂移")
	}
	if v := coerceCacheFlag("miss"); v == nil || *v {
		t.Fatal("str 漂移")
	}
	if v := coerceCacheFlag("weird"); v != nil {
		t.Fatal("未知串应 nil")
	}
}

// TestPythonTypeName 类型名映射
func TestPythonTypeName(t *testing.T) {
	if pythonTypeName(map[string]any{}) != "dict" || pythonTypeName([]any{}) != "list" ||
		pythonTypeName("s") != "str" || pythonTypeName(nil) != "NoneType" {
		t.Fatal("类型名漂移")
	}
}
