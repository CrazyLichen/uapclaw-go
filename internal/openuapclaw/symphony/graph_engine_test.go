package symphony

import (
	"context"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

func newTestEngine(t *testing.T, dynamic bool) (*SymphonyGraphEngine, string) {
	t.Helper()
	root := t.TempDir()
	config, err := orchestration.NewOrchestrationConfig("fast", 3, 4, 0.7, dynamic)
	if err != nil {
		t.Fatal(err)
	}
	service, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot: root,
		Config:            config,
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewSymphonyGraphEngine(service), root
}

func testObservationInput(t *testing.T, staticRevision string) *observation.GraphEvolutionInput {
	t.Helper()
	query := "q"
	success := true
	input, err := observation.NewGraphEvolutionInput(observation.GraphEvolutionInput{
		SchemaVersion: observation.GraphEvolutionInputSchema,
		EvidenceID:    "ev-1",
		GraphScopeID:  "default",
		ObservedAt:    time.Now().UTC(),
		GraphSnapshot: observation.GraphSnapshotRef{StaticRevision: staticRevision, ObservationRevision: "observation-v0"},
		Trace:         observation.TraceEvidence{TrajectoryID: "tr-1", SessionID: "s-1", CaptureMode: "agent"},
		Task: observation.TaskEvidence{Query: &query, Outcome: observation.TaskOutcome{
			Label: observation.TaskOutcomeVerifiedSuccess, EvidenceStrength: observation.EvidenceStrengthStrong,
		}},
		ExecutionGraph: observation.EvolutionGraph{
			Type: "execution_graph", Directed: true,
			Nodes: map[string]observation.EvolutionGraphNode{
				"a": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				"b": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
			},
			Edges: []observation.EvolutionGraphEdge{{
				SourceID: "a", TargetID: "b", RelationType: "can_feed",
				Metadata: observation.EvolutionEdgeMetadata{Success: &success},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func TestSymphonyGraphEngine_真实观测链路(t *testing.T) {
	engine, root := newTestEngine(t, true)
	publishRuntimeTestStatic(t, root, "1")
	receipt, err := engine.SubmitObservation(testObservationInput(t, "1"))
	if err != nil || receipt.Status != "accepted" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if err := engine.FlushObservations(30); err != nil {
		t.Fatal(err)
	}
	snapshot, err := engine.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.HighWaterSequence != 1 || snapshot.StaticRevision != "1" {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	if err := engine.reprojectObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSymphonyGraphEngine_动态开关False路径不触观测(t *testing.T) {
	engine, root := newTestEngine(t, false)
	publishRuntimeTestStatic(t, root, "1")
	if err := engine.reprojectObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "", "", "fast", nil)
	if err == nil {
		t.Fatal("无模型应报错")
	}
	if err.Error() == "observation service is not implemented yet (deferred to 16.10)" {
		t.Fatalf("不应触观测: %v", err)
	}
	_ = engine.Close()
}
