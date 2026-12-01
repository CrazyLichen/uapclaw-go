//go:build integration

package adapter_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	cerails "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/context_engineer"
	subagent "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/subagent"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	commonrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/project_memory"
	swarmschema "github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CodeAdapterProjectMemorySuite 测试 CodeAdapter 装配链中的 ProjectMemoryRail 与 explore/plan 子代理装配。
//
// 对齐 Python: jiuwenswarm/tests/system_tests/test_project_memory.py
// （类 3 装配、类 4 explore 开关、类 6 模式切换真实化）
type CodeAdapterProjectMemorySuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestCodeAdapterProjectMemorySuite 运行 ProjectMemoryRail 装配层集成套件。
func TestCodeAdapterProjectMemorySuite(t *testing.T) {
	suite.Run(t, new(CodeAdapterProjectMemorySuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newCodeAdapterWithProject 在指定 env 下创建 CodeAdapter，project_dir 指向真实目录。
func (s *CodeAdapterProjectMemorySuite) newCodeAdapterWithProject(env *testhelpers.AdapterTestEnv, subMode string) (*adapter.CodeAdapter, string) {
	projDir := filepath.Join(env.DataDir, "proj")
	s.Require().NoError(os.MkdirAll(projDir, 0o755))

	c := adapter.NewCodeAdapter()
	// 10.3.28f：根 adapter 是纯 router（对齐 Python _skip_own_instance_build :13109），
	// 不建 DeepAgent；本 suite 验证 CreateInstance 的 rail 装配结果，
	// 标记为 session-scoped 与 child 同构，可直接断言自己的 DeepAgent。
	c.MarkAsSessionScoped("itest-code-project")
	s.Require().NoError(c.CreateInstance(s.Ctx, map[string]any{"project_dir": projDir}, "code", subMode, nil))
	s.T().Cleanup(func() { _ = c.Cleanup() })
	return c, projDir
}

// subagentByName 从 DeepConfig().Subagents 中按 AgentCard.Name 取子代理配置。
func (s *CodeAdapterProjectMemorySuite) subagentByName(inst *harness.DeepAgent, name string) *hschema.SubAgentConfig {
	s.Require().NotNil(inst.DeepConfig())
	for _, spec := range inst.DeepConfig().Subagents {
		cfg, ok := spec.(*hschema.SubAgentConfig)
		if !ok || cfg == nil || cfg.AgentCard == nil {
			continue
		}
		if cfg.AgentCard.Name == name {
			return cfg
		}
	}
	return nil
}

// processOnce 发一轮完整请求（ProcessMessageImpl），断言响应成功。
//
// 先例：code_adapter_coding_memory_test.go::TestProcessMessage_记忆Section注入
func (s *CodeAdapterProjectMemorySuite) processOnce(c *adapter.CodeAdapter, tag string, params map[string]any) {
	s.MockLLM.SetResponses(mockllm.CreateTextResponse("ok"))
	raw, err := json.Marshal(params)
	s.Require().NoError(err)

	sessionID := "itest-pm-" + tag
	req := swarmschema.NewAgentRequest(
		"itest-req-"+tag, "itest-channel", swarmschema.ReqMethodChatSend, raw,
		swarmschema.WithAgentSessionID(sessionID),
	)
	inputs := map[string]any{
		"conversation_id": sessionID,
		"query":           "读取项目记忆",
		"channel":         "itest-channel",
		"language":        "zh",
	}
	resp, err := c.ProcessMessageImpl(s.Ctx, req, inputs)
	s.Require().NoError(err)
	s.Require().NotNil(resp)
	s.True(resp.OK, "响应应成功: %+v", resp)
}

// TestCreateInstance_各code子模式均挂载 验证 code.normal / code.plan 均装配 ProjectMemoryRail，
// 且 workspace 取 project_dir、语言固定 en。
//
// 对齐 Python: TestProjectMemoryRailModeSwitching —— Python 原用例为 pass / assert True 空壳
// （作者注释"CodeAdapter 永远挂载"），此处把该意图落成真实断言。
func (s *CodeAdapterProjectMemorySuite) TestCreateInstance_各code子模式均挂载() {
	for _, subMode := range []string{"normal", "plan"} {
		subMode := subMode
		s.Run("子模式_"+subMode, func() {
			env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_mode_"+subMode)
			env.WriteConfigYAML(s.T(), "")

			c, projDir := s.newCodeAdapterWithProject(env, subMode)
			inst := c.Instance()
			s.Require().NotNil(inst)

			found := inst.FindRailsByType(reflect.TypeOf(&commonrails.ProjectMemoryRail{}))
			s.Require().Len(found, 1, "ProjectMemoryRail 应恰好装配 1 个")

			rail, ok := found[0].(*commonrails.ProjectMemoryRail)
			s.Require().True(ok, "rail 具体类型应为 *ProjectMemoryRail")
			s.Equal(projDir, rail.ResolveWorkspacePath(), "workspace 应取 project_dir")
			s.Equal("en", rail.GetLanguage(), "code 族运行时语言固定 en")
		})
	}
}

// TestCreateInstance_explore与plan默认迭代上限 验证未配置 max_iterations 时两者取 15。
//
// 对齐 Python: _build_configured_subagents 中
// max_iterations=parse_int(子配置.max_iterations, react_cfg.get("max_iterations", 15))
// 修复前现状：explore 硬编码 15、plan 硬编码 25（plan 断言将失败）
func (s *CodeAdapterProjectMemorySuite) TestCreateInstance_explore与plan默认迭代上限() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_iters_default")
	env.WriteConfigYAML(s.T(), "")

	c, _ := s.newCodeAdapterWithProject(env, "normal")
	inst := c.Instance()
	s.Require().NotNil(inst)

	explore := s.subagentByName(inst, "explore_agent")
	s.Require().NotNil(explore, "explore_agent 应恒挂载")
	s.Equal(100, explore.MaxIterations, "explore 默认迭代上限应为 100（Python parse_int(react,100)，interface_code.py:2543）")

	plan := s.subagentByName(inst, "plan_agent")
	s.Require().NotNil(plan, "plan_agent 应恒挂载")
	s.Equal(100, plan.MaxIterations, "plan 默认迭代上限应为 100（Python parse_int(react,100)，interface_code.py:2561）")
}

// TestBuildConfiguredSubagents_explore开关被忽略 验证 explore_agent 恒挂载，
// 而 code_agent 受 enabled 开关控制。
//
// 对齐 Python: test_explore_agent_always_enabled
// （"explore_agent 是 Code 模式核心子代理，始终启用，enabled: False 被忽略"）
func (s *CodeAdapterProjectMemorySuite) TestBuildConfiguredSubagents_explore开关被忽略() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_switch")
	env.WriteConfigYAML(s.T(), "  subagents:\n    explore_agent:\n      enabled: false\n    code_agent:\n      enabled: false\n")

	c, _ := s.newCodeAdapterWithProject(env, "normal")
	inst := c.Instance()
	s.Require().NotNil(inst)

	s.NotNil(s.subagentByName(inst, "explore_agent"), "explore_agent 恒挂载，enabled:false 被忽略")
	s.NotNil(s.subagentByName(inst, "plan_agent"), "plan_agent 恒挂载")
	s.Nil(s.subagentByName(inst, "code_agent"), "code_agent 受 enabled 开关控制，false 时不挂载")
}

// TestBuildConfiguredSubagents_迭代上限覆盖与回退 验证 react.max_iterations 回退与子配置覆盖。
//
// 对齐 Python: test_explore_agent_with_custom_max_iterations + parse_int 两段回退语义
func (s *CodeAdapterProjectMemorySuite) TestBuildConfiguredSubagents_迭代上限覆盖与回退() {
	s.Run("仅react回退_8", func() {
		env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_iters_react")
		env.WriteConfigYAML(s.T(), "  max_iterations: 8\n")

		c, _ := s.newCodeAdapterWithProject(env, "normal")
		inst := c.Instance()
		s.Require().NotNil(inst)

		explore := s.subagentByName(inst, "explore_agent")
		s.Require().NotNil(explore)
		s.Equal(8, explore.MaxIterations, "explore 应回退到 react.max_iterations")

		plan := s.subagentByName(inst, "plan_agent")
		s.Require().NotNil(plan)
		s.Equal(8, plan.MaxIterations, "plan 应回退到 react.max_iterations")
	})

	s.Run("子配置覆盖_5", func() {
		env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_iters_override")
		env.WriteConfigYAML(s.T(), "  max_iterations: 8\n  subagents:\n    explore_agent:\n      max_iterations: 5\n")

		c, _ := s.newCodeAdapterWithProject(env, "normal")
		inst := c.Instance()
		s.Require().NotNil(inst)

		explore := s.subagentByName(inst, "explore_agent")
		s.Require().NotNil(explore)
		s.Equal(5, explore.MaxIterations, "子配置应覆盖 react 值")

		plan := s.subagentByName(inst, "plan_agent")
		s.Require().NotNil(plan)
		s.Equal(8, plan.MaxIterations, "plan 未配置子项仍取 react 值")
	})
}

// TestCreateInstance_附加目录三级回退 验证 instance_overrides → configCache → env 的优先级：
// 配置存在时 env 不再参与。
//
// 对齐 Python: _build_project_memory_rail 中
//
//	raw = overrides.get(..., config_cache.get("project_memory", {}).get("additional_directories"))
//	if raw is None: raw = os.getenv("JIUWENSWARM_ADDITIONAL_DIRECTORIES", "")
func (s *CodeAdapterProjectMemorySuite) TestCreateInstance_附加目录三级回退() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_adddirs")

	cfgDir := filepath.Join(env.DataDir, "extra_cfg")
	envDir := filepath.Join(env.DataDir, "extra_env")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.MkdirAll(envDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "UAPCLAWSWARM.md"), []byte("CFG-DIR-RULE"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(envDir, "UAPCLAWSWARM.md"), []byte("ENV-DIR-RULE"), 0o644))

	env.Setenv(s.T(), "UAPCLAWSWARM_ADDITIONAL_DIRECTORIES", envDir)
	env.WriteConfigYAML(s.T(), "  project_memory:\n    additional_directories:\n      - "+cfgDir+"\n")

	c, _ := s.newCodeAdapterWithProject(env, "normal")
	s.processOnce(c, "adddirs", map[string]any{"query": "读取项目记忆", "mode": "code.plan", "files": map[string]any{}})

	spb := c.Instance().SystemPromptBuilder()
	s.Require().NotNil(spb)
	section := spb.GetSection(project_memory.SectionName)
	s.Require().NotNil(section, "应注入 project_memory section")
	s.Contains(section.Content["en"], "CFG-DIR-RULE", "配置目录内容应被加载")
	s.NotContains(section.Content["en"], "ENV-DIR-RULE", "配置存在时 env 不参与（Python 语义）")
}

// ──────────────────────────── 模型入参捕获器 ────────────────────────────

// llmPromptCapture 通过进程级回调框架捕获模型入参。
//
// 对齐先例 tests/integration/real_llm/system_prompt_capture_test.go::registerPromptCapture。
// 注意：callback.GetCallbackFramework() 是进程级单例，注册后必须在 Cleanup 反注册。
type llmPromptCapture struct {
	// mu 保护 events 并发写
	mu sync.Mutex
	// systemMessages 每次调用中 system 角色消息的拼接结果
	systemMessages []string
}

// registerLLMPromptCapture 注册捕获器并在测试结束反注册。
func registerLLMPromptCapture(t *testing.T) *llmPromptCapture {
	t.Helper()
	c := &llmPromptCapture{}
	onEvent := func(_ context.Context, data *callback.LLMCallEventData) any {
		c.mu.Lock()
		c.systemMessages = append(c.systemMessages, extractSystemMessages(data.Messages)...)
		c.mu.Unlock()
		return nil
	}
	fw := callback.GetCallbackFramework()
	fw.OnLLM(callback.LLMInvokeInput, onEvent)
	fw.OnLLM(callback.LLMStreamInput, onEvent)
	t.Cleanup(func() {
		fw.OffLLM(callback.LLMInvokeInput, onEvent)
		fw.OffLLM(callback.LLMStreamInput, onEvent)
	})
	return c
}

// firstSystemMessage 返回首次捕获到的第一条 system 消息。
func (c *llmPromptCapture) firstSystemMessage() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.systemMessages) == 0 {
		return ""
	}
	return c.systemMessages[0]
}

// extractSystemMessages 从事件 Messages 字段提取 system 角色消息。
//
// Messages 运行时为 model_clients.MessagesParam，含 text/messages/dicts 三形态：
//   - messages 形态：遍历 BaseMessage 取 GetRole/GetContent（Runner 主路径）
//   - dicts 形态：遍历 map 取 role/content 键
//   - text 形态：纯文本无 system 消息，自然为空
func extractSystemMessages(messages any) []string {
	mp, ok := messages.(model_clients.MessagesParam)
	if !ok {
		return nil
	}
	var results []string
	if mp.IsMessages() {
		for _, m := range mp.Messages() {
			if m.GetRole() == llmschema.RoleTypeSystem {
				results = append(results, m.GetContent().String())
			}
		}
		return results
	}
	for _, item := range mp.Dicts() {
		role, _ := item["role"].(string)
		if role != "system" {
			continue
		}
		if content, ok := item["content"].(string); ok {
			results = append(results, content)
		}
	}
	return results
}

// TestProcessMessage_ProjectMemory写入模型入参 双层断言：
// ① SystemPromptBuilder 中存在 project_memory section；② 模型入参的 system 消息含该内容。
//
// 对齐 Python: TestProjectMemoryRailEndToEnd —— Python 仅断言到 MagicMock 的
// system_prompt_builder.added_sections，此处打穿到模型真实入参。
func (s *CodeAdapterProjectMemorySuite) TestProcessMessage_ProjectMemory写入模型入参() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_e2e")
	env.WriteConfigYAML(s.T(), "")

	c, projDir := s.newCodeAdapterWithProject(env, "normal")
	s.Require().NoError(os.Mkdir(filepath.Join(projDir, ".git"), 0o755))
	s.Require().NoError(os.WriteFile(
		filepath.Join(projDir, "UAPCLAWSWARM.md"),
		[]byte("# Test\nPROJECT-MEMORY-MARKER\n"), 0o644))

	capture := registerLLMPromptCapture(s.T())
	s.processOnce(c, "e2e", map[string]any{"query": "读取项目记忆", "mode": "code.plan", "files": map[string]any{}})

	inst := c.Instance()
	spb := inst.SystemPromptBuilder()
	s.Require().NotNil(spb)

	// 断言 ①：builder 层
	section := spb.GetSection(project_memory.SectionName)
	s.Require().NotNil(section, "builder 应注入 project_memory section")
	s.Contains(section.Content["en"], "PROJECT-MEMORY-MARKER")

	// 断言 ②：模型入参层
	// code 模式提示词语言固定 en（Python: JiuwenClawCodeAdapter._resolve_prompt_language() → "en"），
	// 因此抬头必须是英文；中文抬头出现即回归。
	prompt := capture.firstSystemMessage()
	s.Require().NotEmpty(prompt, "应捕获到 system 消息")
	s.Contains(prompt, "PROJECT-MEMORY-MARKER", "system 消息应含记忆正文")
	s.Contains(prompt, "## Project Memory", "code 模式 system 消息应含英文项目记忆抬头")
	s.NotContains(prompt, "## 项目记忆", "code 模式 system 消息不应出现中文抬头")

	// 断言 ④：提示词语言为 en（N-01 回归锚点）
	s.Equal("en", spb.Language(), "code 模式 builder 语言应为 en")

	// 断言 ③：装配未被请求往返拆掉
	found := inst.FindRailsByType(reflect.TypeOf(&commonrails.ProjectMemoryRail{}))
	s.Require().Len(found, 1, "请求往返后 rail 应仍在")
	rail, ok := found[0].(*commonrails.ProjectMemoryRail)
	s.Require().True(ok)
	s.Equal("en", rail.GetLanguage())
}

// TestProcessMessage_trustedDirs注入附加目录 验证请求 trusted_dirs 经
// updateRuntimeConfig → ProjectMemoryRail.SetAdditionalDirectories 生效。
//
// 对齐 Python: _update_runtime_config 中
//
//	if self._project_memory_rail is not None:
//	    self._project_memory_rail.set_language(resolved_language)
//	    if runtime_config.trusted_dirs:
//	        self._project_memory_rail.set_additional_directories(runtime_config.trusted_dirs)
func (s *CodeAdapterProjectMemorySuite) TestProcessMessage_trustedDirs注入附加目录() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_trusted")
	env.WriteConfigYAML(s.T(), "")

	c, projDir := s.newCodeAdapterWithProject(env, "normal")
	// project_dir 自身无记忆文件，内容只来自 trusted_dirs
	s.Require().NoError(os.Mkdir(filepath.Join(projDir, ".git"), 0o755))

	extraDir := filepath.Join(env.DataDir, "trusted_extra")
	s.Require().NoError(os.MkdirAll(extraDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(extraDir, "UAPCLAWSWARM.md"), []byte("TRUSTED-DIR-RULE"), 0o644))

	s.processOnce(c, "trusted", map[string]any{
		"query":        "读取项目记忆",
		"mode":         "code.plan",
		"files":        map[string]any{},
		"trusted_dirs": []any{extraDir},
	})

	section := c.Instance().SystemPromptBuilder().GetSection(project_memory.SectionName)
	s.Require().NotNil(section, "trusted_dirs 注入后应出现 project_memory section")
	s.Contains(section.Content["en"], "TRUSTED-DIR-RULE")
}

// TestSwitchMode_ProjectMemoryRail不被卸载 验证 code 族切模式不触发 deep 的
// updateAgentModeRails（后者会卸 SubagentRail 并挂 ContextAssembleRail）。
//
// 对齐 Python: JiuwenClawCodeAdapter._update_rails_for_mode —— code 族仅卸载
// TaskPlanning/SkillEvolution，保留 SubagentRail / ProjectMemoryRail / CodingMemoryRail。
func (s *CodeAdapterProjectMemorySuite) TestSwitchMode_ProjectMemoryRail不被卸载() {
	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_pm_switchmode")
	env.WriteConfigYAML(s.T(), "")

	c, projDir := s.newCodeAdapterWithProject(env, "normal")
	s.Require().NoError(os.Mkdir(filepath.Join(projDir, ".git"), 0o755))
	s.Require().NoError(os.WriteFile(
		filepath.Join(projDir, "UAPCLAWSWARM.md"),
		[]byte("SWITCH-MODE-MARKER\n"), 0o644))

	inst := c.Instance()
	s.Require().NotNil(inst)
	s.Require().NoError(c.SwitchMode(s.Ctx, "itest-pm-switchmode-session", "plan"))

	// ① ProjectMemoryRail 仍在
	s.Require().Len(inst.FindRailsByType(reflect.TypeOf(&commonrails.ProjectMemoryRail{})), 1,
		"切模式后 ProjectMemoryRail 应仍在")
	// ② SubagentRail 仍在
	s.NotEmpty(inst.FindRailsByType(reflect.TypeOf(&subagent.SubagentRail{})),
		"切模式后 SubagentRail 应仍在")
	// ③ 未误挂 ContextAssembleRail（deep 的 agent.fast 分支产物）
	s.Empty(inst.FindRailsByType(reflect.TypeOf(&cerails.ContextAssembleRail{})),
		"code 族不应挂 ContextAssembleRail")

	// ④ 切模式后请求仍注入项目记忆
	s.processOnce(c, "switchmode", map[string]any{"query": "读取项目记忆", "mode": "code.plan", "files": map[string]any{}})
	section := inst.SystemPromptBuilder().GetSection(project_memory.SectionName)
	s.Require().NotNil(section, "切模式后仍应注入 project_memory section")
	s.Contains(section.Content["en"], "SWITCH-MODE-MARKER")
}
