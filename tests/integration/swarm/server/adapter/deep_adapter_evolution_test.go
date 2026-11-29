//go:build integration

package adapter_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DeepAdapterEvolutionSuite 覆盖适配器层的技能自演进入口：
//
//	react.evolution.enabled=true → /evolve 懒加载 SkillEvolutionRail
//	→ 生成待审批经验（approval_chunks）
//	→ followup 注入审查工作流指令（工具链与审批闭环在 tool/interrupt 层覆盖：
//	  上游 test_interrupt_helpers.py；本仓 swarmevolution E1/E7/E10）
//
// 适配器层 agent 轮不挂载演进工具（15.24c 懒加载语义），完整 mock 编排不可行。
type DeepAdapterEvolutionSuite struct {
	isuite.BaseIntegrationSuite
	// env 每测试隔离的集成环境
	env *testhelpers.AdapterTestEnv
	// skillName 测试技能名
	skillName string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestDeepAdapterEvolutionSuite 运行适配器层演化集成测试。
func TestDeepAdapterEvolutionSuite(t *testing.T) {
	suite.Run(t, new(DeepAdapterEvolutionSuite))
}

// TestEvolveSlash_Followup注入 演进开关开启时 /evolve 注入审查工作流
// followup prompt（agent 轮收到 prepare_skill_evolution 指令而非 slash 直答）。
//
// 审批→审查子 agent→落盘的完整工具链不在 adapter 层编排：adapter 轮未挂载
// 演进工具（15.24c 懒加载语义），上游对齐测试亦在 interrupt-helper/tool 层
// 覆盖（test_interrupt_helpers.py）；本仓全链闭环见
// tests/integration/agentteams/swarmevolution E1/E7/E10。
func (s *DeepAdapterEvolutionSuite) TestEvolveSlash_Followup注入() {
	d := s.newAdapterWithEvolution(true)

	req := s.newChatRequest("/evolve " + s.skillName + " 把权限失败的教训记下来")
	resp, err := d.ProcessMessageImpl(s.Ctx, req, nil)
	s.Require().NoError(err, "ProcessMessageImpl 不应返回错误")
	s.Require().NotNil(resp)

	// E5 followup 注入直证：agent 轮的 LLM 调用提示词应含审查工作流指令
	// （prepare_skill_evolution），而非原话直答。跳过 modalityprobe 等
	// 启动期探测调用，逐条扫描 Invoke/Stream 记录。
	prompt := s.findPromptContaining("prepare_skill_evolution")
	s.Require().NotEmpty(prompt, "应有 agent 轮调用收到审查工作流指令")
	s.Contains(prompt, "evolution_review_ref", "followup 指令应包含审查引用流程说明")
}

// findPromptContaining 扫描全部 LLM 调用记录（Invoke/Stream 双路径），
// 返回首个包含子串的扁平化提示词；未命中返回空串。
func (s *DeepAdapterEvolutionSuite) findPromptContaining(substring string) string {
	for i := 0; i < s.MockLLM.InvokeCallCount(); i++ {
		if c := s.MockLLM.GetInvokeCall(i); c != nil {
			if flat := mockllm.FlattenMessages(c.Messages); strings.Contains(flat, substring) {
				return flat
			}
		}
	}
	for i := 0; i < s.MockLLM.StreamCallCount(); i++ {
		if c := s.MockLLM.GetStreamCall(i); c != nil {
			if flat := mockllm.FlattenMessages(c.Messages); strings.Contains(flat, substring) {
				return flat
			}
		}
	}
	return ""
}

// TestEvolveSlash_未启用时拒绝 /evolve 在 skill_evolution=false 时不可用，
// 且不应写盘。
func (s *DeepAdapterEvolutionSuite) TestEvolveSlash_未启用时拒绝() {
	ctx := s.Ctx
	d := s.newAdapterWithEvolution(false)

	req := s.newChatRequest("/evolve " + s.skillName + " 记录经验")
	resp, err := d.ProcessMessageImpl(ctx, req, nil)
	s.Require().NoError(err)
	s.Require().NotNil(resp)

	// 未启用演进：返回错误提示而非审批
	_, hasApproval := resp.Payload["approval_chunks"]
	s.False(hasApproval, "未启用时不应返回审批块，payload=%v", resp.Payload)
	s.NotContains(s.readSkillMD(), "<!-- evolution-index-start -->", "未启用时不应写盘")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupTest 每测试隔离环境 + 预置技能。
func (s *DeepAdapterEvolutionSuite) SetupTest() {
	s.env = testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_deep_evolve_itest")
	s.skillName = "data-processor"

	skillDir := filepath.Join(s.env.DataDir, "agent", "workspace", "skills", s.skillName)
	s.Require().NoError(os.MkdirAll(skillDir, 0o755))
	skillMD := "---\nname: data-processor\ndescription: 处理 CSV 与 JSON 数据文件\n---\n" +
		"# Data Processor Skill\n\n读取并处理数据文件。\n"
	s.Require().NoError(os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o600))
}

// newAdapterWithEvolution 写入含 evolution 段的配置并装配 DeepAdapter。
func (s *DeepAdapterEvolutionSuite) newAdapterWithEvolution(enabled bool) *adapter.DeepAdapter {
	reactExtra := fmt.Sprintf("  evolution:\n    skill_evolution: %t\n    auto_save: false\n", enabled)
	s.env.WriteConfigYAML(s.T(), reactExtra)

	d := adapter.NewDeepAdapter()
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent.work.plan", "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	return d
}

// newChatRequest 构造一次聊天请求。
func (s *DeepAdapterEvolutionSuite) newChatRequest(query string) *schema.AgentRequest {
	return schema.NewAgentRequest(
		"req-chat", "itest-channel", schema.ReqMethodChatSend,
		s.jsonParams(map[string]any{"query": query, "mode": "agent.work.plan"}),
		schema.WithAgentSessionID("itest-evolve"),
	)
}

// readSkillMD 读取测试技能的 SKILL.md。
func (s *DeepAdapterEvolutionSuite) readSkillMD() string {
	s.T().Helper()
	data, err := os.ReadFile(filepath.Join(s.env.DataDir, "agent", "workspace", "skills", s.skillName, "SKILL.md"))
	s.Require().NoError(err)
	return string(data)
}

// jsonParams 将 map 序列化为请求参数。
func (s *DeepAdapterEvolutionSuite) jsonParams(params map[string]any) json.RawMessage {
	data, err := json.Marshal(params)
	s.Require().NoError(err)
	return data
}
