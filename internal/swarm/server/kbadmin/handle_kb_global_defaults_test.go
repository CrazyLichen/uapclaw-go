package kbadmin

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestHandleKBRequest_GlobalDefaults kb.global.defaults 返回全局 embed/rerank 默认
// （31.5a 拍板 9：创建向导回显全局默认，留空=跟随全局）
func TestHandleKBRequest_GlobalDefaults(t *testing.T) {
	d := newTestDomain(t)
	resp := HandleKBRequest(d, &schema.AgentRequest{ReqMethod: schema.ReqMethodKBGlobalDefaults})
	require.True(t, resp.OK)
	require.NotNil(t, resp.Payload)

	// 两段都存在（CI 无 env 注入时值为空——回显空 = 跟随全局，形态成立即可）
	require.Contains(t, resp.Payload, "embed")
	require.Contains(t, resp.Payload, "rerank")
	embed := resp.Payload["embed"].(map[string]any)
	require.Contains(t, embed, "api_key")
	require.Contains(t, embed, "base_url")
	require.Contains(t, embed, "model")
	rerank := resp.Payload["rerank"].(map[string]any)
	require.Contains(t, rerank, "api_key")
	require.Contains(t, rerank, "base_url")
	require.Contains(t, rerank, "model")
}
