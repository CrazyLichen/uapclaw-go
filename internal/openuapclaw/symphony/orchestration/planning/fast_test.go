package planning

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// closeableServer 可关闭的 fake 端点（对齐仓内 closeTransport 纪律）。
type closeableServer struct{ srv *httptest.Server }

func (s *closeableServer) Close() { s.srv.Close() }

// fakeLLMServerFor OpenAI 兼容 fake 端点（16.3 retrieval 先例同款）。
func fakeLLMServerFor(respond func(userContent string) string) *closeableServer {
	handler := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		userContent := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				userContent = m.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": respond(userContent)}}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}
	return &closeableServer{srv: httptest.NewServer(http.HandlerFunc(handler))}
}

// fakeModel 指向 fake 端点的真 Model（真实链纪律：不拆接口）。
func fakeModel(t *testing.T, server *closeableServer) *corellm.Model {
	t.Helper()
	m, err := corellm.NewModel(&schema.ModelClientConfig{
		ClientID:       "planning-fake",
		ClientProvider: "llm_OpenAI",
		APIKey:         "test-key",
		APIBase:        server.srv.URL,
		Timeout:        30,
	}, &schema.ModelRequestConfig{ModelName: "fake-model"})
	if err != nil {
		t.Fatalf("fake model 构造失败: %v", err)
	}
	return m
}

// fastArtifacts 三技能链 a→b→c（b/c 依赖上游产出）。
func fastArtifacts() *orchestration.GraphArtifacts {
	return &orchestration.GraphArtifacts{
		GraphDir: "/tmp/fake-graph",
		Skills: []map[string]any{
			{"id": "a", "name": "A", "inputs": []any{}, "outputs": []any{map[string]any{"name": "report", "type": "text"}}},
			{"id": "b", "name": "B", "inputs": []any{map[string]any{"name": "report", "type": "text", "required": true}}, "outputs": []any{}},
			{"id": "c", "name": "C", "inputs": []any{}, "outputs": []any{}},
		},
		Graph: map[string]any{"edges": []any{
			map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
		}},
	}
}

func fastReadyJSON() string {
	return `{"title":"t","status":"ready","reason":"r","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:b","reason":"chain"}]}`
}

func TestFastPlan_Ready计划(t *testing.T) {
	server := fakeLLMServerFor(func(string) string { return fastReadyJSON() })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, err := p.Plan(context.Background(), "do it")
	if err != nil {
		t.Fatal(err)
	}
	if res["success"] == false {
		t.Fatalf("不应失败: %v", res["detail"])
	}
	if res["planning_mode"] != "one_shot_fast" || res["llm_call_count"] != 1 {
		t.Fatalf("base = %v", res)
	}
	plans := res["recommended_plans"].([]map[string]any)
	if len(plans) != 1 || plans[0]["status"] != "ready" {
		t.Fatalf("plans = %v", plans)
	}
	steps := plans[0]["steps"].([]map[string]any)
	if len(steps) != 2 || steps[0]["skill_id"] != "a" {
		t.Fatalf("steps = %v", steps)
	}
	if res["status"] != "ready" {
		t.Fatalf("status = %v", res["status"])
	}
}

func TestFastPlan_NeedsInput透出missingInputs(t *testing.T) {
	resp := `{"title":"t","status":"needs_input","reason":"r","steps":[{"skill_id":"skill:a"}],"missing_inputs":[{"skill_id":"skill:a","name":"target","reason":"needed"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if res["success"] == false {
		t.Fatalf("fast 失败: %v", res["detail"])
	}
	plan := res["recommended_plans"].([]map[string]any)[0]
	if plan["status"] != "needs_input" {
		t.Fatalf("status = %v", plan["status"])
	}
	if plan["plan_classification"] != "structurally_valid_but_incomplete" {
		t.Fatalf("classification = %v", plan["plan_classification"])
	}
	missing := plan["missing_inputs"].([]map[string]any)
	if len(missing) != 1 || missing[0]["name"] != "target" {
		t.Fatalf("missing = %v", missing)
	}
}

func TestFastPlan_NoPlan形态(t *testing.T) {
	resp := `{"title":"x","status":"no_plan","reason":"nothing"}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if res["status"] != "no_plan" || len(res["recommended_plans"].([]map[string]any)) != 0 {
		t.Fatalf("res = %v", res)
	}
	// plans 空 → decision.validated_count==0
	decision := res["decision"].(map[string]any)
	if decision["validated_count"] != 0 {
		t.Fatalf("decision = %v", decision)
	}
}

func TestFastPlan_UnknownSkillID报错(t *testing.T) {
	resp := `{"status":"ready","steps":[{"skill_id":"skill:ghost"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if res["success"] != false {
		t.Fatal("应失败")
	}
	if !strings.Contains(res["detail"].(string), "Fast planner selected unknown skill IDs") {
		t.Fatalf("detail = %v", res["detail"])
	}
}

func TestFastPlan_DuplicateEdges报错(t *testing.T) {
	resp := `{"status":"ready","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:b"},{"source_id":"skill:a","target_id":"skill:b"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if !strings.Contains(res["detail"].(string), "duplicate can_feed edges") {
		t.Fatalf("detail = %v", res["detail"])
	}
}

func TestFastPlan_MalformedEdges报错(t *testing.T) {
	resp := `{"status":"ready","steps":[{"skill_id":"skill:a"}],"can_feed_edges":[{"nope":1}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if !strings.Contains(res["detail"].(string), "malformed can_feed edges") {
		t.Fatalf("detail = %v", res["detail"])
	}
}

func TestFastPlan_端点越界与顺序违规(t *testing.T) {
	// 端点越界：c 不在 steps
	resp := `{"status":"ready","steps":[{"skill_id":"skill:a"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:c"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if !strings.Contains(res["detail"].(string), "edges outside plan steps") {
		t.Fatalf("detail = %v", res["detail"])
	}
	// 顺序违规：b→a
	server2 := fakeLLMServerFor(func(string) string {
		return `{"status":"ready","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}],"can_feed_edges":[{"source_id":"skill:b","target_id":"skill:a"}]}`
	})
	defer server2.Close()
	p2 := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server2), nil, 0.7, 4, nil, "cn", nil, "")
	res2, _ := p2.Plan(context.Background(), "q")
	if !strings.Contains(res2["detail"].(string), "violate step order") {
		t.Fatalf("detail = %v", res2["detail"])
	}
}

func TestFastPlan_MultiStep无边界补齐(t *testing.T) {
	resp := `{"status":"ready","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	plan := res["recommended_plans"].([]map[string]any)[0]
	edges := plan["can_feed_edges"].([]map[string]any)
	// a→b 存在于 candidate_edges → 走 can_feed 投影（Python fast.py:585 同款），非推断边
	if len(edges) != 1 || edges[0]["source_id"] != "a" || edges[0]["target_id"] != "b" {
		t.Fatalf("应补相邻边: %v", edges)
	}
	if plan["connectivity_trace"].([]string)[0] != "can_feed" {
		t.Fatalf("connectivity_trace = %v", plan["connectivity_trace"])
	}
}

func TestFastPlan_BadStatus回退Ready(t *testing.T) {
	resp := `{"status":"weird","steps":[{"skill_id":"skill:a"}]}`
	server := fakeLLMServerFor(func(string) string { return resp })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if res["status"] != "ready" {
		t.Fatalf("非法 status 应回 ready: %v", res["status"])
	}
}

func TestFastPlan_坏JSON失败载荷(t *testing.T) {
	server := fakeLLMServerFor(func(string) string { return "not json at all {{{" })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, err := p.Plan(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if res["success"] != false || !strings.Contains(res["detail"].(string), "Invalid fast planner JSON") {
		t.Fatalf("res = %v", res)
	}
}

func TestFastPlan_候选过滤(t *testing.T) {
	server := fakeLLMServerFor(func(user string) string {
		// user 内容含子图技能——校验只有 a/b（c 被短名单剔除，边 a→b 保留）
		if !strings.Contains(user, `"id":"b"`) || strings.Contains(user, `"id":"c"`) {
			t.Errorf("候选子图应含 b 不含 c: %s", user)
		}
		return fastReadyJSON()
	})
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, []string{"b", "a"}, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	if res["candidate_skill_count"] != 2 {
		t.Fatalf("candidate_skill_count = %v", res["candidate_skill_count"])
	}
}

func TestFastPlan_默认子图(t *testing.T) {
	server := fakeLLMServerFor(func(string) string { return fastReadyJSON() })
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	// 默认子图从 eligible 边收集 a/b（c 无边不入选）
	if res["candidate_skill_count"] != 2 {
		t.Fatalf("candidate_skill_count = %v", res["candidate_skill_count"])
	}
}

func TestFastPlan_无候选技能时全量回落(t *testing.T) {
	art := fastArtifacts()
	art.Graph["edges"] = []any{}
	server := fakeLLMServerFor(func(string) string { return fastReadyJSON() })
	defer server.Close()
	p := NewFastOneShotPlanner(art, fakeModel(t, server), nil, 0.7, 4, nil, "cn", nil, "")
	res, _ := p.Plan(context.Background(), "q")
	// 无边 → selected 回落全量技能
	if res["candidate_skill_count"] != 3 {
		t.Fatalf("candidate_skill_count = %v", res["candidate_skill_count"])
	}
}

func TestFastPlan_短名单Overlay合并路径(t *testing.T) {
	// 检索短名单 + dynamic_overlay 激活 → retrievalCandidateSubgraph 合并分支（fast.py:188-226）
	overlay := map[string]any{"edges": map[string]any{
		"e1": map[string]any{
			"identity_schema": "symphony.point-edge.v1",
			"source_id":       "skill:b",
			"target_id":       "skill:c",
			"relation_type":   "can_feed",
			"binding_status":  "active_runtime_only",
			"runtime_only":    true,
			"attempt_count":   2,
			"success_count":   2,
		},
	}}
	server := fakeLLMServerFor(func(user string) string {
		// 子图应含 runtime-only 边 b→c 与静态边 a→b
		if !strings.Contains(user, "b") {
			t.Errorf("子图应含 b: %s", user)
		}
		return fastReadyJSON()
	})
	defer server.Close()
	p := NewFastOneShotPlanner(fastArtifacts(), fakeModel(t, server), nil, 0.7, 4, []string{"a", "b", "c"}, "cn", overlay, "")
	res, err := p.Plan(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if res["dynamic_overlay_used"] != true {
		t.Fatalf("overlay 应生效: %v", res["runtime_scoring_summary"])
	}
	if res["candidate_edge_count"].(int) < 2 {
		t.Fatalf("应含静态+runtime-only 边: %v", res["candidate_edge_count"])
	}
}

func TestPathRankLess与QueueLess_分支(t *testing.T) {
	a := pathRankKey{length: 1, negMin: -0.5, negSum: -1.0, edgeIDs: [][2]string{{"a", "b"}}}
	b := pathRankKey{length: 2, negMin: -0.5, negSum: -1.0, edgeIDs: [][2]string{{"a", "b"}}}
	if !pathRankLess(a, b) || pathRankLess(b, a) {
		t.Fatal("长度序")
	}
	c := pathRankKey{length: 1, negMin: -0.5, negSum: -1.0, edgeIDs: [][2]string{{"a", "c"}}}
	if !pathRankLess(a, c) || pathRankLess(c, a) {
		t.Fatal("edge_ids 序")
	}
	// queue less：nodes 序
	q := pathPriorityQueue{
		&pathQueueItem{hops: 1, negMin: -0.5, negTotal: -1, nodes: []string{"a"}},
		&pathQueueItem{hops: 1, negMin: -0.5, negTotal: -1, nodes: []string{"b"}},
	}
	if !q.Less(0, 1) || q.Less(1, 0) {
		t.Fatal("nodes 序")
	}
	if q.Less(0, 0) {
		t.Fatal("相等不应 less")
	}
}
