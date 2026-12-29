package evolution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/ability"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
)

type ttseWriteFakeClient struct {
	mu       sync.Mutex
	prompts  []string
	invokeFn func(ctx context.Context, prompt string) (*llmschema.AssistantMessage, error)
}

func (m *ttseWriteFakeClient) Invoke(ctx context.Context, messages model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	prompt := messages.Text()
	if prompt == "" {
		for _, msg := range messages.Messages() {
			if msg != nil {
				prompt += msg.GetContent().String()
			}
		}
	}
	m.mu.Lock()
	m.prompts = append(m.prompts, prompt)
	fn := m.invokeFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, prompt)
	}
	return nil, errors.New("mock invoke not configured")
}

func (m *ttseWriteFakeClient) Stream(context.Context, model_clients.MessagesParam, ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseWriteFakeClient) GenerateImage(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseWriteFakeClient) GenerateSpeech(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseWriteFakeClient) GenerateVideo(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseWriteFakeClient) TranscribeAudio(context.Context, string, ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseWriteFakeClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (m *ttseWriteFakeClient) SupportsKVCacheRelease() bool  { return false }
func (m *ttseWriteFakeClient) SupportsKVCacheAffinity() bool { return false }
func (m *ttseWriteFakeClient) BuildKVCacheAffinityInvokeKwargs(any, string, string, int) map[string]any {
	return map[string]any{}
}

var ttseFakeSeq atomic.Int64

func newTTSEWriteModel(t *testing.T, fn func(ctx context.Context, prompt string) (*llmschema.AssistantMessage, error)) (*llm.Model, *ttseWriteFakeClient) {
	t.Helper()
	client := &ttseWriteFakeClient{invokeFn: fn}
	provider := "mock_ttse_rail_" + string(rune('a'+int(ttseFakeSeq.Add(1)%26))) + "_" + time.Now().Format("150405.000000000")
	provider = strings.ReplaceAll(provider, ".", "_")
	model_clients.GetClientRegistry().Register(provider, "llm", func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
		return client, nil
	})
	model, err := llm.NewModel(&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "test-model"})
	require.NoError(t, err)
	return model, client
}

func TestTTSERail_SnapshotForEvolution(t *testing.T) {
	det := &ttseFakeDetector{}
	rail, cfg, agent, _ := newTTSETestFixture(t, det)
	_ = cfg
	traj, err := trajectory.NewTestTrajectory("sess-snap", map[string]any{}, []trajectory.TestStep{
		{Kind: "llm", Messages: []map[string]any{{"role": "user", "content": "fix the widget"}}, Response: map[string]any{"content": "ok"}},
	})
	require.NoError(t, err)
	inputs := &agentinterfaces.InvokeInputs{
		ConversationID: "sess-snap",
		Query:          agentinterfaces.InvokeQueryString("fix the widget"),
		Extra:          map[string]any{"task_id": "task-9", "ttse_score": 0.8},
	}
	cbc := agentinterfaces.NewAgentCallbackContext(agent, inputs, &fakeSessionFacade{sessionID: "sess-snap"})
	snap := rail.SnapshotForEvolution(context.Background(), traj, cbc)
	require.NotNil(t, snap)
	require.NotNil(t, snap.TTSE)
	assert.Equal(t, "fix the widget", snap.TTSE.TaskQuery)
	assert.Equal(t, "task-9", snap.TTSE.TaskID)
	require.NotNil(t, snap.TTSE.Score)
	assert.InDelta(t, 0.8, *snap.TTSE.Score, 1e-9)
	assert.Contains(t, snap.TTSE.Capabilities, "- tool `bash`")
	assert.Contains(t, snap.TTSE.Capabilities, "- skill `skill-a`")
	assert.NotEmpty(t, snap.TTSE.Messages)
	// 深拷贝隔离。
	snap.TTSE.Messages[0]["content"] = "mutated"
	assert.NotEqual(t, "mutated", snap.Messages[0]["content"])

	cfgOff := ttse.NewTTSEConfig()
	cfgOff.StorePath = filepath.Join(t.TempDir(), "b.json")
	cfgOff.EvolveEnabled = false
	railOff := NewTTSERail(nil, "m", cfgOff)
	assert.Nil(t, railOff.SnapshotForEvolution(context.Background(), traj, cbc))
}

func TestTTSERail_RunEvolution_SuccessAndCatalog(t *testing.T) {
	det := &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1, Reason: "ok"}}
	model, _ := newTTSEWriteModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "MATCH:") {
			return llmschema.NewAssistantMessage("MATCH: NONE"), nil
		}
		return llmschema.NewAssistantMessage("[FACT] alpha fact\n[TIP] When x: use bash to list files"), nil
	})
	rail, cfg, _, dir := newTTSETestFixture(t, det)
	rail.llm = model
	rail.model = "test-model"
	traj, err := trajectory.NewTestTrajectory("sess-1", map[string]any{}, []trajectory.TestStep{
		{Kind: "llm", Messages: []map[string]any{{"role": "user", "content": "do the task"}}, Response: map[string]any{"content": "done"}},
	})
	require.NoError(t, err)
	prepared := &TTSEPreparedInput{
		Trajectory:      traj,
		Messages:        []map[string]any{{"role": "user", "content": "do the task"}, {"role": "assistant", "content": "done"}},
		Capabilities:    "Available",
		TaskQuery:       "do the task",
		InvokeToolCalls: 5,
	}
	snap := &EvolutionSnapshot{Trajectory: traj, Messages: prepared.Messages, TTSE: prepared}
	require.NoError(t, rail.RunEvolution(context.Background(), traj, snap))
	assert.NotEmpty(t, rail.store.FactsTexts())
	assert.NotEmpty(t, rail.store.TipsTexts())
	_, err = os.Stat(filepath.Join(dir, ".ttse", "work", "CATALOG.md"))
	require.NoError(t, err)
	idxRaw, err := os.ReadFile(filepath.Join(dir, ".ttse", "work", "index.json"))
	require.NoError(t, err)
	var idx map[string]any
	require.NoError(t, json.Unmarshal(idxRaw, &idx))
	_ = cfg
}

func TestTTSERail_FailBlameRetireAndSynthesize(t *testing.T) {
	det := &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "fail", Score: 0, Reason: "judge"}}
	model, client := newTTSEWriteModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "VERDICT") {
			return llmschema.NewAssistantMessage("VERDICT: 1\nREASON: wrong rule"), nil
		}
		if strings.Contains(prompt, "TIP") && strings.Contains(prompt, "resolving") || strings.Contains(prompt, "RESOLVE") {
			return llmschema.NewAssistantMessage("[TIP] When y: use bash to act"), nil
		}
		return llmschema.NewAssistantMessage("[FACT] new fact from fail\n[TIP] When z: use bash to go"), nil
	})
	rail, _, _, _ := newTTSETestFixture(t, det)
	rail.llm = model
	rail.model = "test-model"
	require.True(t, rail.store.AddFact("alpha rule"))
	require.True(t, rail.store.AddFact("beta rule"))
	removed := rail.store.Retire("beta rule", "fact", "old wrong", "", true)
	require.Equal(t, 1, removed)
	messages := []map[string]any{
		{"role": "tool", "name": "ttse_consult", "content": "# FACT\n1. alpha rule\n"},
		{"role": "assistant", "content": "failed"},
	}
	prepared := &TTSEPreparedInput{
		Messages: messages, Capabilities: "caps", TaskQuery: "failed task", InvokeToolCalls: 5,
	}
	err := rail.runTTSEInductionWithCtx(context.Background(), nil, prepared)
	require.NoError(t, err)
	retired := rail.store.RetiredRecords()
	foundAlpha := false
	for _, rec := range retired {
		if rec["text"] == "alpha rule" {
			foundAlpha = true
		}
	}
	assert.True(t, foundAlpha, "blame 应 retire 命中规则: %+v", retired)
	client.mu.Lock()
	joined := strings.Join(client.prompts, "\n---\n")
	client.mu.Unlock()
	assert.Contains(t, joined, "VERDICT")
	// synthesize 路径有 retired>=2 后应触发（测试至少验证未 panic 且调用模型）。
	assert.NotEmpty(t, client.prompts)
}

func TestTTSERail_ConsultedRules(t *testing.T) {
	flat := []ttse.RuleEntry{{Text: "alpha rule", RType: "fact"}, {Text: "tip one", RType: "tip"}}
	messages := []map[string]any{
		{"role": "assistant", "content": "noop"},
		{"role": "tool", "name": "other_tool", "content": "# FACT\n1. alpha rule"},
		{"role": "tool", "name": "ttse_consult", "content": "note\n# FACT\n1. alpha rule\n2. truncated rule … [truncated]\n# TIP\n1. tip one\n"},
	}
	got := consultedRules(messages, flat)
	require.Len(t, got, 2)
	assert.Equal(t, "alpha rule", got[0].Text)
	assert.Equal(t, "tip one", got[1].Text)
	assert.Empty(t, consultedRules(nil, flat))
}

func TestTTSERail_BatchBufferAndFlush(t *testing.T) {
	det := &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}}
	model, _ := newTTSEWriteModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage("[FACT] batch fact"), nil
	})
	rail, cfg, _, _ := newTTSETestFixture(t, det)
	rail.llm = model
	rail.model = "test-model"
	cfg.BatchSize = 2
	rail.config.BatchSize = 2
	prepared := &TTSEPreparedInput{Messages: []map[string]any{{"role": "user", "content": "task"}}, Capabilities: "c", TaskQuery: "task", TaskID: "t1", InvokeToolCalls: 5}
	require.NoError(t, rail.runTTSEInductionWithCtx(context.Background(), nil, prepared))
	assert.Len(t, rail.batchBuffer, 1)
	assert.Empty(t, rail.store.FactsTexts())
	require.NoError(t, rail.Flush(context.Background()))
	assert.Empty(t, rail.batchBuffer)
	assert.NotEmpty(t, rail.store.FactsTexts())
	assert.Contains(t, rail.store.FactsTexts()[0], "batch fact")
}

func TestTTSERail_RunTTSEInductionSnapshot(t *testing.T) {
	det := &ttseFakeDetector{outcome: ttse.SuccessOutcome{Outcome: "success", Score: 1}}
	model, _ := newTTSEWriteModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage("[FACT] diag fact"), nil
	})
	rail, cfg, _, _ := newTTSETestFixture(t, det)
	rail.llm = model
	rail.model = "test-model"
	cfg.InduceLLMPolicy = cfg.InduceLLMPolicy
	snapshot := map[string]any{
		"messages":          []any{map[string]any{"role": "user", "content": "diag task"}},
		"ttse_task_query":   "diag task",
		"ttse_score":        0.0,
		"ttse_capabilities": "custom caps",
	}
	require.NoError(t, rail.RunTTSEInduction(context.Background(), snapshot))
	assert.Equal(t, "custom caps", rail.LastCapabilities())
	assert.NotEmpty(t, rail.store.FactsTexts())
}

func TestTTSERail_BenchExport(t *testing.T) {
	det := &ttseFakeDetector{}
	rail, cfg, agent, dir := newTTSETestFixture(t, det)
	cfg.TrajectoryExportEnabled = true
	cfg.TrajectoryExportPath = filepath.Join(dir, "export.json")
	rail.config.TrajectoryExportEnabled = true
	rail.config.TrajectoryExportPath = cfg.TrajectoryExportPath
	cbc := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{
		ConversationID: "sess-export",
		Query:          agentinterfaces.InvokeQueryString("export query"),
		Extra: map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "export query"}},
		},
	}, &fakeSessionFacade{sessionID: "sess-export"})
	require.NoError(t, rail.OnAfterInvoke(context.Background(), cbc))
	raw, err := os.ReadFile(cfg.TrajectoryExportPath)
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))
	assert.Equal(t, "export query", payload["ttse_task_query"])
	assert.NotEmpty(t, payload["messages"])

	// 相对路径/空路径不写且不 panic。
	rail.config.TrajectoryExportPath = "relative.json"
	require.NoError(t, rail.OnAfterInvoke(context.Background(), cbc))
	rail.config.TrajectoryExportEnabled = false
	require.NoError(t, rail.OnAfterInvoke(context.Background(), cbc))
}

var _ = ability.NewAbilityManager
var _ = saprompt.NewSystemPromptBuilder
