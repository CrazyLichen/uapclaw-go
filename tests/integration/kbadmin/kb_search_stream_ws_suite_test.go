// kb_search_stream_ws_suite_test.go 检索测试流式 WS 全链（31.5 收编批，替代
// 原 kb_task_event_ws_suite——推送扇出面摘除，文档列表改前端自适应轮询）。
// 跨子系统：swarm/gateway（真实 WS 拨号 + kb.* 转发 + kb.search.event 出站帧）+
// kbadmin（kb.search.stream 编排 + emitSearchEvent 通用事件推送）。
// 纯事件路径验收：kb.search.stream 请求回 search_id，同一 WS 连接监听
// kb.search.event 帧（started → hits → done；0 结果不调 LLM，done 无答案）。
//go:build integration

// Package kbadmin 31.5 收编批 检索测试流式 gateway WS 监听集成测试。
//
// 跨子系统：swarm/gateway（真实 WS 拨号 + kb.* 转发 + kb.search.event 出站帧）+
// swarm/server（E2A 分发 + kb 推送桥 wireKBPushOnce/SendPush）+
// swarm/server/kbadmin（kb.search.stream 编排 + emitSearchEvent 通用推送）。
// 禁替身：不 mock 被测子系统；embedding 用 httptest 本地端点（网络边界替身）。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// KBSearchStreamWSSuite gateway 入口 WS 发送 + kb.search.event 监听全链。
type KBSearchStreamWSSuite struct {
	KBChunkMgmtSuite // 复用 30.6a harness（embedding 端点/网关装配/WS 助手）
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBSearchStreamWSSuite 套件入口。
func TestKBSearchStreamWSSuite(t *testing.T) {
	suite.Run(t, new(KBSearchStreamWSSuite))
}

// TestGatewayWS_检索流式事件监听 建库 → kb.search.stream → 同一 WS 连接
// 监听 kb.search.event 帧直至 done（空库 0 命中：started → hits → done，
// 不调 LLM——事件通路本身回归防）。
func (s *KBSearchStreamWSSuite) TestGatewayWS_检索流式事件监听() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 建库（embedding 指向本地 httptest 端点）
	resp := s.wsRequest(conn, "req-ss-create", "kb.kb.create", map[string]any{
		"id": "it-ss-kb", "name": "检索流式库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	// kb.search.stream：应答只回 search_id，结果经 kb.search.event 推送
	searchResp := s.wsRequest(conn, "req-ss-run", "kb.search.stream", map[string]any{
		"kb_id": "it-ss-kb", "query": "任何查询", "top_k": 3, "with_answer": false,
	})
	s.Require().True(searchResp.OK, "stream 请求应成功: %v", searchResp.Payload)
	searchID, _ := searchResp.Payload["search_id"].(string)
	s.Require().NotEmpty(searchID, "应答应携带 search_id")

	// 同一 WS 连接监听事件帧：收集 kb.search.event 直至 done
	// 线格式（WebChannel.Send full-payload 分支）：{"event":"kb.search.event","payload":{search_id, phase,...}}
	sawStarted := false
	sawHits := false
	sawDone := false
	deadline := time.Now().Add(itDeadline(30 * time.Second))
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) && !(sawStarted && sawHits && sawDone) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.T().Logf("WS 读结束（或超时）: %v", err)
			break
		}
		var envelope map[string]any
		if jsonErr := json.Unmarshal(raw, &envelope); jsonErr != nil {
			continue
		}
		if ev, _ := envelope["event"].(string); ev != "kb.search.event" {
			continue
		}
		ev, _ := envelope["payload"].(map[string]any)
		if ev == nil {
			continue
		}
		if id, _ := ev["search_id"].(string); id != searchID {
			continue // 其他流次的事件不归本次
		}
		switch phase, _ := ev["phase"].(string); phase {
		case "started":
			sawStarted = true
		case "hits":
			sawHits = true
			hits, _ := ev["hits"].([]any)
			s.Require().Empty(hits, "空库应 0 命中")
		case "done":
			sawDone = true
		}
	}
	s.Require().True(sawStarted, "应收到 started 事件")
	s.Require().True(sawHits, "应收到 hits 事件")
	s.Require().True(sawDone, "应收到 done 事件")
}
