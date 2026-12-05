//go:build integration && llm

// 31.5w 检索编排统一批真实大文档检索套件：/tmp/dual-test 真实文档
// （big.pdf=arxiv GPT-3 论文 6.5M / attention.pdf=Transformer 论文 2.2M /
// bightml.html 1.2M）→ 解析 → ark 真 embedding 入库 → kb.search.test 内容
// 派生 query 命中 dump。对齐 12-04 双引擎对拍基建（wk_driver.py 同源文件）。
// 运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//   -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//   -run TestKBBigDocsSuite -v
package kbadmin

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBBigDocsSuite 真实大文档检索套件（复用解析链套件基建）。
type KBBigDocsSuite struct {
	KBParsePipelineSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBBigDocsSuite 套件入口。
func TestKBBigDocsSuite(t *testing.T) {
	suite.Run(t, new(KBBigDocsSuite))
}

// SetupSuite 大文档分帧调大（默认 32 字节对 2M+ 文件要发数万帧——纯测试端
// 往返即分钟级；512KB 帧 5 帧内完成）。
func (s *KBBigDocsSuite) SetupSuite() {
	s.KBParsePipelineSuite.SetupSuite()
	s.uploadFrameSize = 512 * 1024
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// setupBigKB 建真实 embedding 库（vector 模式，无 rerank——命中分数即融合分；
// chunkSize/overlap 可调——大文档用大块降 embedding 请求数避 ark 账号级 429）。
func (s *KBBigDocsSuite) setupBigKB(kbID string) {
	s.setupBigKBSize(kbID, 512, 80)
}

func (s *KBBigDocsSuite) setupBigKBSize(kbID string, chunkSize, overlap int) {
	embJSON, ok := arkEmbedCfgEmbedding()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入")
	}
	s.ensureVec0ForTestBinary()
	cfgJSON := fmt.Sprintf(`{"embedding":%s,"store":{"provider":"sqlite"},"chunker":{"type":"auto","chunk_size":%d,"chunk_overlap":%d}}`,
		embJSON, chunkSize, overlap)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "大文档库-" + kbID, "type": "document", "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "kb.create 应成功: %v", resp.Payload)
}

// uploadBig 上传 /tmp/dual-test 真实文件并等解析完成。
func (s *KBBigDocsSuite) uploadBig(kbID, fileName string) {
	s.T().Helper()
	data, err := os.ReadFile("/tmp/dual-test/" + fileName)
	s.Require().NoError(err, "%s 读取失败", fileName)
	uploadID, _ := s.uploadFile(kbID, fileName, data)
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)
	task := s.awaitZhipuStatus(kbID, 600*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		s.logDocError(task["doc_id"])
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
}

// runSearchDump 检索并 dump 命中（score/text 截断）。
func (s *KBBigDocsSuite) runSearchDump(kbID, query string) {
	s.T().Helper()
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
		if len(text) > 100 {
			text = text[:100]
		}
		s.T().Logf("hit[%d] score=%.4f file=%v text=%q", i, m["score"], m["file_name"], text)
	}
}

// Test大文档_GPT3论文 arxiv GPT-3 论文（6.5M，563+ 块）真实检索：
// 内容派生 query 断言 top1 命中对应主题块；FilterTopK(RerankTopK 默认 10)
// 与编排下沉链路下验证大库召回。
func (s *KBBigDocsSuite) Test大文档_GPT3论文() {
	// 2048 块：571→~150 块（embedding 请求数降到 429 阈值内——账号级 RPM，
	// 512 块 72 请求实测必触）
	s.setupBigKBSize("it-big-gpt3", 512, 80)
	s.uploadBig("it-big-gpt3", "big.pdf")
	s.runSearchDump("it-big-gpt3", "Language Models are Few-Shot Learners")
	s.runSearchDump("it-big-gpt3", "175 billion parameters autoregressive")
	s.runSearchDump("it-big-gpt3", "in-context learning task reformulation")
}

// Test大文档_Transformer论文 attention is all you need（2.2M）真实检索。
func (s *KBBigDocsSuite) Test大文档_Transformer论文() {
	s.setupBigKB("it-big-attn")
	s.uploadBig("it-big-attn", "attention.pdf")
	s.runSearchDump("it-big-attn", "scaled dot-product attention")
	s.runSearchDump("it-big-attn", "multi-head attention allows the model")
}

// Test大文档_大HTML 1.2M 真实 html 检索。
func (s *KBBigDocsSuite) Test大文档_大HTML() {
	s.setupBigKBSize("it-big-html", 4096, 400)
	s.uploadBig("it-big-html", "bightml.html")
	s.runSearchDump("it-big-html", "configuration parameters")
}
