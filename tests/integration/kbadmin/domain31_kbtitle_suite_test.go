//go:build integration

// Package kbadmin 领域 31 · KB 标题对齐 WeKnora 批 B1 集成测试（真实服务链）。
//
// 跨子系统：swarm/gateway（AppGatewayServer 真实 WS 帧）+ swarm/server（E2A
// 分发 + kb.* 前缀分支）+ swarm/server/kbadmin（上传/import_url 挂点 + 解析
// 任务 + worker 池 + kb_chunk_meta 台账 + SearchService 答案流）+
// core/retrieval（TextChunker/ChromaIndexer 索引文本真链）+
// foundation/llm（OpenAI 协议真实 HTTP 端点）。真实链路：客户端 WS 拨号 /ws →
// 建库（use_generated_questions=false 排除 gq 旁路）→ 分帧上传（文件名含
// ESA9100、正文不含）→ worker 真解析 → kb.search.stream 标题型查询真命中
// （标题只在索引文本前缀，正文无该词——命中即证明前缀进索引）→ with_answer
// 答案流 → LLM 端点记录 prompt 断言 <documents>/<context id>。kb.doc.import_url
// 真链抽取网页 <title>。embedding/LLM 用 httptest 本地端点（网络边界替身）；
// 禁替身：不 mock 被测子系统。
package kbadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	chromav2 "github.com/amikos-tech/chroma-go/pkg/api/v2"
	"github.com/amikos-tech/chroma-go/pkg/embeddings"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBTitleSuite KB 标题对齐集成套件（30.3 gateway 全链同款装配 + LLM prompt
// 记录端点）。
type KBTitleSuite struct {
	isuite.BaseIntegrationSuite
	embedURL string
	llmURL   string
	// llmPrompts LLM 端点收到的请求体（with-answer prompt 对拍用；加锁）
	llmPrompts  []string
	llmMu       sync.Mutex
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	wsPort      int
	dataDir     string
	origWd      string
	envBackup   [][3]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBTitleSuite 套件入口。
func TestKBTitleSuite(t *testing.T) {
	suite.Run(t, new(KBTitleSuite))
}

// SetupSuite 隔离数据目录 + embedding/LLM 端点 + config.yaml models.defaults
// 指向 LLM 端点（with_answer 经 enhanceLLMHook 真链取默认模型）+ 进程内网关。
func (s *KBTitleSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	// embedding 端点（网络边界替身）：按 input 数量回显固定向量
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

	// LLM 端点：记录请求体（prompt 对拍）+ 固定应答；with_answer 走
	// client.Stream（SSE）——请求体带 "stream":true 时回 SSE 分块，
	// 否则回非流式 JSON（enhance 链同款）
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.llmMu.Lock()
		s.llmPrompts = append(s.llmPrompts, string(body))
		s.llmMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			// B2 引用协议 e2e：模型输出跨帧 <ref id="chunk://1"/>——首帧带半截
			// tag（`<ref id="`），验证流式扣字 + <kb> 展开全链（decoder.Feed/Flush）
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"it-title-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"根据资料 <ref id=\\\"\"},\"finish_reason\":null}]}\n\n"+
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"it-title-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk://1\\\"/> 作答\"},\"finish_reason\":null}]}\n\n"+
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"it-title-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"it-title-model","choices":[{"index":0,"message":{"role":"assistant","content":"根据资料作答"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	s.T().Cleanup(llmSrv.Close)
	s.llmURL = llmSrv.URL

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "config"), 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - alias: "标题集成模型"
      is_default: true
      model_client_config:
        model_name: "it-title-model"
        api_base: "%s"
        api_key: "test-key"
        client_provider: "OpenAI"
        timeout: 60
`, s.dataDir, s.llmURL)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dataDir, "config", "config.yaml"), []byte(yaml), 0o644))

	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	adapter.ResetPersistentCheckpointer()
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)
	cfg, err := config.New("")
	s.Require().NoError(err)
	_, loadErr := cfg.Load()
	s.Require().NoError(loadErr)
	s.agentServer = server.NewAgentServer(cfg, tr)
	s.Require().NoError(s.agentServer.Start(s.Ctx))

	s.wsPort = s.pickFreePort()
	s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
	pathutil.ResetCache()

	gwServer, err := gateway.NewAppGatewayServer(cfg, agentClient)
	s.Require().NoError(err)
	s.Require().NoError(gwServer.Start(s.T().Context()))
	s.gwServer = gwServer
	s.Require().NoError(kbWaitTCPReady(s.wsPort, 5*time.Second))
}

// TearDownSuite 停止本套件 server 并还原工作目录与域单例。
func (s *KBTitleSuite) TearDownSuite() {
	if s.gwServer != nil {
		s.Require().NoError(s.gwServer.Stop())
	}
	if s.agentServer != nil {
		s.Require().NoError(s.agentServer.Stop())
	}
	s.Cancel()
	_ = os.Chdir(s.origWd)
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
	s.BaseIntegrationSuite.TearDownSuite()
}

// IT-T1 标题进索引文本：文件名含 ESA9100、正文不含 → 标题型查询真命中
// （标题只存在于索引文本前缀——use_generated_questions=false 排除 gq 旁路，
// 正文无该词，命中即证明 Title 前缀进了索引文本）。
func (s *KBTitleSuite) TestA_标题入库与标题型检索() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "req-t1-create", "kb.kb.create", map[string]any{
		"id": "it-title-kb", "name": "标题集成库", "type": "document",
		// 阈值 0 关粗筛（fake embedding 固定向量 + 小语料 BM25 分数不过 0.3
		// 默认阈值——既有检索套件同款）；use_generated_questions=false 排除
		// gq 旁路（gq 问题拼 docName，会污染「标题只在索引文本前缀」的证明）
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"retrieval":{"vector_threshold":0,"keyword_threshold":0}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "kb.kb.create 应成功: %v", resp.Payload)

	// 正文不含 ESA9100
	content := "# 设备说明\n\n本设备说明描述通用安装与维护要求。\n\n补充段落：混合检索结合向量与倒排，适合中文关键词召回。\n"
	data := []byte(content)
	up := s.wsRequest(conn, "req-t1-upload", "kb.doc.upload", map[string]any{
		"kb_id": "it-title-kb", "file_name": "ESA9100设备手册.md",
		"size": len(data), "file_hash": kbSha256Hex(data),
	})
	s.Require().True(up.OK, "kb.doc.upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	fr := s.wsRequest(conn, "req-t1-chunk", "kb.file.upload_chunk", map[string]any{
		"upload_id": uploadID, "resolved_path": resolved,
		"target_rel_path": "kb_title_tmp/ESA9100设备手册.md",
		"data":            kbB64(data), "final": true,
	})
	s.Require().True(fr.OK, "分帧落盘失败: %v", fr.Payload)
	done := s.wsRequest(conn, "req-t1-complete", "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	task := s.awaitKBStatus(conn, "it-title-kb", "completed", itDeadline(60*time.Second))
	s.Require().NotEmpty(task["doc_id"])

	// 标题型查询真命中（索引文本前缀生效）；use_generated_questions 请求级
	// 关闭（KB 级 retrieval 段已摘除——31.5m——gq 开关只认请求级覆盖；
	// gq 问题拼 docName 会污染「标题只在索引文本前缀」的证明）
	hits := s.searchCollect(conn, "it-title-kb", "ESA9100", 5, false, false)
	s.Require().NotEmpty(hits, "正文无 ESA9100，命中只能来自索引文本标题前缀")
	// ⚠️ 仅 NotEmpty 不构成证明——vector_threshold=0 时向量腿语义命中即可放行
	// （2026-12-21 实测：runOne 装配顺序缺陷使标题从未进索引，本断言仍假绿）。
	// 真证明 = 稀疏腿命中：BM25 是 term 级倒排匹配，正文无 ESA9100 词项时
	// sparse>0 只能来自索引文本标题前缀。
	hasSparse := false
	for _, h := range hits {
		legs, _ := h["legs"].(string)
		score, _ := h["sparse_score"].(float64)
		if strings.Contains(legs, "sparse") && score > 0 {
			hasSparse = true
			break
		}
	}
	s.Require().True(hasSparse, "标题词必须经稀疏腿命中（legs 含 sparse 且 sparse_score>0），仅 vector 命中不构成标题进索引的证明: %v", hits)

	// 直读 chroma 索引文本硬证明：embedIndexText 产物 = 标题 + "\n" + 正文，
	// 每条入库文档 text 必须以标题前缀开头（正文无 ESA9100，前缀只能来自
	// embedStep 的 job.docTitle 装配）
	for _, doc := range s.chromaIndexedTexts("it-title-kb") {
		s.Require().True(strings.HasPrefix(doc, "ESA9100设备手册.md\n"),
			"索引文本必须以标题前缀开头（embedIndexText），实际: %q", doc[:min(len(doc), 80)])
	}
}

// IT-T1b 章节标题（面包屑）进索引文本：祖先标题词项**只出现在面包屑、
// 不在该 chunk 正文** → 面包屑词经稀疏腿命中、而返回正文 text 不含该词——
// 命中只能来自 context_header（embedIndexText 面包屑分支）。标题前缀与
// 面包屑同走 embedStep embedIndexText，二者一并锁进回归。
// 结构说明：heading_splitter 会把章节自身标题行放进 Content，但**祖先标题**
// 只进面包屑——因此用「二级标题的祖先词」做证明词。
func (s *KBTitleSuite) TestA_章节面包屑进索引() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 结构：1 个一级标题 + 2 个二级标题（主导层级=2 → 二级章节为切分边界；
	// 「日常巡检」子块面包屑 = "# 装运保障总则\n## 日常巡检"，祖先标题词
	// 只存在于面包屑、不在子块正文）。各章节 filler ≥250 rune 防 coalesce
	// 合块（合块会把面包屑收敛为共享前缀，指纹消失）
	fillerA := "本节展开介绍总体背景、适用范围与相关约束条件，内容重复填充用于触发标题切分边界。" +
		"系统运行环境包括主机、存储与网络三个层面，各层面均有独立的检查清单与责任人安排。" +
		"本节展开介绍总体背景、适用范围与相关约束条件，内容重复填充用于触发标题切分边界。" +
		"系统运行环境包括主机、存储与网络三个层面，各层面均有独立的检查清单与责任人安排。" +
		"本节展开介绍总体背景、适用范围与相关约束条件，内容重复填充用于触发标题切分边界。" +
		"系统运行环境包括主机、存储与网络三个层面，各层面均有独立的检查清单与责任人安排。" +
		"本节展开介绍总体背景、适用范围与相关约束条件，内容重复填充用于触发标题切分边界。" +
		"系统运行环境包括主机、存储与网络三个层面，各层面均有独立的检查清单与责任人安排。"
	fillerB := "巡检按日、周、月三级节奏执行：日检覆盖告警确认与磁盘水位，周检覆盖备份可用性验证，" +
		"月检覆盖容量评估与配置漂移核对。巡检结果统一记录在值班台账中，异常项转工单跟进闭环。" +
		"巡检按日、周、月三级节奏执行：日检覆盖告警确认与磁盘水位，周检覆盖备份可用性验证，" +
		"月检覆盖容量评估与配置漂移核对。巡检结果统一记录在值班台账中，异常项转工单跟进闭环。" +
		"巡检按日、周、月三级节奏执行：日检覆盖告警确认与磁盘水位，周检覆盖备份可用性验证，" +
		"月检覆盖容量评估与配置漂移核对。巡检结果统一记录在值班台账中，异常项转工单跟进闭环。" +
		"巡检按日、周、月三级节奏执行：日检覆盖告警确认与磁盘水位，周检覆盖备份可用性验证，" +
		"月检覆盖容量评估与配置漂移核对。巡检结果统一记录在值班台账中，异常项转工单跟进闭环。"
	fillerC := "备份恢复演练每季度执行一次：全量恢复演练覆盖数据库与对象存储，增量演练覆盖配置文件，" +
		"演练结果记入台账并出具恢复时长报告。恢复目标以 RTO 与 RPO 双指标度量并逐年收紧。" +
		"备份恢复演练每季度执行一次：全量恢复演练覆盖数据库与对象存储，增量演练覆盖配置文件，" +
		"演练结果记入台账并出具恢复时长报告。恢复目标以 RTO 与 RPO 双指标度量并逐年收紧。" +
		"备份恢复演练每季度执行一次：全量恢复演练覆盖数据库与对象存储，增量演练覆盖配置文件，" +
		"演练结果记入台账并出具恢复时长报告。恢复目标以 RTO 与 RPO 双指标度量并逐年收紧。" +
		"备份恢复演练每季度执行一次：全量恢复演练覆盖数据库与对象存储，增量演练覆盖配置文件，" +
		"演练结果记入台账并出具恢复时长报告。恢复目标以 RTO 与 RPO 双指标度量并逐年收紧。"
	content := "# 装运保障总则\n\n" + fillerA + "\n\n" +
		"## 日常巡检\n\n" + fillerB + "\n\n" +
		"## 备份恢复\n\n" + fillerC + "\n"
	data := []byte(content)
	up := s.wsRequest(conn, "req-t1b-upload", "kb.doc.upload", map[string]any{
		"kb_id": "it-title-kb", "file_name": "巡检说明.md",
		"size": len(data), "file_hash": kbSha256Hex(data),
	})
	s.Require().True(up.OK, "kb.doc.upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	fr := s.wsRequest(conn, "req-t1b-chunk", "kb.file.upload_chunk", map[string]any{
		"upload_id": uploadID, "resolved_path": resolved,
		"target_rel_path": "kb_title_tmp/巡检说明.md",
		"data":            kbB64(data), "final": true,
	})
	s.Require().True(fr.OK, "分帧落盘失败: %v", fr.Payload)
	done := s.wsRequest(conn, "req-t1b-complete", "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	s.awaitDocStatus(conn, "it-title-kb", "巡检说明.md", "completed", itDeadline(60*time.Second))

	// 直读 chroma 索引文本硬证明：embedIndexText 产物 = 标题 + "\n" +
	// 面包屑 + "\n\n" + 正文。「日常巡检」子块的面包屑 = "# 装运保障总则\n## 日常巡检"——
	// 该两行紧邻拼接在原文中不存在（中间隔整个首章节正文），只能是
	// context_header 进索引文本的产物
	docs := s.chromaIndexedTexts("it-title-kb")
	s.Require().NotEmpty(docs, "chroma 索引应有文档")
	const marker = "# 装运保障总则\n## 日常巡检"
	found := false
	for _, doc := range docs {
		if strings.Contains(doc, marker) {
			found = true
			// 该子块正文（marker 之后）不含祖先标题词——排除「heading 拼进
			// 正文」的假证明
			idx := strings.Index(doc, marker)
			s.Require().NotContains(doc[idx+len(marker):], "装运保障",
				"面包屑之后不应再出现祖先标题词")
		}
	}
	s.Require().True(found, "chroma 索引文本必须包含面包屑拼接指纹 %q（context_header 进索引文本）: %v",
		marker, docPreview(docs))
}

// chromaIndexedTexts 直读本套件 server 数据目录下指定 KB collection 的
// 全部入库文本（embedIndexText 产物指纹用；只读，不经 domain 单例）。
func (s *KBTitleSuite) chromaIndexedTexts(kbID string) []string {
	s.T().Helper()
	chromaPath := filepath.Join(s.dataDir, "kbadmin", "collections", kbID, "chroma")
	client, err := chromav2.NewPersistentClient(
		chromav2.WithPersistentPath(chromaPath),
		chromav2.WithPersistentLibraryAutoDownload(true),
		chromav2.WithPersistentClientOptions(
			chromav2.WithDatabaseAndTenant("kb_"+kbID, chromav2.DefaultTenant)),
	)
	s.Require().NoError(err)
	defer func() { _ = client.Close() }()
	col, err := client.GetOrCreateCollection(context.Background(), "kb_"+kbID+"_chunks",
		chromav2.WithEmbeddingFunctionCreate(embeddings.NewConsistentHashEmbeddingFunction()))
	s.Require().NoError(err)
	var out []string
	for offset := 0; ; offset += 100 {
		res, err := col.Get(context.Background(),
			chromav2.WithLimit(100), chromav2.WithOffset(offset),
			chromav2.WithInclude(chromav2.IncludeDocuments))
		s.Require().NoError(err)
		ids := res.GetIDs()
		docs := res.GetDocuments()
		for i := range ids {
			if i < len(docs) && docs[i] != nil {
				out = append(out, docs[i].ContentString())
			}
		}
		if len(ids) < 100 {
			return out
		}
	}
}

// docPreview 摘要打印（失败诊断用）。
func docPreview(docs []string) string {
	var sb strings.Builder
	for i, d := range docs {
		n := len(d)
		if n > 200 {
			n = 200
		}
		sb.WriteString(fmt.Sprintf("\n[%d] %s", i, d[:n]))
	}
	return sb.String()
}

// IT-T2 答案面 prompt：<documents><title> 头 + <context id=N>，无 [ref-N] 残留；
// refs 序号与 <context id> 同源（前端跳转契约）。
func (s *KBTitleSuite) TestB_答案PromptDocuments头() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	s.llmMu.Lock()
	s.llmPrompts = nil
	s.llmMu.Unlock()

	hits := s.searchCollect(conn, "it-title-kb", "ESA9100", 5, true, false)
	s.Require().NotEmpty(hits, "with_answer 前置检索应命中")

	// LLM 端点记录的 prompt 对拍（请求体是 JSON——message.content 内的
	// </> 被转义为 \u003c/\u003e，须解码后断言）
	s.Require().Eventually(func() bool {
		s.llmMu.Lock()
		defer s.llmMu.Unlock()
		return len(s.llmPrompts) > 0
	}, 10*time.Second, 200*time.Millisecond, "with_answer 应触发 LLM 调用")
	s.llmMu.Lock()
	prompts := append([]string(nil), s.llmPrompts...)
	s.llmMu.Unlock()
	var all strings.Builder
	for _, p := range prompts {
		var reqBody struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(p), &reqBody); err == nil {
			for _, m := range reqBody.Messages {
				all.WriteString(m.Content)
				all.WriteString("\n")
			}
		} else {
			all.WriteString(p)
		}
	}
	rendered := all.String()
	// B2 终态（对齐 WK prepareMessagesWithModelContext）：中间态
	// <documents>/<context id> 被整体替换为 ModelToolResult <retrieval> XML
	s.Require().Contains(rendered, "<retrieval type=\"knowledge\"", "user 消息应为 ModelToolResult 渲染")
	s.Require().Contains(rendered, "chunk://1", "chunk_id 应编码为句柄")
	s.Require().Contains(rendered, "title=\"ESA9100设备手册.md\"", "document 节点应带标题")
	s.Require().NotContains(rendered, "<context id=", "中间态应被替换")
	s.Require().NotContains(rendered, "[ref-", "旧 [ref-N] 拼法应已删除")
	// system 消息含 source handling 协议（ProtocolPrompt 注入，citations.go:58-71）
	s.Require().Contains(rendered, "Source handling protocol", "system 应含句柄协议")
}

// IT-T6 引用协议端到端（B2）：模型流式输出跨帧 <ref id="chunk://1"/> →
// decoder 扣字 + <kb> 展开进入前端可见 answer；answer_refs 契约不变
func (s *KBTitleSuite) TestE_CitationRef展开() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	frame := kbSearchStreamConn(s.Require(), conn,
		fmt.Sprintf("req-cite-%d", time.Now().UnixNano()),
		map[string]any{"kb_id": "it-title-kb", "query": "ESA9100", "top_k": 5, "with_answer": true})
	s.Require().True(frame.OK, "stream 应成功: %v %v", frame.Error, frame.Code)

	answer, _ := frame.Payload["answer"].(string)
	s.Require().NotEmpty(answer, "with_answer 应返回答案")
	// <ref id="chunk://1"/> 跨帧展开为 <kb .../>（citationTag：doc=DocumentTitle
	// chunk_id=真实 chunk 主键 kb_id=库 ID）；半截 tag 不出线（无裸 <ref 残留）
	s.Require().Contains(answer, "<kb ", "引用应展开为 <kb> 标签")
	s.Require().Contains(answer, "doc=\"ESA9100设备手册.md\"", "<kb> 应带文档标题")
	s.Require().Contains(answer, "chunk_id=\"", "<kb> 应带真实 chunk 主键")
	s.Require().NotContains(answer, "<ref", "半截/未展开 <ref> 不得出线")
	s.Require().Contains(answer, "根据资料", "展开外正文应保留")

	refs, _ := frame.Payload["answer_refs"].([]any)
	s.Require().NotEmpty(refs, "answer_refs 契约不变")
	ref0, _ := refs[0].(map[string]any)
	s.Require().Equal(float64(1), ref0["ref"], "Ref 序号与 <context id>/句柄 N 同源")
}

// IT-T3 URL 导入网页标题抽取：kb.doc.import_url 真链 → doc.title=网页 <title>。
func (s *KBTitleSuite) TestC_URL导入网页标题抽取() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><head><title>ESA9100xxx 网页手册</title></head><body>正文</body></html>"))
	}))
	s.T().Cleanup(page.Close)

	resp := s.wsRequest(conn, "req-t3-import", "kb.doc.import_url", map[string]any{
		"kb_id": "it-title-kb", "url": page.URL + "/esa9100",
	})
	s.Require().True(resp.OK, "import_url 应成功: err=%s code=%s payload=%v", resp.Error, resp.Code, resp.Payload)
	// doc.id 直接取应答（awaitKBStatus 会命中 T1 的既有 completed 任务）
	respDoc, _ := resp.Payload["doc"].(map[string]any)
	s.Require().NotNil(respDoc)
	docID, _ := respDoc["id"].(string)
	s.Require().NotEmpty(docID)
	// 等解析任务终结（复用 completed 轮询，忽略已完成的 T1 任务——doc 维度轮询）
	s.Require().Eventually(func() bool {
		d := s.wsRequest(conn, fmt.Sprintf("req-t3-doc-%d", time.Now().UnixNano()), "kb.doc.get", map[string]any{"id": docID})
		if !d.OK {
			return false
		}
		m, _ := d.Payload["doc"].(map[string]any)
		st, _ := m["parse_status"].(string)
		return st == "completed" || st == "failed"
	}, itDeadline(60*time.Second), 300*time.Millisecond, "URL 导入解析应终结")

	doc := s.wsRequest(conn, "req-t3-doc", "kb.doc.get", map[string]any{"id": docID})
	s.Require().True(doc.OK, "kb.doc.get 应成功: %v", doc.Payload)
	docMap, _ := doc.Payload["doc"].(map[string]any)
	if docMap["title"] != "ESA9100xxx 网页手册" {
		s.T().Logf("doc 实际字段: %v", docMap)
	}
	s.Require().Equal("ESA9100xxx 网页手册", docMap["title"], "doc.title 应为网页抽取标题")
	s.Require().NotEqual("ESA9100xxx 网页手册", docMap["file_name"], "file_name 应保持 URL 派生名")
}

// IT-T5 rerank passage：打分文本第一段 = DocTitle（ModelPassage 对齐——
// 请求级 rerank 覆盖指向本地 vLLM /rerank 契约替身，端点记录 documents）。
func (s *KBTitleSuite) TestD_RerankPassageTitlePrefix() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	var rerankDocs []string
	var rerankMu sync.Mutex
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		rerankMu.Lock()
		rerankDocs = req.Documents
		rerankMu.Unlock()
		results := make([]map[string]any, len(req.Documents))
		for i := range req.Documents {
			results[i] = map[string]any{"index": float64(i), "relevance_score": 1.0 - float64(i)*0.1}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	s.T().Cleanup(rerankSrv.Close)

	frame := kbSearchStreamConn(s.Require(), conn, "req-t5-search", map[string]any{
		"kb_id": "it-title-kb", "query": "ESA9100", "top_k": 3,
		"use_generated_questions": false,
		"rerank": map[string]any{
			"api_key": "k", "base_url": rerankSrv.URL, "model": "it-rerank",
		},
	})
	s.Require().True(frame.OK, "rerank 检索应成功: err=%s code=%s", frame.Error, frame.Code)
	rerankMu.Lock()
	docs := append([]string(nil), rerankDocs...)
	rerankMu.Unlock()
	s.Require().NotEmpty(docs, "rerank 端点应收到打分文本")
	s.Require().True(strings.HasPrefix(docs[0], "ESA9100设备手册.md\n"),
		"rerank passage 第一段应为 DocTitle，got %.80s", docs[0])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dial 拨号 /ws（真实 WS 客户端；30.3 套件同款）。
func (s *KBTitleSuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// wsRequest 发一元请求帧并等待同 id 响应帧（media e2e 同款读循环纪律）。
func (s *KBTitleSuite) wsRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	_ = conn.SetReadDeadline(time.Now().Add(itDeadline(30 * time.Second)))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读连接失败: " + err.Error())
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue // 推送帧跳过
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame
	}
}

// searchCollect kb.search.stream 全链封装（复用包级 kbSearchStreamConn——
// 事件先于应答缓冲回放/error 相位失败快返）。disableGQ=true 时请求级关闭
// 生成问题（31.5m KB 级 retrieval 段摘除后 gq 只认请求级覆盖）。
func (s *KBTitleSuite) searchCollect(conn *websocket.Conn, kbID, query string, topK int, withAnswer, disableGQ bool) []map[string]any {
	s.T().Helper()
	params := map[string]any{
		"kb_id": kbID, "query": query, "top_k": topK, "with_answer": withAnswer,
	}
	if disableGQ {
		f := false
		params["use_generated_questions"] = &f
	}
	frame := kbSearchStreamConn(s.Require(), conn,
		fmt.Sprintf("req-search-%d", time.Now().UnixNano()), params)
	s.Require().True(frame.OK, "stream 检索应成功: err=%s code=%s payload=%v",
		frame.Error, frame.Code, frame.Payload)
	rawHits, _ := frame.Payload["hits"].([]any)
	var hits []map[string]any
	for _, h := range rawHits {
		if m, ok := h.(map[string]any); ok {
			hits = append(hits, m)
		}
	}
	return hits
}

// awaitDocStatus 按 file_name 轮询 kb.doc.list 至目标 parse_status
// （awaitKBStatus 按 status 命中任意任务即返回，多文档场景会等错旧任务）。
func (s *KBTitleSuite) awaitDocStatus(conn *websocket.Conn, kbID, fileName, status string, timeout time.Duration) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp := s.wsRequest(conn, fmt.Sprintf("req-doclist-%d", time.Now().UnixNano()), "kb.doc.list", map[string]any{"kb_id": kbID})
		if resp.OK {
			if docs, ok := resp.Payload["docs"].([]any); ok {
				for _, d := range docs {
					doc, _ := d.(map[string]any)
					fn, _ := doc["file_name"].(string)
					st, _ := doc["parse_status"].(string)
					if fn == fileName && st == status {
						return doc
					}
					if fn == fileName && st == "failed" {
						msg, _ := doc["error_msg"].(string)
						s.FailNow("文档解析失败: " + msg)
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.FailNow("轮询超时：文档未达 " + status + ": " + fileName)
	return nil
}

// pickFreePort 取空闲端口。
func (s *KBTitleSuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置。
func (s *KBTitleSuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// awaitKBStatus 轮询 kb.task.progress 至目标状态（30.3 套件同款）。
func (s *KBTitleSuite) awaitKBStatus(conn *websocket.Conn, kbID, status string, timeout time.Duration) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp := s.wsRequest(conn, fmt.Sprintf("req-progress-%d", time.Now().UnixNano()), "kb.task.progress", map[string]any{"kb_id": kbID})
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok {
				for _, t := range tasks {
					task, _ := t.(map[string]any)
					if st, _ := task["status"].(string); st == status {
						return task
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.FailNow("轮询超时：任务未达 " + status)
	return nil
}
