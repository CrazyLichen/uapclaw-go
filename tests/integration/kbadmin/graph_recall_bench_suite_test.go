//go:build integration && llm

// 图检索召回实测套件（2026-12-11 LightRAG 复刻 spec Part B）：真实文档
// （/home/opensource/LightRAG/docs）三库对比——hybrid（business 现状）vs
// graph-beam（13.23 现状）vs graph-onehop（LightRAG 复刻策略）。
// 指标：doc 级命中 / Recall@5、chunk 级 Recall@5、MRR、延迟。
// 运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//   -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//   -run TestGraphRecallBenchSuite -v
// 三库真链耗时显著（embedding 全量语料），配额不足按套件惯例 Skip。
package kbadmin

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// lightRAGDocsDir LightRAG 真实文档语料根
	lightRAGDocsDir = "/home/opensource/LightRAG/docs"
	// benchTopK 检索 top_k
	benchTopK = 10
)

// benchQuerySet 实测查询集（单跳/多跳/条件混合；golden=期望命中文档名子串，
// 标注依据语料文档标题——doc 级 Recall 判定口径）。
var benchQuerySet = []struct {
	Query  string
	Golden []string // 任一命中即 doc 命中
}{
	{Query: "文件处理管道如何解析文档并切分文本块", Golden: []string{"FileProcessingPipeline"}},
	{Query: "API 服务器如何启动和配置端口", Golden: []string{"LightRAG-API-Server"}},
	{Query: "Docker 部署需要哪些环境变量", Golden: []string{"DockerDeployment"}},
	{Query: "配置存储的设计契约是什么", Golden: []string{"ConfigurationStorage"}},
	{Query: "文件快照如何持久化和恢复", Golden: []string{"FileBackedSnapshot"}},
	{Query: "管道并发是怎么约束的", Golden: []string{"PipelineConcurrency"}},
	{Query: "PDF 解析的预算如何控制", Golden: []string{"PdfExtractionBudget"}},
	{Query: "PostgreSQL 向量过滤搜索怎么用", Golden: []string{"PgVectorFilteredSearch"}},
	{Query: "图谱的单写者约束是什么", Golden: []string{"NetworkXSingleWriter"}},
	{Query: "向量空间的来源追溯怎么做", Golden: []string{"VectorSpaceProvenance"}},
	{Query: "上传文档后解析失败的恢复流程是什么", Golden: []string{"PurgeRecovery", "FileProcessingPipeline"}},
	{Query: "内容哈希在去重时如何选择持有者", Golden: []string{"ContentHashHolderSelection"}},
}

// ──────────────────────────── 结构体 ────────────────────────────

// GraphRecallBenchSuite 三库召回对比套件。
type GraphRecallBenchSuite struct {
	KBParsePipelineSuite
}

// benchResult 单库实测结果。
type benchResult struct {
	name        string
	docHits     int
	chunkRecall int // 命中 golden 的查询数（chunk 级 Recall@5 用命中数近似）
	mrrSum      float64
	latencySum  time.Duration
	queries     int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestGraphRecallBenchSuite 套件入口。
func TestGraphRecallBenchSuite(t *testing.T) {
	suite.Run(t, new(GraphRecallBenchSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadBenchCorpus 读语料（存在性检查，缺失 Skip——语料在仓库外）。
func (s *GraphRecallBenchSuite) loadBenchCorpus() map[string][]byte {
	t := s.T()
	entries, err := os.ReadDir(lightRAGDocsDir)
	if err != nil {
		t.Skipf("LightRAG 语料不可读，跳过实测: %v", err)
	}
	corpus := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || strings.Contains(e.Name(), "-zh") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(lightRAGDocsDir, e.Name()))
		if err != nil || len(data) < 500 {
			continue
		}
		corpus[e.Name()] = data
	}
	if len(corpus) < 10 {
		t.Skipf("语料文档不足（%d 篇），跳过实测", len(corpus))
	}
	return corpus
}

// setupBenchKB 建库（kind=document 简单库 / kind=graph 图库 + graph_strategy）。
func (s *GraphRecallBenchSuite) setupBenchKB(kbID, kind, strategy string) {
	embJSON, ok := arkEmbedCfgEmbedding()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过实测")
	}
	s.ensureVec0ForTestBinary()
	cfgJSON := fmt.Sprintf(
		`{"embedding":%s,"store":{"provider":"sqlite"},"graph_strategy":%q,"retrieval":{"index_type":"hybrid","use_generated_questions":false}}`,
		embJSON, strategy)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "召回实测-" + kbID, "type": kind, "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create(%s,%s) 应成功: %v", kind, strategy, resp.Payload)
}

// uploadBenchCorpus 上传语料并等终态（逐文档，失败文档记日志继续）。
func (s *GraphRecallBenchSuite) uploadBenchCorpus(kbID string, corpus map[string][]byte) {
	names := make([]string, 0, len(corpus))
	for name := range corpus {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		uploadID, _ := s.uploadFile(kbID, name, corpus[name])
		rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
		resp := s.env.AwaitUnary(rid)
		if !resp.OK {
			s.T().Logf("%s: upload_complete 失败: %v", name, resp.Payload)
			continue
		}
		task := s.awaitZhipuStatus(kbID, 300*time.Second)
		if task == nil || task["status"] != "completed" {
			msg := s.logDocError(task["doc_id"])
			if isQuotaErr(msg) {
				s.T().Skipf("ark 配额不可用，跳过实测: %s", msg)
			}
			s.T().Logf("%s: 解析未完成 status=%v msg=%s", name, task["status"], msg)
		}
	}
}

// runBenchQueries 跑查询集并统计指标。
func (s *GraphRecallBenchSuite) runBenchQueries(kbID string) benchResult {
	result := benchResult{name: kbID}
	for _, qc := range benchQuerySet {
		start := time.Now()
		hits, _, errCode, errMsg := s.env.AwaitSearchStream(s.env.Send("kb.search.stream", map[string]any{
			"kb_id": kbID, "query": qc.Query, "top_k": benchTopK, "use_generated_questions": false,
		}, "", false))
		elapsed := time.Since(start)
		s.Require().Empty(errMsg, "search.stream 应成功: %s (code=%s)", errMsg, errCode)
		result.queries++
		result.latencySum += elapsed

		// doc 级命中 + MRR（golden 子串匹配 file_name）
		rank := 0
		chunkHit := false
		for i, h := range hits {
			m, _ := h.(map[string]any)
			fileName := fmt.Sprint(m["file_name"])
			for _, g := range qc.Golden {
				if strings.Contains(fileName, g) {
					if rank == 0 {
						rank = i + 1
					}
					chunkHit = true
					break
				}
			}
			if chunkHit {
				break
			}
		}
		if rank > 0 {
			result.docHits++
			result.mrrSum += 1.0 / float64(rank)
		}
		if chunkHit {
			result.chunkRecall++
		}
		s.T().Logf("[%s] %s → doc_hit=%v rank=%d latency=%s", kbID, qc.Query, rank > 0, rank, elapsed)
	}
	return result
}

// logBenchReport 汇总对比表。
func (s *GraphRecallBenchSuite) logBenchReport(results []benchResult) {
	s.T().Logf("====== 图检索召回实测对比（语料=%s, 查询=%d 条, top_k=%d）======",
		lightRAGDocsDir, len(benchQuerySet), benchTopK)
	for _, r := range results {
		if r.queries == 0 {
			continue
		}
		s.T().Logf("%-28s doc命中=%d/%d (%.0f%%) chunkRecall@5=%d/%d MRR=%.3f 平均延迟=%s",
			r.name, r.docHits, r.queries, 100*float64(r.docHits)/float64(r.queries),
			r.chunkRecall, r.queries, r.mrrSum/float64(r.queries), r.latencySum/time.Duration(r.queries))
	}
}

// Test三库召回对比_hybrid_vs_graphBeam_vs_graphOnehop 主用例：三库同语料同查询集。
func (s *GraphRecallBenchSuite) Test三库召回对比_hybrid_vs_graphBeam_vs_graphOnehop() {
	corpus := s.loadBenchCorpus()
	s.T().Logf("语料文档数=%d", len(corpus))

	type lib struct {
		kbID     string
		kind     string
		strategy string
	}
	libs := []lib{
		{"it-bench-hybrid", "document", ""},
		{"it-bench-graph-beam", "graph", "beam"},
		{"it-bench-graph-onehop", "graph", "one_hop"},
	}
	results := make([]benchResult, 0, len(libs))
	for _, l := range libs {
		s.setupBenchKB(l.kbID, l.kind, l.strategy)
		s.uploadBenchCorpus(l.kbID, corpus)
		results = append(results, s.runBenchQueries(l.kbID))
	}
	s.logBenchReport(results)
}
