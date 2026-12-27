//go:build integration && llm

package real_llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// SymphonyAdapterRealSuite 真实模型 e2e：单 Agent 工具暴露 + Code plan 接线 + 真实模型 compose。
type SymphonyAdapterRealSuite struct {
	isuite.RealLLMSuite
}

// TestSymphonyAdapterRealSuite 套件入口。
func TestSymphonyAdapterRealSuite(t *testing.T) {
	suite.Run(t, new(SymphonyAdapterRealSuite))
}

// setupSymphonyRealEnv 写真实模型 + Symphony 配置的隔离数据目录与全局配置缝。
func (s *SymphonyAdapterRealSuite) setupSymphonyRealEnv() (string, string) {
	t := s.T()
	apiKey := os.Getenv("LLM_API_KEY")
	apiBase := os.Getenv("LLM_API_BASE")
	modelName := os.Getenv("LLM_MODEL_NAME")
	provider := os.Getenv("LLM_MODEL_PROVIDER")
	if apiKey == "" || apiBase == "" || modelName == "" {
		t.Fatal("需要 LLM_API_KEY/LLM_API_BASE/LLM_MODEL_NAME")
	}
	if provider == "" {
		provider = "OpenAI"
	}
	dataDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	pathutil.ResetCache()
	// 保持点单例绑定旧 TempDir 会导致 PreRun 建表 disk I/O/缺表，按 AdapterTestEnv 先例重置。
	adapter.ResetPersistentCheckpointer()
	t.Cleanup(pathutil.ResetCache)
	resDir, err := filepath.Abs("../../../resources")
	s.Require().NoError(err)
	t.Setenv("UAPCLAW_RESOURCES_DIR", resDir)
	_, err = workspace.Prepare(workspace.InitOption{WorkspaceDir: dataDir, Language: "zh"})
	s.Require().NoError(err)

	skills := filepath.Join(dataDir, "agent", "workspace", "skills")
	graph := filepath.Join(dataDir, "graph")
	skillDir := filepath.Join(skills, "real-demo")
	s.Require().NoError(os.MkdirAll(skillDir, 0o755))
	s.Require().NoError(os.MkdirAll(graph, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: real-demo\ndescription: 真实模型演示技能\n---\n# Real Demo\n"), 0o644))

	cfgYAML := fmt.Sprintf(`preferred_language: zh
symphony:
  enabled: true
  paths:
    skills_root: %s
    graph_dir: %s
  evolution:
    flow:
      enabled: true
models:
  defaults:
    - is_default: true
      model_client_config:
        client_provider: %s
        client_id: real_symphony_e2e
        model_name: %s
        api_key: %s
        api_base: %s
        timeout: 300
        verify_ssl: false
modes:
  code:
    tools: []
    rails: []
react:
  agent_name: main_agent
`, skills, graph, provider, modelName, apiKey, apiBase)
	cfgPath := filepath.Join(dataDir, "config", "config.yaml")
	s.Require().NoError(os.MkdirAll(filepath.Dir(cfgPath), 0o755))
	s.Require().NoError(os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	rawCfg := map[string]any{
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default": true,
			"model_client_config": map[string]any{
				"client_provider": provider, "model_name": modelName,
				"api_key": apiKey, "api_base": apiBase, "client_id": "real_symphony_e2e",
			},
			"model_config_obj": map[string]any{"model_name": modelName},
		}}},
		"symphony": map[string]any{
			"enabled":   true,
			"paths":     map[string]any{"skills_root": skills, "graph_dir": graph},
			"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
		},
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return rawCfg, nil })
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })
	return dataDir, graph
}

// installRealSymphonyService 装配隔离真实 Symphony 服务单例。
func (s *SymphonyAdapterRealSuite) installRealSymphonyService(dataDir, graph string) {
	prev := swarmtools.GetSwarmSymphonyService()
	s.T().Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })
	scfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled": true,
		"paths": map[string]any{
			"skills_root": filepath.Join(dataDir, "agent", "workspace", "skills"),
			"graph_dir":   graph,
		},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	svc := swarmsymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return scfg, nil }
	s.T().Cleanup(func() { _ = svc.Close() })
	swarmtools.SetSwarmSymphonyService(svc)
}

// TestAdapterReal_单Agent工具暴露与真实模型调用
// 真实模型流式链路断言：双 rail 装配 + 三工具暴露 + 模型实际调用
// symphony_read_graph 并产出 chat.tool_call/chat.tool_result（含 raw_output 状态载荷）。
func (s *SymphonyAdapterRealSuite) TestAdapterReal_单Agent工具暴露与真实模型调用() {
	s.SkipIfNoRealLLM()
	dataDir, graph := s.setupSymphonyRealEnv()
	s.installRealSymphonyService(dataDir, graph)
	ctx, cancel := context.WithTimeout(s.Ctx, 10*time.Minute)
	defer cancel()

	query := "请先调用 symphony_read_graph 工具一次，然后只回复工具结果里的 success 与 exists 值。"
	const maxAttempts = 2
	var last symphonyStreamObservation
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		sessionID := fmt.Sprintf("real-symphony-e2e-%d", attempt)
		requestID := fmt.Sprintf("req-real-symphony-%d", attempt)
		obs := func() symphonyStreamObservation {
			d := adapter.NewDeepAdapter()
			d.MarkAsSessionScoped(sessionID)
			s.Require().NoError(d.CreateInstance(ctx, map[string]any{}, "agent.work.plan", "", nil))
			defer func() { _ = d.Cleanup() }()
			rails := d.Instance().FindRailsByType(
				reflect.TypeOf(&symphonyrails.SymphonyOrchestrationRail{}),
				reflect.TypeOf(&evolution.SymphonyGraphEvolutionRail{}),
			)
			s.Len(rails, 2)
			names := map[string]bool{}
			for _, ability := range d.Instance().ReactAgent().AbilityManager().List() {
				names[ability.AbilityName()] = true
			}
			for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
				s.True(names[want], "真实模型环境应暴露工具 %s", want)
			}
			params, err := json.Marshal(map[string]any{
				"query": query,
				"mode":  "agent.work.plan",
			})
			s.Require().NoError(err)
			req := schema.NewAgentRequest(requestID, "web",
				schema.ReqMethodChatSend, params,
				schema.WithAgentSessionID(sessionID))
			ch, err := d.ProcessMessageStreamImpl(ctx, req, map[string]any{
				"query":           query,
				"mode":            "agent.work.plan",
				"conversation_id": sessionID,
			})
			s.Require().NoError(err)
			return observeSymphonyStreamChunks(ctx, ch, 400)
		}()
		last = obs
		s.T().Logf("[real-symphony] attempt=%d events=%d toolCalls=%d toolResults=%d errors=%v",
			attempt, len(obs.eventTypes), len(obs.toolCalls), len(obs.toolResults), obs.errors)
		if obs.hasToolCall("symphony_read_graph") && obs.findToolResult("symphony_read_graph") != nil {
			break
		}
	}
	s.Empty(last.errors, "真实模型流不应产出 chat.error")
	s.True(last.hasToolCall("symphony_read_graph"),
		"模型应实际发起 symphony_read_graph 工具调用（事件=%v）", last.eventTypes)
	result := last.findToolResult("symphony_read_graph")
	s.Require().NotNil(result, "应收到 symphony_read_graph 的 chat.tool_result（事件=%v）", last.eventTypes)
	s.Equal(true, result["success"], "symphony_read_graph 工具结果应成功: %+v", result)
	raw, ok := result["raw_output"].(map[string]any)
	s.Require().True(ok, "chat.tool_result 应携带 raw_output: %+v", result)
	s.Equal(true, raw["success"], "raw_output 应为图谱状态载荷: %+v", raw)
	_, hasExists := raw["exists"]
	s.True(hasExists, "raw_output 应含 exists 字段: %+v", raw)
}

// TestAdapterReal_CodePlans工具接线 CodeAdapter 真实配置可装配、暴露 Symphony
// 工具并挂载编排 rail，且在真实 plan 模式下模型实际调用 symphony_read_graph
// 成功（证明 Code 专用白名单 reg 生效；通用默认白名单不含三工具）。
func (s *SymphonyAdapterRealSuite) TestAdapterReal_CodePlans工具接线() {
	s.SkipIfNoRealLLM()
	dataDir, graph := s.setupSymphonyRealEnv()
	s.installRealSymphonyService(dataDir, graph)
	ctx, cancel := context.WithTimeout(s.Ctx, 5*time.Minute)
	defer cancel()

	query := "You must call the symphony_read_graph tool once first, then reply only with success and exists from the tool result."
	const maxAttempts = 2
	var last symphonyStreamObservation
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		sessionID := fmt.Sprintf("real-code-e2e-%d", attempt)
		requestID := fmt.Sprintf("req-real-code-%d", attempt)
		obs := func() symphonyStreamObservation {
			c := adapter.NewCodeAdapter()
			c.MarkAsSessionScoped(sessionID)
			s.Require().NoError(c.CreateInstance(ctx, map[string]any{}, "agent.code.plan", "plan", nil))
			defer func() { _ = c.Cleanup() }()
			names := map[string]bool{}
			for _, ability := range c.Instance().ReactAgent().AbilityManager().List() {
				names[ability.AbilityName()] = true
			}
			for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
				s.True(names[want], "CodeAdapter 应暴露工具 %s", want)
			}
			rails := c.Instance().FindRailsByType(reflect.TypeOf(&symphonyrails.SymphonyOrchestrationRail{}))
			s.Len(rails, 1, "CodeAdapter 应挂载编排 rail")

			// 显式切到 plan 态，使 AgentModeRail 用 codePlanAllowedTools 过滤工具。
			s.Require().NoError(c.SwitchMode(ctx, sessionID, "plan"))
			planState, stateErr := c.PlanStateAccessor().LoadPlanState(ctx, sessionID)
			s.Require().NoError(stateErr)
			s.Equal("plan", planState.Mode, "Code plan 模式应已激活")
			params, err := json.Marshal(map[string]any{
				"query": query,
				"mode":  "agent.code.plan",
			})
			s.Require().NoError(err)
			req := schema.NewAgentRequest(requestID, "web",
				schema.ReqMethodChatSend, params,
				schema.WithAgentSessionID(sessionID))
			ch, err := c.ProcessMessageStreamImpl(ctx, req, map[string]any{
				"query":           query,
				"mode":            "agent.code.plan",
				"conversation_id": sessionID,
			})
			s.Require().NoError(err)
			return observeSymphonyStreamChunks(ctx, ch, 400)
		}()
		last = obs
		s.T().Logf("[real-code-plan] attempt=%d events=%d toolCalls=%d toolResults=%d errors=%v",
			attempt, len(obs.eventTypes), len(obs.toolCalls), len(obs.toolResults), obs.errors)
		if obs.hasToolCall("symphony_read_graph") && obs.findToolResult("symphony_read_graph") != nil {
			break
		}
	}
	s.Empty(last.errors, "Code plan 真实模型流不应产出 chat.error")
	s.True(last.hasToolCall("symphony_read_graph"),
		"Code plan 模式模型应实际调用 symphony_read_graph（事件=%v）", last.eventTypes)
	result := last.findToolResult("symphony_read_graph")
	s.Require().NotNil(result, "Code plan 应收到 symphony_read_graph 工具结果（事件=%v）", last.eventTypes)
	s.Equal(true, result["success"], "Code plan 白名单应允许 symphony_read_graph 成功执行: %+v", result)
	raw, ok := result["raw_output"].(map[string]any)
	s.Require().True(ok, "chat.tool_result 应携带 raw_output: %+v", result)
	s.Equal(true, raw["success"], "raw_output 应为图谱状态载荷: %+v", raw)
}

// e2eFakeFingerprintService 服务级 compose 真实模型测试用指纹替身。
type e2eFakeFingerprintService struct{}

func (s *e2eFakeFingerprintService) Build(_ context.Context, _ bool) (orchestration.FingerprintArtifactLike, error) {
	return &e2eFakeFingerprintArtifact{}, nil
}

type e2eFakeFingerprintArtifact struct{}

func (a *e2eFakeFingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "reporter", Name: "Reporter", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "summarizer", Name: "Summarizer", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}, nil
}

func (a *e2eFakeFingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// TestAdapterReal_ComposePlannedGraph 真实模型服务级 compose planned_graph JGF
// 结构 + Go ParseStreamChunk 透传 + 前端 plannedGraphToMermaid 契约字段。
func (s *SymphonyAdapterRealSuite) TestAdapterReal_ComposePlannedGraph() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	root := s.T().TempDir()
	cfg, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             cfg,
		FingerprintService: &e2eFakeFingerprintService{},
	})
	s.Require().NoError(err)
	_, err = svc.Build(s.Ctx, true, nil, nil, nil)
	s.Require().NoError(err)
	result, err := svc.Plan(s.Ctx, "generate a report and then summarize it", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().NoError(err)
	planned, ok := result["planned_graph"].(map[string]any)
	s.Require().True(ok, "应有 planned_graph: %v", result)
	assertPlannedGraphJGFContract(s.T(), planned)

	// 走 Go 流解析链：tool_result → chat.tool_result（raw_output 载 planned_graph；
	// 顶层不额外复制 planned_graph，前端 toolEventNormalizer 从 raw_output 生成 mermaid）。
	toolResult := map[string]any{
		"tool_name":    "symphony_compose_graph",
		"tool_call_id": "call-compose-real-1",
		"result":       "planned",
		"success":      true,
		"raw_output":   result,
	}
	event := utils.ParseStreamChunk(&stream.OutputSchema{
		Type:    "tool_result",
		Payload: map[string]any{"tool_result": toolResult},
	}, nil, nil, nil, false)
	s.Require().NotNil(event, "ParseStreamChunk 应解析 tool_result")
	s.Equal("chat.tool_result", event["event_type"])
	s.Equal("symphony_compose_graph", event["tool_name"])
	s.Equal(true, event["success"])
	_, topLevelCopy := event["planned_graph"]
	s.False(topLevelCopy, "planned_graph 不应复制到顶层（维持 raw_output 载体约定）")
	// 按真实出站 wire（JSON 编解码）核对前端实际收到的结构与 planned_graph JGF。
	wireBytes, wireErr := json.Marshal(event)
	s.Require().NoError(wireErr)
	var wireEvent map[string]any
	s.Require().NoError(json.Unmarshal(wireBytes, &wireEvent))
	rawOutput, ok := wireEvent["raw_output"].(map[string]any)
	s.Require().True(ok, "chat.tool_result 应保留 raw_output: %+v", wireEvent)
	rawPlanned, ok := rawOutput["planned_graph"].(map[string]any)
	s.Require().True(ok, "raw_output.planned_graph 应可由前端消费: %+v", rawOutput)
	assertPlannedGraphJGFContract(s.T(), rawPlanned)
}

// ──────────────────────────── 测试辅助 ────────────────────────────

// symphonyStreamObservation 一次流式响应观测结果。
type symphonyStreamObservation struct {
	// eventTypes 事件类型序列
	eventTypes []string
	// toolCalls chat.tool_call 的 tool_call 载荷
	toolCalls []map[string]any
	// toolResults chat.tool_result 顶层事件载荷
	toolResults []map[string]any
	// errors chat.error 文案
	errors []string
}

// observeSymphonyStreamChunks 消费 Agent 流直至通道关闭/ctx 到期或事件上限。
func observeSymphonyStreamChunks(ctx context.Context, ch <-chan *schema.AgentResponseChunk, limit int) symphonyStreamObservation {
	obs := symphonyStreamObservation{}
	for {
		select {
		case chunk, ok := <-ch:
			if !ok {
				return obs
			}
			if chunk == nil || chunk.Payload == nil {
				continue
			}
			payload := chunk.Payload
			eventType, _ := payload["event_type"].(string)
			if eventType == "" {
				continue
			}
			obs.eventTypes = append(obs.eventTypes, eventType)
			switch eventType {
			case "chat.tool_call":
				if toolCall, ok := payload["tool_call"].(map[string]any); ok {
					obs.toolCalls = append(obs.toolCalls, toolCall)
				} else {
					obs.toolCalls = append(obs.toolCalls, payload)
				}
			case "chat.tool_result":
				obs.toolResults = append(obs.toolResults, payload)
			case "chat.error":
				msg, _ := payload["error"].(string)
				obs.errors = append(obs.errors, msg)
			}
			if limit > 0 && len(obs.eventTypes) >= limit {
				return obs
			}
		case <-ctx.Done():
			return obs
		}
	}
}

// hasToolCall 判断工具调用事件中是否出现指定工具名。
func (o *symphonyStreamObservation) hasToolCall(name string) bool {
	for _, toolCall := range o.toolCalls {
		if toolCallEventName(toolCall) == name {
			return true
		}
	}
	return false
}

// findToolResult 返回首个指定工具名的 chat.tool_result 载荷（未命中 nil）。
func (o *symphonyStreamObservation) findToolResult(name string) map[string]any {
	for _, result := range o.toolResults {
		if toolName, _ := result["tool_name"].(string); toolName == name {
			return result
		}
	}
	return nil
}

// toolCallEventName 取 chat.tool_call 载荷中的工具名。
func toolCallEventName(toolCall map[string]any) string {
	for _, key := range []string{"name", "tool_name"} {
		if name, ok := toolCall[key].(string); ok && name != "" {
			return name
		}
	}
	return ""
}

var (
	// planCapabilityIDPattern 对齐前端 UNICODE_CAPABILITY_ID_PATTERN（\p{L}\p{M}\p{N}_-）。
	planCapabilityIDPattern = regexp.MustCompile(`^[\p{L}\p{M}\p{N}_-]+$`)
	// mermaidReservedIDs 对齐前端 MERMAID_RESERVED_IDS（小写完全匹配）。
	mermaidReservedIDs = map[string]bool{
		"acc_descr": true, "acc_descr_multiline": true, "acc_title": true,
		"alt": true, "and": true, "architecture-beta": true, "block-beta": true,
		"c4context": true, "class": true, "classdef": true, "click": true,
		"default": true, "direction": true, "else": true, "end": true,
		"flowchart": true, "gantt": true, "gitgraph": true, "graph": true,
		"journey": true, "linkstyle": true, "loop": true, "mindmap": true,
		"opt": true, "par": true, "participant": true, "pie": true,
		"rect": true, "requirementdiagram": true, "sankey-beta": true,
		"sequencediagram": true, "style": true, "state": true, "subgraph": true,
		"timeline": true, "xychart-beta": true,
	}
)

// validPlannedCapabilityID 对齐前端 plannedGraphToMermaid 的节点/端点 ID 校验。
func validPlannedCapabilityID(value string) bool {
	if value == "" || !planCapabilityIDPattern.MatchString(value) {
		return false
	}
	return !mermaidReservedIDs[strings.ToLower(value)]
}

// assertPlannedGraphJGFContract 断言 planned_graph 满足前端 plannedGraphToMermaid
// 消费契约：graph.type/directed/metadata.status、nodes 记录含非空 label、
// edges 为 can_feed 且端点均为合法能力 ID 且存在于 nodes。
func assertPlannedGraphJGFContract(t *testing.T, planned map[string]any) {
	t.Helper()
	graph, ok := planned["graph"].(map[string]any)
	if !ok {
		t.Fatalf("planned_graph.graph 应为对象: %+v", planned)
	}
	if graph["type"] != "planned_graph" || graph["directed"] != true {
		t.Fatalf("graph 类型/有向不符: %+v", graph)
	}
	metadata, ok := graph["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("graph.metadata 应为对象: %+v", graph)
	}
	status, _ := metadata["status"].(string)
	switch status {
	case "ready", "needs_input", "no_plan":
	default:
		t.Fatalf("graph.metadata.status 非法: %q", status)
	}
	nodes, ok := graph["nodes"].(map[string]any)
	if !ok {
		t.Fatalf("graph.nodes 应为对象: %+v", graph["nodes"])
	}
	for nodeID, rawNode := range nodes {
		if !validPlannedCapabilityID(nodeID) {
			t.Errorf("node ID 非法（前端会整图回退 undefined）: %q", nodeID)
		}
		node, ok := rawNode.(map[string]any)
		if !ok || node == nil {
			t.Errorf("node %q 应为非空对象", nodeID)
			continue
		}
		label, _ := node["label"].(string)
		if strings.TrimSpace(label) == "" {
			t.Errorf("node %q 应含非空 label（前端投影显示文案）: %+v", nodeID, node)
		}
	}
	edges, ok := graph["edges"].([]any)
	if !ok {
		t.Fatalf("graph.edges 应为数组: %+v", graph["edges"])
	}
	for i, rawEdge := range edges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			t.Errorf("edge[%d] 应为对象: %+v", i, rawEdge)
			continue
		}
		if edge["relation"] != "can_feed" {
			t.Errorf("edge[%d].relation 应为 can_feed: %+v", i, edge)
		}
		source, _ := edge["source"].(string)
		target, _ := edge["target"].(string)
		if !validPlannedCapabilityID(source) || !validPlannedCapabilityID(target) {
			t.Errorf("edge[%d] 端点 ID 非法: source=%q target=%q", i, source, target)
		}
		if _, exists := nodes[source]; !exists {
			t.Errorf("edge[%d].source=%q 不在 nodes 中", i, source)
		}
		if _, exists := nodes[target]; !exists {
			t.Errorf("edge[%d].target=%q 不在 nodes 中", i, target)
		}
	}
}
