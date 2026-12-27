// flow/models.go + render.go 单元测试。
package flow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestContentHash 字符串与结构体双形态
func TestContentHash(t *testing.T) {
	if ContentHash("abc") != "sha256:"+SHA256Hex("abc") {
		t.Error("字符串应按原文哈希")
	}
	if ContentHash(map[string]any{"b": 1, "a": "x"}) != ContentHash(map[string]any{"a": "x", "b": 1}) {
		t.Error("键序不应影响内容哈希")
	}
}

// TestSHA256Short 短哈希长度
func TestSHA256Short(t *testing.T) {
	if len(SHA256Short("abc", 0)) != 12 {
		t.Error("默认 12 位")
	}
	if len(SHA256Short("abc", 8)) != 8 {
		t.Error("指定 8 位")
	}
}

// TestRecipeEvidence_Roundtrip 往返等价
func TestRecipeEvidence_Roundtrip(t *testing.T) {
	evidence := &RecipeEvidence{TraceID: "t1", Query: "q", Outcome: OutcomeSuccess, Graph: map[string]any{"n": 1}}
	restored := RecipeEvidenceFromDict(evidence.ToDict())
	if restored.TraceID != "t1" || restored.Outcome != OutcomeSuccess || restored.Graph["n"] != 1 {
		t.Errorf("往返不等价: %v", restored)
	}
	// 非法 graph 兜底空 map
	bad := RecipeEvidenceFromDict(map[string]any{"graph": "oops"})
	if bad.Graph == nil {
		t.Error("非法 graph 应兜底空 map")
	}
}

// TestExperienceRecipe_Roundtrip 与默认值
func TestExperienceRecipe_Roundtrip(t *testing.T) {
	recipe := &ExperienceRecipe{
		RecipeID: "r1", Name: "combo", Version: 2,
		Status: RecipeStatusActive, Grade: RecipeGradeVerified,
		Applicability: map[string]any{"task_description": "d"},
		CombinationStructure: map[string]any{
			"nodes": map[string]any{"b": map[string]any{}, "a": map[string]any{}},
			"edges": []any{map[string]any{"source": "a", "target": "b", "relation": "can_feed", "extra": "dropped"}},
		},
		ExecutionNarrative: "n",
		Quality:            map[string]any{}, Provenance: map[string]any{},
		SchemaVersion: RecipeSchemaVersion,
	}
	restored := ExperienceRecipeFromDict(recipe.ToDict())
	if restored.Status != RecipeStatusActive || restored.Grade != RecipeGradeVerified || restored.Version != 2 {
		t.Errorf("往返不等价: %v", restored)
	}
	// capability_ids 排序
	if ids := restored.CapabilityIDs(); len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Errorf("capability_ids 应排序: %v", ids)
	}
	// content_identity 剔除边多余键：extra 键变化不影响身份
	changed := ExperienceRecipeFromDict(recipe.ToDict())
	changed.CombinationStructure["edges"].([]any)[0].(map[string]any)["extra"] = "changed"
	if changed.ContentIdentity() != recipe.ContentIdentity() {
		t.Error("content_identity 应只看 source/target/relation")
	}
	// 缺省状态/判级
	empty := ExperienceRecipeFromDict(map[string]any{})
	if empty.Status != RecipeStatusDraft || empty.Grade != RecipeGradeCandidate || empty.Version != 1 {
		t.Errorf("默认值不符: %v", empty)
	}
}

// TestReviewResult_Roundtrip 与失败聚合
func TestReviewResult_Roundtrip(t *testing.T) {
	result := &ReviewResult{
		ReviewID: "rv1", PackageID: "p1", TargetKind: TargetKindSkill,
		Verdict: VerdictApproved,
		Checks: []*ReviewCheck{
			{Check: "chain", Result: CheckPass},
			{Check: "ports", Result: CheckFail, Reasons: []string{"missing x", "missing y"}},
		},
		MaterialsHash: "mh", ReviewedAt: "at",
		SchemaVersion: ReviewSchemaVersion,
	}
	restored := ReviewResultFromDict(result.ToDict())
	if restored.Verdict != VerdictApproved || len(restored.Checks) != 2 {
		t.Fatalf("往返不等价: %v", restored)
	}
	if len(restored.FailedChecks()) != 1 || restored.FailedChecks()[0].Check != "ports" {
		t.Errorf("失败检查聚合不符: %v", restored.FailedChecks())
	}
	if reasons := restored.FailureReasons(); len(reasons) != 1 || reasons[0] != "ports: missing x; missing y" {
		t.Errorf("失败理由不符: %v", reasons)
	}
	// 空理由 "no detail" 兜底
	result2 := &ReviewResult{Checks: []*ReviewCheck{{Check: "c", Result: CheckFail}}}
	if reasons := result2.FailureReasons(); reasons[0] != "c: no detail" {
		t.Errorf("无理由应兜底: %v", reasons)
	}
	// 反序列化缺省 verdict=rejected
	bad := ReviewResultFromDict(map[string]any{})
	if bad.Verdict != VerdictRejected {
		t.Errorf("缺省应 rejected: %v", bad.Verdict)
	}
}

// TestInstallPreparation_ToDict approved 与 rejected 双形态
func TestInstallPreparation_ToDict(t *testing.T) {
	prep := &InstallPreparation{
		RecipeID: "r1", TargetKind: TargetKindSkill, Verdict: VerdictApproved,
		Package: map[string]any{"k": 1}, ArtifactDir: "/tmp/x",
		Review: &ReviewResult{ReviewID: "rv1"}, Reasons: []string{"ok"},
	}
	dict := prep.ToDict()
	if dict["artifact_dir"] != "/tmp/x" || dict["review"] == nil {
		t.Errorf("approved 形态不符: %v", dict)
	}
	rejected := &InstallPreparation{RecipeID: "r1", TargetKind: TargetKindSkill, Verdict: VerdictRejected, Reasons: nil}
	dict2 := rejected.ToDict()
	if dict2["package"] != nil || dict2["review"] != nil {
		t.Errorf("rejected 形态不应带包/评审: %v", dict2)
	}
	if _, ok := dict2["reasons"].([]any); !ok {
		t.Error("nil reasons 应序列化为空列表")
	}
}

// TestSkillAdapter_Render 三产物落盘
func TestSkillAdapter_Render(t *testing.T) {
	dir := t.TempDir()
	pkg := map[string]any{
		"meta_name": "combo-a-b",
		"materials": map[string]any{
			"swarmflow_script": "print('hello')",
			"recipe": map[string]any{
				"applicability": map[string]any{
					"task_description":   "把 A 的结果给 B",
					"trigger_conditions": "需要串联 A 与 B",
					"example_requests":   []any{"例一", "例二"},
				},
				"execution_narrative": "先 A 后 B",
				"combination_structure": map[string]any{
					"nodes": map[string]any{"a": map[string]any{}, "b": map[string]any{}},
				},
			},
		},
	}
	outputs, err := (SkillAdapter{}).Render(pkg, filepath.Join(dir, "artifact"))
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if len(outputs) != 3 {
		t.Fatalf("应 3 个产物，got %d", len(outputs))
	}
	for _, path := range outputs {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("产物应存在: %v", err)
		}
	}
	runContent, _ := os.ReadFile(filepath.Join(dir, "artifact", "swarmflow", "run.py"))
	if string(runContent) != "print('hello')" {
		t.Errorf("run.py 内容不符: %v", string(runContent))
	}
	markdown := SkillAdapter{}.RenderSkillMarkdown(pkg)
	for _, section := range []string{"# combo-a-b", "## 任务描述", "## 适用场景", "## 能力组合", "- a", "- b", "## 执行过程", "## 示例请求", "## 执行入口"} {
		if !strings.Contains(markdown, section) {
			t.Errorf("SKILL.md 缺节 %s:\n%s", section, markdown)
		}
	}
	yaml := SkillAdapter{}.renderDependenciesYaml(pkg)
	if !strings.Contains(yaml, "- id: a") || !strings.Contains(yaml, "version: unknown") {
		t.Errorf("dependencies.yaml 不符:\n%s", yaml)
	}
}

// TestSkillPackAdapter_ChainValidation 链校验拒绝分支
func TestSkillPackAdapter_ChainValidation(t *testing.T) {
	adapter := SkillPackAdapter{}
	// 非法结构
	if err := adapter.ValidateMembers(nil); err == nil {
		t.Error("nil 结构应拒绝")
	}
	// 成员不足
	if err := adapter.ValidateMembers(map[string]any{"nodes": map[string]any{"a": map[string]any{}}}); err == nil {
		t.Error("单成员应拒绝")
	}
	// 非 skill 类型
	bad := map[string]any{"nodes": map[string]any{
		"a": map[string]any{"metadata": map[string]any{"capability_type": "agent"}},
		"b": map[string]any{"metadata": map[string]any{"capability_type": "skill", "skill_type": "skill"}},
	}}
	if err := adapter.ValidateMembers(bad); err == nil {
		t.Error("非 skill 成员应拒绝")
	}
	// 合法链渲染：a→b
	good := map[string]any{
		"nodes": map[string]any{
			"a": map[string]any{"metadata": map[string]any{"capability_type": "skill", "skill_type": "skill"}},
			"b": map[string]any{"metadata": map[string]any{"capability_type": "skill", "skill_type": "skill"}},
		},
		"edges": []any{map[string]any{"source": "a", "target": "b", "relation": "can_feed"}},
	}
	members, edges, err := skillpackChain(good)
	if err != nil {
		t.Fatalf("合法链应通过: %v", err)
	}
	if len(members) != 2 || members[0] != "a" || members[1] != "b" || len(edges) != 1 {
		t.Errorf("链解析不符: %v %v", members, edges)
	}
}

// TestSkillPackAdapter_Render SKILL.md 根文档
func TestSkillPackAdapter_Render(t *testing.T) {
	dir := t.TempDir()
	pkg := map[string]any{
		"meta_name": "combo",
		"materials": map[string]any{
			"recipe": map[string]any{
				"applicability": map[string]any{"task_description": "串联两技能"},
				"combination_structure": map[string]any{
					"nodes": map[string]any{
						"a": map[string]any{"metadata": map[string]any{
							"capability_type": "skill", "skill_type": "skill",
							"description": "成员 A 的用途说明",
							"inputs":      []any{map[string]any{"name": "goal", "type": "text", "required": true, "description": "目标"}},
							"outputs":     []any{map[string]any{"name": "out_a", "type": "text"}},
						}},
						"b": map[string]any{"metadata": map[string]any{
							"capability_type": "skill", "skill_type": "skill",
							"outputs": []any{map[string]any{"name": "final", "type": "text", "description": "最终结果"}},
						}},
					},
					"edges": []any{map[string]any{"source": "a", "target": "b", "relation": "can_feed"}},
				},
			},
		},
	}
	outputs, err := (SkillPackAdapter{}).Render(pkg, filepath.Join(dir, "pack"))
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if len(outputs) != 1 {
		t.Fatalf("应 1 个 SKILL.md，got %d", len(outputs))
	}
	content, _ := os.ReadFile(outputs[0])
	text := string(content)
	// frontmatter 必须被 YAML 正确解析（description 以 [ 开头时需由 YAML 序列化转义）
	frontmatter := strings.SplitN(strings.TrimPrefix(text, "---\n"), "\n---\n", 2)[0]
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(frontmatter), &parsed); err != nil {
		t.Fatalf("frontmatter YAML 无效: %v\n%s", err, frontmatter)
	}
	if parsed["kind"] != "skillpack" || parsed["description"] != "[技能包] 串联两技能" {
		t.Fatalf("frontmatter 字段不符: %v", parsed)
	}
	for _, section := range []string{
		"kind: skillpack", "[技能包] 串联两技能", "## When to use", "## Do not use",
		"- `a.goal`（text）：目标", "`a`：成员 A 的用途说明",
		"1. 调用 `a`", "2. 调用 `b`", "`b` 的输出作为最终结果",
		"## Workflow Graph", "skillpack_workflow",
	} {
		if !strings.Contains(text, section) {
			t.Errorf("SKILL.md 缺段 %s:\n%s", section, text)
		}
	}
	if strings.Count(text, "```") != 2 {
		t.Fatalf("Workflow Graph JSON 代码块围栏未闭合:\n%s", text)
	}
	// meta_name 与成员冲突 → 加 -pack 后缀
	conflict := map[string]any{
		"meta_name": "a",
		"materials": pkg["materials"],
	}
	outputs2, err := (SkillPackAdapter{}).Render(conflict, filepath.Join(dir, "pack2"))
	if err != nil {
		t.Fatalf("冲突名渲染失败: %v", err)
	}
	content2, _ := os.ReadFile(outputs2[0])
	if !strings.Contains(string(content2), "# a-pack") {
		t.Errorf("冲突名应加 -pack 后缀:\n%s", content2)
	}
}

// TestRenderPackage_TargetKindDispatch 分发与不支持类型
func TestRenderPackage_TargetKindDispatch(t *testing.T) {
	dir := t.TempDir()
	pkg := map[string]any{"materials": map[string]any{"recipe": map[string]any{
		"combination_structure": map[string]any{"nodes": map[string]any{}},
	}}}
	// 默认 skill
	outputs, err := renderPackage(pkg, filepath.Join(dir, "s1"))
	if err != nil || len(outputs) != 3 {
		t.Fatalf("默认 skill 分发不符: %v %v", outputs, err)
	}
	// 不支持类型
	_, err = renderPackage(map[string]any{"target_kind": "plugin"}, filepath.Join(dir, "s2"))
	if err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Errorf("plugin 应不支持: %v", err)
	}
}
