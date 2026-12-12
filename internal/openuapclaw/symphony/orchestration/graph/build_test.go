// build.go 单元测试：登记隔离、物化、七索引桶限、manifest、六阶段事件。
package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// stubResolver 可脚本化裁决器
type stubResolver struct {
	matches     []*LLMMatch
	diagnostics []GraphDiagnostic
	err         error
}

func (s *stubResolver) Match(_ context.Context, _ *SkillRegistry, _ []*RelationCandidate) ([]*LLMMatch, error) {
	return s.matches, s.err
}
func (s *stubResolver) ManifestMetadata() (map[string]any, error) {
	return map[string]any{"resolver": "stub"}, nil
}
func (s *stubResolver) ResolverThresholds() map[string]float64 {
	return map[string]float64{"can_feed": 0.7}
}
func (s *stubResolver) ResolverDiagnostics() []GraphDiagnostic { return s.diagnostics }

// fp 快捷构造指纹
func fp(id string, outputs ...fingerprint.ArtifactSpec) *fingerprint.Fingerprint {
	return &fingerprint.Fingerprint{Type: "skill", ID: id, Name: id, Outputs: outputs}
}

// TestBuildPipeline_RegistryIsolation 坏指纹隔离四分支
func TestBuildPipeline_RegistryIsolation(t *testing.T) {
	fingerprints := []*fingerprint.Fingerprint{
		{Type: "plugin", ID: "bad-type"}, // 类型不支持
		{Type: "skill", ID: ""},          // 缺 id
		{Type: "skill", ID: "dup", Outputs: []fingerprint.ArtifactSpec{{Name: "x", Type: "text"}}}, // 重复（第一个先入册）
		{Type: "skill", ID: "dup"},       //
		fp("good"),                       // 无 outputs → warning
	}
	pipeline := NewGraphBuildPipeline(&stubResolver{}, nil)
	result, err := pipeline.Build(context.Background(), fingerprints, nil)
	if err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	codes := map[string]int{}
	for _, diagnostic := range result.Diagnostics {
		codes[diagnostic.Code]++
	}
	if codes["unsupported_fingerprint_type"] != 1 {
		t.Errorf("应 1 条类型不支持: %v", codes)
	}
	if codes["missing_skill_id"] != 1 {
		t.Errorf("应 1 条缺 id: %v", codes)
	}
	if codes["duplicate_skill_id"] != 1 {
		t.Errorf("应 1 条重复 id: %v", codes)
	}
	if codes["missing_outputs"] != 1 {
		t.Errorf("应 1 条缺 outputs 警告: %v", codes)
	}
	// 对齐 Python：首个 dup 照常入册，重复的第二个才被剔除
	if len(result.Skills) != 2 {
		t.Errorf("dup+good 应入册: %v", result.Skills)
	}
}

// TestBuildPipeline_Materialize 录用 can_feed 物化为边；拒绝/异关系被过滤
func TestBuildPipeline_Materialize(t *testing.T) {
	matches := []*LLMMatch{
		{SourceID: "a", TargetID: "b", RelationType: "can_feed", Confidence: 0.9, Method: "llm", Accepted: true,
			Reasons: []string{"r1"}, SupportingFields: map[string]any{"k": "v"}, CandidateID: "a->b"},
		{SourceID: "b", TargetID: "a", RelationType: "can_feed", Confidence: 0.9, Accepted: false}, // 未采纳
		{SourceID: "a", TargetID: "b", RelationType: "other", Confidence: 0.9, Accepted: true},     // 非白名单
	}
	pipeline := NewGraphBuildPipeline(&stubResolver{matches: matches}, nil)
	skills := []*fingerprint.Fingerprint{
		fp("a", fingerprint.ArtifactSpec{Name: "report", Type: "text"}),
		fp("b"),
	}
	result, err := pipeline.Build(context.Background(), skills, nil)
	if err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	if len(result.Graph.Nodes) != 2 {
		t.Fatalf("应 2 节点，got %d", len(result.Graph.Nodes))
	}
	if result.Graph.Nodes[0].ID != "capability:a" || result.Graph.Nodes[0].Type != "capability" {
		t.Errorf("节点 ID/类型不符: %v", result.Graph.Nodes[0])
	}
	if result.Graph.Nodes[0].Properties["capability_id"] != "a" {
		t.Errorf("节点属性不符: %v", result.Graph.Nodes[0].Properties)
	}
	if len(result.Graph.Edges) != 1 {
		t.Fatalf("应 1 条边，got %d", len(result.Graph.Edges))
	}
	edge := result.Graph.Edges[0]
	if edge.Source != "capability:a" || edge.Target != "capability:b" || edge.Confidence != 0.9 {
		t.Errorf("边不符: %v", edge)
	}
	if edge.Evidence["candidate_id"] != "a->b" {
		t.Errorf("边证据不符: %v", edge.Evidence)
	}
	if len(result.Graph.Edges) > 0 && result.Graph.Edges[0].Key() == "" {
		t.Error("边键不应为空")
	}
}

// TestBuildPipeline_LookupBuckets 七索引桶限与泛型过滤
func TestBuildPipeline_LookupBuckets(t *testing.T) {
	// 17 个技能共享同名输出 "data"（桶限 16 → 整键丢弃）
	var skills []*fingerprint.Fingerprint
	for i := 0; i < 17; i++ {
		id := strings.Repeat("s", 1) + string(rune('a'+i)) + string(rune('0'+i%10)) + string(rune('a'+i%26))
		skills = append(skills, fp("skill"+id, fingerprint.ArtifactSpec{Name: "data", Type: "text"}))
	}
	pipeline := NewGraphBuildPipeline(&stubResolver{}, nil)
	result, err := pipeline.Build(context.Background(), skills, nil)
	if err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	if _, exists := result.Lookup.ByOutput["data"]; exists {
		t.Error("17 技能共享输出名应超桶限被丢弃")
	}
	// dependencies 泛型名不进 by_output/by_input
	small := []*fingerprint.Fingerprint{
		fp("x", fingerprint.ArtifactSpec{Name: "dependencies", Type: "text"}),
	}
	result2, _ := pipeline.Build(context.Background(), small, nil)
	if _, exists := result2.Lookup.ByOutput["dependencies"]; exists {
		t.Error("泛型名不应进 by_output")
	}
	if _, exists := result2.Lookup.ByDataType["text"]; !exists {
		t.Error("类型应进 by_data_type")
	}
}

// TestBuildPipeline_LookupUpstreamDownstream can_feed 边生成上下游索引
func TestBuildPipeline_LookupUpstreamDownstream(t *testing.T) {
	matches := []*LLMMatch{
		{SourceID: "a", TargetID: "b", RelationType: "can_feed", Confidence: 0.9, Accepted: true},
	}
	skills := []*fingerprint.Fingerprint{
		fp("a", fingerprint.ArtifactSpec{Name: "report", Type: "text"}),
		{Type: "skill", ID: "b", Name: "b", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}
	pipeline := NewGraphBuildPipeline(&stubResolver{matches: matches}, nil)
	result, _ := pipeline.Build(context.Background(), skills, nil)
	if got := result.Lookup.UpstreamByInput["report"]; len(got) != 1 || got[0] != "a" {
		t.Errorf("upstream_by_input 应含 a: %v", result.Lookup.UpstreamByInput)
	}
	if got := result.Lookup.DownstreamByOutput["report"]; len(got) != 1 || got[0] != "b" {
		t.Errorf("downstream_by_output 应含 b: %v", result.Lookup.DownstreamByOutput)
	}
}

// TestBuildPipeline_Manifest manifest 三键与 resolver 元数据
func TestBuildPipeline_Manifest(t *testing.T) {
	generator := NewCandidateGenerator(16, 8, 32)
	pipeline := NewGraphBuildPipeline(&stubResolver{}, generator)
	result, _ := pipeline.Build(context.Background(), []*fingerprint.Fingerprint{fp("a")}, nil)
	if result.Manifest.Thresholds["can_feed"] != 0.7 {
		t.Errorf("阈值不符: %v", result.Manifest.Thresholds)
	}
	if result.Manifest.CandidateGeneration["max_candidates_per_skill_relation"] != 16 {
		t.Errorf("生成器三键不符: %v", result.Manifest.CandidateGeneration)
	}
	if result.Manifest.LLM["resolver"] != "stub" {
		t.Errorf("resolver 元数据不符: %v", result.Manifest.LLM)
	}
}

// TestBuildPipeline_ProgressEvents 六阶段事件序列
func TestBuildPipeline_ProgressEvents(t *testing.T) {
	var stages []string
	pipeline := NewGraphBuildPipeline(&stubResolver{}, nil)
	_, err := pipeline.Build(context.Background(), []*fingerprint.Fingerprint{fp("a")}, func(stage string, _ map[string]any) {
		stages = append(stages, stage)
	})
	if err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	want := []string{
		"graph.registry.start", "graph.registry.done",
		"graph.candidates.start", "graph.candidates.done",
		"graph.resolve.start", "graph.resolve.done",
		"graph.materialize.start", "graph.materialize.done",
		"graph.lookup.start", "graph.lookup.done",
	}
	if len(stages) != len(want) {
		t.Fatalf("事件数不符: %v", stages)
	}
	for i, stage := range want {
		if stages[i] != stage {
			t.Errorf("事件 %d 应为 %s，got %s", i, stage, stages[i])
		}
	}
}

// TestBuildPipeline_ResolverDiagnosticsPriority resolver 有诊断时优先（不再展开 match 诊断）
func TestBuildPipeline_ResolverDiagnosticsPriority(t *testing.T) {
	resolver := &stubResolver{
		matches:     []*LLMMatch{{SourceID: "a", TargetID: "b", RelationType: "can_feed", Accepted: true, Diagnostics: []string{"inner"}}},
		diagnostics: []GraphDiagnostic{{Stage: "llm_match", Severity: "warning", Code: "resolver_diag", Message: "outer"}},
	}
	pipeline := NewGraphBuildPipeline(resolver, nil)
	result, _ := pipeline.Build(context.Background(), []*fingerprint.Fingerprint{fp("a"), fp("b")}, nil)
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Code == "match_diagnostic" {
			t.Error("resolver 有诊断时不应展开 match 诊断")
		}
	}
}

// TestBuildPipeline_MatchDiagnosticsExpand resolver 无诊断时展开 match 诊断
func TestBuildPipeline_MatchDiagnosticsExpand(t *testing.T) {
	resolver := &stubResolver{
		matches: []*LLMMatch{{SourceID: "a", TargetID: "b", RelationType: "can_feed", Accepted: true, Diagnostics: []string{"inner"}}},
	}
	pipeline := NewGraphBuildPipeline(resolver, nil)
	result, _ := pipeline.Build(context.Background(), []*fingerprint.Fingerprint{fp("a"), fp("b")}, nil)
	found := false
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Code == "match_diagnostic" && diagnostic.SkillID == "a" {
			found = true
		}
	}
	if !found {
		t.Errorf("应展开 match_diagnostic: %v", result.Diagnostics)
	}
}
