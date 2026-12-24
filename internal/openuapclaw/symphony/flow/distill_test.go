package flow

import (
	"strings"
	"testing"
)

// validTestPack 两节点简单链（黄金值来源：Python codegen.py/distill.py 实跑）。
func validTestPack() map[string]any {
	return map[string]any{
		"type":      "skill_pack",
		"direction": "directed",
		"nodes": map[string]any{
			"docx": map[string]any{"label": "capability", "metadata": map[string]any{}},
			"qr":   map[string]any{"label": "capability", "metadata": map[string]any{}},
		},
		"edges": []any{
			map[string]any{"source": "docx", "target": "qr", "relation": "can_feed",
				"metadata": map[string]any{"support": 2, "success_rate": 1.0}},
		},
		"loop_guards": []any{},
	}
}

// TestTopologicalOrder_Kahn 两节点链序。
func TestTopologicalOrder_Kahn(t *testing.T) {
	got := TopologicalOrder(validTestPack())
	if strings.Join(got, ",") != "docx,qr" {
		t.Fatalf("got %v", got)
	}
}

// TestNormalizeExecutionGraph 黄金链（对齐 Python 实跑：前缀剥离/skill_type 保留/边过滤）。
func TestNormalizeExecutionGraph(t *testing.T) {
	payload := map[string]any{
		"trace_id": "t1",
		"query":    "做海报",
		"outcome":  "succeeded",
		"graph": map[string]any{
			"id": "g1", "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"skill:docx": map[string]any{"label": "docx", "metadata": map[string]any{
					"capability_type": "skill", "version": "1", "description": "文档",
					"inputs":  []any{map[string]any{"name": "text", "type": "str", "required": true}},
					"outputs": []any{},
				}},
				"skill:qr": map[string]any{"label": "qr", "metadata": map[string]any{}},
			},
			"edges": []any{
				map[string]any{"source": "skill:docx", "target": "skill:qr", "relation": "can_feed",
					"metadata": map[string]any{"success": true}},
			},
		},
	}
	ev := NormalizeExecutionGraph(payload)
	if ev == nil || ev.TraceID != "t1" || ev.Outcome != OutcomeSuccess {
		t.Fatalf("evidence 异常: %+v", ev)
	}
	nodes := ev.Graph["nodes"].(map[string]any)
	if _, ok := nodes["docx"]; !ok {
		t.Fatalf("docx 前缀未剥离: %v", nodes)
	}
	if _, ok := nodes["qr"]; !ok {
		t.Fatalf("qr 缺失")
	}
	if len(ev.Graph["edges"].([]any)) != 1 {
		t.Fatalf("边数异常")
	}
	inputs := nodes["docx"].(map[string]any)["metadata"].(map[string]any)["inputs"].([]any)
	if len(inputs) != 1 || inputs[0].(map[string]any)["required"] != true {
		t.Fatalf("inputs 归一异常: %v", inputs)
	}
}

// TestNormalizeExecutionGraph缺字段failClosed 缺 trace_id/graph/边缺 success。
func TestNormalizeExecutionGraph缺字段failClosed(t *testing.T) {
	if NormalizeExecutionGraph(map[string]any{"trace_id": "", "graph": map[string]any{}}) != nil {
		t.Fatalf("缺 trace_id 应 nil")
	}
	if NormalizeExecutionGraph(map[string]any{"trace_id": "t1", "graph": "bad"}) != nil {
		t.Fatalf("graph 非字典应 nil")
	}
	bad := map[string]any{
		"trace_id": "t1", "outcome": "success",
		"graph": map[string]any{
			"nodes": map[string]any{}, "edges": []any{
				map[string]any{"source": "a", "target": "b", "relation": "can_feed", "metadata": map[string]any{}},
			},
		},
	}
	ev := NormalizeExecutionGraph(bad)
	if len(ev.Graph["edges"].([]any)) != 0 {
		t.Fatalf("缺 success 的边应丢弃")
	}
}

// TestStructureSignature 黄金签名（Python 实跑 af4aef94092d）。
func TestStructureSignature(t *testing.T) {
	got := StructureSignature([]edgeKey{{"docx", "qr", "can_feed"}})
	if got != "af4aef94092d" {
		t.Fatalf("got %q want af4aef94092d", got)
	}
}

// TestGroupByStructure同轨迹同组 分组签名只依赖轨迹自身。
func TestGroupByStructure同轨迹同组(t *testing.T) {
	ev := NormalizeExecutionGraph(executionGraphPayload())
	groups := GroupByStructure([]*RecipeEvidence{ev, ev})
	if len(groups) != 1 {
		t.Fatalf("组数 = %d", len(groups))
	}
	group := groups[sigOf(ev)]
	if len(group.Records) != 2 {
		t.Fatalf("组内记录数 = %d", len(group.Records))
	}
}

// TestAggregateEdges混合结局 失败观测计入 support 不计 success。
func TestAggregateEdges混合结局(t *testing.T) {
	success := NormalizeExecutionGraph(executionGraphPayload())
	failed := NormalizeExecutionGraph(executionGraphPayload())
	failed.Outcome = OutcomeFailed
	edge := failed.Graph["edges"].([]any)[0].(map[string]any)
	edge["metadata"] = map[string]any{"success": false}
	stats := AggregateEdges([]*RecipeEvidence{success, failed})
	stat := stats[edgeKey{"docx", "qr", "can_feed"}]
	if stat.Support != 2 || stat.Success != 1 {
		t.Fatalf("stats = %+v", stat)
	}
}

// TestBreakCycles确定性 a→b→a 环拆除后无环。
func TestBreakCycles确定性(t *testing.T) {
	edges := []edgeKey{{"a", "b", "can_feed"}, {"b", "a", "can_feed"}, {"b", "c", "can_feed"}}
	stats := map[edgeKey]*EdgeStats{}
	for _, e := range edges {
		stats[e] = &EdgeStats{Support: 1, Success: 1}
	}
	kept := BreakCycles(edges, stats)
	if hasCycle(kept) {
		t.Fatalf("仍成环: %v", kept)
	}
	if len(kept) != 2 {
		t.Fatalf("保留边数 = %d", len(kept))
	}
}

// TestDistillGroup黄金 全链对齐（signature/quality/status/grade）。
func TestDistillGroup黄金(t *testing.T) {
	ev := NormalizeExecutionGraph(executionGraphPayload())
	groups := GroupByStructure([]*RecipeEvidence{ev})
	group := groups[sigOf(ev)]
	stats := AggregateEdges([]*RecipeEvidence{ev})
	result := DistillGroup(group, stats, 1, 0.8)
	if result.RecipeID != "recipe_"+sigOf(ev) {
		t.Fatalf("recipe_id = %s", result.RecipeID)
	}
	if result.Status != RecipeStatusActive || result.Grade != RecipeGradeVerified {
		t.Fatalf("status/grade = %s/%s", result.Status, result.Grade)
	}
	quality := result.Quality
	if quality["execution_count"] != 1 || quality["success_count"] != 1 ||
		quality["pack_success_rate"] != 1.0 || quality["qualified_edge_count"] != 1 {
		t.Fatalf("quality = %v", quality)
	}
	if len(result.MemberIDs) != 2 || result.MemberIDs[0] != "docx" {
		t.Fatalf("member_ids = %v", result.MemberIDs)
	}
}

// TestResolveStatusGrade阈值双门。
func TestResolveStatusGrade阈值双门(t *testing.T) {
	quality := map[string]any{"success_count": 1.0, "pack_success_rate": 0.5}
	if status, grade := ResolveStatusGrade(quality, 1, 0.8); status != RecipeStatusDraft || grade != RecipeGradeCandidate {
		t.Fatalf("低成功率应 draft/candidate: %s/%s", status, grade)
	}
}

// TestStructureUnchanged 结构一致判定忽略统计元数据。
func TestStructureUnchanged(t *testing.T) {
	result := DistillGroup(
		(&StructureGroup{Signature: "abc", Edges: []edgeKey{{"docx", "qr", "can_feed"}}}),
		map[edgeKey]*EdgeStats{{"docx", "qr", "can_feed"}: {Support: 1, Success: 1}},
		1, 0.8,
	)
	if !StructureUnchanged(result.SkillPack, []string{"docx", "qr"}, []edgeKey{{"docx", "qr", "can_feed"}}) {
		t.Fatalf("同结构应真")
	}
	if StructureUnchanged(result.SkillPack, []string{"docx"}, []edgeKey{{"docx", "qr", "can_feed"}}) {
		t.Fatalf("成员集不同应假")
	}
}

// TestGenerateSwarmflowScript黄金 脚本文本逐字对齐 Python 实跑。
func TestGenerateSwarmflowScript黄金(t *testing.T) {
	got := GenerateSwarmflowScript(validTestPack(), "recipe_abc123456789", "", "做海报加二维码", nil)
	want := `"""SwarmFlow script generated from recipe recipe_abc123456789."""

from swarmflow import agent

META = {'name': 'combo-806fe11d9fa5', 'phases': ['step_1', 'step_2']}

TASK = '做海报加二维码'

async def run(args):
    """按 skill pack 拓扑序执行能力组合。"""
    step_1 = await agent('使用能力 docx（协作成员能力）完成本阶段任务。输入来自任务参数。', label='docx', phase='step_1')
    step_2 = await agent('使用能力 qr（协作成员能力）完成本阶段任务。上一步产出：docx。', label='qr', phase='step_2')
    return step_2
`
	if got != want {
		t.Fatalf("script mismatch:\n%s\n---want---\n%s", got, want)
	}
	if problems := ValidateGeneratedScript(got); len(problems) != 0 {
		t.Fatalf("valid problems = %v", problems)
	}
}

// TestGenerateSwarmflowScript空结构 空拓扑→return None。
func TestGenerateSwarmflowScript空结构(t *testing.T) {
	got := GenerateSwarmflowScript(map[string]any{"nodes": map[string]any{}, "edges": []any{}}, "recipe_abc123456789", "", "", nil)
	if !strings.Contains(got, "    return None") {
		t.Fatalf("空结构应 return None: %q", got)
	}
}

// TestNormalizeMetaName黄金（Python 实跑）。
func TestNormalizeMetaName黄金(t *testing.T) {
	if got := NormalizeMetaName("  Hello 世界 12 ", ""); got != "hello-12" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeMetaName("!!", "skill-pack"); got != "skill-pack" {
		t.Fatalf("got %q", got)
	}
	if !ValidateMetaName("combo-806fe11d9fa5") || ValidateMetaName("Combo") {
		t.Fatalf("validate 异常")
	}
}

// ──────────────────────────── 测试助手 ────────────────────────────

// executionGraphPayload 单成功边执行图。
func executionGraphPayload() map[string]any {
	return map[string]any{
		"trace_id": "t1", "query": "做海报", "outcome": "succeeded",
		"graph": map[string]any{
			"id": "g1", "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"skill:docx": map[string]any{"label": "docx", "metadata": map[string]any{}},
				"skill:qr":   map[string]any{"label": "qr", "metadata": map[string]any{}},
			},
			"edges": []any{
				map[string]any{"source": "skill:docx", "target": "skill:qr", "relation": "can_feed",
					"metadata": map[string]any{"success": true}},
			},
		},
	}
}

// sigOf 证据结构签名。
func sigOf(ev *RecipeEvidence) string {
	groups := GroupByStructure([]*RecipeEvidence{ev})
	for sig := range groups {
		return sig
	}
	return ""
}

// TestQualifiedEdges阈值聚合 合格过滤入口（engine 未直接用但导出面需覆盖）。
func TestQualifiedEdges阈值聚合(t *testing.T) {
	success := NormalizeExecutionGraph(executionGraphPayload())
	qualified, stats := QualifiedEdges([]*RecipeEvidence{success}, 1, 0.8)
	if len(qualified) != 1 || stats[edgeKey{"docx", "qr", "can_feed"}].Support != 1 {
		t.Fatalf("qualified=%v stats=%v", qualified, stats)
	}
	// 支持数不足
	qualified2, _ := QualifiedEdges([]*RecipeEvidence{success}, 2, 0.8)
	if len(qualified2) != 0 {
		t.Fatalf("支持数不足应空")
	}
}

// TestNormalizeOutcome归一别名 五类别名+缺省。
func TestNormalizeOutcome归一别名(t *testing.T) {
	for input, want := range map[string]string{
		"OK": OutcomeSuccess, "done": OutcomeSuccess, "failure": OutcomeFailed,
		"error": OutcomeFailed, "partially": OutcomePartial, "": OutcomeFailed, "???": OutcomeFailed,
	} {
		if got := NormalizeOutcome(input); got != want {
			t.Fatalf("%q → %s want %s", input, got, want)
		}
	}
}

// TestEdgeStatsSuccessRate零支持0。
func TestEdgeStatsSuccessRate零支持0(t *testing.T) {
	if (&EdgeStats{}).SuccessRate() != 0.0 {
		t.Fatalf("零支持应 0")
	}
}
