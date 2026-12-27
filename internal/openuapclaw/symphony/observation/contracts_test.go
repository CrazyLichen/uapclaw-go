package observation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

func TestContracts_ValidInputAndValidation(t *testing.T) {
	observed := time.Date(2026, 8, 25, 1, 2, 3, 0, time.FixedZone("CST", 8*3600))
	input := GraphEvolutionInput{
		SchemaVersion: GraphEvolutionInputSchema,
		EvidenceID:    " ev-1 ",
		GraphScopeID:  " default ",
		ObservedAt:    observed,
		GraphSnapshot: GraphSnapshotRef{StaticRevision: " static-v1 ", ObservationRevision: " observation-v0 "},
		Trace: TraceEvidence{
			TrajectoryID: "traj-1", SessionID: "session-1", CaptureMode: "agent",
			QualityFlags: []string{"q1"}, SpanRefs: []string{"otlp://a"},
		},
		Task: TaskEvidence{Outcome: TaskOutcome{Label: TaskOutcomeVerifiedSuccess, EvidenceStrength: EvidenceStrengthStrong}},
		ExecutionGraph: EvolutionGraph{
			Type: "execution_graph", Directed: true,
			Nodes: map[string]EvolutionGraphNode{
				"extract":   {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				"summarize": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
			},
			Edges: []EvolutionGraphEdge{{SourceID: "extract", TargetID: "summarize", RelationType: "can_feed"}},
		},
	}
	got, err := NewGraphEvolutionInput(input)
	if err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if got.EvidenceID != "ev-1" || got.GraphScopeID != "default" || got.ObservedAt.Location() != time.UTC {
		t.Fatalf("normalization failed: %+v", got)
	}
	if got.GraphSnapshot.StaticRevision != "static-v1" || got.Trace.CaptureMode != "agent" {
		t.Fatalf("trim failed: %+v", got)
	}
	if formatPythonUTC(got.ObservedAt) != "2026-08-24T17:02:03+00:00" {
		t.Fatalf("time format = %s", formatPythonUTC(got.ObservedAt))
	}
}

func TestContracts_InvalidCases(t *testing.T) {
	base := func() GraphEvolutionInput {
		return GraphEvolutionInput{
			SchemaVersion: GraphEvolutionInputSchema, EvidenceID: "e1", GraphScopeID: "default",
			ObservedAt:    time.Now().UTC(),
			GraphSnapshot: GraphSnapshotRef{StaticRevision: "v1", ObservationRevision: "obs0"},
			Trace:         TraceEvidence{TrajectoryID: "t", SessionID: "s", CaptureMode: "agent"},
			Task:          TaskEvidence{Outcome: TaskOutcome{Label: TaskOutcomeVerifiedSuccess, EvidenceStrength: EvidenceStrengthStrong}},
			ExecutionGraph: EvolutionGraph{
				Type: "execution_graph", Directed: true,
				Nodes: map[string]EvolutionGraphNode{"a": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}}},
				Edges: []EvolutionGraphEdge{},
			},
		}
	}
	tests := []struct {
		name   string
		mutate func(*GraphEvolutionInput)
		expect string
	}{
		{"schema", func(v *GraphEvolutionInput) { v.SchemaVersion = "bad" }, "Input should be"},
		{"observed_tz", func(v *GraphEvolutionInput) { v.ObservedAt = time.Time{} }, "observed_at must include a timezone"},
		{"graph_type", func(v *GraphEvolutionInput) { v.ExecutionGraph.Type = "other" }, "execution_graph.type must be execution_graph"},
		{"planned_type", func(v *GraphEvolutionInput) {
			v.PlannedGraph = &EvolutionGraph{Type: "other", Directed: true, Nodes: map[string]EvolutionGraphNode{}}
		}, "planned_graph.type must be planned_graph"},
		{"node_label", func(v *GraphEvolutionInput) {
			v.ExecutionGraph.Nodes = map[string]EvolutionGraphNode{"a": {Label: "tool", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}}}
		}, "execution_graph nodes must be skills"},
		{"metadata_unknown", func(v *GraphEvolutionInput) {
			v.ExecutionGraph.Nodes["a"].Metadata["extra"] = "x"
		}, "contains unsupported fields"},
		{"metadata_version", func(v *GraphEvolutionInput) {
			v.ExecutionGraph.Nodes["a"].Metadata["version"] = " bad "
		}, "identity metadata is invalid"},
		{"missing_node", func(v *GraphEvolutionInput) {
			v.ExecutionGraph.Edges = []EvolutionGraphEdge{{SourceID: "a", TargetID: "z"}}
		}, "references missing nodes"},
		{"verified_failure_domain", func(v *GraphEvolutionInput) {
			v.Task.Outcome = TaskOutcome{Label: TaskOutcomeVerifiedFailure, EvidenceStrength: EvidenceStrengthStrong}
		}, "verified_failure requires failure_domain"},
		{"verified_failure_domain_direct", func(v *GraphEvolutionInput) {
			v.Task.Outcome = TaskOutcome{Label: TaskOutcomeVerifiedFailure, EvidenceStrength: EvidenceStrengthStrong, FailureDomain: ptrDomain(FailureDomainOrchestration)}
		}, ""},
		{"extra_forbid_json", func(v *GraphEvolutionInput) {}, "Extra inputs are not permitted"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "extra_forbid_json" {
				data := []byte(`{"schema_version":"` + GraphEvolutionInputSchema + `","evidence_id":"e","graph_snapshot":{"static_revision":"v","observation_revision":"o"},"trace":{"trajectory_id":"t","session_id":"s","capture_mode":"agent"},"task":{"outcome":{"label":"partial","evidence_strength":"weak"}},"execution_graph":{"type":"execution_graph"},"unknown":1}`)
				var parsed GraphEvolutionInput
				err := json.Unmarshal(data, &parsed)
				if err == nil || !strings.Contains(err.Error(), tc.expect) {
					t.Fatalf("err=%v", err)
				}
				return
			}
			v := base()
			tc.mutate(&v)
			_, err := NewGraphEvolutionInput(v)
			if tc.expect == "" {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.expect) {
				t.Fatalf("want %q got %v", tc.expect, err)
			}
		})
	}
}

func TestContracts_AliasesRedactionAndHash(t *testing.T) {
	raw := map[string]any{
		"schema_version": GraphEvolutionInputSchema, "evidence_id": "e1",
		"observed_at":    "2026-08-25T01:02:03Z",
		"graph_snapshot": map[string]any{"static_revision": "v1", "observation_revision": "o1"},
		"trace":          map[string]any{"trajectory_id": "t1", "session_id": "s1", "capture_mode": "team"},
		"task":           map[string]any{"query": "my api_key=SECRET", "outcome": map[string]any{"label": "partial", "evidence_strength": "weak"}},
		"execution_graph": map[string]any{
			"id": "g1", "type": "execution_graph", "directed": true,
			"nodes": map[string]any{"a": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0"}}},
			"edges": []any{},
		},
	}
	data, _ := json.Marshal(raw)
	var parsed GraphEvolutionInput
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.SchemaVersion != GraphEvolutionInputSchema || parsed.ObservedAt.Location() != time.UTC {
		t.Fatalf("parsed = %+v", parsed)
	}
	if parsed.Task.Query == nil || *parsed.Task.Query != "my api_key=SECRET" {
		t.Fatalf("query 不属于公共文本脱敏字段（对齐 contracts.py）：%v", parsed.Task.Query)
	}
	// edge alias
	edgeData := []byte(`{"source":"a","target":"b","relation":"can_feed","metadata":{"success":true}}`)
	var edge EvolutionGraphEdge
	if err := json.Unmarshal(edgeData, &edge); err != nil {
		t.Fatalf("edge: %v", err)
	}
	if edge.SourceID != "a" || edge.TargetID != "b" || edge.Metadata.Success == nil || !*edge.Metadata.Success {
		t.Fatalf("edge = %+v", edge)
	}
	// canonical JSON Python-compatible (float repr, no HTML escape, sorted keys)
	got, err := canonicalJSON(map[string]any{"b": 1.0, "a": "中文<>&", "f": 1.05, "n": 2})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":"中文<>&","b":1.0,"f":1.05,"n":2}`
	if got != want {
		t.Fatalf("canonical = %s want %s", got, want)
	}
	// redaction helper sanity
	if redacted := models.ValidatePublicText("description", "password=hunter2"); strings.Contains(redacted.(string), "hunter2") {
		t.Fatalf("public text redaction failed: %v", redacted)
	}
}

func ptrDomain(domain FailureDomain) *FailureDomain { return &domain }
