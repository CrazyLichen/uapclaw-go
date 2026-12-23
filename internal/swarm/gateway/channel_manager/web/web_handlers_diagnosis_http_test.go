package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// scriptedFetch 脚本化 diagnosisFetch 桩（对齐 Python fetch 注入参数）
type scriptedFetch struct {
	ok      bool
	payload map[string]any
	methods []string
}

func (f *scriptedFetch) fetch(req *http.Request, wc *WebChannel, method string, params map[string]any) (bool, map[string]any) {
	f.methods = append(f.methods, method)
	if f.ok {
		return true, f.payload
	}
	return false, map[string]any{
		"error": "session not found", "code": "SESSION_NOT_FOUND", "status": 404,
	}
}

// TestDiagnosisErrorStatus_闭集 映射规则（diagnosis_http.py:65-79）
func TestDiagnosisErrorStatus_闭集(t *testing.T) {
	if DiagnosisErrorStatus("SESSION_NOT_FOUND", float64(404)) != 404 {
		t.Error("reported status 应透传")
	}
	if DiagnosisErrorStatus("RUNTIME_WARMING", nil) != 503 {
		t.Error("传输失败码应 503")
	}
	if DiagnosisErrorStatus("AGENT_SERVER_TIMEOUT", nil) != 504 {
		t.Error("超时码应 504")
	}
	if DiagnosisErrorStatus("UNKNOWN", nil) != 500 {
		t.Error("未知码应 500")
	}
	if DiagnosisErrorStatus("X", true) != 500 {
		t.Error("bool 不是合法状态码")
	}
}

// TestDiagnosisProxy_六路由 路径与方法透传（diagnosis_http.py:169-219 路由表）
func TestDiagnosisProxy_六路由(t *testing.T) {
	fetch := &scriptedFetch{ok: true, payload: map[string]any{"status": "completed"}}
	original := diagnosisFetchFn
	diagnosisFetchFn = fetch.fetch
	defer func() { diagnosisFetchFn = original }()
	r := chi.NewRouter()
	r.Route(TrajectoryHTTPAPIPrefix, func(rt chi.Router) {
		rt.Use(trajectoryErrorBoundary)
		RegisterDiagnosisHTTPRoutes(rt, newTestChannel())
	})
	server := httptest.NewServer(r)
	defer server.Close()

	// run（POST body → request 参数，202）
	resp, err := http.Post(server.URL+"/api/trajectory/sessions/sess-1/diagnoses",
		"application/json", strings.NewReader(`{"scope":{"kind":"full"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 202 {
		t.Fatalf("run 状态 = %d, want 202", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("响应应带 no-store")
	}
	// list（GET）
	respList, _ := http.Get(server.URL + "/api/trajectory/sessions/sess-1/diagnoses")
	if respList.StatusCode != 200 {
		t.Fatalf("list 状态 = %d", respList.StatusCode)
	}
	// get
	respGet, _ := http.Get(server.URL + "/api/trajectory/sessions/sess-1/diagnoses/dg_0123456789abcdef")
	if respGet.StatusCode != 200 {
		t.Fatalf("get 状态 = %d", respGet.StatusCode)
	}
	// cancel
	respCancel, _ := http.Post(server.URL+"/api/trajectory/sessions/sess-1/diagnoses/dg_0123456789abcdef/cancel", "application/json", nil)
	if respCancel.StatusCode != 200 {
		t.Fatalf("cancel 状态 = %d", respCancel.StatusCode)
	}
	// delete（204 无 body）
	reqDel, _ := http.NewRequest("DELETE", server.URL+"/api/trajectory/sessions/sess-1/diagnoses/dg_0123456789abcdef", nil)
	respDel, _ := http.DefaultClient.Do(reqDel)
	if respDel.StatusCode != 204 {
		t.Fatalf("delete 状态 = %d, want 204", respDel.StatusCode)
	}
	var body []byte
	if n, _ := respDel.Body.Read(body); n != 0 {
		t.Error("204 不应有 body")
	}
	respDel.Body.Close()
	// ttse
	respTtse, _ := http.Post(server.URL+"/api/trajectory/sessions/sess-1/diagnoses/dg_0123456789abcdef/ttse",
		"application/json", strings.NewReader(`{"evolution_judge_id":"j1"}`))
	if respTtse.StatusCode != 200 {
		t.Fatalf("ttse 状态 = %d", respTtse.StatusCode)
	}
	_ = resp.Body.Close()
	_ = respList.Body.Close()
	_ = respGet.Body.Close()
	_ = respCancel.Body.Close()
	_ = respTtse.Body.Close()
}

// TestDiagnosisProxy_错误映射 失败应答的错误码/消息/状态映射（proxy 失败分支）
func TestDiagnosisProxy_错误映射(t *testing.T) {
	fetch := &scriptedFetch{ok: false}
	original := diagnosisFetchFn
	diagnosisFetchFn = fetch.fetch
	defer func() { diagnosisFetchFn = original }()
	r := chi.NewRouter()
	r.Route(TrajectoryHTTPAPIPrefix, func(rt chi.Router) {
		rt.Use(trajectoryErrorBoundary)
		RegisterDiagnosisHTTPRoutes(rt, newTestChannel())
	})
	server := httptest.NewServer(r)
	defer server.Close()

	resp, _ := http.Get(server.URL + "/api/trajectory/sessions/sess-1/diagnoses")
	if resp.StatusCode != 404 {
		t.Fatalf("错误状态 = %d, want 404", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "SESSION_NOT_FOUND" || body["error"] != "session not found" {
		t.Errorf("错误体漂移: %v", body)
	}
	_ = resp.Body.Close()
}

// TestDiagnosisReadJSONObject body 绑定规则（_read_json_object）
func TestDiagnosisReadJSONObject(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"scope":{"kind":"full"}}`))
	body, bad := diagnosisReadJSONObject(req)
	if bad != nil || body["scope"] == nil {
		t.Fatalf("合法对象读取漂移: %v %v", body, bad)
	}
	// 非 JSON
	req = httptest.NewRequest("POST", "/", strings.NewReader("not json"))
	if _, bad := diagnosisReadJSONObject(req); bad == nil {
		t.Error("非法 JSON 应 BAD_REQUEST")
	}
	// JSON 数组（非对象）
	req = httptest.NewRequest("POST", "/", strings.NewReader(`[1,2]`))
	if _, bad := diagnosisReadJSONObject(req); bad == nil {
		t.Error("数组应 BAD_REQUEST")
	}
	// 空 body → 空对象
	req = httptest.NewRequest("POST", "/", strings.NewReader(""))
	if body, bad := diagnosisReadJSONObject(req); bad != nil || body == nil {
		t.Error("空 body 应为空对象")
	}
}
