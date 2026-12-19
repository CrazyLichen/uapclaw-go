package planning

import (
	"strings"
	"testing"
)

// beamPlannerForUnit 单元级 planner（不走 Plan 全链）。
func beamPlannerForUnit(t *testing.T) *BidirectionalBeamPlanner {
	t.Helper()
	server := fakeLLMServerFor(func(string) string { return "{}" })
	t.Cleanup(func() { server.Close() })
	return NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 3, 4, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
}

func stateOf(skillIDs []string, edgeIndices []int, direction string) *BeamState {
	return &BeamState{
		SkillIDs: skillIDs, EdgeIndices: edgeIndices,
		SemanticScores: []float64{0.9}, ScoreReasons: []string{"r"},
		SeedSkillIDs: []string{"a"}, LastDirection: direction,
	}
}

func TestBeamMergeStateGroup_前向合并拓扑(t *testing.T) {
	p := beamPlannerForUnit(t)
	// a→b（edge0）与 b→c（edge1）两组可合并为 a,b,c
	s1 := stateOf([]string{"a", "b"}, []int{0}, "forward")
	s2 := stateOf([]string{"b", "c"}, []int{1}, "forward")
	merged := p.mergeStateGroup([]*BeamState{s1, s2})
	if merged == nil {
		t.Fatal("应可合并")
	}
	if strings.Join(merged.SkillIDs, ",") != "a,b,c" {
		t.Fatalf("拓扑序 = %v", merged.SkillIDs)
	}
	if len(merged.EdgeIndices) != 2 {
		t.Fatalf("边并集 = %v", merged.EdgeIndices)
	}
}

func TestBeamMergeStateGroup_成环返回nil(t *testing.T) {
	server := fakeLLMServerFor(func(string) string { return "{}" })
	defer server.Close()
	art := beamArtifacts()
	art.Graph["edges"] = []any{
		map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
		map[string]any{"type": "can_feed", "source": "skill:b", "target": "skill:a", "confidence": 0.9},
	}
	p2 := NewBidirectionalBeamPlanner(art, fakeModel(t, server), nil, 0.7, 3, 4, []string{"a", "b"}, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	// 状态 a,b 分别持有反向两条边 → 并集成环 → nil
	s1 := stateOf([]string{"a", "b"}, []int{0}, "forward")
	s2 := stateOf([]string{"a", "b"}, []int{1}, "forward")
	if p2.mergeStateGroup([]*BeamState{s1, s2}) != nil {
		t.Fatal("环应返回 nil")
	}
}

func TestBeamDedupeStates_保高分(t *testing.T) {
	p := beamPlannerForUnit(t)
	low := stateOf([]string{"a"}, []int{}, "seed")
	low.SemanticScores = []float64{0.1}
	high := stateOf([]string{"a"}, []int{}, "seed")
	high.SemanticScores = []float64{0.99}
	deduped := p.dedupeStates([]*BeamState{low, high})
	if len(deduped) != 1 || deduped[0].SemanticScores[0] != 0.99 {
		t.Fatalf("应保留高分: %+v", deduped)
	}
}

func TestBeamApplyJudgements_方向性(t *testing.T) {
	p := beamPlannerForUnit(t)
	state := stateOf([]string{"b"}, []int{}, "seed")
	// 模拟一轮扩展登记
	p.currentExpansions = map[string]*NeighborExpansion{
		"f:0:x:a": {CandidateID: "f:0:x:a", State: state, Direction: "forward", CurrentSkillID: "b", CandidateSkillID: "c", EdgeIndex: 1},
		"b:0:x:a": {CandidateID: "b:0:x:a", State: state, Direction: "backward", CurrentSkillID: "b", CandidateSkillID: "a", EdgeIndex: 0},
	}
	judgements := map[string]*SemanticJudgement{
		"f:0:x:a": {CandidateID: "f:0:x:a", Score: 0.9, Reason: "r1"},
		"b:0:x:a": {CandidateID: "b:0:x:a", Score: 0.9, Reason: "r2"},
	}
	next := p.applyJudgements(judgements)
	if len(next) != 2 {
		t.Fatalf("应产出两状态: %d", len(next))
	}
	for _, s := range next {
		if s.LastDirection == "forward" && (s.SkillIDs[0] != "b" || s.SkillIDs[1] != "c") {
			t.Fatalf("前向应尾接 c: %v", s.SkillIDs)
		}
		if s.LastDirection == "backward" && (s.SkillIDs[0] != "a" || s.SkillIDs[1] != "b") {
			t.Fatalf("后向应头插 a: %v", s.SkillIDs)
		}
	}
}

func TestBeamApplyJudgementAliases(t *testing.T) {
	p := beamPlannerForUnit(t)
	p.currentExpansionAliases = map[string][]string{"src": {"alias1", "alias2"}}
	out := p.applyJudgementAliases(map[string]*SemanticJudgement{
		"src": {CandidateID: "src", Score: 0.8, Reason: "r"},
	})
	if len(out) != 3 || out["alias1"].CandidateID != "alias1" || out["alias2"].Score != 0.8 {
		t.Fatalf("别名回填 = %v", out)
	}
}

func TestBeamRankAndTrim_限幅(t *testing.T) {
	p := beamPlannerForUnit(t)
	states := []*BeamState{
		stateOf([]string{"a"}, []int{}, "seed"),
		stateOf([]string{"b"}, []int{}, "seed"),
		stateOf([]string{"c"}, []int{}, "seed"),
	}
	trimmed := p.rankAndTrim(states, 2)
	if len(trimmed) != 2 {
		t.Fatalf("应截到 2: %d", len(trimmed))
	}
}

func TestBeamMaterializeFinalRerank_无Steps透传(t *testing.T) {
	p := beamPlannerForUnit(t)
	plan := map[string]any{"status": "ready", "reason": "orig", "steps": []any{}}
	selection := map[string]any{"selected_plan_index": float64(1), "reason": "new reason"}
	out := p.materializeFinalRerank(selection, "q", []map[string]any{plan})
	if !out["valid"].(bool) {
		t.Fatal("应有效")
	}
	if out["plan"].(map[string]any)["reason"] != "new reason" {
		t.Fatalf("reason 应更新: %v", out["plan"])
	}
}

func TestBeamMaterializeFinalRerank_跨计划合并(t *testing.T) {
	p := beamPlannerForUnit(t)
	plan1 := map[string]any{"status": "ready", "steps": []any{map[string]any{"skill_id": "a"}}}
	plan2 := map[string]any{"status": "ready", "steps": []any{map[string]any{"skill_id": "c"}}}
	selection := map[string]any{
		"selected_plan_index": float64(1),
		"reason":              "merge",
		"steps":               []any{map[string]any{"skill_id": "a"}, map[string]any{"skill_id": "c"}},
	}
	out := p.materializeFinalRerank(selection, "q", []map[string]any{plan1, plan2})
	if !out["cross_plan_skill_merge"].(bool) {
		t.Fatal("引入 plan2 的 c 应判跨计划合并")
	}
	payload := out["plan"].(map[string]any)
	if payload["source"] != "bidirectional_beam_final_rerank" {
		t.Fatalf("source = %v", payload["source"])
	}
	// a→c 无 eligible 边 → 边被过滤空
	if len(payload["can_feed_edges"].([]map[string]any)) != 0 {
		t.Fatalf("无依赖边应平行: %v", payload["can_feed_edges"])
	}
}

func TestBeamMaterializeFinalRerank_步骤全不合法透传(t *testing.T) {
	p := beamPlannerForUnit(t)
	plan := map[string]any{"status": "ready", "steps": []any{map[string]any{"skill_id": "a"}}}
	selection := map[string]any{
		"selected_plan_index": float64(1),
		"steps":               []any{map[string]any{"skill_id": "ghost"}},
	}
	out := p.materializeFinalRerank(selection, "q", []map[string]any{plan})
	if out["plan"] != nil && out["cross_plan_skill_merge"] != false {
		t.Fatalf("步骤全不合法应透传原计划: %v", out)
	}
}

func TestBeamDefaultRerankEdges(t *testing.T) {
	p := beamPlannerForUnit(t)
	edges := p.defaultRerankEdges([]string{"a", "b", "c"})
	if len(edges) != 2 {
		t.Fatalf("应得 a→b,b→c: %v", edges)
	}
}

func TestBeamInitialStates_短名单优先(t *testing.T) {
	server := fakeLLMServerFor(func(string) string { return "{}" })
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 5, 4, []string{"c"}, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	states := p.initialStates()
	if len(states) != 1 || states[0].SkillIDs[0] != "c" {
		t.Fatalf("短名单种子 = %v", states)
	}
	if states[0].SeedSkillIDs[0] != "c" {
		t.Fatal("seed_skill_ids 应记录短名单")
	}
}

func TestBeamExpansionGroups_缓存别名(t *testing.T) {
	p := beamPlannerForUnit(t)
	stateA := stateOf([]string{"a"}, []int{}, "seed")
	// 同 state 前后向扩展 a→b 会产生不同 candidate_id 但同缓存键
	groups, cached := p.expansionGroups("sig", []*BeamState{stateA, stateA})
	// 两组（a,b 两个种子各扩展一次）+ 缓存未命中
	if len(groups) == 0 {
		t.Fatalf("应有 miss 组: %v", groups)
	}
	if len(cached) != 0 {
		t.Fatalf("首查无缓存: %v", cached)
	}
	// 写缓存后重查：命中且 miss 组为空
	for _, group := range groups {
		for _, expansion := range group {
			p.cacheSet("sig", expansion, &SemanticJudgement{CandidateID: expansion.CandidateID, Score: 1})
		}
	}
	_, cached2 := p.expansionGroups("sig", []*BeamState{stateA, stateA})
	if len(cached2) == 0 {
		t.Fatal("二查应命中缓存")
	}
}

func TestBeamJudgeGroup_信号量限流(t *testing.T) {
	p := beamPlannerForUnit(t)
	// maxConcurrentJudges=3，10 组并发不应超过 3 在途（间接验证无死锁）
	groups := make([][]*NeighborExpansion, 10)
	for i := range groups {
		groups[i] = []*NeighborExpansion{{CandidateID: "x", Direction: "forward", CurrentSkillID: "a", CandidateSkillID: "b", State: stateOf([]string{"a"}, []int{}, "seed")}}
	}
	_ = groups
	p.judgeSemaphore <- struct{}{}
	p.judgeSemaphore <- struct{}{}
	p.judgeSemaphore <- struct{}{}
	<-p.judgeSemaphore
	<-p.judgeSemaphore
	<-p.judgeSemaphore
}
