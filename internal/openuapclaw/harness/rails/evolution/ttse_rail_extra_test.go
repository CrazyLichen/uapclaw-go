package evolution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

func TestTTSERailExtra_EvolutionBranchCoverage(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	model, client := newTTSEWriteModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "VERDICT") {
			return llmschema.NewAssistantMessage("VERDICT: NONE\nREASON: none"), nil
		}
		if strings.Contains(prompt, "MATCH:") {
			return llmschema.NewAssistantMessage("MATCH: 0"), nil
		}
		return llmschema.NewAssistantMessage("[FACT] fact-a"), nil
	})
	rail, cfg, agent, dir := newTTSETestFixture(t, &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}})
	rail.llm = model
	rail.model = "test-model"
	require.NoError(t, rail.Init(context.Background(), agent))

	// RunEvolution 跳过/异常分支
	require.NoError(t, rail.RunEvolution(context.Background(), nil, nil))
	cfg.EvolveEnabled = false
	require.NoError(t, rail.RunEvolution(context.Background(), nil, &EvolutionSnapshot{}))
	cfg.EvolveEnabled = true
	detErr := &ttseFakeDetector{err: errors.New("detect boom")}
	rail2, _, _, _ := newTTSETestFixture(t, detErr)
	rail2.llm = model
	rail2.model = "test-model"
	traj, err := trajectoryForTest()
	require.NoError(t, err)
	require.NoError(t, rail2.RunEvolution(context.Background(), traj, &EvolutionSnapshot{Messages: []map[string]any{{"role": "user", "content": "hi"}}}))
	// prepared nil from snapshot
	require.NoError(t, rail2.RunEvolution(context.Background(), traj, &EvolutionSnapshot{Trajectory: traj, Messages: []map[string]any{{"role": "user", "content": "hi"}}}))

	// Flush 空 buffer 与错误路径
	require.NoError(t, rail.Flush(context.Background()))
	cfg.BatchSize = 2
	rail.config.BatchSize = 2
	rail.batchBuffer = nil
	require.NoError(t, rail.Flush(context.Background()))

	// RunTTSEInduction 多分支（缺 capabilities / []map messages / 分数）
	rail.successDetector = &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}}
	prepSkip := &TTSEPreparedInput{Messages: []map[string]any{{"role": "user", "content": "hi"}}, Capabilities: "c"}
	require.NoError(t, rail.runTTSEInductionWithCtx(context.Background(), nil, prepSkip))
	_ = cfg
	_ = dir

	// llmSameRule：空库 / 精确相等 / MATCH 0 合并 / 模型错误 / 越界
	rail3, cfg3, _, _ := newTTSETestFixture(t, &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}})
	rail3.llm = model
	rail3.model = "test-model"
	assert.False(t, rail3.llmSameRule(context.Background(), "x", "fact"))
	require.True(t, rail3.store.AddFact("alpha rule"))
	assert.False(t, rail3.llmSameRule(context.Background(), " alpha rule ", "fact"))
	require.True(t, rail3.store.AddFact("beta rule"))
	// MatchDuplicateRule → MATCH: 0 命中 beta? records sorted; call with new text
	assert.True(t, rail3.llmSameRule(context.Background(), "new beta", "fact"))
	// 模型错误
	modelErr, _ := newTTSEWriteModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return nil, errors.New("llm down")
	})
	rail3.llm = modelErr
	assert.False(t, rail3.llmSameRule(context.Background(), "another text", "fact"))
	_ = cfg3
	_ = client

	// synthesizeResolving: retired<2 / 正常
	rail4, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}})
	rail4.llm = model
	rail4.model = "test-model"
	require.NoError(t, rail4.synthesizeResolving(context.Background(), "caps"))
	require.True(t, rail4.store.AddFact("r1"))
	require.True(t, rail4.store.AddFact("r2"))
	rail4.store.Retire("r1", "fact", "bad", "", true)
	rail4.store.Retire("r2", "fact", "bad", "", true)
	require.NoError(t, rail4.synthesizeResolving(context.Background(), "caps"))

	// blameAndRetire: 空库 / 无 consulted
	rail5, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "fail", Score: 0}})
	rail5.llm = model
	rail5.model = "test-model"
	require.NoError(t, rail5.blameAndRetire(context.Background(), "q", "ev", nil))
	require.True(t, rail5.store.AddFact("r1"))
	require.NoError(t, rail5.blameAndRetire(context.Background(), "q", "ev", []map[string]any{{"role": "assistant"}}))

	// Close grace 超时路径：任务在 timeout 后但 grace 内完成
	started := make(chan struct{})
	release := make(chan struct{})
	task := utils.NewBackgroundTask("ttse-grace", "evolution", func(context.Context) error {
		close(started)
		<-release
		return nil
	})
	task.Start(context.Background())
	<-started
	rail5.EvolutionRail.bgTasksMu.Lock()
	rail5.EvolutionRail.bgTasks[task] = true
	rail5.EvolutionRail.bgTasksMu.Unlock()
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(release)
	}()
	require.NoError(t, rail5.Close(context.Background(), 5*time.Millisecond, time.Second))
	// Drain timeout <0 branch
	require.NoError(t, rail5.DrainBackgroundTasks(context.Background(), -1))

	// bench export 无路径 / 无消息 / 环境变量路径
	cfgE := ttse.NewTTSEConfig()
	cfgE.StorePath = filepath.Join(t.TempDir(), "bank.json")
	cfgE.TrajectoryExportEnabled = true
	rail6 := NewTTSERail(model, "m", cfgE)
	require.NoError(t, rail6.OnAfterInvoke(context.Background(), nil))
	cfgE.TrajectoryExportPath = filepath.Join(t.TempDir(), "abs", "export.json")
	rail6.mu.Lock()
	rail6.config.TrajectoryExportPath = cfgE.TrajectoryExportPath
	rail6.mu.Unlock()
	// 直接调用内部导出：无消息
	rail6.exportTrajectoryForBench(context.Background(), agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, nil))
	// 环境变量路径 + 消息
	envPath := filepath.Join(t.TempDir(), "env-export.json")
	t.Setenv("TTSE_TRAJECTORY_EXPORT_PATH", envPath)
	rail6.config.TrajectoryExportPath = ""
	rail6.exportTrajectoryForBench(context.Background(), agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{
		Extra: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "env q"}}},
	}, nil))
	_, err = os.Stat(envPath)
	require.NoError(t, err)

	// nil config snapshot 分支
	emptyRail := &TTSERail{}
	assert.NotNil(t, emptyRail.configSnapshot())
}

func trajectoryForTest() (*trajectory.Trajectory, error) {
	return trajectory.NewTestTrajectory("s", map[string]any{}, []trajectory.TestStep{
		{Kind: "llm", Messages: []map[string]any{{"role": "user", "content": "hi"}}, Response: map[string]any{"content": "ok"}},
	})
}
