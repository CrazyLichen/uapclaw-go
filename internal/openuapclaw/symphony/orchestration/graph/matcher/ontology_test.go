// ontology.go 单元测试：fake LLM 全链、缓存复用、共识、快失败、进度事件。
package matcher

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// fakeLLM 可脚本化响应的假模型
type fakeLLM struct {
	responses []string // 顺序响应
	calls     atomic.Int64
}

func (f *fakeLLM) Invoke(_ context.Context, _ interfaces.SymphonyMessages, _ *interfaces.InvokeOptions) (any, error) {
	index := int(f.calls.Add(1)) - 1
	if index >= len(f.responses) {
		return map[string]any{"content": `{"matches":[]}`}, nil
	}
	return map[string]any{"content": f.responses[index]}, nil
}

// alwaysResponder 恒定响应
type alwaysResponder string

func (f alwaysResponder) Invoke(_ context.Context, _ interfaces.SymphonyMessages, _ *interfaces.InvokeOptions) (any, error) {
	return map[string]any{"content": string(f)}, nil
}

// testRegistry 测试登记表
func testRegistry() *models.SkillRegistry {
	return &models.SkillRegistry{
		Skills: map[string]fingerprint.FingerprintLike{
			"a": {ID: "a", Name: "A"},
			"b": {ID: "b", Name: "B"},
		},
	}
}

// testCandidates 测试候选
func testCandidates() []*models.RelationCandidate {
	return []*models.RelationCandidate{{
		SourceID: "a", TargetID: "b",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"exact_io_match"},
		Priority:         "high",
		Evidence: map[string]any{
			"directions": map[string]any{
				"a->b": map[string]any{
					"source_outputs": []any{map[string]any{"name": "report", "type": "text"}},
					"target_inputs":  []any{map[string]any{"name": "report", "type": "text"}},
					"port_mappings":  []any{map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text"}},
				},
			},
		},
	}}
}

// compactOK 合法 compact 判决
const compactOK = `{"matches":[{"id":"c1","direction":"forward","confidence":0.9,"reason":"same"}]}`

// TestOntologyMatcher_Match_NoCache 无缓存单轮（require_consensus=false）
func TestOntologyMatcher_Match_NoCache(t *testing.T) {
	matcher, err := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: false,
		BatchSize:        12,
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	matches, err := matcher.Match(context.Background(), testRegistry(), testCandidates())
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	if len(matches) != 1 || !matches[0].Accepted {
		t.Fatalf("应 1 条采纳判决: %v", matches)
	}
	if matcher.Stats.ResolvedCount != 1 {
		t.Errorf("统计应 resolved=1: %v", matcher.Stats)
	}
}

// TestOntologyMatcher_Match_Consensus 共识默认开启：两次同判出共识
func TestOntologyMatcher_Match_Consensus(t *testing.T) {
	matcher, err := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: true,
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	matches, err := matcher.Match(context.Background(), testRegistry(), testCandidates())
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	if len(matches) != 1 || matches[0].Method != "llm_consensus_match" {
		t.Fatalf("应出共识判决: %v", matches)
	}
}

// TestOntologyMatcher_Match_ConsensusDisagreement 分歧判决记 no_consensus 诊断且不出匹配
func TestOntologyMatcher_Match_ConsensusDisagreement(t *testing.T) {
	// forward 轮接受、reverse 轮无证据 → 无共识
	responder := &fakeLLM{responses: []string{
		`{"matches":[{"id":"c1","direction":"forward","confidence":0.9}]}`,
		`{"matches":[{"id":"c1","direction":"reverse","confidence":0.3}]}`,
	}}
	matcher, _ := NewOntologyMatcher(responder, MatcherParams{RequireConsensus: true})
	matches, err := matcher.Match(context.Background(), testRegistry(), testCandidates())
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("分歧不应出判决: %v", matches)
	}
	found := false
	for _, diagnostic := range matcher.Diagnostics {
		if diagnostic.Code == "no_consensus_match" {
			found = true
		}
	}
	if !found {
		t.Errorf("应记 no_consensus_match 诊断: %v", matcher.Diagnostics)
	}
}

// TestOntologyMatcher_Match_InvalidJSON 快失败：非法 JSON 整体报错（拍板④）
func TestOntologyMatcher_Match_InvalidJSON(t *testing.T) {
	responder := alwaysResponder("not json at all {")
	matcher, _ := NewOntologyMatcher(responder, MatcherParams{RequireConsensus: false})
	_, err := matcher.Match(context.Background(), testRegistry(), testCandidates())
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("非法 JSON 应报错: %v", err)
	}
}

// TestOntologyMatcher_Match_CacheReuse 缓存命中复用（第二次 calls 不增）
func TestOntologyMatcher_Match_CacheReuse(t *testing.T) {
	responder := alwaysResponder(compactOK)
	path := t.TempDir() + "/relation_matches.json"
	matcher, _ := NewOntologyMatcher(responder, MatcherParams{
		RequireConsensus: false,
		HasCache:         true,
		CachePath:        path,
		Fingerprints: []fingerprint.FingerprintLike{
			{ID: "a", Name: "A"}, {ID: "b", Name: "B"},
		},
	})
	if _, err := matcher.Match(context.Background(), testRegistry(), testCandidates()); err != nil {
		t.Fatalf("首轮失败: %v", err)
	}
	if matcher.Stats.ResolvedCount != 1 || matcher.Stats.StoredCount != 1 {
		t.Fatalf("首轮应 resolved=1 stored=1: %v", matcher.Stats)
	}
	reloaded, _ := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: false,
		HasCache:         true,
		CachePath:        path,
		Fingerprints: []fingerprint.FingerprintLike{
			{ID: "a", Name: "A"}, {ID: "b", Name: "B"},
		},
	})
	matches, err := reloaded.Match(context.Background(), testRegistry(), testCandidates())
	if err != nil {
		t.Fatalf("次轮失败: %v", err)
	}
	if reloaded.Stats.ReusedCount != 1 || reloaded.Stats.ResolvedCount != 0 {
		t.Errorf("次轮应复用: %v", reloaded.Stats)
	}
	if len(matches) != 1 || !matches[0].Accepted {
		t.Errorf("复用判决应一致: %v", matches)
	}
}

// TestOntologyMatcher_ProgressEvents 进度事件序列（matching_start/batch_*/matching_done）
func TestOntologyMatcher_ProgressEvents(t *testing.T) {
	var events []string
	matcher, _ := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: false,
		Progress: func(event string, current, total int, details map[string]any) {
			events = append(events, event)
		},
	})
	_, err := matcher.Match(context.Background(), testRegistry(), testCandidates())
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	want := []string{"matching_start", "batch_start", "batch_done", "matching_done"}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Errorf("事件序列不符: got %v want %v", events, want)
	}
}

// TestOntologyMatcher_IdentityMetadata 身份元数据键与脱敏
func TestOntologyMatcher_IdentityMetadata(t *testing.T) {
	matcher, _ := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: true,
		GraphConfig:      map[string]any{"batch_size": 12},
		Thresholds:       map[string]float64{"can_feed": 0.7},
	})
	identity, err := matcher.IdentityMetadata()
	if err != nil {
		t.Fatalf("身份失败: %v", err)
	}
	for _, key := range []string{"matcher_version", "prompt_version", "match_schema_version",
		"cache_record_schema_version", "cache_index_schema_version", "graph_config",
		"batch_size", "max_workers", "require_consensus", "consensus_runs", "thresholds"} {
		if _, ok := identity[key]; !ok {
			t.Errorf("身份缺键 %s: %v", key, identity)
		}
	}
	if identity["matcher_version"] != MatcherVersion {
		t.Errorf("版本不符: %v", identity["matcher_version"])
	}
	if identity["consensus_runs"] != 2 {
		t.Errorf("双签应 consensus_runs=2: %v", identity["consensus_runs"])
	}
	manifest, err := matcher.ManifestMetadata()
	if err != nil {
		t.Fatalf("manifest 失败: %v", err)
	}
	if _, ok := manifest["relation_cache"]; !ok {
		t.Errorf("manifest 应含 relation_cache: %v", manifest)
	}
}

// TestOntologyMatcher_MultiBatch 分批（batch_size=1 两个候选两批）
func TestOntologyMatcher_MultiBatch(t *testing.T) {
	candidates := append(testCandidates(), &models.RelationCandidate{
		SourceID: "b", TargetID: "a",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"exact_io_match"},
		Priority:         "high",
		Evidence: map[string]any{
			"directions": map[string]any{
				"b->a": map[string]any{
					"source_outputs": []any{map[string]any{"name": "report", "type": "text"}},
					"target_inputs":  []any{map[string]any{"name": "report", "type": "text"}},
					"port_mappings":  []any{map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text"}},
				},
			},
		},
	})
	matcher, _ := NewOntologyMatcher(alwaysResponder(compactOK), MatcherParams{
		RequireConsensus: false,
		BatchSize:        1,
	})
	matches, err := matcher.Match(context.Background(), testRegistry(), candidates)
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	if len(matches) != 2 {
		t.Errorf("两批各 1 条，应 2 条判决，got %d", len(matches))
	}
}
