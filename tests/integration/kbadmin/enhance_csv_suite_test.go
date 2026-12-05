//go:build integration

// Package kbadmin 30.4 CSV 验证 + AI 增强（enhance 后处理）集成测试。
//
// 跨子系统：swarm/server（E2A 信封分发 + kb.* 方法族）+ swarm/server/kbadmin
// （解析管线 + enhance 后处理 + 三状态字段 + 生成问题向量条目）+
// core/retrieval（AutoFileParser→ExcelParser CSV 路由 / ChromaBleve 双写）+
// foundation/llm（OpenAI 协议真实 HTTP 端点）。真实链路：gateway E2A
// kb.doc.upload 分帧落盘 → upload_complete 挂点 → worker 真解析 → enhance
// 子阶段（真实 config.yaml models.defaults 装配 → httptest LLM）→ completed。
// mock 边界：embedding/LLM 网络端点（httptest）；禁替身：不 mock 被测子系统。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"

	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBEnhanceSuite 30.4 集成：CSV 全链 / enhance 全链 / 失败兜底 / stale 清理。
type KBEnhanceSuite struct {
	isuite.BaseIntegrationSuite
	env *testhelpers.ServerEnv
	// embedURL embedding httptest 端点
	embedURL string
	// llmURL 正常 LLM httptest 端点（OpenAI 协议）
	llmURL string
	// failLLMURL 恒 500 的 LLM 端点（失败兜底链）
	failLLMURL string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBEnhanceSuite 套件入口。
func TestKBEnhanceSuite(t *testing.T) {
	suite.Run(t, new(KBEnhanceSuite))
}

// SetupSuite 隔离 home/数据目录、写 config.yaml（models.defaults 双条目：
// 默认正常端点 + it-fail-model 失败端点）、启动端点与 AgentServer。
func (s *KBEnhanceSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	// embedding 端点（网络边界替身）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	s.T().Cleanup(srv.Close)
	s.embedURL = srv.URL

	// LLM 端点：OpenAI 协议；按 prompt 标记分流摘要画像/问题生成
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		prompt := string(body)
		println("LLM_HIT marker_ok=", strings.Contains(prompt, "question generation assistant"))
		content := `{"summary":"集成测试文档摘要","topics":["集成","测试"]}`
		if strings.Contains(prompt, "question generation assistant") {
			content = "如何使用集成测试？\n集成测试覆盖哪些链路？\n为什么需要集成测试？"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"it-enhance-model","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, content)
	}))
	s.T().Cleanup(llmSrv.Close)
	s.llmURL = llmSrv.URL

	// 恒 500 LLM 端点（失败兜底链）
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":{"message":"enhance down","type":"server_error"}}`)
	}))
	s.T().Cleanup(failSrv.Close)
	s.failLLMURL = failSrv.URL

	// 隔离数据目录；config 目录标记已初始化 → ConfigDir = <data>/config/，
	// config.yaml 写入后 GetDefaultModels(nil) 读到我们的双条目模型
	dataDir := s.T().TempDir()
	cfgDir := filepath.Join(dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	modelsCfg := fmt.Sprintf(`models:
  defaults:
    - alias: "正常模型"
      is_default: true
      model_client_config:
        model_name: "it-enhance-model"
        api_base: "%s"
        api_key: "test-key"
        client_provider: "OpenAI"
        timeout: 60
    - alias: "失败模型"
      model_client_config:
        model_name: "it-fail-model"
        api_base: "%s"
        api_key: "test-key"
        client_provider: "OpenAI"
        timeout: 60
`, s.llmURL, s.failLLMURL)
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(modelsCfg), 0o644))
	s.T().Setenv(pathutil.EnvDataDir, dataDir)
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// TearDownSuite 还原路径缓存与域单例。
func (s *KBEnhanceSuite) TearDownSuite() {
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
}

// TestCSV全链 csv 经 AutoFileParser→ExcelParser 真链解析 → enhance → completed。
func (s *KBEnhanceSuite) TestCSV全链() {
	s.createKB("it30-4-csv", "CSV 集成库", s.embedCfg())
	data := []byte("name,dept\nAlice,Eng\nBob,Ops\nCarol,Fin\nDave,HR\n")
	s.uploadEnhanceFile("it30-4-csv", "roster.csv", data, enhanceOverride("it-enhance-model", true))
	task := s.awaitLatestCompleted("it30-4-csv", 60*time.Second)
	docID := task["doc_id"].(string)

	doc := s.getDoc(docID)
	s.Require().Equal("completed", doc["parse_status"])
	// csv 走 ExcelParser 行/列解析（13.13），chunk 台账应有行
	s.Require().Greater(s.queryChunkRows(docID), int64(0), "csv 解析应有 chunk")
	// enhance 子项在 csv 上同样执行（LLM 正常端点）
	s.Require().Equal("succeeded", doc["summary_state"])
	s.Require().Equal("succeeded", doc["questions_state"])
}

// TestEnhance全链 txt 全链：三状态 succeeded + 摘要/标签/问题落库 + 问句向量条目。
func (s *KBEnhanceSuite) TestEnhance全链() {
	s.createKB("it30-4-eh", "增强集成库", s.embedCfg())
	data := []byte("增强集成测试正文第一段，内容足够长以触发切分。\n\n第二段内容，继续填充以产生多个分块。")
	s.uploadEnhanceFile("it30-4-eh", "doc.txt", data, enhanceOverride("it-enhance-model", true))
	task := s.awaitLatestCompleted("it30-4-eh", 60*time.Second)
	docID := task["doc_id"].(string)

	doc := s.getDoc(docID)
	s.Require().Equal("succeeded", doc["summary_state"])
	s.Require().Equal("succeeded", doc["tags_state"])
	s.Require().Equal("succeeded", doc["questions_state"])
	s.Require().Equal("集成测试文档摘要", doc["summary"])
	s.Require().Contains(doc["tags_json"], "集成")

	// chunk QuestionsJSON 落库（真实 SQLite 直查）
	store := s.openEnhanceStore()
	metas := []map[string]any{}
	// 31.5t：summary chunk 行无生成问题，排除后再断言
	s.Require().NoError(store.DB().Table("kb_chunk_meta").
		Where("doc_id = ? AND chunk_type != ?", docID, "summary").Find(&metas).Error)
	s.Require().NotEmpty(metas)
	qCount := 0
	for _, m := range metas {
		qj, _ := m["questions_json"].(string)
		if strings.Contains(qj, "如何使用集成测试") {
			qCount++
		}
	}
	s.Require().Equal(len(metas), qCount, "每 chunk 应有 3 问")

	// 问句向量条目（Bleve 稀疏半边；本地 chroma 向量查询受 EF 限制）
	gq := s.countGQEntries("it30-4-eh")
	s.Require().Equal(len(metas)*3, gq, "每 chunk 3 条问句向量")
}

// TestEnhance失败兜底 enhance_model 指向失败端点 → 任务 completed、三状态 failed、
// 降级摘要落库。
func (s *KBEnhanceSuite) TestEnhance失败兜底() {
	s.createKB("it30-4-fail", "失败兜底库", s.embedCfg())
	data := []byte("失败兜底集成正文第一段。\n\n第二段内容。")
	s.uploadEnhanceFile("it30-4-fail", "doc.txt", data, enhanceOverride("it-fail-model", true))
	task := s.awaitLatestCompleted("it30-4-fail", 60*time.Second)
	docID := task["doc_id"].(string)

	doc := s.getDoc(docID)
	s.Require().Equal("completed", doc["parse_status"], "enhance 失败不回退 failed")
	s.Require().Equal("failed", doc["summary_state"])
	s.Require().Equal("failed", doc["tags_state"])
	s.Require().Equal("failed", doc["questions_state"])
	s.Require().NotEmpty(doc["summary"], "降级摘要应落库（fallback=first_chunk）")
	// extracting 阶段失败摘要
	s.Require().Contains(doc["stages_json"], "enhance failed subtasks")
	// 问句向量应无残留
	s.Require().Equal(0, s.countGQEntries("it30-4-fail"))
}

// TestStale清理 reparse 携带文档级覆盖关闭生成问题 → 旧问句向量清零（WK #3867 规避）。
func (s *KBEnhanceSuite) TestStale清理() {
	s.createKB("it30-4-stale", "Stale 清理库", s.embedCfg())
	data := []byte("stale 清理集成正文第一段。\n\n第二段内容。")
	s.uploadEnhanceFile("it30-4-stale", "doc.txt", data, enhanceOverride("it-enhance-model", true))
	task := s.awaitLatestCompleted("it30-4-stale", 60*time.Second)
	docID := task["doc_id"].(string)
	s.Require().Greater(s.countGQEntries("it30-4-stale"), 0, "首轮应有问句向量")

	// 31.5m：kb.kb.update 不再承载 enhance 开关——reparse 携带文档级覆盖关闭
	rid := s.env.Send("kb.doc.reparse", map[string]any{
		"doc_id": docID, "enhance": enhanceOverride("it-enhance-model", false)}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "reparse 应成功: %v", resp.Payload)
	s.awaitTaskStatus(resp.Payload["task"].(map[string]any)["id"].(string), "completed", 60*time.Second)

	doc := s.getDoc(docID)
	s.Require().Equal("none", doc["questions_state"], "关开关 questions_state 维持 none")
	s.Require().Equal(0, s.countGQEntries("it30-4-stale"), "旧问句向量应清零")
	// 正文 chunk 条目不受影响
	s.Require().Greater(s.queryChunkRows(docID), int64(0))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// embedCfg 构造仅含 embedding 的 KB config JSON（31.5m：enhance 从库配置摘除）
func (s *KBEnhanceSuite) embedCfg() string {
	return fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL)
}

// enhanceOverride 文档级增强覆盖（31.5m：随 upload_complete / reparse 下发）
func enhanceOverride(model string, enabled bool) map[string]any {
	return map[string]any{"enabled": enabled, "model": model, "question_count": 3}
}

// createKB E2A 建 KB
func (s *KBEnhanceSuite) createKB(id, name, configJSON string) {
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": id, "name": name, "type": "document", "config_json": configJSON}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create %s 应成功: %v", id, resp.Payload)
}

// uploadEnhanceFile 分帧上传 + upload_complete 挂点（30.2 同款协议形态）
func (s *KBEnhanceSuite) uploadEnhanceFile(kbID, fileName string, data []byte, enhance map[string]any) {
	latestFileByKB[kbID] = fileName
	hash := kbSha256Hex(data)
	rid := s.env.Send("kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": fileName,
		"size": len(data), "file_hash": hash,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload 发起失败: %v", resp.Payload)
	upload := resp.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)

	const frameSize = 64
	for off := 0; off < len(data); off += frameSize {
		end := off + frameSize
		if end > len(data) {
			end = len(data)
		}
		final := end >= len(data)
		rid = s.env.Send("file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_enhance_tmp/" + fileName,
			"data":            kbB64(data[off:end]), "final": final,
		}, "", false)
		resp = s.env.AwaitUnary(rid)
		s.Require().True(resp.OK, "分帧 %d 落盘失败: %v", off, resp.Payload)
	}
	completeParams := map[string]any{"upload_id": uploadID}
	if enhance != nil {
		completeParams["enhance"] = enhance
	}
	rid = s.env.Send("kb.file.upload_complete", completeParams, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)
}

// awaitLatestCompleted 轮询该 KB 最新任务至 completed（按当前上传文件名定位 doc）
func (s *KBEnhanceSuite) awaitLatestCompleted(kbID string, timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rid := s.env.Send("kb.task.progress", map[string]any{"kb_id": kbID}, "", false)
		resp := s.env.AwaitUnary(rid)
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok {
				for _, t := range tasks {
					tm := t.(map[string]any)
					if tm["status"] == "completed" {
						doc := s.getDoc(tm["doc_id"].(string))
						if doc["file_name"] == latestEnhanceFile(kbID) {
							return tm
						}
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.T().Fatalf("kb %s 任务未在 %v 内 completed", kbID, timeout)
	return nil
}

// latestEnhanceFile 记录最近上传文件名（suite 级 currentFileName 替代）
var latestFileByKB = map[string]string{}

func latestEnhanceFile(kbID string) string { return latestFileByKB[kbID] }

// getDoc E2A 读 kb_doc
func (s *KBEnhanceSuite) getDoc(docID string) map[string]any {
	rid := s.env.Send("kb.doc.get", map[string]any{"id": docID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "doc.get 应成功: %v", resp.Payload)
	return resp.Payload["doc"].(map[string]any)
}

// openEnhanceStore 打开真实 kbadmin.db
func (s *KBEnhanceSuite) openEnhanceStore() *kbadmin.Store {
	store, err := kbadmin.OpenStore(filepath.Join(pathutil.WorkspaceDir(), "kbadmin", "kbadmin.db"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = store.Close() })
	return store
}

// countGQEntries 统计 KB 向量库中 -gq 问题条目数。
// Bleve 索引被 server 侧工厂持有（bbolt 文件锁互斥），拷贝索引目录后只读打开
// （索引已落盘，副本即全量）；chroma 半边本地模式向量查询受 EF 限制，稀疏半边
// 双写同 ID，读 Bleve 副本等价于读全量条目。
func (s *KBEnhanceSuite) countGQEntries(kbID string) int {
	src := filepath.Join(pathutil.WorkspaceDir(), "kbadmin", "collections", kbID, "bleve")
	dst := filepath.Join(s.T().TempDir(), "bleve-copy")
	s.Require().NoError(os.CopyFS(dst, os.DirFS(src)))
	idx, err := bleve.Open(dst)
	s.Require().NoError(err)
	defer func() { _ = idx.Close() }()
	req := bleve.NewSearchRequestOptions(bleve.NewMatchAllQuery(), 10000, 0, false)
	res, err := idx.SearchInContext(s.T().Context(), req)
	s.Require().NoError(err)
	n := 0
	for _, hit := range res.Hits {
		if strings.Contains(hit.ID, "-gq") {
			n++
		}
	}
	return n
}

// queryChunkRows 直查 chunk 台账行数（真实 SQLite；与 30.2 套件同款）
func (s *KBEnhanceSuite) queryChunkRows(docID string) int64 {
	s.T().Helper()
	store := s.openEnhanceStore()
	var n int64
	s.Require().NoError(store.DB().Table("kb_chunk_meta").Where("doc_id = ?", docID).Count(&n).Error)
	return n
}

// awaitTaskStatus 按 task_id 轮询至目标状态（与 30.2 套件同款）
func (s *KBEnhanceSuite) awaitTaskStatus(taskID, status string, timeout time.Duration) {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rid := s.env.Send("kb.task.progress", map[string]any{"task_ids": []string{taskID}}, "", false)
		resp := s.env.AwaitUnary(rid)
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok && len(tasks) > 0 {
				if tasks[0].(map[string]any)["status"] == status {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if rid := s.env.Send("kb.task.progress", map[string]any{"task_ids": []string{taskID}}, "", false); true {
		resp := s.env.AwaitUnary(rid)
		s.T().Logf("task final: %v", resp.Payload)
	}
	s.T().Fatalf("任务 %s 未在 %v 内进入 %s", taskID, timeout, status)
}
