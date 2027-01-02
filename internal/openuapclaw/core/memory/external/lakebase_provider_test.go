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

func newLakeBaseTestProvider(t *testing.T, h http.HandlerFunc) (*LakeBaseProvider, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p := NewLakeBaseProvider("lb-key", srv.URL+"/api/v1", "mem_base", "db_agent", 5)
	return p, srv
}

func TestLakeBaseProvider_属性与可用性(t *testing.T) {
	p := NewLakeBaseProvider("k", "http://u", "b", "d", 60)
	if p.Name() != "lakebase" {
		t.Errorf("Name=%q", p.Name())
	}
	if !p.IsAvailable() || p.IsInitialized() {
		t.Errorf("可用性/初始化状态错误")
	}
	if p.CurrentBaseID() != "b" {
		t.Errorf("CurrentBaseID=%q", p.CurrentBaseID())
	}
	if NewLakeBaseProvider("", "http://u", "b", "d", 60).IsAvailable() {
		t.Error("缺 api_key 应不可用")
	}
	if NewLakeBaseProvider("k", "http://u", "", "d", 60).IsAvailable() {
		t.Error("缺 base_id 应不可用")
	}
}

func TestLakeBaseProvider_FromConfig(t *testing.T) {
	p := FromConfig(map[string]any{})
	if p.apiKey != "" || p.baseURL != "http://localhost:8080/api/v1" || p.baseID != "mem_default" || p.databaseID != "db_agent_memory" || p.timeout != 60*time.Second {
		t.Errorf("默认值错误: %+v", p)
	}
	p2 := FromConfig(map[string]any{"lakebase": map[string]any{
		"api_key": "k", "base_url": "http://x/api/v1", "base_id": "b", "database_id": "d", "timeout": 30.0,
	}})
	if p2.apiKey != "k" || p2.baseURL != "http://x/api/v1" || p2.baseID != "b" || p2.databaseID != "d" || p2.timeout != 30*time.Second {
		t.Errorf("覆盖值错误: %+v", p2)
	}
}

func TestLakeBaseProvider_Schemas与Prompt(t *testing.T) {
	p := NewLakeBaseProvider("k", "http://u", "b", "d", 1)
	schemas := p.GetToolSchemas()
	if len(schemas) != 17 {
		t.Fatalf("schemas=%d, want 17", len(schemas))
	}
	want := []string{
		"lkb_memory_search", "lkb_memory_add", "lkb_memory_list", "lkb_memory_get",
		"lkb_memory_delete", "lkb_memory_digest", "lkb_memory_traits", "lkb_memory_stats",
		"lkb_memory_switch_base", "lkb_branch_list", "lkb_branch_create", "lkb_branch_delete",
		"lkb_branch_promote", "lkb_branch_restore", "lkb_version_list", "lkb_version_create",
		"lkb_version_delete",
	}
	for i, name := range want {
		if schemas[i].Name != name {
			t.Errorf("schema[%d]=%q, want %q", i, schemas[i].Name, name)
		}
	}
	if !strings.Contains(p.SystemPromptBlock(), "# LakeBase Memory System") || !strings.Contains(p.SystemPromptBlock(), "lkb_memory_switch_base") {
		t.Errorf("prompt 缺少关键内容")
	}
}

func TestLakeBaseProvider_Initialize与核心API(t *testing.T) {
	var gotAuth, gotPath, gotMethod string
	all := map[string]any{"memories": []any{map[string]any{"id": 1, "content": "c", "memory_type": "fact", "score": 0.9}}, "memory_id": 1, "total": 1}
	p, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotMethod = r.Method
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/stats"):
			_ = json.NewEncoder(w).Encode(map[string]any{"count": 1})
		case strings.HasSuffix(r.URL.Path, "/recall"):
			_ = json.NewEncoder(w).Encode(all)
		case strings.HasSuffix(r.URL.Path, "/ingest"):
			_ = json.NewEncoder(w).Encode(map[string]any{"memory_id": 1, "memory_type": "episode"})
		case strings.Contains(r.URL.Path, "/memories/1") && r.Method == http.MethodDelete:
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
		case strings.Contains(r.URL.Path, "/memories/1"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "content": "c"})
		case strings.HasSuffix(r.URL.Path, "/memories"):
			_ = json.NewEncoder(w).Encode(all)
		case strings.HasSuffix(r.URL.Path, "/digest"):
			_ = json.NewEncoder(w).Encode(map[string]any{"traits": []any{}})
		case strings.HasSuffix(r.URL.Path, "/traits"):
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"name": "t"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	ctx := context.Background()
	if err := p.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !p.IsInitialized() {
		t.Error("Initialize 后应 initialized")
	}
	if gotAuth != "Bearer lb-key" || gotPath != "/api/v1/memory/bases/mem_base/stats" || gotMethod != http.MethodGet {
		t.Errorf("initialize 请求错误: auth=%q path=%q method=%q", gotAuth, gotPath, gotMethod)
	}
	// 幂等
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	mems, err := p.recall(ctx, "q", 5, []string{"fact"})
	if err != nil || len(mems) != 1 || mems[0]["memory_type"] != "fact" {
		t.Fatalf("recall: %v %v", mems, err)
	}
	if _, err := p.ingest(ctx, "hello", "episode", 0.4, map[string]any{"a": 1}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if gotPath != "/api/v1/memory/bases/mem_base/ingest" || gotMethod != http.MethodPost {
		t.Errorf("ingest 请求错误: %s %s", gotMethod, gotPath)
	}
	if m, err := p.listMemories(ctx, "fact", 0, 20); err != nil || m["total"] != float64(1) {
		t.Errorf("listMemories: %v %v", m, err)
	}
	if m, err := p.getMemory(ctx, 1); err != nil || m["id"] != float64(1) {
		t.Errorf("getMemory: %v %v", m, err)
	}
	if m, err := p.deleteMemory(ctx, 1); err != nil || m["deleted"] != true {
		t.Errorf("deleteMemory: %v %v", m, err)
	}
	if m, err := p.digest(ctx); err != nil || m["traits"] == nil {
		t.Errorf("digest: %v %v", m, err)
	}
	if tr, err := p.listTraits(ctx); err != nil || len(tr) != 1 {
		t.Errorf("listTraits: %v %v", tr, err)
	}
	if st, err := p.getStats(ctx); err != nil || st["count"] != float64(1) {
		t.Errorf("getStats: %v %v", st, err)
	}

	out, err := p.Prefetch(ctx, "q", WithTopK(3), WithMemoryTypes([]string{"fact"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "## Related Memories") || !strings.Contains(out, "- [fact] c (score: 0.90)") {
		t.Errorf("prefetch 输出错误: %q", out)
	}

	if err := p.SyncTurn(ctx, "hi", "yo", WithImportance(0.7)); err != nil {
		t.Fatal(err)
	}
	if err := p.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if p.IsInitialized() {
		t.Error("Shutdown 后应未初始化")
	}
}

func TestLakeBaseProvider_HTTP错误与熔断(t *testing.T) {
	p, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	ctx := context.Background()
	if err := p.Initialize(ctx); err != nil {
		t.Fatalf("健康检查失败不应阻止 Initialize: %v", err)
	}
	for i := 0; i < 5; i++ {
		p.recordFailure()
	}
	if !p.isBreakerOpen() {
		t.Error("5 次失败后熔断器应打开")
	}
	// prefetch 熔断返回空
	if out, err := p.Prefetch(ctx, "q"); err != nil || out != "" {
		t.Errorf("熔断 prefetch=%q err=%v", out, err)
	}
}

func TestLakeBaseProvider_HandleToolCall全分支(t *testing.T) {
	p, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/recall"):
			_ = json.NewEncoder(w).Encode(map[string]any{"memories": []any{map[string]any{"content": "c", "memory_type": "fact", "score": 0.5}}})
		case strings.HasSuffix(r.URL.Path, "/stats"):
			if strings.Contains(r.URL.Path, "/bases/bad/") {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": 2})
		case strings.HasSuffix(r.URL.Path, "/branches") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "br1", "is_default": true}})
		case strings.HasSuffix(r.URL.Path, "/versions") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "v1"}})
		case strings.HasSuffix(r.URL.Path, "/branches") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "br2", "name": "exp"})
		case strings.HasSuffix(r.URL.Path, "/versions") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "v2", "name": "snap"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "memory_id": 7, "memories": []any{}, "total": 0, "traits": []any{}, "branch": map[string]any{"id": "br2"}, "branches": []any{map[string]any{"id": "br1"}}, "count": 1, "version": map[string]any{"id": "v2"}, "versions": []any{},
				"stats": map[string]any{"count": 2}})
		}
	})
	ctx := context.Background()
	// 未初始化
	out, err := p.HandleToolCall(ctx, "lkb_memory_search", map[string]any{"query": "q"})
	if err != nil || !strings.Contains(out, "Provider not initialized") {
		t.Errorf("未初始化: %q err=%v", out, err)
	}
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"lkb_memory_search", map[string]any{"query": "q", "top_k": 3}, `"count":1`},
		{"lkb_memory_add", map[string]any{"content": "c"}, `"success":true`},
		{"lkb_memory_list", map[string]any{}, `"memories"`},
		{"lkb_memory_get", map[string]any{"memory_id": 7}, `"memory_id":7`},
		{"lkb_memory_delete", map[string]any{"memory_id": 7}, `"deleted_id":7`},
		{"lkb_memory_digest", map[string]any{}, `"success":true`},
		{"lkb_memory_traits", map[string]any{}, `"traits"`},
		{"lkb_memory_stats", map[string]any{}, `"stats"`},
		{"lkb_memory_switch_base", map[string]any{"base_id": "mem_base"}, `"success":true`},
		{"lkb_branch_list", map[string]any{}, `"count":1`},
		{"lkb_branch_create", map[string]any{"name": "exp"}, `"success":true`},
		{"lkb_branch_delete", map[string]any{"branch_id": "br1"}, `"deleted_branch_id":"br1"`},
		{"lkb_branch_promote", map[string]any{"branch_id": "br1"}, `"promoted_branch_id":"br1"`},
		{"lkb_branch_restore", map[string]any{"branch_id": "br1"}, `"restored_branch_id":"br1"`},
		{"lkb_version_list", map[string]any{}, `"versions"`},
		{"lkb_version_create", map[string]any{"name": "snap"}, `"success":true`},
		{"lkb_version_delete", map[string]any{"version_id": "v1"}, `"deleted_version_id":"v1"`},
	}
	for _, c := range cases {
		out, err := p.HandleToolCall(ctx, c.name, c.args)
		if err != nil {
			t.Errorf("%s err=%v", c.name, err)
			continue
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%s out=%q, want contains %q", c.name, out, c.want)
		}
	}
	// 参数缺失分支
	if out, _ := p.HandleToolCall(ctx, "lkb_memory_get", map[string]any{}); !strings.Contains(out, "memory_id required") {
		t.Errorf("get 缺参: %s", out)
	}
	if out, _ := p.HandleToolCall(ctx, "lkb_memory_switch_base", map[string]any{"base_id": "bad"}); !strings.Contains(out, "Base bad not found") {
		t.Errorf("switch_base 404: %s", out)
	}
	if out, _ := p.HandleToolCall(ctx, "unknown_tool", nil); !strings.Contains(out, "Unknown tool: unknown_tool") {
		t.Errorf("unknown: %s", out)
	}
}

func TestLakeBaseProvider_错误路径与辅助分支(t *testing.T) {
	// HTTP 500 错误 + 熔断 + 连接错误
	p, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	ctx := context.Background()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := p.HandleToolCall(ctx, "lkb_memory_search", map[string]any{"query": "q"})
	if err != nil || !strings.Contains(out, "API error [500]: boom") {
		t.Errorf("HTTP 错误分支: %q err=%v", out, err)
	}
	if _, err := p.Prefetch(ctx, "q"); err != nil {
		t.Errorf("Prefecth error path should swallow: %v", err)
	}
	if err := p.SyncTurn(ctx, "u", "a"); err != nil {
		t.Fatalf("sync_turn 应吞错: %v", err)
	}
	// 熔断打开
	for i := 0; i < 6; i++ {
		p.recordFailure()
	}
	out, _ = p.HandleToolCall(ctx, "lkb_memory_search", map[string]any{"query": "q"})
	if !strings.Contains(out, "Circuit breaker open") {
		t.Errorf("熔断分支: %s", out)
	}
	// 冷却到期复位
	p.mu.Lock()
	p.breakerUntil = time.Now().Add(-time.Second)
	p.mu.Unlock()
	if p.isBreakerOpen() {
		t.Error("冷却到期应复位")
	}
	// 参数辅助：字符串/整型/浮点/切片
	args := map[string]any{"s": 123, "i": "7", "i2": int64(3), "i3": "bad", "f": int(2), "f2": "1.5", "f3": "bad", "list": []any{"a", 2}}
	if toolArgString(args, "missing") != "" || toolArgInt(args, "i", 0) != 7 || toolArgInt(args, "i2", 0) != 3 || toolArgInt(args, "i3", 9) != 9 || toolArgInt(args, "missing", 4) != 4 {
		t.Error("toolArgInt/String 分支错误")
	}
	if toolArgFloat(args, "f", 0) != 2 || toolArgFloat(args, "f2", 0) != 1.5 || toolArgFloat(args, "f3", 9) != 9 || toolArgFloat(args, "missing", 5) != 5 {
		t.Error("toolArgFloat 分支错误")
	}
	if got := toolArgStringSlice(args, "list"); len(got) != 1 || got[0] != "a" {
		t.Errorf("toolArgStringSlice=%v", got)
	}
	if asFloat(int(2)) != 2 || asFloat(int64(3)) != 3 || asFloat("x") != 0 || asString(1) != "" {
		t.Error("asFloat/asString 分支错误")
	}
	if f, ok := lakeBaseFloat("2.5"); !ok || f != 2.5 {
		t.Error("lakeBaseFloat string 分支")
	}
	if _, ok := lakeBaseFloat("x"); ok {
		t.Error("lakeBaseFloat 非法字符串应为 false")
	}
	if f, ok := lakeBaseFloat(int64(4)); !ok || f != 4 {
		t.Error("lakeBaseFloat int64 分支")
	}
}

func TestLakeBaseProvider_未初始化与分支错误路径(t *testing.T) {
	// 未 Initialize：doJSON 返回 HTTP client not initialized
	p := NewLakeBaseProvider("k", "http://127.0.0.1:1/api/v1", "b", "d", 1)
	ctx := context.Background()
	if _, err := p.ingest(ctx, "c", "fact", 0.5, nil); err == nil || !strings.Contains(err.Error(), "HTTP client not initialized") {
		t.Errorf("未初始化 ingest 错误: %v", err)
	}
	// 未初始化 HandleToolCall
	out, _ := p.HandleToolCall(ctx, "lkb_memory_list", nil)
	if !strings.Contains(out, "Provider not initialized") {
		t.Errorf("未初始化 tool: %s", out)
	}
	// 500 服务覆盖分支/版本方法错误路径
	p2, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "err", http.StatusInternalServerError)
	})
	if err := p2.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p2.listBranches(ctx); err == nil {
		t.Error("listBranches 应报错")
	}
	if _, err := p2.createBranch(ctx, "n", "parent"); err == nil {
		t.Error("createBranch 应报错")
	}
	if err := p2.deleteBranch(ctx, "b"); err == nil {
		t.Error("deleteBranch 应报错")
	}
	if err := p2.promoteBranch(ctx, "b"); err == nil {
		t.Error("promoteBranch 应报错")
	}
	if err := p2.restoreBranch(ctx, "b", "v", "l"); err == nil {
		t.Error("restoreBranch 应报错")
	}
	if _, err := p2.listVersions(ctx, ""); err == nil {
		t.Error("listVersions 应报错")
	}
	if _, err := p2.createVersion(ctx, "n", "", ""); err == nil {
		t.Error("createVersion 应报错")
	}
	if err := p2.deleteVersion(ctx, "v", ""); err == nil {
		t.Error("deleteVersion 应报错")
	}
	// 参数缺失分支
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"lkb_memory_add", map[string]any{}, ""},
		{"lkb_branch_create", map[string]any{}, "name required"},
		{"lkb_branch_delete", map[string]any{}, "branch_id required"},
		{"lkb_branch_promote", map[string]any{}, "branch_id required"},
		{"lkb_branch_restore", map[string]any{}, "branch_id required"},
		{"lkb_version_create", map[string]any{}, "name required"},
		{"lkb_version_delete", map[string]any{}, "version_id required"},
		{"lkb_memory_switch_base", map[string]any{}, "base_id required"},
	} {
		got, _ := p2.HandleToolCall(ctx, tc.name, tc.args)
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s 缺参结果=%s", tc.name, got)
		}
	}
	// checkBaseExists 500 分支
	if err := p2.checkBaseExists(ctx, "b"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("checkBaseExists 500: %v", err)
	}
	// 连接错误分支
	p3 := NewLakeBaseProvider("k", "http://127.0.0.1:1/api/v1", "b", "d", 1)
	_ = p3.Initialize(ctx)
	out, _ = p3.HandleToolCall(ctx, "lkb_memory_search", map[string]any{"query": "q"})
	if !strings.Contains(out, "Connection failed") && !strings.Contains(out, "API error") && !strings.Contains(out, "connection") {
		t.Errorf("连接失败消息: %s", out)
	}
	// 空响应体分支
	p4, _ := newLakeBaseTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	_ = p4.Initialize(ctx)
	if _, err := p4.getStats(ctx); err != nil {
		t.Errorf("空响应应返回空 map: %v", err)
	}
	// FromConfig timeout 字符串
	p5 := FromConfig(map[string]any{"lakebase": map[string]any{"timeout": "12.5"}})
	if p5.timeout != 12*time.Second && p5.timeout != 12500*time.Millisecond {
		t.Errorf("timeout=%v", p5.timeout)
	}
}

func TestLakeBaseProvider_Shutdown无客户端(t *testing.T) {
	p := NewLakeBaseProvider("k", "http://u", "b", "d", 1)
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
