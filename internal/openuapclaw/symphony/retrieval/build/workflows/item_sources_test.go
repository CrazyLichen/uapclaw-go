package workflows

import (
	"archive/zip"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeZip 造测试 zip（含可选 __MACOSX 噪声）。
func makeZip(t *testing.T, path string, entries map[string]string) {
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		fw, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(entries[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// makeSkillRoot 造 SKILL.md 目录根。
func makeSkillRoot(t *testing.T, dir string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: X\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLoadPreScannedItems 空回退与解析
func TestLoadPreScannedItems(t *testing.T) {
	scanned, paths, err := LoadPreScannedItems("", []string{"/tmp/a"})
	if err != nil {
		t.Fatal(err)
	}
	if scanned != nil || len(paths) != 1 {
		t.Fatalf("空回退漂移: %v %v", scanned, paths)
	}
	jsonl := filepath.Join(t.TempDir(), "items.jsonl")
	// 条目须 contentExtendParam 包装形态（对齐 parse_jsonl_scanned_items）
	line := `{"contentExtendParam":{"skillId":"s1","skillName":"S1","skillPath":"/x"}}` + "\n"
	if err := os.WriteFile(jsonl, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	scanned, manifest, err := LoadPreScannedItems(jsonl, nil)
	if err != nil {
		t.Fatal(err)
	}
	if scanned["s1"] == nil || scanned["s1"]["name"] != "S1" {
		t.Fatalf("解析漂移: %v", scanned)
	}
	_ = manifest
}

// TestResolveItemPathsOrError 校验链
func TestResolveItemPathsOrError(t *testing.T) {
	paths, err := ResolveItemPathsOrError([]string{"  /x  ", ""}, "", "build")
	if err != nil || len(paths) != 1 || paths[0] != "/x" {
		t.Fatalf("归一漂移: %v %v", paths, err)
	}
	paths, err = ResolveItemPathsOrError(nil, "/tmp/items.jsonl", "build")
	if err != nil || len(paths) != 0 {
		t.Fatalf("jsonl 空表漂移: %v %v", paths, err)
	}
	_, err = ResolveItemPathsOrError(nil, "", "build")
	if err == nil || !strings.Contains(err.Error(), "IndexBuilder.build") {
		t.Fatalf("报错漂移: %v", err)
	}
}

// TestMaterializeExistingIndexDir 本地绝对化
func TestMaterializeExistingIndexDir(t *testing.T) {
	got, err := MaterializeExistingIndexDir("relative/dir", "ns")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("应绝对化: %s", got)
	}
}

// TestResolveMaterializedItemPaths 本地目录与 zip
func TestResolveMaterializedItemPaths(t *testing.T) {
	// 本地 SKILL.md 目录
	localDir := t.TempDir()
	makeSkillRoot(t, localDir)
	workDir := t.TempDir()
	resolved, err := ResolveMaterializedItemPaths([]string{localDir}, workDir, "skill")
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || resolved[0].SourceType != "local_dir" {
		t.Fatalf("本地目录漂移: %+v", resolved)
	}
	if resolved[0].MaterializedDir != localDir {
		t.Fatalf("直根应为原目录: %s", resolved[0].MaterializedDir)
	}

	// zip 直根
	zipPath := filepath.Join(t.TempDir(), "items.zip")
	makeZip(t, zipPath, map[string]string{"SKILL.md": "---\nname: X\n---\n"})
	resolved, err = ResolveMaterializedItemPaths([]string{zipPath}, t.TempDir(), "skill")
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || resolved[0].SourceType != "local_zip" {
		t.Fatalf("zip 漂移: %+v", resolved)
	}

	// zip 单子目录嵌套
	zip2 := filepath.Join(t.TempDir(), "nested.zip")
	makeZip(t, zip2, map[string]string{"wrapper/SKILL.md": "---\nname: Y\n---\n"})
	resolved, err = ResolveMaterializedItemPaths([]string{zip2}, t.TempDir(), "skill")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(resolved[0].MaterializedDir, "wrapper") {
		t.Fatalf("嵌套根漂移: %s", resolved[0].MaterializedDir)
	}

	// 多根报错
	zip3 := filepath.Join(t.TempDir(), "multi.zip")
	makeZip(t, zip3, map[string]string{
		"a/SKILL.md": "---\nname: A\n---\n",
		"b/SKILL.md": "---\nname: B\n---\n",
	})
	_, err = ResolveMaterializedItemPaths([]string{zip3}, t.TempDir(), "skill")
	if err == nil || !strings.Contains(err.Error(), "multiple item roots") {
		t.Fatalf("多根报错漂移: %v", err)
	}

	// 目录名去重
	zip4 := filepath.Join(t.TempDir(), "dup.zip")
	makeZip(t, zip4, map[string]string{"dup/SKILL.md": "---\nname: D\n---\n"})
	_, err = ResolveMaterializedItemPaths([]string{zip4, zip4}, t.TempDir(), "skill")
	if err == nil || !strings.Contains(err.Error(), "Duplicate skill directory name") {
		t.Fatalf("去重漂移: %v", err)
	}

	// 不存在路径报错
	_, err = ResolveMaterializedItemPaths([]string{"/nonexistent/path/xyz"}, workDir, "skill")
	if err == nil || !strings.Contains(err.Error(), "Item path not found") {
		t.Fatalf("缺失报错漂移: %v", err)
	}
	// 非法形态报错
	plainFile := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(plainFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ResolveMaterializedItemPaths([]string{plainFile}, workDir, "skill")
	if err == nil || !strings.Contains(err.Error(), "Unsupported item path") {
		t.Fatalf("非法形态报错漂移: %v", err)
	}
}

// TestSafeExtractZip 越界拦截
func TestSafeExtractZip(t *testing.T) {
	evil := filepath.Join(t.TempDir(), "evil.zip")
	f, _ := os.Create(evil)
	w := zip.NewWriter(f)
	h := &zip.FileHeader{Name: "../escape.txt", Method: zip.Deflate}
	fw, _ := w.CreateHeader(h)
	fw.Write([]byte("x"))
	w.Close()
	f.Close()
	target := t.TempDir()
	err := SafeExtractZip(evil, target)
	if err == nil || !strings.Contains(err.Error(), "Unsafe zip member path") {
		t.Fatalf("越界拦截漂移: %v", err)
	}
}

// TestNormalizeManifestItemPath passthrough 与本地化
func TestNormalizeManifestItemPath(t *testing.T) {
	if got := NormalizeManifestItemPath("s3://bucket/items.zip"); got != "s3://bucket/items.zip" {
		t.Fatalf("passthrough 漂移: %s", got)
	}
	got := NormalizeManifestItemPath("relative/dir")
	if !filepath.IsAbs(got) {
		t.Fatalf("应绝对化: %s", got)
	}
}

// TestValidateItemDir 校验
func TestValidateItemDir(t *testing.T) {
	scannerClass, err := scanners.GetScannerClass("skill")
	if err != nil {
		t.Fatal(err)
	}
	valid := t.TempDir()
	makeSkillRoot(t, valid)
	got, err := ValidateItemDir(valid, scannerClass)
	if err != nil || got != valid {
		t.Fatalf("有效目录漂移: %s %v", got, err)
	}
	_, err = ValidateItemDir(t.TempDir(), scannerClass)
	if err == nil || !strings.Contains(err.Error(), "valid skill root") {
		t.Fatalf("无效目录报错漂移: %v", err)
	}
}

// TestMaterializeItemDirsForScan 临时目录生命周期
func TestMaterializeItemDirsForScan(t *testing.T) {
	localDir := t.TempDir()
	makeSkillRoot(t, localDir)
	tmp, resolved, err := MaterializeItemDirsForScan([]string{localDir}, "skill")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	if len(resolved) != 1 || resolved[0].SourceType != "local_dir" {
		t.Fatalf("物化漂移: %+v", resolved)
	}
	// 失败清理
	_, _, err = MaterializeItemDirsForScan([]string{"/nonexistent/xyz"}, "skill")
	if err == nil {
		t.Fatal("失败应报错")
	}
}
