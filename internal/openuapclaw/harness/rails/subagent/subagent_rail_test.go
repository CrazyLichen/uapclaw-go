package subagent

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	ceinterface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/modules"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"

	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/agents"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	hsections "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/sections"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	hsubagent "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/subagent"
)

// ──────────────────────────── 结构体 ────────────────────────────

// fakeBaseAgentForTest 实现 agentinterfaces.BaseAgent 的 mock
type fakeBaseAgentForTest struct {
	cbMgr   *agentinterfaces.AgentCallbackManager
	builder *saprompt.SystemPromptBuilder
	card    *agentschema.AgentCard
}

func newFakeBaseAgentForTest() *fakeBaseAgentForTest {
	return &fakeBaseAgentForTest{
		cbMgr:   agentinterfaces.NewAgentCallbackManager("test-agent"),
		builder: saprompt.NewSystemPromptBuilder(),
		card: &agentschema.AgentCard{
			BaseCard: cschema.BaseCard{ID: "test-agent", Name: "TestAgent"},
		},
	}
}

func (f *fakeBaseAgentForTest) Configure(_ context.Context, _ agentinterfaces.AgentConfig) error {
	return nil
}
func (f *fakeBaseAgentForTest) Invoke(_ context.Context, _ map[string]any, _ ...agentinterfaces.AgentOption) (map[string]any, error) {
	return nil, nil
}
func (f *fakeBaseAgentForTest) Stream(_ context.Context, _ map[string]any, _ ...agentinterfaces.AgentOption) (<-chan stream.Schema, error) {
	return nil, nil
}
func (f *fakeBaseAgentForTest) Card() *agentschema.AgentCard                            { return f.card }
func (f *fakeBaseAgentForTest) Config() agentinterfaces.AgentConfig                     { return nil }
func (f *fakeBaseAgentForTest) AbilityManager() agentinterfaces.AbilityManagerInterface { return nil }
func (f *fakeBaseAgentForTest) CallbackManager() *agentinterfaces.AgentCallbackManager {
	return f.cbMgr
}
func (f *fakeBaseAgentForTest) SystemPromptBuilder() saprompt.SystemPromptBuilderInterface {
	if f.builder == nil {
		return nil
	}
	return f.builder
}
func (f *fakeBaseAgentForTest) RegisterCallback(_ context.Context, _ agentinterfaces.AgentCallbackEvent, _ cb.PerAgentCallbackFunc, _ ...cb.CallbackOption) error {
	return nil
}
func (f *fakeBaseAgentForTest) RegisterRail(_ context.Context, _ agentinterfaces.AgentRail, _ ...cb.CallbackOption) error {
	return nil
}
func (f *fakeBaseAgentForTest) UnregisterRail(_ context.Context, _ agentinterfaces.AgentRail) error {
	return nil
}

// fakeDeepAgentForTest 实现 hinterfaces.DeepAgentInterface 的 mock
type fakeDeepAgentForTest struct {
	// hinterfaces.UnimplementedDeepAgentInteraction 交互方法空实现（9.87）
	hinterfaces.UnimplementedDeepAgentInteraction
	fakeBaseAgentForTest
	deepConfig *hschema.DeepAgentConfig
	// am AbilityManager 返回值（M-06 extractAgentTools 测试注入用；nil 与内嵌默认行为一致）
	am agentinterfaces.AbilityManagerInterface
	// sessionToolkit 记录 SetSessionToolkit 设置的 toolkit（async 分支断言用）
	sessionToolkit *hsubagent.SessionToolkit
	// releaseAllCh runtime Uninit 释放回调记录通道
	releaseAllCh chan string
}

func newFakeDeepAgentForTest() *fakeDeepAgentForTest {
	return &fakeDeepAgentForTest{
		fakeBaseAgentForTest: *newFakeBaseAgentForTest(),
	}
}

func (f *fakeDeepAgentForTest) ReactAgent() *agents.ReActAgent                        { return nil }
func (f *fakeDeepAgentForTest) LoopCoordinator() hinterfaces.LoopCoordinatorInterface { return nil }
func (f *fakeDeepAgentForTest) LoopController() controller.ControllerInterface        { return nil }
func (f *fakeDeepAgentForTest) EventHandler() modules.EventHandler                    { return nil }

// AbilityManager 遮蔽内嵌 fakeBaseAgentForTest 的默认 nil 实现，支持注入（M-06 测试用）。
func (f *fakeDeepAgentForTest) AbilityManager() agentinterfaces.AbilityManagerInterface { return f.am }

// SpecName 实现 hschema.SubagentSpec（生产 *harness.DeepAgent 同样实现该接口）。
func (f *fakeDeepAgentForTest) SpecName() string { return "general-purpose" }
func (f *fakeDeepAgentForTest) LoadState(_ sessioninterfaces.SessionFacade) *hschema.DeepAgentState {
	return nil
}
func (f *fakeDeepAgentForTest) DeepConfig() *hschema.DeepAgentConfig { return f.deepConfig }
func (f *fakeDeepAgentForTest) IsInvokeActive() bool                 { return false }
func (f *fakeDeepAgentForTest) IsAutoInvokeScheduled() bool          { return false }
func (f *fakeDeepAgentForTest) SetAutoInvokeScheduled(_ bool)        {}
func (f *fakeDeepAgentForTest) ScheduleAutoInvokeOnSpawnDone(_ context.Context, _ string, _ float64) error {
	return nil
}
func (f *fakeDeepAgentForTest) CreateSubagent(_ context.Context, _ string, _ string) (hinterfaces.DeepAgentInterface, error) {
	return nil, nil
}
func (f *fakeDeepAgentForTest) Invoke(_ context.Context, _ map[string]any, _ ...agentinterfaces.AgentOption) (map[string]any, error) {
	return nil, nil
}
func (f *fakeDeepAgentForTest) SwitchMode(_ sessioninterfaces.SessionFacade, _ string)     {}
func (f *fakeDeepAgentForTest) RestoreModeAfterPlanExit(_ sessioninterfaces.SessionFacade) {}
func (f *fakeDeepAgentForTest) GetPlanFilePath(_ sessioninterfaces.SessionFacade) string   { return "" }
func (f *fakeDeepAgentForTest) SaveState(_ sessioninterfaces.SessionFacade, _ *hschema.DeepAgentState) {
}
func (f *fakeDeepAgentForTest) FindRailsByType(_ ...reflect.Type) []agentinterfaces.AgentRail {
	return nil
}
func (f *fakeDeepAgentForTest) AddRail(_ agentinterfaces.AgentRail) {} // M-02: 接口新增 AddRail 的测试桩

func (f *fakeDeepAgentForTest) UnregisterRail(_ context.Context, _ agentinterfaces.AgentRail) error {
	return nil
}
func (f *fakeDeepAgentForTest) InnerInvokeOverride() func(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (map[string]any, error) {
	return nil
}

// 10.6.19 接口面扩展桩（Uapswarm 访问器）
// 注：AbilityManager/SystemPromptBuilder 由内嵌 fakeBaseAgentForTest 提供实现，此处不再遮蔽
func (f *fakeDeepAgentForTest) UapswarmProjectDir() string       { return "" }
func (f *fakeDeepAgentForTest) SetUapswarmProjectDir(string)     {}
func (f *fakeDeepAgentForTest) UapswarmCodeProjectDir() string   { return "" }
func (f *fakeDeepAgentForTest) SetUapswarmCodeProjectDir(string) {}
func (f *fakeDeepAgentForTest) UapswarmAdapterMode() string      { return "" }
func (f *fakeDeepAgentForTest) SetUapswarmAdapterMode(string)    {}

// SetSessionToolkit 实现 sessionToolkitSetter 本地接口，记录 toolkit 供断言。
func (f *fakeDeepAgentForTest) SetSessionToolkit(toolkit *hsubagent.SessionToolkit) {
	f.sessionToolkit = toolkit
}

// ReleaseAllSubagentControls 覆盖嵌入空实现，记录 runtime Uninit 释放原因。
func (f *fakeDeepAgentForTest) ReleaseAllSubagentControls(reason string) {
	if f.releaseAllCh != nil {
		f.releaseAllCh <- reason
	}
}

// 编译时验证
var _ agentinterfaces.BaseAgent = (*fakeBaseAgentForTest)(nil)
var _ hinterfaces.DeepAgentInterface = (*fakeDeepAgentForTest)(nil)
var _ hschema.SubagentSpec = (*fakeDeepAgentForTest)(nil)

// fakeAbilityManagerForTools 仅覆盖 List 的最小 mock（M-06 extractAgentTools 测试用）。
type fakeAbilityManagerForTools struct {
	abilities []cschema.Ability
}

// AddAbility 空实现（接口扩张后补齐，规则 10）。
func (m *fakeAbilityManagerForTools) AddAbility(card *tool.ToolCard, _ tool.Tool) agentschema.AddAbilityResult {
	if card == nil {
		return agentschema.AddAbilityResult{Added: false, Reason: "nil_card"}
	}
	return agentschema.AddAbilityResult{Name: card.Name, Added: true}
}

func (m *fakeAbilityManagerForTools) Add(ability cschema.Ability) agentschema.AddAbilityResult {
	return agentschema.AddAbilityResult{Added: true}
}
func (m *fakeAbilityManagerForTools) AddMany(_ []cschema.Ability) []agentschema.AddAbilityResult {
	return nil
}
func (m *fakeAbilityManagerForTools) Remove(string) cschema.Ability           { return nil }
func (m *fakeAbilityManagerForTools) RemoveMany(_ []string) []cschema.Ability { return nil }
func (m *fakeAbilityManagerForTools) Get(string) cschema.Ability              { return nil }
func (m *fakeAbilityManagerForTools) List() []cschema.Ability                 { return m.abilities }
func (m *fakeAbilityManagerForTools) ListToolInfo(context.Context, []string, ...string) ([]cschema.ToolInfoInterface, error) {
	return nil, nil
}
func (m *fakeAbilityManagerForTools) Execute(context.Context, *agentinterfaces.AgentCallbackContext, []*llmschema.ToolCall, sessioninterfaces.SessionFacade, string, bool) []agentschema.ExecuteResult {
	return nil
}
func (m *fakeAbilityManagerForTools) SetContextEngine(ceinterface.ContextEngine) {}
func (m *fakeAbilityManagerForTools) ReorderTools([]string)                      {}

// 编译时验证 fakeAbilityManagerForTools 满足 AbilityManagerInterface
var _ agentinterfaces.AbilityManagerInterface = (*fakeAbilityManagerForTools)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestNewSubagentRail_默认配置 测试默认配置
func TestNewSubagentRail_默认配置(t *testing.T) {
	r := NewSubagentRail()

	assert.Equal(t, 95, r.Priority(), "SubagentRail 优先级应为 95")
	assert.False(t, r.enableAsyncSubagent, "默认不启用异步子代理")
}

// TestNewSubagentRail_启用异步 测试 WithEnableAsyncSubagent
func TestNewSubagentRail_启用异步(t *testing.T) {
	r := NewSubagentRail(WithEnableAsyncSubagent(true))

	assert.True(t, r.enableAsyncSubagent, "WithEnableAsyncSubagent(true) 应启用异步")
}

// TestBuildAvailableAgentsDescription_空列表 测试空子代理列表
func TestBuildAvailableAgentsDescription_空列表(t *testing.T) {
	r := NewSubagentRail()
	result := r.buildAvailableAgentsDescription(nil)

	assert.Empty(t, result, "空列表应返回空字符串")
}

// TestBuildAvailableAgentsDescription_多个子代理 测试格式验证
func TestBuildAvailableAgentsDescription_多个子代理(t *testing.T) {
	r := NewSubagentRail()

	subagents := []hschema.SubagentSpec{
		&hschema.SubAgentConfig{
			AgentCard: agentschema.NewAgentCard(
				agentschema.WithAgentName("explore_agent"),
				agentschema.WithAgentDescription("探索助手"),
			),
		},
		&hschema.SubAgentConfig{
			AgentCard: agentschema.NewAgentCard(
				agentschema.WithAgentName("plan_agent"),
				agentschema.WithAgentDescription("规划助手"),
			),
		},
	}

	result := r.buildAvailableAgentsDescription(subagents)

	assert.Contains(t, result, "- explore_agent: 探索助手")
	assert.Contains(t, result, "- plan_agent: 规划助手")
	assert.Contains(t, result, "Tools:")
}

// TestExtractAgentMeta_SubAgentConfig 测试从 SubAgentConfig 提取元信息
func TestExtractAgentMeta_SubAgentConfig(t *testing.T) {
	r := NewSubagentRail()

	cfg := &hschema.SubAgentConfig{
		AgentCard: agentschema.NewAgentCard(
			agentschema.WithAgentName("test_agent"),
			agentschema.WithAgentDescription("测试代理"),
		),
	}

	name, desc := r.extractAgentMeta(cfg)
	assert.Equal(t, "test_agent", name)
	assert.Equal(t, "测试代理", desc)
}

// TestExtractAgentTools_显式工具 测试 SubAgentConfig 有 tools 时
func TestExtractAgentTools_显式工具(t *testing.T) {
	r := NewSubagentRail()

	cfg := &hschema.SubAgentConfig{
		Tools: []*tool.ToolCard{
			tool.NewToolCard("read_file", "读取文件", nil, nil),
			tool.NewToolCard("bash", "执行命令", nil, nil),
		},
	}

	result := r.extractAgentTools(cfg, "custom_agent")
	assert.Equal(t, "read_file, bash", result)
}

// TestExtractAgentTools_已知默认 测试已知代理工具映射
func TestExtractAgentTools_已知默认(t *testing.T) {
	r := NewSubagentRail()

	cfg := &hschema.SubAgentConfig{} // 无显式 tools

	assert.Equal(t, "bash, glob, grep, list_files, read_file", r.extractAgentTools(cfg, "explore_agent"))
	assert.Equal(t, "bash, glob, grep, list_files, read_file", r.extractAgentTools(cfg, "plan_agent"))
}

// TestExtractAgentTools_回退 测试未知代理返回 "All tools"
func TestExtractAgentTools_回退(t *testing.T) {
	r := NewSubagentRail()

	cfg := &hschema.SubAgentConfig{} // 无显式 tools
	result := r.extractAgentTools(cfg, "unknown_agent")

	assert.Equal(t, "All tools", result)
}

// TestExtractAgentTools_DeepAgent实例 测试 DeepAgent 实例走 ability_manager 路径（M-06）
// Python: test_extract_agent_tools_deep_agent_instance
func TestExtractAgentTools_DeepAgent实例(t *testing.T) {
	r := NewSubagentRail()

	// DeepAgent 实例（非 SubAgentConfig），注册了两个工具
	agent := newFakeDeepAgentForTest()
	agent.am = &fakeAbilityManagerForTools{
		abilities: []cschema.Ability{
			tool.NewToolCard("bash", "执行命令", nil, nil),
			tool.NewToolCard("read_file", "读取文件", nil, nil),
		},
	}

	result := r.extractAgentTools(agent, "general-purpose")
	assert.Equal(t, "bash, read_file", result)
}

// TestExtractAgentTools_DeepAgent实例空列表回退 测试 DeepAgent 工具列表为空时回退已知默认（M-06）
// Python: ability_manager.cards 为空 → 落到 _KNOWN_AGENT_TOOLS
func TestExtractAgentTools_DeepAgent实例空列表回退(t *testing.T) {
	r := NewSubagentRail()

	// DeepAgent 实例但未注册任何工具
	agent := newFakeDeepAgentForTest()
	agent.am = &fakeAbilityManagerForTools{}

	// general-purpose 不在已知默认表内 → 最终回退 "All tools"
	result := r.extractAgentTools(agent, "general-purpose")
	assert.Equal(t, "All tools", result)
}

// TestExtractAgentTools_DeepAgent实例无管理器回退 测试 AbilityManager 为 nil 时不 panic（M-06）
func TestExtractAgentTools_DeepAgent实例无管理器回退(t *testing.T) {
	r := NewSubagentRail()

	// DeepAgent 实例但 am 为 nil（newFakeDeepAgentForTest 默认）
	agent := newFakeDeepAgentForTest()

	// SpecName 为 general-purpose，不在已知默认表内 → 回退 "All tools"
	result := r.extractAgentTools(agent, "general-purpose")
	assert.Equal(t, "All tools", result)
}

// TestSubagentRail_Init_无子代理跳过 测试无子代理时不注册工具
func TestSubagentRail_Init_无子代理跳过(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{} // 空 subagents

	err := r.Init(context.Background(), agent)

	require.NoError(t, err)
	assert.Empty(t, r.tools, "无子代理时不应注册工具")
}

// TestSubagentRail_Init_有子代理注册TaskTool 测试有子代理时注册 TaskTool
func TestSubagentRail_Init_有子代理注册TaskTool(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(
					agentschema.WithAgentName("explore_agent"),
				),
			},
		},
	}

	err := r.Init(context.Background(), agent)

	require.NoError(t, err)
	assert.Len(t, r.tools, 1, "有子代理时应注册 1 个 TaskTool")
}

// TestSubagentRail_BeforeModelCall_注入Section 测试注入 task_tool section
func TestSubagentRail_BeforeModelCall_注入Section(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName("explore_agent")),
			},
		},
	}

	err := r.Init(context.Background(), agent)
	require.NoError(t, err)

	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
	err = r.BeforeModelCall(context.Background(), cbc)

	require.NoError(t, err)
	assert.True(t, agent.builder.HasSection("task_tool"), "应注入 task_tool section")
}

// TestSubagentRail_BeforeModelCall_无工具跳过 测试无工具时不注入
func TestSubagentRail_BeforeModelCall_无工具跳过(t *testing.T) {
	r := NewSubagentRail()
	// 不调用 Init，tools 为空

	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
	err := r.BeforeModelCall(context.Background(), cbc)

	require.NoError(t, err)
}

// ──────────────────────────── 异步模式（enableAsyncSubagent） ────────────────────────────

// TestSubagentRail_Init_异步模式注册SessionTools 测试异步模式注册 3 个会话工具并设置 toolkit
// 对齐 Python: SubagentRail.init() enable_async_subagent=True 分支
func TestSubagentRail_Init_异步模式注册SessionTools(t *testing.T) {
	r := NewSubagentRail(WithEnableAsyncSubagent(true))
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(
					agentschema.WithAgentName("research_agent"),
				),
			},
		},
	}

	err := r.Init(context.Background(), agent)

	require.NoError(t, err)
	// 应注册 3 个会话工具：sessions_list / sessions_spawn / sessions_cancel
	assert.Len(t, r.tools, 3, "异步模式应注册 3 个 SessionTools")
	if len(r.tools) == 3 {
		assert.Equal(t, "sessions_list", r.tools[0].Card().Name)
		assert.Equal(t, "sessions_spawn", r.tools[1].Card().Name)
		assert.Equal(t, "sessions_cancel", r.tools[2].Card().Name)
	}
	// toolkit 应创建并注入 agent
	assert.NotNil(t, r.toolkit, "异步模式应创建 SessionToolkit")
	assert.Equal(t, r.toolkit, agent.sessionToolkit, "toolkit 应通过 SetSessionToolkit 注入 agent")
}

// TestSubagentRail_BeforeModelCall_异步模式注入SessionToolsSection 测试异步模式注入 session_tools 节
// 对齐 Python: SubagentRail.before_model_call() enable_async_subagent=True 分支
func TestSubagentRail_BeforeModelCall_异步模式注入SessionToolsSection(t *testing.T) {
	r := NewSubagentRail(WithEnableAsyncSubagent(true))
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName("research_agent")),
			},
		},
	}

	err := r.Init(context.Background(), agent)
	require.NoError(t, err)

	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
	err = r.BeforeModelCall(context.Background(), cbc)

	require.NoError(t, err)
	assert.True(t, agent.builder.HasSection("session_tools"), "应注入 session_tools section")
}

// TestSubagentRail_Uninit_异步模式清理 测试异步模式 Uninit 清空 toolkit 与工具
// 对齐 Python: SubagentRail.uninit() enable_async_subagent=True 分支
func TestSubagentRail_Uninit_异步模式清理(t *testing.T) {
	r := NewSubagentRail(WithEnableAsyncSubagent(true))
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName("research_agent")),
			},
		},
	}

	err := r.Init(context.Background(), agent)
	require.NoError(t, err)
	require.Len(t, r.tools, 3)
	require.NotNil(t, agent.sessionToolkit)

	err = r.Uninit(agent)
	require.NoError(t, err)

	assert.Empty(t, r.tools, "Uninit 后 tools 应清空")
	assert.Nil(t, r.toolkit, "Uninit 后 toolkit 应清空")
	assert.Nil(t, agent.sessionToolkit, "Uninit 后 agent 的 toolkit 应被置 nil")
}

// TestSubagentRail_Uninit_同步模式不清理toolkit 测试同步模式 Uninit 不触碰 toolkit
func TestSubagentRail_Uninit_同步模式不清理toolkit(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName("research_agent")),
			},
		},
	}

	err := r.Init(context.Background(), agent)
	require.NoError(t, err)
	require.Len(t, r.tools, 1)

	err = r.Uninit(agent)
	require.NoError(t, err)

	assert.Empty(t, r.tools, "Uninit 后 tools 应清空")
	assert.Nil(t, agent.sessionToolkit, "同步模式 Uninit 不应设置 toolkit（保持 nil）")
}

// TeardownTools 测试替身空实现（对齐 AbilityManagerInterface 扩张）。
func (f *fakeAbilityManagerForTools) TeardownTools() {}

// RemoveAbility 测试替身空实现（对齐 AbilityManagerInterface 扩张）。
func (f *fakeAbilityManagerForTools) RemoveAbility(names ...string) {}

// TestSubagentRail_RefreshAvailableAgents_热重载刷新文案 对齐 Python
// subagent_rail.py:177-216：卸掉子代理后 task_tool 描述不再广告旧成员。
func TestSubagentRail_RefreshAvailableAgents_热重载刷新文案(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(
					agentschema.WithAgentName("explore_agent"),
					agentschema.WithAgentDescription("探索代理"),
				),
			},
		},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	require.Len(t, r.tools, 1)
	card := r.tools[0].Card()
	require.Contains(t, card.Description, "explore_agent")

	// 模拟热卸载：config.subagents 清空后刷新
	agent.deepConfig.Subagents = nil
	r.RefreshAvailableAgents(agent)

	assert.NotContains(t, card.Description, "explore_agent",
		"刷新后 task_tool 描述不应再广告已卸载的子代理")
}

// TestSubagentRail_RefreshAvailableAgents_无工具无操作 对齐 Python :179-180
// （if not self.tools: return）。
func TestSubagentRail_RefreshAvailableAgents_无工具无操作(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{}
	// 无 Init：r.tools 为空，直接刷新不应 panic
	r.RefreshAvailableAgents(agent)
}

// TestSubagentRail_HasTools 对齐 extension_binder.py:333 的 tools 探测语义。
func TestSubagentRail_HasTools(t *testing.T) {
	r := NewSubagentRail()
	assert.False(t, r.HasTools())
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName("explore_agent")),
			},
		},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	assert.True(t, r.HasTools())
}

// ──────────────────────────── 辅助测试替身 ────────────────────────────

// recordingSessionForRail 最小 SessionFacade 替身，记录 UpdateState 写入。
type recordingSessionForRail struct {
	mu      sync.Mutex
	updates map[string]any
}

func newRecordingSessionForRail() *recordingSessionForRail {
	return &recordingSessionForRail{updates: make(map[string]any)}
}

func (s *recordingSessionForRail) GetSessionID() string { return "session-1" }
func (s *recordingSessionForRail) GetAgentID() string   { return "" }
func (s *recordingSessionForRail) GetTeamID() string    { return "" }
func (s *recordingSessionForRail) GetCacheIdentity() kv_cache.KVCacheIdentity {
	return kv_cache.KVCacheIdentity{}
}
func (s *recordingSessionForRail) GetParentSessionID() string { return "" }
func (s *recordingSessionForRail) UpdateState(data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range data {
		s.updates[k] = v
	}
}
func (s *recordingSessionForRail) GetState(_ state.StateKey) (any, error) {
	return nil, nil
}
func (s *recordingSessionForRail) DumpState() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]any, len(s.updates))
	for k, v := range s.updates {
		out[k] = v
	}
	return out
}
func (s *recordingSessionForRail) WriteStream(context.Context, any) error       { return nil }
func (s *recordingSessionForRail) WriteCustomStream(context.Context, any) error { return nil }
func (s *recordingSessionForRail) GetEnv(string, ...any) any                    { return nil }
func (s *recordingSessionForRail) Interact(context.Context, any) error          { return nil }
func (s *recordingSessionForRail) ClearSession(context.Context)                 {}
func (s *recordingSessionForRail) getStateRaw(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updates[key]
}

// fakeInteractiveQuery 非字符串交互查询替身（验证 query 非 str 时写 nil）。
type fakeInteractiveQuery struct{}

func (fakeInteractiveQuery) IsInteractiveInput() bool { return true }
func (fakeInteractiveQuery) PlainText() string        { return "interactive" }

// newRailTestSubagent 构造最小 SubAgentConfig。
func newRailTestSubagent(name string) hschema.SubagentSpec {
	return &hschema.SubAgentConfig{
		AgentCard: agentschema.NewAgentCard(agentschema.WithAgentName(name)),
	}
}

// findRailToolByName 按卡片名查找已注册工具。
func findRailToolByName(tools []tool.Tool, name string) tool.Tool {
	for _, t := range tools {
		if t != nil && t.Card() != nil && t.Card().Name == name {
			return t
		}
	}
	return nil
}

// TestSubagentRail_选项 校验 runtime/扩展/同步类型选项与模式判定优先级。
func TestSubagentRail_选项(t *testing.T) {
	r := NewSubagentRail(
		WithEnableSubagentRuntime(true),
		WithEnableAsyncSubagent(true),
		WithSynchronousSubagentTypes([]string{" code ", "", "  ", "explore"}),
		WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, lang string) string {
			return "ext:" + lang
		}),
	)
	assert.True(t, r.runtimeMode())
	assert.False(t, r.asyncMode(), "runtime 优先于 async")
	assert.Contains(t, r.synchronousSubagentTypes, "code")
	assert.Contains(t, r.synchronousSubagentTypes, "explore")
	assert.Len(t, r.synchronousSubagentTypes, 2)
	section := r.taskPromptExtension(nil, "cn")
	assert.Equal(t, "ext:cn", section)
}

// TestSubagentRail_Init_runtime仅注册六工具 校验 runtime 全量时注册 6 工具且不注册 task_tool。
func TestSubagentRail_Init_runtime仅注册六工具(t *testing.T) {
	r := NewSubagentRail(WithEnableSubagentRuntime(true))
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			newRailTestSubagent("code"),
			newRailTestSubagent("explore"),
		},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	require.Len(t, r.tools, 6)
	wantNames := []string{"subagent_spawn", "subagent_wait", "subagent_list", "subagent_send_input", "subagent_close", "subagent_resume"}
	for i, name := range wantNames {
		assert.Equal(t, name, r.tools[i].Card().Name)
	}
	assert.Nil(t, findRailToolByName(r.tools, "task_tool"))
	// spawn 描述仅包含 runtime 子代理
	spawn := findRailToolByName(r.tools, "subagent_spawn")
	require.NotNil(t, spawn)
	assert.Contains(t, spawn.Card().Description, "code")
	assert.Contains(t, spawn.Card().Description, "explore")
	// 未授权类型拒绝
	sess := newRecordingSessionForRail()
	_, err := spawn.Invoke(context.Background(), map[string]any{
		"subagent_type": "other", "task_description": "t", "display_name": "d", "role": "r",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available through subagent_spawn")
}

// TestSubagentRail_Init_runtime带同步覆盖 校验 runtime+sync 注册 6 工具 + task_tool(sync)。
func TestSubagentRail_Init_runtime带同步覆盖(t *testing.T) {
	r := NewSubagentRail(
		WithEnableSubagentRuntime(true),
		WithSynchronousSubagentTypes([]string{"sync_agent"}),
	)
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			newRailTestSubagent("runtime_agent"),
			newRailTestSubagent("sync_agent"),
		},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	require.Len(t, r.tools, 7)
	spawn := findRailToolByName(r.tools, "subagent_spawn")
	require.NotNil(t, spawn)
	assert.Contains(t, spawn.Card().Description, "runtime_agent")
	assert.NotContains(t, spawn.Card().Description, "sync_agent")
	taskTool := findRailToolByName(r.tools, "task_tool")
	require.NotNil(t, taskTool)
	assert.Contains(t, taskTool.Card().Description, "sync_agent")
	assert.NotContains(t, taskTool.Card().Description, "runtime_agent")
	// task_tool 仅允许 sync 类型
	sess := newRecordingSessionForRail()
	_, err := taskTool.Invoke(context.Background(), map[string]any{
		"subagent_type": "runtime_agent", "task_description": "t",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available through task_tool")
}

// TestSubagentRail_Init_同步模式允许集合 校验 sync 模式 task_tool 允许全部已配置类型。
func TestSubagentRail_Init_同步模式允许集合(t *testing.T) {
	r := NewSubagentRail()
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{newRailTestSubagent("explore_agent")},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	require.Len(t, r.tools, 1)
	sess := newRecordingSessionForRail()
	_, err := r.tools[0].Invoke(context.Background(), map[string]any{
		"subagent_type": "plan_agent", "task_description": "t",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available through task_tool")
}

// TestSubagentRail_BeforeModelCall_runtime矩阵 校验 runtime 模式提示段增删与扩展前缀规则。
func TestSubagentRail_BeforeModelCall_runtime矩阵(t *testing.T) {
	t.Run("runtime 无 task_tool 注入前缀并移除 task 段", func(t *testing.T) {
		r := NewSubagentRail(
			WithEnableSubagentRuntime(true),
			WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, _ string) string {
				return "EXT-RUNTIME"
			}),
		)
		agent := newFakeDeepAgentForTest()
		agent.builder.SetLanguage("en")
		agent.deepConfig = &hschema.DeepAgentConfig{
			Subagents: []hschema.SubagentSpec{newRailTestSubagent("code")},
		}
		require.NoError(t, r.Init(context.Background(), agent))
		agent.builder.AddSection(hsections.BuildTaskSection("en", ""))
		cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
		require.NoError(t, r.BeforeModelCall(context.Background(), cbc))
		assert.False(t, agent.builder.HasSection(hsections.SectionTaskTool))
		section := agent.builder.GetSection(hsections.SectionSubagentTools)
		require.NotNil(t, section)
		want := strings.TrimRightFunc(hsections.BuildTaskSystemPrompt("en"), func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\r' || r == '\n'
		}) + "\n\n" + strings.TrimLeftFunc(
			hsections.BuildSubagentToolsSection("en", "EXT-RUNTIME").Content["en"],
			func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' },
		)
		assert.Equal(t, want, section.Content["en"])
	})

	t.Run("runtime+sync 同时存在保留两段且扩展只进 task 段", func(t *testing.T) {
		r := NewSubagentRail(
			WithEnableSubagentRuntime(true),
			WithSynchronousSubagentTypes([]string{"sync_agent"}),
			WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, _ string) string {
				return "EXT-SYNC"
			}),
		)
		agent := newFakeDeepAgentForTest()
		agent.deepConfig = &hschema.DeepAgentConfig{
			Subagents: []hschema.SubagentSpec{
				newRailTestSubagent("runtime_agent"),
				newRailTestSubagent("sync_agent"),
			},
		}
		require.NoError(t, r.Init(context.Background(), agent))
		agent.builder.AddSection(hsections.BuildSubagentToolsSection("cn", ""))
		cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
		require.NoError(t, r.BeforeModelCall(context.Background(), cbc))
		assert.True(t, agent.builder.HasSection(hsections.SectionSubagentTools))
		assert.True(t, agent.builder.HasSection(hsections.SectionTaskTool))
		taskSection := agent.builder.GetSection(hsections.SectionTaskTool)
		require.NotNil(t, taskSection)
		assert.Equal(t, hsections.BuildTaskSection("cn", "EXT-SYNC").Content["cn"], taskSection.Content["cn"])
		subSection := agent.builder.GetSection(hsections.SectionSubagentTools)
		require.NotNil(t, subSection)
		assert.Equal(t, hsections.BuildSubagentToolsSection("cn", "").Content["cn"], subSection.Content["cn"])
	})

	t.Run("runtime 仅 sync task 时移除 subagent 段并注入带扩展 task 段", func(t *testing.T) {
		r := NewSubagentRail(
			WithEnableSubagentRuntime(true),
			WithSynchronousSubagentTypes([]string{"sync_agent"}),
			WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, _ string) string {
				return "EXT-ONLY-SYNC"
			}),
		)
		agent := newFakeDeepAgentForTest()
		agent.deepConfig = &hschema.DeepAgentConfig{
			Subagents: []hschema.SubagentSpec{newRailTestSubagent("sync_agent")},
		}
		require.NoError(t, r.Init(context.Background(), agent))
		require.Len(t, r.tools, 1)
		agent.builder.AddSection(hsections.BuildSubagentToolsSection("cn", ""))
		cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
		require.NoError(t, r.BeforeModelCall(context.Background(), cbc))
		assert.False(t, agent.builder.HasSection(hsections.SectionSubagentTools))
		taskSection := agent.builder.GetSection(hsections.SectionTaskTool)
		require.NotNil(t, taskSection)
		assert.Equal(t, hsections.BuildTaskSection("cn", "EXT-ONLY-SYNC").Content["cn"], taskSection.Content["cn"])
	})
}

// TestSubagentRail_BeforeModelCall_同步扩展 校验 sync 模式 task 段扩展注入。
func TestSubagentRail_BeforeModelCall_同步扩展(t *testing.T) {
	calls := 0
	r := NewSubagentRail(WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, lang string) string {
		calls++
		return "EXT-SYNC-" + lang
	}))
	agent := newFakeDeepAgentForTest()
	agent.builder.SetLanguage("en")
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{newRailTestSubagent("explore_agent")},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
	require.NoError(t, r.BeforeModelCall(context.Background(), cbc))
	assert.Equal(t, 1, calls)
	section := agent.builder.GetSection(hsections.SectionTaskTool)
	require.NotNil(t, section)
	assert.Equal(t, hsections.BuildTaskSection("en", "EXT-SYNC-en").Content["en"], section.Content["en"])
}

// TestSubagentRail_BeforeModelCall_异步不调用扩展 校验 async 模式只注入 session 段且不调扩展。
func TestSubagentRail_BeforeModelCall_异步不调用扩展(t *testing.T) {
	calls := 0
	r := NewSubagentRail(
		WithEnableAsyncSubagent(true),
		WithTaskPromptExtension(func(_ *agentinterfaces.AgentCallbackContext, _ string) string {
			calls++
			return "EXT"
		}),
	)
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{newRailTestSubagent("explore_agent")},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	cbc := agentinterfaces.NewAgentCallbackContext(nil, nil, nil)
	require.NoError(t, r.BeforeModelCall(context.Background(), cbc))
	assert.Equal(t, 0, calls)
	assert.True(t, agent.builder.HasSection(hsections.SectionSessionTools))
}

// TestSubagentRail_RefreshAvailableAgents_runtime 校验 runtime 刷新描述与允许集合。
func TestSubagentRail_RefreshAvailableAgents_runtime(t *testing.T) {
	r := NewSubagentRail(
		WithEnableSubagentRuntime(true),
		WithSynchronousSubagentTypes([]string{"sync_a"}),
	)
	agent := newFakeDeepAgentForTest()
	agent.deepConfig = &hschema.DeepAgentConfig{
		Subagents: []hschema.SubagentSpec{
			newRailTestSubagent("runtime_a"),
			newRailTestSubagent("sync_a"),
		},
	}
	require.NoError(t, r.Init(context.Background(), agent))
	spawn := findRailToolByName(r.tools, "subagent_spawn")
	taskTool := findRailToolByName(r.tools, "task_tool")
	require.NotNil(t, spawn)
	require.NotNil(t, taskTool)
	require.Contains(t, spawn.Card().Description, "runtime_a")
	require.NotContains(t, spawn.Card().Description, "sync_a")

	// 热更新配置：新配置两类均不再命中 sync 名单 → 全进 runtime，sync 为空
	agent.deepConfig.Subagents = []hschema.SubagentSpec{
		newRailTestSubagent("runtime_b"),
		newRailTestSubagent("sync_b"),
	}
	r.RefreshAvailableAgents(agent)
	assert.Contains(t, spawn.Card().Description, "runtime_b")
	assert.Contains(t, spawn.Card().Description, "sync_b")
	assert.NotContains(t, spawn.Card().Description, "runtime_a")
	assert.NotContains(t, taskTool.Card().Description, "runtime_b")

	sess := newRecordingSessionForRail()
	// 旧 runtime 类型不再允许
	_, err := spawn.Invoke(context.Background(), map[string]any{
		"subagent_type": "runtime_a", "task_description": "t", "display_name": "d", "role": "r",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available through subagent_spawn")
	// 新 runtime 类型通过允许校验（随后因控制表缺失失败）
	_, err = spawn.Invoke(context.Background(), map[string]any{
		"subagent_type": "runtime_b", "task_description": "t", "display_name": "d", "role": "r",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "not available through subagent_spawn")
	// sync 名单为空 → task_tool 拒绝全部
	_, err = taskTool.Invoke(context.Background(), map[string]any{
		"subagent_type": "sync_a", "task_description": "t",
	}, tool.WithToolSession(sess))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available through task_tool")
}

// TestSubagentRail_RefreshAvailableAgents_sync与async 校验非 runtime 模式下刷新描述与允许集合。
func TestSubagentRail_RefreshAvailableAgents_sync与async(t *testing.T) {
	t.Run("sync 模式", func(t *testing.T) {
		r := NewSubagentRail()
		agent := newFakeDeepAgentForTest()
		agent.deepConfig = &hschema.DeepAgentConfig{
			Subagents: []hschema.SubagentSpec{newRailTestSubagent("explore_agent")},
		}
		require.NoError(t, r.Init(context.Background(), agent))
		agent.deepConfig.Subagents = []hschema.SubagentSpec{newRailTestSubagent("plan_agent")}
		r.RefreshAvailableAgents(agent)
		card := r.tools[0].Card()
		assert.Contains(t, card.Description, "plan_agent")
		assert.NotContains(t, card.Description, "explore_agent")
		sess := newRecordingSessionForRail()
		_, err := r.tools[0].Invoke(context.Background(), map[string]any{
			"subagent_type": "explore_agent", "task_description": "t",
		}, tool.WithToolSession(sess))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not available through task_tool")
	})

	t.Run("async 模式", func(t *testing.T) {
		r := NewSubagentRail(WithEnableAsyncSubagent(true))
		agent := newFakeDeepAgentForTest()
		agent.deepConfig = &hschema.DeepAgentConfig{
			Subagents: []hschema.SubagentSpec{newRailTestSubagent("explore_agent")},
		}
		require.NoError(t, r.Init(context.Background(), agent))
		agent.deepConfig.Subagents = []hschema.SubagentSpec{newRailTestSubagent("plan_agent")}
		r.RefreshAvailableAgents(agent)
		spawn := findRailToolByName(r.tools, "sessions_spawn")
		require.NotNil(t, spawn)
		assert.Contains(t, spawn.Card().Description, "plan_agent")
		assert.NotContains(t, spawn.Card().Description, "explore_agent")
		sess := newRecordingSessionForRail()
		_, err := spawn.Invoke(context.Background(), map[string]any{
			"subagent_type": "explore_agent", "task_description": "t",
		}, tool.WithToolSession(sess))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not available through sessions_spawn")
	})
}

// TestSubagentRail_RefreshAvailableAgents_包含subagent_spawn 校验刷新名单含 subagent_spawn。
func TestSubagentRail_RefreshAvailableAgents_包含subagent_spawn(t *testing.T) {
	_, ok := refreshableAgentToolNames["subagent_spawn"]
	assert.True(t, ok)
}

// TestSubagentRail_BeforeInvoke_写入期限与查询 校验 BeforeInvoke 从 run_context.extra 与 inputs.query 写状态。
func TestSubagentRail_BeforeInvoke_写入期限与查询(t *testing.T) {
	r := NewSubagentRail()
	sess := newRecordingSessionForRail()
	inputs := &agentinterfaces.InvokeInputs{
		Query: agentinterfaces.NewInvokeQueryString("hello query"),
		RunContext: &agentinterfaces.RunContext{
			Extra: map[string]any{"execution_deadline_at": 123.5},
		},
	}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, sess)
	require.NoError(t, r.BeforeInvoke(context.Background(), cbc))
	assert.Equal(t, 123.5, sess.getStateRaw(hsubagent.ExecutionDeadlineStateKey))
	assert.Equal(t, "hello query", sess.getStateRaw(hsubagent.BrowserParentQueryStateKey))

	// TaskIterationInputs 同样支持
	sess2 := newRecordingSessionForRail()
	iterInputs := &agentinterfaces.TaskIterationInputs{
		Query: "iter query",
		RunContext: &agentinterfaces.RunContext{
			Extra: map[string]any{"execution_deadline_at": int64(99)},
		},
	}
	cbc2 := agentinterfaces.NewAgentCallbackContext(nil, iterInputs, sess2)
	require.NoError(t, r.BeforeInvoke(context.Background(), cbc2))
	assert.Equal(t, int64(99), sess2.getStateRaw(hsubagent.ExecutionDeadlineStateKey))
	assert.Equal(t, "iter query", sess2.getStateRaw(hsubagent.BrowserParentQueryStateKey))
}

// TestSubagentRail_BeforeInvoke_非法值写nil 校验非数值/非正数期限与非字符串查询均写 nil。
func TestSubagentRail_BeforeInvoke_非法值写nil(t *testing.T) {
	r := NewSubagentRail()
	cases := []struct {
		name     string
		deadline any
		query    agentinterfaces.InvokeQuery
	}{
		{"期限为字符串", "123", agentinterfaces.NewInvokeQueryString("q")},
		{"期限为负数", -1.0, agentinterfaces.NewInvokeQueryString("q")},
		{"期限为零", 0, agentinterfaces.NewInvokeQueryString("q")},
		{"期限为布尔", true, agentinterfaces.NewInvokeQueryString("q")},
		{"查询为交互输入", 10.0, fakeInteractiveQuery{}},
		{"查询为nil", 10.0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := newRecordingSessionForRail()
			inputs := &agentinterfaces.InvokeInputs{
				Query: tc.query,
				RunContext: &agentinterfaces.RunContext{
					Extra: map[string]any{"execution_deadline_at": tc.deadline},
				},
			}
			cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, sess)
			require.NoError(t, r.BeforeInvoke(context.Background(), cbc))
			if tc.name == "查询为交互输入" || tc.name == "查询为nil" {
				assert.Equal(t, 10.0, sess.getStateRaw(hsubagent.ExecutionDeadlineStateKey))
			} else {
				assert.Nil(t, sess.getStateRaw(hsubagent.ExecutionDeadlineStateKey))
			}
			if tc.query == nil || tc.name == "查询为交互输入" {
				assert.Nil(t, sess.getStateRaw(hsubagent.BrowserParentQueryStateKey))
			} else {
				assert.Equal(t, "q", sess.getStateRaw(hsubagent.BrowserParentQueryStateKey))
			}
			if _, ok := sess.updates[hsubagent.ExecutionDeadlineStateKey]; !ok {
				t.Fatal("应写入 execution deadline 状态键")
			}
			if _, ok := sess.updates[hsubagent.BrowserParentQueryStateKey]; !ok {
				t.Fatal("应写入 browser parent query 状态键")
			}
		})
	}
}

// TestSubagentRail_BeforeInvoke_无会话与空上下文 校验 session 缺失/上下文缺失安全返回。
func TestSubagentRail_BeforeInvoke_无会话与空上下文(t *testing.T) {
	r := NewSubagentRail()
	assert.NoError(t, r.BeforeInvoke(context.Background(), nil))
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil)
	assert.NoError(t, r.BeforeInvoke(context.Background(), cbc))
}

// TestSubagentRail_GetCallbacks_包含BeforeInvoke 校验回调映射包含 BeforeInvoke 并可通过回调调用。
func TestSubagentRail_GetCallbacks_包含BeforeInvoke(t *testing.T) {
	r := NewSubagentRail()
	callbacks := r.GetCallbacks()
	fn, ok := callbacks[agentinterfaces.CallbackBeforeInvoke]
	require.True(t, ok, "回调映射应包含 BeforeInvoke")
	sess := newRecordingSessionForRail()
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{
		Query: agentinterfaces.NewInvokeQueryString("cb"),
		RunContext: &agentinterfaces.RunContext{
			Extra: map[string]any{"execution_deadline_at": 7.0},
		},
	}, sess)
	require.NoError(t, fn(context.Background(), cbc))
	assert.Equal(t, 7.0, sess.getStateRaw(hsubagent.ExecutionDeadlineStateKey))
	assert.Equal(t, "cb", sess.getStateRaw(hsubagent.BrowserParentQueryStateKey))
}

// TestSubagentRail_Uninit_runtime异步释放控制表 校验 runtime 模式 Uninit 异步调用释放且不阻塞。
func TestSubagentRail_Uninit_runtime异步释放控制表(t *testing.T) {
	r := NewSubagentRail(WithEnableSubagentRuntime(true))
	agent := newFakeDeepAgentForTest()
	agent.releaseAllCh = make(chan string, 1)
	require.NoError(t, r.Uninit(agent))
	select {
	case reason := <-agent.releaseAllCh:
		assert.Equal(t, "rail_uninit", reason)
	case <-time.After(1 * time.Second):
		t.Fatal("runtime 模式 Uninit 应异步调用 ReleaseAllSubagentControls")
	}
}
