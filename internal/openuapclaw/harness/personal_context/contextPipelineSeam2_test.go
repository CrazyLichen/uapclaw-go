package personal_context

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAgentReclusterHooks_真实闭包绑定 验证缝2 已替换为真实 plan/apply，不再返回桩错误。
func TestAgentReclusterHooks_真实闭包绑定(t *testing.T) {
	sandbox := t.TempDir()
	writeReclusterFixture(t, filepath.Join(sandbox, "context"), map[string]string{
		"description.md":   "# root\n",
		"A/description.md": "# A\n",
		"A/p1.md":          "# 零信任网关\n\n证书轮换。\n",
		"A/p2.md":          "# 证书轮换\n\n零信任网关证书。\n",
		"A/p3.md":          "# 烹饪\n\n菜谱步骤。\n",
	})
	service := &ContextPipelineService{
		sourceMetaRoot: filepath.Join(sandbox, "workspace", "source-meta"),
		config: &PersonalContextConfig{
			MaxPagesPerDirectory:          20,
			MaxSubdirectoriesPerDirectory: 20,
		},
	}
	plan, apply := service.agentReclusterHooks(sandbox, map[string]string{})
	require.NotNil(t, plan)
	require.NotNil(t, apply)
	res, err := plan(context.Background(), []string{"A"}, []string{"零信任网关"})
	require.NoError(t, err)
	mapping, ok := res["mapping"].(map[string]string)
	require.True(t, ok)
	require.NotEmpty(t, mapping, "真实 plan 应产出 mapping（不再是 154004 桩）")
	changed, err := apply(context.Background(), mapping, []string{"A"})
	require.NoError(t, err)
	require.NotEmpty(t, changed)
}
