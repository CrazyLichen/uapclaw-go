//go:build integration

// Package kbadmin 30.6a 分块管理端点集成测试（gateway 侧真实 WS）。
//
// 跨子系统：swarm/gateway（AppGatewayServer 真实 WS 帧 + kb.* 薄转发）+
// swarm/server（E2A 分发 + HandleKBRequest 前缀分支）+ swarm/server/kbadmin
// （ChunkService 乐观锁/revision 台账 + ChunkDAO）+ core/retrieval/indexing
// （ChromaBleveIndexer chunk 级操作真链 + TextChunker 试切）。真实链路：
// 客户端 WS 拨号 /ws → kb.kb.create → 分帧上传 txt → 解析完成 →
// kb.chunk.list/update/revisions/revert/delete + kb.chunker.preview。
// embedding 用 httptest 本地端点（网络边界替身）；禁替身：不 mock 被测子系统。
package kbadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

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

// KBChunkMgmtSuite 30.6a gateway 侧真实 WS 全链（分块管理面）。
type KBChunkMgmtSuite struct {
	isuite.BaseIntegrationSuite
	embedURL  string
	rerankURL string
	// agentServer/gwServer 进程内 server 引用：TearDownSuite 必须 Stop，
	// 否则前一套件的消费 goroutine（dispatchRobotMessages/StartRecovery/
	// ParseWorker 等）跨套件存活并与新套件 server 并存，间歇性劫持/拖死
	// 请求（2026-12-13 CI 与本地全包跑均实证：WS 读 30s/300s 打满假红）
	agentServer    *server.AgentServer
	gwServer       *gateway.AppGatewayServer
	rerankHits     int
	rerankTextLens []int
	wsPort         int
	dataDir        string
	origWd         string
	envBackup      [][3]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBChunkMgmtSuite 套件入口。
func TestKBChunkMgmtSuite(t *testing.T) {
	suite.Run(t, new(KBChunkMgmtSuite))
}

// SetupSuite 隔离数据目录 + embedding 端点 + 进程内网关/server（30.3 套件同构）。
func (s *KBChunkMgmtSuite) SetupSuite() {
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

	// 31.5a：rerank 端点（网络边界替身，vLLM /rerank 契约）——按文档序给分，
	// 首文档最高（命中计数供 rerank 真触发断言）
	s.rerankHits = 0
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.rerankHits++
		var req struct {
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		lens := make([]int, len(req.Documents))
		for i, d := range req.Documents {
			lens[i] = len([]rune(d))
		}
		s.rerankTextLens = lens
		results := make([]map[string]any, len(req.Documents))
		for i := range req.Documents {
			results[i] = map[string]any{"index": float64(i), "relevance_score": 1.0 - float64(i)*0.1}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	s.T().Cleanup(rerankSrv.Close)
	s.rerankURL = rerankSrv.URL

	s.dataDir = filepath.Join(os.Getenv("KB_DEBUG_DIR"), s.T().Name())
	if s.dataDir == filepath.Join("", s.T().Name()) {
		// 不用 s.T().TempDir()：chroma/sqlite 有异步落盘协程，TempDir 的
		// RemoveAll 在 TearDown 后仍可能与写盘竞速（CI 实证「directory
		// not empty」）；改用非登记目录 + TearDown 兜底删除
		dir, err := os.MkdirTemp("", "kbchunk-mgmt-*")
		s.Require().NoError(err)
		s.dataDir = dir
	}
	_ = os.MkdirAll(s.dataDir, 0o755)
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	// sqlite provider 真链前提：vec0.so 按 cwd 相对路径解析（lite.ResolveVec0Path
	// 首选 <cwd>/third_party/...），symlink 指回仓库根（30.6a sqlite 补齐）
	if _, err := os.Stat(filepath.Join(s.dataDir, "third_party")); err != nil {
		_, file, _, _ := runtime.Caller(0)
		repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))
		_ = os.Symlink(repoRoot, filepath.Join(s.dataDir, "repo_root"))
		s.Require().NoError(os.Symlink(filepath.Join(repoRoot, "third_party"),
			filepath.Join(s.dataDir, "third_party")))
	}
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "config"), 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: k-embed
  embed_base_url: %s
  embed_model: test-embed
rerank:
  api_key: k-rerank
  base_url: %s
  model: test-rerank
models:
  defaults: []
`, s.dataDir, s.embedURL, s.rerankURL)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dataDir, "config", "config.yaml"), []byte(yaml), 0o644))

	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	// 重置持久化检查点器：全局 defaultCheckpointer 绑定的是首个套件的旧目录
	// SQLite，旧目录被 TearDown 删除后 gorm 空重建 + tableCreated 标志跳过建表
	// → 心跳/会话 dump 报 "no such table: kv_store"/"disk I/O error"，残留会话
	// 持续写已删除库（2026-12-13 kbadmin 全包跑实证：红跑 11 条 kv 错、绿跑 0 条；
	// adapter 包 2026-12-06 同款，见 ResetPersistentCheckpointer 注释。Python 侧
	// 经 pytest 每测试子进程隔离规避，Go 进程内多套件复用须在重定向数据目录后
	// 显式重置）。
	adapter.ResetPersistentCheckpointer()
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)
	cfg, err := config.New("")
	s.Require().NoError(err)
	_, loadErr := cfg.Load()
	s.Require().NoError(loadErr)
	agentServer := server.NewAgentServer(cfg, tr)
	// ⚠️ 不得用 s.Ctx 启动：BaseIntegrationSuite.Ctx 是 5 分钟超时 ctx，
	// AgentServer.Start 会把消费循环挂在其上——CI 覆盖率插桩下单套件轻松
	// 超 5 分钟（实证 421s/358s），到点消费循环静默退出，网关仍收请求
	// 转发进死通道，剩余用例全部 WS 读超时假红。生命周期归 TearDownSuite
	// 的显式 Stop 管，与套件时长解耦。
	s.Require().NoError(agentServer.Start(context.Background()))
	s.agentServer = agentServer

	s.wsPort = s.pickFreePort()
	s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
	pathutil.ResetCache()

	gwServer, err := gateway.NewAppGatewayServer(cfg, agentClient)
	s.Require().NoError(err)
	s.Require().NoError(gwServer.Start(context.Background()))
	s.gwServer = gwServer
	s.Require().NoError(kbWaitTCPReady(s.wsPort, 5*time.Second))
}

// TearDownSuite 停止本套件 server（防跨套件 goroutine 泄漏）并还原工作目录与域单例。
func (s *KBChunkMgmtSuite) TearDownSuite() {
	// 先停 server 再清环境：老 server 的消费循环若存活，会与新套件
	// server 并存抢响应（dump 实证两代 dispatchRobotMessages/StartRecovery 并存）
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
	// 非 KB_DEBUG_DIR 时兜底删除隔离目录（异步落盘仍在写也尽力清，
	// 失败不影响测试结论；CI 机器不留垃圾）
	if s.dataDir != filepath.Join(os.Getenv("KB_DEBUG_DIR"), s.T().Name()) {
		_ = os.RemoveAll(s.dataDir)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestChunkMgmt全链 场景序列（spec 2026-11-29-30.6a §9 全部断言点）：
// 建 KB → 上传解析 → list 正文回查 → update（正常+冲突+换文真验证）→
// revisions → revert → 启停 → delete → preview 无状态 → sqlite provider 不支持。
func (s *KBChunkMgmtSuite) TestChunkMgmt全链() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// ① 建 KB（embedding 指向本地端点）
	resp := s.wsRequest(conn, "req-create", "kb.kb.create", map[string]any{
		"id": "it-chunk-kb", "name": "分块集成库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "kb.kb.create 应成功: %v", resp.Payload)

	// ① 分帧上传小 txt 并解析至 completed
	txt := []byte("知识库管理面的分块管理集成测试内容。第一段讲乐观锁编辑与版本回滚的设计要点。" +
		"第二段讲启停开关与检索过滤的语义边界。第三段讲正文回查与台账分层的数据契约。" +
		"第四段补足长度确保切分出多个分块，块管理端点依赖已完成的解析产物。")
	up := s.wsRequest(conn, "req-upload", "kb.doc.upload", map[string]any{
		"kb_id": "it-chunk-kb", "file_name": "chunk_mgmt.txt",
		"size": len(txt), "file_hash": kbSha256Hex(txt),
	})
	s.Require().True(up.OK, "kb.doc.upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)

	const frameSize = 256
	for off := 0; off < len(txt); off += frameSize {
		end := off + frameSize
		if end > len(txt) {
			end = len(txt)
		}
		final := end >= len(txt)
		fr := s.wsRequest(conn, fmt.Sprintf("req-chunk-%d", off), "kb.file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_chunk_mgmt_tmp/chunk_mgmt.txt",
			"data":            kbB64(txt[off:end]), "final": final,
		})
		s.Require().True(fr.OK, "分帧 %d 落盘失败: %v", off, fr.Payload)
	}
	done := s.wsRequest(conn, "req-complete", "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	task := s.awaitKBStatus(conn, "it-chunk-kb", "completed", itDeadline(60*time.Second))
	docID, _ := task["doc_id"].(string)
	s.Require().NotEmpty(docID)

	// ② kb.chunk.list 正文回查：chunk 数>0、text 非空、enabled=true
	resp = s.wsRequest(conn, "req-list", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK, "chunk.list 应成功: %v", resp.Payload)
	chunks := resp.Payload["chunks"].([]any)
	s.Require().NotEmpty(chunks, "解析产物应有 chunk")
	first := chunks[0].(map[string]any)
	chunkID, _ := first["id"].(string)
	s.Require().NotEmpty(chunkID)
	originalText, _ := first["text"].(string)
	s.Require().NotEmpty(originalText, "正文应从向量库回查非空")
	s.Require().Equal(true, first["enabled"])

	// ④ 冲突在前：带错误 revision → CHUNK_REVISION_CONFLICT + latest_revision
	resp = s.wsRequest(conn, "req-conflict", "kb.chunk.update", map[string]any{
		"chunk_id": chunkID, "kb_id": "it-chunk-kb", "text": "错误版本正文", "revision": 99,
	})
	s.Require().False(resp.OK)
	s.Require().Equal("CHUNK_REVISION_CONFLICT", resp.Code, "业务错误码经 gateway code 透传")
	s.Require().EqualValues(1, resp.Payload["latest_revision"], "冲突附最新 revision")

	// ③ update 正常：revision 1 → 2
	resp = s.wsRequest(conn, "req-update", "kb.chunk.update", map[string]any{
		"chunk_id": chunkID, "kb_id": "it-chunk-kb", "text": "编辑后的分块正文内容", "revision": 1,
	})
	s.Require().True(resp.OK, "update 应成功: %v", resp.Payload)
	chunk := resp.Payload["chunk"].(map[string]any)
	s.Require().EqualValues(2, chunk["revision"])

	// ⑤ 换文真验证：list 回查新文（向量库真替换）
	resp = s.wsRequest(conn, "req-list2", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK)
	found := false
	for _, c := range resp.Payload["chunks"].([]any) {
		cm := c.(map[string]any)
		if cm["id"] == chunkID {
			found = true
			s.Require().Equal("编辑后的分块正文内容", cm["text"], "向量库应已换文")
		}
	}
	s.Require().True(found)

	// ⑥ revisions：编辑前快照在列
	resp = s.wsRequest(conn, "req-revs", "kb.chunk.revisions", map[string]any{"chunk_id": chunkID})
	s.Require().True(resp.OK, "revisions 应成功: %v", resp.Payload)
	revs := resp.Payload["revisions"].([]any)
	s.Require().Len(revs, 1)
	rev := revs[0].(map[string]any)
	s.Require().Contains(rev["content_json"], originalText, "快照应含编辑前正文")

	// ⑦ revert：target_revision=1 → revision 递增、正文回旧文
	resp = s.wsRequest(conn, "req-revert", "kb.chunk.revert", map[string]any{
		"chunk_id": chunkID, "target_revision": 1,
	})
	s.Require().True(resp.OK, "revert 应成功: %v", resp.Payload)
	chunk = resp.Payload["chunk"].(map[string]any)
	s.Require().EqualValues(3, chunk["revision"], "回滚等效一次编辑，revision 继续递增")
	resp = s.wsRequest(conn, "req-list3", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK)
	for _, c := range resp.Payload["chunks"].([]any) {
		cm := c.(map[string]any)
		if cm["id"] == chunkID {
			s.Require().Equal(originalText, cm["text"], "正文应回到旧文")
		}
	}

	// ⑧ 启停：enabled=false → list 标记停用（正文不变）
	resp = s.wsRequest(conn, "req-disable", "kb.chunk.update", map[string]any{
		"chunk_id": chunkID, "kb_id": "it-chunk-kb", "revision": 3, "enabled": false,
	})
	s.Require().True(resp.OK, "启停应成功: %v", resp.Payload)
	resp = s.wsRequest(conn, "req-list4", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK)
	for _, c := range resp.Payload["chunks"].([]any) {
		cm := c.(map[string]any)
		if cm["id"] == chunkID {
			s.Require().Equal(false, cm["enabled"])
			s.Require().NotEmpty(cm["text"], "启停不改正文")
		}
	}

	// ⑨ delete：list 不再含该块；revisions 仍可查（历史保留）
	resp = s.wsRequest(conn, "req-delete", "kb.chunk.delete", map[string]any{"chunk_id": chunkID})
	s.Require().True(resp.OK, "delete 应成功: %v", resp.Payload)
	resp = s.wsRequest(conn, "req-list5", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK)
	for _, c := range resp.Payload["chunks"].([]any) {
		s.Require().NotEqual(chunkID, c.(map[string]any)["id"], "已删块不应再出现")
	}
	resp = s.wsRequest(conn, "req-revs2", "kb.chunk.revisions", map[string]any{"chunk_id": chunkID})
	s.Require().True(resp.OK, "删除后历史应保留可查: %v", resp.Payload)
	s.Require().Len(resp.Payload["revisions"].([]any), 3, "三次变更（编辑/回滚/启停）各留一条快照")

	// ⑩ chunker.preview：无状态试切（多块返回；台账不变由本套件 KB 无新 chunk 佐证）
	resp = s.wsRequest(conn, "req-preview", "kb.chunker.preview", map[string]any{
		"text":       "试切内容一。试切内容二。试切内容三。试切内容四。试切内容五。试切内容六。",
		"chunk_size": 20, "chunk_overlap": 2,
	})
	s.Require().True(resp.OK, "preview 应成功: %v", resp.Payload)
	s.Require().Greater(len(resp.Payload["chunks"].([]any)), 1, "长文本应切出多块")
	resp = s.wsRequest(conn, "req-list6", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-kb", "doc_id": docID, "offset": 0, "limit": 50,
	})
	s.Require().True(resp.OK)
	s.Require().Equal(len(chunks)-1, len(resp.Payload["chunks"].([]any)), "试切不落台账")
}

// TestChunkMgmt_sqliteProvider真链 sqlite provider KB 的 chunk 管理真链可用
// （30.6a sqlite ChunkEditor 补齐后原 CHUNK_OP_UNSUPPORTED 断言失效——
// 上传解析 → list 正文回查 → update 编辑 → 启停全链 sqlite 真库往返）
func (s *KBChunkMgmtSuite) TestChunkMgmt_sqliteProvider真链() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "req-create-sq", "kb.kb.create", map[string]any{
		"id": "it-chunk-sq", "name": "分块集成库sqlite", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},`+
			`"store":{"provider":"sqlite"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "sqlite KB 创建应成功: %v", resp.Payload)

	// 上传小 txt 解析至 completed
	txt := []byte("sqlite provider 分块管理真链集成测试内容，需要足够长度确保切分出独立分块供编辑链操作。")
	up := s.wsRequest(conn, "req-up-sq", "kb.doc.upload", map[string]any{
		"kb_id": "it-chunk-sq", "file_name": "sq.txt",
		"size": len(txt), "file_hash": kbSha256Hex(txt),
	})
	s.Require().True(up.OK, "%v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	fr := s.wsRequest(conn, "req-fr-sq", "kb.file.upload_chunk", map[string]any{
		"upload_id": upload["upload_id"].(string), "resolved_path": upload["resolved_path"].(string),
		"target_rel_path": "kb_sq_tmp/sq.txt",
		"data":            kbB64(txt), "final": true,
	})
	s.Require().True(fr.OK, "%v", fr.Payload)
	done := s.wsRequest(conn, "req-done-sq", "kb.file.upload_complete", map[string]any{"upload_id": upload["upload_id"].(string)})
	s.Require().True(done.OK, "%v", done.Payload)
	task := s.awaitKBStatus(conn, "it-chunk-sq", "completed", itDeadline(60*time.Second))
	docID, _ := task["doc_id"].(string)
	s.Require().NotEmpty(docID)

	// list 正文回查（sqlite Get 真链）
	list := s.wsRequest(conn, "req-list-sq", "kb.chunk.list", map[string]any{
		"kb_id": "it-chunk-sq", "doc_id": docID, "offset": 0, "limit": 10,
	})
	s.Require().True(list.OK, "%v", list.Payload)
	chunks := list.Payload["chunks"].([]any)
	s.Require().NotEmpty(chunks)
	first := chunks[0].(map[string]any)
	cid, _ := first["id"].(string)
	s.Require().NotEmpty(first["text"], "sqlite 正文回查应非空")

	// update 编辑真链
	rev, _ := first["revision"].(float64)
	uresp := s.wsRequest(conn, "req-upd-sq", "kb.chunk.update", map[string]any{
		"chunk_id": cid, "kb_id": "it-chunk-sq", "text": "sqlite 编辑后正文", "revision": int64(rev),
	})
	s.Require().True(uresp.OK, "sqlite update 应真链可用: %v %s", uresp.Payload, uresp.Error)
	updated := uresp.Payload["chunk"].(map[string]any)
	s.Require().EqualValues(2, updated["revision"])

	// 启停真链
	rev2, _ := updated["revision"].(float64)
	dis := s.wsRequest(conn, "req-dis-sq", "kb.chunk.update", map[string]any{
		"chunk_id": cid, "kb_id": "it-chunk-sq", "revision": int64(rev2), "enabled": false,
	})
	s.Require().True(dis.OK, "%v", dis.Payload)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dial 拨号 /ws（真实 WS 客户端）。
func (s *KBChunkMgmtSuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// wsRequest 发一元请求帧并等待同 id 响应帧（30.3 套件同款读循环纪律）。
func (s *KBChunkMgmtSuite) wsRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	_ = conn.SetReadDeadline(time.Now().Add(itDeadline(30 * time.Second)))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			// 超时诊断（30.6c 挂死排查沉淀）：全量 goroutine 栈打到测试输出，
			// 复现分发层阻塞时可直接定位（配合 -v 运行）
			buf := make([]byte, 1<<19)
			n := runtime.Stack(buf, true)
			s.T().Logf("WS 超时全栈:\n%s", buf[:n])
			s.FailNow("WS 读连接失败: " + err.Error())
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			s.T().Logf("[frame-skip] 解析失败: %.120s", string(raw))
			continue
		}
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			s.T().Logf("[frame-skip] 推送帧 type=%s method=%s id=%v %.80s", t, envelope["method"], envelope["id"], string(raw))
			continue // 推送帧跳过
		}
		if envelope["id"] != id {
			s.T().Logf("[frame-skip] id 不匹配 期望=%s 实际=%v type=%s", id, envelope["id"], envelope["type"])
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if os.Getenv("KB_DEBUG_RAW") != "" {
			s.T().Logf("[raw-frame] %.300s", string(raw))
		}
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame
	}
}

// awaitKBStatus 轮询 kb.task.progress 至目标状态。
func (s *KBChunkMgmtSuite) awaitKBStatus(conn *websocket.Conn, kbID, status string, timeout time.Duration) map[string]any {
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
	// 超时诊断：回放最后一次任务终态
	diag := s.wsRequest(conn, fmt.Sprintf("req-diag-%d", time.Now().UnixNano()), "kb.task.progress", map[string]any{"kb_id": kbID})
	s.T().Logf("轮询超时诊断 %s: ok=%v payload=%v", kbID, diag.OK, diag.Payload)
	docDiag := s.wsRequest(conn, fmt.Sprintf("req-diagdoc-%d", time.Now().UnixNano()), "kb.doc.list", map[string]any{"kb_id": kbID})
	s.T().Logf("轮询超时文档诊断 %s: ok=%v payload=%v", kbID, docDiag.OK, docDiag.Payload)
	s.FailNow("轮询超时：任务未达 " + status)
	return nil
}

// awaitTaskStatus 按 task id 精确等待指定终态（区别于 awaitKBStatus 的
// 首条匹配——多任务并存时泛匹配会命中旧任务）。
func (s *KBChunkMgmtSuite) awaitTaskStatus(conn *websocket.Conn, taskID, status string, timeout time.Duration) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp := s.wsRequest(conn, fmt.Sprintf("req-progress-%d", time.Now().UnixNano()), "kb.task.progress", map[string]any{})
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok {
				for _, t := range tasks {
					task, _ := t.(map[string]any)
					if id, _ := task["id"].(string); id == taskID {
						if st, _ := task["status"].(string); st == status {
							return task
						}
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.FailNow("轮询超时：任务未达 " + status + " task_id=" + taskID)
	return nil
}

// pickFreePort 空闲端口。
func (s *KBChunkMgmtSuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置。
func (s *KBChunkMgmtSuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}
