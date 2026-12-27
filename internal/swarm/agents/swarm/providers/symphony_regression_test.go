package providers

import (
	"testing"

	atschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema"
	railssymphony "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	buildctx "github.com/uapclaw/uapclaw-go/internal/swarm/agents/swarm/buildctx"
)

// TestSymphonyProvider_LeaderOnly 验证 leader 获得三工具与编排 rail，teammate 为空
// （Python: providers/tools.py:480-490,625-632；member_rails.py:274-284）。
func TestSymphonyProvider_LeaderOnly(t *testing.T) {
	cfg := map[string]any{"symphony": map[string]any{"enabled": true}}
	leader := &buildctx.SwarmBuildContext{BuildContext: &atschema.BuildContext{}}
	leader.Role = "leader"
	leader.Config = cfg
	tools := buildSymphonyTools(leader)
	if len(tools) != 3 {
		t.Fatalf("leader 应得三个 Symphony 工具，实际 %d", len(tools))
	}
	rail, err := buildSymphonyOrchestrationRail(nil, leader)
	if err != nil || rail == nil {
		t.Fatalf("leader 应构建编排 rail: rail=%v err=%v", rail, err)
	}
	if _, ok := rail.(*railssymphony.SymphonyOrchestrationRail); !ok {
		t.Fatalf("rail 类型应为 *SymphonyOrchestrationRail，实际 %T", rail)
	}

	teammate := &buildctx.SwarmBuildContext{BuildContext: &atschema.BuildContext{}}
	teammate.Role = "teammate"
	teammate.Config = cfg
	if got := buildSymphonyTools(teammate); len(got) != 0 {
		t.Fatalf("teammate 不应获得 Symphony 工具，实际 %d", len(got))
	}
	if r, err := buildSymphonyOrchestrationRail(nil, teammate); err != nil || r != nil {
		t.Fatalf("teammate 不应获得编排 rail: rail=%v err=%v", r, err)
	}
}
