package interfaces

// team_identity.go 团队成员观测身份承载（22.3 W3）。
// Python: 身份长在 agent 对象属性上（agent.role / agent.team_name / member_name /
// agent.turn，见 agent_teams/observability/rail.py 与 jiuwenswarm agent_observability.py）；
// Go 收进显式结构构造期注入，nil = 单 agent（spec 偏差 D-2）。
// 类型放在 interfaces 包以避免 interfaces ← harness 循环依赖；harness 侧为类型别名。

// ──────────────────────────── 结构体 ────────────────────────────

// TeamIdentity 团队成员观测身份。
type TeamIdentity struct {
	// Role 团队角色串值（leader / member，TeamRole 的串形态）。
	Role string
	// TeamName 所属团队名。
	TeamName string
	// MemberName 成员名。
	MemberName string
	// TurnProvider 取宿主侧当前轮次（25.1e NativeHarness.ActiveRound → MemberTurn，
	// 对齐 Python agent.turn 的 openjiuwen.turn.id/number 属性源）。
	TurnProvider func() (turnID string, turnNumber int)
}
