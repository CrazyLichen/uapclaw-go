package external

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJiuwenMemoryProvider_属性与Schema(t *testing.T) {
	p, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://x"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "jiuwen_memory" || p.Mode() != "server" || !p.IsAvailable() || p.IsInitialized() {
		t.Errorf("属性错误: name=%q mode=%q avail=%v init=%v", p.Name(), p.Mode(), p.IsAvailable(), p.IsInitialized())
	}
	schemas := p.GetToolSchemas()
	if len(schemas) != 2 || schemas[0].Name != "mem2_search" || schemas[1].Name != "mem2_add" {
		t.Errorf("schemas 错误: %+v", schemas)
	}
	if _, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "bad"}); err == nil {
		t.Error("非法 mode 应报错")
	}
	if p2, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: ""}); p2.IsAvailable() {
		t.Error("空 base_url 应不可用")
	}
}

func TestJiuwenMemoryProvider_Server契约(t *testing.T) {
	var searchBody, addBody map[string]any
	var authHeader, healthPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			healthPath = r.URL.Path
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/search":
			authHeader = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&searchBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"unit_id": "u1", "content": "fact one", "score": 0.8}}})
		case "/v1/add":
			_ = json.NewDecoder(r.Body).Decode(&addBody)
			if addBody["content"] == "dedup" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "u2", "tier": "fact", "segments": []any{map[string]any{"content": "a"}, map[string]any{"content": "b"}}}})
		}
	}))
	defer srv.Close()
	p, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{
		Mode: "server", BaseURL: srv.URL, APIKey: "tk", TenantID: "org1", UserID: "alice",
		IdentityOrg: "local", IdentityUser: "developer", ReadTimeout: time.Second, WriteTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if !p.IsInitialized() || healthPath != "/healthz" {
		t.Errorf("初始化失败: init=%v health=%q", p.IsInitialized(), healthPath)
	}
	if !strings.Contains(p.SystemPromptBlock(), "user=alice") || !strings.Contains(p.SystemPromptBlock(), "tenant=org1") {
		t.Errorf("prompt=%q", p.SystemPromptBlock())
	}
	out, err := p.Prefetch(ctx, "q")
	if err != nil || !strings.Contains(out, "## Jiuwen Memory\n- fact one") {
		t.Fatalf("prefetch=%q err=%v", out, err)
	}
	if authHeader != "Bearer tk" || searchBody["query"] != "q" || searchBody["disclosure"] != "l2" {
		t.Errorf("search 请求错误: auth=%q body=%v", authHeader, searchBody)
	}
	scope := searchBody["context"].(map[string]any)["scope"].(map[string]any)
	if scope["org"] != "local" || scope["user"] != "developer" || scope["agent"] != "org1" || scope["session"] != "alice" || scope["space"] != "" {
		t.Errorf("scope 错误: %v", scope)
	}
	res, err := p.HandleToolCall(ctx, "mem2_add", map[string]any{"content": "hello", "infer": true, "tags": []any{"t1"}})
	if err != nil || !strings.Contains(res, `"result":"stored"`) || !strings.Contains(res, `"content":"a\nb"`) || !strings.Contains(res, `"tier":"fact"`) {
		t.Errorf("mem2_add 结果错误: %q err=%v", res, err)
	}
	if addBody["content"] != "hello" || addBody["system_metadata"].(map[string]any)["infer"] != "true" {
		t.Errorf("add body 错误: %v", addBody)
	}
	res, _ = p.HandleToolCall(ctx, "mem2_add", map[string]any{"content": "dedup"})
	if !strings.Contains(res, `"result":"deduped"`) || !strings.Contains(res, `"item_id":null`) {
		t.Errorf("dedup 结果错误: %q", res)
	}
	res, _ = p.HandleToolCall(ctx, "mem2_search", map[string]any{"query": "q"})
	if !strings.Contains(res, `"count":1`) || !strings.Contains(res, `"item_id":"u1"`) {
		t.Errorf("mem2_search 结果错误: %q", res)
	}
	if res, _ := p.HandleToolCall(ctx, "mem2_search", map[string]any{}); !strings.Contains(res, "Missing required parameter: query") {
		t.Errorf("search 缺参: %s", res)
	}
	if res, _ := p.HandleToolCall(ctx, "mem2_add", map[string]any{}); !strings.Contains(res, "Missing required parameter: content") {
		t.Errorf("add 缺参: %s", res)
	}
	if res, _ := p.HandleToolCall(ctx, "nope", nil); !strings.Contains(res, "Unknown tool: nope") {
		t.Errorf("unknown: %s", res)
	}
	if err := p.SyncTurn(ctx, "user-msg", "assistant-msg"); err != nil {
		t.Fatal(err)
	}
	if addBody["content"] != "user-msg" {
		t.Errorf("sync_turn 应只存 user，得到 %v", addBody["content"])
	}
	if err := p.SyncTurn(ctx, "u2", "a2", WithSaveAssistantTurns(true)); err != nil {
		t.Fatal(err)
	}
	if addBody["content"] != "a2" || addBody["system_metadata"] != nil {
		t.Errorf("save_assistant 应存 assistant 原文，得到 %v", addBody)
	}
	if err := p.Shutdown(ctx); err != nil || p.IsInitialized() {
		t.Errorf("shutdown err=%v init=%v", err, p.IsInitialized())
	}
}

func TestJiuwenMemoryProvider_未初始化与熔断(t *testing.T) {
	p, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://127.0.0.1:1"})
	res, _ := p.HandleToolCall(context.Background(), "mem2_search", map[string]any{"query": "q"})
	if !strings.Contains(res, "Memory provider not initialized") {
		t.Errorf("未初始化结果: %s", res)
	}
	p2, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://x"})
	sb := p2.backend.(*serverBackend)
	for i := 0; i < 5; i++ {
		sb.recordFailure()
	}
	if !sb.isBreakerOpen() {
		t.Error("5 次失败应熔断")
	}
	if out, _ := p2.Prefetch(context.Background(), "q"); out != "" {
		t.Errorf("熔断 prefetch 应为空: %q", out)
	}
	sb.recordSuccess()
	if sb.isBreakerOpen() {
		t.Error("成功后应复位")
	}
}

func TestJiuwenMemoryProvider_SDK模式failClosed(t *testing.T) {
	p, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{
		Mode: "SDK", TenantID: "org1", UserID: "u1",
		ConfigDict: map[string]any{"globals": map[string]any{}},
	})
	if err != nil {
		t.Fatalf("sdk 模式应可构造（结构保留）: %v", err)
	}
	if p.Mode() != "sdk" || p.IsAvailable() || p.IsInitialized() {
		t.Errorf("sdk 应 fail-closed: mode=%q avail=%v init=%v", p.Mode(), p.IsAvailable(), p.IsInitialized())
	}
	if err := p.Initialize(context.Background()); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("sdk Initialize 应返回不可用错误: %v", err)
	}
	if out, err := p.Prefetch(context.Background(), "q"); err != nil || out != "" {
		t.Errorf("sdk prefetch=%q err=%v", out, err)
	}
	out, err := p.HandleToolCall(context.Background(), "mem2_search", map[string]any{"query": "q"})
	if err != nil || !strings.Contains(out, "SDK mode is not available") {
		t.Errorf("sdk handle_tool_call=%q err=%v", out, err)
	}
	if err := p.SyncTurn(context.Background(), "u", "a"); err != nil {
		t.Errorf("sdk sync_turn=%v", err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Errorf("sdk shutdown=%v", err)
	}
}
