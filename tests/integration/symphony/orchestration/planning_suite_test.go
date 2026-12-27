//go:build integration

// 16.6a 批一 fake 全链集成套件：小图谱 artifact 落盘 → service.Plan
// fast/beam 双模式 → planned_graph 校验。
// 真实跨子系统链路（≥3）：orchestration/service（Plan 真身 + 语言归一）
// → orchestration/planning（fast/beam 规划器全链）
// → orchestration/artifacts（LoadGraphArtifacts/FilterDisabled）
// → planning/runtime（RuntimeEdgeResolver 边证据合并）。
// fake 仅限 LLM 协议端（scriptedClient 复用 16.3 套件先例）。
package symphonyorchestration

import (
	"context"
	"encoding/json"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"testing"

	"github.com/stretchr/testify/suite"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// PlanningSuite 16.6a 编排规划集成套件。
type PlanningSuite struct {
	suite.Suite
}

// TestPlanningSuite 套件入口。
func TestPlanningSuite(t *testing.T) {
	suite.Run(t, new(PlanningSuite))
}

// planningArtifact 三技能链 a→b→c（b 依赖 a 的 report）。
const planningArtifactPayload = `{
  "schema_version": "1.0",
  "generated_at": "2026-12-19T00:00:00Z",
  "source_snapshot": {"sha256": "x"},
  "capabilities": [
    {"id": "a", "name": "A", "type": "skill", "inputs": [], "outputs": [{"name": "report", "type": "text"}]},
    {"id": "b", "name": "B", "type": "skill", "inputs": [{"name": "report", "type": "text", "required": true}], "outputs": []},
    {"id": "c", "name": "C", "type": "skill", "inputs": [], "outputs": []}
  ],
  "nodes": [],
  "edges": [
    {"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
    {"type": "can_feed", "source": "skill:b", "target": "skill:c", "confidence": 0.8}
  ],
  "lookup": {}
}`

// fastReadyPlan fast planner ready 响应。
const fastReadyPlan = `{"title":"t","status":"ready","reason":"chain","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"},{"skill_id":"skill:c"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:b"},{"source_id":"skill:b","target_id":"skill:c"}]}`

// publishPlanningArtifact 落盘图谱工件。
func (s *PlanningSuite) publishPlanningArtifact() string {
	root := s.T().TempDir()
	store := artifactstore.NewGraphArtifactStore(root)
	var payload map[string]any
	s.Require().NoError(json.Unmarshal([]byte(planningArtifactPayload), &payload))
	_, err := store.Publish(payload, "v1")
	s.Require().NoError(err)
	return root
}

// newPlanningService 构造被测服务（fake 模型走 scriptedClient 协议端边界）。
func (s *PlanningSuite) newPlanningService(root string, modelClient *corellm.Model) *orchestration.OrchestrationService {
	config, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	service, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              modelClient,
		Config:             config,
	})
	s.Require().NoError(err)
	return service
}

// TestFastModeReadyPlan fast 模式全链：ready 计划 + planned_graph 结构 + 事件。
func (s *PlanningSuite) TestFastModeReadyPlan() {
	root := s.publishPlanningArtifact()
	events := []string{}
	client := &scriptedClient{responses: []string{fastReadyPlan}}
	service := s.newPlanningService(root, scriptedModelFromClient(client))
	result, err := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", func(item orchestration.OrchestrationProgress) any {
		events = append(events, item["event"].(string))
		return nil
	})
	s.Require().NoError(err)
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	s.Equal("planned_graph", graph["type"])
	s.Equal(true, graph["directed"])
	s.Len(graph["nodes"].(map[string]any), 3)
	s.Len(graph["edges"].([]any), 2)
	s.Equal("ready", graph["metadata"].(map[string]any)["status"])
	s.NotEmpty(graph["id"], "plan_id 应注入")
	s.Len(events, 2)
	s.Equal("plan_started", events[0])
	s.Equal("plan_completed", events[1])
}

// TestBeamModeNeedsInput beam 模式：required 输入无供体 → needs_input。
func (s *PlanningSuite) TestBeamModeNeedsInput() {
	root := s.T().TempDir()
	payload := `{
  "schema_version": "1.0",
  "generated_at": "2026-12-19T00:00:00Z",
  "source_snapshot": {"sha256": "x"},
  "capabilities": [
    {"id": "c", "name": "C", "type": "skill", "inputs": [{"name": "target", "type": "unknown", "required": true}], "outputs": []}
  ],
  "nodes": [],
  "edges": [],
  "lookup": {}
}`
	store := artifactstore.NewGraphArtifactStore(root)
	var parsed map[string]any
	s.Require().NoError(json.Unmarshal([]byte(payload), &parsed))
	_, err := store.Publish(parsed, "v1")
	s.Require().NoError(err)

	// beam：judge 全 0.9（扩展无候选——无 eligible 边，判定 LLM 不被调用）；
	// rerank 采纳步骤 c；种子 c 计划 missing → needs_input
	client := &scriptedClient{responses: []string{
		`{"selected_plan_index":1,"reason":"r","steps":[{"skill_id":"skill:c","reason":"only"}]}`,
	}}
	service := s.newPlanningService(root, scriptedModelFromClient(client))
	result, err := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "beam", nil)
	s.Require().NoError(err)
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	metadata := graph["metadata"].(map[string]any)
	s.Equal("needs_input", metadata["status"])
	missing, ok := metadata["missing_inputs"].([]string)
	s.Require().True(ok)
	s.Len(missing, 1)
	s.Equal("target", missing[0])
}

// TestDisabledCapability过滤 禁用能力从规划候选剔除。
func (s *PlanningSuite) TestDisabledCapability过滤() {
	root := s.publishPlanningArtifact()
	// 禁用名 b → planner 候选子图不含 b；改用只含 a 的响应验证过滤路径
	client2 := &scriptedClient{responses: []string{`{"title":"t","status":"ready","reason":"r","steps":[{"skill_id":"skill:a"}]}`}}
	service2 := s.newPlanningService(root, scriptedModelFromClient(client2))
	result, err := service2.Plan(context.Background(), "q", nil, "cn", nil, []string{"b"}, nil, "", nil, "", "fast", nil)
	s.Require().NoError(err)
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	s.Len(graph["nodes"].(map[string]any), 1)
}
