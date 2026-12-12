// candidates.go 单元测试：四路候选、限流、证据合并、排序。
package graph

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// makeRegistry 构造测试登记表
func makeRegistry(t *testing.T, skills ...fingerprint.FingerprintLike) *SkillRegistry {
	t.Helper()
	registry := &SkillRegistry{Skills: map[string]fingerprint.FingerprintLike{}}
	for _, skill := range skills {
		registry.Skills[skill.ID] = skill
	}
	return registry
}

// TestCandidateGenerator_精确IO候选 同名同类型 IO 生成 high 候选与端口映射
func TestCandidateGenerator_精确IO候选(t *testing.T) {
	source := fingerprint.FingerprintLike{
		ID: "a", Name: "A",
		Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}},
	}
	target := fingerprint.FingerprintLike{
		ID: "b", Name: "B",
		Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}},
	}
	generator := DefaultCandidateGenerator()
	candidates := generator.Generate(makeRegistry(t, source, target))
	if len(candidates) != 1 {
		t.Fatalf("期望 1 个候选，got %d", len(candidates))
	}
	c := candidates[0]
	if c.SourceID != "a" || c.TargetID != "b" || c.Priority != "high" {
		t.Errorf("候选身份/优先级不符: %v", c)
	}
	if c.RelationHints[0] != "can_feed" || c.CandidateMethods[0] != "exact_io_match" {
		t.Errorf("关系提示/方法不符: %v", c)
	}
	directions := c.Evidence["directions"].(map[string]any)
	evidence := directions["a->b"].(map[string]any)
	mappings := evidence["port_mappings"].([]any)
	if len(mappings) != 1 {
		t.Fatalf("期望 1 条端口映射，got %d", len(mappings))
	}
	mapping := mappings[0].(map[string]any)
	if mapping["source_output"] != "report" || mapping["target_input"] != "report" {
		t.Errorf("端口映射不符: %v", mapping)
	}
	if mapping["match_reason"] != "source output and target input share the same normalized name and type" {
		t.Errorf("精确匹配理由不符: %v", mapping["match_reason"])
	}
}

// TestCandidateGenerator_泛型IO名不建边 泛型名（dependencies）不参与精确匹配
func TestCandidateGenerator_泛型IO名不建边(t *testing.T) {
	source := fingerprint.FingerprintLike{
		ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "dependencies", Type: "text"}},
	}
	target := fingerprint.FingerprintLike{
		ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "dependencies", Type: "text"}},
	}
	candidates := DefaultCandidateGenerator().Generate(makeRegistry(t, source, target))
	if len(candidates) != 0 {
		t.Errorf("泛型名不应生成精确候选，got %v", candidates)
	}
}

// TestCandidateGenerator_子类型连接 report.md 子类型 text 可连接
func TestCandidateGenerator_子类型连接(t *testing.T) {
	source := fingerprint.FingerprintLike{
		ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "markdown"}},
	}
	target := fingerprint.FingerprintLike{
		ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}},
	}
	candidates := DefaultCandidateGenerator().Generate(makeRegistry(t, source, target))
	if len(candidates) != 1 {
		t.Fatalf("子类型应可连接，got %d", len(candidates))
	}
	mapping := candidates[0].Evidence["directions"].(map[string]any)["a->b"].(map[string]any)["port_mappings"].([]any)[0].(map[string]any)
	if mapping["match_method"] != "exact_io_match" {
		t.Errorf("应为 exact_io_match，got %v", mapping["match_method"])
	}
	if mapping["match_reason"] != "source output type 'markdown' is a subtype of target input type 'text'" {
		t.Errorf("子类型理由不符: %v", mapping["match_reason"])
	}
}

// TestCandidateGenerator_自连接排除 自身不生成候选
func TestCandidateGenerator_自连接排除(t *testing.T) {
	skill := fingerprint.FingerprintLike{
		ID:      "a",
		Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}},
		Inputs:  []fingerprint.ParameterSpec{{Name: "report", Type: "text"}},
	}
	candidates := DefaultCandidateGenerator().Generate(makeRegistry(t, skill))
	if len(candidates) != 0 {
		t.Errorf("自连接应排除，got %v", candidates)
	}
}

// TestCandidateGenerator_扇出限制 超过 max_exact_io_pair_fanout 的名被跳过
func TestCandidateGenerator_扇出限制(t *testing.T) {
	generator := NewCandidateGenerator(32, 12, 1) // fanout 上限 1
	// 2 输出技能 × 1 输入技能 = fanout 2 > 1 → 跳过
	skills := []fingerprint.FingerprintLike{
		{ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "data", Type: "text"}}},
		{ID: "a2", Outputs: []fingerprint.ArtifactSpec{{Name: "data", Type: "text"}}},
		{ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "data", Type: "text"}}},
	}
	candidates := generator.Generate(makeRegistry(t, skills...))
	for _, c := range candidates {
		for _, method := range c.CandidateMethods {
			if method == "exact_io_match" {
				t.Errorf("扇出超限不应产生精确候选: %v", c)
			}
		}
	}
}

// TestCandidateGenerator_文本强制转换 content 类输入可接文本输出
func TestCandidateGenerator_文本强制转换(t *testing.T) {
	source := fingerprint.FingerprintLike{
		ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "summary", Type: "text"}},
	}
	target := fingerprint.FingerprintLike{
		ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "content", Type: "text"}},
	}
	candidates := DefaultCandidateGenerator().Generate(makeRegistry(t, source, target))
	if len(candidates) != 1 {
		t.Fatalf("期望 1 个候选，got %d", len(candidates))
	}
	c := candidates[0]
	if c.Priority != "low" || c.CandidateMethods[0] != "textual_coercion_match" {
		t.Errorf("应为 low/textual_coercion_match: %v %v", c.Priority, c.CandidateMethods)
	}
}

// TestCandidateGenerator_远程引用 url 输出可接接受远程引用的 file 输入
func TestCandidateGenerator_远程引用(t *testing.T) {
	source := fingerprint.FingerprintLike{
		ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "download url", Type: "url"}},
	}
	target := fingerprint.FingerprintLike{
		ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "image url", Type: "file"}},
	}
	candidates := DefaultCandidateGenerator().Generate(makeRegistry(t, source, target))
	if len(candidates) != 1 {
		t.Fatalf("期望 1 个远程引用候选，got %d", len(candidates))
	}
	mapping := candidates[0].Evidence["directions"].(map[string]any)["a->b"].(map[string]any)["port_mappings"].([]any)[0].(map[string]any)
	if mapping["match_method"] != "semantic_overlap_match" {
		t.Errorf("远程引用走 semantic_overlap_match 通道，got %v", mapping["match_method"])
	}
	if mapping["match_reason"] != "source output URL can satisfy target file-like input that accepts remote references" {
		t.Errorf("远程引用理由不符: %v", mapping["match_reason"])
	}
}

// TestCandidateGenerator_限流排序 每源技能候选按优先级/质量序截断
func TestCandidateGenerator_限流排序(t *testing.T) {
	generator := NewCandidateGenerator(1, 12, 64) // 每源限 1
	skills := []fingerprint.FingerprintLike{
		{ID: "a", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}, {Name: "summary", Type: "text"}}},
		{ID: "b", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
		{ID: "c", Inputs: []fingerprint.ParameterSpec{{Name: "summary", Type: "text"}}},
	}
	candidates := generator.Generate(makeRegistry(t, skills...))
	for _, c := range candidates {
		if c.SourceID == "a" && c.TargetID == "c" {
			t.Errorf("限流 1 时低优先候选应被丢弃: %v", c)
		}
	}
	if len(candidates) == 0 {
		t.Fatal("应保留 high 优先候选")
	}
	if candidates[0].TargetID != "b" {
		t.Errorf("应保留 report→b，got %v", candidates[0])
	}
}

// TestCandidateEvidenceMerger_合并 重复对合并 hints/methods/优先级取高
func TestCandidateEvidenceMerger_合并(t *testing.T) {
	merger := NewCandidateEvidenceMerger(2)
	first := &RelationCandidate{
		SourceID: "a", TargetID: "b",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"exact_io_match"},
		Priority:         "high",
		Evidence: map[string]any{
			"matched_terms": []any{"report"},
			"port_mappings": []any{
				map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text", "match_method": "exact_io_match"},
				map[string]any{"source_output": "report", "source_type": "text", "target_input": "report2", "target_type": "text", "match_method": "semantic_overlap_match"},
			},
		},
	}
	second := &RelationCandidate{
		SourceID: "a", TargetID: "b",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"semantic_overlap_match"},
		Priority:         "low",
		Evidence:         map[string]any{"matched_terms": []any{"report", "summary"}},
	}
	created := merger.create(first, []string{"can_feed"})
	merged := merger.merge(created, second, []string{"can_feed"})
	if len(merged.CandidateMethods) != 2 {
		t.Errorf("方法应合并为 2，got %v", merged.CandidateMethods)
	}
	if merged.Priority != "high" {
		t.Errorf("优先级应取高，got %v", merged.Priority)
	}
	directions := merged.Evidence["directions"].(map[string]any)
	evidence := directions["a->b"].(map[string]any)
	mappings := evidence["port_mappings"].([]any)
	if len(mappings) != 2 {
		t.Fatalf("端口映射应保留 2 条（未超上限），got %d", len(mappings))
	}
	// 第一条应为 exact_io_match（排序 exact 优先）
	if mappings[0].(map[string]any)["match_method"] != "exact_io_match" {
		t.Errorf("exact 映射应排首位，got %v", mappings[0])
	}
	terms := evidence["matched_terms"].([]any)
	if len(terms) != 2 {
		t.Errorf("matched_terms 应去重合并为 2，got %v", terms)
	}
}

// TestCandidateEvidenceMerger_端口映射限流 超上限截断
func TestCandidateEvidenceMerger_端口映射限流(t *testing.T) {
	merger := NewCandidateEvidenceMerger(1)
	candidate := &RelationCandidate{
		SourceID: "a", TargetID: "b",
		RelationHints: []string{"can_feed"},
		Evidence: map[string]any{
			"port_mappings": []any{
				map[string]any{"source_output": "x", "target_input": "y", "match_method": "semantic_overlap_match"},
				map[string]any{"source_output": "x", "target_input": "z", "match_method": "exact_io_match"},
			},
		},
	}
	limited := merger.limitPortMappings(merger.create(candidate, []string{"can_feed"}))
	directions := limited.Evidence["directions"].(map[string]any)
	evidence := directions["a->b"].(map[string]any)
	mappings := evidence["port_mappings"].([]any)
	if len(mappings) != 1 {
		t.Fatalf("应截断为 1 条，got %d", len(mappings))
	}
	if mappings[0].(map[string]any)["target_input"] != "z" {
		t.Errorf("exact 映射应保留，got %v", mappings[0])
	}
}

// TestCanFeedHelpers 类型判定助手
func TestCanFeedHelpers(t *testing.T) {
	if !canFeedByExactOrSubtype("text", "text") {
		t.Error("同类型应可连接")
	}
	if !canFeedByExactOrSubtype("markdown", "text") {
		t.Error("markdown 应为 text 子类型")
	}
	if canFeedByExactOrSubtype("url", "text") {
		t.Error("url 不是 text 子类型")
	}
	if !hasSemanticOverlap(
		fingerprint.ArtifactSpec{Name: "report.md", Description: "a report"},
		fingerprint.ParameterSpec{Name: "input", Description: "needs report"},
	) {
		t.Error("共享 report 词应判定重叠")
	}
}
