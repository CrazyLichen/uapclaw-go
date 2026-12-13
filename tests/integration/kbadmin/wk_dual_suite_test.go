//go:build integration

// Package kbadmin 检索测试真链 E2E + WeKnora 官方 dataset 对拍（2026-12-05
// 检索测试对齐批验收）。真实链：gateway WS 拨号 → ark coding-plan 真 embedding
// 入库（WeKnora dataset/samples corpus 4 段逐篇上传）→ kb.search.test（
// with_answer=true）→ deepseek-v4.1-flash 真答案渲染 → 命中与答案对拍
// WK 官方 qrels/参考答案。
//
//	运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//	  -tags "sqlite_fts5 test integration" ./tests/integration/kbadmin/ \
//	  -run TestKBSearchWeKnoraDualSuite -v
//
// key 未注入 → Skip（与 ark 套件同口径）。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBSearchWeKnoraDualSuite 真链 E2E + WK 对拍套件（复用 30.6a harness）。
type KBSearchWeKnoraDualSuite struct {
	KBSearchTestSuite
	// dualHits/dualAnswer kb.search.event 收集缓存（search_id → 数据）
	dualHits   map[string][]any
	dualAnswer map[string]string
}

// TestKBSearchWeKnoraDualSuite 套件入口。
func TestKBSearchWeKnoraDualSuite(t *testing.T) {
	suite.Run(t, new(KBSearchWeKnoraDualSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dualBenchmark WeKnora dataset/samples 对拍基准（2026-12-05 导出快照：
// query + corpus 4 段 + qrels 全相关 + WK 官方参考答案）。
var dualBenchmark = struct {
	query   string
	corpus  map[string]string // pid → 正文
	answer  string            // WK 官方参考答案
	answerK []string          // 答案关键词集合（对拍命中数）
}{
	query: "计算机的操作系统有哪些",
	corpus: map[string]string{
		"1": "Mac 操作系统。 Mac OS 是 Apple Macintosh 操作系统的正式名称。 Mac OS 具有图形用户界面 (GUI)，该界面利用窗口、图标和运行在 Macintosh 计算机上的所有应用程序都具有类似的用户界面。",
		"2": "UNIX 是在许多不同类型的计算机上实现的多任务命令行操作系统。因为它既是独立操作系统又是网络操作系统，所以有人称 UNIX 为多用途操作系统。 Linux 是一种流行的、免费的、多任务的 UNIX 类型操作系统。",
		"3": "Ubuntu 和 Mint 是最受欢迎的。如果您想在您的 PC 上安装非 Windows 操作系统并实际使用它，您可能应该选择 Linux。 Linux 是一个类 Unix 操作系统，还有其他开源操作系统，如 FreeBSD。 FreeBSD 是另一种类 Unix 操作系统。",
		"4": "DOS - 磁盘操作系统 - 个人计算机的首批操作系统之一。当您打开计算机时，您看到的只是看起来像 c:\\> 的命令提示符。您必须在命令提示符下键入所有命令，这些命令可能类似于 c:\\>wp\\wp.exe。这称为命令行界面。",
	},
	answer:  "计算机的操作系统有 UNIX、Linux、FreeBSD、Mac OS 和 DOS。",
	answerK: []string{"UNIX", "Linux", "FreeBSD", "Mac OS", "DOS"},
}

// setupDualRealLLM 真答案渲染装配（生产同路径）：向 harness config.yaml 注入
// models.defaults（ark coding-plan deepseek-v4.1-flash）——kb.search.test 的
// with_answer 走 resolveEnhanceLLM → config.GetDefaultModels 真实读取。
func (s *KBSearchWeKnoraDualSuite) setupDualRealLLM() {
	key := strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY"))
	s.Require().NotEmpty(key, "ARK_CODING_API_KEY 未注入")
	dataDir := os.Getenv("UAPCLAW_DATA_DIR")
	s.Require().NotEmpty(dataDir, "harness 数据目录未设置")
	cfgPath := filepath.Join(dataDir, "config", "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	s.Require().NoError(err)
	yaml := strings.Replace(string(raw), "defaults: []", fmt.Sprintf(`defaults:
    - alias: "wk-dual-model"
      is_default: true
      model_client_config:
        model_name: "deepseek-v4.1-flash"
        api_base: "https://ark.cn-beijing.volces.com/api/coding/v3"
        api_key: %q
        client_provider: "OpenAI"
        timeout: 120`, key), 1)
	s.Require().NoError(os.WriteFile(cfgPath, []byte(yaml), 0o644))
}

// seedDualDoc 上传单文档（复用套件分帧上传链；KB 已由 seedDualDocs 以 ark
// embedding 建好——search_test_suite 的 seedKBWithDoc 内嵌 create 用假端点，不可复用）。
func (s *KBSearchWeKnoraDualSuite) seedDualDoc(conn *websocket.Conn, kbID, name, content string) {
	txt := []byte(content)
	up := s.wsRequest(conn, "req-up-"+name, "kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": name,
		"size": len(txt), "file_hash": kbSha256Hex(txt),
	})
	s.Require().True(up.OK, "upload %s 应成功: %v", name, up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	const frameSize = 256
	for off := 0; off < len(txt); off += frameSize {
		end := off + frameSize
		if end > len(txt) {
			end = len(txt)
		}
		fr := s.wsRequest(conn, fmt.Sprintf("req-fr-%s-%d", name, off), "kb.file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_search_tmp/" + name,
			"data":            kbB64(txt[off:end]), "final": end >= len(txt),
		})
		s.Require().True(fr.OK, "分帧失败: %v", fr.Payload)
	}
	done := s.wsRequest(conn, "req-done-"+name, "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	// 上传完成即返回（解析异步）；完成态在 seedDualDocs 尾部统一等待
	_ = done
}

// seedDualDocs 建库（ark 真 embedding + sqlite provider）+ 逐段上传（一段一文档，对齐 corpus pid）。
func (s *KBSearchWeKnoraDualSuite) seedDualDocs(conn *websocket.Conn, kbID string) {
	embKey := strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY"))
	embJSON := fmt.Sprintf(`{"provider":"openai","model_name":"doubao-embedding-vision-251215","base_url":"https://ark.cn-beijing.volces.com/api/coding/v3","api_key":%q}`, embKey)
	cfgJSON := fmt.Sprintf(`{"embedding":%s,"store":{"provider":"sqlite"}}`, embJSON)
	resp := s.wsRequest(conn, "req-dual-create", "kb.kb.create", map[string]any{
		"id": kbID, "name": "WK对拍库", "type": "document", "config_json": cfgJSON,
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)
	names := make([]string, 0, len(dualBenchmark.corpus))
	for pid, text := range dualBenchmark.corpus {
		name := fmt.Sprintf("wk-corpus-%s.txt", pid)
		names = append(names, name)
		s.seedDualDoc(conn, kbID, name, text)
	}
	// 等全部文档 completed 再检索（awaitKBStatus 是首条匹配——4 文档并发解析
	// 时任一 completed 即放行，检索会打在其余文档未入库的时点上，产生
	// "找不到 UNIX"式的召回漂移。按 file_name 精确对齐逐个确认）
	s.awaitAllDocsCompleted(conn, kbID, names)
}

// awaitAllDocsCompleted 逐文档精确等待 completed（对齐 chunking 套件
// awaitDocCompleted 语义：按 file_name 匹配，不受多任务并存干扰）。
func (s *KBSearchWeKnoraDualSuite) awaitAllDocsCompleted(conn *websocket.Conn, kbID string, names []string) {
	pending := make(map[string]bool, len(names))
	for _, n := range names {
		pending[n] = true
	}
	deadline := time.Now().Add(itDeadline(180 * time.Second))
	for time.Now().Before(deadline) {
		if resp := s.wsRequest(conn, fmt.Sprintf("poll-dual-%d", time.Now().UnixNano()), "kb.doc.list", map[string]any{"kb_id": kbID}); resp.OK {
			if docs, ok := resp.Payload["docs"].([]any); ok {
				for _, d := range docs {
					dd, _ := d.(map[string]any)
					fn, _ := dd["file_name"].(string)
					st, _ := dd["parse_status"].(string)
					if pending[fn] && st == "completed" {
						delete(pending, fn)
					}
				}
			}
		}
		if len(pending) == 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.FailNow(fmt.Sprintf("轮询超时：文档未全部完成，剩余 %v", pending))
}

// wsSearchStream 发 kb.search.stream 并在同一连接收集 kb.search.event 帧
// 直至 done/error（返回 search_id；帧格式 {"event":"kb.search.event","payload":{...}}）
func (s *KBSearchWeKnoraDualSuite) wsSearchStream(conn *websocket.Conn, id string, params map[string]any) string {
	s.dualHits = map[string][]any{}
	s.dualAnswer = map[string]string{}
	req := map[string]any{"type": "req", "id": id, "method": "kb.search.stream", "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	deadline := time.Now().Add(itDeadline(180 * time.Second))
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读连接失败: " + err.Error())
		}
		var envelope map[string]any
		if jsonErr := json.Unmarshal(raw, &envelope); jsonErr != nil {
			continue
		}
		// 应答帧：跳过（search_id 从 done 事件取）
		if envelope["id"] == id {
			if t, _ := envelope["type"].(string); t == "res" || t == "response" || t == "" {
				continue
			}
		}
		// 事件帧：按 search_id 归集直至 done/error
		if ev, _ := envelope["event"].(string); ev == "kb.search.event" {
			data, _ := envelope["payload"].(map[string]any)
			if data == nil {
				continue
			}
			sid, _ := data["search_id"].(string)
			phase, _ := data["phase"].(string)
			switch phase {
			case "hits":
				hl, _ := data["hits"].([]any)
				s.dualHits[sid] = hl
			case "answer_delta":
				d, _ := data["delta"].(string)
				s.dualAnswer[sid] += d
			case "done":
				return sid
			case "error":
				msg, _ := data["error"].(string)
				s.FailNow("检索流式 error 事件: " + msg)
			}
		}
	}
	// deadline 兜底：超时未收到 done 视为失败（panic 终止本 goroutine，suite 标失败）
	panic("kb.search.stream 未在超时前收到 done 事件")
}

// TestWeKnoraDataset对拍 全链：4 段真 embedding 入库 → WS kb.search.stream
// with_answer → 命中对拍 qrels + 答案对拍 WK 官方参考答案关键词。
func (s *KBSearchWeKnoraDualSuite) TestWeKnoraDataset对拍() {
	if strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY")) == "" {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过 WK 对拍真链用例")
	}
	s.setupDualRealLLM()

	conn := s.dial()
	defer func() { _ = conn.Close() }()

	kbID := "it-wk-dual-kb"
	s.seedDualDocs(conn, kbID)

	// WS 入口发流式检索（with_answer=true；kb.search.stream 应答回 search_id，
	// 结果经 kb.search.event 事件帧推送——收集至 done）
	// KB_DUAL_TOP_K / KB_DUAL_RERANK 可覆盖默认（默认 rerank 走 harness 桩端点）
	topK := 5
	if v := os.Getenv("KB_DUAL_TOP_K"); v != "" {
		fmt.Sscanf(v, "%d", &topK)
	}
	params := map[string]any{
		"kb_id": kbID, "query": dualBenchmark.query, "top_k": topK,
		"use_generated_questions": false, "with_answer": true,
	}
	if os.Getenv("KB_DUAL_RERANK") == "off" {
		params["rerank_enabled"] = false
	}
	searchID := s.wsSearchStream(conn, "req-dual-search", params)
	s.Require().NotEmpty(searchID, "应答应携带 search_id")

	hits := s.dualHits[searchID]
	answer := s.dualAnswer[searchID]
	s.Require().NotEmpty(hits, "应收到带命中的 hits 事件")
	s.Require().NotEmpty(answer, "with_answer=true 应流式收到答案")

	// 对拍 1：命中正文对拍 qrels（4 段全相关 → 命中正文应出自 corpus）
	corpusJoined := ""
	for _, t := range dualBenchmark.corpus {
		corpusJoined += t
	}
	hitInCorpus := 0
	for i, h := range hits {
		hm := h.(map[string]any)
		text, _ := hm["text"].(string)
		inCorpus := strings.Contains(corpusJoined, strings.TrimSpace(text))
		s.T().Logf("hit#%d in_corpus=%v score=%v text=%.60s", i, inCorpus, hm["score"], text)
		if inCorpus {
			hitInCorpus++
		}
	}
	s.Require().Equal(len(hits), hitInCorpus, "全部命中应出自 WK corpus（qrels 全相关）")

	// 对拍 2：答案对拍 WK 官方参考答案关键词（≥3/5 命中，deepseek 答案形态容忍）
	kHit := 0
	for _, kw := range dualBenchmark.answerK {
		if strings.Contains(answer, kw) {
			kHit++
		}
	}
	s.T().Logf("WK参考答案: %s\nGO答案: %s\n关键词命中 %d/5", dualBenchmark.answer, answer, kHit)
	s.Require().GreaterOrEqual(kHit, 3, "答案应覆盖 WK 参考答案关键词至少 3/5")
}
