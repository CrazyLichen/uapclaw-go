package fingerprint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// makeSkill 目录写 SKILL.md
func makeSkill(t *testing.T, root, name, frontmatter string, extraFiles map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\n" + frontmatter + "\n---\nbody"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	for rel, data := range extraFiles {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatalf("write asset %s: %v", rel, err)
		}
	}
	return dir
}

// newTestScanner 默认扫描器
func newTestScanner(t *testing.T, root string) *SkillFolderScanner {
	t.Helper()
	s, err := NewSkillFolderScanner(root, nil, nil, "", "")
	if err != nil {
		t.Fatalf("scanner: %v", err)
	}
	return s
}

// TestSkillFolderScanner_发现与排序 对齐确定性排序 + 隐藏目录排除
func TestSkillFolderScanner_发现与排序(t *testing.T) {
	root := t.TempDir()
	makeSkill(t, root, "beta", "name: Beta", nil)
	makeSkill(t, root, "Alpha", "name: Alpha", nil)
	makeSkill(t, root, "node_modules", "name: Skipped", nil) // 排除目录
	makeSkill(t, root, "secret_dir", "name: Skipped2", nil)  // 敏感目录名
	makeSkill(t, root, "with_cache", "name: WithCache", map[string]string{
		"data.pyc": "x", "notes.txt": "hello",
	})
	result, err := newTestScanner(t, root).Scan()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Capabilities) != 3 {
		t.Fatalf("能力数=%d（beta/Alpha/with_cache）", len(result.Capabilities))
	}
	if result.Capabilities[0].CapabilityID != "Alpha" {
		// Python 真值：hint 目录名直接作 ID，排序按 casefold
		t.Fatalf("排序[0]=%q", result.Capabilities[0].CapabilityID)
	}
	if result.Capabilities[2].CapabilityID != "with_cache" {
		t.Fatalf("排序[2]=%q", result.Capabilities[2].CapabilityID)
	}
	// 资产路径含未排除文件且不含 .pyc
	found := false
	for _, p := range result.Capabilities[2].Metadata["asset_paths"].([]any) {
		if p == "notes.txt" {
			found = true
		}
		if strings.HasSuffix(valueString(p), ".pyc") {
			t.Fatal(".pyc 应被排除")
		}
	}
	if !found {
		t.Fatal("notes.txt 应在资产里")
	}
	if result.Capabilities[2].Metadata["content_hash_algorithm"] != "sha256-safe-assets-v1" {
		t.Fatal("算法标记")
	}
	if result.Capabilities[2].ContentHash == "" {
		t.Fatal("内容哈希")
	}
	// 词汇表
	if result.IONameVocabulary == nil {
		t.Fatal("io_name_vocabulary")
	}
}

// TestSkillFolderScanner_坏技能隔离 对齐单个坏技能不中断
func TestSkillFolderScanner_坏技能隔离(t *testing.T) {
	root := t.TempDir()
	makeSkill(t, root, "good", "name: Good", nil)
	badDir := filepath.Join(root, "bad")
	_ = os.MkdirAll(badDir, 0o755)
	_ = os.WriteFile(filepath.Join(badDir, "SKILL.md"), []byte("---\nname: [unclosed"), 0o644)
	result, err := newTestScanner(t, root).Scan()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Capabilities) != 1 || result.Capabilities[0].CapabilityID != "good" {
		t.Fatalf("好技能应保留=%d", len(result.Capabilities))
	}
}

// TestSkillFolderScanner_重复ID拒绝 对齐 duplicate_capability_id
func TestSkillFolderScanner_重复ID拒绝(t *testing.T) {
	root := t.TempDir()
	makeSkill(t, root, "dupe_a", "capability_id: same", nil)
	makeSkill(t, root, "dupe_b", "capability_id: same", nil)
	result, err := newTestScanner(t, root).Scan()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Capabilities) != 0 {
		t.Fatalf("重复 ID 应全拒=%d", len(result.Capabilities))
	}
	found := false
	for _, d := range result.Diagnostics {
		if d.Code == "duplicate_capability_id" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 duplicate 诊断: %v", result.Diagnostics)
	}
}

// TestSkillFolderScanner_symlink跳过 对齐 symlink_skipped
func TestSkillFolderScanner_symlink跳过(t *testing.T) {
	root := t.TempDir()
	makeSkill(t, root, "real", "name: Real", nil)
	target := filepath.Join(root, "real")
	_ = os.Symlink(target, filepath.Join(root, "linked"))
	result, err := newTestScanner(t, root).Scan()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Capabilities) != 1 {
		t.Fatalf("symlink 目录应跳过=%d", len(result.Capabilities))
	}
	found := false
	for _, d := range result.Diagnostics {
		if d.Code == "symlink_skipped" {
			found = true
		}
	}
	if !found {
		t.Fatal("应有 symlink_skipped")
	}
}

// TestSkillFolderScanner_根校验 对齐 validated_root 错误
func TestSkillFolderScanner_根校验(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "ghost")
	if _, err := newTestScanner(t, missing).Scan(); err == nil {
		t.Fatal("缺失根应报错")
	}
	file := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	if _, err := newTestScanner(t, file).Scan(); err == nil {
		t.Fatal("文件根应报错")
	}
}

// TestSkillFolderScanner_深度限制 对齐 max_depth
func TestSkillFolderScanner_深度限制(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "l1", "l2", "l3")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(deep, "SKILL.md"), []byte("---\nname: Deep\n---\n"), 0o644)
	one := 1
	scanner, _ := NewSkillFolderScanner(root, nil, &one, "", "")
	result, err := scanner.Scan()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Capabilities) != 0 {
		t.Fatalf("深度 1 不应发现 l3=%d", len(result.Capabilities))
	}
	// 无深度限制发现
	result2, err := newTestScanner(t, root).Scan()
	if err != nil {
		t.Fatalf("scan2: %v", err)
	}
	if len(result2.Capabilities) != 1 {
		t.Fatalf("无限制应发现=%d", len(result2.Capabilities))
	}
}

// TestSkillFolderScanner_敏感文件排除 对齐 _exclude_file 各分支
func TestSkillFolderScanner_敏感文件排除(t *testing.T) {
	cases := map[string]bool{
		".env": true, ".env.local": true, ".envrc": true,
		"id_rsa": true, "server.pem": true, "api_key.txt": true,
		"my_password.txt": true, "token.json": true,
		"notes.md": false, "main.go": false,
	}
	for name, want := range cases {
		if got := excludeFile(name); got != want {
			t.Fatalf("excludeFile(%q)=%v want %v", name, got, want)
		}
	}
	// 目录排除
	dirCases := map[string]bool{
		".git": true, "node_modules": true, "secrets": true,
		"my_keys": true, "plugin.cache": true, ".env": true,
		"skills": false, "docs": false,
	}
	for name, want := range dirCases {
		if got := excludeDirectory(name); got != want {
			t.Fatalf("excludeDirectory(%q)=%v want %v", name, got, want)
		}
	}
}

// TestBuildSourceSnapshot_确定性 对齐 protocol + hash 稳定
func TestBuildSourceSnapshot_确定性(t *testing.T) {
	result := &ScanResult{
		Source: "skill-folder",
		Capabilities: []*models.CapabilityDescriptor{
			mustDesc(t, "b", "hash-b"),
			mustDesc(t, "a", "hash-a"),
		},
	}
	snap1 := result.SourceSnapshot()
	snap2 := result.SourceSnapshot()
	if snap1.SnapshotID != snap2.SnapshotID {
		t.Fatal("快照应确定")
	}
	if snap1.CapabilityCount == nil || *snap1.CapabilityCount != 2 {
		t.Fatalf("数量=%v", snap1.CapabilityCount)
	}
	// 顺序无关
	reversed := &ScanResult{Source: "skill-folder",
		Capabilities: []*models.CapabilityDescriptor{result.Capabilities[1], result.Capabilities[0]}}
	if reversed.SourceSnapshot().SnapshotID != snap1.SnapshotID {
		t.Fatal("顺序无关哈希")
	}
}

// TestScanResult_ToDict 对齐 JSON 安全形态
func TestScanResult_ToDict(t *testing.T) {
	result := &ScanResult{
		Source:           "skill-folder",
		Capabilities:     []*models.CapabilityDescriptor{mustDesc(t, "a", "h")},
		IONameVocabulary: EmptyIONameVocabulary(),
	}
	out := result.ToDict()
	if _, ok := out["source_snapshot"]; !ok {
		t.Fatal("source_snapshot")
	}
	if _, ok := out["io_name_vocabulary"]; !ok {
		t.Fatal("io_name_vocabulary")
	}
	if result.ContentHashes()["a"] != "h" {
		t.Fatal("content hashes")
	}
	if len(result.Descriptors()) != 1 {
		t.Fatal("descriptors 别名")
	}
}

// TestScanner_上限校验 对齐 positive limits
func TestScanner_上限校验(t *testing.T) {
	s := newTestScanner(t, t.TempDir())
	s.MaxAssetFiles = 0
	if _, err := s.Scan(); err == nil {
		t.Fatal("非法上限应报错")
	}
	s2 := newTestScanner(t, t.TempDir())
	s2.MaxAssetFileBytes = -1
	if _, err := s2.Scan(); err == nil {
		t.Fatal("负字节上限应报错")
	}
	neg := -1
	s3, _ := NewSkillFolderScanner(t.TempDir(), nil, &neg, "", "")
	if _, err := s3.Scan(); err == nil {
		t.Fatal("负深度应报错")
	}
}

// TestScanner_Snapshot入口键 对齐 snapshot() 的 entrypoint 键哈希表
func TestScanner_Snapshot入口键(t *testing.T) {
	root := t.TempDir()
	makeSkill(t, root, "alpha", "name: Alpha", nil)
	caps, hashes, err := newTestScanner(t, root).Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(caps) != 1 || len(hashes) != 1 {
		t.Fatalf("caps=%d hashes=%d", len(caps), len(hashes))
	}
	if _, ok := hashes["alpha/SKILL.md"]; !ok {
		t.Fatalf("入口键=%v", keysOf(hashes))
	}
}

// TestWithManifestIdentity_路径组合 对齐 folder/asset 组合
func TestWithManifestIdentity_路径组合(t *testing.T) {
	capID := "c1"
	d := withManifestIdentity(ScanDiagnostic{Code: "asset_read_failed", Path: "data.bin"}, capID, "my-skill/SKILL.md")
	if d.Path != "my-skill/data.bin" {
		t.Fatalf("组合路径=%q", d.Path)
	}
	// Python 真值：folder=="." 时 combined=asset_path 本身
	d2 := withManifestIdentity(ScanDiagnostic{Code: "asset_read_failed", Path: "data.bin"}, capID, "SKILL.md")
	if d2.Path != "data.bin" {
		t.Fatalf("根目录组合=%q", d2.Path)
	}
}

// TestRelativeDisplay_回退 对齐越界回退文件名
func TestRelativeDisplay_回退(t *testing.T) {
	if relativeDisplay("/tmp/other/x", "/tmp/root") != "x" {
		t.Fatal("越界回退文件名")
	}
	if relativeDisplay("/tmp/root", "/tmp/root") != "." {
		t.Fatal("根自身 → .")
	}
}

// mustDesc 构造描述符
func mustDesc(t *testing.T, id, hash string) *models.CapabilityDescriptor {
	t.Helper()
	d, err := models.NewCapabilityDescriptor(id, "tool", id, "", "", true, nil, nil, "", nil, hash, "", nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	return d
}

// keysOf 哈希表键列表
func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
