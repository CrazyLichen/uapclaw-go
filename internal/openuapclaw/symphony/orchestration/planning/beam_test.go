package planning

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// parseJudgeAndRespond 解析 judge 载荷中的 candidates 并按给定分数回应。
func parseJudgeAndRespond(user string, score float64) string {
	var payload struct {
		Candidates []struct {
			CandidateID string `json:"candidate_id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal([]byte(user), &payload)
	items := []string{}
	for _, candidate := range payload.Candidates {
		items = append(items, fmt.Sprintf(`{"candidate_id":"%s","score":%s,"reason":"r"}`, candidate.CandidateID, strconv.FormatFloat(score, 'f', -1, 64)))
	}
	return `{"judgements":[` + strings.Join(items, ",") + `]}`
}

// beamArtifacts 链式图：a→b→c（b 依赖 a 的 report）。
func beamArtifacts() *Artifacts {
	return &Artifacts{GraphDirStr: "/tmp/fake-graph",
		Skills: []map[string]any{
			{"id": "a", "name": "A", "type": "skill", "inputs": []any{}, "outputs": []any{map[string]any{"name": "report", "type": "text"}}},
			{"id": "b", "name": "B", "type": "skill", "inputs": []any{map[string]any{"name": "report", "type": "text", "required": true}}, "outputs": []any{}},
			{"id": "c", "name": "C", "type": "skill", "inputs": []any{}, "outputs": []any{}},
		},
		Graph: map[string]any{"edges": []any{
			map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
			map[string]any{"type": "can_feed", "source": "skill:b", "target": "skill:c", "confidence": 0.8},
		}},
	}
}

// beamJudgeJSON 判断响应构造。
func beamJudgeJSON(scores map[string]float64) string {
	items := []string{}
	for id, score := range scores {
		items = append(items, `{"candidate_id":"`+id+`","score":`+strconv.FormatFloat(score, 'f', -1, 64)+`,"reason":"r"}`)
	}
	return `{"judgements":[` + strings.Join(items, ",") + `]}`
}

// beamRerankJSON 重排响应。
func beamRerankJSON(index int, steps []string) string {
	items := []string{}
	for _, id := range steps {
		items = append(items, `{"skill_id":"`+id+`","reason":"r"}`)
	}
	return `{"selected_plan_index":` + strconv.Itoa(index) + `,"reason":"best","steps":[` + strings.Join(items, ",") + `]}`
}

func TestBeamPlan_两轮扩展收敛Ready(t *testing.T) {
	// 种子 a → 候选 b（judge 0.9）→ 候选 c（judge 0.9）→ rerank 采纳步骤 a,b,c
	server := fakeLLMServerFor(func(user string) string {
		if strings.Contains(user, `"candidates"`) {
			return parseJudgeAndRespond(user, 0.9)
		}
		// rerank：接受 index 1，步骤 a,b,c
		return beamRerankJSON(1, []string{"a", "b", "c"})
	})
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	res, err := p.Plan(context.Background(), "produce a report then finish")
	if err != nil {
		t.Fatal(err)
	}
	if res["planning_mode"] != "bidirectional_beam" {
		t.Fatalf("planning_mode = %v", res["planning_mode"])
	}
	if res["status"] != "ready" {
		t.Fatalf("status = %v（detail=%v）", res["status"], res["reason"])
	}
	decision := res["decision"].(map[string]any)
	if decision["validated_count"] == 0 {
		t.Fatalf("无产出计划: %v", res)
	}
	if res["candidate_edge_count"] != 2 {
		t.Fatalf("candidate_edge_count = %v", res["candidate_edge_count"])
	}
}

func TestBeamPlan_判断缓存命中(t *testing.T) {
	// judgeGroups 并发执行，handler goroutine 递增必须 atomic（主 goroutine 读）
	var judgeCalls atomic.Int64
	server := fakeLLMServerFor(func(user string) string {
		if strings.Contains(user, `"direction"`) {
			judgeCalls.Add(1)
			return parseJudgeAndRespond(user, 0.9)
		}
		return beamRerankJSON(1, []string{"a", "b"})
	})
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	if _, err := p.Plan(context.Background(), "same query"); err != nil {
		t.Fatal(err)
	}
	secondJudgeCalls := judgeCalls.Load()
	// 同 planner 二次 Plan：缓存命中，判断调用不再增加
	if _, err := p.Plan(context.Background(), "same query"); err != nil {
		t.Fatal(err)
	}
	if judgeCalls.Load() != secondJudgeCalls {
		t.Fatalf("缓存应命中: first=%d second=%d", secondJudgeCalls, judgeCalls.Load())
	}
	if p.cacheHits == 0 {
		t.Fatal("cacheHits 应大于 0")
	}
}

func TestBeamPlan_判失败快失败传播(t *testing.T) {
	// judge 阶段端点返回不可解析 JSON → InvokeJSON 不报错但解析空；真正错误路径：
	// 端点断连 → InvokeJSON 返回 error → Plan 传播
	server := fakeLLMServerFor(func(string) string { return "{}" })
	server.Close() // 立即关闭制造连接失败
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	_, err := p.Plan(context.Background(), "q")
	if err == nil {
		t.Fatal("端点不可达应传播错误")
	}
}

func TestBeamPlan_未知名单丢弃与Clamp(t *testing.T) {
	server := fakeLLMServerFor(func(user string) string {
		if strings.Contains(user, `"direction"`) {
			return `{"judgements":[{"candidate_id":"ghost","score":1.0},{"candidate_id":"known","score":5.0}]}`
		}
		return beamRerankJSON(1, nil)
	})
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	res, err := p.Plan(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	// ghost 丢弃、"known" 不在扩展名单 → 全丢 → 只剩种子状态（默认种子=边双端点 a,b）
	if res["candidate_skill_count"] != 2 {
		t.Fatalf("未知名单应全丢: candidate_count=%v", res["candidate_skill_count"])
	}
	_ = res
}

func TestBeamPlan_FinalRerank失败不Fail(t *testing.T) {
	server := fakeLLMServerFor(func(user string) string {
		if strings.Contains(user, `"direction"`) {
			return parseJudgeAndRespond(user, 0.9)
		}
		return "BAD-JSON-!!"
	})
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, nil, "cn", nil, "")
	res, err := p.Plan(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	decision := res["decision"].(map[string]any)
	rerank := decision["final_rerank"].(map[string]any)
	if rerank["applied"] != false || rerank["error"] == "" {
		t.Fatalf("rerank 失败应记 error 不 fail: %v", rerank)
	}
}

func TestBeamGraph_节点边去重(t *testing.T) {
	g := NewBeamSearchGraph(map[string]map[string]any{
		"a": {"id": "a", "name": "A"},
		"b": {"id": "b", "name": "B"},
	})
	state := &BeamState{SkillIDs: []string{"a"}, EdgeIndices: []int{}, SemanticScores: []float64{}, ScoreReasons: []string{}, SeedSkillIDs: []string{"a"}, LastDirection: "seed"}
	g.AddSeed("a")
	g.AddCandidate(&NeighborExpansion{CandidateID: "f1", State: state, Direction: "forward", CurrentSkillID: "a", CandidateSkillID: "b", EdgeIndex: 0})
	g.AddCandidate(&NeighborExpansion{CandidateID: "f1", State: state, Direction: "forward", CurrentSkillID: "a", CandidateSkillID: "b", EdgeIndex: 0})
	snap := g.Snapshot()
	if len(snap["nodes"].([]map[string]any)) != 2 {
		t.Fatalf("重复候选应去重: %v", snap["nodes"])
	}
	if len(snap["edges"].([]map[string]any)) != 1 {
		t.Fatalf("重复边应去重: %v", snap["edges"])
	}
}

func TestBeamPlan_进度事件序列(t *testing.T) {
	events := []string{}
	server := fakeLLMServerFor(func(user string) string {
		if strings.Contains(user, `"direction"`) {
			return parseJudgeAndRespond(user, 0.9)
		}
		return beamRerankJSON(1, []string{"a", "b"})
	})
	defer server.Close()
	p := NewBidirectionalBeamPlanner(beamArtifacts(), fakeModel(t, server), nil, 0.7, 2, 3, nil, DefaultMaxConcurrentJudges, func(item map[string]any) {
		events = append(events, item["event"].(string))
	}, "cn", nil, "")
	if _, err := p.Plan(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0] != "started" || events[len(events)-1] != "completed" {
		t.Fatalf("事件序列 = %v", events)
	}
	for _, event := range events {
		switch event {
		case "started", "candidates_found", "candidates_judged", "graph_merged", "completed":
		default:
			t.Fatalf("未知事件 %s", event)
		}
	}
}

func TestRequiredOutputTypesFromQuery(t *testing.T) {
	types := requiredOutputTypesFromQuery("please generate report.pdf and chart.png")
	if !types["pdf"] || !types["image"] {
		t.Fatalf("types = %v", types)
	}
	if len(requiredOutputTypesFromQuery("no files")) != 0 {
		t.Fatal("无扩展名应为空")
	}
}

func TestQueryPlanTitle(t *testing.T) {
	if queryPlanTitle("", "cn") != "Symphony 束搜索编排计划" {
		t.Fatal("空标题回落")
	}
	long := strings.Repeat("长", 100)
	title := queryPlanTitle(long, "cn")
	if len([]rune(title)) != 80 || !strings.HasSuffix(title, "...") {
		t.Fatalf("长标题截断 = %d", len([]rune(title)))
	}
}

func TestQuerySignature(t *testing.T) {
	a := querySignature("Hello World")
	b := querySignature("  hello  world ")
	if a == "" || a != b {
		t.Fatalf("签名应归一: %q vs %q", a, b)
	}
}
