package evolution

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── TrajectoryRail 测试 ────────────────────────────

func TestNewTrajectoryRail_默认值(t *testing.T) {
	rail := NewTrajectoryRail()
	assert.NotNil(t, rail)
	assert.Equal(t, 10, rail.Priority())
	assert.NotNil(t, rail.TrajectoryStore())
}

func TestNewTrajectoryRail_带选项(t *testing.T) {
	store := trajectory.NewInMemoryTrajectoryStore()
	rail := NewTrajectoryRail(WithTrajectoryStore(store))
	assert.Equal(t, store, rail.TrajectoryStore())
}

func TestTrajectoryRail_收集轨迹(t *testing.T) {
	rail := NewTrajectoryRail()

	// before_invoke 初始化 builder
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-traj"})
	err := rail.BeforeInvoke(context.Background(), cbc)
	require.NoError(t, err)

	// 记录 LLM 步骤（推送 + drain 合并，等价 AfterModelCall 全链；22.8 采集面回收）
	modelInputs := &agentinterfaces.ModelCallInputs{
		Messages: []llmschema.BaseMessage{llmschema.NewUserMessage("hi")},
		Response: llmschema.NewAssistantMessage("hello"),
	}
	cbcModel := &agentinterfaces.AgentCallbackContext{}
	cbcModel.SetInputs(modelInputs)
	err = rail.AfterModelCall(context.Background(), cbcModel)
	require.NoError(t, err)
	pushTestSpan(t, rail.EvolutionRail, "chat m", map[string]string{"gen_ai.operation.name": "chat"})
	_, _, issues, derr := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, derr)
	assert.Nil(t, issues)

	// 验证窗口投影含 span
	traj, terr := rail.projectScopeWindow(rail.currentCapture)
	require.NoError(t, terr)
	assert.NotNil(t, traj)
	assert.Len(t, trajectory.IterSpans(traj), 1)
}

func TestTrajectoryRail_RunEvolution不执行任何操作(t *testing.T) {
	rail := NewTrajectoryRail()
	// TrajectoryRail 使用 noOpExtension，RunEvolution 不做任何事
	err := rail.ext.RunEvolution(context.Background(), nil, nil)
	assert.NoError(t, err)
}
