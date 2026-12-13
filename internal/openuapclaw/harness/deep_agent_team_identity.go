package harness

import (
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
)

// deep_agent_team_identity.go 团队成员观测身份（22.3 W3）。
// 类型本体在 hinterfaces（避免 interfaces ← harness 循环依赖），此处为别名；
// 注入面（SetTeamIdentity 构造期调用）与访问器归 harness。
// Python: 身份长在 agent 对象属性上（agent.role / agent.team_name / member_name /
// agent.turn）；Go 收进显式结构构造期注入，nil = 单 agent（spec 偏差 D-2）。

// ──────────────────────────── 结构体 ────────────────────────────

// TeamIdentity 团队成员观测身份（本体定义见 hinterfaces.TeamIdentity）。
type TeamIdentity = hinterfaces.TeamIdentity

// ──────────────────────────── 导出函数 ────────────────────────────

// SetTeamIdentity 注入团队身份（TeamAgent spawn 成员路径构造期调用）。
func (d *DeepAgent) SetTeamIdentity(ti *TeamIdentity) {
	d.teamIdentity = ti
}

// TeamIdentity 返回团队身份；nil 表示单 agent。
func (d *DeepAgent) TeamIdentity() *TeamIdentity {
	return d.teamIdentity
}
