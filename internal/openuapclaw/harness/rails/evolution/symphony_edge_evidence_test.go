package evolution

import (
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// 观测属性键别名。
const (
	obsToolName          = obs.GenAIToolName
	obsToolCallID        = obs.GenAIToolCallID
	obsToolCallArguments = obs.GenAIToolCallArguments
	obsToolCallResult    = obs.GenAIToolCallResult
)

// makePlannedGraph 构造 ready 计划图 fixture。
func makePlannedGraph(edges ...[2]string) map[string]any {
	nodes := map[string]any{}
	for _, edge := range edges {
		nodes[edge[0]] = map[string]any{
			"label":    edge[0],
			"metadata": map[string]any{"type": "skill"},
		}
		nodes[edge[1]] = map[string]any{
			"label":    edge[1],
			"metadata": map[string]any{"type": "skill"},
		}
	}
	graphEdges := []any{}
	for _, edge := range edges {
		graphEdges = append(graphEdges, map[string]any{"source": edge[0], "target": edge[1], "relation": "can_feed"})
	}
	return map[string]any{
		"graph": map[string]any{
			"type":     "planned_graph",
			"directed": true,
			"nodes":    nodes,
			"edges":    graphEdges,
			"metadata": map[string]any{"status": "ready"},
		},
	}
}

// skillFragment 构造 skill 片段 fixture。
func skillFragment(traceID, anchorID, name string) SymphonyExecutionFragment {
	return SymphonyExecutionFragment{
		FragmentID:      traceID + ":0:skill:" + anchorID,
		CapabilityType:  "skill",
		CapabilityName:  name,
		TraceID:         traceID,
		AnchorSpanID:    anchorID,
		BranchSpanID:    "root",
		SpanIDs:         []string{anchorID},
		ContinuityIndex: 0,
	}
}

// TestBuildSymphonyEdgeCandidates_计划边ExclusivePrior 计划外执行不采集。
func TestBuildSymphonyEdgeCandidates_计划边ExclusivePrior(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-plan", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 2000},
		skillSpanSpec("s1", "root", "excel分析", 100),
		skillSpanSpec("s2", "root", "图表生成", 500),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	planned := makePlannedGraph([2]string{"excel分析", "图表生成"})
	candidates := BuildSymphonyEdgeCandidates(fragments, []SymphonyContinuity{continuity}, planned, 3, 64, nil)
	if len(candidates) != 1 {
		t.Fatalf("want 1 candidate, got %d: %+v", len(candidates), candidates)
	}
	candidate := candidates[0]
	if candidate.SourceFragment.CapabilityName != "excel分析" || candidate.TargetFragment.CapabilityName != "图表生成" {
		t.Fatalf("候选端点错误: %+v", candidate)
	}
	if candidate.CandidateReasons[0] != "planned" {
		t.Fatalf("reason 应为 planned: %+v", candidate.CandidateReasons)
	}
	if len(candidate.EvidenceRefs) != 2 {
		t.Fatalf("双端锚证据: %+v", candidate.EvidenceRefs)
	}
	for _, ref := range candidate.EvidenceRefs {
		if !strings.Contains(ref, "#span=") {
			t.Fatalf("证据引用格式: %s", ref)
		}
	}
}

// TestBuildSymphonyEdgeCandidates_计划外执行不采集 计划图中不存在的技能对不产生候选。
func TestBuildSymphonyEdgeCandidates_计划外执行不采集(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-out", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 2000},
		skillSpanSpec("s1", "root", "excel分析", 100),
		skillSpanSpec("s2", "root", "计划外技能", 500),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	planned := makePlannedGraph([2]string{"excel分析", "不存在的技能"})
	candidates := BuildSymphonyEdgeCandidates(fragments, []SymphonyContinuity{continuity}, planned, 3, 64, nil)
	if len(candidates) != 0 {
		t.Fatalf("计划外执行不应产生候选: %+v", candidates)
	}
}

// TestBuildSymphonyEdgeCandidates_无计划退化观测顺序 无计划图时按相邻深度建候选。
func TestBuildSymphonyEdgeCandidates_无计划退化观测顺序(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-obs", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 3000},
		skillSpanSpec("s1", "root", "技能甲", 100),
		skillSpanSpec("s2", "root", "技能乙", 500),
		skillSpanSpec("s3", "root", "技能丙", 900),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	candidates := BuildSymphonyEdgeCandidates(fragments, []SymphonyContinuity{continuity}, nil, 1, 64, nil)
	if len(candidates) != 2 {
		t.Fatalf("深度1应产生 2 条相邻候选, got %d", len(candidates))
	}
	for _, candidate := range candidates {
		if candidate.CandidateReasons[0] != "observed_order" {
			t.Fatalf("reason 应为 observed_order: %+v", candidate.CandidateReasons)
		}
	}
}

// TestBuildSymphonyEdgeCandidates_中断续跑优先 跨轨迹续跑候选 reason 最前。
func TestBuildSymphonyEdgeCandidates_中断续跑优先(t *testing.T) {
	first := makeContinuity(t, 0, "trace-i1", []spanSpec{
		{name: "agent.root", spanID: "r1", startTime: 0, endTime: 1000},
		skillSpanSpec("i1-s1", "r1", "技能甲", 100),
	})
	second := makeContinuity(t, 1, "trace-i2", []spanSpec{
		{name: "agent.root", spanID: "r2", startTime: 2000, endTime: 3000},
		skillSpanSpec("i2-s1", "r2", "技能乙", 2100),
	})
	// 中断续跑语义：恢复后窗口合并两 trace 到同一 continuity（跨 trace 碎片共存）。
	merged, err := trajectory.MergeTrajectories(first.Trajectory.ToOTLP(), second.Trajectory.ToOTLP())
	if err != nil {
		t.Fatalf("合并轨迹: %v", err)
	}
	continuities := []SymphonyContinuity{{Index: 0, Trajectory: merged}}
	fragments := ProjectSymphonyExecutionFragments(continuities, false)
	planned := makePlannedGraph([2]string{"技能甲", "技能乙"})
	continuations := []SymphonyInterruptContinuation{{
		SourceTraceID: "trace-i1", TargetTraceID: "trace-i2",
		ContinuityIndex: 0, SourceSegmentIndex: 0, TargetSegmentIndex: 1,
		TraceIDs: []string{"trace-i1", "trace-i2"},
	}}
	candidates := BuildSymphonyEdgeCandidates(fragments, continuities, planned, 3, 64, continuations)
	if len(candidates) != 1 {
		t.Fatalf("want 1 candidate, got %d: %+v", len(candidates), candidates)
	}
	if candidates[0].CandidateReasons[0] != "interrupt_continuation" {
		t.Fatalf("reason 应为 interrupt_continuation: %+v", candidates[0].CandidateReasons)
	}
	if candidates[0].InterruptContinuation == nil {
		t.Fatalf("应携带续跑标记")
	}
}

// TestBuildSymphonyEdgeCandidates_候选上限64 超限截断。
func TestBuildSymphonyEdgeCandidates_候选上限64(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-cap", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 40000},
	})
	spans := []spanSpec{{name: "agent.root", spanID: "root", startTime: 0, endTime: 40000}}
	for i := 0; i < 70; i++ {
		start := int64(100 + i*100)
		spans = append(spans, spanSpec{
			name: "tool.skill", spanID: spanIDFor(i), parent: "root",
			startTime: start, endTime: start + 50,
			attrs: map[string]any{
				obsToolName:          "skill_tool",
				obsToolCallID:        "call-" + spanIDFor(i),
				obsToolCallArguments: `[[{"skill_name": "技能` + spanIDFor(i) + `"}], {}]`,
				obsToolCallResult:    `{"success": true}`,
			},
		})
	}
	continuity = makeContinuity(t, 0, "trace-cap", spans)
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	candidates := BuildSymphonyEdgeCandidates(fragments, []SymphonyContinuity{continuity}, nil, 3, 64, nil)
	if len(candidates) != 64 {
		t.Fatalf("候选应截断到 64, got %d", len(candidates))
	}
}

// spanIDFor 测试 span ID 生成。
func spanIDFor(index int) string {
	letters := "abcdefghijklmnopqrstuvwxyz"
	return string(letters[index/26]) + string(letters[index%26])
}

// TestBuildModelEdgeDecisions_FailClosed 初始决策 fail-closed。
func TestBuildModelEdgeDecisions_FailClosed(t *testing.T) {
	candidates := []SymphonyEdgeCandidate{{
		CandidateID:      "edge-x",
		SourceFragment:   skillFragment("t1", "a", "甲"),
		TargetFragment:   skillFragment("t1", "b", "乙"),
		CandidateReasons: []string{"planned"},
	}}
	decisions := BuildModelEdgeDecisions(candidates)
	if len(decisions) != 1 {
		t.Fatalf("want 1 decision")
	}
	d := decisions[0]
	if d.Status != EdgeStatusInsufficientEvidence || d.Reason != "awaiting_model_evidence" {
		t.Fatalf("fail-closed 决策: %+v", d)
	}
	if d.EvidenceMethod != EvidenceMethodDeterministic || d.EvidenceStrength != EvidenceStrengthNone {
		t.Fatalf("方法/强度: %+v", d)
	}
}

// TestBuildSymphonyEdgeCandidates_计划边多次实例化 同计划边可配多对不同片段。
func TestBuildSymphonyEdgeCandidates_计划边多次实例化(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-multi", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 6000},
		skillSpanSpec("m1", "root", "技能甲", 100),
		skillSpanSpec("m2", "root", "技能乙", 500),
		skillSpanSpec("m3", "root", "技能甲", 1000),
		skillSpanSpec("m4", "root", "技能乙", 1400),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	planned := makePlannedGraph([2]string{"技能甲", "技能乙"})
	candidates := BuildSymphonyEdgeCandidates(fragments, []SymphonyContinuity{continuity}, planned, 3, 64, nil)
	if len(candidates) != 2 {
		t.Fatalf("计划边应实例化 2 次, got %d: %+v", len(candidates), candidates)
	}
	ids := map[string]struct{}{}
	for _, candidate := range candidates {
		ids[candidate.CandidateID] = struct{}{}
		if candidate.SourceFragment.CapabilityName != "技能甲" || candidate.TargetFragment.CapabilityName != "技能乙" {
			t.Fatalf("端点名应匹配计划: %+v", candidate)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("candidate_id 应不同")
	}
}

// TestCandidateID_确定性 相同片段对产生相同 ID。
func TestCandidateID_确定性(t *testing.T) {
	a := skillFragment("t", "a", "甲")
	b := skillFragment("t", "b", "乙")
	if candidateIDOf(a, b) != candidateIDOf(a, b) {
		t.Fatalf("应确定")
	}
	if candidateIDOf(a, b) == candidateIDOf(b, a) {
		t.Fatalf("方向应敏感")
	}
	if !strings.HasPrefix(candidateIDOf(a, b), "edge-") {
		t.Fatalf("前缀 edge-")
	}
}

// TestIsValidInterruptContinuation_校验分支 契约校验逐分支。
func TestIsValidInterruptContinuation_校验分支(t *testing.T) {
	valid := SymphonyInterruptContinuation{
		SourceTraceID: "t1", TargetTraceID: "t2",
		ContinuityIndex: 1, SourceSegmentIndex: 0, TargetSegmentIndex: 1,
		TraceIDs: []string{"t1", "t2"},
	}
	if !isValidInterruptContinuation(valid) {
		t.Fatalf("合法项应通过")
	}
	cases := []SymphonyInterruptContinuation{
		{SourceTraceID: "  ", TargetTraceID: "t2", TraceIDs: []string{"t1", "t2"}},
		{SourceTraceID: "t1", TargetTraceID: "", TraceIDs: []string{"t1", "t2"}},
		{SourceTraceID: "t1", TargetTraceID: "t1", TraceIDs: []string{"t1", "t1"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", ContinuityIndex: -1, TraceIDs: []string{"t1", "t2"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: -1, TargetSegmentIndex: 0, TraceIDs: []string{"t1", "t2"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: 0, TargetSegmentIndex: 2, TraceIDs: []string{"t1", "t2", "t3"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: 0, TargetSegmentIndex: 1, TraceIDs: []string{"t1"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: 0, TargetSegmentIndex: 1, TraceIDs: []string{"t1", "  "}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: 0, TargetSegmentIndex: 1, TraceIDs: []string{"t9", "t2"}},
		{SourceTraceID: "t1", TargetTraceID: "t2", SourceSegmentIndex: 0, TargetSegmentIndex: 1, TraceIDs: []string{"t1", "t9"}},
	}
	for idx, item := range cases {
		if isValidInterruptContinuation(item) {
			t.Fatalf("非法项 %d 应拒收: %+v", idx, item)
		}
	}
}

// TestValidInterruptContinuations_边界唯一化 多候边界去重。
func TestValidInterruptContinuations_边界唯一化(t *testing.T) {
	base := SymphonyInterruptContinuation{
		SourceTraceID: "t1", TargetTraceID: "t2",
		ContinuityIndex: 0, SourceSegmentIndex: 0, TargetSegmentIndex: 1,
		TraceIDs: []string{"t1", "t2"},
	}
	result := validInterruptContinuations([]SymphonyInterruptContinuation{base, base})
	if len(result) != 0 {
		t.Fatalf("同边界多条应全部丢弃: %d", len(result))
	}
	result = validInterruptContinuations([]SymphonyInterruptContinuation{base})
	if len(result) != 1 {
		t.Fatalf("唯一边界应保留: %d", len(result))
	}
}

// TestIsReadyDirectedPlan_形态门 非法计划图形态。
func TestIsReadyDirectedPlan_形态门(t *testing.T) {
	if isReadyDirectedPlan(nil) {
		t.Fatalf("nil 应假")
	}
	notReady := makePlannedGraph([2]string{"甲", "乙"})
	graph := notReady["graph"].(map[string]any)
	graph["metadata"] = map[string]any{"status": "draft"}
	if isReadyDirectedPlan(notReady) {
		t.Fatalf("draft 应假")
	}
	graph["directed"] = false
	if isReadyDirectedPlan(notReady) {
		t.Fatalf("无向应假")
	}
	graph["type"] = "other"
	if isReadyDirectedPlan(notReady) {
		t.Fatalf("类型不符应假")
	}
}

// TestMatchesPlannedNode_门控 类型与别名门。
func TestMatchesPlannedNode_门控(t *testing.T) {
	node := map[string]any{"label": "技能甲", "metadata": map[string]any{"type": "skill"}}
	tool := skillFragment("t", "a", "甲")
	tool.CapabilityType = "tool"
	if matchesPlannedNode(tool, "甲", node) {
		t.Fatalf("非 skill 片段应拒")
	}
	if matchesPlannedNode(skillFragment("t", "a", ""), "甲", node) {
		t.Fatalf("空名应拒")
	}
	if matchesPlannedNode(skillFragment("t", "a", "技能乙"), "甲", node) {
		t.Fatalf("别名不匹配应拒")
	}
	typedNode := map[string]any{"label": "甲", "metadata": map[string]any{"type": "tool"}}
	if matchesPlannedNode(skillFragment("t", "a", "甲"), "甲", typedNode) {
		t.Fatalf("节点类型非 skill 应拒")
	}
	// label 别名与无类型节点
	if !matchesPlannedNode(skillFragment("t", "a", "技能甲"), "甲", node) {
		t.Fatalf("label 别名应命中")
	}
	if !matchesPlannedNode(skillFragment("t", "a", "甲"), "甲", map[string]any{}) {
		t.Fatalf("无类型节点应命中")
	}
}

// TestNodeKey_键解析 节点键存在性。
func TestNodeKey_键解析(t *testing.T) {
	nodes := map[string]any{"甲": map[string]any{}}
	if key, ok := nodeKey(nodes, "甲"); !ok || key != "甲" {
		t.Fatalf("字符串键: %v %v", key, ok)
	}
	if _, ok := nodeKey(nodes, "乙"); ok {
		t.Fatalf("不存在应假")
	}
	if _, ok := nodeKey(nodes, nil); ok {
		t.Fatalf("nil 应假")
	}
}

// TestPlannedParts_畸形 畸形计划图回落。
func TestPlannedParts_畸形(t *testing.T) {
	nodes, graph := plannedParts(map[string]any{})
	if len(nodes) != 0 || len(graph) != 0 {
		t.Fatalf("空计划: %v %v", nodes, graph)
	}
	nodes, graph = plannedParts(map[string]any{"graph": map[string]any{"edges": "bad"}})
	if len(nodes) != 0 || len(graph) != 1 {
		t.Fatalf("无节点图: %v %v", nodes, graph)
	}
}

// TestAddObservedOrderCandidates_深度零 深度 0 直接停。
func TestAddObservedOrderCandidates_深度零(t *testing.T) {
	parts := map[[2]string]*candidateParts{}
	if addObservedOrderCandidates(parts, nil, nil, 0, 64, false) {
		t.Fatalf("深度 0 应立即返回 false")
	}
}

// TestBuildSymphonyEdgeCandidates_零上限 上限 0 返回空。
func TestBuildSymphonyEdgeCandidates_零上限(t *testing.T) {
	if got := BuildSymphonyEdgeCandidates(nil, nil, nil, 3, 0, nil); len(got) != 0 {
		t.Fatalf("上限 0 应空")
	}
	if got := BuildSymphonyEdgeCandidates(nil, nil, nil, 0, 64, nil); len(got) != 0 {
		t.Fatalf("无片段应空")
	}
}

// TestOrderedValidFragments_无锚剔除 无锚片段剔除。
func TestOrderedValidFragments_无锚剔除(t *testing.T) {
	continuity := makeContinuity(t, 0, "t", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 1000},
		skillSpanSpec("a", "root", "甲", 100),
	})
	index := indexSpans([]SymphonyContinuity{continuity})
	anchored := skillFragment("t", "a", "甲")
	orphan := skillFragment("t", "missing", "乙")
	result := orderedValidFragments([]SymphonyExecutionFragment{orphan, anchored}, index)
	if len(result) != 1 || result[0].AnchorSpanID != "a" {
		t.Fatalf("无锚应剔除: %+v", result)
	}
}
