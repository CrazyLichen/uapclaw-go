//go:build integration

package symphonysystem

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

// IncrementalEquivSuite 场景 2：图谱与检索树的全量/增量等价。
type IncrementalEquivSuite struct {
	suite.Suite
}

// TestIncrementalEquivSuite 套件入口。
func TestIncrementalEquivSuite(t *testing.T) {
	suite.Run(t, new(IncrementalEquivSuite))
}

// TestIncrementalEquiv_GraphFullVsIncremental 图谱全量/增量语义等价。
func (s *IncrementalEquivSuite) TestIncrementalEquiv_GraphFullVsIncremental() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	fullDir := filepath.Join(root, "graph-full")
	incDir := filepath.Join(root, "graph-inc")
	writeSystemSkill(s.T(), skillsRoot, "alpha", "alpha", "alpha 描述", "body alpha")
	writeSystemSkill(s.T(), skillsRoot, "beta", "beta", "beta 描述", "body beta")
	apiBase := systemFakeLLMURL(s.T())

	fullCfg, fullLLM := systemConfig(s.T(), apiBase, skillsRoot, fullDir)
	buildSystemGraph(s.T(), context.Background(), skillsRoot, fullDir, fullCfg, fullLLM, true)

	incCfg, incLLM := systemConfig(s.T(), apiBase, skillsRoot, incDir)
	buildSystemGraph(s.T(), context.Background(), skillsRoot, incDir, incCfg, incLLM, true)
	// 二次缓存增量（非 force）
	buildSystemGraph(s.T(), context.Background(), skillsRoot, incDir, incCfg, incLLM, false)

	s.Equal(canonicalGraph(readPublishedGraph(s.T(), fullDir)), canonicalGraph(readPublishedGraph(s.T(), incDir)),
		"增量与全量图谱语义应一致")

	// 变更后再次增量：新增技能 vs 新目录 force 全量
	writeSystemSkill(s.T(), skillsRoot, "gamma", "gamma", "gamma 描述", "body gamma")
	buildSystemGraph(s.T(), context.Background(), skillsRoot, incDir, incCfg, incLLM, false)
	newFullDir := filepath.Join(root, "graph-full-after")
	newFullCfg, newFullLLM := systemConfig(s.T(), apiBase, skillsRoot, newFullDir)
	buildSystemGraph(s.T(), context.Background(), skillsRoot, newFullDir, newFullCfg, newFullLLM, true)
	s.Equal(canonicalGraph(readPublishedGraph(s.T(), newFullDir)), canonicalGraph(readPublishedGraph(s.T(), incDir)),
		"变更后增量与全量图谱语义应一致")
}

// TestIncrementalEquiv_ForceAndIdentityInvalidates 缓存失效分支。
func (s *IncrementalEquivSuite) TestIncrementalEquiv_ForceAndIdentityInvalidates() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	graphDir := filepath.Join(root, "graph")
	writeSystemSkill(s.T(), skillsRoot, "alpha", "alpha", "alpha 描述", "body alpha")
	apiBase := systemFakeLLMURL(s.T())
	cfg, llm := systemConfig(s.T(), apiBase, skillsRoot, graphDir)

	first := buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, cfg, llm, true)
	second := buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, cfg, llm, false)
	s.Equal(first.Version, second.Version, "同快照增量应短路复用")
	third := buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, cfg, llm, true)
	s.NotEmpty(third.Version)

	// LLM 身份变化：非同快照的增量构建必须失效缓存并产出新版本
	cfg2, llm2 := systemConfigWithModel(s.T(), apiBase, skillsRoot, graphDir, "fake-model-v2")
	changed := buildSystemGraph(s.T(), context.Background(), skillsRoot, graphDir, cfg2, llm2, false)
	s.NotEqual(first.Version, changed.Version, "LLM 身份变化后增量缓存应失效并重建")
}

// TestIncrementalEquiv_TreeIndexFullVsIncremental 检索树索引全量/增量等价。
func (s *IncrementalEquivSuite) TestIncrementalEquiv_TreeIndexFullVsIncremental() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	writeSystemSkill(s.T(), skillsRoot, "alpha", "alpha", "alpha desc", "alpha body")
	writeSystemSkill(s.T(), skillsRoot, "beta", "beta", "beta desc", "beta body")
	incDir := filepath.Join(root, "index-inc")
	buildFullTreeIndex(s.T(), skillsRoot, incDir)

	gammaDir := writeSystemSkill(s.T(), skillsRoot, "gamma", "gamma", "gamma desc", "gamma body")
	buildIncrementalTreeIndex(s.T(), skillsRoot, incDir, incDir, []string{gammaDir}, nil)

	newFullDir := filepath.Join(root, "index-full-after")
	buildFullTreeIndex(s.T(), skillsRoot, newFullDir)

	s.Equal(readIndexArtifacts(s.T(), newFullDir)["catalog.jsonl"], readIndexArtifacts(s.T(), incDir)["catalog.jsonl"],
		"catalog 全量/增量应等价")
	s.Equal(readIndexArtifacts(s.T(), newFullDir)["tree_index.yaml"], readIndexArtifacts(s.T(), incDir)["tree_index.yaml"],
		"tree_index 全量/增量应等价")
	s.Equal(manifestSemantic(s.T(), newFullDir), manifestSemantic(s.T(), incDir),
		"manifest 语义一致（忽略 mode）")
}
