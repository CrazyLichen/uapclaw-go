//go:build integration && llm

// kb_answer_format_ark_suite_test.go 检索测试答案格式强制段真链验证
// （2026-12-20 批，偏差 D-KB-T-8——LightRAG 路线：default_kb base 原文不动，
// system 追加 kbAnswerFormatMandate 格式强制段）。
//
// 真链口径：真实 ark chat 模型（models.defaults 驱动 enhanceLLMHook 装配）
// + gateway 真实 WS 拨号 kb.search.stream with_answer=true，断言模型输出
// 遵守格式协议（Markdown 结构 + ### 参考资料 节）。embedding 用 httptest
// 本地端点（网络边界替身，阈值 0 保命中）；key 从环境变量
// ARK_CODING_API_KEY 读取（未注入即 Skip，密钥不落仓库）。
//
// 注意：独立套件不复用 KBTitleSuite 内嵌——内嵌会把其 mock LLM 断言的
// TestA~TestE 一并带跑（真模型下必红，2026-12-20 首跑实证）。
//
//	运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//	  -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//	  -run TestKBAnswerFormatArkSuite -v
package kbadmin

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// KBAnswerFormatArkSuite 答案格式强制段真链套件（独立 harness：gateway WS +
// httptest embedding + ark models.defaults；helper 与 KBTitleSuite 同构）。
type KBAnswerFormatArkSuite struct {
	isuite.BaseIntegrationSuite
	embedURL string
	// agentServer/gwServer 进程内 server 引用：TearDownSuite 必须 Stop
	//（防跨套件消费 goroutine 存活劫持请求——chunk_mgmt 套件同款纪律）
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	wsPort      int
	dataDir     string
	origWd      string
	envBackup   [][3]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBAnswerFormatArkSuite 套件入口。
func TestKBAnswerFormatArkSuite(t *testing.T) {
	suite.Run(t, new(KBAnswerFormatArkSuite))
}

// SetupSuite 独立数据目录 + httptest embedding 端点 + ark models.defaults
// config.yaml + 进程内网关/server。
func (s *KBAnswerFormatArkSuite) SetupSuite() {
	key, ok := arkKey()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过 ark 真模型格式验证用例")
	}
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

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "config"), 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	// ark chat 装配（domain31_enhance_e2e_ark_suite 同款参数：coding plan
	// 网关 OpenAI 兼容协议，doubao-seed-2-1-lite 实测可调）
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        verify_ssl: false
        timeout: 180
        stream_first_chunk_timeout: 150
        stream_idle_timeout: 90
      is_default: true
`, s.dataDir, arkChatModel, key, arkCodingBase)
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
	// 生命周期归 TearDownSuite 显式 Stop（不得挂 5 分钟超时 ctx——见
	// chunk_mgmt_suite 同款注释）
	s.Require().NoError(s.agentServer.Start(s.T().Context()))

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
func (s *KBAnswerFormatArkSuite) TearDownSuite() {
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

// TestArk真链_答案格式强制 真实 ark chat 回答遵守格式协议：
// ①with_answer 流式出答案；②答案含 Markdown 结构标记；③含 `### 参考资料`
// 固定节；④answer_refs 契约不变。答案全文落测试日志供人工复核。
func (s *KBAnswerFormatArkSuite) TestArk真链_答案格式强制() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 建库（embedding 指本地端点，阈值 0 保命中——KBTitle TestA 同款口径）
	resp := s.wsRequest(conn, "req-afmt-create", "kb.kb.create", map[string]any{
		"id": "it-afmt-kb", "name": "答案格式验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"retrieval":{"vector_threshold":0,"keyword_threshold":0}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "kb.kb.create 应成功: %v", resp.Payload)

	// 上传结构化文档（多段落多要点，给模型足够素材组织结构化答案）
	txt := []byte("# 需求模板\n\n本需求模板用于统一团队的需求录入格式。\n\n## 背景与目标\n\n需求模板的背景是各团队录入格式不一致，目标是统一字段与验收标准。\n\n## 字段说明\n\n需求模板包含背景、目标、验收标准三部分。背景描述项目动因，目标描述可量化结果，验收标准描述交付判定条件。\n\n## 使用流程\n\n第一步按模板填写背景与目标；第二步由评审人核对验收标准；第三步归档并同步至任务看板。")
	up := s.wsRequest(conn, "req-afmt-upload", "kb.doc.upload", map[string]any{
		"kb_id": "it-afmt-kb", "file_name": "需求模板说明.md",
		"size": len(txt), "file_hash": kbSha256Hex(txt),
	})
	s.Require().True(up.OK, "kb.doc.upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	fr := s.wsRequest(conn, "req-afmt-chunk", "kb.file.upload_chunk", map[string]any{
		"upload_id": upload["upload_id"].(string), "resolved_path": upload["resolved_path"].(string),
		"target_rel_path": "kb_afmt_tmp/需求模板说明.md",
		"data":            kbB64(txt), "final": true,
	})
	s.Require().True(fr.OK, "分帧落盘失败: %v", fr.Payload)
	done := s.wsRequest(conn, "req-afmt-complete", "kb.file.upload_complete", map[string]any{"upload_id": upload["upload_id"].(string)})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	task := s.awaitKBStatus(conn, "it-afmt-kb", "completed", itDeadline(120*time.Second))
	s.Require().NotEmpty(task["doc_id"])

	// kb.search.stream with_answer=true：真实 ark chat 流式出答案
	frame := kbSearchStreamConn(s.Require(), conn,
		fmt.Sprintf("req-afmt-%d", time.Now().UnixNano()),
		map[string]any{"kb_id": "it-afmt-kb", "query": "需求模板的使用流程是什么", "top_k": 5, "with_answer": true})
	s.Require().True(frame.OK, "stream 应成功: %v %v", frame.Error, frame.Code)

	answer, _ := frame.Payload["answer"].(string)
	s.Require().NotEmpty(answer, "with_answer 真链应返回答案")
	s.T().Logf("ark 答案全文:\n%s", answer)

	// ① Markdown 结构标记：标题/加粗/列表至少其一（MUST use Markdown 强制段）
	hasStructure := strings.Contains(answer, "#") ||
		strings.Contains(answer, "**") ||
		strings.Contains(answer, "\n- ") || strings.Contains(answer, "\n1. ")
	s.Require().True(hasStructure, "答案应含 Markdown 结构标记（标题/加粗/列表）: %s", answer)

	// ② 固定参考资料节（格式强制段第三条）
	s.Require().Contains(answer, "### 参考资料", "答案应以 ### 参考资料 节收尾")

	// ③ 参考资料 entry 形态（软断言：n 为命中序号；模型偶发变体只记日志不判红）
	if !strings.Contains(answer, "- [1]") {
		s.T().Logf("参考资料条目未按 - [n] 形态输出（记录不判红）")
	}

	// ④ refs 契约不变
	refs, _ := frame.Payload["answer_refs"].([]any)
	s.Require().NotEmpty(refs, "answer_refs 契约不变")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dial 拨号 /ws（真实 WS 客户端）。
func (s *KBAnswerFormatArkSuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// wsRequest 发一元请求帧并等待同 id 响应帧（KBTitle 套件同款读循环纪律）。
func (s *KBAnswerFormatArkSuite) wsRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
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

// pickFreePort 取空闲端口。
func (s *KBAnswerFormatArkSuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置。
func (s *KBAnswerFormatArkSuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// awaitKBStatus 轮询 kb.task.progress 至目标状态。
func (s *KBAnswerFormatArkSuite) awaitKBStatus(conn *websocket.Conn, kbID, status string, timeout time.Duration) map[string]any {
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
