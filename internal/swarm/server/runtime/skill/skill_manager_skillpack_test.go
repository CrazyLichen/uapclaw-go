package skill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillPackFixture(t *testing.T, skillsDir string) {
	t.Helper()
	writeArchiveFile(t, filepath.Join(skillsDir, "skill-a", "SKILL.md"), "---\nname: skill-a\ndescription: A\n---\n# skill-a\n")
	writeArchiveFile(t, filepath.Join(skillsDir, "skill-b", "SKILL.md"), "---\nname: skill-b\ndescription: B\n---\n# skill-b\n")
	body := "---\nname: demo-pack\nkind: skillpack\ndescription: Demo pack\nskills:\n  - skill-a\n  - skill-b\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\n1. run skill-a\n## Failure handling\nx\n## Final output\nx\n"
	writeArchiveFile(t, filepath.Join(skillsDir, "demo-pack", "SKILL.md"), body)
}

func writeArchiveVersionFixture(t *testing.T, skillDir, version, oldBody, newBody string) {
	t.Helper()
	storage := "ver-old000000001"
	oldRoot := filepath.Join(skillDir, ".archive", "versions", "content", storage)
	writeArchiveFile(t, filepath.Join(oldRoot, "SKILL.md"), "---\nname: skill-a\ndescription: A\n---\n# "+oldBody+"\n")
	writeArchiveFile(t, filepath.Join(skillDir, "SKILL.md"), "---\nname: skill-a\ndescription: A\n---\n# "+newBody+"\n")
	idx := map[string]any{
		"schema_version": 2, "current_version": version, "installed_asset_id": "asset-a",
		"versions": []any{map[string]any{"version": version, "storage_id": storage, "source": "skillhub", "checksum_sha256": "", "created_at": "2026-12-27T00:00:00Z", "updated_at": "2026-12-27T00:00:00Z"}},
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	writeArchiveFile(t, filepath.Join(skillDir, ".archive", "versions", "index.json"), string(raw))
}

func TestSkillManager_SkillpackListGetVersion(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	skills := sm.SkillsDir()
	writeSkillPackFixture(t, skills)
	writeArchiveVersionFixture(t, filepath.Join(skills, "skill-a"), "1.0.0", "old body", "new body")
	list, err := sm.HandleSkillsList(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list["skills"].([]map[string]any) {
		if item["name"] == "demo-pack" {
			found = true
			if item["skill_type"] != "skillpack" || item["member_count"] != 2 {
				t.Fatalf("pack=%+v", item)
			}
		}
		if item["name"] == "skill-a" && item["version"] != "1.0.0" {
			t.Fatalf("version=%v", item["version"])
		}
	}
	if !found {
		t.Fatal("未列出 SkillPack")
	}
	detail, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "demo-pack"})
	if err != nil {
		t.Fatal(err)
	}
	if detail["skill_type"] != "skillpack" || detail["skillpack"] == nil {
		t.Fatalf("detail=%+v", detail)
	}
	old, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "skill-a", "version": "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toString(old["content"]), "old body") {
		t.Fatalf("旧版本 content=%v", old["content"])
	}
	if _, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "skill-a", "version": "  "}); err == nil {
		t.Fatal("空 version 应报错")
	}
	if _, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "missing"}); err == nil {
		t.Fatal("不存在应报错")
	}
}

func TestSkillManager_ContainerPackListGetAndDisabled(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	skills := sm.SkillsDir()
	pack := filepath.Join(skills, "zip-pack")
	writeArchiveFile(t, filepath.Join(pack, "skills", "alpha", "SKILL.md"), "---\nname: alpha\ndescription: A\n---\n# alpha\n")
	writeArchiveFile(t, filepath.Join(pack, "skills", "beta", "SKILL.md"), "---\nname: beta\ndescription: B\n---\n# beta\n")
	writeArchiveFile(t, filepath.Join(pack, "skills", "inner", "SKILL.md"), "---\nname: inner\nkind: skillpack\ndescription: 内层包\n---\n# inner\n")
	list, err := sm.HandleSkillsList(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list["skills"].([]map[string]any) {
		if item["name"] == "zip-pack" {
			found = true
			if item["skill_type"] != "skillpack" || item["description"] != "内层包" {
				t.Fatalf("container=%+v", item)
			}
		}
	}
	if !found {
		t.Fatal("未列出容器包")
	}
	detail, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "zip-pack"})
	if err != nil {
		t.Fatal(err)
	}
	if detail["skill_type"] != "skillpack" || detail["skillpack"] == nil {
		t.Fatalf("container detail=%+v", detail)
	}
	if detail["content"] == nil || !strings.Contains(toString(detail["content"]), "inner") {
		t.Fatalf("container content=%v", detail["content"])
	}
	member, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if member["name"] != "alpha" {
		t.Fatalf("member=%+v", member)
	}
	if got := sm.ListDisabledSkills(); len(got) != 0 {
		t.Fatalf("容器成员均可用时不应禁用: %v", got)
	}
}

func writePackSource(t *testing.T, name string, members ...string) string {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, name)
	for _, m := range members {
		writeArchiveFile(t, filepath.Join(src, m, "SKILL.md"), "---\nname: "+m+"\ndescription: "+m+"\n---\n# "+m+"\n")
	}
	var bullets strings.Builder
	for _, m := range members {
		bullets.WriteString("  - " + m + "\n")
	}
	body := "---\nname: " + name + "\nkind: skillpack\ndescription: source pack\nskills:\n" + bullets.String() + "---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\n1. step\n## Failure handling\nx\n## Final output\nx\n"
	writeArchiveFile(t, filepath.Join(src, "SKILL.md"), body)
	return src
}

func TestSkillManager_PackMemberRestoreAndBlockedToggle(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	skills := sm.SkillsDir()
	writeSkillPackFixture(t, skills)
	dry, err := sm.HandleSkillsToggle(context.Background(), map[string]any{"name": "skill-a", "enabled": false, "dry_run": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry["parent_skillpacks"].([]string)) == 0 {
		t.Fatalf("dry_run=%+v", dry)
	}
	// dry_run 不落状态
	if !sm.GetSkillEnabled("skill-a") {
		t.Fatal("dry_run 不应修改状态")
	}
	un, err := sm.HandleSkillsUninstall(context.Background(), map[string]any{"name": "skill-a"})
	if err != nil {
		t.Fatal(err)
	}
	if un["restorable"] != true {
		t.Fatalf("uninstall=%+v", un)
	}
	blocked, err := sm.HandleSkillsToggle(context.Background(), map[string]any{"name": "demo-pack", "enabled": true})
	if err != nil {
		t.Fatal(err)
	}
	if blocked["success"] == true {
		t.Fatalf("阻塞包不应允许启用: %+v", blocked)
	}
	if !strings.Contains(toString(blocked["detail"]), "未安装的技能") {
		t.Fatalf("blocked detail=%v", blocked["detail"])
	}
	restored, err := sm.HandleSkillsPackMemberInstall(context.Background(), map[string]any{"pack": "demo-pack", "name": "skill-a"})
	if err != nil {
		t.Fatal(err)
	}
	if restored["success"] != true {
		t.Fatalf("restore=%+v", restored)
	}
	got, err := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "demo-pack"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["blocked_members"].([]map[string]any)) != 0 {
		t.Fatalf("恢复后仍有阻塞: %+v", got["blocked_members"])
	}
	// 禁用成员并投影
	toggled, err := sm.HandleSkillsToggle(context.Background(), map[string]any{"name": "skill-b", "enabled": false})
	if err != nil {
		t.Fatal(err)
	}
	if toggled["success"] != true {
		t.Fatalf("toggle member=%+v", toggled)
	}
	disabledPack, _ := sm.HandleSkillsGet(context.Background(), map[string]any{"name": "demo-pack"})
	if len(disabledPack["blocked_members"].([]map[string]any)) != 1 {
		t.Fatalf("disabled member should block pack: %+v", disabledPack["blocked_members"])
	}
	blockedEnabled, _ := sm.HandleSkillsToggle(context.Background(), map[string]any{"name": "demo-pack", "enabled": true})
	if !strings.Contains(toString(blockedEnabled["detail"]), "已禁用的技能") {
		t.Fatalf("disabled block detail=%v", blockedEnabled["detail"])
	}
	// 剩余错误分支
	if _, err := sm.HandleSkillsPackMemberInstall(context.Background(), map[string]any{"pack": "demo-pack"}); err != nil {
		t.Fatal(err)
	}
	bad, _ := sm.HandleSkillsPackMemberInstall(context.Background(), map[string]any{"pack": "demo-pack", "name": "nope"})
	if bad["success"] != false {
		t.Fatalf("bad restore=%+v", bad)
	}
	noPack, _ := sm.HandleSkillsPackMemberInstall(context.Background(), map[string]any{"pack": "nope", "name": "x"})
	if noPack["success"] != false {
		t.Fatalf("noPack=%+v", noPack)
	}
	// 演进守卫
	if _, err := sm.HandleSkillsEvolutionStatus(context.Background(), map[string]any{"name": "demo-pack"}); err == nil {
		t.Fatal("SkillPack 演进应拒绝")
	}
	// 容器包 blocker
	zipPack := filepath.Join(skills, "zip-pack")
	writeArchiveFile(t, filepath.Join(zipPack, "skills", "alpha", "SKILL.md"), "---\nname: alpha\ndescription: A\n---\n# alpha\n")
	writeArchiveFile(t, filepath.Join(zipPack, "skills", "beta", "SKILL.md"), "---\nname: beta\ndescription: B\n---\n# beta\n")
	sm.SetSkillEnabled("alpha", false)
	if detail := sm.skillpackEnableBlockedDetail(zipPack, false, "zip-pack"); detail == "" {
		t.Fatal("容器包禁用成员应返回阻塞详情")
	}
	// 成员备份恢复对容器包
	sm2 := NewSkillManager(t.TempDir())
	skills2 := sm2.SkillsDir()
	cpack := filepath.Join(skills2, "cpack")
	writeArchiveFile(t, filepath.Join(cpack, "skills", "m1", "SKILL.md"), "---\nname: m1\ndescription: M1\n---\n# m1\n")
	writeArchiveFile(t, filepath.Join(cpack, "skills", "m2", "SKILL.md"), "---\nname: m2\ndescription: M2\n---\n# m2\n")
	writeArchiveFile(t, filepath.Join(cpack, "SKILL.md"), "should not be counted")
	_ = os.Remove(filepath.Join(cpack, "SKILL.md"))
	un2, _ := sm2.HandleSkillsUninstall(context.Background(), map[string]any{"name": "m1"})
	if un2["restorable"] != true {
		t.Fatalf("container uninstall should backup: %+v", un2)
	}
	restored2, _ := sm2.HandleSkillsPackMemberInstall(context.Background(), map[string]any{"pack": "cpack", "name": "m1"})
	if restored2["success"] != true {
		t.Fatalf("container restore=%+v", restored2)
	}
}

func TestInstallRecoverSymphonySkillAndFilesVersionsHandlers(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	writeArchiveFile(t, filepath.Join(sm.SkillsDir(), "skill-x", "SKILL.md"), "---\nname: skill-x\ndescription: X\n---\n# skill-x\n")
	writeArchiveFile(t, filepath.Join(sm.SkillsDir(), "skill-y", "SKILL.md"), "---\nname: skill-y\ndescription: Y\n---\n# skill-y\n")
	src := writePackSource(t, "symphony-pack", "skill-x", "skill-y")
	root := t.TempDir()
	moved := filepath.Join(root, "packages", "pkg-1", "skill")
	if err := copySkillTree(src, moved, true); err != nil {
		t.Fatal(err)
	}
	result, err := sm.InstallSymphonySkillArtifact(moved, root, "pkg-1", "integrity-1")
	if err != nil || result["success"] != true {
		t.Fatalf("install=%v err=%v", result, err)
	}
	if rec, err := sm.RecoverSymphonySkillInstall(moved, "pkg-1", "integrity-1"); err != nil || rec == nil || rec["recovered"] != true {
		t.Fatalf("recover=%v err=%v", rec, err)
	}
	files, err := sm.HandleSkillsFilesList(context.Background(), map[string]any{"name": "symphony-pack"})
	if err != nil || len(files["files"].([]map[string]any)) == 0 {
		t.Fatalf("files=%v err=%v", files, err)
	}
	if _, err := sm.HandleSkillsFilesGet(context.Background(), map[string]any{"name": "symphony-pack", "path": "SKILL.md"}); err != nil {
		t.Fatalf("file get err=%v", err)
	}
	if _, err := sm.HandleSkillsFilesList(context.Background(), map[string]any{"name": "symphony-pack", "version": "1"}); err == nil {
		t.Fatal("files.list 应拒 version 参数")
	}
	if _, err := sm.HandleSkillsFilesGet(context.Background(), map[string]any{"name": "symphony-pack", "path": "SKILL.md", "version": "1"}); err == nil {
		t.Fatal("files.get 应拒 version 参数")
	}
	if _, err := sm.HandleSkillsFilesGet(context.Background(), map[string]any{"name": "symphony-pack", "path": "../x"}); err == nil {
		t.Fatal("非法路径应报错")
	}
	if _, err := sm.HandleSkillsFilesList(context.Background(), map[string]any{}); err == nil {
		t.Fatal("缺 name 应报错")
	}
	if _, err := sm.HandleSkillsFilesGet(context.Background(), map[string]any{"name": "symphony-pack"}); err == nil {
		t.Fatal("缺 path 应报错")
	}
	versions, err := sm.HandleSkillsVersionsList(context.Background(), map[string]any{"name": "symphony-pack"})
	if err != nil || versions["success"] != true {
		t.Fatalf("versions=%v err=%v", versions, err)
	}
	if _, err := sm.HandleSkillsVersionsList(context.Background(), map[string]any{}); err == nil {
		t.Fatal("versions 缺 name 应报错")
	}
	// InstallSymphony 错误分支
	if _, err := sm.InstallSymphonySkillArtifact(moved, root, "", "i"); err == nil {
		t.Fatal("空 package_id 应报错")
	}
	if _, err := sm.InstallSymphonySkillArtifact(filepath.Join(root, "outside"), root, "p", "i"); err == nil {
		t.Fatal("越界 artifact 应报错")
	}
	badSrc := writePackSource(t, "bad-pack", "x", "y")
	writeArchiveFile(t, filepath.Join(badSrc, "SKILL.md"), "---\nname: bad-pack\nkind: skillpack\ndescription: bad\nskills:\n  - x\n  - y\n---\n## When to use\nx\n")
	badDest := filepath.Join(root, "packages", "pkg-2", "skill")
	_ = copySkillTree(badSrc, badDest, true)
	if _, err := sm.InstallSymphonySkillArtifact(badDest, root, "pkg-2", "i"); err == nil {
		t.Fatal("无效 SkillPack 应报错")
	}
	// import_local 拒绝 SkillPack
	res, _ := sm.HandleSkillsImportLocal(context.Background(), map[string]any{"path": moved})
	if res["success"] != false || res["code"] != ErrCodeOperationUnsupported {
		t.Fatalf("import skillpack should reject: %+v", res)
	}
	// 文件下载 URL 注入分支
	SetFileDownloadInfoBuilderForTest(func(filePath, fileName, sessionID string, expiresIn int) map[string]any {
		return map[string]any{"download_url": "https://example.invalid/dl"}
	})
	writeArchiveFile(t, filepath.Join(sm.SkillsDir(), "symphony-pack", "blob.bin"), "x")
	if err := os.WriteFile(filepath.Join(sm.SkillsDir(), "symphony-pack", "blob.bin"), []byte{0xff, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	bin, err := sm.HandleSkillsFilesGet(context.Background(), map[string]any{"name": "symphony-pack", "path": "blob.bin"})
	if err != nil || bin["download_url"] == nil {
		t.Fatalf("bin=%v err=%v", bin, err)
	}
	SetFileDownloadInfoBuilderForTest(nil)
}
