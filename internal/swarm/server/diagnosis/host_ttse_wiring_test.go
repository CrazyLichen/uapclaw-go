package diagnosis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	commonconfig "github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	corediag "github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	obsstore "github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// TestBuildService_TTSE触发器真实接线 验证 host 的 production buildService 真的把
// diagnosis.ttse.trigger 接到 TriggerTtseInduction（未配置触发器时服务返回
// AGENT_UNAVAILABLE；本用例真实走 TriggerTtseInduction 后因无 agent 返回 TTSE_UNAVAILABLE）。
// Python 对照: test_diagnosis_host.py:test_production_wiring_pushes_to_the_gateway_and_triggers_ttse。
func TestBuildService_TTSE触发器真实接线(t *testing.T) {
	const sessionID = "sess-host-ttse-wiring"
	diagnosisID := seedHostTTSEDiagnosis(t, sessionID)

	host := NewDiagnosisHost(
		func() *runtime.AgentManager { return runtime.NewAgentManager() },
		func(context.Context, map[string]any) error { return nil },
		nil, // nil 强制 Service() 走生产 buildService 装配
	)
	resp := host.Handle(context.Background(), agentRequestFor("diagnosis.ttse.trigger", map[string]any{
		"session_id":   sessionID,
		"diagnosis_id": diagnosisID,
		"request":      map[string]any{"evolution_judge_id": "j1"},
	}))
	if resp.OK {
		t.Fatalf("无驻留 agent 时触发应失败: %v", resp.Payload)
	}
	if resp.Payload["code"] != "TTSE_UNAVAILABLE" {
		t.Fatalf("host 未真实接线时冒充 AGENT_UNAVAILABLE；期望真实触发器返回 TTSE_UNAVAILABLE，得 %v", resp.Payload)
	}
	if resp.Payload["status"] != 409 {
		t.Fatalf("状态码漂移: %v", resp.Payload)
	}
}

// seedHostTTSEDiagnosis 准备 host 生产装配所需的会话元数据、全局配置、轨迹库与已完结诊断记录。
func seedHostTTSEDiagnosis(t *testing.T, sessionID string) string {
	t.Helper()
	dataDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)

	traceRoot := filepath.Join(dataDir, "trace")
	cfgPath := filepath.Join(dataDir, "config.yaml")
	cfgBody := fmt.Sprintf("trajectory_ui:\n  enabled: true\n  diagnosis_enabled: true\n  db_path: %s\n", filepath.ToSlash(traceRoot))
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := commonconfig.New(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	oldCfg := hooks.GetGlobalConfigForScope()
	hooks.RegisterConfig(cfg)
	t.Cleanup(func() {
		if oldCfg != nil {
			hooks.RegisterConfig(oldCfg)
		} else {
			hooks.ResetGlobalConfigForTest()
		}
	})

	session.InitSessionMetadata(sessionID, "web", "user-1", "ttse wiring", "agent.work.normal", "")

	traceID := "0123456789abcdef0123456789abcdef"
	spanID := "0000000000000001"
	raw := seedHostOTLPPayload(t, traceID, spanID)
	store := obsstore.NewTrajectoryStore(obsstore.SessionDatabasePath(traceRoot, sessionID), 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatal(err)
	}
	recordData := obsstore.TraceRecordData{
		RawJSON:              raw,
		RawSha256:            hostSha256Hex(raw),
		TraceID:              traceID,
		SpanID:               spanID,
		StartTimeUnixNano:    1000,
		EndTimeUnixNano:      2000,
		SessionID:            &sessionID,
		AgentMode:            hostStringPtr("agent.work.normal"),
		SchemaVersion:        "2",
		Source:               "processor",
		CreatedAt:            1,
		ExecutionSubjectID:   "main",
		ExecutionSubjectKind: hostStringPtr("main"),
		Lifecycle:            "final",
		RecordRevision:       1,
		ObservedTimeUnixNano: 2000,
		UpdateKind:           "completed",
		LogicalSizeBytes:     int64(len(raw)),
	}
	if _, err := store.WriteRecords([]obsstore.TraceRecordData{recordData}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	diagnosisID := "dg_0000000000000a01"
	outcome := "success"
	record := &corediag.DiagnosisRecord{
		DiagnosisSummary: corediag.DiagnosisSummary{
			DiagnosisID: diagnosisID,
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
			ID:       "j1",
			Category: "experience",
			Summary:  "wiring",
			Outcome:  &outcome,
			Evidence: []corediag.StepRef{{TraceID: traceID, SpanID: spanID, SubjectID: "main"}},
			Score:    0.9,
		}},
	}
	if err := corediag.NewDiagnosisStore(nil).Save(record); err != nil {
		t.Fatal(err)
	}
	return diagnosisID
}

// seedHostOTLPPayload 构造可投影为 TTSE 对话的最小 OTLP 载荷。
func seedHostOTLPPayload(t *testing.T, traceID, spanID string) []byte {
	t.Helper()
	payload := map[string]any{
		"resourceSpans": []any{map[string]any{
			"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
				"traceId":           traceID,
				"spanId":            spanID,
				"name":              "llm.chat",
				"startTimeUnixNano": 1000,
				"endTimeUnixNano":   2000,
				"attributes": []any{
					map[string]any{"key": "gen_ai.operation.name", "value": map[string]any{"stringValue": "chat"}},
					map[string]any{"key": "gen_ai.input.messages", "value": map[string]any{"stringValue": `[{"role":"user","parts":[{"type":"text","content":"fix it"}]}]`}},
					map[string]any{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": `[{"role":"assistant","parts":[{"type":"text","content":"done"}]}]`}},
				},
			}}}},
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func hostSha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func hostStringPtr(value string) *string { return &value }
