//go:build integration

package symphonysystem

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
)

// BuildIsolationSuite 场景 1：真实建图链 + 坏技能隔离 + 失败保旧。
type BuildIsolationSuite struct {
	suite.Suite
}

// TestBuildIsolationSuite 套件入口。
func TestBuildIsolationSuite(t *testing.T) {
	suite.Run(t, new(BuildIsolationSuite))
}

// TestBuildIsolation_BadSkillIsolatedAndGoodPublished 坏技能隔离且完整发布。
func (s *BuildIsolationSuite) TestBuildIsolation_BadSkillIsolatedAndGoodPublished() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	graphDir := filepath.Join(root, "graph")
	writeSystemSkill(s.T(), skillsRoot, "alpha", "alpha", "alpha 描述", "body alpha")
	writeSystemSkill(s.T(), skillsRoot, "beta", "beta", "beta 描述", "body beta")
	writeBadSystemSkill(s.T(), skillsRoot, "bad-frontmatter")
	// symlink 技能目录应跳过并产生 symlink_skipped 诊断
	symlinkTarget := writeSystemSkill(s.T(), skillsRoot, "symlink-target", "symlink-target", "目标技能", "target")
	s.Require().NoError(os.Symlink(symlinkTarget, filepath.Join(skillsRoot, "linked-skill")))
	// 重复 capability_id 组应整组隔离
	writeSystemSkillRaw(s.T(), skillsRoot, "dupe-a", "capability_id: same\nname: dupe a\n", "a")
	writeSystemSkillRaw(s.T(), skillsRoot, "dupe-b", "capability_id: same\nname: dupe b\n", "b")

	apiBase := systemFakeLLMURL(s.T())
	config, llm := systemConfig(s.T(), apiBase, skillsRoot, graphDir)
	outcome := buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, config, llm, true)
	s.True(outcome.Success)
	s.Greater(outcome.DiagnosticsCount, 0, "坏技能应产生诊断")

	graph := readPublishedGraph(s.T(), graphDir)
	ids := publishedCapabilityIDs(graph)
	s.True(ids["alpha"], "好技能 alpha 应进入图谱: %v", ids)
	s.True(ids["beta"], "好技能 beta 应进入图谱: %v", ids)
	s.False(ids["bad-frontmatter"], "非法 frontmatter 技能不应入图")
	s.False(ids["linked-skill"], "symlink 技能目录应跳过")
	s.False(ids["dupe-a"], "重复 ID 组应整组拒绝")
	s.False(ids["dupe-b"], "重复 ID 组应整组拒绝")
	// 工件可读：current.json 与版本目录同时存在
	_, err := os.Stat(filepath.Join(graphDir, "current.json"))
	s.Require().NoError(err)
}

// TestBuildIsolation_FailedRebuildKeepsCurrent 失败重建保留旧工件。
func (s *BuildIsolationSuite) TestBuildIsolation_FailedRebuildKeepsCurrent() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	graphDir := filepath.Join(root, "graph")
	writeSystemSkill(s.T(), skillsRoot, "alpha", "alpha", "alpha 描述", "body alpha")
	apiBase := systemFakeLLMURL(s.T())
	config, llm := systemConfig(s.T(), apiBase, skillsRoot, graphDir)
	buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, config, llm, true)
	before, err := artifactstore.NewGraphArtifactStore(graphDir).CurrentVersion()
	s.Require().NoError(err)

	// 制造构建失败：不存在的 skills_root 触发前置失败，旧 current 版本保持不变
	_, buildErr := swarmsymphonyBuildRaw(context.Background(), filepath.Join(root, "missing-skills"), graphDir, config, llm)
	s.Require().Error(buildErr)
	after, err := artifactstore.NewGraphArtifactStore(graphDir).CurrentVersion()
	s.Require().NoError(err)
	s.Equal(before, after, "失败重建不得切换 current 版本")
}
