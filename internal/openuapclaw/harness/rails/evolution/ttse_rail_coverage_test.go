package evolution

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

func TestTTSERailCallbacksAndHelpersCoverage(t *testing.T) {
	rail, _, agent, dir := newTTSETestFixture(t, &ttseFakeDetector{})
	rail.store.AddFact("fact one")
	require.NoError(t, rail.Init(context.Background(), agent))

	// GetCallbacks 闭包调用
	callbacks := rail.GetCallbacks()
	cbc := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, &fakeSessionFacade{sessionID: "s-cov"})
	require.NoError(t, callbacks[agentinterfaces.CallbackBeforeModelCall](context.Background(), cbc))
	require.NotNil(t, agent.attachments.Find("s-cov", ttseCatalogSection, "ttse_rail"))
	// BeforeModelCall 无 session 分支
	cbcNoSession := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbcNoSession))
	// closing 分支
	rail.BeginClose()
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	rail.mu.Lock()
	rail.closing = false
	rail.mu.Unlock()

	// builderFromContext nil cbc 回退到已存 agent；清空 agent 后再验 nil 分支
	assert.NotNil(t, rail.builderFromContext(nil))
	rail.mu.Lock()
	rail.agent = nil
	rail.attachmentManager = nil
	rail.mu.Unlock()
	assert.Nil(t, rail.builderFromContext(nil))
	assert.Nil(t, rail.builderForAgent(nil))

	// Init nil agent / Uninit nil
	rail2, _, _, _ := newTTSETestFixture(t, nil)
	require.NoError(t, rail2.Init(context.Background(), nil))
	require.NoError(t, rail2.Uninit(nil))
	// sync/drop agent nil & ability manager nil
	rail2.syncConsultTool(nil)
	rail2.dropConsultTool(nil)
	rail2.syncConsultTool(&ttseFakeAgent{})
	rail2.dropConsultTool(&ttseFakeAgent{})
	rail2.SyncInjectMode()
	rail2.ApplyRuntimeConfig(TTSERuntimeConfig{StorePath: rail2.Config().StorePath + ".x", EvolveEnabled: true, InjectEnabled: false})
	// ClearCatalog manager nil
	require.NoError(t, rail2.ClearCatalog(context.Background(), nil))

	// minimal capability source branches
	src := &agentToolCapabilitySource{}
	items, err := src.ToolInfos(context.Background())
	require.NoError(t, err)
	assert.Empty(t, items)
	skills, err := src.Skills(context.Background())
	require.NoError(t, err)
	assert.Empty(t, skills)
	src2 := &agentToolCapabilitySource{agent: agent}
	// Add real card for ToolInfos mapping
	card := toolCardForCoverage()
	agent.abilities.Add(card)
	items, err = src2.ToolInfos(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, items)

	// Background run detection branches
	assert.False(t, isTTSEBackgroundRun(nil))
	assert.True(t, isTTSEBackgroundRun(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		ConversationID: "heartbeat", Extra: map[string]any{"run_kind": "cron"},
	}, nil)))
	assert.True(t, isTTSEBackgroundRun(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		ConversationID: "cron",
	}, nil)))
	cbcExtra := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	cbcExtra.SetExtra("run_kind", "heartbeat")
	assert.True(t, isTTSEBackgroundRun(cbcExtra))
	assert.True(t, isHeartbeatOrCronConversation("heartbeat:abc"))
	assert.True(t, isHeartbeatOrCronConversation("cron_x"))
	assert.False(t, isHeartbeatOrCronConversation("normal"))
	assert.False(t, isHeartbeatOrCronConversation(""))

	// Extract query branches
	assert.Equal(t, "", rail.extractQuery(nil))
	assert.Equal(t, "q-plain", rail.extractQuery(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q-plain"),
	}, nil)))
	assert.Equal(t, "q-ret", rail.extractQuery(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		Extra: map[string]any{"retrieval_query": "q-ret"},
	}, nil)))
	assert.Equal(t, "msg-q", rail.extractQuery(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		Extra: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "msg-q"}}},
	}, nil)))
	assert.Equal(t, "res-q", rail.extractQuery(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		Result: map[string]any{"query": "res-q"},
	}, nil)))
	cbcQ := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	cbcQ.SetExtra("retrieval_query", "extra-q")
	assert.Equal(t, "extra-q", rail.extractQuery(cbcQ))
	assert.Equal(t, "last-user", lastUserText([]map[string]any{
		{"role": "assistant", "content": "a"},
		{"role": "user", "content": "last-user"},
	}))
	assert.Equal(t, "", lastUserText(nil))

	// inputs helpers
	assert.Equal(t, "", rail.inputsTaskID(nil))
	assert.Equal(t, "", rail.inputsTaskID(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)))
	cbcT := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	cbcT.SetExtra("task_id", "t-extra")
	assert.Equal(t, "t-extra", rail.inputsTaskID(cbcT))
	assert.Nil(t, rail.inputsDimScores(nil))
	assert.Nil(t, rail.inputsDimScores(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)))
	cbcD := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	cbcD.SetExtra("ttse_dim_scores", map[string]any{"a": 1.0})
	assert.NotNil(t, rail.inputsDimScores(cbcD))
	assert.Nil(t, rail.inputsExplicitScore(nil))
	assert.Nil(t, rail.inputsExplicitScore(agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)))
	cbcS := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	cbcS.SetExtra("ttse_score", 0.7)
	sc := rail.inputsExplicitScore(cbcS)
	require.NotNil(t, sc)
	assert.InDelta(t, 0.7, *sc, 1e-9)

	// deep copy/anyToString/toFloat
	orig := map[string]any{"a": []any{map[string]any{"x": 1}, []string{"s"}}, "b": []map[string]any{{"y": 2}}}
	copied := deepCopyMapValue(orig)
	assert.NotNil(t, copied)
	assert.Len(t, deepCopyMessages([]map[string]any{{"role": "user"}}), 1)
	assert.Equal(t, "", anyToString(nil))
	assert.Equal(t, "bytes", anyToString([]byte("bytes")))
	assert.Equal(t, "123", anyToString(123))
	assert.Nil(t, toFloatPtrAny(nil))
	_, okJSON := toFloatPtr(json.Number("0.5"))
	assert.True(t, okJSON)
	_, okBad := toFloatPtr("bad")
	assert.False(t, okBad)
	assert.Equal(t, "", truncateRunesText("hello", 0))
	assert.Equal(t, "he", truncateRunesText("hello", 2))
	assert.Equal(t, "hello", truncateRunesText("hello", 10))
	_ = dir
}

func toFloatPtrAny(v any) *float64 {
	if p, ok := toFloatPtr(v); ok {
		return p
	}
	return nil
}

// toolCardForCoverage 仅测试用来构造能力卡（用公开 tool 包构造）。
func toolCardForCoverage() *tool.ToolCard {
	return tool.NewToolCardWithID("cov-card", "cov-tool", "coverage desc", nil, nil)
}
