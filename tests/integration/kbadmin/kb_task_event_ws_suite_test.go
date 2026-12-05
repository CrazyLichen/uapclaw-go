//go:build integration

// Package kbadmin 31.5b 解析进度事件 gateway WS 监听集成测试。
//
// 跨子系统：swarm/gateway（真实 WS 拨号 + kb.* 转发 + kb.task.event 出站帧）+
// swarm/server（E2A 分发 + kb 推送桥 wireKBPushOnce/SendPush）+
// swarm/server/kbadmin（上传挂点 + worker 池 + ProgressSink 扇出）+
// core/retrieval（AutoFileParser/ChromaIndexer 真链）。
// 真实链路：gateway WS 上行创建/分帧上传 → upload_complete 挂点建任务 →
// worker 真解析 → 同一 WS 连接上监听 kb.task.event 推送帧（started(parsing) /
// 阶段 finished 推进 / status=completed 终态），事件由渠道注册表扇出到上传请求的
// 同一 channel（D-30-8-5 语义）。
// 禁替身：不 mock 被测子系统；embedding 用 httptest 本地端点（网络边界替身）。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBTaskEventWSSuite gateway 入口 WS 发送 + kb.task.event 监听全链。
type KBTaskEventWSSuite struct {
	KBChunkMgmtSuite // 复用 30.6a harness（embedding 端点/网关装配/WS 助手）
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBTaskEventWSSuite 套件入口。
func TestKBTaskEventWSSuite(t *testing.T) {
	suite.Run(t, new(KBTaskEventWSSuite))
}

// TestGatewayWS_上传解析事件监听 创建→分帧上传→挂点建任务，同一 WS 连接
// 监听 kb.task.event 推送帧直至终态（不做 kb.task.progress 轮询兜底——
// 纯事件路径验收，用户反馈「WS 一直没有后续 kb 事件」的回归防）。
func (s *KBTaskEventWSSuite) TestGatewayWS_上传解析事件监听() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 建库（embedding 指向本地 httptest 端点）
	resp := s.wsRequest(conn, "req-ev-create", "kb.kb.create", map[string]any{
		"id": "it-ev-kb", "name": "事件监听库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	// 分帧上传 → upload_complete 挂点建任务
	data := []byte("kb task event ws integration payload.\n\nSecond paragraph to ensure at least one chunk is produced for embedding.")
	up := s.wsRequest(conn, "req-ev-up", "kb.doc.upload", map[string]any{
		"kb_id": "it-ev-kb", "file_name": "events.txt",
		"size": len(data), "file_hash": kbSha256Hex(data),
	})
	s.Require().True(up.OK, "upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	fr := s.wsRequest(conn, "req-ev-fr", "kb.file.upload_chunk", map[string]any{
		"upload_id": uploadID, "resolved_path": resolved,
		"target_rel_path": "kb_ev_tmp/events.txt",
		"data":            kbB64(data), "final": true,
	})
	s.Require().True(fr.OK, "分帧失败: %v", fr.Payload)
	done := s.wsRequest(conn, "req-ev-done", "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)

	// 同一 WS 连接监听推送帧：收集 kb.task.event 事件直至
	// ① started(parsing) ② 任一阶段 finished ③ status=completed
	// （TaskEvent 载荷无 progress 字段——进度数值经 kb.task.progress 快照拉取，
	// 事件流仅见证阶段推进，此处验收事件通路本身）
	sawStartedParsing := false
	sawStageFinished := false
	sawCompleted := false
	deadline := time.Now().Add(60 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) && !(sawStartedParsing && sawStageFinished && sawCompleted) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.T().Logf("WS 读结束（或超时）: %v", err)
			break
		}
		var envelope map[string]any
		if jsonErr := json.Unmarshal(raw, &envelope); jsonErr != nil {
			continue
		}
		// 线格式实测（WebChannel.Send full-payload 分支）：顶层 `event` 字段携带事件名
		// {"event":"kb.task.event","payload":{"kb_task_event":{...}}}——无 type/event_type 字段
		if ev, _ := envelope["event"].(string); ev != "kb.task.event" {
			continue
		}
		payload, _ := envelope["payload"].(map[string]any)
		ev, _ := payload["kb_task_event"].(map[string]any)
		if ev == nil {
			continue
		}
		phase, _ := ev["phase"].(string)
		switch phase {
		case "started":
			if st, _ := ev["stage"].(string); st == "parsing" {
				sawStartedParsing = true
			}
		case "finished":
			sawStageFinished = true
		case "status":
			if st, _ := ev["status"].(string); st == "completed" {
				sawCompleted = true
			}
		}
	}
	s.Require().True(sawStartedParsing, "应收到 started(parsing) 事件")
	s.Require().True(sawStageFinished, "应收到阶段 finished 事件")
	s.Require().True(sawCompleted, "应收到 status=completed 终态事件")
}