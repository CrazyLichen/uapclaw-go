package adapter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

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
	rail := d.buildMetisContextEvolveRail(map[string]any{
		"react": map[string]any{"evolution": map[string]any{"metis": map[string]any{
			"enabled": true, "persist_dir": persistDir, "user_id": "adapter_u1",
		}}},
	})
	require.NotNil(t, rail)
	assert.Equal(t, "adapter_u1", rail.ScopeID())
	// 同 scope/配置再次构建复用同一 rail（进程级单写者）
	rail2 := d.buildMetisContextEvolveRail(map[string]any{
		"react": map[string]any{"evolution": map[string]any{"metis": map[string]any{
			"enabled": true, "persist_dir": persistDir, "user_id": "adapter_u1",
		}}},
	})
	assert.Same(t, rail, rail2)
	metisRailCacheMu.Lock()
	for k, r := range metisRailCache {
		if r == rail {
			delete(metisRailCache, k)
		}
	}
	metisRailCacheMu.Unlock()
	rail.Close()
}
