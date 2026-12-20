//go:build integration && llm

package real_llm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/skills"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryContextChainRealSuite 22.8 真链实证套件：轨迹采集→归档→22.8 投影
// →演化触发全链（单 agent / SkillCreateRail / SkillEvolutionRail 双入口 / 团队变体）。
// 对齐 spec: docs/superpowers/specs/2026-12-20-22.8-context-chain-rebuild-design.md §2.2。
// 运行方式: go test -tags="sqlite_fts5 test integration llm" ./tests/integration/real_llm/ -run TrajectoryContextChain
type TrajectoryContextChainRealSuite struct {
	isuite.RealLLMSuite
}

// evoAgentFixture 一次用例的装配产物（agent + 归档 store + 演进 rail）。
type evoAgentFixture struct {
	ctx          context.Context
	agent        *harness.DeepAgent
	archiveStore *trajectory.InMemoryTrajectoryStore
	skillRail    *evolution.SkillEvolutionRail
	skillsDir    string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTrajectoryContextChainRealSuite 套件入口。
func TestTrajectoryContextChainRealSuite(t *testing.T) {
	suite.Run(t, new(TrajectoryContextChainRealSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// demandSpanProcessorOf 取进程级 trajectory span processor（deep_adapter_rails.go
// demandSpanProcessorOf 同款：demand 单例 + 类型断言）。
func demandSpanProcessorOf() *trajectory.TrajectorySpanProcessor {
	if p := demand.GetTrajectorySpanProcessor(); p != nil {
		if tp, ok := p.(*trajectory.TrajectorySpanProcessor); ok {
			return tp
		}
	}
	return nil
}

// evoAgentConfigurer 把 DeepAgent 适配成 evolution.EvolutionConfigurableAgent。
// DeepAgent.RegisterRail 带 variadic callback option（超过窄接口面）；
// 本适配器丢弃选项（注册无回调选项，与生产适配语义等价）。
type evoAgentConfigurer struct {
	inner *harness.DeepAgent
}

func (w evoAgentConfigurer) FindRailsByType(railTypes ...reflect.Type) []agentinterfaces.AgentRail {
	return w.inner.FindRailsByType(railTypes...)
}

func (w evoAgentConfigurer) AddRail(rail agentinterfaces.AgentRail) {
	w.inner.AddRail(rail)
}

func (w evoAgentConfigurer) StripRailsByType(railTypes ...reflect.Type) int {
	return w.inner.StripRailsByType(railTypes...)
}

func (w evoAgentConfigurer) PendingRails() []agentinterfaces.AgentRail {
	return w.inner.PendingRails()
}

func (w evoAgentConfigurer) RemovePendingRail(rail agentinterfaces.AgentRail) {
	w.inner.RemovePendingRail(rail)
}

func (w evoAgentConfigurer) RegisterRail(ctx context.Context, rail agentinterfaces.AgentRail) error {
	return w.inner.RegisterRail(ctx, rail)
}

// newEvolutionAgent 装配带演进 rails 的 DeepAgent（生产装配链：harness.CreateDeepAgent
// + evolution.ConfigureSkillEvolution + TrajectoryRail 归档轨道，processor 走 demand 单例）。
// signalTrigger=false：run_evolution 进门即 return，采集/投影/归档面先行验证。
func (s *TrajectoryContextChainRealSuite) newEvolutionAgent(sessionID string, signalTrigger bool) *evoAgentFixture {
	s.T().Helper()

	model, err := s.NewRealModel()
	s.Require().NoError(err, "创建真实 Model 失败")

	ctx, cancel := context.WithTimeout(s.Ctx, 5*time.Minute)
	s.T().Cleanup(cancel)

	card := agentschema.NewAgentCard(
		agentschema.WithAgentID(sessionID),
		agentschema.WithAgentName("E2E228ChainAgent"),
	)
	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Card:          card,
		Model:         model,
		MaxIterations: 3,
	})
	s.Require().NoError(err, "创建 DeepAgent 失败")

	proc := demandSpanProcessorOf()
	s.Require().NotNil(proc, "进程级 trajectory span processor 应已构造")

	// 观测 acquire（对齐 Python OR 门语义：订阅收 span 依赖 processor 挂进
	// 全局 provider——agent 级直调不经 SyncAgentObservability，测试显式 acquire）。
	if _, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled:    true,
		Exporter:   "file",
		SampleRate: 1.0,
		TracesDir:  filepath.Join(s.T().TempDir(), "traces"),
	}); err != nil {
		s.Require().NoError(err, "观测 acquire 失败")
	}

	skillsDir := s.T().TempDir()

	// 演进 rail（生产装配 API：configuration.go ConfigureSkillEvolution；
	// DeepAgent 经 evoAgentConfigurer 适配窄接口）
	configurer := evoAgentConfigurer{inner: agent}
	s.Require().NoError(evolution.ConfigureSkillEvolution(configurer,
		[]string{skillsDir}, model, s.RealModelConfig.ModelName, proc,
		false, nil, true, "cn", signalTrigger, false, nil),
		"装配 SkillEvolutionRail 失败")
	rails := agent.FindRailsByType(reflect.TypeOf(&evolution.SkillEvolutionRail{}))
	s.Require().Len(rails, 1, "SkillEvolutionRail 应已注册")

	// 归档轨道（TrajectoryRail，InMemory store 便于断言；订阅面由基类
	// scopeProcessor() 直取 demand 单例，无需注入）
	archiveRail := evolution.NewTrajectoryRail(
		evolution.WithTrajectoryStore(trajectory.NewInMemoryTrajectoryStore()),
	)
	archiveStore, ok := archiveRail.TrajectoryStore().(*trajectory.InMemoryTrajectoryStore)
	s.Require().True(ok, "归档 store 应为 InMemory 形态")
	agent.AddRail(archiveRail)

	return &evoAgentFixture{
		ctx:          ctx,
		agent:        agent,
		archiveStore: archiveStore,
		skillRail:    rails[0].(*evolution.SkillEvolutionRail),
		skillsDir:    skillsDir,
	}
}

// invokeOnce 用固定 session 跑一轮真链对话。
func (s *TrajectoryContextChainRealSuite) invokeOnce(fix *evoAgentFixture, sessionID, query string) {
	s.T().Helper()

	sess := session.NewSession(
		session.WithSessionID(sessionID),
		session.WithEnvs(map[string]any{}),
	)
	s.Require().NoError(sess.PreRun(fix.ctx))

	// 根 span 接线对齐 Python RSI case_backend 运行方先例（open_agent_run_span
	// 在跑 agent 前显式开启）：无根 span 则 OtelCallbackHandler 跳过 LLM/tool
	// span 创建（run_span.go 机制），订阅面因此收不到 span。
	runCtx, rootSpan := obssetup.OpenAgentRunSpan(fix.ctx, sessionID, "agent", "", "", "", 0, nil)
	answer := ""
	var runErr error
	defer func() { obssetup.CloseAgentRunSpan(rootSpan, sessionID, &answer, runErr, "", "") }()

	result, err := fix.agent.Invoke(runCtx, map[string]any{"query": query},
		agentinterfaces.WithSession(sess))
	runErr = err
	if err == nil && result != nil {
		if out, ok := result["output"].(string); ok {
			answer = out
		}
	}
	s.Require().NoError(err, "Agent 运行失败")
}

// latestArchive 取归档 store 最新一份轨迹（无归档时失败）。
func (s *TrajectoryContextChainRealSuite) latestArchive(fix *evoAgentFixture) *trajectory.Trajectory {
	s.T().Helper()

	archives, err := fix.archiveStore.Query("", "", "", "", "", "")
	s.Require().NoError(err, "读归档 store 失败")
	s.Require().NotEmpty(archives, "归档 store 应已落盘轨迹")
	return archives[len(archives)-1]
}

// writeSkill 在 skillsDir 下预置一个 minimal regular skill。
func (s *TrajectoryContextChainRealSuite) writeSkill(skillsDir, name string) {
	s.T().Helper()

	dir := filepath.Join(skillsDir, name)
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	content := fmt.Sprintf("---\nname: %s\ndescription: e2e target skill for 22.8 real-llm suite\n---\n\n# %s\n\nBaseline content for evolution.\n", name, name)
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
}

// ──────────────────────────── 用例 ────────────────────────────

// Test真实LLM_轨迹全链_采集归档投影 spec §2.2 用例一：
// 真实会话轮 → span 采集（22.6 processor 订阅）→ TrajectoryRail 归档
// → 22.8 投影（上下文链重建：窗口回放/去重/压缩轮跳过）。
// signalTrigger=false：演化不触发（触发面在用例三/四验）。
func (s *TrajectoryContextChainRealSuite) Test真实LLM_轨迹全链_采集归档投影() {
	s.SkipIfNoRealLLM()

	fix := s.newEvolutionAgent("e2e_228_chain", false)
	s.invokeOnce(fix, "e2e_228_chain_session", "用一句话说明什么是幂等性。")

	// ①归档：TrajectoryRail.AfterInvoke 落 store
	arch := s.latestArchive(fix)
	s.Require().NotNil(arch.SessionID(), "归档应携带会话归属")

	s.Assert().Equal("e2e_228_chain_session", *arch.SessionID(), "归档应归属本会话")

	// ②采集：归档轨迹含 llm 类 span（采集链把会话 span 送进 builder）
	spans := trajectory.IterSpans(arch.ToOTLP())
	s.Assert().NotEmpty(spans, "归档轨迹应含 span")

	hasLLM := false
	for _, span := range spans {
		if trajectory.SpanCategory(span) == "llm" {
			hasLLM = true
			break
		}
	}
	s.Assert().True(hasLLM, "采集链应捕获 llm 类 span")

	// ③投影：22.8 上下文链重建。临时探针：回放 issues 与 byInference 大小
	for _, sp := range trajectory.IterSpans(arch.ToOTLP()) {
		if sp["name"] == "context.window.commit" {
			attrs := trajectory.SpanAttributes(sp)
			raw := fmt.Sprint(attrs["uapclaw.trajectory.payload"])
			s.T().Logf("COMMIT payload raw (first 600): %s", raw[:min(600, len(raw))])
		}
	}
	replay := trajectory.ReplayWindows(arch.ToOTLP())
	s.T().Logf("REPLAY issues=%v byInference=%d windows=%d", replay.Issues,
		len(replay.ByInference), len(replay.Windows))
	messages, issues, perr := trajectory.ProjectTrajectoryMessages(arch, nil, false)
	s.Require().NoError(perr, "投影不应报错")
	var missingWindow bool
	for _, issue := range issues {
		if issue["code"] == "missing_context_window" {
			missingWindow = true
		}
	}
	if missingWindow {
		// 回退路径：raw prompt 原样投影（system 保留），issue 如实报告
		s.T().Logf("采集面缺窗口 commit：投影走 raw prompt 回退（issue 如实报告）")
	} else {
		s.T().Logf("窗口 commit 链完整：投影走回放路径")
	}
	s.Require().NotEmpty(messages, "投影消息不应为空")
	s.Assert().Equal("assistant", messages[len(messages)-1]["role"], "投影末消息应为模型回复")

	// ④复述去重：completion/工具结果被窗口复述时只保留一份——
	// 单轮简单对话中 user 消息不应重复堆积
	userCount := 0
	for _, m := range messages {
		if m["role"] == "user" {
			userCount++
		}
	}
	s.Assert().LessOrEqual(userCount, 2, "user 消息不应因窗口复述重复堆积（实际 %d 条）", userCount)
}

// Test真实LLM_技能创建信号_装配与采集 spec §2.2 用例二：
// SkillCreateRail（确定性阈值检测，非 LLM 判信号）装配后，
// 真实会话轮内信号检测链执行且不 panic；轨迹经同一 processor 采集。
func (s *TrajectoryContextChainRealSuite) Test真实LLM_技能创建信号_装配与采集() {
	s.SkipIfNoRealLLM()

	fix := s.newEvolutionAgent("e2e_228_create", false)

	createRail := skills.NewSkillCreateRail(fix.skillsDir,
		skills.WithSkillCreateAutoTrigger(true),
		skills.WithSkillCreateLanguage("cn"),
		skills.WithSkillCreateTrajectorySpanProcessor(demandSpanProcessorOf()),
	)
	fix.agent.AddRail(createRail)

	found := fix.agent.FindRailsByType(reflect.TypeOf(&skills.SkillCreateRail{}))
	s.Require().Len(found, 1, "SkillCreateRail 应已注册")
	s.Assert().True(found[0].(*skills.SkillCreateRail).AutoTrigger(), "自动检测应开启")

	// 真实会话：产出一小段可复用方法（确定性窗口指标有真实输入）
	s.invokeOnce(fix, "e2e_228_create_session", "用两句话总结：写 Go 单测时如何用 t.TempDir 隔离文件系统状态。")

	// 同一 processor 采集面闭合：归档轨迹已产出
	s.latestArchive(fix)
}

// Test真实LLM_技能演进_手动入口 spec §2.2 用例四（先验手动，确定性最高）：
// signalTrigger=false 默认形态下被动检测关闭；
// evolve_from_external_signals 手动入口喂归因信号 → optimizer+审批链走通。
func (s *TrajectoryContextChainRealSuite) Test真实LLM_技能演进_手动入口() {
	s.SkipIfNoRealLLM()

	fix := s.newEvolutionAgent("e2e_228_evo", false)
	s.Assert().False(fix.skillRail.AutoScan(), "signal_trigger=false 时被动检测应关闭")

	// 预置目标技能（evolve_from_signals 要求技能已存在且为 regular skill）
	target := "evo_target_skill"
	s.writeSkill(fix.skillsDir, target)
	s.Assert().True(fix.skillRail.EvolutionStore().SkillExists(fix.ctx, target), "预置技能应可见")

	// 真实会话（围绕该技能的问题，作为演化上下文）
	s.invokeOnce(fix, "e2e_228_evo_session",
		fmt.Sprintf("简要说明技能 %s 的用途：它用于 e2e 演化目标验证。", target))

	// 手动入口：外部归因信号 → 标准 optimizer + 审批链
	skillName := target
	signals := []*signal.EvolutionSignal{
		{
			SignalType: "user_correction",
			Section:    "Examples",
			Excerpt:    "示例应补充 t.TempDir 用法",
			SkillName:  &skillName,
		},
	}
	arch := s.latestArchive(fix)
	messages, _, perr := trajectory.ProjectTrajectoryMessages(arch, nil, false)
	s.Require().NoError(perr, "投影不应报错")
	result := fix.skillRail.EvolveFromExternalSignals(fix.ctx, signals, messages, arch, "补充示例", nil)
	s.Assert().NotEmpty(result.Status, "外部演进应返回状态")
	s.T().Logf("外部演进结果: skill=%s status=%s message=%s", result.SkillName, result.Status, result.Message)
	s.Assert().Equal(target, result.SkillName, "外部演进应命中目标技能")
}

// Test真实LLM_技能演进_被动检测 spec §2.2 用例三（smoke）：
// signalTrigger=true 时被动检测链开启；真 LLM 信号检测非确定性，
// 断言限定在结构性面（AutoScan 开启 + 触发链无错误），产物深验由用例四承担。
func (s *TrajectoryContextChainRealSuite) Test真实LLM_技能演进_被动检测() {
	s.SkipIfNoRealLLM()

	fix := s.newEvolutionAgent("e2e_228_passive", true)
	s.Assert().True(fix.skillRail.AutoScan(), "signal_trigger=true 时被动检测应开启")

	target := "evo_passive_skill"
	s.writeSkill(fix.skillsDir, target)

	s.invokeOnce(fix, "e2e_228_passive_session",
		"写一个两行的 Go 错误包装惯用例（fmt.Errorf %w）。")

	// 触发链无错误 + 采集链闭合（归档存在）
	s.latestArchive(fix)
}

// Test真实LLM_团队变体_装配与真链会话 spec §2.2 用例五（smoke）：
// team=true 装配 TeamSkillEvolutionRail（15.24c 装配链），真链单轮跑通；
// 团队全流程深验由 15.24d mock e2e + 整服务套件（web 包）承担。
func (s *TrajectoryContextChainRealSuite) Test真实LLM_团队变体_装配与真链会话() {
	s.SkipIfNoRealLLM()

	// 独立 agent：ConfigureSkillEvolution 跨模式（regular→team）互斥，
	// 团队变体从零装配
	fix := s.newEvolutionAgent("e2e_228_team", false)
	fix.agent.StripRailsByType(reflect.TypeOf(&evolution.SkillEvolutionRail{}),
		reflect.TypeOf(&evolution.EvolutionInterruptRail{}))

	model, err := s.NewRealModel()
	s.Require().NoError(err)
	s.Require().NoError(evolution.ConfigureSkillEvolution(evoAgentConfigurer{inner: fix.agent},
		[]string{fix.skillsDir}, model, s.RealModelConfig.ModelName, demandSpanProcessorOf(),
		true, nil, true, "cn", false, false, nil),
		"装配 TeamSkillEvolutionRail 失败")

	teamRails := fix.agent.FindRailsByType(reflect.TypeOf(&evolution.TeamSkillEvolutionRail{}))
	s.Assert().Len(teamRails, 1, "TeamSkillEvolutionRail 应已注册")

	s.invokeOnce(fix, "e2e_228_team_session", "回复两个字：收到。")
	s.latestArchive(fix)
}
