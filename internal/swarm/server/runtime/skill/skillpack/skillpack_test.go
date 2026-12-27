package skillpack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
	if p.SkillType != "skillpack" || p.MemberCount != 2 || p.Skillpack != nil {
		t.Fatalf("bad projection: %+v", p)
	}
	full := ProjectSkillpack(def, status, true)
	if full.Skillpack == nil {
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

// TestErrorsAndServiceHelpers 错误类型/服务投影/操作守卫边界。
func TestErrorsAndServiceHelpers(t *testing.T) {
	if got := (&ValidationError{Message: "v"}).Error(); got != "v" {
		t.Fatalf("ValidationError=%q", got)
	}
	if got := (&OperationUnsupportedError{Message: "u"}).Error(); got != "u" {
		t.Fatalf("OperationUnsupportedError=%q", got)
	}
	root := t.TempDir()
	packDir := filepath.Join(root, "demo-pack")
	writeFile(t, filepath.Join(packDir, "SKILL.md"), validPackMd)
	for _, name := range []string{"skill-a", "skill-b"} {
		writeFile(t, filepath.Join(root, name, "SKILL.md"), "---\nname: "+name+"\ndescription: d\n---\n# "+name+"\n")
	}
	svc := NewService(root, func(string) bool { return true }, func(name string) string {
		if name == "demo-pack" {
			return packDir
		}
		return filepath.Join(root, name)
	})
	payload := map[string]any{}
	if err := svc.ApplyProjection(payload, packDir, true, "demo-pack"); err != nil {
		t.Fatalf("ApplyProjection: %v", err)
	}
	if payload["skill_type"] != "skillpack" || payload["skillpack"] == nil {
		t.Fatalf("payload=%v", payload)
	}
	if err := svc.ApplyProjection(payload, filepath.Join(root, "missing"), false, "missing"); err == nil {
		t.Fatal("无效包应报错")
	}
	if err := svc.EnsureOperationSupported("demo-pack", "save"); err == nil {
		t.Fatal("SkillPack 操作应拒绝")
	} else if _, ok := err.(*OperationUnsupportedError); !ok {
		t.Fatalf("错误类型=%T", err)
	}
	plainSvc := NewService(root, nil, nil)
	if err := plainSvc.EnsureOperationSupported("x", "save"); err != nil {
		t.Fatalf("普通技能不应拒绝: %v", err)
	}
	if err := plainSvc.ApplyProjection(map[string]any{}, "", false, ""); err == nil {
		t.Fatal("空目录应报错")
	}
}

// TestContainerHelpers 容器成员根/查找/备份根/正文与描述/成员摘要边界。
func TestContainerHelpers(t *testing.T) {
	root := t.TempDir()
	container := filepath.Join(root, "cont")
	writeFile(t, filepath.Join(container, "skills", "alpha", "SKILL.md"),
		"---\nname: alpha-name\ndescription: Alpha desc\ndisplay_name: 展示 A\n---\n# alpha\n")
	writeFile(t, filepath.Join(container, "skills", "pack-root", "SKILL.md"),
		"---\nkind: skillpack\nname: pack-root\ndescription: Pack root desc\nskills: [alpha]\n---\n# body pack\n")
	writeFile(t, filepath.Join(container, "skills", "_member_backup", "beta", "SKILL.md"),
		"---\nname: beta\ndescription: Beta backup\ndisplay_name: 展示 B\n---\n# beta\n")
	writeFile(t, filepath.Join(container, "skills", "_member_backup", "broken", "notes.txt"), "x")
	writeFile(t, filepath.Join(root, "direct", "top", "SKILL.md"),
		"---\nname: top\ndescription: Top desc\n---\n# top\n")
	if got := ContainerMembersRoot(container); got != filepath.Join(container, "skills") {
		t.Fatalf("container root=%q", got)
	}
	if got := ContainerMembersRoot(filepath.Join(root, "direct")); got != filepath.Join(root, "direct") {
		t.Fatalf("direct root=%q", got)
	}
	if got := ContainerMembersRoot(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("missing root=%q", got)
	}
	if got := MemberBackupDir(container); got != filepath.Join(container, "skills", "_member_backup") {
		t.Fatalf("container backup dir=%q", got)
	}
	if got := MemberBackupDir(filepath.Join(root, "missing")); got != filepath.Join(root, "missing", "_member_backup") {
		t.Fatalf("standard backup dir=%q", got)
	}
	if !IsContainerSkillpack(container) || IsContainerSkillpack(root) || IsContainerSkillpack("") {
		t.Fatal("IsContainerSkillpack 不符")
	}
	if got := FindContainerMemberDir(container, "alpha-name"); got != filepath.Join(container, "skills", "alpha") {
		t.Fatalf("find by frontmatter=%q", got)
	}
	if got := FindContainerMemberDir(container, "alpha"); got != filepath.Join(container, "skills", "alpha") {
		t.Fatalf("find by dir=%q", got)
	}
	if got := FindContainerMemberDir(container, "none"); got != "" {
		t.Fatalf("find missing=%q", got)
	}
	if got := FindContainerMemberDir(container, ""); got != "" {
		t.Fatalf("find empty=%q", got)
	}
	if got := ContainerPackDescription(container); got != "Pack root desc" {
		t.Fatalf("description=%q", got)
	}
	if got := ContainerPackDescription(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("missing description=%q", got)
	}
	if got := ReadContainerPackBody(container); !strings.Contains(got, "body pack") {
		t.Fatalf("body=%q", got)
	}
	if got := ReadContainerPackBody(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("missing body=%q", got)
	}
	members := ContainerPackMembers(container, func(name string) bool { return name == "alpha-name" || name == "alpha" })
	if len(members) != 3 {
		t.Fatalf("members=%v", members)
	}
	// alpha 正常 + beta 备份（uninstalled/restorable）
	var alpha, beta map[string]any
	for _, m := range members {
		switch m["name"] {
		case "alpha-name":
			alpha = m
		case "beta":
			beta = m
		}
	}
	if alpha == nil || alpha["display_name"] != "展示 A" || alpha["blocking_reason"] != nil {
		t.Fatalf("alpha=%v", alpha)
	}
	if beta == nil || beta["blocking_reason"] != "uninstalled" || beta["restorable"] != true || beta["display_name"] != "展示 B" {
		t.Fatalf("beta=%v", beta)
	}
	// 重新引用已存在成员名时不重复出现
	writeFile(t, filepath.Join(container, "skills", "_member_backup", "alpha", "SKILL.md"),
		"---\nname: alpha-name\ndescription: dup\n---\n")
	full := ContainerPackMembers(container, func(string) bool { return false })
	if len(full) != 3 {
		t.Fatalf("known-name 备份不应重复计入: %v", full)
	}
	for _, m := range full {
		if m["name"] == "alpha-name" && m["available"] == true && m["blocking_reason"] != "disabled" {
			t.Fatalf("disabled alpha=%v", m)
		}
	}
}

// TestSummarizeMemberDirAndUnavailable 成员摘要失败分支/不可用包扫描分支。
func TestSummarizeMemberDirAndUnavailable(t *testing.T) {
	root := t.TempDir()
	invalidNoSkill := filepath.Join(root, "no-md")
	if err := os.MkdirAll(invalidNoSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := SummarizeMemberDir(invalidNoSkill, true); got["blocking_reason"] != "invalid" {
		t.Fatalf("missing md=%v", got)
	}
	missingFields := filepath.Join(root, "missing-fields")
	writeFile(t, filepath.Join(missingFields, "SKILL.md"), "---\nname: x\n---\n")
	if got := SummarizeMemberDir(missingFields, true); got["blocking_reason"] != "invalid" {
		t.Fatalf("missing desc=%v", got)
	}
	badKind := filepath.Join(root, "bad-kind")
	writeFile(t, filepath.Join(badKind, "SKILL.md"), "---\nname: x\ndescription: d\nkind: swarm-skill\n---\n")
	if got := SummarizeMemberDir(badKind, true); got["blocking_reason"] != "invalid" {
		t.Fatalf("bad kind=%v", got)
	}
	packKind := filepath.Join(root, "pack-kind")
	writeFile(t, filepath.Join(packKind, "SKILL.md"), "---\nname: pack-kind\ndescription: d\nkind: skillpack\ndisplay_name: 展示\n---\n")
	got := SummarizeMemberDir(packKind, false)
	if got["available"] != true || got["blocking_reason"] != "disabled" || got["display_name"] != "展示" {
		t.Fatalf("pack kind disabled=%v", got)
	}
	// yaml 非字符串键（map[any]any 归一）
	nonStringKey := filepath.Join(root, "non-string-key")
	writeFile(t, filepath.Join(nonStringKey, "SKILL.md"), "---\nname: y\ndescription: d\n1: v\n---\n")
	if got := SummarizeMemberDir(nonStringKey, true); got["available"] != true {
		t.Fatalf("non-string key=%v", got)
	}

	// UnavailableSkillpacks：标准禁用/非法 + 容器禁用/成员阻塞 + 跳过隐藏项
	skillsRoot := filepath.Join(root, "skills")
	writeFile(t, filepath.Join(skillsRoot, "disabled-pack", "SKILL.md"), strings.Replace(validPackMd, "name: demo-pack", "name: disabled-pack", 1))
	for _, name := range []string{"skill-a", "skill-b"} {
		writeFile(t, filepath.Join(skillsRoot, name, "SKILL.md"), "---\nname: "+name+"\ndescription: d\n---\n")
	}
	writeFile(t, filepath.Join(skillsRoot, "bad-pack", "SKILL.md"), "---\nkind: skillpack\nname: bad-pack\ndescription: ''\nskills: [a,b]\n---\n")
	writeFile(t, filepath.Join(skillsRoot, "_hidden", "SKILL.md"), validPackMd)
	writeFile(t, filepath.Join(skillsRoot, "plain", "SKILL.md"), "---\nname: plain\ndescription: d\n---\n")
	writeFile(t, filepath.Join(skillsRoot, "cont-disabled", "skills", "m1", "SKILL.md"), "---\nname: m1\ndescription: d\n---\n")
	writeFile(t, filepath.Join(skillsRoot, "cont-blocked", "skills", "m1", "SKILL.md"), "---\nname: m1\n---\n")
	unavailable := UnavailableSkillpacks(skillsRoot, func(name string) bool {
		return name != "disabled-pack" && name != "cont-disabled"
	})
	joined := strings.Join(unavailable, ",")
	for _, want := range []string{"bad-pack", "cont-blocked", "disabled-pack"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("unavailable=%v 缺 %s", unavailable, want)
		}
	}
	if strings.Contains(joined, "plain") || strings.Contains(joined, "_hidden") {
		t.Fatalf("unavailable 不应含 plain/hidden: %v", unavailable)
	}
	// 禁用标准包/容器包进入 unavailable
	unavailable2 := UnavailableSkillpacks(skillsRoot, func(name string) bool {
		return name != "disabled-pack" && name != "cont-disabled" && name != "cont-blocked"
	})
	if strings.Join(unavailable2, ",") != "bad-pack,cont-blocked,cont-disabled,disabled-pack" {
		t.Fatalf("unavailable2=%v", unavailable2)
	}
	// 全部启用且成员有效：仅非法标准包与无效成员容器包不可用
	unavailable3 := UnavailableSkillpacks(skillsRoot, func(string) bool { return true })
	if strings.Join(unavailable3, ",") != "bad-pack,cont-blocked" {
		t.Fatalf("unavailable3=%v", unavailable3)
	}
	if got := UnavailableSkillpacks(filepath.Join(root, "missing"), nil); len(got) != 0 {
		t.Fatalf("missing dir unavailable=%v", got)
	}
}

// TestScanAndParseHelpers 扫描/解析/核心校验工具边界。
func TestScanAndParseHelpers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "file.txt"), "x")
	writeFile(t, filepath.Join(root, "_skip", "SKILL.md"), validPackMd)
	writeFile(t, filepath.Join(root, ".dot", "SKILL.md"), validPackMd)
	writeFile(t, filepath.Join(root, "no-skill-md", "readme.txt"), "x")
	writeFile(t, filepath.Join(root, "broken", "SKILL.md"), "---\nkind: skillpack\n---\n")
	writeFile(t, filepath.Join(root, "ok", "SKILL.md"), strings.Replace(validPackMd, "name: demo-pack", "name: ok", 1))
	packs := ScanSkillpacks(root)
	if len(packs) != 1 || packs[0].Name != "ok" {
		t.Fatalf("scan=%v", packs)
	}
	if got := ScanSkillpacks(filepath.Join(root, "missing")); len(got) != 0 {
		t.Fatalf("missing scan=%v", got)
	}
	if got := ReferencingSkillpacks(filepath.Join(root, "missing"), "skill-a"); len(got) != 0 {
		t.Fatalf("missing referencing=%v", got)
	}
	if got := ReferencingSkillpacks(root, ""); len(got) != 0 {
		t.Fatalf("empty referencing=%v", got)
	}
	if got := ReadSkillpackSection("", "x"); got != "" {
		t.Fatalf("empty section=%q", got)
	}
	if got := ReadSkillpackSection(filepath.Join(root, "no-skill-md"), "x"); got != "" {
		t.Fatalf("no skill md section=%q", got)
	}
	// 无 frontmatter 文档读取时回退整篇作为 body；无目标章节返回空
	writeFile(t, filepath.Join(root, "plain-md", "SKILL.md"), "## Other\nx\n")
	if got := ReadSkillpackSection(filepath.Join(root, "plain-md"), "Missing"); got != "" {
		t.Fatalf("missing section=%q", got)
	}
	// 非法 UTF-8 文档
	invalidUTF8 := filepath.Join(root, "bad-utf8", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(invalidUTF8), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalidUTF8, []byte{0xff, 0xfe}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSkillDocument(invalidUTF8); err == nil {
		t.Fatal("非法 UTF-8 应报错")
	}
	// 缺 frontmatter / 非对象 frontmatter / YAML 语法错误
	for name, content := range map[string]string{
		"no-fm":    "# title\n",
		"list-fm":  "---\n- a\n---\n",
		"bad-yaml": "---\n: :\n---\n",
	} {
		dir := filepath.Join(root, name)
		writeFile(t, filepath.Join(dir, "SKILL.md"), content)
		if _, _, err := readSkillDocument(filepath.Join(dir, "SKILL.md")); err == nil {
			t.Fatalf("%s 应解析失败", name)
		}
	}
	if _, _, err := readSkillDocument(filepath.Join(root, "missing-md", "SKILL.md")); err == nil {
		t.Fatal("缺文件应失败")
	}
	if _, ok := normalizeStringMap([]any{1}); ok {
		t.Fatal("切片不应归一为 map")
	}
	if m := parseYAMLMap("- not-map"); m != nil {
		t.Fatalf("parseYAMLMap 非对象=%v", m)
	}
	if m := parseYAMLMap(": :"); m != nil {
		t.Fatalf("parseYAMLMap 坏 YAML=%v", m)
	}
	if m := parseYAMLMap("a: 1\n"); m["a"] != 1 {
		t.Fatalf("parseYAMLMap=%v", m)
	}
	if got := anyToString(nil); got != "" {
		t.Fatalf("anyToString nil=%q", got)
	}
	if got := anyToString("x"); got != "x" {
		t.Fatalf("anyToString string=%q", got)
	}
	if got := anyToString(3); got != "3" {
		t.Fatalf("anyToString int=%q", got)
	}
	for _, value := range []string{`C:\x`, `c:/x`, `\\server\share`} {
		if !isWindowsAbsPath(value) {
			t.Fatalf("应识别 Windows 绝对路径: %q", value)
		}
	}
	for _, value := range []string{"plain", "C:", "1:/x", "/unix"} {
		if isWindowsAbsPath(value) {
			t.Fatalf("不应识别为 Windows 绝对路径: %q", value)
		}
	}
}

// TestProjectSkillpack_JSON兼容 验证结构体序列化字段与 Python dict 契约一致。
func TestProjectSkillpack_JSON兼容(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "demo-pack", "SKILL.md"), validPackMd)
	for _, name := range []string{"skill-a", "skill-b"} {
		writeFile(t, filepath.Join(root, name, "SKILL.md"), "---\nname: "+name+"\ndescription: d\n---\n")
	}
	def, err := LoadSkillpack(filepath.Join(root, "demo-pack"), "demo-pack")
	if err != nil {
		t.Fatal(err)
	}
	status := ComputeSkillpackStatus(def, root, func(name string) bool { return name != "skill-b" })
	full := ProjectSkillpack(def, status, true)
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{
		"skill_type":        "skillpack",
		"member_count":      float64(2),
		"requested_enabled": true,
		"enabled":           false,
		"config":            map[string]any{"enabled": true},
		"blocked_members": []any{
			map[string]any{"name": "skill-b", "reason": "disabled"},
		},
		"skillpack": map[string]any{
			"workflow_graph": def.WorkflowGraph,
			"members":        status.Members,
		},
	}
	legacyData, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(legacyData, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projection JSON mismatch:\n got=%v\nwant=%v", got, want)
	}
	// include_members=false 不得序列化 skillpack 字段
	data, err = json.Marshal(ProjectSkillpack(def, status, false))
	if err != nil {
		t.Fatal(err)
	}
	got = map[string]any{}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["skillpack"]; exists {
		t.Fatalf("include_members=false 不应含 skillpack: %v", got)
	}
}
