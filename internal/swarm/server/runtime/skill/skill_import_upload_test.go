package skill

// skills.import_upload 单测：浏览器上传 zip 导入。
// 对齐 Python: test_skills_import_upload_and_knowledge.py 核心断言。

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// buildSkillZipBytes 打包单个技能目录（含 SKILL.md）为 zip 字节。
func buildSkillZipBytes(t *testing.T, skillName string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	md := "---\nname: " + skillName + "\ndescription: demo skill\n---\n# " + skillName
	f, err := w.Create(skillName + "/SKILL.md")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := f.Write([]byte(md)); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func writeSkillZip(t *testing.T, dir, filename, skillName string) string {
	t.Helper()
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, buildSkillZipBytes(t, skillName), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	return path
}

func TestSkillsImportUpload_导入zip成功(t *testing.T) {
	tmpDir := t.TempDir()
	sm := NewSkillManager(tmpDir)
	zipPath := writeSkillZip(t, tmpDir, "demo.zip", "demo-skill")
	result, err := sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": zipPath, "overwrite": false})
	if err != nil {
		t.Fatalf("err=%v result=%v", err, result)
	}
	if result["success"] != true {
		t.Fatalf("result=%v", result)
	}
	skill := result["skill"].(map[string]any)
	if skill["name"] != "demo-skill" {
		t.Fatalf("skill=%v", skill)
	}
	if !dirExists(filepath.Join(sm.skillsDir, "demo-skill")) {
		t.Fatal("skill dir not installed")
	}
}

func TestSkillsImportUpload_仅接受zip(t *testing.T) {
	tmpDir := t.TempDir()
	sm := NewSkillManager(tmpDir)
	for _, name := range []string{"x.skill", "x.skill.zip", "x.tar.gz"} {
		path := filepath.Join(tmpDir, name)
		if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		result, _ := sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": path})
		if result["success"] != false || result["code"] != skillErrInvalidPkg {
			t.Fatalf("name=%s result=%v", name, result)
		}
	}
}

func TestSkillsImportUpload_同名冲突(t *testing.T) {
	tmpDir := t.TempDir()
	sm := NewSkillManager(tmpDir)
	zipPath := writeSkillZip(t, tmpDir, "demo.zip", "demo-skill")
	if _, err := sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": zipPath, "overwrite": false}); err != nil {
		t.Fatal(err)
	}
	result, _ := sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": zipPath, "overwrite": false})
	if result["success"] != false || result["code"] != skillErrAlreadyExists {
		t.Fatalf("result=%v", result)
	}
	// overwrite=true 覆盖成功
	result, _ = sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": zipPath, "overwrite": true})
	if result["success"] != true {
		t.Fatalf("overwrite result=%v", result)
	}
}

func TestSkillsImportUpload_路径缺失或不存在(t *testing.T) {
	sm := NewSkillManager(t.TempDir())
	result, _ := sm.HandleSkillsImportUpload(context.TODO(), map[string]any{})
	if result["code"] != skillErrInvalidPkg {
		t.Fatalf("empty path result=%v", result)
	}
	result, _ = sm.HandleSkillsImportUpload(context.TODO(), map[string]any{"path": "/no/such/file.zip"})
	if result["code"] != skillErrInvalidPkg {
		t.Fatalf("missing path result=%v", result)
	}
}

func TestParseSkillOverwrite(t *testing.T) {
	cases := map[any]bool{
		true: true, false: false, "true": true, "1": true, "yes": true, "on": true,
		"false": false, "": false, nil: false, 42: false,
	}
	for in, want := range cases {
		if got := parseSkillOverwrite(in); got != want {
			t.Fatalf("in=%v got=%v want=%v", in, got, want)
		}
	}
}
