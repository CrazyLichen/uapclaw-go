//go:build integration

package symphonyobservation

import (
	"context"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type ObservationChainSuite struct {
	isuite.BaseIntegrationSuite
}

func TestObservationChainSuite(t *testing.T) {
	suite.Run(t, new(ObservationChainSuite))
}

func (s *ObservationChainSuite) SetupSuite()    { s.BaseIntegrationSuite.SetupSuite() }
func (s *ObservationChainSuite) TearDownSuite() { s.BaseIntegrationSuite.TearDownSuite() }

func staticPayload(version string, targetHash string) map[string]any {
	return map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-08-25T00:00:00+00:00",
		"source_snapshot": map[string]any{"snapshot_id": version},
		"capabilities": []any{
			map[string]any{"capability_id": "extract", "capability_type": "skill", "name": "Extract", "inputs": []any{}, "outputs": []any{map[string]any{"name": "text", "type": "text"}}},
			map[string]any{"capability_id": "summarize", "capability_type": "skill", "name": "Summarize", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes": []any{map[string]any{"id": "capability:extract", "type": "skill"}, map[string]any{"id": "capability:summarize", "type": "skill"}},
		"edges": []any{map[string]any{
			"source": "capability:extract", "target": "capability:summarize", "type": "can_feed", "confidence": 0.8,
			"evidence": map[string]any{"supporting_fields": map[string]any{"port_mappings": []any{map[string]any{"source_output": "text", "target_input": "text"}}}},
		}},
		"lookup":                map[string]any{},
		"capability_hashes":     map[string]any{"skill:extract": "content-extract-v1", "skill:summarize": targetHash},
		"graph_identity_hashes": map[string]any{"skill:extract": "graph-extract-v1", "skill:summarize": "graph-summarize-v1"},
		"build_protocol_hash":   "protocol-v1",
	}
}

func (s *ObservationChainSuite) TestGraphObservationRealChain() {
	root := s.T().TempDir()
	store := artifactstore.NewGraphArtifactStore(root)
	if _, err := store.Publish(staticPayload("static-v1", "content-summarize-v1"), "static-v1"); err != nil {
		s.Require().NoError(err)
	}
	config, err := orchestration.NewOrchestrationConfig("fast", 3, 4, 0.7, true)
	s.Require().NoError(err)
	service, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{GraphArtifactRoot: root, Config: config})
	s.Require().NoError(err)
	engine := symphony.NewSymphonyGraphEngine(service)
	defer func() { _ = engine.Close() }()
	success := true
	for _, session := range []string{"session-1", "session-2"} {
		query := "summarize"
		input, inputErr := observation.NewGraphEvolutionInput(observation.GraphEvolutionInput{
			SchemaVersion: observation.GraphEvolutionInputSchema,
			EvidenceID:    "evidence-" + session,
			GraphScopeID:  "default",
			ObservedAt:    time.Date(2026, 8, 25, 1, 2, 3, 0, time.UTC),
			GraphSnapshot: observation.GraphSnapshotRef{StaticRevision: "static-v1", ObservationRevision: "observation-v0"},
			Trace:         observation.TraceEvidence{TrajectoryID: "trajectory-" + session, SessionID: session, CaptureMode: "agent"},
			Task: observation.TaskEvidence{Query: &query, Outcome: observation.TaskOutcome{
				Label: observation.TaskOutcomeVerifiedSuccess, EvidenceStrength: observation.EvidenceStrengthStrong,
			}},
			ExecutionGraph: observation.EvolutionGraph{
				Type: "execution_graph", Directed: true,
				Nodes: map[string]observation.EvolutionGraphNode{
					"extract":   {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
					"summarize": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				},
				Edges: []observation.EvolutionGraphEdge{{
					SourceID: "extract", TargetID: "summarize", RelationType: "can_feed",
					Metadata: observation.EvolutionEdgeMetadata{Success: &success},
				}},
			},
		})
		s.Require().NoError(inputErr)
		receipt, submitErr := engine.SubmitObservation(input)
		s.Require().NoError(submitErr)
		s.Require().Equal("accepted", receipt.Status)
	}
	s.Require().NoError(engine.FlushObservations(30))
	snapshot, err := engine.GetSnapshot("default", "")
	s.Require().NoError(err)
	edges, ok := snapshot.Overlay["edges"].(map[string]any)
	s.Require().True(ok)
	s.Require().Len(edges, 1)
	for _, raw := range edges {
		stats := raw.(map[string]any)
		s.Require().Equal("active_static", stats["binding_status"])
		s.Require().Equal(2, stats["success_count"])
		s.Require().InDelta(1.10, stats["runtime_weight"], 1e-9)
	}
	if _, err := store.Publish(staticPayload("static-v2", "content-summarize-v2"), "static-v2"); err != nil {
		s.Require().NoError(err)
	}
	updated, err := engine.GetSnapshot("default", "")
	s.Require().NoError(err)
	edges = updated.Overlay["edges"].(map[string]any)
	for _, raw := range edges {
		s.Require().Equal("invalidated", raw.(map[string]any)["binding_status"])
	}
}

type evalProvider struct {
	descriptors []*models.CapabilityDescriptor
}

func (p *evalProvider) Capabilities(context.Context) ([]*models.CapabilityDescriptor, error) {
	return p.descriptors, nil
}

func (p *evalProvider) SourceSnapshot(context.Context) (*models.SourceSnapshot, error) {
	count := len(p.descriptors)
	return models.NewSourceSnapshot("snap-eval", "skill-folder", "hash-eval", nil, &count, nil)
}

func (s *ObservationChainSuite) TestEvaluationTracePipelineRealChain() {
	root := s.T().TempDir()
	store := observation.NewEvaluationCaseStore(root)
	success := true
	e2e := 100.0
	latency, err := models.NewLatency(nil, &e2e)
	s.Require().NoError(err)
	eventTime := "2026-08-03T00:00:00+00:00"
	caseItem, err := models.NewEvaluationCase("case-weather", "weather", "skill", "What is the weather?", nil, nil,
		[]map[string]any{{"role": "user", "content": "What is the weather?"}, {"role": "assistant", "content": "sunny"}},
		"sunny", &success, latency, &eventTime)
	s.Require().NoError(err)
	s.Require().NoError(store.Append([]models.EvaluationCase{*caseItem}))

	descriptor, err := models.NewCapabilityDescriptor("weather", "skill", "Weather", "Return weather", "", true, nil, nil, "", nil, "hash-weather", "", nil)
	s.Require().NoError(err)
	settings := fingerprint.DefaultFingerprintSettings()
	settings.CacheEnabled = false
	service, err := fingerprint.NewFingerprintService(&evalProvider{descriptors: []*models.CapabilityDescriptor{descriptor}}, root, nil, settings, nil, nil)
	s.Require().NoError(err)
	cases, err := store.Load()
	s.Require().NoError(err)
	s.Require().Len(cases, 1)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	evWindow := &evaluation.EvaluationWindow{Start: &start, End: &end}
	artifact, err := service.Build(context.Background(), false, cases, evWindow, nil)
	s.Require().NoError(err)
	s.Require().Len(artifact.Fingerprints, 1)
	quality := artifact.Fingerprints[0].Quality
	s.Require().NotNil(quality)
	metricStatus := map[string]string{}
	for _, metric := range quality.Metrics {
		metricStatus[metric.MetricID] = string(metric.Status)
	}
	s.Require().Equal("pass", metricStatus["success_rate"])
	s.Require().Equal("observed", metricStatus["latency"])
	s.Require().NotNil(quality.Details["window"])
	// 窗口外样本被排除
	outsideStart := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	outsideEnd := time.Date(2026, 8, 11, 0, 0, 0, 0, time.UTC)
	artifact2, err := service.Build(context.Background(), false, cases, &evaluation.EvaluationWindow{Start: &outsideStart, End: &outsideEnd}, nil)
	s.Require().NoError(err)
	quality2 := artifact2.Fingerprints[0].Quality
	s.Require().NotNil(quality2)
	s.Require().Equal(0, quality2.SampleCount)
}
