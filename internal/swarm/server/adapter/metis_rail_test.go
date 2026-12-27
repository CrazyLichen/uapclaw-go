package adapter

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func metisTestConfig(persistDir, userID string) map[string]any {
	return map[string]any{
		"react": map[string]any{"evolution": map[string]any{"metis": map[string]any{
			"enabled": true, "persist_dir": persistDir, "user_id": userID,
		}}},
	}
}

func metisTestModel(apiBase, apiKey string) *llm.Model {
	return &llm.Model{
		ClientConfig: &llmschema.ModelClientConfig{
			ClientProvider: "OpenAI",
			APIKey:         apiKey,
			APIBase:        apiBase,
		},
		ModelConfig: &llmschema.ModelRequestConfig{ModelName: "m"},
	}
}

func TestBuildMetisContextEvolveRail_默认关闭(t *testing.T) {
	d := &DeepAdapter{model: &llm.Model{}, defaultModelName: "m"}
	assert.Nil(t, d.buildMetisContextEvolveRail(nil))
	assert.Nil(t, d.buildMetisContextEvolveRail(map[string]any{
		"react": map[string]any{"evolution": map[string]any{"metis": map[string]any{"enabled": false}}},
	}))
}

func TestBuildMetisContextEvolveRail_启用构建(t *testing.T) {
	d := &DeepAdapter{model: &llm.Model{}, defaultModelName: "m"}
	persistDir := t.TempDir()
	cfg := metisTestConfig(persistDir, "adapter_u1")
	rail := d.buildMetisContextEvolveRail(cfg)
	require.NotNil(t, rail)
	assert.Equal(t, "adapter_u1", rail.ScopeID())
	t.Cleanup(d.releaseMetisContextEvolveRail)
	// 同 adapter/同 scope/配置再次构建复用同一 rail（幂等，不重复加引用）
	rail2 := d.buildMetisContextEvolveRail(cfg)
	assert.Same(t, rail, rail2)
}

func TestMetisRailCacheKey_模型配置指纹固定短长度且不含原值(t *testing.T) {
	settings := config.MetisEvolutionConfig(metisTestConfig("/tmp/mem", "u1"))
	m1 := metisTestModel("https://api.example.com/v1", "secret-key-1")
	m1.ClientConfig.ClientID = "client-id-1"
	m2 := metisTestModel("https://api.example.com/v2", "secret-key-2")
	m2.ClientConfig.ClientID = "client-id-2"
	k1 := metisRailCacheKeyFor(settings, "m", m1)
	k2 := metisRailCacheKeyFor(settings, "m", m2)
	assert.NotEqual(t, k1, k2)
	assert.Len(t, k1.modelFingerprint, 32)
	dumped := fmt.Sprintf("%+v", k1)
	assert.NotContains(t, dumped, "secret-key-1")
	assert.NotContains(t, dumped, "api.example.com")

	// ClientID 是每实例自动生成的注册 UUID，剔除后同配置应得到相同指纹。
	sameCfg := metisTestModel("https://api.example.com/v1", "secret-key-1")
	sameCfg.ClientConfig.ClientID = "another-client-id"
	k3 := metisRailCacheKeyFor(settings, "m", sameCfg)
	assert.Equal(t, k1, k3)
}

func TestBuildMetisContextEvolveRail_引用计数与Cleanup关闭清理(t *testing.T) {
	persistDir := t.TempDir()
	cfg := metisTestConfig(persistDir, "adapter_ref_u1")
	model := metisTestModel("https://api.example.com/v1", "k1")
	d1 := &DeepAdapter{model: model, defaultModelName: "m"}
	d2 := &DeepAdapter{model: model, defaultModelName: "m"}
	t.Cleanup(func() {
		d1.releaseMetisContextEvolveRail()
		d2.releaseMetisContextEvolveRail()
	})
	rail1 := d1.buildMetisContextEvolveRail(cfg)
	rail2 := d2.buildMetisContextEvolveRail(cfg)
	require.NotNil(t, rail1)
	require.NotNil(t, rail2)
	assert.Same(t, rail1, rail2)

	key := metisRailCacheKeyFor(config.MetisEvolutionConfig(cfg), "m", model)
	cacheRefs := func() int {
		metisRailCacheMu.Lock()
		defer metisRailCacheMu.Unlock()
		if entry := metisRailCache[key]; entry != nil {
			return entry.refs
		}
		return 0
	}
	assert.Equal(t, 2, cacheRefs())

	// 释放一个持有者后仍缓存，另一个适配器继续复用。
	require.NoError(t, d1.Cleanup())
	assert.Equal(t, 1, cacheRefs())
	assert.Nil(t, d1.metisContextEvolveRail)
	assert.Same(t, rail1, d2.metisContextEvolveRail)

	// 最后一个持有者 Cleanup 后移除缓存并 Close（单写者槽位释放，可重建新 rail）。
	require.NoError(t, d2.Cleanup())
	metisRailCacheMu.Lock()
	_, exists := metisRailCache[key]
	metisRailCacheMu.Unlock()
	assert.False(t, exists)

	d3 := &DeepAdapter{model: model, defaultModelName: "m"}
	t.Cleanup(d3.releaseMetisContextEvolveRail)
	rail3 := d3.buildMetisContextEvolveRail(cfg)
	require.NotNil(t, rail3)
	assert.NotSame(t, rail1, rail3)
}
