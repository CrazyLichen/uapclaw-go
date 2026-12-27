package web

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestHooksList_返回真实摘要 回归（M-04 剩余）：
// hooks.list 曾是 stub（恒返回 {"hooks": []}），现应按 Python 契约返回
// {events, disable_all_hooks, source}。
func TestHooksList_返回真实摘要(t *testing.T) {
	orig := hooksListPayload
	defer func() { hooksListPayload = orig }()
	hooksListPayload = func() (map[string]any, error) {
		return map[string]any{
			"events":            []map[string]any{{"event": "PreToolUse", "count": 1}},
			"disable_all_hooks": false,
			"source":            "config.yaml",
		}, nil
	}

	payload, err := callHandler(hooksList(newTestChannel()), nil, "")
	require.NoError(t, err)
	require.Contains(t, payload, "events")
	require.Contains(t, payload, "disable_all_hooks")
	require.Equal(t, "config.yaml", payload["source"])
}

// TestDefaultHooksListPayload_键完整 默认实现在无 config 时也应返回三个键。
func TestDefaultHooksListPayload_键完整(t *testing.T) {
	payload, err := defaultHooksListPayload()
	require.NoError(t, err)
	require.Contains(t, payload, "events")
	require.Contains(t, payload, "disable_all_hooks")
	require.Equal(t, "config.yaml", payload["source"])
}
