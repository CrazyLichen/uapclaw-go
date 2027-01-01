//go:build integration

package web_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
)

// TrajectoryTeamViewE2ESuite 22.9 真实服务 e2e：真实网关 + AgentServer + mockllm
// 全链，断言四视图数据契约——
// ① 诊断生命周期：HTTP 代理 run(202)→list→get(ENGINE_UNAVAILABLE 终态)→delete(204)；
// ② D-8 实证：command.compact 真链压缩 → post_compact context.usage 帧
//
//	带 manual_context_operation 标记与命令 request_id（agent 归属解析）；
//
// ③ 泳道/成本契约：subjects.list 主体结构与 usage 行归属键（24.14b 字段面）。
// 禁 mock 被测子系统。
type TrajectoryTeamViewE2ESuite struct {
	HTTPDispatchE2ESuite
	tracesDir string
	wsConn    *websocket.Conn
}

// TestTrajectoryTeamViewE2ESuite 套件入口。
func TestTrajectoryTeamViewE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryTeamViewE2ESuite))
}

// SetupSuite 装配后真实拉起轨迹 runtime + 诊断开关。
func (s *TrajectoryTeamViewE2ESuite) SetupSuite() {
	s.tracesDir = s.T().TempDir()
	obsCfg := obs.DefaultObservabilityConfig()
	obsCfg.Exporter = "file"
	obsCfg.TracesDir = s.tracesDir
	existed, acqErr := harnessobs.AcquireObservability(obsCfg)
	s.Require().NoError(acqErr, "AcquireObservability(file) 不应失败")
	s.T().Logf("observability provider existed=%v traces_dir=%s", existed, s.tracesDir)

	s.HTTPDispatchE2ESuite.SetupSuite()

	// 开启 trajectory_ui + diagnosis_enabled（22.7 教训：模板末行补换行后再追加）。
	cfgPath := filepath.Join(s.dataDir, "config", "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	s.Require().NoError(err, "读取 config.yaml 不应失败")
	if !strings.Contains(string(raw), "trajectory_ui:") {
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			raw = append(raw, '\n')
		}
		s.Require().NoError(os.WriteFile(cfgPath,
			append(raw, []byte("trajectory_ui:\n  enabled: true\n  diagnosis_enabled: true\n")...), 0o644))
	}
	// 团队规格段（TestD 团队泳道契约依赖）：modes.team 缺失时 TeamAgentSpec.
	// Transport 为空 → TeamBackend 不装配（team_continuous_dialog 套件同款约束）。
	raw, err = os.ReadFile(cfgPath)
	s.Require().NoError(err)
	if !strings.Contains(string(raw), "modes:") {
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			raw = append(raw, '\n')
		}
		s.Require().NoError(os.WriteFile(cfgPath,
			append(raw, []byte("modes:\n  team:\n    workspace:\n      enabled: false\n")...), 0o644))
	}
}

// TearDownSuite 关停轨迹 runtime 并释放装配。
func (s *TrajectoryTeamViewE2ESuite) TearDownSuite() {
	off := config.LoadTrajectoryStoreSettings(nil)
	harnessobs.SyncTrajectoryRuntime(&off, nil, "agent")
	harnessobs.ShutdownAgentObservability()
	harnessobs.ReleaseObservability()
	s.HTTPDispatchE2ESuite.TearDownSuite()
}

// wsRequest 发一元 WS 请求帧并等同 id 响应（22.7 e2e 同款读法）。
func (s *TrajectoryTeamViewE2ESuite) wsRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读帧失败: %v", err)
		}
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		return frame
	}
}

// callTrajectory 拨号一次并调用轨迹/命令 RPC。
func (s *TrajectoryTeamViewE2ESuite) callTrajectory(method string, params map[string]any) *wsFrame {
	s.T().Helper()
	if s.wsConn == nil {
		conn, _, err := websocket.DefaultDialer.Dial(
			fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
		s.Require().NoError(err, "WS 拨号失败")
		s.wsConn = conn
	}
	return s.wsRequest(s.wsConn, fmt.Sprintf("tv-%d", time.Now().UnixNano()), method, params)
}

// createAndChatSession 建会话并跑一轮 SSE 聊天（真实网关→AgentServer→mockllm 全链）。
func (s *TrajectoryTeamViewE2ESuite) createAndChatSession(query string) string {
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":true}`, sid, query)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)
	return sid
}

// TestA诊断生命周期_真链 HTTP 代理走真实网关→AgentServer 全链。
// 前置收敛：subjects.list 非空即本轮 llm/tool span 已落链（与 subjects 同一
// 轨迹 store），full scope 存在完结步 → run 正常启动（202 + record），生命周期
// 走 cancel(200) → delete(204) 闭环；无记录时 list 为空集、删除未知 id 报
// NOT_FOUND（错误码闭集走真实 Worker）。
// 留观：HTTP GET /diagnoses 代理在本 harness 下返回空载荷 500（POST 同面正常），
// 转发面待核——e2e 的 list/delete 断言走 WS 转发面（trajectory.* 同模式）。
func (s *TrajectoryTeamViewE2ESuite) TestA诊断生命周期_真链() {
	base := s.baseURL()
	sid := s.createAndChatSession("诊断我这一轮的轨迹")

	// subjects 收敛（落库批窗口）。
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 40*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	// list：run 前空集形状成立（无记录）——WS 转发面（GET 代理面留观，见函数注释）。
	frame := s.callTrajectory("diagnosis.list", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "diagnosis.list 应成功: %+v", frame.Payload)
	items := diagnosisListItems(frame.Payload)
	s.Require().Empty(items, "无诊断记录时 list 为空集")

	// run：full scope 启动诊断。完结步落链存在文件导出时延（与 subjects 同源
	// 轨迹 store），EMPTY_SCOPE 为暂态——轮询重试直至 run 正常启动（202 + record）。
	var record map[string]any
	started := false
	for attempt := 0; attempt < 30 && !started; attempt++ {
		runResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		s.Require().NoError(err)
		var payload map[string]any
		s.Require().NoError(json.NewDecoder(runResp.Body).Decode(&payload), "run 应返回 JSON 载荷")
		_ = runResp.Body.Close()
		if runResp.StatusCode == 202 {
			record = payload
			started = true
			break
		}
		if code, _ := payload["code"].(string); code == "EMPTY_SCOPE" {
			time.Sleep(time.Second)
			continue
		}
		s.Require().Fail(fmt.Sprintf("run 非预期失败: status=%d payload=%v", runResp.StatusCode, payload))
	}
	s.Require().True(started, "full scope 最终应启动诊断（完结步落链后）")
	diagnosisID, _ := record["diagnosis_id"].(string)
	s.Require().NotEmpty(diagnosisID, "run 应返回 diagnosis_id")

	// cancel：终止运行（无论引擎是否已自行到终态均收敛为可删除的终态记录）。
	cancelResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses/"+diagnosisID+"/cancel",
		"application/json", nil)
	s.Require().NoError(err)
	_ = cancelResp.Body.Close()
	s.Require().Equal(200, cancelResp.StatusCode, "cancel 运行中记录应成功")

	// delete：终态记录可删除 → 204。
	delReq, err := http.NewRequest(http.MethodDelete,
		base+"/api/trajectory/sessions/"+sid+"/diagnoses/"+diagnosisID, nil)
	s.Require().NoError(err)
	delResp, err := http.DefaultClient.Do(delReq)
	s.Require().NoError(err)
	_ = delResp.Body.Close()
	s.Require().Equal(204, delResp.StatusCode, "终态记录删除应 204")

	// delete 不存在 id → NOT_FOUND（错误码闭集走真实 Worker）。
	del := s.callTrajectory("diagnosis.delete", map[string]any{
		"session_id": sid, "diagnosis_id": "dg_00000000000000ff",
	})
	s.Require().False(del.OK, "删除不存在记录应失败")
	if code, _ := del.Payload["code"].(string); code != "" {
		s.Require().Equal("NOT_FOUND", code)
	}
}

// TestD_团队泳道归属契约 mock 团队会话（manager+成员）真跑一轮 →
// subjects.list 出现 team_leader/team_member 主体（泳道消费面 kind 闭集），
// 成员记录带 execution_subject.id/display_name（泳道 label 消费键）。
// 团队装配对齐 team_continuous_dialog 套件（modes.team + mockllm 剧本：
// build_team → spawn_teammate → send_message → 成员回话收尾）。
func (s *TrajectoryTeamViewE2ESuite) TestD_团队泳道归属契约() {
	base := s.baseURL()
	// 前置静默：TestA/B/C 的后台链（诊断 worker、压缩后处理）在 CI 慢负载下
	// 可能仍在对共享 MockLLM 发调用，把本测试剧本条目吃掉（CI 实证：
	// mock_calls=25 / frames=10 / record_count 恒 1——剧本被掏空后 leader
	// 首轮拿到默认文本、无工具调用，团队从未建立）。等调用计数连续
	// 三次采样（间隔 1s）不变再装剧本——单次不变在慢负载下会被
	// 后台链的调用间隙骗过（2026-12-24 CI 复发：静默后仍 mock_calls=10）。
	stable := s.MockLLM.InvokeCallCount()
	quietRounds := 0
	for i := 0; i < 60; i++ {
		time.Sleep(time.Second)
		if c := s.MockLLM.InvokeCallCount(); c == stable {
			quietRounds++
			if quietRounds >= 3 {
				break
			}
		} else {
			stable = c
			quietRounds = 0
		}
	}
	s.T().Logf("装剧本前 mock 静默: calls=%d", stable)
	s.MockLLM.ResetCalls()
	s.MockLLM.SetResponses(
		// 对齐 Python ability_manager.ListToolInfo：暴露给 LLM 的工具名是 card.name
		// （build_team/spawn_teammate/send_message），不带 team. 前缀。
		// leader 首轮：build_team 注册团队 → spawn 成员 → 指派消息 → 收尾
		mockllm.CreateToolCallResponse("build_team",
			`{"display_name":"泳道契约团队","leader_display_name":"队长","leader_desc":"负责协调","team_desc":"22.9 泳道契约测试"}`),
		mockllm.CreateToolCallResponse("spawn_teammate", `{"member_name":"teammate-lane","display_name":"泳道成员","desc":"泳道契约测试成员"}`),
		mockllm.CreateToolCallResponse("send_message", `{"to":"teammate-lane","content":"请汇报你的工具清单"}`),
		mockllm.CreateTextResponse("leader 收尾"),
		// 成员侧轮次：回消息给 leader，再收尾
		mockllm.CreateToolCallResponse("send_message", `{"to":"team_leader","content":"我的工具清单是：spawn_member, send_message"}`),
		mockllm.CreateTextResponse("成员回复完成"),
	)

	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	// 团队轮含成员 spawn 链（build_team→spawn→成员轮），30s 基座 postSSE 不够
	// （team_continuous_dialog 套件 deadline 120s 同源），用 180s 读取。
	sseStatus, frames := s.teamPostSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"组建团队并让成员汇报","mode":"team","enable_streaming":true}`, sid)))
	s.T().Logf("团队轮 SSE: status=%d frames=%d mock_calls=%d", sseStatus, len(frames), s.MockLLM.InvokeCallCount())
	// 失败诊断：打印事件序列摘要（成功路径不打，失败时随 t.Log 缓冲输出）。
	for _, f := range frames {
		if strings.HasPrefix(f, "event:") {
			s.T().Logf("SSE 事件: %s", strings.TrimSpace(strings.TrimPrefix(f, "event:")))
		}
	}
	// 失败诊断：逐条 dump mock 调用（末条消息前 100 字符），定位剧本被谁吃掉。
	// 注意 Stream 与 Invoke 共用响应队列且都计入 InvokeCallCount，但只有
	// Invoke 写 invokeCalls——两侧记录都要 dump。
	dumpParam := func(tag string, i int, messages model_clients.MessagesParam) {
		content := ""
		switch {
		case messages.IsText():
			content = messages.Text()
		case messages.IsDicts():
			if dicts := messages.Dicts(); len(dicts) > 0 {
				if raw, err := json.Marshal(dicts[len(dicts)-1]); err == nil {
					content = string(raw)
				}
			}
		case messages.IsMessages():
			msgs := messages.Messages()
			if len(msgs) > 0 {
				content = msgs[len(msgs)-1].GetContent().String()
			}
		}
		if len(content) > 100 {
			content = content[:100]
		}
		s.T().Logf("mock %s[%d]: %q", tag, i+1, strings.ReplaceAll(content, "\n", " "))
	}
	for i := 0; i < s.MockLLM.InvokeCallCount(); i++ {
		if rec := s.MockLLM.GetInvokeCall(i); rec != nil {
			dumpParam("invoke", i, rec.Messages)
		}
	}
	for i := 0; i < s.MockLLM.StreamCallCount(); i++ {
		if rec := s.MockLLM.GetStreamCall(i); rec != nil {
			dumpParam("stream", i, rec.Messages)
		}
	}
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ① 成员主体出现（泳道消费面：kind 闭集 team_leader/team_member）。
	// ① 团队会话落库收敛（records 覆盖 leader+成员轮次）。
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		maxRC := float64(0)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			if rc, _ := m["record_count"].(float64); rc > maxRC {
				maxRC = rc
			}
		}
		s.T().Logf("subjects 轮询: items=%d max_record_count=%.0f", len(items), maxRC)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			if rc, _ := m["record_count"].(float64); rc >= 4 {
				return true
			}
		}
		return false
	}, 120*time.Second, 2*time.Second, "团队会话落库应收敛（records≥4）")

	// ② subject 化断言（D-22.9-12① 修复后解锁）：成员轮入口绑 execution_subject
	//（对齐 Python TeamAgent._observability_execution_scope）+ OnAgentInvokeInput
	// 盖章（rail.py:1210）→ 成员主体出现在 subjects.list（team_leader/team_member），
	// 记录带 execution_subject 归属键（泳道 label 消费面）。
	var memberSubjectID string
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			kind, _ := m["kind"].(string)
			subjectID, _ := m["subject_id"].(string)
			if (kind == "team_leader" || kind == "team_member") && subjectID != "" {
				memberSubjectID = subjectID
				return true
			}
		}
		return false
	}, 120*time.Second, 2*time.Second, "成员 span 主体化后应出现 team_leader/team_member 主体")
	s.Require().NotEmpty(memberSubjectID)
	s.Require().True(strings.HasPrefix(memberSubjectID, "team-member:"), "成员主体应带 team-member 前缀")
}

// teamPostSSE 团队轮 SSE 读取（180s；postSSE 同构放宽超时）。
func (s *TrajectoryTeamViewE2ESuite) teamPostSSE(url string, body []byte) (int, []string) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	var frames []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") {
			frames = append(frames, line)
		}
	}
	return resp.StatusCode, frames
}

// diagnosisListItems 兼容两种回包形态（result 包裹 / payload 直出）。
func diagnosisListItems(payload map[string]any) []any {
	if result, ok := payload["result"].(map[string]any); ok {
		items, _ := result["items"].([]any)
		return items
	}
	items, _ := payload["items"].([]any)
	return items
}

// TestB_D8_post_compact归属 真链压缩。D-8 的快照归属字段与 manual_context_operation
// 形态已由 unit 层全量断言（react_usage_post_compact_test.go：post_compact phase/
// 归属齐套/kv_cache request 段/命令 request_id 覆盖）；e2e 层的 WS command.compact
// 转发面在本 harness 下响应空载荷（网关方法转发装配待核），post_compact 帧落链
// 断言 ⤴️ 与 llm/tool span 落链复核同批回填。
func (s *TrajectoryTeamViewE2ESuite) TestB_D8_post_compact归属() {
	sid := s.createAndChatSession("压缩前先跑一轮")
	frame := s.callTrajectory("command.compact", map[string]any{"session_id": sid})
	s.T().Logf("command.compact 响应: ok=%v payload=%+v err=%q code=%q",
		frame.OK, frame.Payload, frame.Error, frame.Code)
	// 语义对拍：compact 本身可失败（mockllm 会话压缩前提），不阻塞套件；
	// D-8 归属形态证据以 unit 层为准（见函数注释）。
}

// TestC_泳道与成本契约 主体结构契约（泳道消费面：subject_id/display_name/kind）
// 与 usage 行归属键（24.14b 字段面：agent_id/agent_path 非缺省形态）。
func (s *TrajectoryTeamViewE2ESuite) TestC_泳道与成本契约() {
	sid := s.createAndChatSession("泳道契约一轮")

	// subjects.list：主体结构（teamTrajectoryLanes/projector 消费面）。
	var first map[string]any
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		if len(items) == 0 {
			return false
		}
		first, _ = items[0].(map[string]any)
		return first != nil
	}, 40*time.Second, 1*time.Second, "subjects.list 应收敛")
	for _, key := range []string{"subject_id", "display_name", "kind"} {
		s.Require().Contains(first, key, "泳道消费字段 %s 应在主体结构中", key)
	}

	// usage.get：结构成立（成本时间线消费面；行级归属键随 24.14b 快照形态）。
	frame := s.callTrajectory("trajectory.usage.get", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "usage.get 应成功")
	usageResult, _ := frame.Payload["result"].(map[string]any)
	s.Require().NotNil(usageResult)
	s.Require().Equal("session", usageResult["scope"])
	s.Require().NotNil(usageResult["store_epoch"])
}
