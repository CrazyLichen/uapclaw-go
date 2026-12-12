// consensus.go 单元测试：双签交集、单签诊断、合并。
package matcher

import (
	"testing"

	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
)

// consensusMatch 构造测试判决
func consensusMatch(source, target string, confidence float64, accepted bool) *models.LLMMatch {
	return &models.LLMMatch{
		SourceID: source, TargetID: target, RelationType: "can_feed",
		Confidence: confidence, Method: "llm_ontology_match",
		Reasons: []string{"types match"}, Accepted: accepted,
		SupportingFields: map[string]any{"source_outputs": []any{"report"}},
	}
}

// TestConsensusMatches_双签保留 两次均接受取小置信度合并
func TestConsensusMatches_双签保留(t *testing.T) {
	first := []*models.LLMMatch{consensusMatch("a", "b", 0.9, true)}
	second := []*models.LLMMatch{consensusMatch("a", "b", 0.8, true)}
	consensus, diagnostics := ConsensusMatches(first, second)
	if len(diagnostics) != 0 {
		t.Fatalf("不应有诊断: %v", diagnostics)
	}
	if len(consensus) != 1 {
		t.Fatalf("应 1 条共识，got %d", len(consensus))
	}
	match := consensus[0]
	if match.Confidence != 0.8 {
		t.Errorf("置信度应取小，got %v", match.Confidence)
	}
	if match.Method != "llm_consensus_match" || !match.Accepted {
		t.Errorf("方法/采纳不符: %v", match.ToDict())
	}
	raw := match.Raw
	if raw["first_confidence"] != 0.9 || raw["second_confidence"] != 0.8 {
		t.Errorf("raw 应含两轮置信度: %v", raw)
	}
}

// TestConsensusMatches_单签剔除 只出现一轮的记 info 诊断
func TestConsensusMatches_单签剔除(t *testing.T) {
	first := []*models.LLMMatch{consensusMatch("a", "b", 0.9, true)}
	second := []*models.LLMMatch{}
	consensus, diagnostics := ConsensusMatches(first, second)
	if len(consensus) != 0 {
		t.Fatal("单签不应出共识")
	}
	if len(diagnostics) != 1 || diagnostics[0].Code != "no_consensus_match" || diagnostics[0].Severity != "info" {
		t.Fatalf("应记 no_consensus_match info 诊断: %v", diagnostics)
	}
	details := diagnostics[0].Details
	if details["present_in"] != "first_run" || details["missing_consensus_from"] != "second_run" {
		t.Errorf("方向不符: %v", details)
	}
	runDetails := details["second_run"].(map[string]any)
	if runDetails["status"] != "not_returned" {
		t.Errorf("第二轮状态应为 not_returned，got %v", runDetails["status"])
	}
	firstRun := details["first_run"].(map[string]any)
	if firstRun["status"] != "accepted" {
		t.Errorf("第一轮状态应为 accepted，got %v", firstRun["status"])
	}
}

// TestConsensusMatches_未接受不进共识 同键但未接受的走 same_key_not_accepted
func TestConsensusMatches_未接受不进共识(t *testing.T) {
	first := []*models.LLMMatch{consensusMatch("a", "b", 0.9, true)}
	second := []*models.LLMMatch{consensusMatch("a", "b", 0.9, false)}
	consensus, diagnostics := ConsensusMatches(first, second)
	if len(consensus) != 0 {
		t.Fatal("未接受不应出共识")
	}
	details := diagnostics[0].Details
	secondRun := details["second_run"].(map[string]any)
	if secondRun["status"] != "same_key_not_accepted" {
		t.Errorf("第二轮应为 same_key_not_accepted，got %v", secondRun["status"])
	}
}

// TestConsensusMatches_对称差双向 两个方向的单签都记诊断
func TestConsensusMatches_对称差双向(t *testing.T) {
	first := []*models.LLMMatch{consensusMatch("a", "b", 0.9, true)}
	second := []*models.LLMMatch{consensusMatch("c", "d", 0.9, true)}
	_, diagnostics := ConsensusMatches(first, second)
	if len(diagnostics) != 2 {
		t.Fatalf("两个单签应记 2 条诊断，got %d", len(diagnostics))
	}
}

// TestConsensusMatches_支撑字段合并 列表去重合并
func TestConsensusMatches_支撑字段合并(t *testing.T) {
	first := consensusMatch("a", "b", 0.9, true)
	first.SupportingFields = map[string]any{"source_outputs": []any{"report", "summary"}}
	second := consensusMatch("a", "b", 0.8, true)
	second.SupportingFields = map[string]any{"source_outputs": []any{"report"}}
	consensus, _ := ConsensusMatches([]*models.LLMMatch{first}, []*models.LLMMatch{second})
	outputs := consensus[0].SupportingFields["source_outputs"].([]any)
	if len(outputs) != 2 {
		t.Errorf("应去重合并为 2，got %v", outputs)
	}
}
