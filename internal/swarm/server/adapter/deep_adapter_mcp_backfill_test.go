package adapter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
)

// TestChatModelName_提取 chat.send params 的 model_name 字段。
func TestChatModelName_提取(t *testing.T) {
	assert.Equal(t, "mdl-a", ChatModelName(map[string]any{"model_name": "mdl-a"}))
	assert.Equal(t, "", ChatModelName(map[string]any{}))
	assert.Equal(t, "", ChatModelName(nil))
	assert.Equal(t, "", ChatModelName(map[string]any{"model_name": 123}))
}

// TestNameSetsEqual_集合语义 边界：nil vs 空集合相等（Python set() 等价）。
func TestNameSetsEqual_集合语义(t *testing.T) {
	assert.True(t, nameSetsEqual(nil, map[string]bool{}))
	assert.True(t, nameSetsEqual(map[string]bool{"a": true}, map[string]bool{"a": true}))
	assert.False(t, nameSetsEqual(map[string]bool{"a": true}, map[string]bool{}))
	assert.False(t, nameSetsEqual(map[string]bool{"a": true}, map[string]bool{"b": true}))
}

// TestSkillRetrievalProfileMatches_判据 对齐 Python :7068-7093：requested 空
// 恒真；解析命中比 actual model_name 与 context window；解析失败仅当无冻结
// 上下文模型才一致。
func TestSkillRetrievalProfileMatches_判据(t *testing.T) {
	d := &DeepAdapter{}

	// requested 空 → 恒真
	assert.True(t, d.skillRetrievalModelProfileMatches(""))

	// 无缓存解析失败 + child 无冻结上下文模型 → 一致
	assert.True(t, d.skillRetrievalModelProfileMatches("mdl-x"))

	// 无缓存解析失败 + child 有冻结上下文模型 → 不一致（需重建）
	d.skillRetrievalContextModelName = "frozen-model"
	assert.False(t, d.skillRetrievalModelProfileMatches("mdl-x"))

	// 命中缓存：actual model_name 与冻结一致 + context window 一致 → true
	d.modelCache = map[string]*llm.Model{
		"mdl-a": {ModelConfig: &llmschema.ModelRequestConfig{ModelName: "frozen-model"}},
	}
	settings := swarmtools.BuildModelDiscoverySettings(d.configBaseSnapshot(), "mdl-a",
		d.modelCache["mdl-a"].ModelConfig, nil)
	d.skillRetrievalContextWindowTokens = settings.ContextWindowTokens
	assert.True(t, d.skillRetrievalModelProfileMatches("mdl-a"))

	// context window 漂移 → false
	d.skillRetrievalContextWindowTokens = settings.ContextWindowTokens + 1
	assert.False(t, d.skillRetrievalModelProfileMatches("mdl-a"))
}

// TestStartMcpPrewarm_守卫 非本批链路的守卫语义：非 web 渠道 / 会话级 /
// 已在跑三个分支都不重复起任务。
func TestStartMcpPrewarm_守卫(t *testing.T) {
	d := &DeepAdapter{}

	// 非 web 渠道：no-op，不置 running
	d.StartMcpPrewarm()
	require.False(t, d.mcpPrewarmRunning)

	// 会话级：no-op
	d.channelID = "web"
	d.isSessionScoped = true
	d.StartMcpPrewarm()
	require.False(t, d.mcpPrewarmRunning)
}
