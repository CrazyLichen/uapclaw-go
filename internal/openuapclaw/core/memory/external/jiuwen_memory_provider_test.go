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

func TestJiuwenMemoryProvider_默认值与覆盖(t *testing.T) {
	infer := false
	save := true
	p, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{
		InferTurns: &infer, SaveAssistantTurns: &save,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode() != "server" || p.inferTurns || !p.saveAssistantTurns {
		t.Errorf("默认/显式选项错误: mode=%q infer=%v save=%v", p.Mode(), p.inferTurns, p.saveAssistantTurns)
	}
	if !strings.Contains(p.SystemPromptBlock(), "user=?") {
		t.Errorf("空 user 应显示 ?: %q", p.SystemPromptBlock())
	}
	// scopePayload 覆盖与默认
	p2, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://x"})
	sb := p2.backend.(*serverBackend)
	scope := sb.scopePayload(ProviderOptions{TenantID: "t2", UserID: "u2", ScopeID: "s2"})
	if scope["agent"] != "t2" || scope["session"] != "u2" || scope["org"] != "local" || scope["user"] != "developer" {
		t.Errorf("scope 覆盖错误: %v", scope)
	}
	scope = sb.scopePayload(ProviderOptions{ScopeID: "s3"})
	if scope["session"] != "s3" || scope["agent"] != "default" {
		t.Errorf("scope scope_id 回退错误: %v", scope)
	}
	// Initialize 覆盖 + healthz 非 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusInternalServerError)
	}))
	defer srv.Close()
	p3, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://127.0.0.1:1"})
	if err := p3.Initialize(context.Background(),
		WithTenantID("org9"), WithUserID("u9"), WithScopeID("s9"),
		WithIdentityOrg("o"), WithIdentityUser("i"), WithBaseURL(srv.URL),
		WithAPIKey("k9"), WithInferTurns(false), WithSaveAssistantTurns(true)); err != nil {
		t.Fatal(err)
	}
	if p3.inferTurns || !p3.saveAssistantTurns {
		t.Error("Initialize 应覆盖 infer/save")
	}
	sb3 := p3.backend.(*serverBackend)
	if sb3.backendTenantID() != "org9" || sb3.backendUserID() != "u9" || sb3.identityOrg != "o" || sb3.identityUser != "i" || sb3.apiKey != "k9" {
		t.Errorf("Initialize 覆盖字段错误: %+v", sb3)
	}
	// baseURL 缺失报错
	p4, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: ""})
	if err := p4.Initialize(context.Background()); err == nil || !strings.Contains(err.Error(), "base_url is required") {
		t.Errorf("缺 base_url 应报错: %v", err)
	}
	// SDK 后端直调（结构面可覆盖）
	ps, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "sdk", TenantID: "t", UserID: "u"})
	if !strings.Contains(ps.SystemPromptBlock(), "user=u") {
		t.Errorf("sdk prompt=%q", ps.SystemPromptBlock())
	}
	sdkb := ps.backend.(*sdkBackend)
	if sdkb.backendUserID() != "u" || sdkb.backendTenantID() != "t" {
		t.Error("sdk tenant/user 错误")
	}
	if hits, _ := sdkb.search(context.Background(), "q", 10, ProviderOptions{}); len(hits) != 0 {
		t.Error("sdk search 应返回空")
	}
	if d, _ := sdkb.add(context.Background(), "c", false, nil, ProviderOptions{}); d != nil {
		t.Error("sdk add 应返回 nil")
	}
	// 空 query prefetch
	if out, _ := p.Prefetch(context.Background(), ""); out != "" {
		t.Errorf("空 query prefetch=%q", out)
	}
	// 熔断冷却到期复位分支
	sb.mu.Lock()
	sb.consecutiveFailures = jiuwenBreakerThreshold
	sb.breakerOpenUntil = time.Now().Add(-time.Second)
	sb.mu.Unlock()
	if sb.isBreakerOpen() {
		t.Error("冷却到期应复位")
	}
}

func TestJiuwenMemoryProvider_HTTP错误与解析失败(t *testing.T) {
	var mode int
	var gotTopK float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		switch mode {
		case 1:
			http.Error(w, "err", http.StatusInternalServerError)
		case 2:
			_, _ = w.Write([]byte("not-json"))
		default:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if v, ok := body["top_k"].(float64); ok {
				gotTopK = v
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	}))
	defer srv.Close()
	p, err := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: srv.URL, ReadTimeout: time.Second, WriteTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// top_k 上限钳制
	p.HandleToolCall(ctx, "mem2_search", map[string]any{"query": "q", "top_k": 100})
	if gotTopK != 50 {
		t.Errorf("top_k 应钳制到 50, got %v", gotTopK)
	}
	mode = 1
	out, _ := p.HandleToolCall(ctx, "mem2_search", map[string]any{"query": "q"})
	if !strings.Contains(out, `"count":0`) {
		t.Errorf("search 500 应空结果: %s", out)
	}
	out, _ = p.HandleToolCall(ctx, "mem2_add", map[string]any{"content": "c"})
	if !strings.Contains(out, "Mem2 add failed (server unavailable).") {
		t.Errorf("add 500 错误: %s", out)
	}
	mode = 2
	if out, _ := p.Prefetch(ctx, "q"); out != "" {
		t.Errorf("解析失败 prefetch=%q", out)
	}
	// 连接失败路径
	pc, _ := NewJiuwenMemoryProvider(JiuwenMemoryOptions{Mode: "server", BaseURL: "http://127.0.0.1:1", ReadTimeout: 100 * time.Millisecond, WriteTimeout: 120 * time.Second})
	if err := pc.Initialize(ctx); err != nil {
		t.Fatalf("healthz 失败不应致命: %v", err)
	}
	if out, _ := pc.Prefetch(ctx, "q"); out != "" {
		t.Errorf("连接失败 prefetch=%q", out)
	}
	// 未知工具工具调用（server）
	out, _ = p.HandleToolCall(ctx, "nope", nil)
	if !strings.Contains(out, "Unknown tool: nope") {
		t.Errorf("unknown=%s", out)
	}
}
