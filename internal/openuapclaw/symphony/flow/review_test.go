package flow

import (
	"context"
	"strings"
	"testing"
)

// verifiedRecipe active+verified 配方（带版本元数据的两节点链）。
func verifiedRecipe(id string) *ExperienceRecipe {
	return &ExperienceRecipe{
		RecipeID: id,
		Name:     "poster-qr-combo",
		Version:  1,
		Status:   RecipeStatusActive,
		Grade:    RecipeGradeVerified,
		Applicability: map[string]any{
			"task_description":   "生成带二维码的海报",
			"trigger_conditions": "用户请求海报且需二维码",
		},
		CombinationStructure: map[string]any{
			"type": "skill_pack", "direction": "directed",
			"nodes": map[string]any{
				"docx": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "description": "文档"}},
				"qr":   map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "description": "二维码"}},
			},
			"edges": []any{
				map[string]any{"source": "docx", "target": "qr", "relation": "can_feed"},
			},
			"loop_guards": []any{},
		},
		ExecutionNarrative: "先文档后二维码。",
		Quality:            map[string]any{"execution_count": 2, "success_count": 2, "pack_success_rate": 1.0},
		Provenance:         map[string]any{"source": "trajectory_distillation", "sample_queries": []any{"做海报"}},
		SchemaVersion:      RecipeSchemaVersion,
	}
}

// TestBuildPackage黄金 包结构与哈希稳定（同 materials 同 package_id）。
func TestBuildPackage黄金(t *testing.T) {
	packager := &CapabilityPackager{}
	pkg, err := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), TargetKindSkill)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if pkg["schema_version"] != PackageSchemaVersion || pkg["target_kind"] != TargetKindSkill {
		t.Fatalf("schema/target = %v/%v", pkg["schema_version"], pkg["target_kind"])
	}
	packageID := pkg["package_id"].(string)
	if len(packageID) != len("cap-")+12 || !strings.HasPrefix(packageID, "cap-") {
		t.Fatalf("package_id = %v", packageID)
	}
	if pkg["integrity"] != ContentHash(pkg["materials"]) {
		t.Fatalf("integrity 应等于 materials 哈希")
	}
	materials := pkg["materials"].(map[string]any)
	if materials["license"] != "Proprietary" || materials["meta_name"] != "poster-qr-combo" {
		t.Fatalf("materials meta = %v", materials["license"])
	}
	// 防篡改
	pkg["materials"].(map[string]any)["license"] = "MIT"
	if packager.VerifyPackageIntegrity(pkg) {
		t.Fatalf("篡改后 verify 应 false")
	}
}

// TestBuildPackage三道门 target/status/grade 拒绝文案逐字。
func TestBuildPackage三道门(t *testing.T) {
	packager := &CapabilityPackager{}
	_, err := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), "plugin")
	if err == nil || err.Error() != "target_kind \"plugin\" is not installable (v1: skill only)" {
		t.Fatalf("target 门: %v", err)
	}
	draft := verifiedRecipe("recipe_000000000001")
	draft.Status = RecipeStatusDraft
	_, err = packager.BuildPackage(draft, TargetKindSkill)
	if err == nil || err.Error() != "recipe recipe_000000000001 status is draft, only active recipes can be packaged" {
		t.Fatalf("status 门: %v", err)
	}
	unverified := verifiedRecipe("recipe_000000000001")
	unverified.Grade = RecipeGradeCandidate
	_, err = packager.BuildPackage(unverified, TargetKindSkill)
	if err == nil || err.Error() != "recipe recipe_000000000001 grade is candidate, only verified recipes can be packaged" {
		t.Fatalf("grade 门: %v", err)
	}
}

// TestValidateSimpleChain三分支 非链/分叉/断链。
func TestValidateSimpleChain三分支(t *testing.T) {
	// 分叉：一个节点两条出边
	forked := map[string]any{
		"nodes": map[string]any{"a": struct{}{}, "b": struct{}{}, "c": struct{}{}, "d": struct{}{}},
		"edges": []any{chainEdge("a", "b"), chainEdge("a", "c"), chainEdge("b", "d"), chainEdge("c", "d")},
	}
	if err := validateSimpleChain(forked, "r"); err == nil {
		t.Fatalf("分叉应拒绝")
	}
	// 断链：3 节点 2 边但不连通
	broken := map[string]any{
		"nodes": map[string]any{"a": struct{}{}, "b": struct{}{}, "c": struct{}{}, "x": struct{}{}},
		"edges": []any{chainEdge("a", "b"), chainEdge("x", "c")},
	}
	if err := validateSimpleChain(broken, "r"); err == nil {
		t.Fatalf("断链应拒绝")
	}
	// 合法两节点链
	valid := map[string]any{
		"nodes": map[string]any{"a": struct{}{}, "b": struct{}{}},
		"edges": []any{chainEdge("a", "b")},
	}
	if err := validateSimpleChain(valid, "r"); err != nil {
		t.Fatalf("合法链: %v", err)
	}
}

func chainEdge(source, target string) map[string]any {
	return map[string]any{"source": source, "target": target, "relation": "can_feed"}
}

// fakeReviewAgent 固定 verdict 评审代理。
type fakeReviewAgent struct {
	Verdict string
	Err     error
}

func (f *fakeReviewAgent) Review(_ context.Context, _ map[string]any) (string, error) {
	if f.Err != nil {
		return "", f.Err
	}
	return f.Verdict, nil
}

// TestReviewGate无Agent静态过→needs_human_review。
func TestReviewGate无Agent(t *testing.T) {
	packager := &CapabilityPackager{}
	pkg, _ := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), TargetKindSkill)
	gate := NewPackageReviewGate(nil)
	result := gate.Review(pkg, "")
	if result.Verdict != VerdictNeedsHumanReview {
		t.Fatalf("无代理应 needs_human_review: %s", result.Verdict)
	}
	// review_id 稳定且形态合法
	if len(result.ReviewID) != len("review_")+12 {
		t.Fatalf("review_id = %s", result.ReviewID)
	}
}

// TestReviewGate代理approved。
func TestReviewGate代理approved(t *testing.T) {
	packager := &CapabilityPackager{}
	pkg, _ := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), TargetKindSkill)
	gate := NewPackageReviewGate(&fakeReviewAgent{Verdict: VerdictApproved})
	result := gate.Review(pkg, "")
	if result.Verdict != VerdictApproved {
		t.Fatalf("verdict = %s", result.Verdict)
	}
	last := result.Checks[len(result.Checks)-1]
	if last.Check != "review_agent" || last.Result != CheckPass {
		t.Fatalf("last check = %+v", last)
	}
}

// TestReviewGate代理rejected与异常。
func TestReviewGate代理rejected与异常(t *testing.T) {
	packager := &CapabilityPackager{}
	pkg, _ := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), TargetKindSkill)
	gate := NewPackageReviewGate(&fakeReviewAgent{Verdict: VerdictRejected})
	if got := gate.Review(pkg, "").Verdict; got != VerdictRejected {
		t.Fatalf("rejected: %s", got)
	}
	gate2 := NewPackageReviewGate(&fakeReviewAgent{Err: context.Canceled})
	if got := gate2.Review(pkg, "").Verdict; got != VerdictNeedsHumanReview {
		t.Fatalf("代理异常: %s", got)
	}
	gate3 := NewPackageReviewGate(&fakeReviewAgent{Verdict: "weird"})
	if got := gate3.Review(pkg, "").Verdict; got != VerdictNeedsHumanReview {
		t.Fatalf("未知 verdict: %s", got)
	}
}

// TestReviewStatic缺字段缺版本 材料缺失→rejected。
func TestReviewStatic缺字段(t *testing.T) {
	gate := NewPackageReviewGate(nil)
	result := gate.ReviewStatic(map[string]any{"package_id": ""}, "")
	if result.Verdict != VerdictRejected {
		t.Fatalf("verdict = %s", result.Verdict)
	}
	structureCheck := result.Checks[0]
	if structureCheck.Check != "structure" || structureCheck.Result != CheckFail {
		t.Fatalf("structure 项应 fail: %+v", structureCheck)
	}
}

// TestReviewStaticmetaNaming单失败→needs_human_review。
func TestReviewStaticmetaNaming单失败(t *testing.T) {
	packager := &CapabilityPackager{}
	pkg, _ := packager.BuildPackage(verifiedRecipe("recipe_000000000001"), TargetKindSkill)
	// 篡改 meta_name 为非法值并修复 integrity，使 meta_naming 单项失败
	materials := pkg["materials"].(map[string]any)
	materials["meta_name"] = "Invalid Name!"
	pkg["integrity"] = ContentHash(materials)
	gate := NewPackageReviewGate(nil)
	result := gate.ReviewStatic(pkg, "")
	if result.Verdict != VerdictNeedsHumanReview {
		t.Fatalf("meta_naming 单失败应 needs_human_review: %s", result.Verdict)
	}
}

// TestLLMReviewAgent 黄金 verdict 解析与降级。
func TestLLMReviewAgent(t *testing.T) {
	agent := NewLLMPackageReviewAgent(&fakeNarrativeLLM{Response: `{"verdict": "approved"}`})
	verdict, _ := agent.Review(context.Background(), map[string]any{"package_id": "cap-000000000001"})
	if verdict != VerdictApproved {
		t.Fatalf("verdict = %s", verdict)
	}
	bad := NewLLMPackageReviewAgent(&fakeNarrativeLLM{Response: `not-json`})
	if v, _ := bad.Review(context.Background(), map[string]any{}); v != VerdictNeedsHumanReview {
		t.Fatalf("坏 JSON: %s", v)
	}
	errLLM := NewLLMPackageReviewAgent(&fakeNarrativeLLM{Err: context.Canceled})
	if v, _ := errLLM.Review(context.Background(), map[string]any{}); v != VerdictNeedsHumanReview {
		t.Fatalf("LLM 错误: %s", v)
	}
}

// TestCheckSecrets凭证检出 包含裸凭证→fail。
func TestCheckSecrets凭证检出(t *testing.T) {
	pkg := map[string]any{"note": "token Bearer abcdefghijklmno"}
	if got := checkSecrets(pkg); got.Result != CheckFail {
		t.Fatalf("应检出凭证: %+v", got)
	}
	if got := checkSecrets(map[string]any{"note": "clean"}); got.Result != CheckPass {
		t.Fatalf("干净包应 pass")
	}
}

// TestCheckArtifactPaths逃逸 检测 '..'。
func TestCheckArtifactPaths逃逸(t *testing.T) {
	if got := checkArtifactPaths("a/../b"); got.Result != CheckFail {
		t.Fatalf("应拒绝逃逸")
	}
	if got := checkArtifactPaths("/tmp/ok"); got.Result != CheckPass {
		t.Fatalf("正常路径应 pass")
	}
}

// TestPackageCapabilityPorts端口脱敏 required/空名/描述分支。
func TestPackageCapabilityPorts端口脱敏(t *testing.T) {
	ports := packageCapabilityPorts([]any{
		map[string]any{"name": "text", "type": "str", "required": true, "description": "输入文本"},
		map[string]any{"name": "", "type": "str"},
		map[string]any{"name": "n", "type": ""},
		"not-dict",
	}, nil)
	if len(ports) != 1 {
		t.Fatalf("ports = %v", ports)
	}
	port := ports[0].(map[string]any)
	if port["required"] != true || port["description"] != "输入文本" {
		t.Fatalf("port = %v", port)
	}
}

// TestDictKeys非字典空。
func TestDictKeys非字典空(t *testing.T) {
	if len(dictKeys("bad")) != 0 {
		t.Fatalf("非字典应空")
	}
	if len(dictKeys(map[string]any{"a": 1, "b": 2})) != 2 {
		t.Fatalf("键数应 2")
	}
}

// TestCheckPermissions形态 非列表/非字符串/禁用权限三分支。
func TestCheckPermissions形态(t *testing.T) {
	if got := checkPermissions(map[string]any{"materials": map[string]any{}}); got.Result != CheckFail {
		t.Fatalf("缺 permissions 应 fail")
	}
	if got := checkPermissions(map[string]any{"materials": map[string]any{"permissions": []any{"shell"}}}); got.Result != CheckFail {
		t.Fatalf("禁用权限应 fail")
	}
	if got := checkPermissions(map[string]any{"materials": map[string]any{"permissions": []any{"net_read"}}}); got.Result != CheckPass {
		t.Fatalf("允许权限应 pass")
	}
}

// TestReviewGate无Agent静态拒绝直返 静态非 approved 不调代理。
func TestReviewGate无Agent静态拒绝直返(t *testing.T) {
	gate := NewPackageReviewGate(&fakeReviewAgent{Verdict: VerdictApproved})
	result := gate.Review(map[string]any{}, "")
	if result.Verdict != VerdictRejected {
		t.Fatalf("静态拒绝应直返: %s", result.Verdict)
	}
	if len(result.Checks) != 10 {
		t.Fatalf("checks 数 = %d", len(result.Checks))
	}
}

// TestLLMReviewAgent响应对象形态 parser_content 字段响应。
func TestLLMReviewAgent响应对象形态(t *testing.T) {
	agent := NewLLMPackageReviewAgent(&fakeNarrativeLLM{Response: map[string]any{"parser_content": `{"verdict": "rejected"}`}})
	verdict, _ := agent.Review(context.Background(), map[string]any{})
	if verdict != VerdictRejected {
		t.Fatalf("verdict = %s", verdict)
	}
}
