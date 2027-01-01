package team

import "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/experts"

// ──────────────────────────── 导出函数 ────────────────────────────

// ConfigureAgentTeamsHome 配置 Team 运行期依赖（专家目录等）。
// Python: jiuwenswarm/agents/harness/team/bootstrap.py:configure_agent_teams_home
//
// Go 侧默认运行期 home 已经是 workspace.WorkspaceDir()（agent_teams.GetHome
// 与路径解析均以它为根），无需像 Python 那样再调 configure_openjiuwen_home；
// Python 的 expert_org / summary_org adapter installer 归属组织域，Go 侧
// ⤴️ 25.9 尚未移植，此处只安装本机已安装专家目录，让 Team leader 拿到
// view_experts / view_expert_groups / spawn_expert 三件专家工具。
func ConfigureAgentTeamsHome() {
	experts.InstallExpertCatalog()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// init 对齐 Python team_manager.py 模块导入期调用 configure_agent_teams_home()：
// 进程启动即安装专家目录，Team leader 装配时经 GetProcessExpertCatalog 消费。
func init() {
	ConfigureAgentTeamsHome()
}
