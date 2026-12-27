//go:build integration

package skillpack_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
)

type SkillPackIntegrationSuite struct {
	suite.Suite
	root string
	sm   *skill.SkillManager
}

func TestSkillPackIntegrationSuite(t *testing.T) {
	suite.Run(t, new(SkillPackIntegrationSuite))
}

func (s *SkillPackIntegrationSuite) SetupSuite() {
	s.root = s.T().TempDir()
	s.sm = skill.NewSkillManager(s.root)
	skillsDir := s.sm.SkillsDir()
	writeIt := func(rel, body string) {
		p := filepath.Join(skillsDir, rel)
		s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
	}
	writeIt("skill-a/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# skill-a\n")
	writeIt("skill-b/SKILL.md", "---\nname: skill-b\ndescription: B\n---\n# skill-b\n")
	writeIt("demo-pack/SKILL.md", "---\nname: demo-pack\nkind: skillpack\ndescription: Demo pack\nskills:\n  - skill-a\n  - skill-b\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\n1. run skill-a\n## Failure handling\nx\n## Final output\nx\n")
	idx := map[string]any{
		"schema_version": 2, "current_version": "1.0.0", "installed_asset_id": "asset-a",
		"versions": []any{map[string]any{
			"version": "1.0.0", "storage_id": "ver-old000000001", "source": "skillhub",
			"created_at": "2026-12-27T00:00:00Z", "updated_at": "2026-12-27T00:00:00Z",
		}},
	}
	raw, err := json.Marshal(idx)
	s.Require().NoError(err)
	writeIt("skill-a/.archive/versions/index.json", string(raw))
	writeIt("skill-a/.archive/versions/content/ver-old000000001/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# old\n")
	writeIt("skill-a/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# new\n")
}

func (s *SkillPackIntegrationSuite) Test01_MySkillsFilesVersionsGraphAndRestore() {
	ctx := context.Background()
	list, err := s.sm.HandleSkillsList(ctx, map[string]any{})
	s.Require().NoError(err)
	foundPack := false
	for _, item := range list["skills"].([]map[string]any) {
		if item["name"] == "demo-pack" {
			foundPack = true
			s.Equal("skillpack", item["skill_type"])
			s.Equal(2, item["member_count"])
			s.Equal(false, item["has_evolutions"])
		}
		if item["name"] == "skill-a" {
			s.Equal("1.0.0", item["version"])
			s.Equal("skill", item["skill_type"])
		}
	}
	s.Require().True(foundPack)

	detail, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotNil(detail["skillpack"])
	packInfo := detail["skillpack"].(map[string]any)
	s.Len(packInfo["members"], 2)
	s.Equal("1. run skill-a", skillpack.ReadSkillpackSection(filepath.Join(s.sm.SkillsDir(), "demo-pack"), "Execution Process"))

	old, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "skill-a", "version": "1.0.0"})
	s.Require().NoError(err)
	s.Contains(old["content"], "old")
	versions, err := s.sm.HandleSkillsVersionsList(ctx, map[string]any{"name": "skill-a"})
	s.Require().NoError(err)
	s.Len(versions["versions"], 1)
	s.Equal("1.0.0", versions["default_version"])

	files, err := s.sm.HandleSkillsFilesList(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotEmpty(files["files"])
	gotFile, err := s.sm.HandleSkillsFilesGet(ctx, map[string]any{"name": "demo-pack", "path": "SKILL.md"})
	s.Require().NoError(err)
	s.Contains(gotFile["content"], "Execution Process")
	_, err = s.sm.HandleSkillsFilesList(ctx, map[string]any{"name": "demo-pack", "version": "1.0.0"})
	s.Error(err)
	_, err = s.sm.HandleSkillsFilesGet(ctx, map[string]any{"name": "demo-pack", "path": ".archive/versions/index.json"})
	s.Error(err)

	dry, err := s.sm.HandleSkillsToggle(ctx, map[string]any{"name": "skill-a", "enabled": false, "dry_run": true})
	s.Require().NoError(err)
	s.Contains(dry["parent_skillpacks"], "demo-pack")

	un, err := s.sm.HandleSkillsUninstall(ctx, map[string]any{"name": "skill-a"})
	s.Require().NoError(err)
	s.Equal(true, un["restorable"])
	blocked, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotEmpty(blocked["blocked_members"])
	toggleBlocked, err := s.sm.HandleSkillsToggle(ctx, map[string]any{"name": "demo-pack", "enabled": true})
	s.Require().NoError(err)
	s.Equal(false, toggleBlocked["success"])
	restored, err := s.sm.HandleSkillsPackMemberInstall(ctx, map[string]any{"pack": "demo-pack", "name": "skill-a"})
	s.Require().NoError(err)
	s.Equal(true, restored["success"])

	payload := swarmsymphony.WebGraphPayload(map[string]any{
		"capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "diagnostics": []any{}, "config": map[string]any{},
	}, filepath.Join(s.root, "graph"), 0.5, nil, s.sm.SkillsDir())
	graph := payload["graph"].(map[string]any)
	packNodes := graph["pack_nodes"].([]map[string]any)
	s.NotEmpty(packNodes)
	s.Equal("pack:demo-pack", packNodes[0]["id"])
	s.Equal("skill_pack", packNodes[0]["type"])
	s.NotEmpty(graph["pack_edges"].([]map[string]any))
	s.True(strings.Contains(graph["pack_edges"].([]map[string]any)[0]["source"].(string), "pack:demo-pack"))
}
