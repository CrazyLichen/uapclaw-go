package harness

import (
	"context"
	"testing"

	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
)

// TestCreateDeepAgent_ParallelToolCalls透传 验证 parallel_tool_calls=false 透传到 DeepAgentConfig 与内层 ReAct 配置。
func TestCreateDeepAgent_ParallelToolCalls透传(t *testing.T) {
	disabled := false
	agent, err := CreateDeepAgent(context.Background(), hconfig.CreateDeepAgentParams{
		ParallelToolCalls: &disabled,
	})
	if err != nil {
		t.Fatalf("CreateDeepAgent: %v", err)
	}
	deepCfg := agent.DeepConfig()
	if deepCfg == nil || deepCfg.ParallelToolCalls == nil || *deepCfg.ParallelToolCalls {
		t.Fatalf("DeepAgentConfig.ParallelToolCalls 未透传: %+v", deepCfg)
	}
	if ra := agent.ReactAgent(); ra != nil {
		cfg, ok := ra.Config().(interface{ ParallelToolCallsOrDefault() bool })
		if !ok || cfg.ParallelToolCallsOrDefault() {
			t.Fatalf("ReActAgentConfig 透传失败: %+v", ra.Config())
		}
	}
}
