//go:build integration

// Package kbadmin 30.6b 检索测试端点集成测试（gateway 侧真实 WS）。
//
// 跨子系统：swarm/gateway（真实 WS 帧 + kb.* 薄转发 + error_code 透传）+
// swarm/server（E2A 分发）+ swarm/server/kbadmin（SearchService 徽标/过滤/
// 聚合编排）+ core/retrieval（SimpleKnowledgeBase.Retrieve +
// RetrieveMultiKBWithSource 聚合真链）。真实链路：WS 拨号 → 双库上传解析 →
// kb.search.stream 流式检索单库/kb_ids 聚合/软失败/停用过滤/错误分流。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBSearchTestSuite 30.6b gateway 侧真实 WS 全链（检索测试面）。
type KBSearchTestSuite struct {
	KBChunkMgmtSuite // 复用 30.6a harness（embedding 端点/网关装配/WS 助手）
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBSearchTestSuite 套件入口。
func TestKBSearchTestSuite(t *testing.T) {
	suite.Run(t, new(KBSearchTestSuite))
}

// seedKBWithDoc 建库 + 上传解析至 completed，返回 docID。
func (s *KBSearchTestSuite) seedKBWithDoc(conn *websocket.Conn, kbID, name, content string) string {
	resp := s.wsRequest(conn, "req-create-"+kbID, "kb.kb.create", map[string]any{
		"id": kbID, "name": name, "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"retrieval":{"vector_threshold":0,"keyword_threshold":0}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create %s 应成功: %v", kbID, resp.Payload)
	txt := []byte(content)
	up := s.wsRequest(conn, "req-up-"+kbID, "kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": kbID + ".txt",
		"size": len(txt), "file_hash": kbSha256Hex(txt),
	})
	s.Require().True(up.OK, "upload %s 应成功: %v", kbID, up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	const frameSize = 256
	for off := 0; off < len(txt); off += frameSize {
		end := off + frameSize
		if end > len(txt) {
			end = len(txt)
		}
		fr := s.wsRequest(conn, fmt.Sprintf("req-fr-%s-%d", kbID, off), "kb.file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_search_tmp/" + kbID + ".txt",
			"data":            kbB64(txt[off:end]), "final": end >= len(txt),
		})
		s.Require().True(fr.OK, "分帧失败: %v", fr.Payload)
	}
	done := s.wsRequest(conn, "req-done-"+kbID, "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	task := s.awaitKBStatus(conn, kbID, "completed", 60*time.Second)
	docID, _ := task["doc_id"].(string)
	s.Require().NotEmpty(docID)
	return docID
}

// kbSearchStreamSync 包级流式检索同步封装（31.5 收编批）：kb.search.stream 请求 +
// kb.search.event 事件收集至 done/error，合成原同步 kb.search.test 的
// wsFrame 形状（hits/answer/answer_refs 或 OK=false+Code）——套件断言零改动迁移。
func (s *KBSearchTestSuite) kbSearchStreamSync(conn *websocket.Conn, id string, params map[string]any) *wsFrame {
	return kbSearchStreamConn(s.Require(), conn, id, params)
}

// kbSearchStreamConn kbSearchStreamSync 的包级实现（各套件经 Require() 复用）
func kbSearchStreamConn(r *require.Assertions, conn *websocket.Conn, id string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": "kb.search.stream", "params": params}
	payload, err := json.Marshal(req)
	r.NoError(err)
	r.NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	r.NoError(conn.WriteMessage(websocket.TextMessage, payload))
	searchID := ""
	// 事件缓冲：事件帧可能先于应答帧到达（推送 goroutine 与应答写帧无顺序
	// 保证），先收集再按 searchID 归类
	var eventBuf []map[string]any
	deadline := time.Now().Add(itDeadline(300 * time.Second)) // CI 插桩/负载下检索链耗时放大（见 itDeadline）
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			r.FailNow("WS 读连接失败: " + err.Error())
		}
		var envelope map[string]any
		if jsonErr := json.Unmarshal(raw, &envelope); jsonErr != nil {
			continue
		}
		if os.Getenv("KB_DEBUG_RAW") != "" {
			fmt.Printf("[dbg-stream-frame] %.300s\n", raw)
		}
		if envelope["id"] == id {
			if t, _ := envelope["type"].(string); t == "res" || t == "response" || t == "" {
				respPayload, _ := envelope["payload"].(map[string]any)
				if respPayload != nil {
					searchID, _ = respPayload["search_id"].(string)
				}
				// 事件帧可能先于应答帧到达（推送 goroutine 与应答写帧无顺序保证）：
				// 此前缓冲的事件在 searchID 空串时被 drainSearchEvents 的 sid 过滤
				// 全部跳过，res 到达后必须对缓冲回放一次 drain，否则形如
				// KB_NOT_FOUND 这类"只发 started+error、无后续事件"的流会空转
				// 到读超时（CI 慢机偶发挂死，本地快机 res 先到恒绿）。
				if searchID != "" && len(eventBuf) > 0 {
					h, a, rf, em, ec, done := drainSearchEvents(eventBuf, searchID)
					if em != "" || ec != "" {
						return &wsFrame{OK: false, Error: em, Code: ec,
							Payload: map[string]any{"error": em, "error_code": ec}}
					}
					if done {
						return &wsFrame{OK: true, Payload: map[string]any{
							"hits": h, "answer": a, "answer_refs": rf, "search_id": searchID,
						}}
					}
				}
				continue
			}
		}
		if ev, _ := envelope["event"].(string); ev == "kb.search.event" {
			data, _ := envelope["payload"].(map[string]any)
			if data == nil {
				continue
			}
			eventBuf = append(eventBuf, data)
			h, a, rf, em, ec, done := drainSearchEvents(eventBuf, searchID)
			if em != "" || ec != "" {
				return &wsFrame{OK: false, Error: em, Code: ec,
					Payload: map[string]any{"error": em, "error_code": ec}}
			}
			if done {
				return &wsFrame{OK: true, Payload: map[string]any{
					"hits": h, "answer": a, "answer_refs": rf, "search_id": searchID,
				}}
			}
		}
	}
	r.FailNow("kb.search.stream 超时未完成")
	return nil
}

// drainSearchEvents 按流次归集事件缓冲：返回（hits/answer/refs/error/error_code/done）。
// done = 流次终止；事件帧发布为异步扇出可能乱序（实测 done 可先于 hits 到达），
// 终止须同时见过 hits 与 done 相位。
func drainSearchEvents(buf []map[string]any, searchID string) ([]any, string, []any, string, string, bool) {
	hits := []any{}
	answer := ""
	var refs []any
	errMsg := ""
	errCode := ""
	sawDone := false
	sawHits := false
	for _, data := range buf {
		if sid, _ := data["search_id"].(string); sid != searchID {
			continue
		}
		switch phase, _ := data["phase"].(string); phase {
		case "hits":
			sawHits = true
			hits, _ = data["hits"].([]any)
		case "answer_delta":
			d, _ := data["delta"].(string)
			answer += d
		case "done":
			sawDone = true
			if a, ok := data["answer"].(string); ok && a != "" {
				answer = a
			}
			if r, ok := data["refs"].([]any); ok {
				refs = r
			}
		case "error":
			errMsg, _ = data["error"].(string)
			errCode, _ = data["error_code"].(string)
		}
	}
	return hits, answer, refs, errMsg, errCode, (sawDone && sawHits) || errCode != ""
}

// TestSearchTest全链 场景序列（spec 2026-11-29-30.6b §5）：
// 单库 topK → 双库 kb_ids 聚合（KbIDs 并集+同文去重）→ 软失败 →
// 生成问题开关/rerank 参数接收 → 停用过滤 → KB_NOT_FOUND。
func (s *KBSearchTestSuite) TestSearchTest全链() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 两库文档内容完全一致（聚合去重键 = chunk 正文全等，spec §4）
	shared := "知识库检索测试的共享文本段落，双库同文去重聚合断言的数据基础，需要足够长度确保成为独立分块被向量召回，本段同时用于单库命中与聚合来源差异断言。"
	docA := s.seedKBWithDoc(conn, "it-search-a", "检索库A", shared)
	docB := s.seedKBWithDoc(conn, "it-search-b", "检索库B", shared)
	s.Require().NotEmpty(docA)
	s.Require().NotEmpty(docB)

	// ① 单库检索：hits 非空 + mode 级徽标 vector + enabled=true
	resp := s.kbSearchStreamSync(conn, "req-s1", map[string]any{
		"kb_id": "it-search-a", "query": "共享文本段落", "top_k": 5,
	})
	s.Require().True(resp.OK, "单库检索应成功: %v", resp.Payload)
	hits := resp.Payload["hits"].([]any)
	s.Require().NotEmpty(hits)
	h0 := hits[0].(map[string]any)
	s.Require().Equal("hybrid", h0["source"], "默认 index_type 应打 mode 级 hybrid 徽标")
	s.Require().Equal(true, h0["enabled"])

	// ② 双库 kb_ids 聚合：共享文本去重合并 + KbIDs 并集
	resp = s.kbSearchStreamSync(conn, "req-s2", map[string]any{
		"kb_id": "it-search-a", "kb_ids": []string{"it-search-a", "it-search-b"},
		"query": "共享文本段落", "top_k": 10,
	})
	s.Require().True(resp.OK, "聚合检索应成功: %v", resp.Payload)
	aggHits := resp.Payload["hits"].([]any)
	var unionHit map[string]any
	for _, h := range aggHits {
		m := h.(map[string]any)
		if ids, ok := m["kb_ids"].([]any); ok && len(ids) == 2 {
			unionHit = m
		}
	}
	s.Require().NotNil(unionHit, "共享文本应聚合并携带双库 KbIDs: %v", aggHits)

	// ③ 软失败：kb_ids 含未建库 id → 不报错、其余库照常返回
	resp = s.kbSearchStreamSync(conn, "req-s3", map[string]any{
		"kb_id": "it-search-a", "kb_ids": []string{"it-search-a", "it-search-ghost"},
		"query": "共享文本段落", "top_k": 5,
	})
	s.Require().True(resp.OK, "软失败不应报错: %v", resp.Payload)
	s.Require().NotEmpty(resp.Payload["hits"].([]any))

	// ④ 生成问题开关 + rerank 请求级覆盖（31.5b：rerank 迁移至检索测试，
	// 对象三项 = 生效覆盖；端点不可达不影响响应结构——rerank 失败软降级）
	resp = s.kbSearchStreamSync(conn, "req-s4", map[string]any{
		"kb_id": "it-search-a", "query": "共享文本段落", "top_k": 5,
		"use_generated_questions": false,
		"rerank":                  map[string]any{"base_url": "http://127.0.0.1:9", "model": "m", "api_key": "k"},
	})
	s.Require().True(resp.OK, "开关/rerank 参数应被接收: %v", resp.Payload)

	// ⑤ 停用过滤：chunk.update enabled=false → 检索不再出现该块
	list := s.wsRequest(conn, "req-l1", "kb.chunk.list", map[string]any{
		"kb_id": "it-search-a", "doc_id": docA, "offset": 0, "limit": 50,
	})
	s.Require().True(list.OK, "%v", list.Payload)
	chunks := list.Payload["chunks"].([]any)
	s.Require().NotEmpty(chunks)
	first := chunks[0].(map[string]any)
	cid, _ := first["id"].(string)
	rev, _ := first["revision"].(float64)
	up := s.wsRequest(conn, "req-dis", "kb.chunk.update", map[string]any{
		"chunk_id": cid, "kb_id": "it-search-a", "revision": int64(rev), "enabled": false,
	})
	s.Require().True(up.OK, "启停应成功: %v", up.Payload)
	resp = s.kbSearchStreamSync(conn, "req-s5", map[string]any{
		"kb_id": "it-search-a", "query": "共享文本段落", "top_k": 10,
	})
	s.Require().True(resp.OK)
	for _, h := range resp.Payload["hits"].([]any) {
		s.Require().NotEqual(cid, h.(map[string]any)["chunk_id"], "停用块不应出现在检索结果")
	}

	// ⑥ KB_NOT_FOUND：主库不存在
	resp = s.kbSearchStreamSync(conn, "req-s6", map[string]any{
		"kb_id": "it-search-nope", "query": "x", "top_k": 3,
	})
	s.Require().False(resp.OK)
	s.Require().Equal("KB_NOT_FOUND", resp.Code, "业务错误码经 gateway 透传")
}

// TestSearchTest新参数与新响应形状 2026-12-05 spec：rerank_enabled=false（显式
// 跳过 rerank 腿）经 gateway 接收不报错；响应新形状 hits/answer/answer_refs
// 三键齐备（未开 with_answer 时 answer 为空）——LLM 调用链由单测 mock 覆盖，
// 集成面不触发真实模型调用。
func (s *KBSearchTestSuite) TestSearchTest新参数与新响应形状() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	kbID := "it-search-rerank-off"
	s.seedKBWithDoc(conn, kbID, "rerank-off 库",
		"rerank 显式关闭场景的集成检索文本段落，需要足够长度确保成为独立分块被向量召回，用于 rerank_enabled=false 的参数接收与新响应形状断言。")

	resp := s.kbSearchStreamSync(conn, "req-rerank-off", map[string]any{
		"kb_id": kbID, "query": "rerank 显式关闭", "top_k": 3,
		"rerank_enabled": false,
	})
	s.Require().True(resp.OK, "rerank_enabled=false 应接收: %v", resp.Payload)
	hits, _ := resp.Payload["hits"].([]any)
	s.Require().Greater(len(hits), 0, "应有命中")
	_, hasAnswer := resp.Payload["answer"]
	s.Require().True(hasAnswer, "响应应含 answer 键（未开 with_answer 时为空）")
	answer, _ := resp.Payload["answer"].(string)
	s.Require().Empty(answer)
	_, hasRefs := resp.Payload["answer_refs"]
	s.Require().True(hasRefs, "响应应含 answer_refs 键")
}
