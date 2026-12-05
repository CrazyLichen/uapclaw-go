//go:build integration && llm

// 领域 31 · 31.5c 反馈⑥真链验证：真实文档上传 → 真实 zhipu 免费 embedding-3
// 入库 → kb.search.test 真向量检索命中（用户线上反馈"检索不到结果"复现/排除用例）。
// sqlite provider（干净环境可复现，不依赖 chroma 运行库）+ chroma provider 双变体。
//
//	运行：CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration llm" \
//	  ./tests/integration/kbadmin/ -run TestKBSearchZhipuSuite -v
package kbadmin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/control/configpanel"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBSearchZhipuSuite 真实 embedding 检索套件（复用解析链套件基建：ServerEnv +
// awaitKBStatusByKB + ensureVec0ForTestBinary；zhipu 免费 apikey 未注入/配额
// 不可用整组 Skip——复用 ltm/workflow 真链套件惯例）。
type KBSearchZhipuSuite struct {
	KBParsePipelineSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBSearchZhipuSuite 套件入口。
func TestKBSearchZhipuSuite(t *testing.T) {
	suite.Run(t, new(KBSearchZhipuSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// zhipuEmbedCfg 免费档 embedding-3 的 KB config embedding 段（provider=openai
// 兼容协议；取不到内置条目返回 false → 用例 Skip）。
func zhipuEmbedCfg() (string, bool) {
	entries := configpanel.ZhipuFreeModelEntries()
	if len(entries) == 0 {
		return "", false
	}
	mcc := entries[0]["model_client_config"].(map[string]any)
	return fmt.Sprintf(`{"provider":"openai","model_name":"embedding-3","base_url":%q,"api_key":%q}`,
		mcc["api_base"], mcc["api_key"]), true
}

// setupZhipuKB 建库（provider 指定 sqlite/chroma）+ 前置探测配额。
func (s *KBParsePipelineSuite) setupZhipuKB(kbID, provider string) {
	embJSON, ok := zhipuEmbedCfg()
	if !ok {
		s.T().Skip("ZHIPU_BUILTIN_API_KEY 未注入且内置常量为空")
	}
	cfgJSON := fmt.Sprintf(`{"embedding":%s,"store":{"provider":%q},"retrieval":{"index_type":"vector","use_generated_questions":false}}`,
		embJSON, provider)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "zhipu检索验证库-" + kbID, "type": "document", "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create(%s) 应成功: %v", provider, resp.Payload)
}

// awaitZhipuStatus 轮询任务终态（completed/failed 均返回；失败/超时打印任务视图辅助诊断）。
func (s *KBParsePipelineSuite) awaitZhipuStatus(kbID string, timeout time.Duration) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for time.Now().Before(deadline) {
		rid := s.env.Send("kb.task.progress", map[string]any{"kb_id": kbID}, "", false)
		resp := s.env.AwaitUnary(rid)
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok {
				for _, t := range tasks {
					tm, _ := t.(map[string]any)
					last = tm
					st, _ := tm["status"].(string)
					if st == "completed" || st == "failed" || st == "cancelled" {
						s.T().Logf("任务终态: %v progress=%v stage=%v", tm["status"], tm["progress"], tm["stage_desc"])
						return tm
					}
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Logf("任务超时未终态: %v", last)
	return last
}

// TestZhipu真链_上传后检索命中 sqlite provider 全真链：导入真实文档（含"需求模板"
// 关键词）→ 解析 completed（真 embedding 入库）→ kb.search.test 命中该关键词。
func (s *KBSearchZhipuSuite) TestZhipu真链_sqlite上传后检索命中() {
	s.ensureVec0ForTestBinary()
	s.setupZhipuKB("it-zhipu-sqlite-kb", "sqlite")

	// 31.5c 反馈⑥：完整走 WS kb 域分帧上传（kb.doc.upload → file.upload_chunk 分帧 →
	// kb.file.upload_complete 挂点建任务），不用 import_manual 旁路
	content := "# 需求模板\n\n本需求模板用于统一团队的需求录入格式。\n\n## 字段说明\n\n需求模板包含背景、目标、验收标准三部分。检索测试应能命中需求模板关键词。\n\n补充段落：知识库文档级切分器支持 auto 自适应策略，默认块大小 512、块重叠 80。\n"
	uploadID, _ := s.uploadFile("it-zhipu-sqlite-kb", "需求模板说明.md", []byte(content))
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)

	task := s.awaitZhipuStatus("it-zhipu-sqlite-kb", 180*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		msg := s.logDocError(task["doc_id"])
		if isQuotaErr(msg) {
			s.T().Skipf("zhipu 免费档配额不可用（429/1113），跳过真模型用例: %s", msg)
		}
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)

	s.runSearchHit("it-zhipu-sqlite-kb", "需求模板")
}

// TestZhipu真链_chroma上传后检索命中 chroma provider 变体（用户默认出厂配置同款；
// 依赖 chroma 运行库，本机/CI 有运行库缓存时执行）。
func (s *KBSearchZhipuSuite) TestZhipu真链_chroma上传后检索命中() {
	s.setupZhipuKB("it-zhipu-chroma-kb", "chroma")

	// 同上：WS 分帧上传全链
	content := "# 需求模板\n\n知识库检索验证文档：需求模板关键词出现在首行标题与正文中。\n\n补充段落：混合检索结合向量与 BM25 倒排，适合中文关键词召回。\n"
	uploadID, _ := s.uploadFile("it-zhipu-chroma-kb", "需求模板说明.md", []byte(content))
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)

	task := s.awaitZhipuStatus("it-zhipu-chroma-kb", 180*time.Second)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		msg := s.logDocError(task["doc_id"])
		if isQuotaErr(msg) {
			s.T().Skipf("zhipu 免费档配额不可用（429/1113），跳过真模型用例: %s", msg)
		}
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
	s.runSearchHit("it-zhipu-chroma-kb", "需求模板")
}

// isQuotaErr 免费档配额类错误（复用 ltm 真链套件惯例：429/1113/余额不足）。
func isQuotaErr(msg string) bool {
	return strings.Contains(msg, "429") || strings.Contains(msg, "1113") ||
		strings.Contains(msg, "余额不足") || strings.Contains(msg, "访问量过大")
}

// logDocError 失败诊断：拉取文档 error_msg/stages_json 落日志，返回 error_msg。
func (s *KBParsePipelineSuite) logDocError(docID any) string {
	rid := s.env.Send("kb.doc.get", map[string]any{"id": fmt.Sprint(docID)}, "", false)
	resp := s.env.AwaitUnary(rid)
	if resp.OK {
		if doc, ok := resp.Payload["doc"].(map[string]any); ok {
			msg, _ := doc["error_msg"].(string)
			s.T().Logf("doc error_msg=%v stages=%v", doc["error_msg"], doc["stages_json"])
			return msg
		}
	}
	return ""
}

// runSearchHit 发起 kb.search.test 并断言命中且正文含关键词。
func (s *KBParsePipelineSuite) runSearchHit(kbID, query string) {
	rid := s.env.Send("kb.search.test", map[string]any{
		"kb_id": kbID, "query": query, "top_k": 5, "use_generated_questions": false,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "kb.search.test 应成功: %v", resp.Payload)
	rawHits, ok := resp.Payload["hits"].([]any)
	s.Require().True(ok, "hits 应为数组: %v", resp.Payload["hits"])
	s.Require().NotEmpty(rawHits, "真向量检索应命中（query=%s）", query)
	s.T().Logf("命中数=%d", len(rawHits))
	for i, h := range rawHits {
		m, _ := h.(map[string]any)
		s.T().Logf("hit[%d] score=%v file=%v text_len=%d", i, m["score"], m["file_name"], len(fmt.Sprint(m["text"])))
	}
	first, _ := rawHits[0].(map[string]any)
	s.Require().Contains(fmt.Sprint(first["text"]), query, "首条命中正文应包含关键词")
}
