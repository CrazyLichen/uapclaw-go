//go:build integration

package subagent_runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentRuntimeITestSuite 常驻子代理运行时库层集成测试套件。
//
// 跨子系统：openuapclaw/harness（DeepAgent + SubagentRail + runtime）、
// openuapclaw/core（Session 流 + LLM Model）、swarm/agents（JiuClawStreamEventRail）。
type SubagentRuntimeITestSuite struct {
	isuite.AgentSuite
}

// capturedFrame 父会话流中捕获的单帧（Type + Payload 扁平化）。
type capturedFrame struct {
	// Type 帧类型（OutputSchema.Type）
	Type string
	// Payload 帧载荷 map（OutputSchema.Payload 断言为 map[string]any）
	Payload map[string]any
}

// frameCollector 并发安全的流帧收集器。
type frameCollector struct {
	// mu 保护 frames
	mu sync.Mutex
	// frames 已收集帧
	frames []capturedFrame
	// done 消费 goroutine 退出信号
	done chan struct{}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSubagentRuntimeITestSuite 套件入口。
func TestSubagentRuntimeITestSuite(t *testing.T) {
	suite.Run(t, new(SubagentRuntimeITestSuite))
}

// TestRuntimeToolFlow_派生等待列表关闭恢复 端到端覆盖常驻子代理完整生命周期。
//
// 步骤：
//  1. 装配真实 DeepAgent（EnableSubagentRuntime + 2 个子代理 spec）+ SubagentRail +
//     JiuClawStreamEventRail；子代理使用独立 fake LLM，避免与父模型队列竞争
//  2. 父 agent 第一轮 Invoke 脚本化调用 subagent_spawn，校验子代理真实运行与事件入流
//  3. 父 agent 第二轮 Invoke 脚本化调用 subagent_wait，校验 wait 返回子代理结果
//  4. 父 agent 第三轮 Invoke 脚本化调用 list/close/resume，校验二轮可跑
func (s *SubagentRuntimeITestSuite) TestRuntimeToolFlow_派生等待列表关闭恢复() {
	ctx := s.Ctx
	parentSessID := fmt.Sprintf("runtime-itest-parent-%d", time.Now().UnixNano())
	wsRoot := s.T().TempDir()

	// 子代理独立 fake LLM：与父 agent 的 MockLLM 隔离，避免异步子代理与父 ReAct
	// 竞争同一响应队列导致脚本顺序不确定。
	childMock := mockllm.NewMockModelClient()
	childProvider := fmt.Sprintf("mock_subagent_child_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(childProvider, "llm", childMock.Factory())
	s.T().Cleanup(func() {
		_ = model_clients.GetClientRegistry().Unregister(childProvider, "llm")
	})
	testhelpers.SetupMockModalityProbeIsolation("", "mock-model")

	childModel, err := llm.NewModel(
		&llmschema.ModelClientConfig{
			ClientProvider: childProvider,
			ClientID:       childProvider + "_id",
			APIKey:         "mock-api-key",
		},
		&llmschema.ModelRequestConfig{ModelName: "mock-model"},
	)
	s.Require().NoError(err, "创建子代理 Mock 模型失败")

	// 子代理流脚本：推理分片（投影为 thinking 活动）+ 最终文本分片（投影为 chat.final 转写）
	childMock.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("", llmschema.WithChunkReasoningContent("先梳理子任务要点")),
			llmschema.NewAssistantMessageChunk("子代理最终结论：42", llmschema.WithChunkFinishReason("stop")),
		},
	})

	parentModel, err := llm.NewModel(s.ClientConfig, s.ModelConfig)
	s.Require().NoError(err, "创建父代理 Mock 模型失败")

	parentCard := agentschema.NewAgentCard(
		agentschema.WithAgentID(fmt.Sprintf("runtime_itest_parent_agent_%d", time.Now().UnixNano())),
		agentschema.WithAgentName("runtime_itest_parent"),
		agentschema.WithAgentDescription("常驻子代理运行时集成测试父代理"),
	)

	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Model: parentModel,
		Card:  parentCard,
		Subagents: []hschema.SubagentSpec{
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(
					agentschema.WithAgentID("research_agent"),
					agentschema.WithAgentName("research_agent"),
					agentschema.WithAgentDescription("专注于研究调查任务"),
				),
				SystemPrompt:   "你是一名研究助理。",
				Model:          childModel,
				Language:       "cn",
				MaxIterations:  5,
				EnableTaskLoop: false,
			},
			&hschema.SubAgentConfig{
				AgentCard: agentschema.NewAgentCard(
					agentschema.WithAgentID("explorer_agent"),
					agentschema.WithAgentName("explorer_agent"),
					agentschema.WithAgentDescription("探索与信息整理任务"),
				),
				SystemPrompt:   "你是一名探索助理。",
				Model:          childModel,
				Language:       "cn",
				MaxIterations:  5,
				EnableTaskLoop: false,
			},
		},
		Rails:                 []agentinterfaces.AgentRail{commrails.NewJiuClawStreamEventRail()},
		EnableTaskLoop:        true,
		EnableSubagentRuntime: true,
		MaxIterations:         10,
		CompletionTimeout:     60.0,
		Workspace:             &workspace.Workspace{RootPath: wsRoot, Language: "cn"},
		AutoCreateWorkspace:   false,
		EnableTaskPlanning:    false,
		EnableSkillDiscovery:  false,
		ParallelToolCalls:     nil,
	})
	s.Require().NoError(err, "创建父 DeepAgent 失败")
	s.T().Cleanup(func() {
		_ = agent.ReleaseSubagentControl(parentSessID, "test_cleanup")
	})

	// 父会话 + 流帧收集
	sess := s.NewTestSession(parentSessID)
	iter := sess.StreamIterator()
	collector := &frameCollector{done: make(chan struct{})}
	go func() {
		defer close(collector.done)
		for chunk := range iter {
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
			payload, _ := out.Payload.(map[string]any)
			collector.mu.Lock()
			collector.frames = append(collector.frames, capturedFrame{Type: out.Type, Payload: payload})
			collector.mu.Unlock()
		}
	}()
	stopCollector := func() []capturedFrame {
		_ = sess.CloseStream()
		<-collector.done
		collector.mu.Lock()
		defer collector.mu.Unlock()
		out := append([]capturedFrame(nil), collector.frames...)
		return out
	}

	// ── 第 1 轮：subagent_spawn（异步派发）──
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("subagent_spawn", `{
			"subagent_type": "research_agent",
			"task_description": "计算 6 乘 7 的结果",
			"display_name": "算术研究员",
			"role": "研究员"
		}`),
		mockllm.CreateTextResponse("已派发研究子代理"),
	)
	r1, err := agent.Invoke(ctx, map[string]any{"query": "请派生研究子代理计算 6 乘 7"},
		agentinterfaces.WithSession(sess))
	s.Require().NoError(err, "第 1 轮父 Invoke 失败")
	s.Require().NotNil(r1, "第 1 轮应返回结果")

	control := agent.GetSubagentControl(parentSessID)
	s.Require().NotNil(control, "应能取到子代理控制表")
	live := control.DescribeLive()
	s.Require().Len(live, 1, "spawn 后应有 1 个活跃子代理")
	subID, _ := live[0]["subagent_id"].(string)
	s.Require().NotEmpty(subID, "活跃子代理应有 subagent_id: %+v", live[0])
	s.Require().True(strings.HasPrefix(subID, parentSessID+"_sub_research_agent_"),
		"非 sticky 子代理 ID 应以父会话前缀开头: %s", subID)

	// ── 第 2 轮：subagent_wait（阻塞收集结果）──
	waitArgs, err := json.Marshal(map[string]any{
		"subagent_ids": []string{subID},
		"timeout_ms":   30000,
	})
	s.Require().NoError(err)
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("subagent_wait", string(waitArgs)),
		mockllm.CreateTextResponse("等待子代理完成"),
	)
	r2, err := agent.Invoke(ctx, map[string]any{"query": "等待子代理返回结果"},
		agentinterfaces.WithSession(sess))
	s.Require().NoError(err, "第 2 轮父 Invoke 失败")
	s.Require().NotNil(r2, "第 2 轮应返回结果")

	// ── 第 3 轮：list → close → resume ──
	listArgs := `{}`
	closeArgs, err := json.Marshal(map[string]any{"subagent_id": subID})
	s.Require().NoError(err)
	resumeArgs := string(closeArgs)
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("subagent_list", listArgs),
		mockllm.CreateToolCallResponse("subagent_close", string(closeArgs)),
		mockllm.CreateToolCallResponse("subagent_resume", resumeArgs),
		mockllm.CreateTextResponse("二轮生命周期操作完成"),
	)
	r3, err := agent.Invoke(ctx, map[string]any{"query": "列出、关闭并恢复子代理"},
		agentinterfaces.WithSession(sess))
	s.Require().NoError(err, "第 3 轮父 Invoke 失败")
	s.Require().NotNil(r3, "第 3 轮应返回结果")

	frames := stopCollector()
	s.Require().NotEmpty(frames, "父会话流应捕获到事件帧")

	// 断言 1：状态事件（subagent_updated）按生命周期写入父流
	updatedStatuses := make([]string, 0)
	closedSeen := false
	for _, f := range frames {
		if f.Type != "subagent_updated" {
			continue
		}
		projection, _ := f.Payload["subagent_updated"].(map[string]any)
		if projection == nil {
			continue
		}
		if sid, _ := projection["subagent_id"].(string); sid != subID {
			continue
		}
		status, _ := projection["status"].(string)
		updatedStatuses = append(updatedStatuses, status)
		if status == "closed" {
			closedSeen = true
		}
	}
	s.Require().Contains(updatedStatuses, "running", "状态流应包含 running: %v", updatedStatuses)
	s.Require().Contains(updatedStatuses, "idle", "状态流应包含 idle: %v", updatedStatuses)
	s.Require().True(closedSeen, "close 后状态流应包含 closed: %v", updatedStatuses)

	// 断言 2：活动事件（subagent_activity）与转写消息（subagent_message）写入父流
	hasThinking := false
	hasTranscriptFinal := false
	for _, f := range frames {
		switch f.Type {
		case "subagent_activity":
			activity, _ := f.Payload["subagent_activity"].(map[string]any)
			if activity == nil {
				continue
			}
			if sid, _ := activity["subagent_id"].(string); sid != subID {
				continue
			}
			if kind, _ := activity["kind"].(string); kind == "thinking" {
				hasThinking = true
			}
		case "subagent_message":
			message, _ := f.Payload["subagent_message"].(map[string]any)
			if message == nil {
				continue
			}
			if sid, _ := message["subagent_id"].(string); sid != subID {
				continue
			}
			if et, _ := message["event_type"].(string); et == "chat.final" {
				if content, _ := message["content"].(string); strings.Contains(content, "子代理最终结论：42") {
					hasTranscriptFinal = true
				}
			}
		}
	}
	s.True(hasThinking, "父流应包含子代理 thinking 活动帧: %+v", frames)
	s.True(hasTranscriptFinal, "父流应包含子代理 chat.final 转写消息帧: %+v", frames)

	// 断言 3：wait 返回子代理结果（经 JiuClawStreamEventRail 的 tool_result 帧回传）
	waitResultSeen := false
	listCapacitySeen := false
	closeResultSeen := false
	resumeRestoredSeen := false
	for _, f := range frames {
		if f.Type != "tool_result" {
			continue
		}
		raw, _ := json.Marshal(f.Payload)
		text := string(raw)
		if strings.Contains(text, "子代理最终结论：42") {
			waitResultSeen = true
		}
		if strings.Contains(text, "Capacity:") && strings.Contains(text, "/10") {
			listCapacitySeen = true
		}
		if strings.Contains(text, "previous_status") && strings.Contains(text, "completed") {
			closeResultSeen = true
		}
		if strings.Contains(text, "restored") || strings.Contains(text, "needs_resume") {
			resumeRestoredSeen = true
		}
	}
	s.True(waitResultSeen, "wait 工具结果应包含子代理输出文本: %+v", frames)
	s.True(listCapacitySeen, "list 工具结果应包含容量信息: %+v", frames)
	s.True(closeResultSeen, "close 工具结果应包含关闭前状态: %+v", frames)
	s.True(resumeRestoredSeen, "resume 工具结果应包含恢复信息: %+v", frames)

	// 断言 4：子代理真实运行产物 —— 输出文件落盘且内容为子代理最终输出
	outputsDir := filepath.Join(wsRoot, "sub_agents", subID, "outputs")
	entries, err := os.ReadDir(outputsDir)
	s.Require().NoError(err, "子代理输出目录应存在: %s", outputsDir)
	s.Require().NotEmpty(entries, "子代理输出目录应有轮次输出文件")
	outputPath := filepath.Join(outputsDir, entries[0].Name())
	content, err := os.ReadFile(outputPath)
	s.Require().NoError(err, "读取子代理输出文件失败")
	s.Contains(string(content), "子代理最终结论：42", "输出文件应包含子代理最终输出")

	// 断言 5：resume 后控制表状态回到 idle/live
	after := control.DescribeOne(subID)
	s.Require().NotNil(after, "resume 后应能描述子代理")
	s.Equal("idle", after["status"], "resume 后子代理应处于 idle")
}
