//go:build integration

package subagent_runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	srt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/types"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentEventsHistorySuite 子代理事件帧/历史落盘/history.get/回填集成测试套件。
//
// 跨子系统：swarm/server/adapter（DeepAdapter 流式处理 + 子代理事件投影）、
// swarm/server/runtime/session（子代理分桶历史落盘 + 读取）、
// swarm/server（真实 AgentServer 分发 history.get 流）、swarm/transport（真实通道往返）、
// swarm/e2a（线格式编解码）、common/config（进程内服务配置）。
type SubagentEventsHistorySuite struct {
	isuite.BaseIntegrationSuite
	// agentServer 进程内 AgentServer（history.get 走真实 handleMessage 分发）
	agentServer *server.AgentServer
	// tr 通道传输（与 AgentServer 共享）
	tr *transport.ChannelTransport
	// recvCh 通道接收端（ack 之后持续复用）
	recvCh <-chan []byte
}

// fakeSubagentAgent 子代理执行体测试替身（支持流式 chunk 脚本）。
// 其余 DeepAgentInterface 方法经内嵌接口满足，仅覆写被运行路径实际调用的
// Card/PendingRails/AddRail/Stream。
type fakeSubagentAgent struct {
	hinterfaces.DeepAgentInterface
	// card 子代理身份卡
	card *agentschema.AgentCard
	// chunks 每次 Stream 输出的 chunk 序列
	chunks []subagentStreamChunk
	// chunkGap 相邻 chunk 之间的间隔（给异步活动发射器落盘窗口）
	chunkGap time.Duration
	// holdUntilCancel 为真时 Stream 阻塞到 ctx 取消（模拟长驻运行中）
	holdUntilCancel bool
	// started Stream 被调用后关闭（确认轮次已进入执行，currentRun 已登记）
	started chan struct{}
	// startOnce 保证 started 只关闭一次
	startOnce sync.Once
}

// subagentStreamChunk 测试用子代理流 chunk 条目。
type subagentStreamChunk struct {
	// Type chunk 类型（stream.OutputSchema.Type）
	Type string
	// Payload chunk 载荷
	Payload map[string]any
}

// itestConfigLister 自定义 agent 列表测试桩（实现 adapter.AgentConfigLister）。
type itestConfigLister struct {
	// defs 自定义 agent 定义列表
	defs []*types.AgentDefinition
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSubagentEventsHistorySuite 套件入口。
func TestSubagentEventsHistorySuite(t *testing.T) {
	suite.Run(t, new(SubagentEventsHistorySuite))
}

// TestRuntimeAdapterEvents_帧落盘与HistoryGet 覆盖 runtime 模式产品层完整链路。
//
// 步骤：
//  1. 装配 session-scoped DeepAdapter（react.subagent_runtime.enabled=true +
//     verification_agent 自定义子代理），子代理走 fake Stream 发射推理/工具调用/
//     工具结果/最终答案
//  2. 父 LLM 脚本化调用 subagent_spawn → subagent_wait → 最终文本，收集流帧
//  3. 断言 chat.subtask_update 状态顺序（starting→completed）与
//     chat.subagent_activity 活动帧（thinking/tool_call/tool_result）
//  4. 断言子代理分桶 history.jsonl 含 channel_id="subagent" 的花名册/活动/转写记录，
//     父会话 history.jsonl 不混入子代理记录
//  5. 经真实 AgentServer + ChannelTransport 调用 history.get 流式，done 帧
//     携带 subagent_ids
func (s *SubagentEventsHistorySuite) TestRuntimeAdapterEvents_帧落盘与HistoryGet() {
	const childType = "verification_agent"
	parentID := "it-subagent-events-parent"
	subID := parentID + "_sub_verification_agent"

	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "subagent_events")
	env.WriteConfigYAML(s.T(),
		"  subagent_runtime:\n"+
			"    enabled: true\n"+
			"  subagents:\n"+
			"    "+childType+":\n"+
			"      enabled: true\n",
	)
	d := adapter.NewDeepAdapter()
	d.SetConfigLister(&itestConfigLister{defs: []*types.AgentDefinition{{
		Name:        childType,
		Description: "校验子代理",
		Source:      "user",
		Prompt:      "你是校验子代理",
	}}})
	d.MarkAsSessionScoped(parentID)
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent", "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	s.installFakeSubagent(d.Instance(), childType, 120*time.Millisecond, false)

	spawnArgs := `{"subagent_type":"` + childType + `","task_description":"校验子代理事件链路","display_name":"校验员","role":"验证"}`
	waitArgs, err := json.Marshal(map[string]any{
		"subagent_ids": []string{subID},
		"timeout_ms":   10_000,
	})
	s.Require().NoError(err)
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("subagent_spawn", spawnArgs),
		mockllm.CreateToolCallResponse("subagent_wait", string(waitArgs)),
		mockllm.CreateTextResponse("子代理验证完成"),
	)

	frames := s.streamAdapterRequest(d, parentID, "请派生校验子代理并等待结果")
	s.Require().NotEmpty(frames, "流式必须有帧")

	// 断言 1：状态事件 chat.subtask_update 顺序 starting → completed
	updateStatuses, firstUpdateIdx := collectSubagentUpdates(frames, subID)
	s.Require().GreaterOrEqual(len(updateStatuses), 2, "状态流应至少含 starting 与 completed: %v", updateStatuses)
	s.Equal("starting", updateStatuses[0], "首个状态应为 starting: %v", updateStatuses)
	s.Equal("completed", updateStatuses[len(updateStatuses)-1], "末个状态应为 completed: %v", updateStatuses)

	// 断言 2：活动事件 chat.subagent_activity 覆盖 thinking/tool_call/tool_result，
	// 且均晚于首个状态更新（活动门禁在状态更新后放行）
	activityKinds, firstActivityIdx := collectSubagentActivities(frames, subID)
	s.Require().Contains(activityKinds, "thinking", "活动应含 thinking: %v", activityKinds)
	s.Require().Contains(activityKinds, "tool_call", "活动应含 tool_call: %v", activityKinds)
	s.Require().Contains(activityKinds, "tool_result", "活动应含 tool_result: %v", activityKinds)
	s.Greater(firstActivityIdx, firstUpdateIdx, "活动帧应晚于首个状态更新帧")

	// 断言 3：wait 工具结果回传子代理输出
	s.Contains(marshalString(frames), "子代理最终输出：验证通过",
		"wait 工具结果应包含子代理输出文本")

	// 断言 4：子代理分桶历史落盘（channel_id="subagent"）
	s.Require().True(session.FlushHistoryQueue(5.0), "历史队列应刷盘成功")
	session.FlushMetadataQueue(5.0)

	subRecords, err := session.ReadHistoryRecordsFor(parentID, subID)
	s.Require().NoError(err, "读取子代理分桶历史失败")
	s.Require().NotEmpty(subRecords, "子代理分桶应有历史记录")

	rosterStatuses := make([]string, 0)
	activityRecordKinds := make([]string, 0)
	hasTranscriptFinal := false
	for _, rec := range subRecords {
		s.Equal("subagent", rec["channel_id"], "子代理记录 channel_id 应为 subagent: %+v", rec)
		s.Equal("subagent", rec["mode"], "子代理记录 mode 应为 subagent: %+v", rec)
		eventType, _ := rec["event_type"].(string)
		switch eventType {
		case "chat.subtask_update":
			if legacy, ok := rec["legacy_status"].(string); ok {
				rosterStatuses = append(rosterStatuses, legacy)
			}
		case "chat.subagent_activity":
			if nested, ok := rec["subagent_activity"].(map[string]any); ok {
				if kind, ok := nested["kind"].(string); ok {
					activityRecordKinds = append(activityRecordKinds, kind)
				}
			}
		case "chat.final":
			if content, _ := rec["content"].(string); strings.Contains(content, "子代理最终输出：验证通过") {
				hasTranscriptFinal = true
			}
		}
	}
	s.Require().Contains(rosterStatuses, "starting", "分桶花名册应含 starting: %v", rosterStatuses)
	s.Require().Contains(rosterStatuses, "completed", "分桶花名册应含 completed: %v", rosterStatuses)
	s.Require().Contains(activityRecordKinds, "thinking", "分桶活动应含 thinking: %v", activityRecordKinds)
	s.Require().Contains(activityRecordKinds, "tool_call", "分桶活动应含 tool_call: %v", activityRecordKinds)
	s.Require().Contains(activityRecordKinds, "tool_result", "分桶活动应含 tool_result: %v", activityRecordKinds)
	s.True(hasTranscriptFinal, "分桶转写应含子代理 chat.final 记录")

	// 分桶文件真实存在
	bucketFile := filepath.Join(session.GetSessionsDir(), parentID,
		"subagents", session.SubagentHistoryDirName(subID), "history.jsonl")
	_, statErr := os.Stat(bucketFile)
	s.Require().NoError(statErr, "子代理分桶 history.jsonl 应存在: %s", bucketFile)
	s.Contains(session.ListSessionSubagentIDs(parentID), subID, "父会话应能发现子代理历史桶")

	// 断言 5：父会话 history.jsonl 不混入子代理记录（对齐 Python 分桶路径）
	session.AppendHistoryRecord(parentID, "req-parent-anchor", "web", "assistant",
		"父会话历史锚点", 1.0, "chat.final", nil, nil, "agent")
	s.Require().True(session.FlushHistoryQueue(5.0))
	parentRecords, err := session.ReadHistoryRecords(parentID)
	s.Require().NoError(err)
	s.Require().NotEmpty(parentRecords, "父会话历史应有锚点记录")
	for _, rec := range parentRecords {
		if cid, _ := rec["channel_id"].(string); cid == "subagent" {
			s.FailNow("父会话历史不应包含 channel_id=subagent 的记录", "%+v", rec)
		}
	}

	// 断言 6：history.get 流式 done 帧携带 subagent_ids
	done := s.historyGetStream(parentID, 1)
	s.Require().NotNil(done, "history.get 流应收到 done 帧")
	ids, _ := done["subagent_ids"].([]any)
	s.Require().Contains(ids, subID, "done 帧 subagent_ids 应包含子代理 ID: %+v", done)
}

// TestSyncTaskToolHook_事件顺序与活动转发 覆盖同步 task_tool 钩子路径。
//
// 非 runtime 模式下 SubagentRail 注册同步 task_tool，委派期间由 TaskTool 事件钩子
// 向父会话流发射花名册与活动：pending_init（starting）→ 活动（thinking/tool_call/
// tool_result）→ completed。
func (s *SubagentEventsHistorySuite) TestSyncTaskToolHook_事件顺序与活动转发() {
	const childType = "custom_task_agent"
	parentID := "it-subagent-task-tool-parent"
	subPrefix := parentID + "_sub_" + childType + "_"

	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "subagent_task_tool")
	env.WriteConfigYAML(s.T(),
		"  subagents:\n"+
			"    "+childType+":\n"+
			"      enabled: true\n",
	)
	d := adapter.NewDeepAdapter()
	d.SetConfigLister(&itestConfigLister{defs: []*types.AgentDefinition{{
		Name:        childType,
		Description: "同步任务子代理",
		Source:      "user",
		Prompt:      "你是同步任务子代理",
	}}})
	d.MarkAsSessionScoped(parentID)
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent", "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	s.installFakeSubagent(d.Instance(), childType, 40*time.Millisecond, false)

	taskArgs := `{"subagent_type":"` + childType + `","task_description":"同步委派任务"}`
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("task_tool", taskArgs),
		mockllm.CreateTextResponse("同步子代理完成"),
	)

	frames := s.streamAdapterRequest(d, parentID, "请通过 task_tool 委派同步任务")
	s.Require().NotEmpty(frames, "流式必须有帧")

	// 从帧中解析本次同步委派的子会话 ID（含随机后缀）
	subID := findTaskToolSubagentID(frames, subPrefix)
	s.Require().NotEmpty(subID, "帧中应能定位 task_tool 子会话 ID: %s", marshalString(frames))

	// 断言 1：花名册状态顺序 starting → completed
	updateStatuses, firstUpdateIdx := collectSubagentUpdates(frames, subID)
	s.Require().GreaterOrEqual(len(updateStatuses), 2, "钩子应发射 starting 与 completed: %v", updateStatuses)
	s.Equal("starting", updateStatuses[0], "钩子首帧状态应为 starting: %v", updateStatuses)
	s.Equal("completed", updateStatuses[len(updateStatuses)-1], "钩子末帧状态应为 completed: %v", updateStatuses)

	// 断言 2：活动转发发生在 starting 之后、completed 之前
	activityKinds, _ := collectSubagentActivities(frames, subID)
	s.Require().Contains(activityKinds, "thinking", "活动转发应含 thinking: %v", activityKinds)
	s.Require().Contains(activityKinds, "tool_call", "活动转发应含 tool_call: %v", activityKinds)
	s.Require().Contains(activityKinds, "tool_result", "活动转发应含 tool_result: %v", activityKinds)
	completedIdx := lastSubagentUpdateIndex(frames, subID)
	for i, f := range frames {
		if et, _ := f["event_type"].(string); et != "chat.subagent_activity" {
			continue
		}
		if sid, _ := f["subagent_id"].(string); sid != subID {
			continue
		}
		s.Greater(i, firstUpdateIdx, "活动帧应晚于 starting 状态更新")
		s.Less(i, completedIdx, "活动帧应早于 completed 状态更新")
	}

	// 断言 3：task_tool 结果回传子代理输出
	s.Contains(marshalString(frames), "子代理最终输出：验证通过",
		"task_tool 工具结果应包含子代理输出文本")

	// 断言 4：历史分桶落盘可发现（花名册/活动记录 channel_id="subagent"）
	s.Require().True(session.FlushHistoryQueue(5.0), "历史队列应刷盘成功")
	session.FlushMetadataQueue(5.0)
	subRecords, err := session.ReadHistoryRecordsFor(parentID, subID)
	s.Require().NoError(err)
	s.Require().NotEmpty(subRecords, "同步委派子代理分桶应有历史记录")
	hasRoster := false
	for _, rec := range subRecords {
		s.Equal("subagent", rec["channel_id"], "子代理记录 channel_id 应为 subagent: %+v", rec)
		if et, _ := rec["event_type"].(string); et == "chat.subtask_update" {
			hasRoster = true
		}
	}
	s.True(hasRoster, "同步委派分桶应含花名册记录")
}

// TestReleaseSubagentRuntimeForSession_取消活子代理 覆盖回填 R-2 的端到端行为：
// 活 runtime 子代理被取消、控制表摘除、关闭记录落盘并发出 closed 状态事件。
func (s *SubagentEventsHistorySuite) TestReleaseSubagentRuntimeForSession_取消活子代理() {
	const childType = "verification_agent"
	parentID := "it-subagent-release-parent"
	subID := parentID + "_sub_verification_agent"

	env := testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "subagent_release")
	env.WriteConfigYAML(s.T(),
		"  subagent_runtime:\n"+
			"    enabled: true\n"+
			"  subagents:\n"+
			"    "+childType+":\n"+
			"      enabled: true\n",
	)
	d := adapter.NewDeepAdapter()
	d.SetConfigLister(&itestConfigLister{defs: []*types.AgentDefinition{{
		Name:        childType,
		Description: "长驻校验子代理",
		Source:      "user",
		Prompt:      "你是长驻校验子代理",
	}}})
	d.MarkAsSessionScoped(parentID)
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent", "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	agent := d.Instance()
	s.Require().NotNil(agent)
	started := s.installFakeSubagent(agent, childType, 0, true)

	out, err := agent.AttachOutput(s.Ctx)
	s.Require().NoError(err, "挂接交互输出租约失败")
	s.Require().NotNil(out, "应拿到交互输出流")
	frameCh := make(chan stream.Schema, 64)
	go func() {
		defer close(frameCh)
		for {
			chunk, ok := out.Next(s.Ctx)
			if !ok {
				return
			}
			frameCh <- chunk
		}
	}()

	control := agent.GetSubagentControl(parentID)
	s.Require().NotNil(control, "应能取到子代理控制表")
	_, err = control.Spawn(s.Ctx, childType, "长驻校验任务", srt.SpawnOptions{})
	s.Require().NoError(err, "派生常驻子代理失败")
	s.Require().Eventually(func() bool {
		return control.GetStatus(subID).Kind == srt.SubagentStatusRunning ||
			control.GetStatus(subID).Kind == srt.SubagentStatusPendingInit
	}, 3*time.Second, 10*time.Millisecond, "派生后子代理应处于运行态")
	// 等轮次真正进入 Stream（currentRun 已登记），避免状态已置 RUNNING 但轮次尚未
	// 登记的窗口内释放导致 interrupt 错过取消目标。
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		s.FailNow("超时：子代理轮次未进入 Stream")
	}

	s.Require().NoError(d.ReleaseSubagentRuntimeForSession(parentID, "session_deleted"),
		"ReleaseSubagentRuntimeForSession 不应返回错误")

	// 控制表摘除 live 子代理并记录 closed 状态
	s.Empty(control.DescribeLive(), "释放后不应有活跃子代理")
	closed := control.DescribeOne(subID)
	s.Require().NotNil(closed, "释放后应能描述已关闭子代理")
	s.Equal("closed", closed["status"], "释放后子代理视图状态应为 closed: %+v", closed)
	s.Equal("closed", closed["lifecycle"], "释放后生命周期应为 closed: %+v", closed)
	s.NotSame(control, agent.GetSubagentControl(parentID), "释放后控制表应被摘除重建")

	// 关闭事件：父会话流应收到 subagent_updated(closed)
	closedFrame := s.waitSubagentUpdatedStatus(frameCh, subID, "closed", 5*time.Second)
	s.Require().NotNil(closedFrame, "父会话流应收到 closed 状态事件")
	projection, _ := closedFrame["subagent_updated"].(map[string]any)
	s.Require().NotNil(projection)
	s.Equal(subID, projection["subagent_id"])

	out.Close(context.Background(), true)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 启动进程内 AgentServer（history.get 走真实 handleMessage 分发）。
func (s *SubagentEventsHistorySuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.tr = transport.NewChannelTransport()
	s.agentServer = server.NewAgentServer(cfg, s.tr)
	s.Require().NoError(s.agentServer.Start(s.Ctx))

	// 等待 connection.ack，确保消费循环就绪（30s 防 CI 多包并行负载超时）。
	recvCh, recvErr := s.tr.Recv()
	s.Require().NoError(recvErr)
	s.recvCh = recvCh
	select {
	case <-recvCh:
	case <-time.After(30 * time.Second):
		s.FailNow("超时：未收到 connection.ack")
	}
}

// TearDownSuite 停机。
func (s *SubagentEventsHistorySuite) TearDownSuite() {
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// installFakeSubagent 为父 DeepAgent 注入固定流脚本的子代理替身，返回 Stream 启动信号。
func (s *SubagentEventsHistorySuite) installFakeSubagent(
	agent *harness.DeepAgent, childType string, gap time.Duration, holdUntilCancel bool,
) <-chan struct{} {
	s.T().Helper()
	s.Require().NotNil(agent, "父 DeepAgent 实例不应为空")
	started := make(chan struct{})
	agent.SetCreateSubagentOverride(func(_ context.Context, subagentType, _ string) (hinterfaces.DeepAgentInterface, error) {
		if strings.TrimSpace(subagentType) == "" {
			subagentType = childType
		}
		return &fakeSubagentAgent{
			card: agentschema.NewAgentCard(
				agentschema.WithAgentID(subagentType),
				agentschema.WithAgentName(subagentType),
				agentschema.WithAgentDescription("子代理事件链路测试替身"),
			),
			chunks:          scriptedSubagentChunks(),
			chunkGap:        gap,
			holdUntilCancel: holdUntilCancel,
			started:         started,
		}, nil
	})
	return started
}

// streamAdapterRequest 跑一轮适配器流式对话并收集全部帧 payload。
func (s *SubagentEventsHistorySuite) streamAdapterRequest(
	d *adapter.DeepAdapter, sessionID, query string,
) []map[string]any {
	s.T().Helper()
	params, err := json.Marshal(map[string]any{"mode": "agent"})
	s.Require().NoError(err)
	sid := sessionID
	req := &schema.AgentRequest{
		RequestID: "req-" + sessionID,
		ChannelID: "web",
		SessionID: &sid,
		Params:    params,
		IsStream:  true,
	}
	chunkCh, streamErr := d.ProcessMessageStreamImpl(s.Ctx, req, map[string]any{
		"query":           query,
		"conversation_id": sessionID,
	})
	s.Require().NoError(streamErr, "ProcessMessageStreamImpl 不应返回启动错误")
	var frames []map[string]any
	for chunk := range chunkCh {
		if chunk == nil || chunk.Payload == nil {
			continue
		}
		frames = append(frames, chunk.Payload)
	}
	return frames
}

// historyGetStream 经真实通道发送 history.get 流式请求，返回 done 帧的 result。
func (s *SubagentEventsHistorySuite) historyGetStream(sessionID string, pageIdx int) map[string]any {
	s.T().Helper()
	reqID := "req-history-" + sessionID
	env := e2a.NewE2AEnvelope()
	env.RequestID = reqID
	env.Channel = "web"
	env.SessionID = sessionID
	env.Method = string(schema.ReqMethodHistoryGet)
	env.IsStream = true
	env.Params = map[string]any{"session_id": sessionID, "page_idx": pageIdx}
	data, err := json.Marshal(env.ToMap())
	s.Require().NoError(err)

	sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.Require().NoError(s.tr.Send(sendCtx, data))

	deadline := time.After(10 * time.Second)
	historyMessages := 0
	for {
		select {
		case raw, ok := <-s.recvCh:
			if !ok {
				s.FailNow("通道已关闭：未收到 history.get 流响应")
			}
			var frame map[string]any
			s.Require().NoError(json.Unmarshal(raw, &frame))
			body, _ := frame["body"].(map[string]any)
			if result, ok := body["result"].(map[string]any); ok {
				if status, _ := result["status"].(string); status == "done" {
					s.GreaterOrEqual(historyMessages, 1, "history.get 流应先返回历史消息帧")
					return result
				}
				if et, _ := result["event_type"].(string); et == "chat.error" {
					s.FailNow("history.get 流返回 chat.error", "%+v", result)
				}
			}
			if delta, ok := body["delta"].(map[string]any); ok {
				if et, _ := delta["event_type"].(string); et == "history.message" {
					historyMessages++
				}
			}
		case <-deadline:
			s.FailNow("超时：未收到 history.get 流 done 帧")
			return nil
		}
	}
}

// waitSubagentUpdatedStatus 等待父会话流中出现指定子代理与状态的 subagent_updated 帧。
func (s *SubagentEventsHistorySuite) waitSubagentUpdatedStatus(
	frameCh <-chan stream.Schema, subagentID, status string, timeout time.Duration,
) map[string]any {
	s.T().Helper()
	deadline := time.After(timeout)
	for {
		select {
		case chunk, ok := <-frameCh:
			if !ok {
				s.FailNow("父会话流已关闭：未等到子代理状态事件", "subagent_id=%s status=%s", subagentID, status)
			}
			var out stream.OutputSchema
			switch typed := chunk.(type) {
			case stream.OutputSchema:
				out = typed
			case *stream.OutputSchema:
				if typed == nil {
					continue
				}
				out = *typed
			default:
				continue
			}
			if out.Type != "subagent_updated" {
				continue
			}
			payload, _ := out.Payload.(map[string]any)
			if payload == nil {
				continue
			}
			projection, _ := payload["subagent_updated"].(map[string]any)
			if projection == nil {
				continue
			}
			if sid, _ := projection["subagent_id"].(string); sid != subagentID {
				continue
			}
			if got, _ := projection["status"].(string); got != status {
				continue
			}
			return payload
		case <-deadline:
			s.FailNow("超时：未等到子代理状态事件", "subagent_id=%s status=%s", subagentID, status)
			return nil
		}
	}
}

// ListCustomAgents 返回预置的自定义 agent 定义。
func (l *itestConfigLister) ListCustomAgents() []*types.AgentDefinition {
	return l.defs
}

// PendingRails 空实现：测试替身无待注册 Rail。
func (f *fakeSubagentAgent) PendingRails() []agentinterfaces.AgentRail { return nil }

// AddRail 空实现：测试替身忽略 Rail 挂载。
func (f *fakeSubagentAgent) AddRail(agentinterfaces.AgentRail) {}

// Card 返回子代理身份卡。
func (f *fakeSubagentAgent) Card() *agentschema.AgentCard { return f.card }

// Stream 按脚本发射子代理流 chunk；holdUntilCancel 时阻塞到 ctx 取消。
func (f *fakeSubagentAgent) Stream(
	ctx context.Context, _ map[string]any, _ ...agentinterfaces.AgentOption,
) (<-chan stream.Schema, error) {
	if f.started != nil {
		f.startOnce.Do(func() {
			close(f.started)
		})
	}
	ch := make(chan stream.Schema)
	go func() {
		defer close(ch)
		if f.holdUntilCancel {
			<-ctx.Done()
			return
		}
		for i, item := range f.chunks {
			if i > 0 && f.chunkGap > 0 {
				select {
				case <-time.After(f.chunkGap):
				case <-ctx.Done():
					return
				}
			}
			select {
			case ch <- stream.OutputSchema{Type: item.Type, Payload: item.Payload}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// scriptedSubagentChunks 子代理流脚本：推理（超活动文本上限触发即时思考活动）→
// 工具调用 → 工具结果 → 最终答案。
func scriptedSubagentChunks() []subagentStreamChunk {
	return []subagentStreamChunk{
		{Type: "llm_reasoning", Payload: map[string]any{
			"content": strings.Repeat("推理阶段梳理子任务要点。", 220),
		}},
		{Type: "tool_call", Payload: map[string]any{
			"tool_name":    "read_file",
			"tool_call_id": "call_sub_1",
			"arguments":    map[string]any{"path": "a.txt"},
		}},
		{Type: "tool_result", Payload: map[string]any{
			"tool_name":    "read_file",
			"tool_call_id": "call_sub_1",
			"result":       "ok",
			"success":      true,
		}},
		{Type: "answer", Payload: map[string]any{
			"result_type": "answer",
			"output":      "子代理最终输出：验证通过",
		}},
	}
}

// collectSubagentUpdates 按帧顺序收集指定子代理的 legacy_status 与首帧下标。
func collectSubagentUpdates(frames []map[string]any, subID string) ([]string, int) {
	statuses := make([]string, 0)
	firstIdx := -1
	for i, frame := range frames {
		if et, _ := frame["event_type"].(string); et != "chat.subtask_update" {
			continue
		}
		if sid, _ := frame["subagent_id"].(string); sid != subID {
			continue
		}
		legacy, _ := frame["legacy_status"].(string)
		statuses = append(statuses, legacy)
		if firstIdx < 0 {
			firstIdx = i
		}
	}
	return statuses, firstIdx
}

// lastSubagentUpdateIndex 返回指定子代理最后一个 chat.subtask_update 帧下标（无则 -1）。
func lastSubagentUpdateIndex(frames []map[string]any, subID string) int {
	last := -1
	for i, frame := range frames {
		if et, _ := frame["event_type"].(string); et != "chat.subtask_update" {
			continue
		}
		if sid, _ := frame["subagent_id"].(string); sid == subID {
			last = i
		}
	}
	return last
}

// collectSubagentActivities 按帧顺序收集指定子代理的活动 kind 与首帧下标。
func collectSubagentActivities(frames []map[string]any, subID string) ([]string, int) {
	kinds := make([]string, 0)
	firstIdx := -1
	for i, frame := range frames {
		if et, _ := frame["event_type"].(string); et != "chat.subagent_activity" {
			continue
		}
		if sid, _ := frame["subagent_id"].(string); sid != subID {
			continue
		}
		kind, _ := frame["kind"].(string)
		kinds = append(kinds, kind)
		if firstIdx < 0 {
			firstIdx = i
		}
	}
	return kinds, firstIdx
}

// findTaskToolSubagentID 从帧中提取同步 task_tool 子会话 ID。
func findTaskToolSubagentID(frames []map[string]any, prefix string) string {
	for _, frame := range frames {
		if et, _ := frame["event_type"].(string); et != "chat.subtask_update" {
			continue
		}
		if sid, _ := frame["subagent_id"].(string); strings.HasPrefix(sid, prefix) {
			return sid
		}
	}
	return ""
}

// marshalString 将任意值序列化为 JSON 字符串（断言排查用）。
func marshalString(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(raw)
}
