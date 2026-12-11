//go:build integration

package adapter_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
	coreevolution "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/skills"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RailRegistrationSuite 覆盖演进/创建 rail 的注册生命周期：
// 冷启动、计划模式消息、热重载、slash 首轮、skill_create 开关。
type RailRegistrationSuite struct {
	isuite.BaseIntegrationSuite
	// env 每测试隔离的集成环境
	env *testhelpers.AdapterTestEnv
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestRailRegistrationSuite 运行 rail 注册生命周期集成测试。
func TestRailRegistrationSuite(t *testing.T) {
	suite.Run(t, new(RailRegistrationSuite))
}

// TestSlashFirstMessage_EvolutionRailRegistered 会话首条消息为 /evolve_list 时
// 演进 rail 必须被注册（改动前懒加载只建不注册，必红）。
//
// S2 之后 rail 装配统一为幂等 UpdateAgentRails：CreateInstance 末尾的
// update_runtime_config 就按配置装配一次，slash 分支只需保证不会出现第二份。
func (s *RailRegistrationSuite) TestSlashFirstMessage_EvolutionRailRegistered() {
	d := s.newAdapter("agent", evolutionExtra(true, false))
	s.Require().Equal(1, s.countEvolutionRails(d), "CreateInstance 应按配置装配演进 rail")

	inputs := map[string]any{"query": "/evolve_list", "mode": "agent.work.plan"}
	req := schema.NewAgentRequest("req-slash", "itest-channel", schema.ReqMethodChatSend,
		s.jsonParams(inputs),
		schema.WithAgentSessionID("itest-rail"))
	_, err := d.ProcessMessageImpl(s.Ctx, req, inputs)
	s.Require().NoError(err)

	s.Equal(1, s.countEvolutionRails(d), "首条 /evolve_list 之后演进 rail 必须已注册")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupTest 每测试隔离数据目录与 mock LLM provider。
func (s *RailRegistrationSuite) SetupTest() {
	s.env = testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_rail_registration")
}

// newAdapter 写入配置并装配 DeepAdapter。
//
// 10.3.28f：本 suite 断言的是"CreateInstance 装出了哪些 rail"与"热重载是否
// 原地刷新 rail"，都是装配层行为，不涉及会话分流。根 adapter 现在是纯 router
// （对齐 Python _skip_own_instance_build :13109），不建 DeepAgent，
// 故标记为 session-scoped：装配逻辑与 child 完全一致，rail 挂在它自己的
// DeepAgent 上，可直接断言。根分流本身由 session_fork_test.go 覆盖。
func (s *RailRegistrationSuite) newAdapter(mode, reactExtra string) *adapter.DeepAdapter {
	s.env.WriteConfigYAML(s.T(), reactExtra)
	d := adapter.NewDeepAdapter()
	d.MarkAsSessionScoped("itest-rail")
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, mode, "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	return d
}

// evolutionExtra 生成 react.evolution 配置片段（88138f2d7 后的收敛键：
// 单一 skill_evolution 开关同时门控 SkillEvolutionRail 与 SkillCreateRail；
// auto_scan/skill_create 键已随上游删除）。
func evolutionExtra(skillEvolution, autoSave bool) string {
	return "  evolution:\n" +
		"    skill_evolution: " + boolText(skillEvolution) + "\n" +
		"    auto_save: " + boolText(autoSave) + "\n"
}

// boolText 把 bool 转成 YAML 小写字面量。
func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// countEvolutionRails 返回实例上已注册的 SkillEvolutionRail 数量。
func (s *RailRegistrationSuite) countEvolutionRails(d *adapter.DeepAdapter) int {
	return len(d.Instance().FindRailsByType(reflect.TypeOf(&coreevolution.SkillEvolutionRail{})))
}

// jsonParams 将 map 序列化为请求参数。
func (s *RailRegistrationSuite) jsonParams(params map[string]any) json.RawMessage {
	data, err := json.Marshal(params)
	s.Require().NoError(err)
	return data
}

// TestPlanMessage_EvolutionRailRegistered 计划模式消息后注册且幂等。
func (s *RailRegistrationSuite) TestPlanMessage_EvolutionRailRegistered() {
	d := s.newAdapter("agent", evolutionExtra(true, false))
	s.Require().Equal(1, s.countEvolutionRails(d), "CreateInstance 应按配置装配演进 rail")

	for i := 0; i < 2; i++ {
		inputs := map[string]any{"query": "你好", "mode": "agent.work.plan"}
		req := schema.NewAgentRequest("req-plan", "itest-channel", schema.ReqMethodChatSend,
			s.jsonParams(inputs),
			schema.WithAgentSessionID("itest-rail"))
		_, err := d.ProcessMessageImpl(s.Ctx, req, inputs)
		s.Require().NoError(err)
		s.Equal(1, s.countEvolutionRails(d), "第 %d 条计划消息后应恰好注册 1 个", i+1)
	}
}

// TestHotReload_EvolutionRailInPlace 热重载不重建演进 rail，只刷新开关。
func (s *RailRegistrationSuite) TestHotReload_EvolutionRailInPlace() {
	d := s.newAdapter("agent.work.plan", evolutionExtra(true, false))
	found := d.Instance().FindRailsByType(reflect.TypeOf(&coreevolution.SkillEvolutionRail{}))
	s.Require().Len(found, 1, "计划模式冷启动后应已注册演进 rail")
	before, ok := found[0].(*coreevolution.SkillEvolutionRail)
	s.Require().True(ok)
	s.False(before.SignalTrigger(), "初始 auto_scan 应为 false")

	s.env.WriteConfigYAML(s.T(), evolutionExtra(true, true))
	s.Require().NoError(d.ReloadAgentConfig(s.Ctx, nil, nil, "", nil))

	found = d.Instance().FindRailsByType(reflect.TypeOf(&coreevolution.SkillEvolutionRail{}))
	s.Require().Len(found, 1)
	after, ok := found[0].(*coreevolution.SkillEvolutionRail)
	s.Require().True(ok)
	s.Same(before, after, "热重载不得替换演进 rail 实例")
	// signal_trigger 角色固定策略（adapter/leader 恒 False，88138f2d7）：
	// auto_scan 键已删，热重载不再翻转该开关，仅验证实例未重建。
	s.False(after.SignalTrigger(), "signal_trigger 恒为角色固定策略，不受配置影响")
}

// TestHotReload_PreservesStatefulRails 有状态 rail 不得被热重载重建。
func (s *RailRegistrationSuite) TestHotReload_PreservesStatefulRails() {
	d := s.newAdapter("agent.work.plan", evolutionExtra(true, false))

	inputs := map[string]any{"query": "你好", "mode": "agent.work.plan"}
	req := schema.NewAgentRequest("req-plan", "itest-channel", schema.ReqMethodChatSend,
		s.jsonParams(inputs),
		schema.WithAgentSessionID("itest-rail"))
	_, err := d.ProcessMessageImpl(s.Ctx, req, inputs)
	s.Require().NoError(err)

	planBefore := d.Instance().FindRailsByType(reflect.TypeOf(&rails.TaskPlanningRail{}))
	s.Require().Len(planBefore, 1, "TaskPlanningRail 应已注册")

	s.env.WriteConfigYAML(s.T(), evolutionExtra(true, false))
	s.Require().NoError(d.ReloadAgentConfig(s.Ctx, nil, nil, "", nil))

	planAfter := d.Instance().FindRailsByType(reflect.TypeOf(&rails.TaskPlanningRail{}))
	s.Require().Len(planAfter, 1)
	s.Same(planBefore[0], planAfter[0], "TaskPlanningRail 不得被重建（否则 usageRecords/todosCache 归零）")
}

// TestSkillCreate_EnabledRegistersSingleAgentRail skill_create=true 挂单 Agent 版。
func (s *RailRegistrationSuite) TestSkillCreate_EnabledRegistersSingleAgentRail() {
	d := s.newAdapter("agent.work.plan", evolutionExtra(true, true))
	s.Equal(1, len(d.Instance().FindRailsByType(reflect.TypeOf(&skills.SkillCreateRail{}))),
		"应注册单 Agent SkillCreateRail")
	s.Equal(0, len(d.Instance().FindRailsByType(reflect.TypeOf(&skills.TeamSkillCreateRail{}))),
		"不应注册 TeamSkillCreateRail")
}

// TestSkillCreate_DisabledThenHotEnabled 关闭时不注册，热重载打开后生效。
func (s *RailRegistrationSuite) TestSkillCreate_DisabledThenHotEnabled() {
	// 收敛后无独立 skill_create 键：skill_evolution=false 即两个 rail 都不注册。
	d := s.newAdapter("agent.work.plan", evolutionExtra(false, false))
	s.Equal(0, len(d.Instance().FindRailsByType(reflect.TypeOf(&skills.SkillCreateRail{}))),
		"skill_evolution=false 不应注册 SkillCreateRail")

	s.env.WriteConfigYAML(s.T(), evolutionExtra(true, true))
	s.Require().NoError(d.ReloadAgentConfig(s.Ctx, nil, nil, "", nil))

	inputs := map[string]any{"query": "你好", "mode": "agent.work.plan"}
	req := schema.NewAgentRequest("req-plan", "itest-channel", schema.ReqMethodChatSend,
		s.jsonParams(inputs),
		schema.WithAgentSessionID("itest-rail"))
	_, err := d.ProcessMessageImpl(s.Ctx, req, inputs)
	s.Require().NoError(err)
	s.Equal(1, len(d.Instance().FindRailsByType(reflect.TypeOf(&skills.SkillCreateRail{}))),
		"热重载打开 skill_create 后应注册")
}
