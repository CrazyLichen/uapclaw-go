//go:build integration

package symphonysystem

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
)

type systemScriptedClient struct {
	responses []string
	calls     int
}

func (c *systemScriptedClient) Invoke(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	i := c.calls
	c.calls++
	content := `{"title":"t","status":"no_plan","reason":"empty","steps":[]}`
	if i < len(c.responses) {
		content = c.responses[i]
	}
	return llmschema.NewAssistantMessage(content), nil
}
func (c *systemScriptedClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) { return nil, nil }
func (c *systemScriptedClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) { return nil, nil }
func (c *systemScriptedClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) { return nil, nil }
func (c *systemScriptedClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) { return nil, nil }
func (c *systemScriptedClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) { return false, nil }
func (c *systemScriptedClient) SupportsKVCacheRelease() bool  { return false }
func (c *systemScriptedClient) SupportsKVCacheAffinity() bool { return false }
func (c *systemScriptedClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any { return nil }

// PlannedGraphSuite 场景 4：编排产物 planned_graph 契约断言。
type PlannedGraphSuite struct {
	suite.Suite
}

// TestPlannedGraphSuite 套件入口。
func TestPlannedGraphSuite(t *testing.T) {
	suite.Run(t, new(PlannedGraphSuite))
}

func (s *PlannedGraphSuite) publishArtifact(root string) {
	payload := map[string]any{
		"schema_version": "1.0", "generated_at": "2026-12-27T00:00:00Z",
		"source_snapshot": map[string]any{"sha256": "x"},
		"capabilities": []any{
			map[string]any{"id": "a", "name": "A", "type": "skill", "inputs": []any{}, "outputs": []any{map[string]any{"name": "report", "type": "text"}}},
			map[string]any{"id": "b", "name": "B", "type": "skill", "inputs": []any{map[string]any{"name": "report", "type": "text", "required": true}}, "outputs": []any{}},
			map[string]any{"id": "c", "name": "C", "type": "skill", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes": []any{}, "edges": []any{}, "lookup": map[string]any{},
	}
	_, err := artifactstore.NewGraphArtifactStore(root).Publish(payload, "v1")
	s.Require().NoError(err)
}

func (s *PlannedGraphSuite) newService(root string, responses ...string) *orchestration.OrchestrationService {
	model, err := corellm.NewModel(
		&llmschema.ModelClientConfig{ClientID: "it", ClientProvider: "llm_OpenAI", Timeout: 10},
		&llmschema.ModelRequestConfig{ModelName: "test-model"},
		corellm.WithClient(&systemScriptedClient{responses: responses}))
	s.Require().NoError(err)
	cfg, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot: root, Model: model, Config: cfg,
	})
	s.Require().NoError(err)
	return svc
}

const systemReadyPlan = `{"title":"t","status":"ready","reason":"chain","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:b"}]}`

// TestPlannedGraph_ReadyShape 最小 JGF 结构 + ready 三态。
func (s *PlannedGraphSuite) TestPlannedGraph_ReadyShape() {
	root := s.T().TempDir()
	s.publishArtifact(root)
	svc := s.newService(root, systemReadyPlan)
	result, err := svc.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().NoError(err)
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	s.Equal("planned_graph", graph["type"])
	s.Equal(true, graph["directed"])
	s.NotEmpty(graph["id"])
	nodes := graph["nodes"].(map[string]any)
	s.Len(nodes, 2)
	edges := graph["edges"].([]any)
	s.Len(edges, 1)
	edge := edges[0].(map[string]any)
	s.Equal("can_feed", edge["relation"])
	metadata := graph["metadata"].(map[string]any)
	s.Equal("ready", metadata["status"])
}

// TestPlannedGraph_StatusesAndInvalidEndpoints 三态 + 非法边端点拒绝（直接调用 BuildPlannedGraph）。
func (s *PlannedGraphSuite) TestPlannedGraph_StatusesAndInvalidEndpoints() {
	artRoot := s.T().TempDir()
	s.publishArtifact(artRoot)
	art, err := loadEmptyArtifactsFixture(artRoot)
	s.Require().NoError(err)
	// 三态 metadata
	for _, tc := range []struct {
		status, reason string
		missing        []any
		want           map[string]any
	}{
		{"ready", "", nil, map[string]any{"status": "ready"}},
		{"needs_input", "need doc", []any{map[string]any{"name": "doc"}}, map[string]any{"status": "needs_input", "reason": "need doc", "missing_inputs": []string{"doc"}}},
		{"no_plan", "no match", nil, map[string]any{"status": "no_plan", "reason": "no match"}},
	} {
		result := map[string]any{
			"plan_id": "p-" + tc.status,
			"recommended_plans": []any{map[string]any{
				"status": tc.status, "reason": tc.reason,
				"steps": []any{}, "missing_inputs": tc.missing, "can_feed_edges": []any{},
			}},
		}
		got, err := orchestration.BuildPlannedGraph(result, art)
		s.Require().NoError(err)
		s.Equal(tc.want, got["graph"].(map[string]any)["metadata"])
	}
	// 非法边端点
	result := map[string]any{
		"plan_id": "p-bad",
		"recommended_plans": []any{map[string]any{
			"status": "ready",
			"steps": []any{map[string]any{"skill_id": "skill:a"}},
			"can_feed_edges": []any{map[string]any{"source_id": "capability:a", "target_id": "skill:b"}},
		}},
	}
	_, err = orchestration.BuildPlannedGraph(result, art)
	s.Require().Error(err)
	s.Contains(err.Error(), "Planned graph edge endpoints must be selected capability nodes")
}

// TestPlannedGraph_PlannerFailurePropagates planner 失败不被投影为 no_plan。
func (s *PlannedGraphSuite) TestPlannedGraph_PlannerFailurePropagates() {
	root := s.T().TempDir()
	s.publishArtifact(root)
	badSvc := s.newService(root, `not-json`)
	_, err := badSvc.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().Error(err)
}
