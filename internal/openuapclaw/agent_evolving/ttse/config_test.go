package ttse

import (
	"path/filepath"
	"testing"
)

func TestNormalizeConsultRetrieveMode(t *testing.T) {
	cases := []struct {
		value any
		want  ConsultRetrieveMode
	}{
		{"hybrid", ConsultRetrieveHybrid},
		{"HYBRID", ConsultRetrieveHybrid},
		{" embed ", ConsultRetrieveEmbed},
		{"bm25", ConsultRetrieveBM25},
		{nil, ConsultRetrieveHybrid},
		{"", ConsultRetrieveHybrid},
		{"bogus", ConsultRetrieveHybrid},
		{42, ConsultRetrieveHybrid},
	}
	for _, tc := range cases {
		if got := NormalizeConsultRetrieveMode(tc.value); got != tc.want {
			t.Errorf("NormalizeConsultRetrieveMode(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestNewTTSEConfig_默认值(t *testing.T) {
	cfg := NewTTSEConfig()
	if cfg.StorePath != ".ttse/bank.json" || cfg.EmbeddingMaxRPS != 4.0 || cfg.DedupThreshold != 0.88 {
		t.Fatalf("核心存储缺省不符: %+v", cfg)
	}
	if !cfg.InjectEnabled || !cfg.EvolveEnabled || cfg.TrajectoryExportEnabled || cfg.TrajectoryExportPath != "" {
		t.Fatalf("开关缺省不符: %+v", cfg)
	}
	if cfg.SuccessThreshold != 0.999 || cfg.BatchSize != 1 || cfg.BatchTrajBudget != 0 || cfg.TrajCharBudget != 0 {
		t.Fatalf("诱导/批处理缺省不符: %+v", cfg)
	}
	if cfg.ConsultMaxChars != 8000 || cfg.ConsultMaxRules != 40 || cfg.ConsultTopK != 8 ||
		cfg.ConsultRetrieveMode != "hybrid" || cfg.ConsultRRFK != 60 {
		t.Fatalf("consult 缺省不符: %+v", cfg)
	}
	if cfg.InjectPersistMinSecs != 30.0 || cfg.InjectPersistMinHits != 16 ||
		cfg.DetectMinToolCalls != 5 || cfg.DetectMaxOutputPaths != 20 || cfg.DetectFinalReplyChars != 1500 {
		t.Fatalf("注入/判分缺省不符: %+v", cfg)
	}
	if cfg.InduceLLMPolicy.AttemptTimeoutSecs != 150 || cfg.InduceLLMPolicy.TotalBudgetSecs != 300 ||
		cfg.InduceLLMPolicy.MaxAttempts != 2 || cfg.InduceLLMPolicy.BackoffBaseSecs != 1.0 ||
		!cfg.InduceLLMPolicy.RetryEmptyResponse {
		t.Fatalf("induce policy 缺省不符: %+v", cfg.InduceLLMPolicy)
	}
	if cfg.DetectLLMPolicy.AttemptTimeoutSecs != 30 || cfg.DetectLLMPolicy.TotalBudgetSecs != 35 ||
		cfg.DetectLLMPolicy.MaxAttempts != 1 {
		t.Fatalf("detect policy 缺省不符: %+v", cfg.DetectLLMPolicy)
	}
	if !cfg.DreamEnabled || cfg.DreamInterval != 20 || cfg.DreamMinHours != 24.0 || cfg.DreamMinRules != 8 ||
		cfg.DreamSoftLo != 0.72 || cfg.DreamClusterMinSize != 2 || cfg.DreamMaxLLMMerges != 15 ||
		cfg.DreamMergeMaxRules != 20 || cfg.DreamCategoryMaxRules != 80 || !cfg.DreamLLMClusterEnabled ||
		cfg.DreamTTLDays != 90 || !cfg.DreamPruneEnabled || !cfg.DreamPurgeTipsEnabled ||
		cfg.DreamPurgeBatchSize != 100 || cfg.DreamPurgeMaxChars != 16000 {
		t.Fatalf("dream 缺省不符: %+v", cfg)
	}
}

func TestTTSEConfig_ResolvedDreamPaths(t *testing.T) {
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join("root", ".ttse", "work", "bank.json")
	if got, want := cfg.ResolvedDreamStatePath(), filepath.Join("root", ".ttse", "work", "dream-state.json"); got != want {
		t.Errorf("ResolvedDreamStatePath = %q, want %q", got, want)
	}
	if got, want := cfg.ResolvedDreamClustersPath(), filepath.Join("root", ".ttse", "work", "dream", "dream-clusters.json"); got != want {
		t.Errorf("ResolvedDreamClustersPath = %q, want %q", got, want)
	}
	cfg.DreamStatePath = "/custom/state.json"
	cfg.DreamClustersPath = "/custom/clusters.json"
	if cfg.ResolvedDreamStatePath() != "/custom/state.json" || cfg.ResolvedDreamClustersPath() != "/custom/clusters.json" {
		t.Errorf("显式路径未被优先采用")
	}
	// store_path 无目录（纯文件名）时回落 .ttse 目录。
	cfg2 := NewTTSEConfig()
	cfg2.StorePath = "bank.json"
	if got, want := cfg2.ResolvedDreamStatePath(), filepath.Join(".ttse", "dream-state.json"); got != want {
		t.Errorf("无目录 store_path ResolvedDreamStatePath = %q, want %q", got, want)
	}
}
