//go:build llm

package system_one

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSystemOne_重试与错误闭包 429/529 重试 + 非 éxito 终态 + 错误类型闭集
// （client.py retry 语义一比一）。
func TestSystemOne_重试与错误闭包(t *testing.T) {
	// 429 → Retry-After → 重试成功
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, "rate limited")
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"model":"m","answers":{"k":{"type":"noul","noul":0.5}},"usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer server.Close()

	client, err := NewJevSystemOneClient(JevSystemOneClientConfig{
		APIKey: "k", EndpointPath: "/v1/systemone", APIBase: server.URL, ModelName: "m",
	})
	require.NoError(t, err)
	defer client.Close()

	response, err := client.SystemOne(map[string]any{"goal": "g"}, map[string]any{"q": "is_diagnostic"}, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, attempts)
	assert.NotNil(t, response)

	// 400 → HTTPStatusError（终态不重试）
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "bad request body")
	}))
	defer server2.Close()
	client2, err := NewJevSystemOneClient(JevSystemOneClientConfig{
		APIKey: "k", EndpointPath: "/v1/systemone", APIBase: server2.URL, ModelName: "m",
	})
	require.NoError(t, err)
	defer client2.Close()
	_, err = client2.SystemOne(map[string]any{"goal": "g"}, map[string]any{"q": "x"}, nil)
	require.Error(t, err)
	var statusErr *HTTPStatusError
	require.True(t, errors.As(err, &statusErr), "400 应为 HTTPStatusError: %v", err)
	assert.Equal(t, http.StatusBadRequest, statusErr.StatusCode)
	assert.Contains(t, statusErr.Error(), "HTTP 400")

	// 响应非 JSON → InvalidResponseError
	server3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "not-json")
	}))
	defer server3.Close()
	client3, err := NewJevSystemOneClient(JevSystemOneClientConfig{
		APIKey: "k", EndpointPath: "/v1/systemone", APIBase: server3.URL, ModelName: "m",
	})
	require.NoError(t, err)
	defer client3.Close()
	_, err = client3.SystemOne(map[string]any{"goal": "g"}, map[string]any{"q": "x"}, nil)
	require.Error(t, err)
	var invalidErr *InvalidResponseError
	require.True(t, errors.As(err, &invalidErr), "非 JSON 应为 InvalidResponseError: %v", err)
}

// TestSystemOne_状态转换 convertState 深转换（client.py convert_state）。
func TestSystemOne_状态转换(t *testing.T) {
	converted := convertState(map[string]any{"a": json.Number("1"), "b": []any{"x"}})
	encoded, err := json.Marshal(converted)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"a":1`)
	assert.Equal(t, "x", convertState("x"))
}

// TestSystemOne_辅助函数 重试头解析与日志体裁剪（client.py 269-376）。
func TestSystemOne_辅助函数(t *testing.T) {
	header := http.Header{}
	header.Set("Retry-After", "3")
	seconds := retryAfterSeconds(header)
	require.NotNil(t, seconds)
	assert.InDelta(t, 3.0, *seconds, 1e-9)
	assert.Nil(t, retryAfterSeconds(http.Header{}))

	header.Set("Retry-After", "bogus")
	assert.Nil(t, retryAfterSeconds(header))

	assert.Equal(t, "http://base", trimSuffix("http://base/", "/"))
	assert.Equal(t, "abc", trimSuffix("abc", "/"))
	assert.Equal(t, "", loggableBodyOf(nil))
	assert.Equal(t, "", loggableBodyOfBody(nil))
	assert.True(t, validEndpointPath("/v1/systemone"))
	assert.False(t, validEndpointPath("../escape"))
}

var _ = context.Background()
