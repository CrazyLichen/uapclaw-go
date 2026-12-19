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

	"github.com/gorilla/websocket"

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

	// kb.search.stream：手工发送请求。不能用 wsRequest——started 等推送帧由
	// 后台 goroutine 发出，与 RPC 应答写出竞速，先到的推送帧会被 wsRequest
	// 当噪声 frame-skip 消费掉，导致 started 永远收不到（CI 偶发红根因）。
	// 这里单循环同时收应答与事件帧，事件按 search_id 归账。
	reqBytes, err := json.Marshal(map[string]any{
		"type": "req", "id": "req-ss-run", "method": "kb.search.stream",
		"params": map[string]any{
			"kb_id": "it-ss-kb", "query": "任何查询", "top_k": 3, "with_answer": false,
		},
	})
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, reqBytes))

	// 同一 WS 连接监听事件帧：收集 kb.search.event 直至 done
	// 线格式（WebChannel.Send full-payload 分支）：{"event":"kb.search.event","payload":{search_id, phase,...}}
	// 事件可能先于应答到达（此刻 searchID 未知），先按事件自带 search_id 分桶，
	// 收到应答后再按流次归账（单流次独占连接，先到的必属本次）。
	phasesByID := map[string]map[string]bool{}
	sawDoneHitsEmpty := false // done 前的 hits 必为空库 0 命中；兜底校验 done.Hits 也可
	var respSearchID string
	sawResp := false
	deadline := time.Now().Add(itDeadline(30 * time.Second))
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) && !(sawResp && s.allSeen(phasesByID, respSearchID)) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.T().Logf("WS 读结束（或超时）: %v", err)
			break
		}
		var envelope map[string]any
		if jsonErr := json.Unmarshal(raw, &envelope); jsonErr != nil {
			continue
		}
		if t, _ := envelope["type"].(string); t == "res" || t == "response" || t == "" {
			if envelope["id"] != "req-ss-run" || sawResp {
				continue // 其他请求的应答/重复帧不归本次
			}
			pl, _ := envelope["payload"].(map[string]any)
			if pl == nil {
				continue
			}
			respSearchID, _ = pl["search_id"].(string)
			sawResp = true
			continue
		}
		if ev, _ := envelope["event"].(string); ev != "kb.search.event" {
			continue
		}
		ev, _ := envelope["payload"].(map[string]any)
		if ev == nil {
			continue
		}
		id, _ := ev["search_id"].(string)
		phase, _ := ev["phase"].(string)
		if phasesByID[id] == nil {
			phasesByID[id] = map[string]bool{}
		}
		phasesByID[id][phase] = true
		if phase == "error" {
			errMsg, _ := ev["error"].(string)
			s.Require().FailNow("检索流报 error 相位: " + errMsg)
		}
		if phase == "hits" {
			hits, _ := ev["hits"].([]any)
			s.Require().Empty(hits, "空库应 0 命中")
		}
		if phase == "done" {
			hits, _ := ev["hits"].([]any)
			sawDoneHitsEmpty = len(hits) == 0
		}
	}
	// 流次归账：优先应答下发的 search_id；应答未知而连接上只有一个流次时取唯一桶
	if !sawResp && len(phasesByID) == 1 {
		for only := range phasesByID {
			respSearchID = only
		}
	}
	seen := phasesByID[respSearchID]
	s.Require().True(sawResp, "应收到 kb.search.stream 应答")
	s.Require().True(seen["started"], "应收到 started 事件")
	s.Require().True(seen["hits"], "应收到 hits 事件")
	s.Require().True(seen["done"], "应收到 done 事件")
	s.Require().True(sawDoneHitsEmpty, "done 的兜底 Hits 应为空（空库）")
}

// allSeen 判断指定流次是否已收齐 started/hits/done 三相位（流次未知时视为未收齐，
// 继续读帧——归账在循环结束后进行）。
func (s *KBSearchStreamWSSuite) allSeen(phasesByID map[string]map[string]bool, searchID string) bool {
	if searchID == "" {
		return false
	}
	seen := phasesByID[searchID]
	return seen["started"] && seen["hits"] && seen["done"]
}
