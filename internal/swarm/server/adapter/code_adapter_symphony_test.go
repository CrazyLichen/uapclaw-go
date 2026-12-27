package adapter

import (
	"testing"

	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
)

// TestCodePlanAllowedTools_对齐Python24项 验证完整移植 _CODE_PLAN_ALLOWED_TOOLS。
func TestCodePlanAllowedTools_对齐Python24项(t *testing.T) {
	if len(codePlanAllowedTools) != 24 {
		t.Fatalf("codePlanAllowedTools 应 24 项，实际 %d", len(codePlanAllowedTools))
	}
	want := map[string]bool{
		"enter_plan_mode": true, "exit_plan_mode": true, "ask_user": true,
		"request_a4p_intent_authorization": true, "task_tool": true,
		"subagent_spawn": true, "subagent_wait": true, "subagent_list": true,
		"subagent_send_input": true, "subagent_close": true, "subagent_resume": true,
		"read_file": true, "pcs_search": true, "grep": true, "list_files": true,
		"glob": true, "bash": true, "write_file": true, "edit_file": true,
		"tool_search": true, "tool_call": true,
		"symphony_read_graph": true, "symphony_refresh_graph": true, "symphony_compose_graph": true,
	}
	seen := map[string]bool{}
	for _, name := range codePlanAllowedTools {
		if !want[name] {
			t.Fatalf("未知白名单项 %q", name)
		}
		if seen[name] {
			t.Fatalf("白名单重复项 %q", name)
		}
		seen[name] = true
	}
	for name := range want {
		if !seen[name] {
			t.Fatalf("白名单缺少 %q", name)
		}
	}
}

// TestBuildCodeAgentRails_含Symphony编排rail 验证固定 rails 包含编排 rail。
func TestBuildCodeAgentRails_含Symphony编排rail(t *testing.T) {
	c := NewCodeAdapter()
	rails := c.buildCodeAgentRails(map[string]any{}, map[string]any{})
	found := false
	for _, r := range rails {
		if _, ok := r.(*symphonyrails.SymphonyOrchestrationRail); ok {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("CodeAdapter 固定 rails 缺少 SymphonyOrchestrationRail")
	}
}
