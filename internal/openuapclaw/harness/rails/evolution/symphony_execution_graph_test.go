package evolution

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// trajectoryMergeForTest 合并两段轨迹（测试助手）。
func trajectoryMergeForTest(a, b *trajectory.Trajectory) (*trajectory.Trajectory, error) {
	return trajectory.MergeTrajectories(a.ToOTLP(), b.ToOTLP())
}

// graphIdentity 构造合法身份 fixture。
func graphIdentity(id, typ, name string) CapabilityIdentity {
	return CapabilityIdentity{
		CapabilityID:   id,
		CapabilityType: typ,
		CapabilityName: name,
		Version:        "1.0",
	}
}

// acceptedPair 构造一条候选 + 已接受决策（含合法证据）。
func acceptedPair(t *testing.T, traceID, sourceID, targetID, sourceName, targetName string) (SymphonyEdgeCandidate, SymphonyEdgeDecision) {
	t.Helper()
	source := skillFragment(traceID, sourceID, sourceName)
	target := skillFragment(traceID, targetID, targetName)
	candidateID := candidateIDOf(source, target)
	refs := []string{
		evidenceRef(traceID, sourceID),
		evidenceRef(traceID, targetID),
	}
	candidate := SymphonyEdgeCandidate{
		CandidateID:      candidateID,
		SourceFragment:   source,
		TargetFragment:   target,
		EvidenceRefs:     refs,
		CandidateReasons: []string{"planned"},
	}
	decision := SymphonyEdgeDecision{
		CandidateID:      candidateID,
		SourceFragmentID: source.FragmentID,
		TargetFragmentID: target.FragmentID,
		Status:           EdgeStatusSuccess,
		Reason:           "",
		EvidenceRefs:     refs,
		EvidenceMethod:   EvidenceMethodModelAssisted,
		EvidenceStrength: EvidenceStrengthLow,
	}
	return candidate, decision
}

// TestBuildSymphonyExecutionGraph_合法组装 端到端组装断言。
func TestBuildSymphonyExecutionGraph_合法组装(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID:            "trace-x",
		Query:              "生成周报",
		Outcome:            "success",
		Candidates:         []SymphonyEdgeCandidate{candidate},
		Decisions:          []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	if len(result) == 0 {
		t.Fatalf("合法输入不应返回空")
	}
	if result["trace_id"] != "trace-x" || result["query"] != "生成周报" || result["outcome"] != "success" {
		t.Fatalf("信封字段: %+v", result)
	}
	graph := result["graph"].(map[string]any)
	if graph["type"] != "execution_graph" || graph["directed"] != true {
		t.Fatalf("图壳: %+v", graph)
	}
	if _, hasID := graph["id"]; !hasID {
		t.Fatalf("graph.id 必须存在")
	}
	nodes := graph["nodes"].(map[string]any)
	if len(nodes) != 2 {
		t.Fatalf("2 节点: %v", nodes)
	}
	edges := graph["edges"].([]map[string]any)
	if len(edges) != 1 {
		t.Fatalf("1 边: %v", edges)
	}
	metadata := edges[0]["metadata"].(map[string]any)
	if metadata["success"] != true {
		t.Fatalf("success=true: %v", metadata)
	}
	if edges[0]["relation"] != "can_feed" {
		t.Fatalf("relation: %v", edges[0]["relation"])
	}
	if _, present := result["reason"]; present {
		t.Fatalf("success 不应携带 reason")
	}
	// graph.id 与内容一致：改内容再验证 ID 变化
	clone := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "生成日报", Outcome: "success",
		Candidates: []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	if clone["graph"].(map[string]any)["id"] == graph["id"] {
		t.Fatalf("不同内容应产生不同 graph.id")
	}
}

// TestBuildSymphonyExecutionGraph_顶层信封非法返回空 fail-closed 信封。
func TestBuildSymphonyExecutionGraph_顶层信封非法返回空(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	snapshot := []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")}
	// trace_id 含 #
	if got := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "tra#ce", Query: "q", Outcome: "success",
		Candidates: []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: snapshot,
	}); len(got) != 0 {
		t.Fatalf("trace_id 含 # 应空")
	}
	// failed 缺 reason
	if got := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "failed",
		Candidates: []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: snapshot,
	}); len(got) != 0 {
		t.Fatalf("failed 缺 reason 应空")
	}
	// 非法 outcome
	if got := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "boom",
		Candidates: []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: snapshot,
	}); len(got) != 0 {
		t.Fatalf("非法 outcome 应空")
	}
	// trace_ids 非法
	if got := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		TraceIds:   []string{"bad#id"},
		Candidates: []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: snapshot,
	}); len(got) != 0 {
		t.Fatalf("非法 trace_ids 应空")
	}
	// graph_snapshot 缺 static_revision
	if got := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		GraphSnapshot: map[string]any{"static_revision": ""},
		Candidates:    []SymphonyEdgeCandidate{candidate}, Decisions: []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: snapshot,
	}); len(got) != 0 {
		t.Fatalf("graph_snapshot 非法应空")
	}
}

// TestBuildSymphonyExecutionGraph_坏候选只丢依赖观测 重复 candidate_id 丢弃。
func TestBuildSymphonyExecutionGraph_坏候选只丢依赖观测(t *testing.T) {
	goodCandidate, goodDecision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	duplicate := goodDecision
	duplicate.CandidateID = goodCandidate.CandidateID
	snapshot := []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")}
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		Candidates:         []SymphonyEdgeCandidate{goodCandidate},
		Decisions:          []SymphonyEdgeDecision{goodDecision, duplicate},
		CapabilitySnapshot: snapshot,
	})
	graph := result["graph"].(map[string]any)
	edges := graph["edges"].([]map[string]any)
	if len(edges) != 0 {
		t.Fatalf("重复 candidate_id 应丢弃整条观测: %v", edges)
	}
}

// TestBuildSymphonyExecutionGraph_身份歧义 同 ID 多记录 → 歧义丢弃。
func TestBuildSymphonyExecutionGraph_身份歧义(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		Candidates: []SymphonyEdgeCandidate{candidate},
		Decisions:  []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{
			graphIdentity("cap-1", "skill", "excel分析"),
			graphIdentity("cap-1", "skill", "excel分析副本"),
			graphIdentity("cap-2", "skill", "图表生成"),
		},
	})
	graph := result["graph"].(map[string]any)
	edges := graph["edges"].([]map[string]any)
	if len(edges) != 0 {
		t.Fatalf("歧义身份应丢弃观测: %v", edges)
	}
}

// TestBuildSymphonyExecutionGraph_失败边 reason 必填 failure 边断言。
func TestBuildSymphonyExecutionGraph_失败边reason必填(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	decision.Status = EdgeStatusFailure
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "partial", Reason: "部分失败",
		Candidates:         []SymphonyEdgeCandidate{candidate},
		Decisions:          []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	if len(result["graph"].(map[string]any)["edges"].([]map[string]any)) != 0 {
		t.Fatalf("failure 决策缺 reason 应丢弃观测")
	}
	decision.Reason = "下游超时"
	result = BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "partial", Reason: "部分失败",
		Candidates:         []SymphonyEdgeCandidate{candidate},
		Decisions:          []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	graph := result["graph"].(map[string]any)
	edges := graph["edges"].([]map[string]any)
	if len(edges) != 1 {
		t.Fatalf("合法 failure 边应保留")
	}
	if edges[0]["metadata"].(map[string]any)["success"] != false {
		t.Fatalf("failure 边 success=false")
	}
}

// TestBuildSymphonyExecutionGraph_方法强度白名单 非白名单组合丢弃。
func TestBuildSymphonyExecutionGraph_方法强度白名单(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	decision.EvidenceStrength = EvidenceStrengthStrong
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		Candidates:         []SymphonyEdgeCandidate{candidate},
		Decisions:          []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	if len(result["graph"].(map[string]any)["edges"].([]map[string]any)) != 0 {
		t.Fatalf("非白名单 (method,strength) 应丢弃")
	}
}

// TestCanonicalGraphPair_往返 canonical 对校验。
func TestCanonicalGraphPair_往返(t *testing.T) {
	candidate, decision := acceptedPair(t, "trace-x", "s1", "s2", "excel分析", "图表生成")
	execution := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-x", Query: "q", Outcome: "success",
		Candidates:         []SymphonyEdgeCandidate{candidate},
		Decisions:          []SymphonyEdgeDecision{decision},
		CapabilitySnapshot: []CapabilityIdentity{graphIdentity("cap-1", "skill", "excel分析"), graphIdentity("cap-2", "skill", "图表生成")},
	})
	planned := makePlannedGraph([2]string{"excel分析", "图表生成"})
	// planned 缺 graph.id → 计划信封校验要求 id；补一个
	plannedGraph := planned["graph"].(map[string]any)
	plannedGraph["id"] = "planned-1"
	canonical, err := CanonicalGraphPair(planned, execution)
	if err != nil {
		t.Fatalf("合法对: %v", err)
	}
	var round map[string]any
	if err := json.Unmarshal([]byte(canonical), &round); err != nil {
		t.Fatalf("canonical 应是合法 JSON: %v", err)
	}
	if !strings.Contains(canonical, `"planned_graph"`) || !strings.Contains(canonical, `"execution_graph"`) {
		t.Fatalf("canonical 应含两图")
	}
	// 畸形执行图
	if _, err := CanonicalGraphPair(nil, map[string]any{"trace_id": "bad#"}); err == nil {
		t.Fatalf("畸形执行图应报错")
	}
	if _, err := CanonicalGraphPair(nil, nil); err == nil {
		t.Fatalf("nil 执行图应报错")
	}
}

// TestValidIdentityText_控制字符 Cc/Cf 拒收。
func TestValidIdentityText_控制字符(t *testing.T) {
	if validIdentityText("ok 名") == false {
		t.Fatalf("普通中文文本应合法")
	}
	if validIdentityText(" a") || validIdentityText("a ") {
		t.Fatalf("带首尾空白应非法")
	}
	if validIdentityText("") {
		t.Fatalf("空应非法")
	}
	if validIdentityText("a\u0000b") {
		t.Fatalf("Cc 控制字符应非法")
	}
	if validIdentityText("a\u200bb") {
		t.Fatalf("Cf 零宽字符应非法")
	}
}

// TestNormalizedPorts_契约 端口归一化。
func TestNormalizedPorts_契约(t *testing.T) {
	ports := []map[string]any{
		{"name": "query", "type": "string", "required": true, "description": "查询 文本"},
		{"name": "out", "type": "json"},
	}
	normalized := normalizedPorts(ports)
	if normalized == nil || len(normalized) != 2 {
		t.Fatalf("合法端口应通过: %v", normalized)
	}
	if normalized[0]["description"] != "查询 文本" {
		t.Fatalf("描述空白折叠: %v", normalized[0])
	}
	if normalizedPorts([]map[string]any{{"name": "", "type": "x"}}) != nil {
		t.Fatalf("空名应 nil")
	}
	if normalizedPorts([]map[string]any{{"name": "a", "type": "b", "required": "yes"}}) != nil {
		t.Fatalf("required 非 bool 应 nil")
	}
}

// TestValidatedEvidenceRefs_越界 证据 span 不在允许集应拒。
func TestValidatedEvidenceRefs_越界(t *testing.T) {
	allowed := map[string]map[string]struct{}{
		"t1": {"s1": {}},
	}
	if _, err := validatedEvidenceRefs([]string{"t1#span=s1"}, allowed); err != nil {
		t.Fatalf("合法引用: %v", err)
	}
	if _, err := validatedEvidenceRefs([]string{"t1#span=s9"}, allowed); err == nil {
		t.Fatalf("越界 span 应拒")
	}
	if _, err := validatedEvidenceRefs([]string{"t2#span=s1"}, allowed); err == nil {
		t.Fatalf("越界 trace 应拒")
	}
	if _, err := validatedEvidenceRefs([]string{"not-a-ref"}, allowed); err == nil {
		t.Fatalf("格式非法应拒")
	}
}

// validExecutionEnvelope 构造合法执行信封（含正确 graph.id）。
func validExecutionEnvelope(t *testing.T) map[string]any {
	t.Helper()
	envelope := map[string]any{
		"trace_id": "trace-x",
		"query":    "q",
		"outcome":  "success",
		"graph": map[string]any{
			"type":     "execution_graph",
			"label":    "capability execution graph",
			"directed": true,
			"nodes": map[string]any{
				"cap-1": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0"}},
				"cap-2": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0"}},
			},
			"edges": []any{map[string]any{
				"source": "cap-1", "target": "cap-2", "relation": "can_feed",
				"metadata": map[string]any{"success": true},
			}},
		},
	}
	id, err := executionGraphID(envelope)
	if err != nil {
		t.Fatalf("graph id: %v", err)
	}
	envelope["graph"].(map[string]any)["id"] = id
	return envelope
}

// TestValidateExecutionEnvelope_分支群 信封校验逐分支。
func TestValidateExecutionEnvelope_分支群(t *testing.T) {
	if err := validateExecutionEnvelope(validExecutionEnvelope(t)); err != nil {
		t.Fatalf("合法信封: %v", err)
	}
	cases := []func(map[string]any){
		func(e map[string]any) { e["trace_id"] = "bad#" },
		func(e map[string]any) { delete(e, "query") },
		func(e map[string]any) { e["outcome"] = "boom" },
		func(e map[string]any) { e["reason"] = "x" },
		func(e map[string]any) { e["outcome"] = "failed" },
		func(e map[string]any) { e["quality_flags"] = []any{"b", "a"} },
		func(e map[string]any) { e["quality_flags"] = []any{""} },
		func(e map[string]any) { e["graph_snapshot"] = map[string]any{} },
		func(e map[string]any) { e["trace_ids"] = []any{"trace-x"} },
		func(e map[string]any) { e["trace_ids"] = []any{"trace-y", "trace-y"} },
		func(e map[string]any) { e["graph"] = "bad" },
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			nodes := g["nodes"].(map[string]any)
			nodes["cap-1"].(map[string]any)["label"] = "boss"
		},
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			nodes := g["nodes"].(map[string]any)
			nodes["cap-1"].(map[string]any)["extra"] = 1
		},
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			edges := g["edges"].([]any)
			edges[0].(map[string]any)["relation"] = "other"
		},
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			edges := g["edges"].([]any)
			edges[0].(map[string]any)["metadata"] = map[string]any{"success": true, "boom": 1}
		},
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			edges := g["edges"].([]any)
			edges[0].(map[string]any)["metadata"] = map[string]any{"success": "yes"}
		},
		func(e map[string]any) {
			g := e["graph"].(map[string]any)
			edges := g["edges"].([]any)
			edges[0].(map[string]any)["source"] = "ghost"
		},
		func(e map[string]any) { e["graph"].(map[string]any)["directed"] = false },
		func(e map[string]any) { e["graph"].(map[string]any)["type"] = "planned_graph" },
		func(e map[string]any) { e["graph"].(map[string]any)["id"] = "wrong" },
	}
	for idx, mutate := range cases {
		envelope := validExecutionEnvelope(t)
		mutate(envelope)
		if err := validateExecutionEnvelope(envelope); err == nil {
			t.Fatalf("非法信封 %d 应报错", idx)
		}
	}
	// 合法变体：失败信封 + reason + failure_domain + 多 trace_ids
	envelope := validExecutionEnvelope(t)
	envelope["outcome"] = "failed"
	envelope["reason"] = "x"
	g := envelope["graph"].(map[string]any)
	g["edges"] = []any{map[string]any{
		"source": "cap-1", "target": "cap-2", "relation": "can_feed",
		"metadata": map[string]any{"success": false, "failure_domain": "model"},
	}}
	envelope["trace_ids"] = []any{"trace-x", "trace-y"}
	delete(g, "id")
	id, err := executionGraphID(envelope)
	if err != nil {
		t.Fatalf("id: %v", err)
	}
	g["id"] = id
	if err := validateExecutionEnvelope(envelope); err != nil {
		t.Fatalf("合法失败信封: %v", err)
	}
}

// TestValidatePlannedEnvelope_分支 计划信封校验。
func TestValidatePlannedEnvelope_分支(t *testing.T) {
	planned := makePlannedGraph([2]string{"甲", "乙"})
	planned["graph"].(map[string]any)["id"] = "p1"
	if err := validatePlannedEnvelope(planned); err != nil {
		t.Fatalf("合法计划: %v", err)
	}
	planned["graph"].(map[string]any)["metadata"] = map[string]any{"status": "draft"}
	if err := validatePlannedEnvelope(planned); err == nil {
		t.Fatalf("非 ready 应报错")
	}
	if err := validatePlannedEnvelope(map[string]any{}); err == nil {
		t.Fatalf("缺 graph 应报错")
	}
}

// TestBuildSymphonyExecutionGraph_中断续跑合法边 跨轨迹续跑边组装。
func TestBuildSymphonyExecutionGraph_中断续跑合法边(t *testing.T) {
	first := makeContinuity(t, 0, "trace-c1", []spanSpec{
		{name: "agent.root", spanID: "r1", startTime: 0, endTime: 1000},
		skillSpanSpec("c1-s1", "r1", "技能甲", 100),
	})
	second := makeContinuity(t, 1, "trace-c2", []spanSpec{
		{name: "agent.root", spanID: "r2", startTime: 2000, endTime: 3000},
		skillSpanSpec("c2-s1", "r2", "技能乙", 2100),
	})
	merged, err := trajectoryMergeForTest(first.Trajectory, second.Trajectory)
	if err != nil {
		t.Fatalf("合并: %v", err)
	}
	continuities := []SymphonyContinuity{{Index: 0, Trajectory: merged}}
	fragments := ProjectSymphonyExecutionFragments(continuities, false)
	planned := makePlannedGraph([2]string{"技能甲", "技能乙"})
	continuations := []SymphonyInterruptContinuation{{
		SourceTraceID: "trace-c1", TargetTraceID: "trace-c2",
		ContinuityIndex: 0, SourceSegmentIndex: 0, TargetSegmentIndex: 1,
		TraceIDs: []string{"trace-c1", "trace-c2"},
	}}
	candidates := BuildSymphonyEdgeCandidates(fragments, continuities, planned, 3, 64, continuations)
	if len(candidates) != 1 {
		t.Fatalf("want 1 候选: %d", len(candidates))
	}
	// 手工接受：补齐双端证据与 method/strength
	candidate := candidates[0]
	refs := []string{
		evidenceRef("trace-c1", candidate.SourceFragment.AnchorSpanID),
		evidenceRef("trace-c2", candidate.TargetFragment.AnchorSpanID),
	}
	accepted := SymphonyEdgeDecision{
		CandidateID:      candidate.CandidateID,
		SourceFragmentID: candidate.SourceFragment.FragmentID,
		TargetFragmentID: candidate.TargetFragment.FragmentID,
		Status:           EdgeStatusSuccess, EvidenceRefs: refs,
		EvidenceMethod: EvidenceMethodModelAssisted, EvidenceStrength: EvidenceStrengthLow,
	}
	result := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "trace-c1", Query: "q", Outcome: "success",
		TraceIds:               []string{"trace-c2"},
		Candidates:             []SymphonyEdgeCandidate{candidate},
		Decisions:              []SymphonyEdgeDecision{accepted},
		CapabilitySnapshot:     []CapabilityIdentity{graphIdentity("cap-1", "skill", "技能甲"), graphIdentity("cap-2", "skill", "技能乙")},
		InterruptContinuations: continuations,
	})
	graph := result["graph"].(map[string]any)
	if len(graph["edges"].([]map[string]any)) != 1 {
		t.Fatalf("跨轨迹续跑边应组装: %v", graph)
	}
	if _, ok := result["trace_ids"]; !ok {
		t.Fatalf("多轨迹应携带 trace_ids")
	}
}

// TestValidFragment_门控 片段合法性门。
func TestValidFragment_门控(t *testing.T) {
	traceIDs := map[string]struct{}{"t": {}}
	fragment := skillFragment("t", "a", "甲")
	fragment.SpanIDs = []string{"a"}
	if !validFragment(fragment, traceIDs) {
		t.Fatalf("合法片段应过")
	}
	badType := fragment
	badType.CapabilityType = "boss"
	if validFragment(badType, traceIDs) {
		t.Fatalf("非法类型应拒")
	}
	noSpans := fragment
	noSpans.SpanIDs = nil
	if validFragment(noSpans, traceIDs) {
		t.Fatalf("无 span 应拒")
	}
	wrongTrace := skillFragment("t9", "a", "甲")
	wrongTrace.SpanIDs = []string{"a"}
	if validFragment(wrongTrace, traceIDs) {
		t.Fatalf("trace 不在允许集应拒")
	}
	anchorMissing := fragment
	anchorMissing.SpanIDs = []string{"b"}
	if validFragment(anchorMissing, traceIDs) {
		t.Fatalf("锚不在 span_ids 应拒")
	}
}

// TestNewIdentityIndex_无效身份 非法身份不入索引。
func TestNewIdentityIndex_无效身份(t *testing.T) {
	index := newIdentityIndex([]CapabilityIdentity{
		{CapabilityID: "c1", CapabilityType: "boss", CapabilityName: "甲", Version: "1"},
	})
	if index.resolve(skillFragment("t", "a", "甲")) != nil {
		t.Fatalf("非法类型身份不应解析")
	}
	index = newIdentityIndex([]CapabilityIdentity{
		{CapabilityID: "c1", CapabilityType: "skill", CapabilityName: "甲", Version: " 1 "},
	})
	if index.resolve(skillFragment("t", "a", "甲")) != nil {
		t.Fatalf("非法 version 不应解析")
	}
}

// TestNormalizedQualityFlags_TraceIds_归一 归一助手分支。
func TestNormalizedQualityFlags_TraceIds_归一(t *testing.T) {
	flags := normalizedQualityFlags([]string{" b ", "a", "", "b"})
	if len(flags) != 2 || flags[0] != "a" || flags[1] != "b" {
		t.Fatalf("flags: %v", flags)
	}
	ids := normalizedTraceIds("t1", []string{"t2", "t1", "t3"})
	if len(ids) != 3 || ids[0] != "t1" || ids[1] != "t2" || ids[2] != "t3" {
		t.Fatalf("trace_ids 去重保序: %v", ids)
	}
	if normalizedTraceIds("t1", []string{"bad#"}) != nil {
		t.Fatalf("非法 trace_ids 应 nil")
	}
}

// TestValidateJSONValue_深度与非有限 深度上限与非有限数。
func TestValidateJSONValue_深度与非有限(t *testing.T) {
	if err := validateJSONValue(math_Inf(), 0, nil); err == nil {
		t.Fatalf("非有限数应报错")
	}
	deep := any([]any{})
	for i := 0; i < maxJSONDepth+2; i++ {
		deep = []any{deep}
	}
	if err := validateJSONValue(deep, 0, map[uintptr]struct{}{}); err == nil {
		t.Fatalf("超深应报错")
	}
	if err := validateJSONValue(make(chan int), 0, nil); err == nil {
		t.Fatalf("不支持类型应报错")
	}
}

// math_Inf 避免与 math 包名冲突的辅助。
func math_Inf() float64 { return infValue() }

// infValue +Inf。
func infValue() float64 {
	return float64(1) / zeroValue()
}

// zeroValue 0.0。
func zeroValue() float64 { return 0 }

// TestNormalizedGraphSnapshot_分支 快照归一分支。
func TestNormalizedGraphSnapshot_分支(t *testing.T) {
	if normalizedGraphSnapshot(map[string]any{"static_revision": "s", "observation_revision": "o", "merged_revision": "m"}) == nil {
		t.Fatalf("全字段应通过")
	}
	if normalizedGraphSnapshot(map[string]any{"static_revision": "s", "observation_revision": "o"}) == nil {
		t.Fatalf("无 merged 应通过")
	}
	if normalizedGraphSnapshot(map[string]any{"static_revision": "s", "observation_revision": "o", "merged_revision": "  "}) != nil {
		t.Fatalf("空 merged 应 nil")
	}
	if normalizedGraphSnapshot(map[string]any{"static_revision": "s"}) != nil {
		t.Fatalf("缺 observation 应 nil")
	}
}

// TestIsValidInterruptContinuationForGraph_分支 图侧校验分支。
func TestIsValidInterruptContinuationForGraph_分支(t *testing.T) {
	valid := SymphonyInterruptContinuation{
		SourceTraceID: "t1", TargetTraceID: "t2",
		ContinuityIndex: 0, SourceSegmentIndex: 0, TargetSegmentIndex: 1,
		TraceIDs: []string{"t1", "t2"},
	}
	if !isValidInterruptContinuationForGraph(valid) {
		t.Fatalf("合法应过")
	}
	bad := valid
	bad.SourceTraceID = "t 1"
	if isValidInterruptContinuationForGraph(bad) {
		t.Fatalf("trace 带空白应拒")
	}
	same := valid
	same.TargetTraceID = "t1"
	if isValidInterruptContinuationForGraph(same) {
		t.Fatalf("同 trace 应拒")
	}
	negIdx := valid
	negIdx.ContinuityIndex = -1
	if isValidInterruptContinuationForGraph(negIdx) {
		t.Fatalf("负 index 应拒")
	}
	badSeg := valid
	badSeg.TargetSegmentIndex = 0
	if isValidInterruptContinuationForGraph(badSeg) {
		t.Fatalf("段序不连续应拒")
	}
	badList := valid
	badList.TraceIDs = []string{"t1"}
	if isValidInterruptContinuationForGraph(badList) {
		t.Fatalf("trace_ids 不足应拒")
	}
}

// TestValidateJSONValue_基础类型 基础类型通过。
func TestValidateJSONValue_基础类型(t *testing.T) {
	ancestors := map[uintptr]struct{}{}
	for _, value := range []any{nil, "s", true, 1, int64(2), 1.5, []any{1, "a"}, map[string]any{"k": "v"}} {
		if err := validateJSONValue(value, 0, ancestors); err != nil {
			t.Fatalf("%v 应通过: %v", value, err)
		}
	}
	if err := validateJSONValue([]any{}, 0, ancestors); err != nil {
		t.Fatalf("空列表应通过")
	}
}

// TestValidateExecutionNodeMetadata_端口失配 端口归一后不等应拒。
func TestValidateExecutionNodeMetadata_端口失配(t *testing.T) {
	if err := validateExecutionNodeMetadata(map[string]any{
		"capability_type": "skill", "version": "1",
		"inputs": []any{map[string]any{"name": "q", "type": "string"}},
	}, "skill"); err != nil {
		t.Fatalf("合法端口: %v", err)
	}
	if err := validateExecutionNodeMetadata(map[string]any{
		"capability_type": "skill", "version": "1",
		"inputs": []any{"scalar"},
	}, "skill"); err == nil {
		t.Fatalf("端口元素非对象应拒")
	}
	if err := validateExecutionNodeMetadata(map[string]any{
		"capability_type": "skill", "version": "1",
		"outputs": "bad",
	}, "skill"); err == nil {
		t.Fatalf("端口非数组应拒")
	}
	if err := validateExecutionNodeMetadata(map[string]any{
		"capability_type": "tool", "version": "1",
	}, "skill"); err == nil {
		t.Fatalf("capability_type 与 label 不符应拒")
	}
	if err := validateExecutionNodeMetadata(map[string]any{
		"capability_type": "skill", "version": " 1",
	}, "skill"); err == nil {
		t.Fatalf("version 带空白应拒")
	}
}

// TestDeduplicateEdges_SliceEqual_辅助 去重与切片相等。
func TestDeduplicateEdges_SliceEqual_辅助(t *testing.T) {
	edge := func(source string, success bool) map[string]any {
		return map[string]any{"source": source, "target": "t", "relation": "can_feed", "metadata": map[string]any{"success": success}}
	}
	edges := []map[string]any{edge("b", true), edge("a", false), edge("b", true), edge("a", true)}
	deduped := deduplicateEdges(edges)
	if len(deduped) != 3 {
		t.Fatalf("去重后 3 条: %d", len(deduped))
	}
	if deduped[0]["source"] != "a" {
		t.Fatalf("应按 source 排序: %v", deduped[0])
	}
	if !sliceEqual([]string{"a"}, []string{"a"}) || sliceEqual([]string{"a"}, []string{"a", "b"}) {
		t.Fatalf("sliceEqual 语义")
	}
	if !isJSONObject(map[string]any{}) || isJSONObject([]any{}) {
		t.Fatalf("isJSONObject 语义")
	}
	if rawIdentityText("") != "" || rawIdentityText(" x ") != " x " {
		t.Fatalf("rawIdentityText 语义")
	}
}

// TestNormalizeJSONValue_非有限 非有限数经 Marshal 拒收。
func TestNormalizeJSONValue_非有限(t *testing.T) {
	if _, err := normalizeJSONValue(map[string]any{"x": infValue()}); err == nil {
		t.Fatalf("非有限数应报错")
	}
	got, err := normalizeJSONValue(map[string]any{"a": []any{1, "b", nil}})
	if err != nil {
		t.Fatalf("合法值: %v", err)
	}
	mapping := got.(map[string]any)
	list := mapping["a"].([]any)
	if _, isFloat := list[0].(float64); !isFloat {
		t.Fatalf("数字应归一为 float64")
	}
}
