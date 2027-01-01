package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonconfig "github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	skillsruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
)

type ttseRecordingDetector struct {
	mu              sync.Mutex
	models          []string
	updateCallCount int
	outcome         ttse.SuccessOutcome
}

func (d *ttseRecordingDetector) Detect(context.Context, *trajectory.Trajectory, []map[string]any, map[string]any, *ttse.SuccessDetectContext) (ttse.SuccessOutcome, error) {
	return d.outcome, nil
}

func (d *ttseRecordingDetector) UpdateLLM(_ *llm.Model, model string) {
	d.mu.Lock()
	d.updateCallCount++
	d.models = append(d.models, model)
	d.mu.Unlock()
}

func (d *ttseRecordingDetector) lastModel() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.models) == 0 {
		return ""
	}
	return d.models[len(d.models)-1]
}

func installGlobalTTSEConfig(t *testing.T, enabled bool) {
	t.Helper()
	old := hooks.GetGlobalConfigForScope()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	body := fmt.Sprintf("react:\n  ttse:\n    enabled: %t\n", enabled)
	require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o600))
	cfg, err := commonconfig.New(cfgPath)
	require.NoError(t, err)
	hooks.RegisterConfig(cfg)
	t.Cleanup(func() {
		if old != nil {
			hooks.RegisterConfig(old)
		} else {
			hooks.ResetGlobalConfigForTest()
		}
	})
}

func TestResolveTTSEConfig_全局与runtime覆盖(t *testing.T) {
	base := map[string]any{"react": map[string]any{"ttse": map[string]any{
		"enabled": true, "evolve_enabled": true, "consult_top_k": 8,
	}}}
	runtime := map[string]any{"ttse": map[string]any{"enabled": false, "inject_enabled": false}}
	d := NewDeepAdapter()
	d.SetConfigSnapshotsForTest(runtime, base)
	merged := d.resolveTTSEConfig(runtime)
	assert.Equal(t, false, merged["enabled"])
	assert.Equal(t, false, merged["inject_enabled"])
	assert.Equal(t, true, merged["evolve_enabled"])
	assert.Equal(t, 8, merged["consult_top_k"])
	// nil/非 map 安全（走真实 resolveTTSEConfig 而非测试副本）。
	d2 := NewDeepAdapter()
	assert.Empty(t, d2.resolveTTSEConfig(nil))
	d3 := NewDeepAdapter()
	d3.SetConfigSnapshotsForTest(nil, nil)
	assert.Empty(t, d3.resolveTTSEConfig(map[string]any{"ttse": "bad"}))
}

func TestTTSEConsultKnobs(t *testing.T) {
	d := NewDeepAdapter()
	cases := []struct {
		name     string
		cfg      map[string]any
		wantTopK int
		wantMode ttse.ConsultRetrieveMode
	}{
		{"默认", map[string]any{}, 8, ttse.ConsultRetrieveHybrid},
		{"非法topk", map[string]any{"consult_top_k": "bad"}, 8, ttse.ConsultRetrieveHybrid},
		{"零topk", map[string]any{"consult_top_k": 0}, 8, ttse.ConsultRetrieveHybrid},
		{"负topk", map[string]any{"consult_top_k": -3}, 8, ttse.ConsultRetrieveHybrid},
		{"有效topk", map[string]any{"consult_top_k": 5}, 5, ttse.ConsultRetrieveHybrid},
		{"mode embed", map[string]any{"consult_retrieve_mode": " EMBED "}, 8, ttse.ConsultRetrieveEmbed},
		{"mode bm25", map[string]any{"consult_retrieve_mode": "bm25"}, 8, ttse.ConsultRetrieveBM25},
		{"mode 非法", map[string]any{"consult_retrieve_mode": "bogus"}, 8, ttse.ConsultRetrieveHybrid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			topK, mode := d.ttseConsultKnobs(tc.cfg)
			assert.Equal(t, tc.wantTopK, topK)
			assert.Equal(t, tc.wantMode, mode)
		})
	}
	assert.Equal(t, 60, ttseConsultRRFK(map[string]any{}))
	assert.Equal(t, 60, ttseConsultRRFK(map[string]any{"consult_rrf_k": "bad"}))
	assert.Equal(t, 60, ttseConsultRRFK(map[string]any{"consult_rrf_k": 0}))
	assert.Equal(t, 30, ttseConsultRRFK(map[string]any{"consult_rrf_k": 30}))
}

func TestTTSEBankPath_WorkAndCode隔离(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	d := NewDeepAdapter()
	d.workspaceDir = ws
	assert.Equal(t, filepath.Join(ws, ".ttse", "work", "bank.json"), d.ttseBankPath())
	agentDir := filepath.Join(dir, "agent")
	assert.Equal(t, filepath.Join(agentDir, ".ttse", "code", "bank.json"),
		ttseBankPathForProfile(ttseBankProfileCode, codeTTSEBankRoot(filepath.Join(dir, "project"), agentDir)))
	assert.Equal(t, agentDir, codeTTSEBankRoot(filepath.Join(dir, "project"), agentDir))
}

func TestCoerceConfigBool(t *testing.T) {
	assert.True(t, coerceConfigBool(true, false))
	assert.False(t, coerceConfigBool("false", true))
	assert.True(t, coerceConfigBool(" TRUE ", false))
	assert.True(t, coerceConfigBool("1", false))
	assert.False(t, coerceConfigBool("0", true))
	assert.Equal(t, true, coerceConfigBool(nil, true))
	assert.Equal(t, false, coerceConfigBool(nil, false))
	assert.True(t, coerceConfigBool(1, false))
	assert.False(t, coerceConfigBool(0, true))
}

func TestBuildTTSERail_配置与失败分支(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	base := map[string]any{"react": map[string]any{"ttse": map[string]any{
		"enabled":               true,
		"evolve_enabled":        false,
		"inject_enabled":        false,
		"dream_enabled":         true,
		"consult_top_k":         5,
		"consult_retrieve_mode": "embed",
		"consult_rrf_k":         30,
	}}}
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetConfigSnapshotsForTest(map[string]any{}, base)
	// 缺 model → nil
	assert.Nil(t, d.buildTTSERail(d.configCacheSnapshot()))

	d.SetModelForTest(usableTestModel(), "test-model")
	rail := d.buildTTSERail(d.configCacheSnapshot())
	require.NotNil(t, rail)
	cfg := rail.Config()
	assert.Equal(t, d.ttseBankPath(), cfg.StorePath)
	assert.False(t, cfg.EvolveEnabled)
	assert.False(t, cfg.InjectEnabled)
	assert.True(t, cfg.DreamEnabled)
	assert.Equal(t, 50, cfg.DreamInterval)
	assert.Equal(t, 24.0, cfg.DreamMinHours)
	assert.Equal(t, 90, cfg.DreamTTLDays)
	assert.Equal(t, 5, cfg.ConsultTopK)
	assert.Equal(t, "embed", cfg.ConsultRetrieveMode)
	assert.Equal(t, 30, cfg.ConsultRRFK)
	assert.Equal(t, 300.0, cfg.InduceLLMPolicy.AttemptTimeoutSecs)
	assert.Equal(t, 300.0, cfg.InduceLLMPolicy.TotalBudgetSecs)
	assert.Equal(t, 2, cfg.InduceLLMPolicy.MaxAttempts)
	assert.Nil(t, cfg.Embedding)
}

func TestTTSEAdapterCapabilitySource(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	card := agentschema.NewAgentCard(agentschema.WithAgentName("ttse-src"))
	d.instance = harness.NewDeepAgent(card)
	d.instance.AbilityManager().Add(tool.NewToolCardWithID("t1", "bash", "run shell commands", nil, nil))

	skillsDirRoot := t.TempDir()
	skillDir := filepath.Join(skillsDirRoot, "skills", "skill-a")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: skill-a\ndescription: A useful skill\n---\nbody\n"), 0o644))
	d.SetSkillManager(skillsruntime.NewSkillManager(skillsDirRoot))

	src := &ttseAdapterCapabilitySource{adapter: d}
	tools, err := src.ToolInfos(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tools)
	assert.Equal(t, "bash", tools[0].Name)
	skills, err := src.Skills(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, skills)
	assert.Equal(t, "skill-a", skills[0].Name)
	rendered := ttse.RenderCapabilities(context.Background(), src)
	assert.Contains(t, rendered, "- tool `bash`")
	assert.Contains(t, rendered, "- skill `skill-a`")
}

func TestSyncTTSERailConfig(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	railCfg := ttse.NewTTSEConfig()
	railCfg.StorePath = filepath.Join(d.workspaceDir, ".ttse", "work", "bank.json")
	rail := evolution.NewTTSERail(usableTestModel(), "test-model", railCfg)
	d.setTTSERail(rail)

	base := map[string]any{"react": map[string]any{"ttse": map[string]any{
		"enabled": true, "evolve_enabled": true, "inject_enabled": true,
		"consult_top_k": 3, "consult_retrieve_mode": "bm25", "consult_rrf_k": 10,
	}}}
	d.SetConfigSnapshotsForTest(map[string]any{}, base)
	d.syncTTSERailConfig(d.configCacheSnapshot())
	got := rail.Config()
	assert.True(t, got.EvolveEnabled)
	assert.True(t, got.InjectEnabled)
	assert.Equal(t, 3, got.ConsultTopK)
	assert.Equal(t, "bm25", got.ConsultRetrieveMode)
	assert.Equal(t, 10, got.ConsultRRFK)
	assert.Equal(t, 300.0, got.InduceLLMPolicy.TotalBudgetSecs)

	// 无 rail no-op。
	d2 := NewDeepAdapter()
	d2.syncTTSERailConfig(nil)
}

func TestEnsureAndUnconfigureTTSE(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	card := agentschema.NewAgentCard(agentschema.WithAgentName("ttse-ensure"))
	d.instance = harness.NewDeepAgent(card)

	d.ensureTTSERailRegistered(context.Background())
	rail := d.ttseRailSnapshot()
	require.NotNil(t, rail)
	// 再次 ensure 不重挂（仍同一 rail）。
	d.ensureTTSERailRegistered(context.Background())
	assert.Same(t, rail, d.ttseRailSnapshot())

	d.unconfigureTTSERail(context.Background())
	assert.Nil(t, d.ttseRailSnapshot())
	d.unconfigureTTSERail(context.Background())

	// instance nil 安全。
	d2 := NewDeepAdapter()
	d2.ensureTTSERailRegistered(context.Background())
	d2.unconfigureTTSERail(context.Background())
}

func TestMarkTTSEConsultDirectExposure(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	card := agentschema.NewAgentCard(agentschema.WithAgentName("ttse-mark"))
	d.instance = harness.NewDeepAgent(card)
	consultCard := tool.NewToolCardWithID(ttse.TTSEConsultToolName, ttse.TTSEConsultToolName, "desc", nil, nil)
	d.instance.AbilityManager().Add(consultCard)
	consultCard.Exposure = tool.ToolExposureDeferred
	consultCard.SetExposureDeclared(true)
	d.setTTSERail(evolution.NewTTSERail(usableTestModel(), "test-model", ttse.NewTTSEConfig()))

	// inject false → 不标记
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true, "inject_enabled": false}},
	})
	d.markTTSEConsultDirectExposure()
	assert.NotEqual(t, tool.ToolExposureDirect, consultCard.EffectiveExposure())

	// inject true 但 progressive off → 不标记
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"progressive_tool_enabled": false,
		"react":                    map[string]any{"ttse": map[string]any{"enabled": true, "inject_enabled": true}},
	})
	d.markTTSEConsultDirectExposure()
	assert.NotEqual(t, tool.ToolExposureDirect, consultCard.EffectiveExposure())

	// inject true + progressive on → DIRECT
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"progressive_tool_enabled": true,
		"react":                    map[string]any{"ttse": map[string]any{"enabled": true, "inject_enabled": true}},
	})
	d.markTTSEConsultDirectExposure()
	assert.Equal(t, tool.ToolExposureDirect, consultCard.EffectiveExposure())
	declared, ok := consultCard.GetExposureDeclared()
	assert.True(t, ok && declared)

	// instance nil / rail nil / 卡缺失安全 no-op
	d2 := NewDeepAdapter()
	d2.markTTSEConsultDirectExposure()
	d.setTTSERail(nil)
	d.markTTSEConsultDirectExposure()
	assert.False(t, d.markTTSEOnAbilityManager(nil))
}

func TestCleanupTTSEBackgroundTasks(t *testing.T) {
	d := NewDeepAdapter()
	d.cleanupTTSEBackgroundTasks(context.Background(), "rid", "sid")
	assert.NoError(t, d.drainTTSERailBackgroundTasks(context.Background(), nil, 1))
	// rail 无后台任务：正常返回。
	d.workspaceDir = t.TempDir()
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(d.workspaceDir, "bank.json")
	rail := evolution.NewTTSERail(usableTestModel(), "m", cfg)
	d.setTTSERail(rail)
	d.cleanupTTSEBackgroundTasks(context.Background(), "rid", "sid")
}

func TestResolveTTSERail(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	installGlobalTTSEConfig(t, true)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	assert.Nil(t, d.ResolveTTSERail(context.Background(), "sid"))
	d.instance = harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-resolve")))
	// instance 存在且全局配置 enabled → ensure 并返回 rail。
	rail := d.ResolveTTSERail(context.Background(), "sid")
	require.NotNil(t, rail)
	// 已有 rail 直接返回。
	assert.Same(t, rail, d.ResolveTTSERail(context.Background(), "sid"))
	// 缓存 child 为 CodeAdapter 时不回退 root（Python _resident_adapter 语义）。
	d.SetSessionChildForTest(NewCodeAdapter())
	assert.Nil(t, d.ResolveTTSERail(context.Background(), "itest-session"))
	// Code profile 直接解析恒 nil。
	code := NewCodeAdapter()
	assert.Nil(t, code.ResolveTTSERail(context.Background(), "sid"))

	// 全局 saved config 关闭时，即使 adapter 快照开启也不 ensure 挂载。
	disabled := NewDeepAdapter()
	disabled.workspaceDir = t.TempDir()
	disabled.SetModelForTest(usableTestModel(), "test-model")
	disabled.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	disabled.instance = harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-disabled")))
	installGlobalTTSEConfig(t, false)
	assert.False(t, ttseEnabledInConfig())
	assert.Nil(t, disabled.ResolveTTSERail(context.Background(), "sid"))
	assert.Nil(t, disabled.ttseRailSnapshot())
}

func TestUpdateAgentRails_TTSE挂载与卸载(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	d.instance = harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-update")))

	d.UpdateAgentRails(context.Background(), "sess-1", "agent.work.normal")
	require.NotNil(t, d.ttseRailSnapshot())

	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": false}},
	})
	d.UpdateAgentRails(context.Background(), "sess-1", "agent.work.normal")
	assert.Nil(t, d.ttseRailSnapshot())
}

func TestUpdateTTSERail_热更新(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "old-model")
	det := &ttseRecordingDetector{}
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = d.ttseBankPath()
	rail := evolution.NewTTSERail(usableTestModel(), "old-model", cfg, evolution.WithTTSESuccessDetector(det))
	d.setTTSERail(rail)
	d.SetModelForTest(usableTestModel(), "new-model")
	d.updateTTSERail()
	assert.Equal(t, "new-model", det.lastModel())
	// 无 rail 安全。
	d2 := NewDeepAdapter()
	d2.updateTTSERail()
}

func TestCodeAdapter_TTSE不挂载与BankRoot(t *testing.T) {
	c := NewCodeAdapter()
	c.deep.projectDir = t.TempDir()
	agentDir := filepath.Join(t.TempDir(), "agent")
	c.deep.agentWorkspaceDir = agentDir
	assert.Equal(t, agentDir, c.ttseBankRoot())
	assert.Nil(t, c.ResolveTTSERail(context.Background(), "sid"))

	// 即使配置启用且遗留 rail（防御分支），updateRailsForMode 也会摘除且不挂载。
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(agentDir, ".ttse", "code", "bank.json")
	c.deep.setTTSERail(evolution.NewTTSERail(usableTestModel(), "m", cfg))
	c.deep.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	c.updateRailsForMode(context.Background(), "agent.code.normal")
	assert.Nil(t, c.deep.ttseRailSnapshot())
}

func TestTTSERailExtra_AdapterNil与默认分支(t *testing.T) {
	var nilAdapter *DeepAdapter
	assert.Nil(t, nilAdapter.ResolveTTSERail(context.Background(), "s"))
	nilAdapter.updateTTSERail()
	nilAdapter.cleanupTTSEBackgroundTasks(context.Background(), "", "")
	assert.NotEmpty(t, nilAdapter.ttseBankRoot())

	var nilSrc *ttseAdapterCapabilitySource
	tools, err := nilSrc.ToolInfos(context.Background())
	require.NoError(t, err)
	assert.Empty(t, tools)
	skills, err := nilSrc.Skills(context.Background())
	require.NoError(t, err)
	assert.Empty(t, skills)
	src := &ttseAdapterCapabilitySource{adapter: &DeepAdapter{}}
	tools, err = src.ToolInfos(context.Background())
	require.NoError(t, err)
	assert.Empty(t, tools)
	skills, err = src.Skills(context.Background())
	require.NoError(t, err)
	assert.Empty(t, skills)
	src2 := &ttseAdapterCapabilitySource{adapter: &DeepAdapter{instance: harness.NewDeepAgent(agentschema.NewAgentCard())}}
	tools, err = src2.ToolInfos(context.Background())
	require.NoError(t, err)
	assert.Empty(t, tools)
	// nil ability manager explicit
	src3 := &ttseAdapterCapabilitySource{adapter: &DeepAdapter{}}
	src3.adapter.skillManager = skillsruntime.NewSkillManager(t.TempDir())
	skills, err = src3.Skills(context.Background())
	require.NoError(t, err)
	assert.Empty(t, skills)

	assert.NotEmpty(t, codeTTSEBankRoot("p", ""))
	assert.Equal(t, filepath.Join("root", ".ttse", "code", "bank.json"), ttseBankPathForProfile(ttseBankProfileCode, "root"))
	assert.NotEmpty(t, ttseBankPathForProfile(ttseBankProfileWork, ""))

	assert.Equal(t, 7, intValueOr("7", 0))
	assert.Equal(t, 8, intValueOr("bad", 8))
	assert.Equal(t, 5, intValueOr(float32(5.5), 0))
	assert.Equal(t, 6, intValueOr(int64(6), 0))
	assert.Equal(t, 4, intValueOr(int32(4), 0))
	assert.Equal(t, 2, intValueOr(float64(2.9), 0))
	assert.Equal(t, "x", anyStringValue("x"))
	assert.Equal(t, "", anyStringValue(123))
	assert.Equal(t, "", anyStringValue(nil))
	assert.Equal(t, "b", ttseFirstNonEmptyString(nil, "", 123, "b", "c"))
	assert.Equal(t, false, coerceConfigBool(struct{}{}, false))
	assert.Equal(t, true, coerceConfigBool(struct{}{}, true))
	assert.Equal(t, true, coerceConfigBool(int64(1), false))
	assert.False(t, coerceConfigBool(int64(0), true))
	assert.Equal(t, false, shouldEagerFalse())
}

func shouldEagerFalse() bool {
	d := NewDeepAdapter()
	return d.shouldEagerConsult(map[string]any{"ttse": map[string]any{"enabled": false}})
}

func TestTTSERailExtra_BuildDefaultAndSyncMissing(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "")
	d.SetConfigSnapshotsForTest(map[string]any{"model_name": "cache-model"}, map[string]any{})
	rail := d.buildTTSERail(d.configCacheSnapshot())
	require.NotNil(t, rail)
	assert.Equal(t, d.ttseBankPath(), rail.Config().StorePath)
	assert.True(t, rail.Config().EvolveEnabled)
	assert.True(t, rail.Config().InjectEnabled)
	assert.Equal(t, "cache-model", d.resolveTTSEModelName())
	// 无 default/cache 模型名时回落 gpt-4。
	d3 := NewDeepAdapter()
	d3.SetModelForTest(usableTestModel(), "")
	assert.Equal(t, "gpt-4", d3.resolveTTSEModelName())

	d2 := NewDeepAdapter()
	d2.syncTTSERailConfig(nil)
	d2.ensureTTSERailRegistered(context.Background())
	d2.unconfigureTTSERail(context.Background())
	// config path change triggers store reload branch
	rail2 := evolution.NewTTSERail(usableTestModel(), "m", ttse.NewTTSEConfig())
	d.setTTSERail(rail2)
	newBase := map[string]any{"react": map[string]any{"ttse": map[string]any{
		"enabled": true, "inject_enabled": true, "evolve_enabled": true,
	}}}
	d.SetConfigSnapshotsForTest(map[string]any{}, newBase)
	d.syncTTSERailConfig(d.configCacheSnapshot())
	assert.NotNil(t, d.ttseRailSnapshot())
	assert.NoError(t, d.drainTTSERailBackgroundTasks(context.Background(), rail2, -1))
}

func TestEnsureTTSEConcurrent_只注册一个Rail(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	card := agentschema.NewAgentCard(agentschema.WithAgentName("ttse-concurrent-ensure"))
	d.instance = harness.NewDeepAgent(card)

	const workers = 8
	start := make(chan struct{})
	rails := make([]*evolution.TTSERail, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			d.ensureTTSERailRegistered(context.Background())
			rails[idx] = d.ttseRailSnapshot()
		}(i)
	}
	close(start)
	wg.Wait()
	for i, rail := range rails {
		require.NotNil(t, rail, "worker %d 应拿到 rail", i)
		require.Same(t, rails[0], rail, "并发 ensure 应只有一个 rail 实例")
	}
	registered := d.instance.FindRailsByType(reflect.TypeOf(&evolution.TTSERail{}))
	require.Len(t, registered, 1, "DeepAgent 只应注册一个 TTSERail")
}
