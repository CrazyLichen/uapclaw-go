package attribution

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/system_one"
)

// systemOneHandler 构造返回固定答案的假决策服务。
func systemOneHandler(t *testing.T, check func(request map[string]any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/systemone", r.URL.Path)
		assert.Equal(t, "POST", r.Method)
		assert.NotEmpty(t, r.Header.Get("Authorization"))
		var request map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		check(request)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model": "kev-latest", "answers": {"is_diagnostic": {"type": "noul", "noul": 0.92}}, "usage": {"input_tokens": 10, "output_tokens": 1}}`)
	}
}

// TestResolveJevSettings_Env优先与默认值 测试环境变量覆盖与仓内默认（jev.py:27）。
func TestResolveJevSettings_Env优先与默认值(t *testing.T) {
	t.Setenv("JEV_BASE_URL", "http://env-host:9999")
	t.Setenv("JEV_MODEL", "jev-env")
	settings := ResolveJevSettings()
	assert.Equal(t, "http://env-host:9999", settings["JEV_BASE_URL"])
	assert.Equal(t, "jev-env", settings["JEV_MODEL"])
	// 未设置项回落默认
	assert.Equal(t, "0.8", settings["JEV_THRESHOLD"])
	os.Unsetenv("JEV_BASE_URL")
	os.Unsetenv("JEV_MODEL")
	defaults := ResolveJevSettings()
	assert.Equal(t, "http://localhost:8031", defaults["JEV_BASE_URL"])
	assert.Equal(t, "kev-latest", defaults["JEV_MODEL"])
}

// TestJevClient_SystemOne_往返 测试 facade 转发 base_url/model/key 与答案展开（jev.py:68）。
func TestJevClient_SystemOne_往返(t *testing.T) {
	server := httptest.NewServer(systemOneHandler(t, func(request map[string]any) {
		assert.Equal(t, "kev-latest", request["model"])
		state, _ := request["state"].(map[string]any)
		assert.Equal(t, "tool", state["category"])
		questions, _ := request["questions"].(map[string]any)
		assert.Contains(t, questions, "is_diagnostic")
	}))
	defer server.Close()
	client := NewJevClient(server.URL, "kev-latest", "", 30)
	answers, err := client.SystemOne(
		map[string]any{"category": "tool", "content": "失败内容"},
		map[string]any{"is_diagnostic": map[string]any{"type": "noul", "instructions": "判定"}},
	)
	require.NoError(t, err)
	answer, ok := answers["is_diagnostic"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 0.92, answer["noul"].(float64), 1e-9)
	client.Close()
}

// TestJevClient_占位Key 测试空 key 时本地 kev 占位符生效（jev.py:22）。
func TestJevClient_占位Key(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer local-kev-placeholder", r.Header.Get("Authorization"))
		fmt.Fprintf(w, `{"model": "kev-latest", "answers": {"k": {"type": "noul", "noul": 0.1}}, "usage": {"input_tokens": 1, "output_tokens": 1}}`)
	}))
	defer server.Close()
	client := NewJevClient(server.URL, "kev-latest", "", 30)
	_, err := client.SystemOne("state", map[string]any{"k": map[string]any{"type": "noul"}})
	require.NoError(t, err)
	client.Close()
}

// TestJevClient_429重试 测试 429 触发退避重试（client.py:263）。
func TestJevClient_429重试(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, "rate limited")
			return
		}
		fmt.Fprintf(w, `{"model": "kev-latest", "answers": {"k": {"type": "noul", "noul": 0.5}}, "usage": {"input_tokens": 1, "output_tokens": 1}}`)
	}))
	defer server.Close()
	core, err := system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{
		APIKey: "k", APIBase: server.URL, ModelName: "kev-latest", Timeout: 5, MaxRetries: 2, RetryBackoff: 0.01,
	})
	require.NoError(t, err)
	response, err := core.SystemOne("state", map[string]any{"k": map[string]any{"type": "noul"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, attempts)
	assert.InDelta(t, 0.5, *response.Answers["k"].Noul, 1e-9)
	core.Close()
}

// TestSystemOneClient_参数校验 测试必填与非负校验（client.py:103-125）。
func TestSystemOneClient_参数校验(t *testing.T) {
	_, err := system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "", APIBase: "http://x", ModelName: "m"})
	assert.Contains(t, err.Error(), "api_key is required")
	_, err = system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "k", APIBase: "", ModelName: "m"})
	assert.Contains(t, err.Error(), "api_base is required")
	_, err = system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: ""})
	assert.Contains(t, err.Error(), "model_name cannot be empty")
	_, err = system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", MaxRetries: -1})
	assert.Contains(t, err.Error(), "max_retries cannot be negative")
	_, err = system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", EndpointPath: "/a/../b"})
	assert.Contains(t, err.Error(), "endpoint_path must be an absolute URL path")
}

// TestSystemOneClient_错误响应 测试非 2xx 报错并带状态码（client.py:210 raise_for_status 等价）。
func TestSystemOneClient_错误响应(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "bad request body")
	}))
	defer server.Close()
	core, err := system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{APIKey: "k", APIBase: server.URL, ModelName: "m", MaxRetries: 0})
	require.NoError(t, err)
	_, err = core.SystemOne("state", map[string]any{"q": map[string]any{"type": "noul"}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 400")
	core.Close()
}
