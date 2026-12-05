//go:build integration && llm

// 31.5c 反馈批诊断套件：真实文件（md/html/xlsx）WS 分帧上传 → 解析 → chunk 台账
// dump → kb.search.test 命中 dump。用于对齐 WeKnora 处理差异排查（html 源码切分/
// md 标题检索/xlsx 表格数据检索）。ark coding plan embedding（ARK_CODING_API_KEY）。
package kbadmin

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBRealFilesDiagSuite 真实文件诊断套件（复用解析链套件基建）。
type KBRealFilesDiagSuite struct {
	KBParsePipelineSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBRealFilesDiagSuite 套件入口。
func TestKBRealFilesDiagSuite(t *testing.T) {
	suite.Run(t, new(KBRealFilesDiagSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// diagMDContent 带 md 标题的真实文档（标题即检索目标）。
var diagMDContent = []byte(`# 部署运维手册

## 环境准备

部署前需要准备 Kubernetes 集群与 Helm 工具链。

## 发布流程

发布流程分为构建、推送镜像、滚动更新三步。

## 回滚预案

回滚时使用 helm rollback 恢复上一个 release 版本。
`)

// diagHTMLContent 真实 HTML（div/p/h1 结构，检验是否按源码切分）。
var diagHTMLContent = []byte(`<!DOCTYPE html>
<html><head><title>产品介绍</title></head>
<body>
<div class="wrapper">
<h1>产品介绍</h1>
<p>本产品是一站式知识管理平台，支持文档解析与向量检索。</p>
<div class="section">
<h2>核心功能</h2>
<p>核心功能包括自动切分、语义检索与引用溯源。</p>
</div>
</div>
</body></html>
`)

// fixtureExcelPath 解析器 fixture 绝对路径（embed 跨包不可行，回退读文件）。
func fixtureExcelPath(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "..",
		"internal", "openuapclaw", "core", "retrieval", "indexing", "processor", "parser", "testdata", "fixture_excel.xlsx")
}

// setupDiagKB 建诊断库（sqlite + ark embedding）。
func (s *KBRealFilesDiagSuite) setupDiagKB(kbID string) {
	embJSON, ok := arkEmbedCfgEmbedding()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入")
	}
	// vec0 扩展必须在建库前就绪：sqlite store 在 kb.kb.create 时一次性创建并缓存，
	// 后建扩展则该 store 实例向量搜索恒不可用（检索半边报 vec0 扩展不可用）
	s.ensureVec0ForTestBinary()
	cfgJSON := fmt.Sprintf(`{"embedding":%s,"store":{"provider":"sqlite"},"retrieval":{"index_type":"vector","use_generated_questions":false}}`, embJSON)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "诊断库-" + kbID, "type": "document", "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)
}

// uploadAndAwait WS 分帧上传 → complete → 等终态。
func (s *KBRealFilesDiagSuite) uploadAndAwait(kbID, fileName string, data []byte) {
	s.T().Helper()
	uploadID, _ := s.uploadFile(kbID, fileName, data)
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)
	task := s.awaitZhipuStatus(kbID, 180*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		s.logDocError(task["doc_id"])
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
}

// dumpVecDDL 直接读 kbvector.db 的 sqlite_master（验证 vec 表 DDL 的 distance_metric）。
func (s *KBRealFilesDiagSuite) dumpVecDDL(kbID string) {
	dataDir := workspace.WorkspaceDir() + "/kbadmin/collections"
	dbPath := filepath.Join(dataDir, kbID, "kbvector.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		s.T().Logf("打开 %s 失败: %v", dbPath, err)
		return
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT name, sql FROM sqlite_master WHERE name LIKE '%_vec'")
	if err != nil {
		s.T().Logf("查询 sqlite_master 失败: %v", err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err == nil {
			s.T().Logf("vecDDL %s: %s", name, ddl)
		}
	}
	for _, tbl := range []string{"kb_" + kbID + "_vec", "kb_" + kbID + "_vec_map", "kb_" + kbID + "_chunks", "kb_" + kbID + "_fts"} {
		var n int
		if err := db.QueryRow(fmt.Sprintf("SELECT count(*) FROM \"%s\"", tbl)).Scan(&n); err != nil {
			s.T().Logf("count %s: err=%v", tbl, err)
		} else {
			s.T().Logf("count %s: %d", tbl, n)
		}
	}
}

// dumpChunks 拉 kb.chunk.list 打印每块文本头部与 metadata。
func (s *KBRealFilesDiagSuite) dumpChunks(kbID string) {
	rid := s.env.Send("kb.chunk.list", map[string]any{"kb_id": kbID, "page": 1, "page_size": 50}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		s.T().Logf("chunk.list 失败: %v", resp.Payload)
		return
	}
	items, _ := resp.Payload["chunks"].([]any)
	s.T().Logf("==== chunk 数=%d", len(items))
	for i, c := range items {
		m, _ := c.(map[string]any)
		text := fmt.Sprint(m["text"])
		head := text
		if len(head) > 120 {
			head = head[:120]
		}
		meta, _ := m["metadata"].(map[string]any)
		s.T().Logf("chunk[%d] len=%d meta=%v text=%q", i, len(text), meta, head)
	}
}

// runSearch 检索并 dump 命中。
func (s *KBRealFilesDiagSuite) runSearch(kbID, query string) {
	rid := s.env.Send("kb.search.test", map[string]any{
		"kb_id": kbID, "query": query, "top_k": 5, "use_generated_questions": false,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		s.T().Logf("search 失败: %v", resp.Payload)
		return
	}
	hits, _ := resp.Payload["hits"].([]any)
	s.T().Logf("==== 检索 %q 命中数=%d", query, len(hits))
	for i, h := range hits {
		m, _ := h.(map[string]any)
		text := fmt.Sprint(m["text"])
		if len(text) > 120 {
			text = text[:120]
		}
		s.T().Logf("hit[%d] score=%v file=%v text=%q", i, m["score"], m["file_name"], text)
	}
}

// Test诊断_md带标题文档 md 标题检索排查（反馈⑧）。
func (s *KBRealFilesDiagSuite) Test诊断_md带标题文档() {
	s.setupDiagKB("it-diag-md-kb")
	s.uploadAndAwait("it-diag-md-kb", "部署运维手册.md", diagMDContent)
	s.dumpChunks("it-diag-md-kb")
	s.dumpVecDDL("it-diag-md-kb")
	s.runSearch("it-diag-md-kb", "发布流程")
	s.runSearch("it-diag-md-kb", "回滚预案")
}

// Test诊断_html结构化文档 html 是否按源码切分排查（反馈⑤）。
func (s *KBRealFilesDiagSuite) Test诊断_html结构化文档() {
	s.setupDiagKB("it-diag-html-kb")
	s.uploadAndAwait("it-diag-html-kb", "产品介绍.html", diagHTMLContent)
	s.dumpChunks("it-diag-html-kb")
	s.runSearch("it-diag-html-kb", "核心功能")
}

// Test诊断_xlsx表格文档 xlsx 表格数据检索排查（反馈⑨）。
func (s *KBRealFilesDiagSuite) Test诊断_xlsx表格文档() {
	s.setupDiagKB("it-diag-xlsx-kb")
	data, err := os.ReadFile(fixtureExcelPath(s.T()))
	s.Require().NoError(err)
	s.uploadAndAwait("it-diag-xlsx-kb", "员工表.xlsx", data)
	s.dumpChunks("it-diag-xlsx-kb")
	s.runSearch("it-diag-xlsx-kb", "alice")
	s.runSearch("it-diag-xlsx-kb", "Name")
}

// Test诊断_pdf多页文档 pdf 真实解析检索（31.5w 对拍：解析→切分→命中 dump，
// fixture 两页英文文本——第 1 页 Alpha Bravo Charlie / KB locator fixture
// page one，第 2 页 Delta Echo on page two + 嵌图）。
func (s *KBRealFilesDiagSuite) Test诊断_pdf多页文档() {
	s.setupDiagKB("it-diag-pdf-kb")
	data, err := os.ReadFile(filepath.Join(testDataDir(), "fixture_pdf_multipage.pdf"))
	s.Require().NoError(err)
	s.uploadAndAwait("it-diag-pdf-kb", "fixture.pdf", data)
	s.dumpChunks("it-diag-pdf-kb")
	s.runSearch("it-diag-pdf-kb", "Alpha Bravo Charlie")
	s.runSearch("it-diag-pdf-kb", "Delta Echo page two")
}

// Test诊断_docx标题文档 docx 真实解析检索（31.5w 对拍：标题/表格结构正文，
// fixture golden 文本——Doc Title/Chapter One/表格 master 行）。
func (s *KBRealFilesDiagSuite) Test诊断_docx标题文档() {
	s.setupDiagKB("it-diag-docx-kb")
	data, err := os.ReadFile(filepath.Join(testDataDir(), "fixture_word.docx"))
	s.Require().NoError(err)
	s.uploadAndAwait("it-diag-docx-kb", "fixture.docx", data)
	s.dumpChunks("it-diag-docx-kb")
	s.runSearch("it-diag-docx-kb", "Chapter One One")
	s.runSearch("it-diag-docx-kb", "plain paragraph")
}
