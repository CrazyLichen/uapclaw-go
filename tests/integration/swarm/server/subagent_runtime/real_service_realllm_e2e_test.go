//go:build integration && llm

package subagent_runtime

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	sessionruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentRuntimeRealServiceSuite 真服务 + 真实 LLM 端到端集成测试套件。
//
// 拉起真实 uapclaw app 进程，经 WebSocket 发送多轮对话请求，验证常驻子代理运行时
// 完整链路：主 agent 多轮会话上下文、子代理多轮（同一任务内顺序多次工具调用 +
// 同一实例 send_input 再跑一轮）、主等待子完成、六个子代理工具、花名册/活动事件帧、
// 父会话与子代理分桶历史落盘、history.get 流式 done 携带 subagent_ids。
type SubagentRuntimeRealServiceSuite struct {
	isuite.BaseIntegrationSuite
	// binPath 真实 uapclaw 二进制路径
	binPath string
	// dataDir 隔离数据根目录（UAPCLAW_DATA_DIR）
	dataDir string
	// workspaceDir 会话工作区目录（react.workspace_dir）
	workspaceDir string
	// configPath 隔离配置文件路径
	configPath string
	// diagLogPath 子进程 stdout/stderr 日志路径
	diagLogPath string
	// wsPort WebSocket 监听端口
	wsPort int
	// stopApp 停止子进程回调
	stopApp func()
}

// subagentRealWSClient 真实服务 WebSocket 测试客户端。
type subagentRealWSClient struct {
	// t 测试句柄
	t *testing.T
	// conn WebSocket 连接
	conn *websocket.Conn
	// frames 已读取的全部帧
	frames []map[string]any
	// seq 请求序号
	seq int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSubagentRuntimeRealService 套件入口；LLM_API_KEY 为空即跳过。
func TestSubagentRuntimeRealService(t *testing.T) {
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		t.Skip("LLM_API_KEY 未设置：跳过真实 uapclaw 服务 + 真实 LLM 子代理运行时端到端用例")
	}
	suite.Run(t, new(SubagentRuntimeRealServiceSuite))
}

// SetupSuite 准备隔离数据目录、自定义子代理、配置并拉起真实 uapclaw app。
func (s *SubagentRuntimeRealServiceSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.workspaceDir = filepath.Join(s.dataDir, "workspace")
	s.Require().NoError(os.MkdirAll(s.workspaceDir, 0o755))
	s.seedWorkspace()
	s.binPath = s.buildUapclaw()
	s.writeConfig()
	s.startApp()
}

// TearDownSuite 停止真实服务进程并回收基类资源。
func (s *SubagentRuntimeRealServiceSuite) TearDownSuite() {
	s.stopAppProcess()
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestRuntimeAndHistoryFlow 验证真实 LLM 驱动完整链路：主多轮会话 + 子代理多轮 +
// 主等待子完成 + 六个子代理工具 + 历史落盘与检索。
func (s *SubagentRuntimeRealServiceSuite) TestRuntimeAndHistoryFlow() {
	defer func() {
		if s.T().Failed() {
			s.T().Logf("uapclaw app 日志尾部：\n%s", s.readAppLogTail(80))
			s.T().Logf("uapclaw app 子代理相关日志：\n%s", s.readAppLogMatching(
				"SubagentRail", "subagent_runtime", "buildConfiguredSubagents", "custom agent",
				"subagent_spawn", "Registered tools", "No subagents configured",
				"failed to parse agent file", "adapter initialized"))
		}
	}()

	client := s.dialWS()
	defer client.close()

	cluePath := filepath.Join(s.workspaceDir, "clue.txt")
	verifyPath := filepath.Join(s.workspaceDir, "verify.txt")

	// 第 1 轮：主 agent 在同一 turn 内 spawn → wait，子代理按线索分两轮 read_file，
	// 主 agent 等到子代理进入终态并拿到最终输出后再总结（主等子完成）。
	var (
		sessionID string
		subID     string
		frames    []map[string]any
	)
	// 真实 LLM 对工具调用有随机性：最多重试 2 轮（每轮新会话）
	for attempt := 1; attempt <= 2; attempt++ {
		sid := client.createSession(fmt.Sprintf("subagent-runtime-real-%d", attempt))
		query := fmt.Sprintf(
			"请严格按以下步骤执行（不要跳步，所有工具都可用；该子代理在后续轮次还会继续使用，"+
				"本轮及后续请勿调用 subagent_close 或 subagent_resume）：\n"+
				"1）调用 subagent_spawn 工具，参数：subagent_type=\"verification_agent\"，"+
				"task_description=\"请分两步完成：第一步调用 read_file 读取文件 %s；第二步按照该文件内容的指示，"+
				"调用 read_file 读取它指定的文件；最后只回复第二个文件的内容，不要添加解释。\"，"+
				"display_name=\"校验员\"，role=\"验证\"；\n"+
				"2）从 subagent_spawn 的返回中取出 subagent_id，调用 subagent_wait 工具，"+
				"参数 subagent_ids 设为只含该 subagent_id 的数组，timeout_ms 设为 120000；\n"+
				"3）用一句话总结子代理返回的最终内容。",
			filepath.ToSlash(cluePath),
		)
		turnFrames := client.sendChatCollect(sid, query)
		candidateID, updates := collectRealSubagentUpdates(turnFrames)
		waitText := toolResultText(turnFrames, "subagent_wait")
		if candidateID != "" && hasSubagentCompleted(updates) &&
			hasToolCall(turnFrames, "subagent_spawn") && hasToolCall(turnFrames, "subagent_wait") &&
			!hasToolCall(turnFrames, "subagent_close") &&
			strings.Contains(waitText, "SECRET-42") {
			sessionID, subID, frames = sid, candidateID, turnFrames
			break
		}
		s.T().Logf("第 %d 轮未完整触发 subagent_spawn→subagent_wait（子代理两轮读取）事件链，重试", attempt)
	}
	s.Require().NotEmpty(sessionID, "真实 LLM 应触发 subagent_spawn/subagent_wait 完整事件链")
	s.Require().NotEmpty(subID, "应能从 chat.subtask_update 帧解析 subagent_id")

	// 第 1 轮断言：花名册状态推进
	updates := realSubagentUpdatesFor(frames, subID)
	s.Require().NotEmpty(updates, "应出现子代理 chat.subtask_update 帧")
	legacyStatuses := make([]string, 0, len(updates))
	for _, update := range updates {
		legacy, _ := update["legacy_status"].(string)
		legacyStatuses = append(legacyStatuses, legacy)
	}
	s.Contains(legacyStatuses, "starting", "花名册应先出现 starting 状态: %v", legacyStatuses)
	s.Equal("completed", legacyStatuses[len(legacyStatuses)-1], "终态应为 completed: %v", legacyStatuses)
	firstStatus, _ := updates[0]["status"].(string)
	s.Contains([]string{"pending_init", "running"}, firstStatus, "首帧状态应为 pending_init 或 running")
	lastStatus, _ := updates[len(updates)-1]["status"].(string)
	s.NotContains([]string{"pending_init", "running"}, lastStatus, "终态不应停留在运行中")

	// 主等子完成：wait 返回子代理两轮顺序读取（clue.txt 指示 secret.txt）后的最终输出，
	// 且等待到终态 idle、未超时；父 agent 最终消息也汇总了该输出。
	waitText := toolResultText(frames, "subagent_wait")
	s.Contains(waitText, "SECRET-42", "subagent_wait 应返回子代理两轮读取后的最终输出: %s", waitText)
	s.Contains(waitText, "status: completed", "subagent_wait 应等到子代理终态 completed: %s", waitText)
	s.NotContains(waitText, "Timed out", "subagent_wait 不应超时返回: %s", waitText)
	s.True(hasToolCall(frames, "subagent_spawn"), "应出现 subagent_spawn 工具调用帧")
	s.True(hasToolCall(frames, "subagent_wait"), "应出现 subagent_wait 工具调用帧")
	s.True(hasFinalContaining(frames, "SECRET-42"), "第 1 轮 chat.final 应汇总子代理输出 SECRET-42")
	s.True(hasNonEmptyFinal(frames), "应出现非空 chat.final 帧")

	// 活动事件：ActivityProjector 只投影子代理流中的 llm_reasoning/tool_call/tool_result
	// chunk。自定义子代理（与 Python _agent_def_to_subagent_config 一致）不带
	// stream_event rail，模型未返回 reasoning_content 时不会产生活动帧；出现时必须
	// 归属目标子代理（活动投影链路由 Task 23 假 chunk 集成用例覆盖）。
	activityPresent := hasSubagentActivity(frames, subID)
	for _, frame := range frames {
		if realEventName(frame) != "chat.subagent_activity" {
			continue
		}
		payload := realEventPayload(frame)
		id, _ := payload["subagent_id"].(string)
		if id == "" {
			id, _ = payload["task_id"].(string)
		}
		s.Equal(subID, id, "chat.subagent_activity 帧应归属目标子代理")
	}

	// history.get 流式 done 帧携带 subagent_ids
	donePayload := client.historyGetStreamDone(sessionID, 1)
	s.Require().NotNil(donePayload, "history.get 流应返回 done 帧")
	s.Contains(stringList(donePayload["subagent_ids"]), subID, "history.get done 应携带 subagent_ids: %+v", donePayload)

	// 落盘检查：父会话历史（legacy history.json，cursor 读取时迁移为 history.jsonl）与子代理分桶
	sessionsDir := filepath.Join(s.dataDir, "agent", "sessions")
	parentLegacyPath := filepath.Join(sessionsDir, sessionID, "history.json")
	parentJSONLPath := filepath.Join(sessionsDir, sessionID, "history.jsonl")
	bucketPath := filepath.Join(sessionsDir, sessionID, "subagents",
		sessionruntime.SubagentHistoryDirName(subID), "history.jsonl")
	parentHistoryPath := ""
	s.Require().Eventually(func() bool {
		for _, candidate := range []string{parentLegacyPath, parentJSONLPath} {
			raw, err := os.ReadFile(candidate)
			if err == nil && len(raw) > 0 {
				parentHistoryPath = candidate
				break
			}
		}
		bucketRaw, bucketErr := os.ReadFile(bucketPath)
		return parentHistoryPath != "" && bucketErr == nil && len(bucketRaw) > 0
	}, 15*time.Second, 200*time.Millisecond, "父历史与子代理分桶历史应落盘")

	parentRecords := decodeHistoryRecords(s.T(), parentHistoryPath)
	s.Require().NotEmpty(parentRecords, "父会话历史不应为空")
	for _, record := range parentRecords {
		s.NotEqual("subagent", record["channel_id"], "父会话历史不应混入子代理记录: %+v", record)
	}
	bucketRecords := decodeHistoryJSONL(s.T(), bucketPath)
	s.Require().NotEmpty(bucketRecords, "子代理分桶 history.jsonl 不应为空")
	eventTypes := map[string]bool{}
	for _, record := range bucketRecords {
		s.Equal("subagent", record["channel_id"], "子代理分桶记录 channel_id 应为 subagent: %+v", record)
		if et, _ := record["event_type"].(string); et != "" {
			eventTypes[et] = true
		}
	}
	s.True(eventTypes["chat.subtask_update"], "子代理分桶应含花名册记录，实际事件类型: %v", eventTypes)
	if activityPresent {
		s.True(eventTypes["chat.subagent_activity"], "子代理分桶应含活动记录，实际事件类型: %v", eventTypes)
	}
	s.True(eventTypes["chat.final"], "子代理分桶应含转写最终消息记录，实际事件类型: %v", eventTypes)
	s.Contains(subagentFinalContents(bucketRecords), "SECRET-42", "子代理分桶应保存第一轮最终消息")

	// 第 2 轮（同一父会话多轮）：不调用任何工具，基于上一轮对话上下文直接回答。
	// 校验主 agent 多轮会话记忆（上一轮 wait 得到的子代理输出）与父历史多轮落盘。
	contextFrames, ok := client.sendChatUntil(sessionID,
		"这是同一会话的后续轮次。请直接根据上一轮对话中你调用 subagent_wait 得到的子代理最终输出回答："+
			"子代理最终报告的第二个文件内容是什么？不要调用任何工具，只回复该内容。",
		3,
		func(turnFrames, _ []map[string]any) bool {
			return hasFinalContaining(turnFrames, "SECRET-42") && !hasAnyToolCall(turnFrames)
		})
	s.Require().True(ok, "第 2 轮应基于上一轮对话上下文直接回答 SECRET-42（且不调用工具）")
	s.True(hasFinalContaining(contextFrames, "SECRET-42"), "第 2 轮 chat.final 应包含 SECRET-42")

	doneAfterContext := client.historyGetStreamDone(sessionID, 1)
	s.Require().NotNil(doneAfterContext, "第 2 轮后 history.get 流应返回 done 帧")
	s.Contains(stringList(doneAfterContext["subagent_ids"]), subID, "第 2 轮后 history.get done 应持续携带 subagent_ids")
	parentRecords = waitParentHistoryUserTurns(s.T(), []string{parentJSONLPath, parentLegacyPath}, 2)
	for _, record := range parentRecords {
		s.NotEqual("subagent", record["channel_id"], "父会话历史不应混入子代理记录: %+v", record)
	}

	// 第 3 轮（同一子代理实例多轮）：subagent_send_input 投递后续任务 + subagent_wait 等待完成。
	sendPrompt := fmt.Sprintf(
		"继续操作同一个子代理（不要新建子代理）。请严格按以下步骤执行，"+
			"本轮不要调用 subagent_close、subagent_resume 或 subagent_list（关闭操作在后面的轮次单独进行）：\n"+
			"1）调用 subagent_send_input 工具，参数 subagent_id=\"%s\"，"+
			"query=\"请调用 read_file 读取文件 %s 并只回复文件内容\"；\n"+
			"2）调用 subagent_wait 工具，参数 subagent_ids=[\"%s\"]，timeout_ms=120000；\n"+
			"3）原样回复子代理的最终内容。",
		subID, filepath.ToSlash(verifyPath), subID)
	sendFrames, ok := client.sendChatUntil(sessionID, sendPrompt, 3,
		func(_ []map[string]any, allFrames []map[string]any) bool {
			return hasToolCall(allFrames, "subagent_send_input") && hasToolCall(allFrames, "subagent_wait") &&
				strings.Contains(toolResultText(allFrames, "subagent_wait"), "VERIFY-OK")
		})
	s.Require().True(ok, "第 3 轮应完成 subagent_send_input→subagent_wait 同一子代理第二轮任务")
	s.True(hasToolCall(sendFrames, "subagent_send_input"), "应出现 subagent_send_input 工具调用帧")
	s.True(hasToolCall(sendFrames, "subagent_wait"), "应出现第二轮 subagent_wait 工具调用帧")
	sendWaitText := toolResultText(sendFrames, "subagent_wait")
	s.Contains(sendWaitText, "VERIFY-OK", "第二轮 subagent_wait 应返回子代理读到的 VERIFY-OK: %s", sendWaitText)
	s.Contains(sendWaitText, "status: completed", "第二轮 subagent_wait 应等到终态 completed: %s", sendWaitText)
	s.NotContains(sendWaitText, "Timed out", "第二轮 subagent_wait 不应超时: %s", sendWaitText)
	sendUpdates := realSubagentUpdatesFor(sendFrames, subID)
	s.Require().NotEmpty(sendUpdates, "同一子代理第二轮应产生 chat.subtask_update 帧")
	sendLegacyStatuses := make([]string, 0, len(sendUpdates))
	for _, update := range sendUpdates {
		legacy, _ := update["legacy_status"].(string)
		sendLegacyStatuses = append(sendLegacyStatuses, legacy)
	}
	s.Contains(sendLegacyStatuses, "starting", "同一子代理第二轮应重新进入 starting: %v", sendLegacyStatuses)
	s.Equal("completed", sendLegacyStatuses[len(sendLegacyStatuses)-1], "同一子代理第二轮终态应为 completed: %v", sendLegacyStatuses)
	s.True(hasFinalContaining(sendFrames, "VERIFY-OK"), "第 3 轮 chat.final 应包含 VERIFY-OK")

	// 同一子代理实例分桶累积两轮任务输出（第一轮 SECRET-42、第二轮 VERIFY-OK）
	_ = client.historyGetStreamDone(sessionID, 1)
	s.Require().Eventually(func() bool {
		raw, err := os.ReadFile(bucketPath)
		if err != nil || len(raw) == 0 {
			return false
		}
		records, ok := tryDecodeHistoryRecords(raw)
		if !ok {
			return false
		}
		finals := subagentFinalContents(records)
		return strings.Contains(finals, "SECRET-42") && strings.Contains(finals, "VERIFY-OK")
	}, 15*time.Second, 200*time.Millisecond, "子代理分桶应累积同一实例两轮最终消息（SECRET-42 与 VERIFY-OK）")

	// 第 4 轮（同进程同会话多轮）：subagent_list 核对容量输出与存活行
	capacityRe := regexp.MustCompile(`Capacity:\s*\d+/10`)
	capacityFrames, ok := client.sendChatUntil(sessionID,
		"请调用 subagent_list 工具查看当前子代理列表，并把工具返回的完整文本（包括 Capacity 那一行）原样贴在回复里。"+
			"本轮不要调用 subagent_close（下一轮才关闭）。",
		3,
		func(_ []map[string]any, allFrames []map[string]any) bool {
			return capacityRe.MatchString(marshalFrames(allFrames))
		})
	s.Require().True(ok, "第 4 轮应出现 subagent_list 的 Capacity: X/10 输出；本轮帧数=%d", len(capacityFrames))
	s.Contains(toolResultText(capacityFrames, "subagent_list"), subID, "subagent_list 输出应包含当前子代理 id")

	// 第 5 轮：subagent_close 关闭子代理并落花名册 closed 状态
	closeFrames, ok := client.sendChatUntil(sessionID,
		fmt.Sprintf("请调用 subagent_close 工具关闭子代理，参数 subagent_id=\"%s\"，然后原样回复工具返回内容。", subID),
		3,
		func(_ []map[string]any, allFrames []map[string]any) bool {
			return hasToolCall(allFrames, "subagent_close")
		})
	s.Require().True(ok, "第 5 轮应出现 subagent_close 工具调用帧")
	s.Contains(toolResultText(closeFrames, "subagent_close"), subID, "subagent_close 返回应包含 subagent_id")
	closeUpdates := realSubagentUpdatesFor(closeFrames, subID)
	s.Require().NotEmpty(closeUpdates, "关闭子代理应产生 chat.subtask_update 帧")
	closeLastStatus, _ := closeUpdates[len(closeUpdates)-1]["status"].(string)
	s.Equal("closed", closeLastStatus, "关闭后花名册状态应为 closed: %+v", closeUpdates[len(closeUpdates)-1])
	// 注：subagent_resume 需要子代理会话已在 checkpointer 存在（Python control.resume /
	// session_manager.restore 同样检查 session_exists）。默认任务循环由外部传入会话
	// （owns_session=False），每轮结束只 close_stream 不 commit（Python
	// SubagentInstance._finalize_turn_inner / DeepAgent.stream 同构），因此真实
	// persistence checkpointer 下关闭后 resume 会返回 123029；该路径由单测（内存
	// checkpointer）与假 chunk 集成用例覆盖，此处不强行断言。
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// seedWorkspace 预置子代理要读取的校验文件与自定义子代理定义。
func (s *SubagentRuntimeRealServiceSuite) seedWorkspace() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.workspaceDir, "verify.txt"),
		[]byte("VERIFY-OK\n"), 0o644))
	// clue.txt 指向 secret.txt：子代理必须先读 clue.txt 才能知道第二个文件，
	// 用于验证子代理自身多轮工具调用（两次顺序 read_file）。
	s.Require().NoError(os.WriteFile(filepath.Join(s.workspaceDir, "clue.txt"),
		[]byte("请继续调用 read_file 读取同目录下的 secret.txt，然后只回复该文件的内容。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.workspaceDir, "secret.txt"),
		[]byte("SECRET-42\n"), 0o644))
	agentsDir := filepath.Join(s.dataDir, ".uapclaw", "agents")
	s.Require().NoError(os.MkdirAll(agentsDir, 0o755))
	agentMarkdown := `---
name: verification_agent
description: 子代理运行时端到端校验子代理
tools:
  - read_file
max_iterations: 6
---
你是校验子代理。收到任务后，请严格按任务描述分步调用 read_file 读取文件：
如果任务要求先读一个文件再按其中指示读取另一个文件，必须完成两次 read_file 调用；
最后只回复任务要求的最终文件内容，不要调用其他工具，不要添加解释。
`
	s.Require().NoError(os.WriteFile(filepath.Join(agentsDir, "verification_agent.md"),
		[]byte(agentMarkdown), 0o644))
}

// repoRoot 定位仓库根目录。
func (s *SubagentRuntimeRealServiceSuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	s.Require().NoError(err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// buildUapclaw 构建真实 uapclaw 二进制（优先使用 UAPCLAW_E2E_BIN）。
func (s *SubagentRuntimeRealServiceSuite) buildUapclaw() string {
	if bin := strings.TrimSpace(os.Getenv("UAPCLAW_E2E_BIN")); bin != "" {
		return bin
	}
	binPath := filepath.Join(s.T().TempDir(), "uapclaw")
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/uapclaw/")
		cmd.Dir = s.repoRoot()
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
			"构建真实 uapclaw 二进制失败")
	}
	return binPath
}

// writeConfig 写入隔离配置（模型环境变量占位符由子进程解析）。
func (s *SubagentRuntimeRealServiceSuite) writeConfig() {
	configYaml := fmt.Sprintf(`models:
  defaults:
    - model_id: "subagent_real_e2e"
      name: "subagent-real-model"
      model_client_config:
        client_id: "subagent-real-llm-model"
        client_provider: "OpenAI"
        model_name: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
        api_key: "${LLM_API_KEY}"
        api_base: "${LLM_API_BASE:-https://ark.cn-beijing.volces.com/api/coding/v3}"
        timeout: 180
        max_retries: 2
        verify_ssl: true
      model_config_obj:
        model: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
      is_default: true
react:
  workspace_dir: %s
  subagent_runtime:
    enabled: true
  subagents:
    verification_agent:
      enabled: true
`, filepath.ToSlash(s.workspaceDir))
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.configPath = filepath.Join(cfgDir, "config.yaml")
	s.Require().NoError(os.WriteFile(s.configPath, []byte(configYaml), 0o600))
	s.diagLogPath = filepath.Join(s.dataDir, "app.log")
}

// startApp 拉起真实 uapclaw app 并等待端口就绪。
func (s *SubagentRuntimeRealServiceSuite) startApp() {
	s.wsPort = realServiceFreePort(s.T())
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(s.wsPort),
		"--no-browser")
	cmd.Dir = s.repoRoot()
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+s.configPath,
		"UAPCLAW_NO_BROWSER=1",
	)
	diag, err := os.Create(s.diagLogPath)
	s.Require().NoError(err)
	cmd.Stdout = diag
	cmd.Stderr = diag
	s.Require().NoError(cmd.Start(), "拉起真实 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d port=%d log=%s", cmd.Process.Pid, s.wsPort, s.diagLogPath)
	s.stopApp = func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = diag.Close()
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("真实 uapclaw app 60s 内未监听端口 %d（日志 %s）", s.wsPort, s.diagLogPath)
}

// stopAppProcess 停止真实服务子进程（可重复调用）。
func (s *SubagentRuntimeRealServiceSuite) stopAppProcess() {
	if s.stopApp != nil {
		s.stopApp()
		s.stopApp = nil
	}
}

// readAppLogTail 读取 app 日志末尾 maxLines 行。
func (s *SubagentRuntimeRealServiceSuite) readAppLogTail(maxLines int) string {
	raw, err := os.ReadFile(s.diagLogPath)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// readAppLogMatching 读取 app 日志中包含任一关键字的行（用于失败诊断）。
func (s *SubagentRuntimeRealServiceSuite) readAppLogMatching(keywords ...string) string {
	raw, err := os.ReadFile(s.diagLogPath)
	if err != nil {
		return ""
	}
	var matched []string
	for _, line := range strings.Split(string(raw), "\n") {
		for _, kw := range keywords {
			if strings.Contains(line, kw) {
				matched = append(matched, line)
				break
			}
		}
	}
	if len(matched) > 200 {
		matched = matched[len(matched)-200:]
	}
	return strings.Join(matched, "\n")
}

// realServiceFreePort 申请本机空闲端口。
func realServiceFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	return addr.Port
}

// dialWS 建立 WS 连接并等待 connection.ack。
func (s *SubagentRuntimeRealServiceSuite) dialWS() *subagentRealWSClient {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	s.Require().NoError(err, "WS 连接失败")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return &subagentRealWSClient{t: s.T(), conn: conn}
		}
	}
	_ = conn.Close()
	s.T().Fatal("15s 内未收到 connection.ack")
	return nil
}

// close 关闭 WS 连接。
func (c *subagentRealWSClient) close() {
	if c != nil && c.conn != nil {
		_ = c.conn.Close()
	}
}

// call 发送普通请求并等待对应 res 帧，返回 payload。
func (c *subagentRealWSClient) call(method, sessionID string, params map[string]any, timeout time.Duration) map[string]any {
	c.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	c.seq++
	reqID := fmt.Sprintf("subagent-real-%d", c.seq)
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	require.NoError(c.t, err)
	require.NoError(c.t, c.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, readErr := c.conn.ReadMessage()
		require.NoError(c.t, readErr, "读 WS 帧失败 method=%s", method)
		var resp map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &resp))
		c.frames = append(c.frames, resp)
		if resp["type"] == "res" && resp["id"] == reqID {
			require.Equal(c.t, true, resp["ok"], "%s 应成功: %v", method, resp)
			payload, _ := resp["payload"].(map[string]any)
			return payload
		}
	}
	c.t.Fatalf("等待 req %s 的 res 帧超时", reqID)
	return nil
}

// createSession 新建会话并返回 session_id。
func (c *subagentRealWSClient) createSession(title string) string {
	c.t.Helper()
	payload := c.call("session.create", "", map[string]any{
		"title":        title,
		"create_token": fmt.Sprintf("%s-%d", title, time.Now().UnixNano()),
	}, 60*time.Second)
	sessionID, _ := payload["session_id"].(string)
	require.NotEmpty(c.t, sessionID, "session.create 应返回 session_id: %v", payload)
	return sessionID
}

// sendChatCollect 发送一轮对话并收集该轮全部帧。
func (c *subagentRealWSClient) sendChatCollect(sessionID, query string) []map[string]any {
	c.t.Helper()
	from := len(c.frames)
	c.call("chat.send", sessionID, map[string]any{"query": query}, 60*time.Second)
	c.waitProcessingDone(sessionID, from, 180*time.Second)
	out := make([]map[string]any, len(c.frames)-from)
	copy(out, c.frames[from:])
	return out
}

// sendChatUntil 发送一轮对话并按最大尝试次数重试，直到本轮/累计帧满足 predicate。
// 返回累计帧（含此前未命中的尝试，便于对跨重试仍成立的副作用断言）。
func (c *subagentRealWSClient) sendChatUntil(
	sessionID, query string,
	maxAttempts int,
	predicate func(turnFrames, allFrames []map[string]any) bool,
) ([]map[string]any, bool) {
	c.t.Helper()
	var all []map[string]any
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		turnFrames := c.sendChatCollect(sessionID, query)
		all = append(all, turnFrames...)
		if predicate(turnFrames, all) {
			return all, true
		}
		c.t.Logf("第 %d/%d 次尝试未满足条件，重试", attempt, maxAttempts)
	}
	return all, false
}

// waitProcessingDone 等待本会话的 chat.processing_status is_processing=false 事件。
func (c *subagentRealWSClient) waitProcessingDone(sessionID string, fromFrame int, timeout time.Duration) {
	c.t.Helper()
	checkFrame := func(frame map[string]any) bool {
		if frame["type"] != "event" || frame["event"] != "chat.processing_status" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
		if payload == nil {
			return false
		}
		if sid, _ := payload["session_id"].(string); sid != "" && sid != sessionID {
			return false
		}
		isProc, _ := payload["is_processing"].(bool)
		if isProc {
			return false
		}
		complete, hasComplete := payload["is_complete"].(bool)
		return !hasComplete || complete
	}
	for i := fromFrame; i < len(c.frames); i++ {
		if checkFrame(c.frames[i]) {
			return
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, err := c.conn.ReadMessage()
		require.NoError(c.t, err, "等待 chat.processing_status 读帧失败 session=%s", sessionID)
		var frame map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &frame))
		c.frames = append(c.frames, frame)
		if checkFrame(frame) {
			return
		}
	}
	c.t.Fatalf("%s 内未收到 chat.processing_status is_processing=false（%s）；frames=%d", timeout, sessionID, len(c.frames))
}

// historyGetStreamDone 发送 history.get 流式请求并返回 status=done 的 payload。
func (c *subagentRealWSClient) historyGetStreamDone(sessionID string, pageIdx int) map[string]any {
	c.t.Helper()
	c.seq++
	reqID := fmt.Sprintf("subagent-real-history-%d", c.seq)
	frame := map[string]any{
		"type":      "req",
		"id":        reqID,
		"method":    "history.get",
		"is_stream": true,
		"params": map[string]any{
			"session_id": sessionID,
			"page_idx":   pageIdx,
		},
	}
	data, err := json.Marshal(frame)
	require.NoError(c.t, err)
	require.NoError(c.t, c.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, readErr := c.conn.ReadMessage()
		require.NoError(c.t, readErr, "等待 history.get 流帧失败")
		var resp map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &resp))
		c.frames = append(c.frames, resp)
		if resp["type"] == "res" && resp["id"] == reqID {
			require.Equal(c.t, true, resp["ok"], "history.get ack 应成功: %v", resp)
			continue
		}
		if resp["type"] != "event" {
			continue
		}
		payload, _ := resp["payload"].(map[string]any)
		if payload == nil {
			continue
		}
		eventName, _ := resp["event"].(string)
		eventType, _ := payload["event_type"].(string)
		if eventName != "history.message" && eventType != "history.message" {
			continue
		}
		if status, _ := payload["status"].(string); status == "done" {
			return payload
		}
		if status, _ := payload["status"].(string); status == "error" {
			c.t.Fatalf("history.get 流返回错误帧: %+v", payload)
		}
	}
	c.t.Fatalf("30s 内未收到 history.get 流 done 帧（session=%s）", sessionID)
	return nil
}

// realEventName 提取帧事件名（优先 frame.event，其次 payload.event_type）。
func realEventName(frame map[string]any) string {
	if ev, _ := frame["event"].(string); ev != "" {
		return ev
	}
	if payload, ok := frame["payload"].(map[string]any); ok {
		if et, _ := payload["event_type"].(string); et != "" {
			return et
		}
	}
	if et, _ := frame["event_type"].(string); et != "" {
		return et
	}
	return ""
}

// realEventPayload 提取帧 payload（缺失时回退整帧）。
func realEventPayload(frame map[string]any) map[string]any {
	if payload, ok := frame["payload"].(map[string]any); ok && payload != nil {
		return payload
	}
	return frame
}

// collectRealSubagentUpdates 找出本轮首个子代理 ID 及其花名册更新列表。
func collectRealSubagentUpdates(frames []map[string]any) (string, []map[string]any) {
	subID := ""
	for _, frame := range frames {
		if realEventName(frame) != "chat.subtask_update" {
			continue
		}
		payload := realEventPayload(frame)
		id, _ := payload["subagent_id"].(string)
		if id == "" {
			id, _ = payload["task_id"].(string)
		}
		if id != "" {
			subID = id
			break
		}
	}
	if subID == "" {
		return "", nil
	}
	return subID, realSubagentUpdatesFor(frames, subID)
}

// realSubagentUpdatesFor 收集指定子代理的全部 chat.subtask_update payload。
func realSubagentUpdatesFor(frames []map[string]any, subID string) []map[string]any {
	var updates []map[string]any
	for _, frame := range frames {
		if realEventName(frame) != "chat.subtask_update" {
			continue
		}
		payload := realEventPayload(frame)
		id, _ := payload["subagent_id"].(string)
		if id == "" {
			id, _ = payload["task_id"].(string)
		}
		if id != subID {
			continue
		}
		updates = append(updates, payload)
	}
	return updates
}

// hasSubagentCompleted 判断更新序列是否含 starting 且终态为 completed。
func hasSubagentCompleted(updates []map[string]any) bool {
	if len(updates) == 0 {
		return false
	}
	seenStarting := false
	for _, update := range updates {
		if legacy, _ := update["legacy_status"].(string); legacy == "starting" {
			seenStarting = true
		}
	}
	lastLegacy, _ := updates[len(updates)-1]["legacy_status"].(string)
	return seenStarting && lastLegacy == "completed"
}

// hasSubagentActivity 判断是否存在指定子代理的 chat.subagent_activity 帧。
func hasSubagentActivity(frames []map[string]any, subID string) bool {
	for _, frame := range frames {
		if realEventName(frame) != "chat.subagent_activity" {
			continue
		}
		payload := realEventPayload(frame)
		id, _ := payload["subagent_id"].(string)
		if id == "" {
			id, _ = payload["task_id"].(string)
		}
		if id == subID {
			return true
		}
	}
	return false
}

// hasToolCall 判断帧序列中是否出现指定名称的 chat.tool_call。
func hasToolCall(frames []map[string]any, toolName string) bool {
	for _, frame := range frames {
		if realEventName(frame) != "chat.tool_call" {
			continue
		}
		payload := realEventPayload(frame)
		call, _ := payload["tool_call"].(map[string]any)
		if call == nil {
			call = payload
		}
		for _, key := range []string{"name", "tool_name"} {
			if name, _ := call[key].(string); strings.EqualFold(strings.TrimSpace(name), toolName) {
				return true
			}
		}
	}
	return false
}

// hasFinalContaining 判断是否存在内容包含指定子串的 chat.final 帧。
func hasFinalContaining(frames []map[string]any, substr string) bool {
	for _, frame := range frames {
		if realEventName(frame) != "chat.final" {
			continue
		}
		payload := realEventPayload(frame)
		if content, _ := payload["content"].(string); strings.Contains(content, substr) {
			return true
		}
	}
	return false
}

// hasAnyToolCall 判断帧序列中是否出现任意 chat.tool_call。
func hasAnyToolCall(frames []map[string]any) bool {
	for _, frame := range frames {
		if realEventName(frame) == "chat.tool_call" {
			return true
		}
	}
	return false
}

// toolResultText 拼接 chat.tool_result 帧文本（toolName 为空表示全部工具）。
func toolResultText(frames []map[string]any, toolName string) string {
	var b strings.Builder
	for _, frame := range frames {
		if realEventName(frame) != "chat.tool_result" {
			continue
		}
		payload := realEventPayload(frame)
		if toolName != "" {
			name, _ := payload["tool_name"].(string)
			if !strings.EqualFold(strings.TrimSpace(name), toolName) {
				continue
			}
		}
		for _, key := range []string{"rendered_result", "result", "tool_result"} {
			if v, ok := payload[key]; ok && v != nil {
				b.WriteString(fmt.Sprint(v))
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// subagentFinalContents 拼接子代理分桶中全部 chat.final 记录内容。
func subagentFinalContents(records []map[string]any) string {
	parts := make([]string, 0)
	for _, record := range records {
		if et, _ := record["event_type"].(string); et != "chat.final" {
			continue
		}
		if content, _ := record["content"].(string); content != "" {
			parts = append(parts, content)
		}
	}
	return strings.Join(parts, "\n")
}

// hasNonEmptyFinal 判断是否存在内容非空的 chat.final 帧。
func hasNonEmptyFinal(frames []map[string]any) bool {
	for _, frame := range frames {
		if realEventName(frame) != "chat.final" {
			continue
		}
		payload := realEventPayload(frame)
		if content, _ := payload["content"].(string); strings.TrimSpace(content) != "" {
			return true
		}
	}
	return false
}

// tryDecodeHistoryRecords 宽松解码历史文件（legacy JSON 数组或 JSONL）。
// 解码失败（如写入中的半截文件）返回 ok=false 供轮询重试。
func tryDecodeHistoryRecords(raw []byte) ([]map[string]any, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, false
	}
	if strings.HasPrefix(trimmed, "[") {
		var records []map[string]any
		if err := json.Unmarshal([]byte(trimmed), &records); err != nil {
			return nil, false
		}
		return records, true
	}
	records := make([]map[string]any, 0)
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return nil, false
		}
		records = append(records, record)
	}
	return records, len(records) > 0
}

// decodeHistoryRecords 解码历史文件（legacy JSON 数组或 JSONL 逐行记录）。
func decodeHistoryRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err, "读取历史文件失败: %s", path)
	records, ok := tryDecodeHistoryRecords(raw)
	require.True(t, ok, "解析历史记录失败: %s", path)
	return records
}

// waitParentHistoryUserTurns 等待父会话历史（任一候选路径）至少含 minUserTurns 条用户消息。
func waitParentHistoryUserTurns(t *testing.T, candidates []string, minUserTurns int) []map[string]any {
	t.Helper()
	var matched []map[string]any
	require.Eventually(t, func() bool {
		for _, candidate := range candidates {
			raw, err := os.ReadFile(candidate)
			if err != nil || len(raw) == 0 {
				continue
			}
			records, ok := tryDecodeHistoryRecords(raw)
			if !ok {
				continue
			}
			users := 0
			for _, record := range records {
				if role, _ := record["role"].(string); role == "user" {
					users++
				}
			}
			if users >= minUserTurns {
				matched = records
				return true
			}
		}
		return false
	}, 15*time.Second, 200*time.Millisecond, "父会话历史应至少包含 %d 轮用户消息", minUserTurns)
	return matched
}

// decodeHistoryJSONL 逐行解码 history.jsonl 记录。
func decodeHistoryJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err, "读取历史文件失败: %s", path)
	var records []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), "解析历史记录失败: %s", line)
		records = append(records, record)
	}
	return records
}

// stringList 把 JSON 解码出的任意数组转换为字符串列表。
func stringList(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// marshalFrames 将帧序列序列化为字符串供正则匹配。
func marshalFrames(frames []map[string]any) string {
	data, err := json.Marshal(frames)
	if err != nil {
		return ""
	}
	return string(data)
}
