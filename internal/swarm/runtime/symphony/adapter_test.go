package symphony

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

func TestScanResultProvider_三方法(t *testing.T) {
	provider := &ScanResultCapabilityProvider{Result: &fingerprint.ScanResult{}}
	caps, err := provider.Capabilities(context.Background())
	if err != nil || len(caps) != 0 {
		t.Fatalf("Capabilities: %v %v", caps, err)
	}
	// 空扫描结果 SourceSnapshot 可为 nil（scanner BuildSourceSnapshot 空集语义）
	snapshot, err := provider.SourceSnapshot(context.Background())
	if err != nil {
		t.Fatalf("SourceSnapshot: %v", err)
	}
	_ = snapshot
	snap2, caps2, err := provider.InventorySnapshot(context.Background())
	if err != nil {
		t.Fatalf("InventorySnapshot: %v", err)
	}
	_ = snap2
	_ = caps2
}

func TestCandidateIDsFromSkillIDs(t *testing.T) {
	if CandidateIDsFromSkillIDs(nil) != nil {
		t.Fatal("nil 应 nil")
	}
	got := CandidateIDsFromSkillIDs([]string{"skill:a", "", "skill:a", "skill:b"})
	if len(got) != 2 || got[0] != "skill:a" || got[1] != "skill:b" {
		t.Fatalf("got = %v", got)
	}
}

func TestOrchestrationConfigFromSwarm_模式覆盖与动态开关(t *testing.T) {
	config := &swarmcommon.SymphonyConfig{
		Orchestration: swarmcommon.SymphonyOrchestrationConfig{Mode: "beam", TopK: 5, MaxDepth: 3, MinEdgeConfidence: 0.8},
		Evolution:     swarmcommon.SymphonyEvolutionConfig{Flow: swarmcommon.SymphonyFlowDistillConfig{Enabled: true}},
	}
	cfg, err := OrchestrationConfigFromSwarm(config, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != "beam" || cfg.TopK != 5 || !cfg.DynamicGraphEnabled {
		t.Fatalf("cfg = %+v", cfg)
	}
	// mode 显式覆盖
	cfg2, err := OrchestrationConfigFromSwarm(config, "fast")
	if err != nil || cfg2.Mode != "fast" {
		t.Fatalf("覆盖: %+v %v", cfg2, err)
	}
}

func TestGraphBuildOrchestrationConfigFromSwarm_构建期阈值(t *testing.T) {
	config := &swarmcommon.SymphonyConfig{
		Orchestration: swarmcommon.SymphonyOrchestrationConfig{Mode: "fast", TopK: 3, MaxDepth: 4, MinEdgeConfidence: 0.8},
		Build:         swarmcommon.SymphonyBuildConfig{MinEdgeConfidence: 0.5},
	}
	cfg, err := GraphBuildOrchestrationConfigFromSwarm(config)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinEdgeConfidence != 0.5 {
		t.Fatalf("应用 build 阈值: %v", cfg.MinEdgeConfidence)
	}
}

func TestGraphConfigFromSwarm_五键(t *testing.T) {
	config := &swarmcommon.SymphonyConfig{
		Build: swarmcommon.SymphonyBuildConfig{Workers: 2, BatchSize: 8, MaxCandidatesPerSkillRelation: 16, RequireConsensus: true, MinEdgeConfidence: 0.6},
	}
	got := GraphConfigFromSwarm(config)
	if got["workers"] != 2 || got["batch_size"] != 8 || got["max_candidates_per_skill_relation"] != 16 || got["require_consensus"] != true || got["min_edge_confidence"] != 0.6 {
		t.Fatalf("got = %v", got)
	}
}

func TestFingerprintSettingsFromSwarm(t *testing.T) {
	config := &swarmcommon.SymphonyConfig{
		Fingerprint: swarmcommon.SymphonyFingerprintConfig{
			Extraction: swarmcommon.FingerprintExtractionConfig{Workers: 3, BatchSize: 2, BodyLimit: intPtr(1000)},
		},
	}
	// 无 llm → 关抽取、空签名
	settings := FingerprintSettingsFromSwarm(config, nil)
	if settings.EnableLLMExtraction || settings.ConfigurationSignature != "" {
		t.Fatalf("settings = %+v", settings)
	}
	if settings.BatchSize != 2 || settings.MaxConcurrency != 3 || settings.BodyLimit != 1000 {
		t.Fatalf("覆盖面: %+v", settings)
	}
	if !settings.CacheEnabled || settings.ExtractionProtocolVersion == "" {
		t.Fatalf("缺省面: %+v", settings)
	}
	// 有 llm → 开抽取 + 签名
	llm := &LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"}, ModelConfigObj: map[string]any{"model_name": "m"}}
	settings2 := FingerprintSettingsFromSwarm(config, llm)
	if !settings2.EnableLLMExtraction || settings2.ConfigurationSignature == "" {
		t.Fatalf("llm 面: %+v", settings2)
	}
	// body_limit 缺省 → defaults（16000）
	config.Fingerprint.Extraction.BodyLimit = nil
	settings3 := FingerprintSettingsFromSwarm(config, nil)
	if settings3.BodyLimit != 16000 {
		t.Fatalf("缺省 body_limit: %d", settings3.BodyLimit)
	}
}

func TestLLMConfigSignature_转发一致(t *testing.T) {
	llm := &LLMConfig{Model: "m", ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"}, ModelConfigObj: map[string]any{"model_name": "m"}}
	if LLMConfigSignature(llm) != llm.IdentityDigest() {
		t.Fatal("应转发 identity_digest")
	}
}

func intPtr(v int) *int { return &v }
