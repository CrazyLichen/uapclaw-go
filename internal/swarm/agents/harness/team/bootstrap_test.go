package team

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/experts"
)

// TestConfigureAgentTeamsHome_安装专家目录 验证 Team 引导会注入进程级专家目录，
// 使 leader 装配时拿到 view_experts / view_expert_groups / spawn_expert 三件工具。
// Python: bootstrap.py:configure_agent_teams_home -> install_expert_catalog。
func TestConfigureAgentTeamsHome_安装专家目录(t *testing.T) {
	previous := experts.GetProcessExpertCatalog()
	t.Cleanup(func() { experts.SetProcessExpertCatalog(previous) })
	experts.SetProcessExpertCatalog(nil)

	ConfigureAgentTeamsHome()

	if experts.GetProcessExpertCatalog() == nil {
		t.Fatal("ConfigureAgentTeamsHome 后应安装进程级专家目录")
	}
}
