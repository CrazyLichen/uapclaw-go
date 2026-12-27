package skill

import (
	"os"
	"path/filepath"
	"testing"
)

func writeArchiveFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetectSkillType(t *testing.T) {
	root := t.TempDir()
	mk := func(name, body string) string {
		d := filepath.Join(root, name)
		writeArchiveFile(t, filepath.Join(d, "SKILL.md"), body)
		return d
	}
	if got := DetectSkillType(mk("plain", "---\nname: plain\n---\n# x\n")); got != SkillTypeSkill {
		t.Fatalf("plain=%q", got)
	}
	if got := DetectSkillType(mk("team", "---\nname: team\nkind: team-skill\n---\n# x\n")); got != SkillTypeSwarm {
		t.Fatalf("team=%q", got)
	}
	if got := DetectSkillType(mk("swarm", "---\nname: swarm\nkind: swarm-skill\n---\n# x\n")); got != SkillTypeSwarm {
		t.Fatalf("swarm=%q", got)
	}
	if got := DetectSkillType(mk("pack", "---\nname: pack\nkind: skillpack\n---\n# x\n")); got != SkillTypeSkillpack {
		t.Fatalf("pack=%q", got)
	}
	d := mk("media", "---\nname: media\n---\n# x\n")
	_ = os.MkdirAll(filepath.Join(d, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(d, "assets", "a.png"), []byte("x"), 0o644)
	if got := DetectSkillType(d); got != SkillTypeMultimodal {
		t.Fatalf("media=%q", got)
	}
	_ = os.MkdirAll(filepath.Join(d, ".archive", "v"), 0o755)
	_ = os.WriteFile(filepath.Join(d, ".archive", "v", "b.png"), []byte("x"), 0o644)
	_ = os.Remove(filepath.Join(d, "assets", "a.png"))
	if got := DetectSkillType(d); got != SkillTypeSkill {
		t.Fatalf("archive 应排除, got=%q", got)
	}
	if got := DetectSkillType(""); got != SkillTypeSkill {
		t.Fatalf("empty=%q", got)
	}
	if got := DetectSkillType(filepath.Join(root, "missing")); got != SkillTypeSkill {
		t.Fatalf("missing=%q", got)
	}
	// 文件名回退 skill.md 与失败 YAML 逐行 kind
	fb := filepath.Join(root, "fallback")
	writeArchiveFile(t, filepath.Join(fb, "skill.md"), "---\nname: [bad\nkind: team-skill\n---\n# x\n")
	if got := DetectSkillType(fb); got != SkillTypeSwarm {
		t.Fatalf("fallback=%q", got)
	}
	bad := filepath.Join(root, "nofm")
	writeArchiveFile(t, filepath.Join(bad, "SKILL.md"), "no frontmatter")
	if got := DetectSkillType(bad); got != SkillTypeSkill {
		t.Fatalf("nofm=%q", got)
	}
}
