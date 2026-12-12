// protocol.go 单元测试：请求构造、compact 展开、显式拒绝、校验与归一化。
package matcher

import (
	"testing"

	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// protocolRegistry 测试登记表
func protocolRegistry() *models.SkillRegistry {
	return &models.SkillRegistry{
		Skills: map[string]fingerprint.FingerprintLike{
			"a": {ID: "a", Name: "A", Description: "produces report"},
			"b": {ID: "b", Name: "B", Description: "consumes report"},
		},
	}
}

// protocolCandidate 带 forward/reverse 方向证据的候选
func protocolCandidate() *models.RelationCandidate {
	return &models.RelationCandidate{
		SourceID: "a", TargetID: "b",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"exact_io_match"},
		Priority:         "high",
		Evidence: map[string]any{
			"directions": map[string]any{
				"a->b": map[string]any{
					"source_outputs": []any{map[string]any{"name": "report", "type": "text", "required": true, "description": "the report"}},
					"target_inputs":  []any{map[string]any{"name": "report", "type": "text", "required": true, "description": "needs report"}},
					"port_mappings":  []any{map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text", "match_method": "exact_io_match"}},
				},
			},
		},
	}
}

// TestBuildMatchRequest 请求构造：编号/方向上下文/端口
func TestBuildMatchRequest(t *testing.T) {
	request := BuildMatchRequest(protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, false)
	candidates := request["candidates"].([]map[string]any)
	if len(candidates) != 1 {
		t.Fatalf("应 1 个候选上下文，got %d", len(candidates))
	}
	ctx := candidates[0]
	if ctx["id"] != "c1" {
		t.Errorf("编号应 c1，got %v", ctx["id"])
	}
	directions := ctx["directions"].(map[string]any)
	forward, hasForward := directions["forward"]
	if !hasForward {
		t.Fatal("forward 方向应有上下文")
	}
	ports := forward.(map[string]any)["ports"].([]any)
	if len(ports) != 1 || ports[0].(map[string]any)["output"] != "report" || ports[0].(map[string]any)["input"] != "report" {
		t.Errorf("端口上下文不符: %v", ports)
	}
	if _, hasReverse := directions["reverse"]; hasReverse {
		t.Error("无 reverse 证据时不应出现 reverse 方向")
	}
}

// TestBuildMatchRequest_Reverse 逆序编号
func TestBuildMatchRequest_Reverse(t *testing.T) {
	first := &models.RelationCandidate{SourceID: "a", TargetID: "b", RelationHints: []string{"can_feed"},
		Evidence: map[string]any{"port_mappings": []any{map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text"}}}}
	request := BuildMatchRequest(protocolRegistry(), []*models.RelationCandidate{first}, true)
	candidates := request["candidates"].([]map[string]any)
	if candidates[0]["id"] != "c1" {
		t.Errorf("单候选逆序后仍为 c1，got %v", candidates[0]["id"])
	}
}

// TestParseMatchResponse_Full 合法 compact 响应全链
func TestParseMatchResponse_Full(t *testing.T) {
	payload := map[string]any{
		"matches": []any{
			map[string]any{"id": "c1", "direction": "forward", "confidence": 0.9, "reason": "same name"},
		},
	}
	matches, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	if len(diagnostics) != 0 {
		t.Fatalf("不应有诊断: %v", diagnostics)
	}
	if len(matches) != 1 {
		t.Fatalf("应 1 条判决，got %d", len(matches))
	}
	match := matches[0]
	if !match.Accepted || match.Confidence != 0.9 || match.SourceID != "a" || match.TargetID != "b" {
		t.Errorf("判决不符: %v", match.ToDict())
	}
	if match.RelationType != "can_feed" || match.Method != "llm_ontology_match" {
		t.Errorf("关系/方法不符: %v", match.ToDict())
	}
	supporting := match.SupportingFields["port_mappings"].([]any)
	if len(supporting) != 1 {
		t.Errorf("支撑字段应含端口映射: %v", match.SupportingFields)
	}
}

// TestParseMatchResponse_显式拒绝 accepted=false 置信度归零
func TestParseMatchResponse_显式拒绝(t *testing.T) {
	payload := map[string]any{
		"matches": []any{
			map[string]any{"id": "c1", "direction": "forward", "confidence": 0.95, "accepted": false},
		},
	}
	matches, _ := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	if len(matches) != 1 {
		t.Fatal("应仍归一化出判决")
	}
	if matches[0].Confidence != 0 {
		t.Errorf("显式拒绝后置信度应为 0，got %v", matches[0].Confidence)
	}
	if matches[0].Accepted {
		t.Error("不应采纳")
	}
}

// TestParseMatchResponse_未知候选ID 未知编号记诊断
func TestParseMatchResponse_未知候选ID(t *testing.T) {
	payload := map[string]any{
		"matches": []any{map[string]any{"id": "c99", "confidence": 0.9}},
	}
	_, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "unknown_candidate_id" {
			found = true
		}
	}
	if !found {
		t.Errorf("应记 unknown_candidate_id 诊断: %v", diagnostics)
	}
}

// TestParseMatchResponse_重复ID 重复编号记诊断
func TestParseMatchResponse_重复ID(t *testing.T) {
	item := func() map[string]any {
		return map[string]any{"id": "c1", "direction": "forward", "confidence": 0.9}
	}
	payload := map[string]any{"matches": []any{item(), item()}}
	_, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "duplicate_candidate_id" {
			found = true
		}
	}
	if !found {
		t.Error("应记 duplicate_candidate_id 诊断")
	}
}

// TestParseMatchResponse_非法方向 非法方向记诊断
func TestParseMatchResponse_非法方向(t *testing.T) {
	payload := map[string]any{"matches": []any{map[string]any{"id": "c1", "direction": "sideways", "confidence": 0.9}}}
	_, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "invalid_candidate_direction" {
			found = true
		}
	}
	if !found {
		t.Error("应记 invalid_candidate_direction 诊断")
	}
}

// TestParseMatchResponse_反向展开 reverse 方向取 (target,source)
func TestParseMatchResponse_反向展开(t *testing.T) {
	candidate := protocolCandidate()
	// 补 reverse 方向证据
	candidate.Evidence["directions"].(map[string]any)["b->a"] = map[string]any{
		"source_outputs": []any{map[string]any{"name": "report", "type": "text"}},
		"target_inputs":  []any{map[string]any{"name": "report", "type": "text"}},
		"port_mappings":  []any{map[string]any{"source_output": "report", "source_type": "text", "target_input": "report", "target_type": "text"}},
	}
	payload := map[string]any{"matches": []any{map[string]any{"id": "c1", "direction": "reverse", "confidence": 0.9}}}
	matches, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{candidate}, DefaultThresholds)
	if len(diagnostics) != 0 {
		t.Fatalf("不应有诊断: %v", diagnostics)
	}
	if matches[0].SourceID != "b" || matches[0].TargetID != "a" {
		t.Errorf("reverse 应交换 source/target: %v", matches[0])
	}
}

// TestParseMatchResponse_低置信度 低于阈值记 info 诊断且不采纳
func TestParseMatchResponse_低置信度(t *testing.T) {
	payload := map[string]any{"matches": []any{map[string]any{"id": "c1", "direction": "forward", "confidence": 0.3}}}
	matches, diagnostics := ParseMatchResponse(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	if matches[0].Accepted {
		t.Error("0.3 < 0.7 不应采纳")
	}
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "low_confidence_llm_match" && diagnostic.Severity == "info" {
			found = true
		}
	}
	if !found {
		t.Error("应记 low_confidence_llm_match info 诊断")
	}
}

// TestNormalizeMatch_校验错误源 非法 source/relation/置信度各记错误
func TestNormalizeMatch_校验错误源(t *testing.T) {
	registry := protocolRegistry()
	candidates := []*models.RelationCandidate{protocolCandidate()}
	// 未知 source
	payload := map[string]any{"matches": []any{map[string]any{"source_id": "zz", "target_id": "b", "relation_type": "can_feed", "confidence": 0.9}}}
	matches, diagnostics := validateMatches(payload, registry, candidates, DefaultThresholds)
	if matches[0].Accepted {
		t.Error("未知 source 不应采纳")
	}
	if len(matches[0].Diagnostics) == 0 || matches[0].Diagnostics[0] != "source_id does not exist" {
		t.Errorf("应记 source 错误: %v", matches[0].Diagnostics)
	}
	rejected := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "rejected_llm_match" {
			rejected = true
		}
	}
	if !rejected {
		t.Error("应记 rejected_llm_match 诊断")
	}
	// 非法关系
	payload2 := map[string]any{"matches": []any{map[string]any{"source_id": "a", "target_id": "b", "relation_type": "feeds", "confidence": 0.9}}}
	matches2, _ := validateMatches(payload2, registry, candidates, DefaultThresholds)
	if containsString(matches2[0].Diagnostics, "relation_type is not allowed") == false {
		t.Errorf("应记关系错误: %v", matches2[0].Diagnostics)
	}
	// 置信度越界
	payload3 := map[string]any{"matches": []any{map[string]any{"source_id": "a", "target_id": "b", "relation_type": "can_feed", "confidence": 1.5}}}
	matches3, _ := validateMatches(payload3, registry, candidates, DefaultThresholds)
	if matches3[0].Confidence != 1 {
		t.Errorf("越界应钳制到 1，got %v", matches3[0].Confidence)
	}
	if !containsString(matches3[0].Diagnostics, "confidence must be between 0 and 1") {
		t.Errorf("应记置信度错误: %v", matches3[0].Diagnostics)
	}
}

// TestValidateMatches_非法payload matches 非列表记 error
func TestValidateMatches_非法payload(t *testing.T) {
	matches, diagnostics := validateMatches(map[string]any{"matches": "oops"}, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, nil)
	if matches != nil {
		t.Error("非法 payload 应无判决")
	}
	if len(diagnostics) != 1 || diagnostics[0].Code != "invalid_matches_payload" || diagnostics[0].Severity != "error" {
		t.Errorf("应记 invalid_matches_payload error: %v", diagnostics)
	}
}

// TestValidateMatches_端口映射不匹配 端口映射超出证据记错误
func TestValidateMatches_端口映射不匹配(t *testing.T) {
	payload := map[string]any{
		"matches": []any{map[string]any{
			"source_id": "a", "target_id": "b", "relation_type": "can_feed", "confidence": 0.9,
			"supporting_fields": map[string]any{
				"port_mappings": []any{map[string]any{"source_output": "ghost", "target_input": "report"}},
			},
		}},
	}
	matches, _ := validateMatches(payload, protocolRegistry(), []*models.RelationCandidate{protocolCandidate()}, DefaultThresholds)
	if !containsString(matches[0].Diagnostics, "port_mappings do not match candidate evidence") {
		t.Errorf("应记端口不匹配错误: %v", matches[0].Diagnostics)
	}
}

// TestFieldNameFromString 字符串字段名解析
func TestFieldNameFromString(t *testing.T) {
	if fieldNameFromString("report.md: 文档 (pdf)") != "report.md" {
		t.Error("应截断冒号前段")
	}
	if fieldNameFromString("report (markdown)") != "report" {
		t.Error("应截断括号前段")
	}
	if fieldNameFromString("  ") != "" {
		t.Error("空白应为空")
	}
}

// TestPruneEmpty 递归剔空
func TestPruneEmpty(t *testing.T) {
	pruned := pruneEmpty(map[string]any{
		"a": "keep",
		"b": "",
		"c": []any{nil, "x"},
		"d": map[string]any{"e": "", "f": 1},
	})
	cleaned, _ := pruned.(map[string]any)
	if _, exists := cleaned["b"]; exists {
		t.Error("空串应剔除")
	}
	inner, _ := cleaned["c"].([]any)
	if len(inner) != 1 || inner[0] != "x" {
		t.Errorf("nil 应剔除: %v", cleaned["c"])
	}
	deep, _ := cleaned["d"].(map[string]any)
	if _, exists := deep["e"]; exists {
		t.Error("嵌套空串应剔除")
	}
	if deep["f"] != 1 {
		t.Error("非空值应保留")
	}
}

// TestApplyExplicitRejections_真值字符串 true/1/yes 保留
func TestApplyExplicitRejections_真值字符串(t *testing.T) {
	payload := map[string]any{
		"matches": []any{
			map[string]any{"accepted": "yes", "confidence": 0.9},
			map[string]any{"accepted": "no", "confidence": 0.9},
		},
	}
	applyExplicitRejections(payload)
	matches := payload["matches"].([]any)
	if matches[0].(map[string]any)["confidence"] != 0.9 {
		t.Error("yes 应保留置信度")
	}
	if matches[1].(map[string]any)["confidence"] != 0.0 {
		t.Error("no 应归零置信度")
	}
}
