package kbadmin

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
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

// TestHandleKBRequest_GlobalDefaults_env兜底 config.yaml embed 段解析为空时
// 用 EMBED_MODEL/EMBED_API_BASE/EMBED_API_KEY 环境变量兜底（30.9c 反馈④：
// 部署以 env 注入为常态；GetGlobalEmbedFromEnv 此前为死代码，接通后补测试）
func TestHandleKBRequest_GlobalDefaults_env兜底(t *testing.T) {
	// 隔离机器全局 config.yaml（部署机 embed 段常有值，会让 env 兜底分支
	// 永远走不到）：数据目录指向空 TempDir + ResetCache，config.yaml 不存在
	// → GetGlobalEmbed 空 → 走 env 兜底
	t.Setenv("UAPCLAW_DATA_DIR", t.TempDir())
	path.ResetCache()
	t.Cleanup(func() {
		path.ResetCache()
	})
	t.Setenv("EMBED_MODEL", "bge-m3")
	t.Setenv("EMBED_API_BASE", "https://env.example/v1")
	t.Setenv("EMBED_API_KEY", "env-key")
	d := newTestDomain(t)
	resp := HandleKBRequest(d, &schema.AgentRequest{ReqMethod: schema.ReqMethodKBGlobalDefaults})
	require.True(t, resp.OK)
	embed := resp.Payload["embed"].(map[string]any)
	require.Equal(t, "bge-m3", embed["model"])
	require.Equal(t, "https://env.example/v1", embed["base_url"])
	require.Equal(t, "env-key", embed["api_key"])
}
