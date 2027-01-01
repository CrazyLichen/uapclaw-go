//go:build e2e

// 25.6 会话与消息 真实服务 + 真实 LLM e2e 矩阵。
//
// 覆盖章节关键面：
//  1. 跨会话消息六工具真链路（session_list → session_send_message → 目标会话
//     异步执行 → session_message_list → session_read）；
//  2. 宿主重启后 unknown 隔离、session_continue_queued 放行队列、
//     session_message_resolve 裁决；
//  3. 会话补充输入（steer）：活跃轮插话（runtime.accepted input_boundary=stream）
//     与空闲分流（input_delivery=chat）；
//  4. 团队暂停收尾链：chat.interrupt intent=pause → 真实 TeamManager →
//     chat.processing_status is_complete=true 出站帧；
//  5. 普通对话相位/历史缓冲：output_phase 首帧与 chat.* 盖章、stable/
//     output_order/timestamp 透传、历史聚合（无原始 delta/output_phase 记录）。
//
// 运行方式（需真实 Key，不入库）：
//
//	LLM_API_KEY=... CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" \
//	  ./tests/e2e/ -run TestSessionMessagingE2ESuite -v
package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionMessagingE2ESuite 25.6 真实服务 + 真实 LLM 矩阵套件。
type SessionMessagingE2ESuite struct {
	suite.Suite
	// binPath 构建好的 uapclaw 二进制
	binPath string
	// dataDir 隔离数据目录（重启复用）
	dataDir string
	// logPath 服务 stderr 日志
	logPath string
	// wsPort Web WS 端口（重启复用）
	wsPort int
	// stop 当前进程停止函数
	stop func()
}

// smChatTurn 一次 chat.send 流观测结果。
type smChatTurn struct {
	// events 事件名顺序
	events []string
	// toolCalls 工具调用名（按出现顺序）
	toolCalls []string
	// toolResults 工具结果摘要（按出现顺序）
	toolResults []smToolResult
	// finalText 最终回答（chat.final 或累积 delta）
	finalText string
	// chatError 错误文案
	chatError string
	// rawFrames 原始帧文本（截断日志用）
	rawFrames []string
}

// smToolResult 一条工具结果。
type smToolResult struct {
	// name 工具名
	name string
	// result 结果文本
	result string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSessionMessagingE2ESuite 套件入口（真实 LLM key 缺失时 Skip）。
func TestSessionMessagingE2ESuite(t *testing.T) {
	if staleAskUserAPIKey() == "" {
		t.Skip("需要 LLM_API_KEY 或 ARK_E2E_API_KEY（真实 LLM 全链）")
	}
	suite.Run(t, new(SessionMessagingE2ESuite))
}

// SetupSuite 构建二进制 + 隔离数据目录 + 启动首个 app 进程。
func (s *SessionMessagingE2ESuite) SetupSuite() {
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		s.binPath = bin
	} else {
		s.buildUapclaw()
	}
	s.dataDir = os.Getenv("SM_E2E_DATA_DIR")
	if s.dataDir == "" {
		s.dataDir = s.T().TempDir()
	}
	s.Require().NoError(os.MkdirAll(s.dataDir, 0o755))
	s.writeConfig()
	s.wsPort = s.freePort()
	s.startAppProcess()
}

// TearDownSuite 停进程。
func (s *SessionMessagingE2ESuite) TearDownSuite() {
	if s.stop != nil {
		s.stop()
	}
}

// ──────────────────────────── 用例 ────────────────────────────

// Test01_跨会话消息发送列表读取 跨会话六工具主链真链路。
func (s *SessionMessagingE2ESuite) Test01_跨会话消息发送列表读取() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	targetTitle := "SM-TARGET-B-" + suffix
	targetID := s.createSession(conn, "sm-b-"+suffix, "agent", targetTitle)
	sourceID := s.createSession(conn, "sm-a-"+suffix, "agent", "SM-SOURCE-A-"+suffix)
	s.T().Logf("source=%s target=%s", sourceID, targetID)

	// 步骤 1：A 经真实 LLM 调 session_list + session_send_message 给 B。
	prompt1 := fmt.Sprintf(`你是跨会话消息 E2E 测试执行器。请严格按以下步骤真实调用工具，不要跳过步骤，也不要在文字里编造工具结果：
1. 调用 session_list 工具（可以不传参数）。
2. 从工具结果中找到标题为 "%s" 的会话，记下它的 session_id。
3. 调用 session_send_message 工具：target_session_id 使用上一步找到的 ID；message 为 "请计算 (17+25)*3，并只回复最终计算结果的阿拉伯数字，不要解释"；input_mode 使用 "follow_up"。
4. 完成后只回复一句话：SEND-DONE。`, targetTitle)
	turn1 := s.runChatTurn(conn, "sm-req-send-1", sourceID, map[string]any{
		"query": prompt1, "content": prompt1, "mode": "agent.work.normal",
	}, 4*time.Minute)
	s.Require().Empty(turn1.chatError, "步骤1不应出现 chat.error: %s", turn1.chatError)
	s.Require().Contains(turn1.toolCalls, "session_list", "应调用 session_list；events=%v", turn1.events)
	s.Require().Contains(turn1.toolCalls, "session_send_message", "应调用 session_send_message；events=%v", turn1.events)
	s.assertToolResultContain(turn1, "session_list", targetID)
	s.assertToolResultContain(turn1, "session_send_message", "accepted")
	s.T().Logf("发送阶段工具结果=%v", turn1.toolResults)

	// 步骤 2：轮询 B 会话历史，等目标 Agent 真实执行并产出 126。
	historyText := s.waitHistoryContains(conn, targetID, "126", 4*time.Minute)
	s.Require().NotEmpty(historyText, "目标会话历史应出现计算结果 126")
	s.T().Logf("B 会话历史已含 126（长度=%d）", len(historyText))

	// 步骤 3：A 再经真实 LLM 调 session_message_list + session_read 读回结果。
	prompt2 := fmt.Sprintf(`请严格按以下步骤真实调用工具，不要编造：
1. 调用 session_message_list 工具，target_session_id="%s"。
2. 调用 session_read 工具，target_session_id="%s"，limit=10，max_output_chars=4000。
3. 根据工具返回内容，告诉我目标会话里最终的计算结果是什么。`, targetID, targetID)
	turn2 := s.runChatTurn(conn, "sm-req-read-1", sourceID, map[string]any{
		"query": prompt2, "content": prompt2, "mode": "agent.work.normal",
	}, 4*time.Minute)
	s.Require().Empty(turn2.chatError, "步骤3不应出现 chat.error: %s", turn2.chatError)
	s.Require().Contains(turn2.toolCalls, "session_message_list", "应调用 session_message_list；events=%v", turn2.events)
	s.Require().Contains(turn2.toolCalls, "session_read", "应调用 session_read；events=%v", turn2.events)
	s.assertToolResultContain(turn2, "session_read", "126")
	s.Require().Contains(turn2.finalText, "126", "A 最终回答应含目标结果 126")
}

// Test02_重启隔离与继续队列 宿主重启后 unknown 隔离 + continue_queued + resolve。
func (s *SessionMessagingE2ESuite) Test02_重启隔离与继续队列() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	targetTitle := "SM-RESTART-B-" + suffix
	targetID := s.createSession(conn, "sm-rb-"+suffix, "agent", targetTitle)
	sourceID := s.createSession(conn, "sm-ra-"+suffix, "agent", "SM-RESTART-A-"+suffix)
	s.T().Logf("source=%s target=%s", sourceID, targetID)

	// A 一次轮内连续发两条 follow_up 消息：第一条让 B 长输出（运行中），第二条排队。
	prompt := fmt.Sprintf(`请严格按以下步骤真实调用工具，不要跳过：
1. 调用 session_list 找到标题为 "%s" 的会话，取得其 session_id。
2. 调用 session_send_message 两次，target_session_id 都用找到的会话 ID，input_mode 都用 "follow_up"：
   第一次 message："请用中文详细写一段介绍四季变化与形成原因的文章，至少 1200 字，完整输出，不要调用任何工具。"
   第二次 message："只回复令牌 SECOND-QUEUED-8848，不要解释，不要调用任何工具。"
3. 两次调用都完成后，只回复：TWO-SENT。`, targetTitle)
	turn := s.runChatTurn(conn, "sm-req-two-1", sourceID, map[string]any{
		"query": prompt, "content": prompt, "mode": "agent.work.normal",
	}, 4*time.Minute)
	s.Require().Empty(turn.chatError, "发送两消息不应出现 chat.error: %s", turn.chatError)
	s.Require().GreaterOrEqual(countToolCall(turn.toolCalls, "session_send_message"), 2,
		"应调用 session_send_message 两次；toolCalls=%v", turn.toolCalls)

	// 等 B 的邮箱进入 1 running + 1 queued（真实执行中）。
	firstID, secondID := s.waitRunningAndQueued(targetID, 90*time.Second)
	s.T().Logf("重启前邮箱状态: first=%s second=%s", firstID, secondID)

	// 重启服务：运行中的第一条应被隔离为 unknown，第二条保持 queued 且目标重新挂起。
	s.restartAppProcess()
	dbPath := s.messagesDBPath()
	s.waitMessageStatus(dbPath, firstID, "unknown", 30*time.Second)
	s.waitMessageStatus(dbPath, secondID, "queued", 30*time.Second)
	s.T().Logf("重启后状态: first=%s unknown, second=%s queued", firstID, secondID)

	conn2 := s.dialWS()
	defer func() { _ = conn2.Close() }()
	// A 经真实 LLM 调 continue_queued + resolve。
	prompt2 := fmt.Sprintf(`请严格按以下步骤真实调用工具，不要跳过：
1. 调用 session_continue_queued 工具，target_session_id="%s"。
2. 调用 session_message_resolve 工具，message_id="%s"，resolution="cancelled"。
3. 两步完成后只回复：RESUME-DONE。`, targetID, firstID)
	turn2 := s.runChatTurn(conn2, "sm-req-resume-1", sourceID, map[string]any{
		"query": prompt2, "content": prompt2, "mode": "agent.work.normal",
	}, 4*time.Minute)
	s.Require().Empty(turn2.chatError, "继续/裁决不应出现 chat.error: %s", turn2.chatError)
	s.Require().Contains(turn2.toolCalls, "session_continue_queued", "应调用 session_continue_queued")
	s.Require().Contains(turn2.toolCalls, "session_message_resolve", "应调用 session_message_resolve")
	s.assertToolResultContain(turn2, "session_continue_queued", "accepted")

	// 第一条应被裁决为 cancelled；第二条被放行执行并产出令牌。
	s.waitMessageStatus(dbPath, firstID, "cancelled", 30*time.Second)
	s.waitMessageTerminal(dbPath, secondID, 4*time.Minute)
	historyText := s.waitHistoryContains(conn2, targetID, "SECOND-QUEUED-8848", 3*time.Minute)
	s.Require().NotEmpty(historyText, "第二条排队消息应被继续执行并在 B 历史中出现令牌")
}

// Test03_会话补充输入steer 活跃轮插话与空闲分流。
func (s *SessionMessagingE2ESuite) Test03_会话补充输入steer() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	sessionID := s.createSession(conn, "sm-steer-"+suffix, "agent", "SM-STEER-"+suffix)

	// ── 活跃轮插话：工具执行窗口（bash sleep）内 steer 被受理 ──
	longPrompt := "请必须真实调用 bash 工具执行命令：sleep 8; echo SLEEP-DONE 。命令执行完成后，用一句话说明你执行了什么。不要跳过工具调用。"
	frameCh := make(chan map[string]any, 512)
	readErrCh := make(chan error, 1)
	go func() {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
			_, data, err := conn.ReadMessage()
			if err != nil {
				readErrCh <- err
				return
			}
			var frame map[string]any
			if json.Unmarshal(data, &frame) == nil {
				frameCh <- frame
			}
		}
	}()
	s.sendChatSendReq(conn, "sm-steer-main-1", sessionID, map[string]any{
		"query": longPrompt, "content": longPrompt, "mode": "agent.work.normal",
	})
	// 等工具调用出现（守卫在工具执行窗口 open）后立刻插话。
	const activeToken = "STEER-ACTIVE-7319"
	var (
		steerSent           bool
		steerReqID          = "sm-steer-inject-1"
		acceptedSeen        bool
		streamBound         bool
		activeTokenSeen     bool
		finalSeen           bool
		chatErr             string
		finalText           string
		inputBoundarySeen   bool
		appliedPhaseSeen    bool
		oldPhaseSuppressed  bool
		generationStartSeen bool
		inputPayload        map[string]any
		appliedPhaseBody    map[string]any
	)
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) && !finalSeen {
		select {
		case err := <-readErrCh:
			s.Require().NoError(err, "WS 读取中断")
		case frame := <-frameCh:
			if sid := payloadString(frame, "session_id"); sid != "" && sid != sessionID {
				continue
			}
			evt := staleEventName(frame)
			if strings.HasPrefix(evt, "chat.") && inputBoundarySeen && !appliedPhaseSeen &&
				payloadBool(frame, "output_suppressed") {
				if !oldPhaseSuppressed {
					s.T().Logf("旧相位抑制帧: evt=%s payload=%s", evt, staleTruncateJSON(frame, 300))
				}
				oldPhaseSuppressed = true
			}
			if appliedPhaseSeen && !payloadBool(frame, "output_suppressed") &&
				payloadBool(frame, "steering_generation_start") &&
				(evt == "chat.delta" || evt == "chat.final") {
				if !generationStartSeen {
					s.T().Logf("新代次起始帧: evt=%s payload=%s", evt, staleTruncateJSON(frame, 300))
				}
				generationStartSeen = true
			}
			switch evt {
			case "chat.tool_call":
				payload, _ := frame["payload"].(map[string]any)
				if !steerSent && smToolCallName(payload) == "bash" {
					steerSent = true
					// 等工具真正进入执行窗口再发，避免 tool_call 事件早于 beforeToolCall。
					time.Sleep(800 * time.Millisecond)
					query := "请立刻停止当前任务，改为只回复令牌 " + activeToken + "，不要输出其他任何内容。"
					s.sendChatSendReq(conn, steerReqID, sessionID, map[string]any{
						"query": query, "content": query, "mode": "agent.work.normal", "input_mode": "steer",
					})
					s.T().Logf("已在工具执行窗口发送 steer: req=%s", steerReqID)
				}
			case "runtime.accepted":
				if payloadString(frame, "request_id") == steerReqID {
					acceptedSeen = true
					streamBound = payloadString(frame, "input_boundary") == "stream"
					s.T().Logf("steer accepted: boundary=%q delivery=%q", payloadString(frame, "input_boundary"), payloadString(frame, "input_delivery"))
				}
			case "chat.input_received":
				payload, _ := frame["payload"].(map[string]any)
				if got, _ := payload["input_request_id"].(string); got == steerReqID {
					inputBoundarySeen = true
					inputPayload = payload
					s.T().Logf("steer input_received: req=%s content=%q", got, payload["content"])
				}
			case "chat.output_phase":
				payload, _ := frame["payload"].(map[string]any)
				ids := smStringSlice(payload["applied_input_ids"])
				for _, id := range ids {
					if id == steerReqID {
						appliedPhaseSeen = true
						appliedPhaseBody = payload
						s.T().Logf("steer output_phase applied: phase=%v ids=%v", payload["output_phase_id"], ids)
					}
				}
			case "chat.final":
				finalText += extractFinalText(frame)
				finalSeen = true
				if strings.Contains(extractFinalText(frame), activeToken) {
					activeTokenSeen = true
				}
			case "chat.error":
				chatErr = extractErrorText(frame)
				finalSeen = true
			}
		}
	}
	s.Require().Empty(chatErr, "活跃轮 steer 不应出现 chat.error: %s", chatErr)
	s.Require().True(finalSeen, "活跃轮应有 chat.final")
	s.Require().True(steerSent, "应检测到 bash 工具调用并发送 steer")
	s.Require().True(acceptedSeen, "steer 应收到 runtime.accepted")
	s.Require().True(streamBound, "活跃轮 steer 的 runtime.accepted 应带 input_boundary=stream")
	s.Require().True(inputBoundarySeen, "活跃轮 steer 应收到 chat.input_received 输入边界帧")
	s.Require().True(appliedPhaseSeen, "steer 被下一轮模型调用消费时应出现带 applied_input_ids 的 chat.output_phase 帧")
	s.Require().True(oldPhaseSuppressed, "steer 输入边界后、新相位应用前应出现旧相位输出带 output_suppressed=true")
	s.Require().True(generationStartSeen, "应用 steer 后首个可见 chat.delta/chat.final 应带 steering_generation_start=true")
	s.Require().True(activeTokenSeen, "最终输出应吸收 steer 令牌；final=%q", finalText)
	// 输入边界帧字段：content + 相位盖章（output_phase_id/output_order/timestamp）
	s.Require().NotEmpty(payloadStringMap(inputPayload, "content"), "input_received 应带用户补充正文")
	s.Require().NotEmpty(payloadStringMap(inputPayload, "output_phase_id"), "input_received 应带当前输出相位 id")
	s.Require().NotNil(inputPayload["output_order"], "input_received 应带 output_order")
	if _, ok := inputPayload["timestamp"].(float64); !ok {
		s.T().Errorf("input_received 应带毫秒 timestamp，实际 %#v", inputPayload["timestamp"])
	}
	s.Require().NotEmpty(payloadStringMap(appliedPhaseBody, "output_phase_id"), "applied output_phase 应带 output_phase_id")
	if ts, ok := appliedPhaseBody["input_timestamp"].(float64); !ok || ts <= 0 {
		s.T().Errorf("chat.output_phase 应带正整数 input_timestamp，实际 %#v", appliedPhaseBody["input_timestamp"])
	}
	// 真实服务历史落盘：补充输入 user 记录 + 聚合后的 chat.final
	historyMsgs := s.readHistoryViaGet(sessionID)
	supplementFound := false
	finalWithToken := false
	rawDeltaRecord := false
	for _, msg := range historyMsgs {
		et, _ := msg["event_type"].(string)
		if et == "chat.delta" {
			rawDeltaRecord = true
		}
		if role, _ := msg["role"].(string); role == "user" {
			if rid, _ := msg["request_id"].(string); rid == steerReqID {
				supplementFound = true
				if v, _ := msg["is_supplemental_input"].(bool); !v {
					s.T().Errorf("补充输入历史记录应标 is_supplemental_input=true: %#v", msg)
				}
				if _, ok := msg["output_order"].(map[string]any); !ok {
					s.T().Errorf("补充输入历史记录应带 output_order: %#v", msg)
				}
			}
		}
		if et == "chat.final" {
			if content, _ := msg["content"].(string); strings.Contains(content, activeToken) {
				finalWithToken = true
				if phase, _ := msg["output_phase_id"].(string); phase == "" {
					s.T().Errorf("历史 chat.final 应保留 output_phase_id: %#v", msg)
				}
				if _, ok := msg["completed_at"].(float64); !ok {
					s.T().Errorf("历史 chat.final 应带 completed_at（毫秒流时间换算秒）: %#v", msg)
				}
			}
		}
	}
	s.Require().True(supplementFound, "历史应落补充输入 user 记录（request_id=%s）", steerReqID)
	s.Require().True(finalWithToken, "历史应有包含 steer 令牌的 chat.final 聚合记录")
	s.Require().False(rawDeltaRecord, "历史不应落原始 chat.delta（应缓冲聚合为 chat.final）")
	_ = frameCh
	_ = readErrCh

	// ── 空闲分流：fresh 会话直接 steer → input_delivery=chat 新轮 ──
	conn2 := s.dialWS()
	defer func() { _ = conn2.Close() }()
	idleID := s.createSession(conn2, "sm-steer-idle-"+suffix, "agent", "SM-STEER-IDLE-"+suffix)
	const idleToken = "IDLE-STEER-4182"
	idleTurn := s.runChatTurn(conn2, "sm-steer-idle-1", idleID, map[string]any{
		"query": "只回复令牌 " + idleToken, "content": "只回复令牌 " + idleToken,
		"mode": "agent.work.normal", "input_mode": "steer",
	}, 2*time.Minute)
	s.Require().Empty(idleTurn.chatError, "空闲 steer 不应出现 chat.error: %s", idleTurn.chatError)
	s.Require().True(idleAcceptedChat(idleTurn), "空闲 steer 应收到 runtime.accepted input_delivery=chat；events=%v", idleTurn.events)
	s.Require().Contains(idleTurn.finalText, idleToken, "空闲 steer 应作为新轮产出令牌")
}

// Test05_普通对话相位与历史缓冲 普通 chat.send（无 steer）也发首帧 output_phase
// （applied_input_ids=[]），chat.delta/final 携带 output_phase_id/output_order/
// timestamp；无 chat.input_received；历史缓冲聚合为 chat.final 且不落原始 delta。
func (s *SessionMessagingE2ESuite) Test05_普通对话相位与历史缓冲() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	sessionID := s.createSession(conn, "sm-phase-"+suffix, "agent", "SM-PHASE-"+suffix)
	const token = "NORMAL-PHASE-5821"
	s.sendChatSendReq(conn, "sm-phase-main-1", sessionID, map[string]any{
		"query":   "只回复令牌 " + token + "，不要调用任何工具，也不要输出其他内容。",
		"content": "只回复令牌 " + token + "，不要调用任何工具，也不要输出其他内容。",
		"mode":    "agent.work.normal",
	})

	var (
		outputPhaseSeen  bool
		phaseID          string
		appliedIDsEmpty  bool
		inputTimestampOK bool
		deltaStamped     bool
		finalStamped     bool
		sawInputReceived bool
		sawSuppressed    bool
		finalSeen        bool
		finalText        string
		chatErr          string
	)
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) && !finalSeen {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			s.Failf("WS 读取中断", "%v", err)
			break
		}
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		if sid := payloadString(frame, "session_id"); sid != "" && sid != sessionID {
			continue
		}
		evt := staleEventName(frame)
		payload, _ := frame["payload"].(map[string]any)
		switch evt {
		case "chat.output_phase":
			outputPhaseSeen = true
			phaseID, _ = payload["output_phase_id"].(string)
			if ids := smStringSlice(payload["applied_input_ids"]); len(ids) == 0 {
				appliedIDsEmpty = true
			}
			if ts, ok := payload["input_timestamp"].(float64); ok && ts > 0 {
				inputTimestampOK = true
			}
			s.T().Logf("normal output_phase: phase=%s applied=%v", phaseID, payload["applied_input_ids"])
		case "chat.input_received":
			sawInputReceived = true
		case "chat.delta":
			if payloadBool(frame, "output_suppressed") {
				sawSuppressed = true
			}
			if p, _ := payload["output_phase_id"].(string); p == phaseID && p != "" {
				if _, ok := payload["output_order"].(map[string]any); ok {
					if ts, ok := payload["timestamp"].(float64); ok && ts > 0 {
						deltaStamped = true
					}
				}
			}
		case "chat.final":
			finalText = extractFinalText(frame)
			finalSeen = true
			if p, _ := payload["output_phase_id"].(string); p == phaseID && p != "" {
				if _, ok := payload["output_order"].(map[string]any); ok {
					if ts, ok := payload["timestamp"].(float64); ok && ts > 0 {
						finalStamped = true
					}
				}
			}
			s.T().Logf("normal chat.final: %s", staleTruncateJSON(payload, 400))
		case "chat.error":
			chatErr = extractErrorText(frame)
			finalSeen = true
		}
	}
	s.Require().Empty(chatErr, "普通对话不应出现 chat.error: %s", chatErr)
	s.Require().True(finalSeen, "普通对话应有 chat.final")
	s.Require().True(outputPhaseSeen, "普通对话首帧模型调用也应发 chat.output_phase")
	s.Require().Len(phaseID, 32, "output_phase_id 应为 32 位 hex（uuid4().hex 对齐）")
	s.Require().True(appliedIDsEmpty, "普通对话首帧 output_phase 的 applied_input_ids 应为空")
	s.Require().True(inputTimestampOK, "chat.output_phase 应带正整数 input_timestamp")
	s.Require().True(deltaStamped, "普通对话 chat.delta 应携带 output_phase_id/output_order/timestamp")
	s.Require().True(finalStamped, "普通对话 chat.final 应携带 output_phase_id/output_order/timestamp")
	s.Require().False(sawInputReceived, "普通 chat.send 不应发 chat.input_received")
	s.Require().False(sawSuppressed, "普通对话不应出现 output_suppressed")
	s.Require().Contains(finalText, token, "普通对话最终输出应含令牌")

	historyMsgs := s.readHistoryViaGet(sessionID)
	finalHistoryFound := false
	for _, msg := range historyMsgs {
		et, _ := msg["event_type"].(string)
		if et == "chat.delta" || et == "chat.output_phase" || et == "chat.input_received" {
			s.T().Errorf("普通对话历史不应落 %s 原始记录: %#v", et, msg)
		}
		if et == "chat.final" {
			if content, _ := msg["content"].(string); strings.Contains(content, token) {
				finalHistoryFound = true
				if p, _ := msg["output_phase_id"].(string); p == "" {
					s.T().Errorf("普通对话历史 chat.final 应保留 output_phase_id: %#v", msg)
				}
				if _, ok := msg["completed_at"].(float64); !ok {
					s.T().Errorf("普通对话历史 chat.final 应带 completed_at: %#v", msg)
				}
			}
		}
	}
	s.Require().True(finalHistoryFound, "普通对话历史应有聚合 chat.final（含令牌）")
}

// Test04_团队暂停收尾链 chat.interrupt pause → processing_status complete 帧。
func (s *SessionMessagingE2ESuite) Test04_团队暂停收尾链() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	sessionID := fmt.Sprintf("sm-team-pause-%d", time.Now().UnixNano())
	prompt := "请用中文非常详细地说明团队协作的八个步骤，至少 1500 字，不要调用任何工具。"
	s.sendChatSendReq(conn, "sm-team-chat-1", sessionID, map[string]any{
		"session_id": sessionID, "mode": "team", "query": prompt, "content": prompt,
	})
	// 等活跃流出现后发 pause。
	frameCh := make(chan map[string]any, 256)
	go func() {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Minute))
			_, data, err := conn.ReadMessage()
			if err != nil {
				close(frameCh)
				return
			}
			var frame map[string]any
			if json.Unmarshal(data, &frame) == nil {
				frameCh <- frame
			}
		}
	}()
	started := false
	pauseSent := false
	pauseResponded := false
	pauseCompleted := false
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) && !pauseCompleted {
		select {
		case frame, ok := <-frameCh:
			if !ok {
				break
			}
			if sid := payloadString(frame, "session_id"); sid != "" && sid != sessionID {
				continue
			}
			evt := staleEventName(frame)
			payload, _ := frame["payload"].(map[string]any)
			if evt != "" && evt != "chat.delta" && evt != "chat.reasoning" && evt != "keepalive" {
				s.T().Logf("team 帧: evt=%s payload=%s", evt, staleTruncateJSON(payload, 400))
			}
			if !started && evt == "chat.delta" {
				started = true
				pauseSent = true
				req := map[string]any{
					"type":   "req",
					"id":     "sm-team-pause-req-1",
					"method": "chat.interrupt",
					"params": map[string]any{"intent": "pause", "session_id": sessionID, "mode": "team"},
				}
				raw, _ := json.Marshal(req)
				s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
				s.T().Logf("已发送 chat.interrupt intent=pause")
			}
			if staleFid(frame) == "sm-team-pause-req-1" {
				pauseResponded = true
				if okv, exists := frame["ok"].(bool); exists {
					s.Require().True(okv, "pause 响应应成功: %s", staleTruncateJSON(frame, 800))
				}
			}
			if pauseSent && evt == "chat.processing_status" && payloadBool(frame, "is_complete") && !payloadBool(frame, "is_processing") {
				pauseCompleted = true
			}
			if evt == "chat.error" {
				s.T().Logf("team chat.error: %s", extractErrorText(frame))
			}
		case <-time.After(deadline.Sub(time.Now())):
			break
		}
	}
	s.Require().True(started, "团队轮应真实启动（需 modes.team 配置）")
	s.Require().True(pauseSent, "应发送 pause 请求")
	s.Require().True(pauseResponded, "pause 应有响应帧")
	s.Require().True(pauseCompleted, "pause 后应收到 chat.processing_status is_complete=true 出站帧")
}

// ──────────────────────────── 进程/配置辅助 ────────────────────────────

// buildUapclaw 构建 uapclaw 二进制（裸构建失败补 mupdf 伴生库重试）。
func (s *SessionMessagingE2ESuite) buildUapclaw() {
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
		cmd.Dir = repoRoot(s.T())
		if ldflags != "" {
			cmd.Env = append(os.Environ(),
				"CGO_ENABLED=1",
				"CGO_LDFLAGS_ALLOW=.*",
				"CGO_LDFLAGS="+ldflags,
			)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			s.T().Logf("go build 失败（ldflags=%q）: %v\n%s", ldflags, err, out)
		}
		return err
	}
	if err := build(""); err != nil {
		s.Require().NoError(build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建 uapclaw 失败")
	}
}

// writeConfig 落隔离 config.yaml（真实 LLM + 单 agent 默认 + 团队模式）。
func (s *SessionMessagingE2ESuite) writeConfig() {
	apiKey := staleAskUserAPIKey()
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("LLM_MODEL_NAME")
	if modelName == "" {
		modelName = "deepseek-v4.1-flash"
	}
	configYaml := "workspace:\n" +
		"  path: \"" + s.dataDir + "\"\n" +
		"preferred_language: zh\n" +
		"modes:\n" +
		"  team:\n" +
		"    jiuwen_team:\n" +
		"      team_name: \"sm_e2e_team\"\n" +
		"      lifecycle: persistent\n" +
		"      teammate_mode: build_mode\n" +
		"      spawn_mode: inprocess\n" +
		"      enable_fork: true\n" +
		"      workspace:\n" +
		"        enabled: false\n" +
		"models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_ark_sm_e2e\"\n" +
		"      name: \"ark\"\n" +
		"      model_client_config:\n" +
		"        client_provider: \"OpenAI\"\n" +
		"        api_base: \"" + apiBase + "\"\n" +
		"        api_key: \"" + apiKey + "\"\n" +
		"        model_name: \"" + modelName + "\"\n" +
		"        verify_ssl: false\n" +
		"        timeout: 300\n" +
		"      model_config_obj:\n" +
		"        model_name: \"" + modelName + "\"\n" +
		"      is_default: true\n"
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// startAppProcess 拉起 app 进程并等端口监听。
func (s *SessionMessagingE2ESuite) startAppProcess() {
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", s.wsPort),
		"--no-browser")
	cmd.Dir = repoRoot(s.T())
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+filepath.Join(s.dataDir, "config", "config.yaml"),
		"UAPCLAW_RESOURCES_DIR="+filepath.Join(repoRoot(s.T()), "resources"),
		"UAPCLAW_NO_BROWSER=1",
	)
	stderr, err := cmd.StderrPipe()
	s.Require().NoError(err)
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.logPath = filepath.Join(s.dataDir, "app_stderr.log")
	logFile, ferr := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if ferr == nil {
		_, _ = logFile.WriteString("\n===== app process start =====\n")
		go func() { _, _ = io.Copy(logFile, stderr); _ = logFile.Close() }()
	}
	s.stop = func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d；日志：%s", s.wsPort, s.readLogTail())
}

// restartAppProcess 停旧进程后以同一数据目录重启。
func (s *SessionMessagingE2ESuite) restartAppProcess() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.startAppProcess()
}

// freePort 取空闲端口。
func (s *SessionMessagingE2ESuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// messagesDBPath 跨会话消息 sqlite 落盘路径。
func (s *SessionMessagingE2ESuite) messagesDBPath() string {
	return filepath.Join(s.dataDir, "session_messages.sqlite3")
}

// readLogTail 读取子进程日志尾部。
func (s *SessionMessagingE2ESuite) readLogTail() string {
	if s.logPath == "" {
		return ""
	}
	data, _ := os.ReadFile(s.logPath)
	text := string(data)
	if len(text) > 4000 {
		return text[len(text)-4000:]
	}
	return text
}

// ──────────────────────────── WS 协议辅助 ────────────────────────────

// dialWS 连接 /ws 并等 connection.ack。
func (s *SessionMessagingE2ESuite) dialWS() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 连接失败")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			_ = conn.SetReadDeadline(time.Time{})
			return conn
		}
	}
	s.T().Fatal("20s 内未收到 connection.ack")
	return nil
}

// createSession 创建持久化会话返回 session_id。
func (s *SessionMessagingE2ESuite) createSession(conn *websocket.Conn, token, mode, title string) string {
	reqID := "sm-create-" + token
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "session.create",
		"params": map[string]any{
			"create_token":    token,
			"mode":            mode,
			"title":           title,
			"persist_session": true,
		},
	}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
	var sessionID string
	s.collectRaw(conn, 30*time.Second, func(frame map[string]any) bool {
		if staleFid(frame) == reqID {
			if payload, ok := frame["payload"].(map[string]any); ok {
				sessionID, _ = payload["session_id"].(string)
			}
			return true
		}
		return false
	})
	s.Require().NotEmpty(sessionID, "session.create 未返回 session_id（token=%s）", token)
	return sessionID
}

// sendChatSendReq 发送 chat.send 请求（params 自带 session_id 或由调用方填）。
func (s *SessionMessagingE2ESuite) sendChatSendReq(conn *websocket.Conn, reqID, sessionID string, params map[string]any) {
	if _, ok := params["session_id"]; !ok {
		params["session_id"] = sessionID
	}
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "chat.send",
		"params": params,
	}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
}

// collectRaw 读取原始帧直到 stop 返回 true 或超时。
func (s *SessionMessagingE2ESuite) collectRaw(conn *websocket.Conn, timeout time.Duration, stop func(map[string]any) bool) []string {
	var out []string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		out = append(out, string(data))
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		if stop(frame) {
			break
		}
	}
	return out
}

// request 发送 req 并等待同 id 的 res 帧。
func (s *SessionMessagingE2ESuite) request(conn *websocket.Conn, reqID, method string, params map[string]any, timeout time.Duration) map[string]any {
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
	var result map[string]any
	s.collectRaw(conn, timeout, func(frame map[string]any) bool {
		if staleFid(frame) == reqID {
			result = frame
			return true
		}
		return false
	})
	return result
}

// runChatTurn 执行一轮 chat.send 并收集事件到终态。
func (s *SessionMessagingE2ESuite) runChatTurn(
	conn *websocket.Conn, reqID, sessionID string, params map[string]any, timeout time.Duration,
) *smChatTurn {
	turn := &smChatTurn{}
	// 发送前先记录起始（调用方保证当前没有并发读）。
	s.sendChatSendReq(conn, reqID, sessionID, params)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			turn.chatError = "WS 读取中断: " + err.Error()
			break
		}
		turn.rawFrames = append(turn.rawFrames, string(data))
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		if staleFid(frame) == reqID {
			// unary 错误响应等（ok=false）
			if okv, exists := frame["ok"].(bool); exists && !okv {
				turn.chatError = staleTruncateJSON(frame["payload"], 400)
				break
			}
		}
		evt := staleEventName(frame)
		if evt == "" {
			continue
		}
		if sid := payloadString(frame, "session_id"); sid != "" && sid != sessionID {
			continue
		}
		payload, _ := frame["payload"].(map[string]any)
		turn.events = append(turn.events, evt)
		switch evt {
		case "chat.tool_call":
			name := smToolCallName(payload)
			if name != "" {
				turn.toolCalls = append(turn.toolCalls, name)
				s.T().Logf("tool_call: %s payload=%s", name, staleTruncateJSON(payload, 400))
			}
		case "chat.tool_result":
			res := smToolResultOf(payload)
			turn.toolResults = append(turn.toolResults, res)
			s.T().Logf("tool_result: %s result=%s", res.name, staleTruncateJSON(res.result, 500))
		case "chat.delta":
			if c := payloadString(frame, "content"); c != "" {
				turn.finalText += c
			}
		case "chat.final":
			turn.finalText = extractFinalText(frame)
			s.T().Logf("chat.final: %s", staleTruncateJSON(payload, 800))
			return turn
		case "chat.error":
			turn.chatError = extractErrorText(frame)
			s.T().Logf("chat.error: %s", turn.chatError)
			return turn
		case "runtime.accepted":
			// 记录 accepted 帧（用于 idle steer 断言）
			if payload != nil {
				if d := payloadString(frame, "input_delivery"); d != "" {
					turn.events = append(turn.events, "accepted:"+d)
				}
			}
		}
	}
	return turn
}

// ──────────────────────────── 断言/数据库辅助 ────────────────────────────

// assertToolResultContain 断言指定工具结果含子串。
func (s *SessionMessagingE2ESuite) assertToolResultContain(turn *smChatTurn, toolName, substr string) {
	for _, r := range turn.toolResults {
		if r.name == toolName && strings.Contains(r.result, substr) {
			return
		}
	}
	s.Failf("工具结果不匹配", "期望 %s 结果含 %q；实际=%v", toolName, substr, turn.toolResults)
}

// countToolCall 统计工具调用次数。
func countToolCall(calls []string, name string) int {
	n := 0
	for _, c := range calls {
		if c == name {
			n++
		}
	}
	return n
}

// idleAcceptedChat 是否出现空闲 steer accepted（input_delivery=chat）。
func idleAcceptedChat(turn *smChatTurn) bool {
	for _, e := range turn.events {
		if e == "accepted:chat" {
			return true
		}
	}
	return false
}

// waitHistoryContains 轮询会话持久化历史文件直到包含目标文本。
func (s *SessionMessagingE2ESuite) waitHistoryContains(conn *websocket.Conn, sessionID, substr string, timeout time.Duration) string {
	_ = conn
	path := filepath.Join(s.dataDir, "agent", "sessions", sessionID, "history.json")
	deadline := time.Now().Add(timeout)
	lastText := ""
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			lastText = string(data)
			if strings.Contains(lastText, substr) {
				return lastText
			}
		}
		time.Sleep(time.Second)
	}
	s.T().Logf("等待历史含 %q 超时（session=%s）；最近历史=%s", substr, sessionID, staleTruncateJSON(lastText, 1000))
	return ""
}

// waitRunningAndQueued 等目标邮箱出现 1 running + 1 queued，返回两条 message_id。
func (s *SessionMessagingE2ESuite) waitRunningAndQueued(targetSessionID string, timeout time.Duration) (string, string) {
	dbPath := s.messagesDBPath()
	deadline := time.Now().Add(timeout)
	var firstID, secondID string
	for time.Now().Before(deadline) {
		db, err := sql.Open("sqlite3", dbPath)
		if err == nil {
			rows, qerr := db.Query(
				"SELECT message_id, status FROM session_messages WHERE target_session_id = ? ORDER BY created_at ASC",
				targetSessionID)
			if qerr == nil {
				var runningIDs, queuedIDs []string
				for rows.Next() {
					var id, status string
					if rows.Scan(&id, &status) == nil {
						if status == "running" {
							runningIDs = append(runningIDs, id)
						} else if status == "queued" {
							queuedIDs = append(queuedIDs, id)
						}
					}
				}
				_ = rows.Close()
				if len(runningIDs) >= 1 && len(queuedIDs) >= 1 {
					firstID = runningIDs[0]
					secondID = queuedIDs[0]
					_ = db.Close()
					return firstID, secondID
				}
			}
			_ = db.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("等待邮箱 1 running + 1 queued 超时（target=%s）", targetSessionID)
	return "", ""
}

// waitMessageStatus 轮询消息状态达到期望值。
func (s *SessionMessagingE2ESuite) waitMessageStatus(dbPath, messageID, expected string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		status := s.queryMessageStatus(dbPath, messageID)
		last = status
		if status == expected {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("消息 %s 状态应为 %s，实际 %s", messageID, expected, last)
}

// waitMessageTerminal 等消息进入终态（delivered/succeeded/failed/cancelled）。
func (s *SessionMessagingE2ESuite) waitMessageTerminal(dbPath, messageID string, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		status := s.queryMessageStatus(dbPath, messageID)
		last = status
		switch status {
		case "delivered", "succeeded", "failed", "cancelled":
			return status
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Fatalf("消息 %s 未在超时内进入终态，实际 %s", messageID, last)
	return ""
}

// queryMessageStatus 查询单条消息状态。
func (s *SessionMessagingE2ESuite) queryMessageStatus(dbPath, messageID string) string {
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return ""
	}
	defer func() { _ = db.Close() }()
	var status string
	if qerr := db.QueryRow("SELECT status FROM session_messages WHERE message_id = ?", messageID).Scan(&status); qerr != nil {
		return ""
	}
	return status
}

// ──────────────────────────── 帧解析辅助 ────────────────────────────

// smToolCallName 从 chat.tool_call payload 取工具名。
func smToolCallName(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	tc := payload
	if sub, ok := payload["tool_call"].(map[string]any); ok {
		tc = sub
	}
	for _, key := range []string{"name", "tool_name"} {
		if v, _ := tc[key].(string); v != "" {
			return v
		}
		// 嵌套 function.name 形态（OpenAI 兼容）
		if fn, ok := tc["function"].(map[string]any); ok {
			if v, _ := fn["name"].(string); v != "" {
				return v
			}
		}
	}
	return ""
}

// smToolResultOf 从 chat.tool_result payload 提取工具名与结果文本。
func smToolResultOf(payload map[string]any) smToolResult {
	res := smToolResult{}
	if payload == nil {
		return res
	}
	if v, _ := payload["tool_name"].(string); v != "" {
		res.name = v
	} else if v, _ := payload["name"].(string); v != "" {
		res.name = v
	}
	if v, ok := payload["result"]; ok {
		if str, isStr := v.(string); isStr {
			res.result = str
		} else {
			raw, _ := json.Marshal(v)
			res.result = string(raw)
		}
	}
	return res
}

// smStringSlice 把 payload 里的 []any/[]string 归一成字符串切片。
func smStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// payloadStringMap 取 payload 字符串字段（map 入参版本）。
func payloadStringMap(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	v, _ := payload[key].(string)
	return v
}

// readHistoryViaGet 通过独立 WS 连接经 history.get 流式读取会话历史记录。
func (s *SessionMessagingE2ESuite) readHistoryViaGet(sessionID string) []map[string]any {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()
	reqID := "sm-hist-get-" + fmt.Sprintf("%d", time.Now().UnixNano())
	frame := map[string]any{
		"type": "req", "id": reqID, "method": "history.get", "is_stream": true,
		"params": map[string]any{"session_id": sessionID, "page_idx": 1},
	}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
	var msgs []map[string]any
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var resp map[string]any
		if json.Unmarshal(data, &resp) != nil {
			continue
		}
		evt := staleEventName(resp)
		if evt == "chat.error" {
			s.T().Fatalf("history.get 返回错误: %s", extractErrorText(resp))
		}
		if evt != "history.message" {
			continue
		}
		payload, _ := resp["payload"].(map[string]any)
		if payload == nil {
			continue
		}
		if payload["status"] == "done" {
			break
		}
		if msg, ok := payload["message"].(map[string]any); ok {
			msgs = append(msgs, msg)
		}
	}
	return msgs
}
