package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillFiles_ListPreviewAndSecurity(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "demo")
	writeArchiveFile(t, filepath.Join(skillDir, "SKILL.md"), "---\nname: demo\n---\n# demo\n")
	writeArchiveFile(t, filepath.Join(skillDir, "scripts", "run.py"), "print('ok')\n")
	writeArchiveFile(t, filepath.Join(skillDir, ".archive", "secret.txt"), "no")
	entries, code := ListSkillWorkspaceFiles(skillDir)
	if code != "" {
		t.Fatalf("list code=%q", code)
	}
	if len(entries) != 3 {
		t.Fatalf("entries=%+v", entries)
	}
	for _, e := range entries {
		p := e["path"].(string)
		if p == ".archive" || strings.HasPrefix(p, ".archive/") {
			t.Fatalf("不得列 archive: %+v", e)
		}
	}
	filePath, rel, code := ResolveSkillRelativeFile(skillDir, "scripts/run.py")
	if code != "" || rel != "scripts/run.py" {
		t.Fatalf("resolve=%q,%q,%q", filePath, rel, code)
	}
	if preview, ok := ReadTextPreview(filePath, DefaultTextPreviewMaxBytes); !ok || preview != "print('ok')\n" {
		t.Fatalf("preview=%q ok=%v", preview, ok)
	}
	if mime := GuessMimeType(filepath.Join(skillDir, "SKILL.md")); mime != "text/markdown" {
		t.Fatalf("mime=%q", mime)
	}
	if mime := GuessMimeType(filepath.Join(skillDir, "x.unknown")); mime != "application/octet-stream" {
		t.Fatalf("unknown mime=%q", mime)
	}
	if !IsTextPreviewable("x.py", "application/octet-stream") || IsTextPreviewable("x.bin", "application/octet-stream") {
		t.Fatal("文本可预览判定错误")
	}
	for _, bad := range []string{"../x", "/etc/passwd", ".archive/secret.txt", "scripts/../SKILL.md", "C:\\x", "", "."} {
		if _, _, code := ResolveSkillRelativeFile(skillDir, bad); code != ErrorUnsafePath {
			t.Fatalf("bad=%q code=%q", bad, code)
		}
	}
	if _, _, code := ResolveSkillRelativeFile(skillDir, "missing.txt"); code != ErrorFileNotFound {
		t.Fatalf("missing code=%q", code)
	}
	if _, _, code := ResolveSkillRelativeFile(skillDir, "scripts"); code != ErrorUnsafePath {
		t.Fatalf("dir code=%q", code)
	}
	// 二进制 NUL 不预览
	writeArchiveFile(t, filepath.Join(skillDir, "bin.dat"), "abc\x00def")
	if _, ok := ReadTextPreview(filepath.Join(skillDir, "bin.dat"), DefaultTextPreviewMaxBytes); ok {
		t.Fatal("含 NUL 不应预览")
	}
	// 超限不预览
	big := filepath.Join(skillDir, "big.txt")
	writeArchiveFile(t, big, strings.Repeat("a", DefaultTextPreviewMaxBytes+1))
	if _, ok := ReadTextPreview(big, DefaultTextPreviewMaxBytes); ok {
		t.Fatal("超限不应预览")
	}
	if _, ok := ReadTextPreview(filepath.Join(skillDir, "missing"), DefaultTextPreviewMaxBytes); ok {
		t.Fatal("缺失不应预览")
	}
	// BOM 文本回退
	writeArchiveFile(t, filepath.Join(skillDir, "bom.txt"), "")
	if err := os.WriteFile(filepath.Join(skillDir, "bom.txt"), []byte{0xEF, 0xBB, 0xBF, 'h', 'i'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if text, ok := ReadTextPreview(filepath.Join(skillDir, "bom.txt"), DefaultTextPreviewMaxBytes); !ok || text != "\ufeffhi" {
		t.Fatalf("bom=%q ok=%v", text, ok)
	}
	// 非 UTF8
	writeArchiveFile(t, filepath.Join(skillDir, "latin.txt"), "")
	if err := os.WriteFile(filepath.Join(skillDir, "latin.txt"), []byte{0xFF, 0xFE}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadTextPreview(filepath.Join(skillDir, "latin.txt"), DefaultTextPreviewMaxBytes); ok {
		t.Fatal("非 UTF8 不应预览")
	}
	// symlink 拒绝（平台支持时）
	if err := os.Symlink(filepath.Join(skillDir, "SKILL.md"), filepath.Join(skillDir, "link.md")); err == nil {
		if _, _, code := ResolveSkillRelativeFile(skillDir, "link.md"); code != ErrorUnsafePath {
			t.Fatalf("symlink code=%q", code)
		}
		entries2, _ := ListSkillWorkspaceFiles(skillDir)
		for _, e := range entries2 {
			if e["path"] == "link.md" {
				t.Fatal("列表不应包含 symlink")
			}
		}
	}
	if _, code := ListSkillWorkspaceFiles(filepath.Join(root, "missing")); code != ErrorFileNotFound {
		t.Fatalf("missing root list code=%q", code)
	}
}
