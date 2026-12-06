//go:build integration && llm

// 领域 31 · 31.5c 反馈⑥真链验证（ark coding plan 变体）：真实文档上传 →
// 真实 doubao-embedding-vision 入库 → kb.search.stream 真向量检索命中。
// Ark Coding Plan 网关（/api/coding/v3）对 embedding 走 OpenAI 兼容协议；
// 文本档 embedding 模型不支持 coding plan，可用的是 doubao-embedding-vision
// 系列（2026-12-03 实测）。key 从环境变量 ARK_CODING_API_KEY 读取（未注入即
// Skip，密钥不落仓库）；配额类错误按套件惯例 Skip。
//
//	运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//	  -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//	  -run TestKBSearchArkSuite -v
package kbadmin

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBSearchArkSuite ark coding plan 真实 embedding 检索套件（复用解析链套件基建）。
type KBSearchArkSuite struct {
	KBParsePipelineSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBSearchArkSuite 套件入口。
func TestKBSearchArkSuite(t *testing.T) {
	suite.Run(t, new(KBSearchArkSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// arkEmbedCfgEmbedding embedding 段 JSON（ark coding plan 网关 OpenAI 兼容协议；
// key 环境变量注入，未注入返回 false → 用例 Skip）。
func arkEmbedCfgEmbedding() (string, bool) {
	key := strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY"))
	if key == "" {
		return "", false
	}
	return fmt.Sprintf(`{"provider":"openai","model_name":"doubao-embedding-vision-251215","base_url":"https://ark.cn-beijing.volces.com/api/coding/v3","api_key":%q}`, key), true
}

// setupArkKB 建库（provider 指定 sqlite/chroma）。
func (s *KBSearchArkSuite) setupArkKB(kbID, provider string) {
	s.T().Helper()
	embJSON, ok := arkEmbedCfgEmbedding()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过 ark 真模型用例")
	}
	cfgJSON := fmt.Sprintf(`{"embedding":%s,"store":{"provider":%q},"retrieval":{"index_type":"vector","use_generated_questions":false}}`,
		embJSON, provider)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "ark检索验证库-" + kbID, "type": "document", "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create(%s) 应成功: %v", provider, resp.Payload)
}

// TestArk真链_sqlite上传后检索命中 sqlite provider 全真链：导入含关键词文档 →
// 解析 completed（真 embedding 入库）→ kb.search.stream 命中。
func (s *KBSearchArkSuite) TestArk真链_sqlite上传后检索命中() {
	s.ensureVec0ForTestBinary()
	s.setupArkKB("it-ark-sqlite-kb", "sqlite")

	// 31.5c 反馈⑥：完整走 WS kb 域分帧上传（kb.doc.upload → file.upload_chunk 分帧 →
	// kb.file.upload_complete 挂点建任务），不用 import_manual 旁路
	content := "# 需求模板\n\n本需求模板用于统一团队的需求录入格式。\n\n## 字段说明\n\n需求模板包含背景、目标、验收标准三部分。检索测试应能命中需求模板关键词。\n\n补充段落：知识库文档级切分器支持 auto 自适应策略，默认块大小 512、块重叠 80。\n"
	uploadID, _ := s.uploadFile("it-ark-sqlite-kb", "需求模板说明.md", []byte(content))
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)

	task := s.awaitZhipuStatus("it-ark-sqlite-kb", 180*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		msg := s.logDocError(task["doc_id"])
		if isQuotaErr(msg) {
			s.T().Skipf("ark 免费档配额不可用，跳过真模型用例: %s", msg)
		}
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
	s.runSearchHit("it-ark-sqlite-kb", "需求模板")
}

// TestArk真链_chroma上传后检索命中 chroma provider 变体（用户默认出厂配置同款）。
func (s *KBSearchArkSuite) TestArk真链_chroma上传后检索命中() {
	s.setupArkKB("it-ark-chroma-kb", "chroma")

	// 同上：WS 分帧上传全链
	content := "# 需求模板\n\n知识库检索验证文档：需求模板关键词出现在首行标题与正文中。\n\n补充段落：混合检索结合向量与 BM25 倒排，适合中文关键词召回。\n"
	uploadID, _ := s.uploadFile("it-ark-chroma-kb", "需求模板说明.md", []byte(content))
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)

	task := s.awaitZhipuStatus("it-ark-chroma-kb", 180*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		msg := s.logDocError(task["doc_id"])
		if isQuotaErr(msg) {
			s.T().Skipf("ark 免费档配额不可用，跳过真模型用例: %s", msg)
		}
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
	s.runSearchHit("it-ark-chroma-kb", "需求模板")
}
