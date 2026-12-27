package skillpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

const validPackMd = `---
name: demo-pack
kind: skillpack
description: PDF to Excel pack
skills:
  - skill-a
  - skill-b
---
## When to use
x
## Do not use
x
## Required inputs
x
## Side effects and confirmation
x
## Included Skills
x
## Execution Process
1. run skill-a
## Failure handling
x
## Final output
x
## Workflow Graph
` + "```json" + `
{"graph":{"id":"demo-workflow","type":"skillpack_workflow","label":"demo","directed":true,"nodes":{"skill-a":{"label":"skill-a","metadata":{"skill":"skill-a"}},"skill-b":{"label":"skill-b","metadata":{"skill":"skill-b"}}},"edges":[{"source":"skill-a","target":"skill-b","relation":"can_feed"}]}}
` + "```" + `
`

func TestLoadSkillpack_ValidAndStatus(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "demo-pack", "SKILL.md"), validPackMd)
	for _, name := range []string{"skill-a", "skill-b"} {
		writeFile(t, filepath.Join(root, name, "SKILL.md"), "---\nname: "+name+"\ndescription: d\n---\n# "+name+"\n")
	}
	def, err := LoadSkillpack(filepath.Join(root, "demo-pack"), "demo-pack")
	if err != nil {
		t.Fatalf("LoadSkillpack: %v", err)
	}
	if len(def.Members) != 2 || def.Name != "demo-pack" || def.WorkflowGraph == nil {
		t.Fatalf("bad def: %+v", def)
	}
	status := ComputeSkillpackStatus(def, root, func(name string) bool { return true })
	if !status.Enabled || len(status.BlockedMembers) != 0 || len(status.Members) != 2 {
		t.Fatalf("bad status: %+v", status)
	}
	p := ProjectSkillpack(def, status, false)
	if p["skill_type"] != "skillpack" || p["member_count"] != 2 {
		t.Fatalf("bad projection: %+v", p)
	}
	full := ProjectSkillpack(def, status, true)
	if full["skillpack"] == nil {
		t.Fatal("include_members 应返回 skillpack 字段")
	}
	section := ReadSkillpackSection(filepath.Join(root, "demo-pack"), "Execution Process")
	if section != "1. run skill-a" {
		t.Fatalf("section=%q", section)
	}
	if !IsSkillpack(filepath.Join(root, "demo-pack")) {
		t.Fatal("IsSkillpack 应为 true")
	}
	if got := ReferencingSkillpacks(root, "skill-a"); len(got) != 1 || got[0] != "demo-pack" {
		t.Fatalf("referencing=%v", got)
	}
	if packs := ScanSkillpacks(root); len(packs) != 1 || packs[0].Name != "demo-pack" {
		t.Fatalf("scan=%v", packs)
	}
	if got := UnavailableSkillpacks(root, func(name string) bool { return true }); len(got) != 0 {
		t.Fatalf("unavailable=%v", got)
	}
}

func TestLoadSkillpack_ValidationFailures(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"bad-kind", "---\nname: p\ndescription: d\nskills: [a,b]\nkind: skill\n---\n## When to use\nx\n", "SKILL.md kind 必须为 skillpack"},
		{"not-string-name", "---\nkind: skillpack\ndescription: d\nskills: [a,b]\n---\n", "SkillPack name 和 description 必须是字符串"},
		{"missing-desc", "---\nkind: skillpack\nname: p\ndescription: ''\nskills: [a,b]\n---\n", "SKILL.md frontmatter 缺少 description"},
		{"bad-members", "---\nkind: skillpack\nname: p\ndescription: d\nskills: a\n---\n", "SkillPack skills 必须是成员 ID 列表"},
		{"member-non-string", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a, 1]\n---\n", "SkillPack 成员 ID 必须是字符串"},
		{"one-member", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a]\n---\n", "SkillPack 至少需要两个成员 Skill"},
		{"dup-member", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,a]\n---\n", "SkillPack 成员 ID 不得重复"},
		{"self-member", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [p,a]\n---\n", "SkillPack 不得引用自身"},
		{"missing-section", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n", "SkillPack 正文缺少章节: "},
		{"order", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## Do not use\nx\n## When to use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n", "SkillPack 正文章节顺序无效"},
		{"workflow-order", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## Workflow Graph\n```json\n{}}\n```\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n", "Workflow Graph 章节顺序无效"},
		{"workflow-no-fence", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\nno fence\n", "Workflow Graph 缺少 JSON 代码块"},
		{"workflow-bad-json", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{bad\n```\n", "Workflow Graph JSON 无效"},
		{"workflow-no-graph", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{}\n```\n", "Workflow Graph 必须包含 graph 对象"},
		{"workflow-type", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{\"graph\":{\"type\":\"x\",\"directed\":true,\"nodes\":{},\"edges\":[]}}\n```\n", "Workflow Graph 类型或 directed 无效"},
		{"workflow-nodes", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{\"graph\":{\"type\":\"skillpack_workflow\",\"directed\":true,\"nodes\":[],\"edges\":[]}}\n```\n", "Workflow Graph nodes 或 edges 无效"},
		{"workflow-unknown-member", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{\"graph\":{\"type\":\"skillpack_workflow\",\"directed\":true,\"nodes\":{\"a\":{\"metadata\":{\"skill\":\"c\"}}},\"edges\":[]}}\n```\n", "Workflow Graph node 引用了未声明成员"},
		{"workflow-edge", "---\nkind: skillpack\nname: p\ndescription: d\nskills: [a,b]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n## Workflow Graph\n```json\n{\"graph\":{\"type\":\"skillpack_workflow\",\"directed\":true,\"nodes\":{\"a\":{\"metadata\":{\"skill\":\"a\"}},\"b\":{\"metadata\":{\"skill\":\"b\"}}},\"edges\":[{\"source\":\"a\",\"target\":\"b\",\"relation\":\"x\"}]}}\n```\n", "Workflow Graph edge 引用或关系无效"},
	}
	for _, tc := range cases {
		dir := filepath.Join(root, tc.name)
		writeFile(t, filepath.Join(dir, "SKILL.md"), tc.body)
		_, err := LoadSkillpack(dir, "")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v, want contains %q", tc.name, err, tc.want)
		}
	}
}

func TestContainerSkillpack_MembersAndRestoreSummary(t *testing.T) {
	root := t.TempDir()
	pack := filepath.Join(root, "zip-pack")
	writeFile(t, filepath.Join(pack, "skills", "alpha", "SKILL.md"), "---\nname: alpha\ndescription: A\n---\n# alpha\n")
	writeFile(t, filepath.Join(pack, "skills", "beta", "SKILL.md"), "---\nname: beta\ndescription: B\n---\n# beta\n")
	if !IsContainerSkillpack(pack) {
		t.Fatal("应识别容器包")
	}
	if ContainerMembersRoot(pack) != filepath.Join(pack, "skills") {
		t.Fatalf("root=%q", ContainerMembersRoot(pack))
	}
	members := ContainerPackMembers(pack, func(string) bool { return true })
	if len(members) != 2 || members[0]["name"] != "alpha" {
		t.Fatalf("members=%+v", members)
	}
	writeFile(t, filepath.Join(ContainerMemberBackupDir(pack), "beta", "SKILL.md"), "---\nname: beta\ndescription: B backup\n---\n# beta\n")
	if err := os.RemoveAll(filepath.Join(pack, "skills", "beta")); err != nil {
		t.Fatal(err)
	}
	got := ContainerPackMembers(pack, func(string) bool { return true })
	found := false
	for _, m := range got {
		if m["name"] == "beta" && m["blocking_reason"] == "uninstalled" && m["restorable"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("缺卸载备份成员条目: %+v", got)
	}
	find := FindContainerMemberDir(pack, "alpha")
	if find == "" || filepath.Base(find) != "alpha" {
		t.Fatalf("find=%q", find)
	}
	if desc := ContainerPackDescription(pack); desc != "" {
		t.Fatalf("无 kind:skillpack 根时 desc=%q", desc)
	}
	// 内层 kind:skillpack 根描述/正文
	writeFile(t, filepath.Join(pack, "skills", "inner-ce", "SKILL.md"), "---\nname: inner-ce\nkind: skillpack\ndescription: Inner desc\n---\n# Inner\n")
	if desc := ContainerPackDescription(pack); desc != "Inner desc" {
		t.Fatalf("desc=%q", desc)
	}
	if body := ReadContainerPackBody(pack); !strings.Contains(body, "# Inner") {
		t.Fatalf("body=%q", body)
	}
	if got := UnavailableSkillpacks(root, func(string) bool { return true }); len(got) != 1 {
		t.Fatalf("容器包缺成员应不可用: %v", got)
	}
	if refs := ReferencingSkillpacks(root, "alpha"); len(refs) != 1 {
		t.Fatalf("refs=%v", refs)
	}
}

func TestSkillpack_MiscAndErrorPaths(t *testing.T) {
	root := t.TempDir()
	if got := ReadSkillKind(""); got != "" {
		t.Fatalf("empty kind=%q", got)
	}
	if got := ReadSkillKind(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("missing kind=%q", got)
	}
	// YAML 失败回退逐行 kind
	dir := filepath.Join(root, "fallback")
	writeFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: [bad\nkind: \"skillpack\"\n---\n# x\n")
	if got := ReadSkillKind(dir); got != "skillpack" {
		t.Fatalf("fallback kind=%q", got)
	}
	// 无效 frontmatter/文档
	bad := filepath.Join(root, "bad")
	writeFile(t, filepath.Join(bad, "SKILL.md"), "no frontmatter")
	if _, err := LoadSkillpack(bad, ""); err == nil {
		t.Fatal("应报错缺少 frontmatter")
	}
	if _, _, err := readSkillDocument(filepath.Join(root, "no.md")); err == nil {
		t.Fatal("缺文件应报错")
	}
	// 校验名称边界
	for _, badName := range []string{"", ".", "..", "a/b", "a\\b", "CON", "COM1", "x.", "a:b", ".x", strings.Repeat("a", 129)} {
		if err := validateSkillID(badName, "name"); err == nil {
			t.Fatalf("name %q 应非法", badName)
		}
	}
	// 成员状态：缺失/禁用/无效/备份可恢复
	skills := filepath.Join(root, "skills")
	writeFile(t, filepath.Join(skills, "ok", "SKILL.md"), "---\nname: ok\ndescription: d\n---\n")
	writeFile(t, filepath.Join(skills, "invalid", "SKILL.md"), "---\nname: invalid\n---\n")
	writeFile(t, filepath.Join(skills, "pack", "SKILL.md"), "---\nname: pack\nkind: skillpack\ndescription: d\nskills: [ok, invalid, missing]\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\nx\n## Failure handling\nx\n## Final output\nx\n")
	writeFile(t, filepath.Join(skills, "pack", MemberBackupDirname, "missing", "SKILL.md"), "---\nname: missing\ndescription: d\n---\n")
	def, err := LoadSkillpack(filepath.Join(skills, "pack"), "pack")
	if err != nil {
		t.Fatal(err)
	}
	st := ComputeSkillpackStatus(def, skills, func(name string) bool { return name != "ok" })
	foundMissingRestorable := false
	for _, m := range st.Members {
		if m["name"] == "missing" && m["restorable"] == true {
			foundMissingRestorable = true
		}
	}
	if !foundMissingRestorable || st.Enabled {
		t.Fatalf("status=%+v", st)
	}
	svc := NewService(skills, func(name string) bool { return true }, func(name string) string { return filepath.Join(skills, name) })
	if _, _, err := svc.DefinitionStatus(filepath.Join(skills, "pack"), "pack"); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{}
	if err := svc.ApplyProjection(payload, filepath.Join(skills, "pack"), true, "pack"); err != nil {
		t.Fatal(err)
	}
	if payload["skill_type"] != "skillpack" {
		t.Fatalf("payload=%+v", payload)
	}
	if err := svc.EnsureOperationSupported("pack", "skills.rebuild"); err == nil {
		t.Fatal("SkillPack 应拒绝操作")
	}
	if impacts := svc.Impacts([]string{"pack", "not-exist"}); len(impacts) != 2 || len(impacts[0]["blocked_members"].([]map[string]any)) == 0 {
		t.Fatalf("impacts=%+v", impacts)
	}
	if got := UnavailableSkillpacks(skills, func(name string) bool { return true }); len(got) != 1 || got[0] != "pack" {
		t.Fatalf("unavailable=%v", got)
	}
	// 无备份目录、摘要无效、扫描跳过无效包
	writeFile(t, filepath.Join(skills, "badpack", "SKILL.md"), "---\nkind: skillpack\nname: badpack\ndescription: d\nskills: [ok, invalid]\n---\n## When to use\nx\n")
	if packs := ScanSkillpacks(skills); len(packs) != 1 {
		t.Fatalf("scan 应跳过无效包: %+v", packs)
	}
	if got := SummarizeMemberDir(filepath.Join(skills, "invalid"), true); got["blocking_reason"] != "invalid" {
		t.Fatalf("summarize invalid=%+v", got)
	}
}
