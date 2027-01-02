//go:build integration

package ttse_itest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	commonconfig "github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	corediag "github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	obsstore "github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

type TTSEIntegrationSuite struct {
	isuite.BaseIntegrationSuite
	dataDir string
}

func TestTTSEIntegrationSuite(t *testing.T) {
	suite.Run(t, new(TTSEIntegrationSuite))
}

func (s *TTSEIntegrationSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.T().Setenv("UAPCLAW_DATA_DIR", s.dataDir)
	path.ResetCache()
	ttse.ResetSharedStoresForTest()
}

func (s *TTSEIntegrationSuite) TearDownSuite() {
	ttse.ResetSharedStoresForTest()
	path.ResetCache()
	s.BaseIntegrationSuite.TearDownSuite()
}

func testUsableModel() *llm.Model {
	return &llm.Model{ClientConfig: &llmschema.ModelClientConfig{
		APIKey:  "sk-test",
		APIBase: "https://api.openai.com/v1",
	}}
}

// TestA_Adapter装配读路径与卸载 覆盖 adapter→evolution→ttse 装配/工具注册/卸载。
func (s *TTSEIntegrationSuite) TestA_Adapter装配读路径与卸载() {
	ctx := context.Background()
	d := adapter.NewDeepAdapter()
	d.SetModelForTest(testUsableModel(), "test-model")
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-itest")))
	d.SetInstanceForTest(agent)
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true, "evolve_enabled": true, "inject_enabled": true}},
	})

	d.UpdateAgentRails(ctx, "sess-it", "agent.work.normal")
	rail := d.ResolveTTSERail(ctx, "sess-it")
	require.NotNil(s.T(), rail)
	require.True(s.T(), rail.EvolveEnabled())
	require.True(s.T(), rail.Config().InjectEnabled)
	require.Nil(s.T(), rail.Config().Embedding, "未配置 embedding 时应为 nil")
	require.NotNil(s.T(), agent.AbilityManager().Get(ttse.TTSEConsultToolName), "ttse_consult 应已注册")

	// 关闭开关后卸载 rail 与工具。
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": false}},
	})
	d.UpdateAgentRails(ctx, "sess-it", "agent.work.normal")
	require.Nil(s.T(), d.ResolveTTSERail(ctx, "sess-it"))
	require.Nil(s.T(), agent.AbilityManager().Get(ttse.TTSEConsultToolName))
}

// TestD_AdapterEmbedding配置与探针 验证 adapter→rail→store 注入真实 embedding provider，
// 探针与向量请求只打本地 httptest（不打外网），覆盖配置缺字段默认 nil 的边界。
func (s *TTSEIntegrationSuite) TestD_AdapterEmbedding配置与探针() {
	ctx := context.Background()
	ttse.ResetSharedStoresForTest()
	s.T().Cleanup(ttse.ResetSharedStoresForTest)
	t := s.T()

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Model != "embed-itest" {
			http.Error(w, "unexpected model", http.StatusBadRequest)
			return
		}
		hits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"index": 0, "embedding": []float64{0.5, 0.5}}},
		})
	}))
	defer server.Close()

	d := adapter.NewDeepAdapter()
	d.SetModelForTest(testUsableModel(), "test-model")
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-itest-embed")))
	d.SetInstanceForTest(agent)
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{
			"enabled": true,
			"embedding": map[string]any{
				"api_key": "sk-embed", "base_url": server.URL, "model": "embed-itest",
			},
		}},
	})
	d.UpdateAgentRails(ctx, "sess-it-embed", "agent.work.normal")
	rail := d.ResolveTTSERail(ctx, "sess-it-embed")
	require.NotNil(t, rail)
	emb := rail.Config().Embedding
	require.NotNil(t, emb)
	require.Equal(t, "openai_compatible", emb.ID())
	require.Equal(t, "embed-itest", emb.Model())

	// store 探针与向量获取走真实 httptest embedding 边界。
	cfg := rail.Config()
	cfg.StorePath = filepath.Join(s.dataDir, ".ttse", "work", "probe-bank.json")
	store := ttse.NewTTSERecordStore(&cfg)
	require.True(t, store.HasEmbeddingProvider())
	require.True(t, store.EmbeddingAvailable(ctx))
	vec, err := store.EmbeddingOf(ctx, "probe text")
	require.NoError(t, err)
	require.Equal(t, []float64{0.5, 0.5}, vec)
	require.Greater(t, hits, 0)
}

type ttseSkipDetector struct {
	called chan struct{}
}

func (d *ttseSkipDetector) Detect(_ context.Context, _ *trajectory.Trajectory, _ []map[string]any, _ map[string]any, _ *ttse.SuccessDetectContext) (ttse.SuccessOutcome, error) {
	select {
	case <-d.called:
	default:
		close(d.called)
	}
	return ttse.SuccessOutcome{Outcome: "skip", Reason: "itest-skip"}, nil
}

// TestB_诊断触发真Rail与运行时查找 覆盖 diagnosis→runtime→evolution 真触发链。
func (s *TTSEIntegrationSuite) TestB_诊断触发真Rail与运行时查找() {
	ctx := context.Background()
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(s.dataDir, ".ttse", "work", "bank.json")
	det := &ttseSkipDetector{called: make(chan struct{})}
	rail := evolution.NewTTSERail(testUsableModel(), "test-model", cfg, evolution.WithTTSESuccessDetector(det))

	// AgentManager 空表查找 → nil；runtime facade 零值解析 → nil。
	am := runtime.NewAgentManager()
	require.Nil(s.T(), am.GetAgentForSessionNowait("web", "sess-none"))
	var facade runtime.UapClawSwarm
	require.Nil(s.T(), facade.ResolveTTSERail(ctx, "sess-none"))

	resp := diagnosis.TriggerTtseInduction(ctx, am, "web", "sess-it-ttse", []map[string]any{{
		"id": "sig-1", "outcome": "success", "score": 0.9, "task_query": "fix it",
		"messages": []map[string]any{{"role": "user", "content": "fix it"}},
	}}, nil, func(context.Context, *runtime.UapClawSwarm, string) diagnosis.TTSERailHandle {
		return rail
	})
	require.Equal(s.T(), true, resp["ok"])
	select {
	case <-det.called:
	case <-time.After(2 * time.Second):
		s.T().Fatal("TTSE rail 归纳入口未被调用")
	}
	require.Equal(s.T(), "triggered", resp["payload"].(map[string]any)["results"].(map[string]any)["sig-1"].(map[string]any)["result"])

	// 无 rail → TTSE_UNAVAILABLE。
	unavailable := diagnosis.TriggerTtseInduction(ctx, am, "web", "sess-it-ttse", []map[string]any{{
		"id": "sig-1", "messages": []any{map[string]any{"role": "user", "content": "x"}},
	}}, nil, func(context.Context, *runtime.UapClawSwarm, string) diagnosis.TTSERailHandle { return nil })
	require.Equal(s.T(), false, unavailable["ok"])
	require.Equal(s.T(), "TTSE_UNAVAILABLE", unavailable["code"])
}

// hostTTSEChildAdapter 集成测试用会话子适配器：只提供宿主链路的会话运行时/rail 解析边界。
type hostTTSEChildAdapter struct {
	testhelpers.FakeAgentAdapter
	rail *evolution.TTSERail
}

// ResolveTTSERail 返回该会话驻留的真实 TTSERail。
func (a *hostTTSEChildAdapter) ResolveTTSERail(context.Context, string) *evolution.TTSERail {
	return a.rail
}

// HasSessionRuntime 声名该会话运行在子适配器上。
func (a *hostTTSEChildAdapter) HasSessionRuntime(string) bool { return true }

// TestC_Host生产装配触发真Rail 验证 host.buildService 生产接线全链：
// diagnosis.Handle → DiagnosisService.TriggerTtse → TriggerTtseInduction →
// AgentManager.GetAgentForSessionNowait → UapClawSwarm.ResolveTTSERail →
// DeepAdapter.ResolveTTSERail（session child 优先）→ 真实 TTSERail.RunTTSEInduction。
func (s *TTSEIntegrationSuite) TestC_Host生产装配触发真Rail() {
	ctx := context.Background()
	const (
		sessionID = "itest-session"
		diagID    = "dg_0000000000000c01"
		judgeID   = "j1"
		traceID   = "0123456789abcdef0123456789abcdef"
		spanID    = "0000000000000002"
	)
	sessionIDPtr := sessionID
	ttse.ResetSharedStoresForTest()
	s.T().Cleanup(ttse.ResetSharedStoresForTest)

	// 1) 全局配置（启用诊断 + 显式轨迹库目录）并注册 hooks 全局配置。
	traceRoot := filepath.Join(s.dataDir, "host-wiring-trace")
	cfgPath := filepath.Join(s.dataDir, "host-wiring-config.yaml")
	cfgBody := fmt.Sprintf("trajectory_ui:\n  enabled: true\n  diagnosis_enabled: true\n  db_path: %s\n", filepath.ToSlash(traceRoot))
	require.NoError(s.T(), os.WriteFile(cfgPath, []byte(cfgBody), 0o600))
	cfg, err := commonconfig.New(cfgPath)
	require.NoError(s.T(), err)
	oldCfg := hooks.GetGlobalConfigForScope()
	hooks.RegisterConfig(cfg)
	s.T().Cleanup(func() {
		if oldCfg != nil {
			hooks.RegisterConfig(oldCfg)
		} else {
			hooks.ResetGlobalConfigForTest()
		}
	})

	// 2) 会话元数据 + 轨迹库（可投影出 TTSE 对话）。
	session.InitSessionMetadata(sessionID, "web", "itest-user", "host wiring", "agent.work.normal", "")
	rawPayload, err := json.Marshal(map[string]any{
		"resourceSpans": []any{map[string]any{
			"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
				"traceId":           traceID,
				"spanId":            spanID,
				"name":              "llm.chat",
				"startTimeUnixNano": 1000,
				"endTimeUnixNano":   2000,
				"attributes": []any{
					map[string]any{"key": "gen_ai.operation.name", "value": map[string]any{"stringValue": "chat"}},
					map[string]any{"key": "gen_ai.input.messages", "value": map[string]any{"stringValue": `[{"role":"user","parts":[{"type":"text","content":"fix host wiring"}]}]`}},
					map[string]any{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": `[{"role":"assistant","parts":[{"type":"text","content":"done"}]}]`}},
				},
			}}}},
		}},
	})
	require.NoError(s.T(), err)
	sum := sha256.Sum256(rawPayload)
	trajStore := obsstore.NewTrajectoryStore(obsstore.SessionDatabasePath(traceRoot, sessionID), 7, true)
	require.NoError(s.T(), trajStore.Initialize())
	mode := "agent.work.normal"
	kind := "main"
	_, err = trajStore.WriteRecords([]obsstore.TraceRecordData{{
		RawJSON:              rawPayload,
		RawSha256:            hex.EncodeToString(sum[:]),
		TraceID:              traceID,
		SpanID:               spanID,
		StartTimeUnixNano:    1000,
		EndTimeUnixNano:      2000,
		SessionID:            &sessionIDPtr,
		AgentMode:            &mode,
		SchemaVersion:        "2",
		Source:               "processor",
		CreatedAt:            1,
		ExecutionSubjectID:   "main",
		ExecutionSubjectKind: &kind,
		Lifecycle:            "final",
		RecordRevision:       1,
		ObservedTimeUnixNano: 2000,
		UpdateKind:           "completed",
		LogicalSizeBytes:     int64(len(rawPayload)),
	}}, nil)
	require.NoError(s.T(), err)
	require.NoError(s.T(), trajStore.Close())

	// 3) 已完结诊断记录（含 experience 演化项）。
	outcome := "success"
	record := &corediag.DiagnosisRecord{
		DiagnosisSummary: corediag.DiagnosisSummary{
			DiagnosisID: diagID,
			Ordinal:     1,
			Status:      corediag.DiagnosisStatusCompleted,
			CreatedAt:   corediag.UtcNowISO(),
			ScopeKind:   corediag.ScopeKindFull,
		},
		SessionID: sessionID,
		Input: corediag.DiagnosisInput{
			ModeProfile:       corediag.ModeProfileAgentWork,
			Model:             corediag.ModelInfo{Type: "stub"},
			Scope:             corediag.DiagnosisScope{Kind: corediag.ScopeKindFull},
			Locale:            corediag.LocaleZh,
			ResolvedSpanCount: 1,
			ResolvedRanges: []corediag.SelectionRange{{
				SubjectID: "main", StartUnixNano: "1000", EndUnixNano: "2000",
			}},
		},
		EvolutionJudge: []corediag.EvolutionJudge{{
			ID:       judgeID,
			Category: "experience",
			Summary:  "host wiring",
			Outcome:  &outcome,
			Evidence: []corediag.StepRef{{TraceID: traceID, SpanID: spanID, SubjectID: "main"}},
			Score:    0.9,
		}},
	}
	require.NoError(s.T(), corediag.NewDiagnosisStore(nil).Save(record))

	// 4) 真实 TTSERail（检测器替身返回 skip，避免真实 LLM 调用）+ 会话子适配器挂在真实
	//    DeepAdapter 会话缓存上；AgentManager 预注册真实 UapClawSwarm。
	railCfg := ttse.NewTTSEConfig()
	railCfg.StorePath = filepath.Join(s.dataDir, ".ttse", "work", "host-wiring-bank.json")
	skipDetector := &ttseSkipDetector{called: make(chan struct{})}
	rail := evolution.NewTTSERail(testUsableModel(), "test-model", railCfg, evolution.WithTTSESuccessDetector(skipDetector))
	rootAdapter := adapter.NewDeepAdapter()
	rootAdapter.SetSessionChildForTest(&hostTTSEChildAdapter{rail: rail})
	swarm := runtime.NewUapClaw()
	swarm.SetAdapterForTest(rootAdapter)
	am := runtime.NewAgentManager()
	am.PreSetAgent("web", "itest-ttse-agent", swarm, "agent.work.normal", "", "")

	// 5) host 由生产 buildService 装配（service 传 nil 强制惰性构建）。
	host := diagnosis.NewDiagnosisHost(
		func() *runtime.AgentManager { return am },
		func(context.Context, map[string]any) error { return nil },
		nil,
	)
	params, err := json.Marshal(map[string]any{
		"session_id":   sessionID,
		"diagnosis_id": diagID,
		"request":      map[string]any{"evolution_judge_id": judgeID},
	})
	require.NoError(s.T(), err)
	resp := host.Handle(ctx, &schema.AgentRequest{
		RequestID: "req-host-ttse-wiring",
		ChannelID: "web",
		ReqMethod: schema.ReqMethodDiagnosisTtseTrigger,
		Params:    params,
	})
	require.True(s.T(), resp.OK, "host 触发应成功: %v", resp.Payload)
	require.NotNil(s.T(), resp.Payload)
	results, _ := resp.Payload["results"].(map[string]any)
	entry, _ := results[judgeID].(map[string]any)
	require.Equal(s.T(), "triggered", entry["result"], "host 全链结果应为 triggered: %v", resp.Payload)
	select {
	case <-skipDetector.called:
	case <-time.After(2 * time.Second):
		s.T().Fatal("真实 TTSERail.RunTTSEInduction 未被 host 触发链调用")
	}
}
