package symphony

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

func TestGraphStateEntry_往返与旧键兼容(t *testing.T) {
	entry := GraphStateEntryFromDict(map[string]any{"skill_id": "s1", "relative_path": "a", "skill_md_sha256": "h1", "fingerprint_hash": "f1"})
	if entry.ContentHash != "h1" || entry.Status != "active" {
		t.Fatalf("entry = %+v", entry)
	}
	dict := entry.ToDict()
	if dict["content_hash"] != "h1" || dict["status"] != "active" {
		t.Fatalf("dict = %v", dict)
	}
}

func TestGraphState_FromDict与ActiveEntries(t *testing.T) {
	state := GraphStateFromDict(map[string]any{
		"schema_version": "Symphony-graph-state-v2",
		"skills": map[string]any{
			"a/skill.md": map[string]any{"skill_id": "s1", "content_hash": "h1", "status": "active"},
			"b/skill.md": map[string]any{"skill_id": "s2", "status": "removed"},
			"c":          map[string]any{"skill_id": "s3", "status": "active"},
		},
	})
	if len(state.ActiveEntries()) != 2 {
		t.Fatalf("active = %v", state.ActiveEntries())
	}
	if _, exists := state.Skills["c"]; !exists {
		t.Fatal("键名回落")
	}
	dict := state.ToDict()
	if dict["schema_version"] != "Symphony-graph-state-v2" {
		t.Fatalf("dict = %v", dict)
	}
}

func TestGraphStateFromDict_缺schema回落v1(t *testing.T) {
	state := GraphStateFromDict(map[string]any{})
	if state.SchemaVersion != "Symphony-graph-state-v1" {
		t.Fatalf("schema = %q", state.SchemaVersion)
	}
}

func TestGraphStateBuilder_RelativePath(t *testing.T) {
	builder := &GraphStateBuilder{}
	// 无 entrypoint → 空（Python raise ValueError；Go 契约由调用方处理，返回空串承载）
	if got := builder.RelativePath(&models.CapabilityDescriptor{CapabilityID: "x"}); got != "" {
		t.Fatalf("无 entrypoint 应空: %q", got)
	}
	// entrypoint 在子目录 → 父目录
	got := builder.RelativePath(&models.CapabilityDescriptor{CapabilityID: "x", Metadata: map[string]any{"entrypoint": "a/SKILL.md"}})
	if got != "a" {
		t.Fatalf("relative = %q", got)
	}
	// entrypoint 在根 → "."（Python Path("SKILL.md").parent.as_posix() == "."）
	if got := builder.RelativePath(&models.CapabilityDescriptor{CapabilityID: "x", Metadata: map[string]any{"entrypoint": "SKILL.md"}}); got != "." {
		t.Fatalf("根目录应 .: %q", got)
	}
}

func TestLoadWriteGraphState_往返(t *testing.T) {
	root := t.TempDir()
	if state := LoadGraphState(root); len(state.Skills) != 0 {
		t.Fatal("缺失应空状态")
	}
	state := NewGraphState()
	state.Skills["a"] = &GraphStateEntry{SkillID: "s1", RelativePath: "a", Status: "active"}
	if err := WriteGraphState(state, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, GraphStateFilename)); err != nil {
		t.Fatal("文件应存在")
	}
}

func TestNextState_增删(t *testing.T) {
	builder := &GraphStateBuilder{}
	old := NewGraphState()
	old.Skills["old/skill.md"] = &GraphStateEntry{SkillID: "s-old", RelativePath: "old/skill.md", ContentHash: "oh", Status: "active"}
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: &models.CapabilityDescriptor{CapabilityID: "s1", CapabilityType: "skill", Name: "A", Metadata: map[string]any{"entrypoint": "a/SKILL.md"}}}
	cap := &models.CapabilityDescriptor{CapabilityID: "s1", CapabilityType: "skill", Name: "A", Metadata: map[string]any{"entrypoint": "a/SKILL.md"}, ContentHash: "ch"}
	state := builder.NextState(
		[]*models.CapabilityDescriptor{cap},
		map[string]string{"a": "ch"},
		map[string]*models.CapabilityFingerprint{"s1": fp},
		old,
		[]string{"old/skill.md"},
	)
	if len(state.Skills) != 2 {
		t.Fatalf("skills = %v", state.Skills)
	}
	if state.Skills["a"].Status != "active" || state.Skills["old/skill.md"].Status != "removed" {
		t.Fatalf("状态不符: %+v", state.Skills)
	}
	if state.Skills["a"].SkillID != "s1" {
		t.Fatalf("fingerprint 映射: %+v", state.Skills["a"])
	}
	if state.Skills["a"].FingerprintHash == "" {
		t.Fatal("fingerprint_hash 应非空")
	}
}
