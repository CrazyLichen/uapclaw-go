//go:build integration

package symphonysystem

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/discovery"
	lexruntime "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/runtime"
)

// RetrievalBaselineSuite 场景 3：固定语料 + 固定查询的确定性质量基线。
type RetrievalBaselineSuite struct {
	suite.Suite
}

// TestRetrievalBaselineSuite 套件入口。
func TestRetrievalBaselineSuite(t *testing.T) {
	suite.Run(t, new(RetrievalBaselineSuite))
}

// newBaselineToolkit 构造固定语料 skill_index toolkit。
func (s *RetrievalBaselineSuite) newBaselineToolkit() *discovery.InstalledSkillsDirectoryToolkit {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	writeSystemSkill(s.T(), skillsRoot, "pdf-summary", "PDF Summary", "Summarize PDF documents and extract tables", "Use pdftotext to extract text")
	writeSystemSkill(s.T(), skillsRoot, "pdf-merge", "PDF Merge", "Merge multiple PDF documents", "Merge PDF pages")
	writeSystemSkill(s.T(), skillsRoot, "extra-pdf-helper", "Extra PDF Helper", "Assist with PDF attachments", "Extra PDF helper body")
	writeSystemSkill(s.T(), skillsRoot, "csv-clean", "CSV Cleaner", "Clean and normalize CSV data rows", "Normalize CSV columns")
	writeSystemSkill(s.T(), skillsRoot, "chart-maker", "Chart Maker", "Generate SVG charts from data", "Create bar and line charts")
	writeSystemSkill(s.T(), skillsRoot, "report-writer", "Report Writer", "Write Markdown reports from charts", "Compose report narrative")
	writeSystemSkill(s.T(), skillsRoot, "weather", "Weather Query", "查询城市天气并生成预报", "调用天气接口")
	writeSystemSkill(s.T(), skillsRoot, "db", "数据库工具", "连接数据库并执行查询", "执行 SQL 查询")

	settings := discovery.DefaultDiscoverySettings()
	settings.UseExistingIndex = true
	inv, err := discovery.ScanSkillDirectories([]string{skillsRoot}, nil, nil)
	s.Require().NoError(err)
	fs, err := discovery.NewSkillFS(func() (discovery.SkillInventory, error) { return inv, nil },
		discovery.SkillFSOptions{Settings: settings, ArtifactRoot: s.T().TempDir()})
	s.Require().NoError(err)
	tk, err := discovery.NewInstalledSkillsDirectoryToolkit(fs, "baseline-session", 8000)
	s.Require().NoError(err)
	return tk
}

// TestRetrievalBaseline_SkillIndexNamePathContent skill_index 三模式命中与排序基线。
func (s *RetrievalBaselineSuite) TestRetrievalBaseline_SkillIndexNamePathContent() {
	tk := s.newBaselineToolkit()

	res, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"PDF Summary"}, "match": "name", "case_insensitive": true,
	})
	s.Require().NoError(err)
	ids := skillIDsFromIndex(res.ModelContent)
	s.Require().NotEmpty(ids)
	s.Equal("pdf-summary", ids[0], "精确 name 命中应排第一")

	resBroad, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"pdf"}, "match": "name", "case_insensitive": true,
	})
	s.Require().NoError(err)
	broadIDs := skillIDsFromIndex(resBroad.ModelContent)
	s.Require().GreaterOrEqual(len(broadIDs), 3)
	// 前缀命中 rank=1 应先于子串命中 rank=2（extra-pdf-helper 按路径序不应插队）
	s.ElementsMatch([]string{"pdf-merge", "pdf-summary"}, broadIDs[:2], "前缀命中应先排")
	s.Equal("extra-pdf-helper", broadIDs[2], "子串命中应排在前缀命中之后")

	// path 匹配模式只命中路径包含查询的技能
	resPath, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"pdf-summary"}, "match": "path",
	})
	s.Require().NoError(err)
	pathIDs := skillIDsFromIndex(resPath.ModelContent)
	s.Require().NotEmpty(pathIDs)
	s.Equal("pdf-summary", pathIDs[0])

	res2, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"CSV"}, "match": "content", "case_insensitive": true,
	})
	s.Require().NoError(err)
	s.Contains(skillIDsFromIndex(res2.ModelContent), "csv-clean")

	// content matches 模式返回命中片段而非仅文件行
	resMatches, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"CSV"}, "match": "content", "result": "matches", "case_insensitive": true,
	})
	s.Require().NoError(err)
	s.Contains(resMatches.ModelContent, "description:")

	res3, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"*pdf*"}, "match": "name",
	})
	s.Require().NoError(err)
	got3 := skillIDsFromIndex(res3.ModelContent)
	s.Contains(got3, "pdf-summary")
	s.Contains(got3, "pdf-merge")

	// 多查询批量去重与 per_query_limit
	res4, err := tk.SkillIndex(map[string]any{
		"operation": "search", "queries": []any{"pdf", "csv"}, "match": "name", "per_query_limit": 2,
	})
	s.Require().NoError(err)
	got4 := skillIDsFromIndex(res4.ModelContent)
	s.Contains(got4, "pdf-summary")
	s.Contains(got4, "csv-clean")
}

// TestRetrievalBaseline_SkillIndexCaseInsensitive 大小写语义与错误路径。
func (s *RetrievalBaselineSuite) TestRetrievalBaseline_SkillIndexCaseInsensitive() {
	tk := s.newBaselineToolkit()
	res, err := tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"pdf summary"}, "match": "name", "case_insensitive": true,
	})
	s.Require().NoError(err)
	s.Contains(skillIDsFromIndex(res.ModelContent), "pdf-summary")
	// match=name 时 result=matches 非法
	_, err = tk.SkillIndex(map[string]any{
		"operation": "search", "query": []any{"pdf"}, "match": "name", "result": "matches",
	})
	s.Require().Error(err)
	s.Contains(err.Error(), "result is only valid for content search")
}

// TestRetrievalBaseline_LexicalBM25FixedRanking BM25 固定排名基线。
func (s *RetrievalBaselineSuite) TestRetrievalBaseline_LexicalBM25FixedRanking() {
	idx := lexruntime.NewLexicalIndex([]lexruntime.LexicalDocument{
		{Key: "pdf-summary", Name: "PDF Summary", Description: "summarize PDF documents and extract tables", Body: "pdf table extraction workflow"},
		{Key: "pdf-merge", Name: "PDF Merge", Description: "merge PDF documents", Body: "combine pdf files"},
		{Key: "csv-clean", Name: "CSV Cleaner", Description: "clean CSV data", Body: "normalize csv columns"},
	})
	termHits, err := idx.SearchTerms("summarize pdf table", nil)
	s.Require().NoError(err)
	s.Require().NotEmpty(termHits)
	s.Equal("pdf-summary", termHits[0].Key, "term_mode 固定语料下 pdf-summary 应排名第一: %+v", termHits)
	hits, err := idx.Search("pdf", nil, true, false)
	s.Require().NoError(err)
	s.Require().NotEmpty(hits)
	s.Equal("pdf-merge", hits[0].Key, "BM25 Search 固定语料下 pdf-merge 应排名第一: %+v", hits)
	s.GreaterOrEqual(len(hits), 2)
	s.Equal("pdf-summary", hits[1].Key, "BM25 Search 固定语料下 pdf-summary 应排名第二: %+v", hits)
	for _, hit := range hits {
		s.NotEqual("csv-clean", hit.Key, "无关技能不应命中 pdf 搜索")
	}

	cjk := lexruntime.NewLexicalIndex([]lexruntime.LexicalDocument{
		{Key: "db", Name: "数据库工具", Description: "连接数据库并执行查询", Body: "SQL 查询"},
		{Key: "web", Name: "Web 工具", Description: "网页开发", Body: "前端"},
	})
	cjkHits, err := cjk.Search("数据库", nil, true, false)
	s.Require().NoError(err)
	s.Require().NotEmpty(cjkHits)
	s.Equal("db", cjkHits[0].Key)
}
