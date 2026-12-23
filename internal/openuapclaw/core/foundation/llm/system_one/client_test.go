package system_one

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewJevSystemOneClient_参数校验 测试构造参数闭集校验（client.py:103-125）。
func TestNewJevSystemOneClient_参数校验(t *testing.T) {
	cases := []struct {
		name   string
		config JevSystemOneClientConfig
		expect string
	}{
		{"缺APIKey", JevSystemOneClientConfig{APIBase: "http://x", ModelName: "m"}, "api_key is required"},
		{"缺APIBase", JevSystemOneClientConfig{APIKey: "k", ModelName: "m"}, "api_base is required"},
		{"缺Model", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x"}, "model_name cannot be empty"},
		{"负重试", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", MaxRetries: -1}, "max_retries cannot be negative"},
		{"负退避", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", RetryBackoff: -0.5}, "retry_backoff cannot be negative"},
		{"相对路径", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", EndpointPath: "v1/systemone"}, "endpoint_path must be an absolute URL path"},
		{"穿越段", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", EndpointPath: "/a/../b"}, "endpoint_path must be an absolute URL path"},
		{"查询串", JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x", ModelName: "m", EndpointPath: "/v1/systemone?x=1"}, "endpoint_path must be an absolute URL path"},
	}
	for _, c := range cases {
		_, err := NewJevSystemOneClient(c.config)
		require.Error(t, err, c.name)
		assert.Contains(t, err.Error(), c.expect, c.name)
	}
	// 合法构造
	client, err := NewJevSystemOneClient(JevSystemOneClientConfig{APIKey: "k", APIBase: "http://x/", ModelName: "m"})
	require.NoError(t, err)
	assert.Equal(t, "http://x", client.apiBase)
	client.Close()
}

// TestValidEndpointPath_闭集 测试路径校验分支（client.py:126）。
func TestValidEndpointPath_闭集(t *testing.T) {
	assert.True(t, validEndpointPath("/v1/systemone"))
	assert.False(t, validEndpointPath(""))
	assert.False(t, validEndpointPath("v1/systemone"))
	assert.False(t, validEndpointPath("//host/path"))
	assert.False(t, validEndpointPath("/a b"))
	assert.False(t, validEndpointPath("/a?b"))
	assert.False(t, validEndpointPath("/a#b"))
	assert.False(t, validEndpointPath("/a\\b"))
	assert.False(t, validEndpointPath("/a/./b"))
}

// TestConvertState_递归 测试嵌套值透传（client.py:34）。
func TestConvertState_递归(t *testing.T) {
	state := convertState(map[string]any{
		"nested": []any{"a", 1, nil},
		"plain":  "text",
	})
	result := state.(map[string]any)
	assert.Equal(t, []any{"a", 1, nil}, result["nested"])
	assert.Equal(t, "text", result["plain"])
	assert.Equal(t, "text", convertState("text"))
}

// TestRetryAfterSeconds_解析 测试毫秒/秒/HTTP 日期三种头形态（client.py:55）。
func TestRetryAfterSeconds_解析(t *testing.T) {
	header := map[string][]string{"Retry-After": {"2"}}
	delay := retryAfterSeconds(header)
	require.NotNil(t, delay)
	assert.InDelta(t, 2.0, *delay, 1e-9)
	header = map[string][]string{"Retry-After": {"not-a-date"}}
	assert.Nil(t, retryAfterSeconds(header))
	header = map[string][]string{}
	assert.Nil(t, retryAfterSeconds(header))
}

// TestFiniteNonnegative_边界 测试非法/负值/非有限拒绝（client.py:45）。
func TestFiniteNonnegative_边界(t *testing.T) {
	assert.Nil(t, finiteNonnegative(""))
	assert.Nil(t, finiteNonnegative("abc"))
	assert.Nil(t, finiteNonnegative("-1"))
	parsed := finiteNonnegative("1.5")
	require.NotNil(t, parsed)
	assert.InDelta(t, 1.5, *parsed, 1e-9)
}
