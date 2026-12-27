package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestIsStatelessMethodRequest_前缀命中 对齐 Python service.py:4307 前缀集合。
func TestIsStatelessMethodRequest_前缀命中(t *testing.T) {
	stateless := []schema.ReqMethod{
		schema.ReqMethodSkillsGraphStatus,
		schema.ReqMethodSkillsExperienceRequest,
		schema.ReqMethodSkilldevStatus,
		schema.ReqMethodPluginsList,
		schema.ReqMethodSymphonyGraphStatus,
	}
	for _, method := range stateless {
		req := &schema.AgentRequest{ReqMethod: method}
		require.True(t, isStatelessMethodRequest(req), string(method))
	}
	for _, method := range []schema.ReqMethod{schema.ReqMethodChatSend, schema.ReqMethodSessionList, ""} {
		req := &schema.AgentRequest{ReqMethod: method}
		require.False(t, isStatelessMethodRequest(req), string(method))
	}
}

// TestAgentRuntimeInvoke_Stateless跳过Prepare且不改写params 验证 16.11a 控制面
// 走无状态分支：不调用 Prepare、不改写 mode/work_mode、不跑 plan 前后钩子。
func TestAgentRuntimeInvoke_Stateless跳过Prepare且不改写params(t *testing.T) {
	agent := &fakePlanAgent{}
	factoryCalls := 0
	prepareCalled := false
	rt := NewAgentRuntime(AgentRuntimeDeps{
		Prepare: func(_ context.Context, _ *schema.AgentRequest, _ string, _ map[string]any, _ string) (string, string, ChatAgentPort, error) {
			prepareCalled = true
			return "agent", "", agent, nil
		},
		NewStatelessAgent: func() ChatAgentPort {
			factoryCalls++
			return agent
		},
		OnControlEvent: func(*RuntimeEvent) {},
	})
	req := &schema.AgentRequest{
		RequestID: "req-stateless", ChannelID: "web",
		ReqMethod: schema.ReqMethodSkillsExperienceRequest,
		Params:    json.RawMessage(`{"recipe_id":"recipe-1","recipe_version":1}`),
	}
	events, err := rt.Invoke(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.False(t, prepareCalled, "stateless 不得走 prepareTurn")
	require.Equal(t, []string{"execute"}, agent.calls, "stateless 不跑 plan 钩子")
	require.Equal(t, 1, factoryCalls)

	var params map[string]any
	require.NoError(t, json.Unmarshal(req.Params, &params))
	require.NotContains(t, params, "mode")
	require.NotContains(t, params, "work_mode")
	require.Equal(t, "recipe-1", params["recipe_id"])
}
