package skill

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveStore_IndexChecksumAndVersions(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "demo")
	content := versionContentDir(skillDir, "ver-a1b2c3d4e5f6")
	writeArchiveFile(t, filepath.Join(content, "SKILL.md"), "---\nname: demo\n---\n# A\n")
	checksum := ComputeContentChecksum(content)
	if checksum == "" {
		t.Fatal("checksum 不应为空")
	}
	writeArchiveFile(t, filepath.Join(content, "__pycache__", "x.pyc"), "ignored")
	if got := ComputeContentChecksum(content); got != checksum {
		t.Fatalf("排除派生文件失败: %s != %s", got, checksum)
	}
	if err := WriteSkillhubFirstInstallIndex(skillDir, "1.9.0", "asset-1", "ver-a1b2c3d4e5f6", checksum); err != nil {
		t.Fatal(err)
	}
	current, err := GetCurrentVersion(skillDir)
	if err != nil || current == nil || *current != "1.9.0" {
		t.Fatalf("current=%v err=%v", current, err)
	}
	payload, err := BuildVersionsListPayload("demo", skillDir)
	if err != nil {
		t.Fatal(err)
	}
	versions := payload["versions"].([]map[string]any)
	if len(versions) != 1 || versions[0]["is_default"] != true || versions[0]["available"] != true {
		t.Fatalf("payload=%+v", payload)
	}
	resolved, err := ResolveVersionContentRoot(skillDir, "1.9.0")
	if err != nil || resolved != content {
		t.Fatalf("resolved=%q err=%v", resolved, err)
	}
	if err := TouchVersionMetadata(skillDir, "1.9.0"); err != nil {
		t.Fatal(err)
	}
	if got := GetInstalledAssetID(skillDir); got != "asset-1" {
		t.Fatalf("asset=%q", got)
	}
	if got := GetLastPublishedVersion(skillDir); got != "" {
		t.Fatalf("last=%q", got)
	}
	if err := UpdatePublishRemoteMetadata(skillDir, "remote-1", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := GetLastPublishedVersion(skillDir); got != "2.0.0" {
		t.Fatalf("last=%q", got)
	}
}

func TestArchiveStore_ErrorPathsAndSorting(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "demo")
	if index, err := ReadVersionsIndex(skillDir); err != nil || index != nil {
		t.Fatalf("无索引应 nil: %v %v", index, err)
	}
	if cur, err := GetCurrentVersion(skillDir); err != nil || cur != nil {
		t.Fatalf("无索引 current=%v err=%v", cur, err)
	}
	if payload, err := BuildVersionsListPayload("demo", skillDir); err != nil || len(payload["versions"].([]map[string]any)) != 0 {
		t.Fatalf("无索引 payload=%v err=%v", payload, err)
	}
	if _, err := ResolveVersionContentRoot(skillDir, "1.0.0"); err == nil || !strings.Contains(err.Error(), "未找到本地版本") {
		t.Fatalf("missing version err=%v", err)
	}
	if err := TouchVersionMetadata(skillDir, "1.0.0"); err == nil {
		t.Fatal("无索引 touch 应报错")
	}
	if err := WriteSkillhubFirstInstallIndex(skillDir, "", "a", "b", ""); err == nil {
		t.Fatal("参数缺失应报错")
	}
	// 损坏 JSON / 根非对象 / current 与 installed 不一致 / 缺字段
	writeArchiveFile(t, versionsIndexPath(skillDir), "{bad")
	if _, err := ReadVersionsIndex(skillDir); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	writeArchiveFile(t, versionsIndexPath(skillDir), "[]")
	if _, err := ReadVersionsIndex(skillDir); err == nil {
		t.Fatal("非对象应报错")
	}
	writeArchiveFile(t, versionsIndexPath(skillDir), `{"versions":[],"current_version":"1","installed_asset_id":null}`)
	if _, err := ReadVersionsIndex(skillDir); err == nil {
		t.Fatal("current/installed 不一致应报错")
	}
	writeArchiveFile(t, versionsIndexPath(skillDir), `{"versions":[{}],"current_version":null,"installed_asset_id":null}`)
	if _, err := ReadVersionsIndex(skillDir); err == nil {
		t.Fatal("缺字段应报错")
	}
	// 正常两条版本：排序、缺副本 available=false
	idx := map[string]any{
		"schema_version": 2, "current_version": "2.0.0", "installed_asset_id": "a",
		"versions": []any{
			map[string]any{"version": "1.0.0", "storage_id": "v1", "source": "skillhub", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"},
			map[string]any{"version": "2.0.0", "storage_id": "v2", "source": "skillhub", "created_at": "2026-02-01T00:00:00Z", "updated_at": "2026-02-01T00:00:00Z"},
		},
	}
	if err := WriteVersionsIndex(skillDir, idx); err != nil {
		t.Fatal(err)
	}
	writeArchiveFile(t, filepath.Join(versionContentDir(skillDir, "v2"), "README.md"), "x")
	payload, err := BuildVersionsListPayload("demo", skillDir)
	if err != nil {
		t.Fatal(err)
	}
	versions := payload["versions"].([]map[string]any)
	if len(versions) != 2 || versions[0]["version"] != "2.0.0" || versions[0]["is_default"] != true || versions[0]["available"] != true {
		t.Fatalf("versions=%+v", versions)
	}
	if versions[1]["available"] != false {
		t.Fatalf("缺副本应 available=false: %+v", versions[1])
	}
	// 默认版本不在 versions
	idx["current_version"] = "9.9.9"
	if err := WriteVersionsIndex(skillDir, idx); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildVersionsListPayload("demo", skillDir); err == nil {
		t.Fatal("默认版本缺失应报错")
	}
	// 路径逃逸
	idx["versions"].([]any)[1].(map[string]any)["storage_id"] = "../../evil"
	idx["current_version"] = "2.0.0"
	if err := WriteVersionsIndex(skillDir, idx); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveVersionContentRoot(skillDir, "2.0.0"); err == nil {
		t.Fatal("逃逸 storage_id 应报错")
	}
}
