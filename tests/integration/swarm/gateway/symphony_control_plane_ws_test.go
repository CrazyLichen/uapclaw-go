//go:build integration

// 16.11a 真实服务真 WS 控制面验证：在既有 SymphonyOrchestrationWSSuite 的
// 真 AgentServer + AppGatewayServer + gorilla WS 上，经 gateway 转发表真实
// 调用 6 个 skills.* 与 2 个 Go-only symphony.graph* WS 方法。
package gateway_test

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/gorilla/websocket"
)

// requestWS 发送一条 WS req 并等待匹配 id 的 res 帧。
func (s *SymphonyOrchestrationWSSuite) requestWS(conn *websocket.Conn, id, method string, params map[string]any) map[string]any {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	deadline := time.Now().Add(30 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			s.FailNow(fmt.Sprintf("读取 res 失败: method=%s err=%v", method, readErr))
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] == "res" && frame["id"] == id {
			return frame
		}
	}
	s.FailNow(fmt.Sprintf("等待 res 超时: method=%s", method))
	return nil
}

// TestWS_1611_控制面方法 覆盖 6 个 skills.* 与 symphony.graph_status/graph。
func (s *SymphonyOrchestrationWSSuite) TestWS_1611_控制面方法() {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	defer func() { _ = conn.Close() }()

	// 1. Go-only symphony.graph_status / symphony.graph（16.6a 新-d 接线回收）
	statusRes := s.requestWS(conn, "req-1611-sym-status", "symphony.graph_status", map[string]any{})
	s.Require().Equal(true, statusRes["ok"], "symphony.graph_status 应 ok")
	statusPayload, ok := statusRes["payload"].(map[string]any)
	s.Require().True(ok, "symphony.graph_status payload 应为对象")
	s.Require().Contains(statusPayload, "build_progress")

	graphRes := s.requestWS(conn, "req-1611-sym-graph", "symphony.graph", map[string]any{})
	s.Require().Equal(true, graphRes["ok"], "symphony.graph 应 ok")
	graphPayload, ok := graphRes["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, graphPayload["success"], "空图谱应以 success=false 返回")

	// 2. skills.graph.status / get / cancel（skills 路由 + 无状态准入）
	sgStatus := s.requestWS(conn, "req-1611-sg-status", "skills.graph.status", map[string]any{})
	s.Require().Equal(true, sgStatus["ok"], "skills.graph.status 应 ok")
	sgStatusPayload, ok := sgStatus["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Contains(sgStatusPayload, "build_progress")

	sgGet := s.requestWS(conn, "req-1611-sg-get", "skills.graph.get", map[string]any{})
	s.Require().Equal(true, sgGet["ok"])
	sgGetPayload, ok := sgGet["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, sgGetPayload["success"])

	sgCancel := s.requestWS(conn, "req-1611-sg-cancel", "skills.graph.cancel", map[string]any{})
	s.Require().Equal(true, sgCancel["ok"])
	sgCancelPayload, ok := sgCancel["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal("idle", sgCancelPayload["build_status"])

	// 3. skills.experience.list / request（flow 关闭形态）
	expList := s.requestWS(conn, "req-1611-exp-list", "skills.experience.list", map[string]any{})
	s.Require().Equal(true, expList["ok"])
	expListPayload, ok := expList["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(true, expListPayload["success"])
	s.Require().Equal(false, expListPayload["enabled"])

	expReq := s.requestWS(conn, "req-1611-exp-req", "skills.experience.request", map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1,
	})
	s.Require().Equal(true, expReq["ok"])
	expReqPayload, ok := expReq["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, expReqPayload["success"])
	s.Require().Equal("flow_disabled", expReqPayload["reason"])

	expBad := s.requestWS(conn, "req-1611-exp-bad", "skills.experience.request", map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1, "unknown": true,
	})
	s.Require().Equal(true, expBad["ok"])
	expBadPayload, ok := expBad["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal("invalid_parameters", expBadPayload["reason"])

	// 4. skills.graph.build 后台受理后立即取消，避免测试结束时残留构建
	sgBuild := s.requestWS(conn, "req-1611-sg-build", "skills.graph.build", map[string]any{"force": true})
	s.Require().Equal(true, sgBuild["ok"])
	sgBuildPayload, ok := sgBuild["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(true, sgBuildPayload["background"])
	_ = s.requestWS(conn, "req-1611-sg-build-cancel", "skills.graph.cancel", map[string]any{})
}
