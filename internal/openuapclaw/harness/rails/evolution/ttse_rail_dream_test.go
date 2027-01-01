package evolution

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

func setRailDreamConfig(t *testing.T, rail *TTSERail, mutate func(cfg *ttse.TTSEConfig)) {
	t.Helper()
	rail.mu.Lock()
	next := *rail.config
	mutate(&next)
	rail.config = &next
	rail.mu.Unlock()
	if rail.store != nil {
		rail.store.SetConfig(next)
	}
}

func newDreamCallbackContext(agent *ttseFakeAgent, sessionID string) *agentinterfaces.AgentCallbackContext {
	return agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		ConversationID: sessionID,
	}, &fakeSessionFacade{sessionID: sessionID})
}

func waitDreamState(t *testing.T, path string, timeout time.Duration) ttse.DreamState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			state := ttse.LoadDreamState(path)
			if state.LastDreamAt > 0 {
				return state
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 dream-state 超时: %s", path)
	return ttse.DreamState{}
}

// TestTTSERail_Dream间隔触发 验证 after_task_iteration 计数达到间隔后调度 dream 并落盘。
func TestTTSERail_Dream间隔触发(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	setRailDreamConfig(t, rail, func(cfg *ttse.TTSEConfig) {
		cfg.DreamEnabled = true
		cfg.DreamInterval = 1
		cfg.DreamMinHours = 0
		cfg.DreamMinRules = 1
	})
	rail.store.AddFact("alpha widget fact")
	model, _ := newTTSEWriteModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage("THINKING:\n无\nREASON: 无\nVERDICT: KEEP_DISTINCT\nCANONICAL:\nMERGE_INDICES:\nKEEP_INDICES: 0"), nil
	})
	rail.UpdateLLM(model, "mock-dream")
	cbc := newDreamCallbackContext(agent, "sess-dream")
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), cbc))
	cfg := rail.Config()
	statePath := cfg.ResolvedDreamStatePath()
	state := waitDreamState(t, statePath, 5*time.Second)
	require.NoError(t, rail.DrainBackgroundTasks(context.Background(), 5*time.Second))
	assert.Equal(t, 0, state.NonFollowupCount)
	assert.Equal(t, 0, state.LastMergedClusters)
}

// TestTTSERail_Dream在途跳过 验证前一次 dream 未完成时第二次调度跳过。
func TestTTSERail_Dream在途跳过(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	setRailDreamConfig(t, rail, func(cfg *ttse.TTSEConfig) {
		cfg.DreamEnabled = true
		cfg.DreamInterval = 1
		cfg.DreamMinHours = 0
		cfg.DreamMinRules = 1
		cfg.DreamClusterMinSize = 2
		cfg.DreamLLMClusterEnabled = true
	})
	rail.store.AddFact("alpha rule one")
	rail.store.AddFact("beta rule two")
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	model, _ := newTTSEWriteModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return llmschema.NewAssistantMessage("not a valid cluster response"), nil
	})
	rail.UpdateLLM(model, "mock-dream")
	cbc := newDreamCallbackContext(agent, "sess-dream-busy")
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), cbc))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("首个 dream 未启动")
	}
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), cbc))
	close(release)
	require.NoError(t, rail.DrainBackgroundTasks(context.Background(), 5*time.Second))
	assert.Equal(t, int32(1), calls.Load(), "在途期间第二次调度应跳过")
	cfg := rail.Config()
	state := ttse.LoadDreamState(cfg.ResolvedDreamStatePath())
	assert.Equal(t, 0, state.NonFollowupCount)
}

// TestTTSERail_Dream关闭后不调度 验证 closing 后不再计数或启动后台任务。
func TestTTSERail_Dream关闭后不调度(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	setRailDreamConfig(t, rail, func(cfg *ttse.TTSEConfig) {
		cfg.DreamEnabled = true
		cfg.DreamInterval = 1
		cfg.DreamMinHours = 0
	})
	rail.BeginClose()
	cbc := newDreamCallbackContext(agent, "sess-dream-closing")
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), cbc))
	cfg := rail.Config()
	_, err := os.Stat(cfg.ResolvedDreamStatePath())
	assert.True(t, os.IsNotExist(err))
	rail.mu.Lock()
	assert.Nil(t, rail.dreamTask)
	rail.mu.Unlock()
}

// TestTTSERail_Dream最小间隔跳过 验证 min_hours 门禁跳过时不改写状态文件。
func TestTTSERail_Dream最小间隔跳过(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	setRailDreamConfig(t, rail, func(cfg *ttse.TTSEConfig) {
		cfg.DreamEnabled = true
		cfg.DreamInterval = 1
		cfg.DreamMinHours = 24
		cfg.DreamMinRules = 1
	})
	cfg := rail.Config()
	statePath := cfg.ResolvedDreamStatePath()
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o755))
	now := float64(time.Now().UnixNano()) / 1e9
	ttse.SaveDreamState(statePath, ttse.DreamState{LastDreamAt: now})
	rail.UpdateLLM(nil, "mock-dream")
	cbc := newDreamCallbackContext(agent, "sess-dream-minhours")
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), cbc))
	require.NoError(t, rail.DrainBackgroundTasks(context.Background(), 5*time.Second))
	state := ttse.LoadDreamState(statePath)
	assert.InDelta(t, now, state.LastDreamAt, 1.0)
	// 触发 interval 后计数已在状态文件中累计（跳过 pass 不清零）。
	assert.Equal(t, 1, state.NonFollowupCount)
}
