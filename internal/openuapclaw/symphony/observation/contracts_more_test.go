package observation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

func TestContractsConstructorsAndPortValidation(t *testing.T) {
	success := true
	meta, err := NewEvolutionEdgeMetadata(&success, nil)
	if err != nil || meta.Success == nil || !*meta.Success {
		t.Fatalf("meta=%+v err=%v", meta, err)
	}
	badDomain := FailureDomain("bogus")
	if _, err := NewEvolutionEdgeMetadata(nil, &badDomain); err == nil {
		t.Fatal("invalid domain should fail")
	}
	if _, err := NewEvolutionGraphSnapshotRef(t); err != nil {
		t.Fatal(err)
	}
	if _, err := NewGraphSnapshotRef("", "obs", nil); err == nil {
		t.Fatal("empty static should fail")
	}
	if _, err := NewGraphSnapshotRef("st", "", nil); err == nil {
		t.Fatal("empty observation should fail")
	}
	merged := " merged "
	ref, err := NewGraphSnapshotRef(" static ", " obs ", &merged)
	if err != nil || ref.StaticRevision != "static" || *ref.MergedRevision != "merged" {
		t.Fatalf("ref=%+v err=%v", ref, err)
	}
	if _, err := NewEvolutionGraphNode("skill", map[string]any{"description": "token=abc"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEvolutionGraphEdge("a", "b", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEvolutionGraphEdge("", "b", "can_feed", nil); err == nil {
		t.Fatal("empty source should fail")
	}
	if _, err := NewEvolutionGraph(nil, "", true, nil, nil); err == nil {
		t.Fatal("empty type should fail")
	}
	graph, err := NewEvolutionGraphFromMap(map[string]any{
		"id": "g1", "type": "execution_graph",
		"nodes": map[string]any{
			"a": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0",
				"inputs":  []any{map[string]any{"name": "x", "type": "text", "required": true, "description": "d"}},
				"outputs": []any{}}},
		},
		"edges": []any{map[string]any{"source": "a", "target": "a", "metadata": map[string]any{"success": false}}},
	})
	if err != nil || graph.Directed == false || len(graph.Nodes) != 1 || len(graph.Edges) != 1 || len(graph.Edges[0].SourceID) == 0 {
		t.Fatalf("graph=%+v err=%v", graph, err)
	}
	// invalid port cases
	for _, metadata := range []map[string]any{
		{"capability_type": "skill", "version": "1.0.0", "inputs": "not-array"},
		{"capability_type": "skill", "version": "1.0.0", "inputs": []any{map[string]any{"name": "x"}}},
		{"capability_type": "skill", "version": "1.0.0", "inputs": []any{map[string]any{"name": "x", "type": "t", "required": "yes"}}},
		{"capability_type": "skill", "version": "1.0.0", "inputs": []any{map[string]any{"name": "x", "type": "t", "description": "bad "}}},
		{"capability_type": "skill", "version": "1.0.0", "inputs": []any{map[string]any{"name": "x", "type": "t", "extra": true}}},
		{"capability_type": "skill", "version": "1.0.0", "description": "bad\x01"},
	} {
		invalidInput := GraphEvolutionInput{
			SchemaVersion: GraphEvolutionInputSchema, EvidenceID: "e", GraphScopeID: "default", ObservedAt: time.Now().UTC(),
			GraphSnapshot: GraphSnapshotRef{StaticRevision: "s", ObservationRevision: "o"},
			Trace:         TraceEvidence{TrajectoryID: "t", SessionID: "s", CaptureMode: "agent"},
			Task:          TaskEvidence{Outcome: TaskOutcome{Label: TaskOutcomePartial, EvidenceStrength: EvidenceStrengthWeak}},
			ExecutionGraph: EvolutionGraph{Type: "execution_graph", Directed: true,
				Nodes: map[string]EvolutionGraphNode{"a": {Label: "skill", Metadata: metadata}}},
		}
		if _, err := NewGraphEvolutionInput(invalidInput); err == nil {
			t.Fatalf("invalid metadata accepted: %v", metadata)
		}
	}
}

func NewEvolutionGraphSnapshotRef(t *testing.T) (*GraphSnapshotRef, error) {
	t.Helper()
	return NewGraphSnapshotRef("s", "o", nil)
}

func TestContractsReceiptSnapshotAndOutcomeValidation(t *testing.T) {
	if _, err := NewObservationReceipt("e", "s", 0, "accepted", ""); err == nil {
		t.Fatal("sequence 0 should fail")
	}
	if _, err := NewObservationReceipt("e", "s", 1, "bad", ""); err == nil {
		t.Fatal("bad status should fail")
	}
	if _, err := NewObservationReceipt("", "s", 1, "accepted", ""); err == nil {
		t.Fatal("empty evidence should fail")
	}
	if _, err := NewGraphSnapshot("s", "st", "ob", "me", -1, nil); err == nil {
		t.Fatal("negative high water should fail")
	}
	if _, err := NewGraphSnapshot("", "st", "ob", "me", 0, nil); err == nil {
		t.Fatal("empty scope should fail")
	}
	snap, err := NewGraphSnapshot("s", "st", "ob", "me", 1, nil)
	if err != nil || snap.Overlay == nil || len(snap.Overlay) != 0 {
		t.Fatalf("snap=%+v err=%v", snap, err)
	}
	if _, err := NewTaskOutcome("bad", EvidenceStrengthStrong, nil); err == nil {
		t.Fatal("bad label")
	}
	if _, err := NewTaskOutcome(TaskOutcomePartial, "bad", nil); err == nil {
		t.Fatal("bad strength")
	}
	if _, err := NewTaskOutcome(TaskOutcomePartial, EvidenceStrengthWeak, &badDomainPtr); err == nil {
		t.Fatal("bad domain")
	}
	if _, err := NewTraceEvidence("", "s", "agent", nil, false, nil, nil, nil); err == nil {
		t.Fatal("empty trajectory")
	}
	if _, err := NewTraceEvidence("t", "s", "agent", nil, false, []string{" "}, nil, nil); err == nil {
		t.Fatal("empty flag")
	}
	if _, err := NewTraceEvidence("t", "s", "agent", nil, false, nil, []string{" "}, nil); err == nil {
		t.Fatal("empty span ref")
	}
	if _, err := NewTraceEvidence("t", "s", "agent", nil, false, nil, nil, []string{" "}); err == nil {
		t.Fatal("empty member ref")
	}
	trace, err := NewTraceEvidence(" t ", " s ", " agent ", nil, true, []string{" f "}, []string{" sp "}, []string{" m "})
	if err != nil || trace.TrajectoryID != "t" || len(trace.QualityFlags) != 1 {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	// Edge extra metadata + missing alias
	var edge EvolutionGraphEdge
	if err := json.Unmarshal([]byte(`{"source":"a","target":"b","metadata":{"bad":1}}`), &edge); err == nil {
		t.Fatal("extra metadata should fail")
	}
	if err := json.Unmarshal([]byte(`{"source":"a","metadata":{"success":true}}`), &edge); err == nil {
		t.Fatal("missing target should fail")
	}
	if err := json.Unmarshal([]byte(`{"source":"a","target":"b","relation":"can_feed","metadata":{"success":true}}`), &edge); err != nil {
		t.Fatal(err)
	}
	// GraphEvolutionInput JSON malformed / extra
	var input GraphEvolutionInput
	if err := json.Unmarshal([]byte(`{"schema_version":"`+GraphEvolutionInputSchema+`","evidence_id":"e","graph_snapshot":{"static_revision":"s","observation_revision":"o"},"trace":{"trajectory_id":"t","session_id":"s","capture_mode":"agent"},"task":{"outcome":{"label":"partial","evidence_strength":"weak"}},"execution_graph":{"type":"execution_graph"},"bad":1}`), &input); err == nil || !strings.Contains(err.Error(), "Extra inputs") {
		t.Fatalf("err=%v", err)
	}
	if err := json.Unmarshal([]byte(`{"schema_version":"`+GraphEvolutionInputSchema+`","evidence_id":"e","observed_at":"2026-01-01T00:00:00","graph_snapshot":{"static_revision":"s","observation_revision":"o"},"trace":{"trajectory_id":"t","session_id":"s","capture_mode":"agent"},"task":{"outcome":{"label":"partial","evidence_strength":"weak"}},"execution_graph":{"type":"execution_graph"}}`), &input); err == nil || !strings.Contains(err.Error(), "timezone") {
		t.Fatalf("naive time err=%v", err)
	}
}

var badDomainPtr FailureDomain = "bogus"

func TestServicePureHelpersAdditional(t *testing.T) {
	// snapshotReferenceReason unknown merged revision
	source := testSource("static-v1", true)
	service := newTestObservationService(t, source)
	ev := testEvidenceInput("e1", "s1", "static-v1")
	missingMerged := "merged-unknown"
	ev.GraphSnapshot.MergedRevision = &missingMerged
	if reason := service.snapshotReferenceReason(&ev); reason != "unknown_merged_revision" {
		t.Fatalf("reason=%q", reason)
	}
	// edgeOutcome branches
	partial := testEvidenceInput("e2", "s2", "static-v1")
	partial.Task.Outcome.Label = TaskOutcomePartial
	if out := edgeOutcome(&partial, ev.ExecutionGraph.Edges[0].Metadata.Success, nil); out != "" {
		t.Fatalf("partial outcome=%q", out)
	}
	fail := testEvidenceInput("e3", "s3", "static-v1")
	fail.Task.Outcome.Label = TaskOutcomeVerifiedFailure
	fail.Task.Outcome.FailureDomain = ptrDomain(FailureDomainOrchestration)
	if out := edgeOutcome(&fail, nil, ptrDomain(FailureDomainOrchestration)); out != "" {
		t.Fatalf("nil edge success outcome=%q", out)
	}
	if out := edgeOutcome(&fail, tbool(false), ptrDomain(FailureDomainNetwork)); out != "" {
		t.Fatalf("non-orchestration edge outcome=%q", out)
	}
	if out := edgeOutcome(&fail, tbool(false), ptrDomain(FailureDomainOrchestration)); out != "failure" {
		t.Fatalf("orchestration outcome=%q", out)
	}
	// rebind legacy_ignored
	stats := map[string]any{"identity_schema": "legacy", "source_id": "extract", "target_id": "summarize", "edge_identity": "x"}
	rebind(stats, BuildStaticGraphIndex("static-v1", testStaticPayload("static-v1", true, "content-summarize-v1")))
	if stats["binding_status"] != "legacy_ignored" {
		t.Fatalf("binding=%v", stats["binding_status"])
	}
	// intFromAny/boolFromAny/containsString/sortedStrings/privateHash
	if intFromAny(json.Number("7")) != 7 || intFromAny(int64(8)) != 8 || !boolFromAny(int64(1)) || !boolFromAny(float64(1)) || boolFromAny("x") {
		t.Fatal("numeric helpers")
	}
	if !containsString([]string{"a", "b"}, "a") || containsString([]string{"a"}, "b") {
		t.Fatal("containsString")
	}
	if len(privateHash("abc")) != 64 || len(sortedStrings([]string{"b", "a"})) != 2 {
		t.Fatal("string helpers")
	}
}

func TestEvaluationCaseStore_ErrorPaths(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "evolution")
	if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewEvaluationCaseStore(root)
	if err := store.Append([]models.EvaluationCase{}); err != nil {
		t.Fatalf("empty append no-op: %v", err)
	}
	if err := store.Append([]models.EvaluationCase{testEvaluationCase("case-1")}); err == nil {
		t.Fatal("append with file parent should fail")
	}
}

func TestRevisionStore_InvalidJSONErrors(t *testing.T) {
	root := t.TempDir()
	store := NewRevisionStore(root)
	scopeRoot := store.scopeRoot("scope")
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scopeRoot, "current.json"), []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadOverlay("scope"); err == nil {
		t.Fatal("corrupt current should error")
	}
	if _, err := ReadSnapshotError(store, "scope"); err == nil {
		t.Fatal("corrupt snapshot should error")
	}
}

func ReadSnapshotError(store *RevisionStore, scope string) (*GraphSnapshot, error) {
	return store.ReadSnapshot(scope, "")
}

func TestUnmarshalDirectGraphDefaultsAndOutcomeExtra(t *testing.T) {
	var graph EvolutionGraph
	if err := json.Unmarshal([]byte(`{"type":"execution_graph","nodes":{"a":{"metadata":{"capability_type":"skill","version":"1"}}},"edges":[]}`), &graph); err != nil {
		t.Fatal(err)
	}
	if !graph.Directed || graph.Nodes["a"].Label != "skill" {
		t.Fatalf("defaults not applied: %+v", graph)
	}
	var explicit EvolutionGraph
	if err := json.Unmarshal([]byte(`{"type":"execution_graph","directed":false,"nodes":{},"edges":[]}`), &explicit); err != nil || explicit.Directed {
		t.Fatalf("explicit directed false lost: %+v %v", explicit, err)
	}
	var outcome TaskOutcome
	if err := json.Unmarshal([]byte(`{"label":"partial","evidence_strength":"weak","extra":1}`), &outcome); err == nil || !strings.Contains(err.Error(), "Extra inputs") {
		t.Fatalf("outcome extra err=%v", err)
	}
	if err := json.Unmarshal([]byte(`{"label":"partial","evidence_strength":"weak"}`), &outcome); err != nil {
		t.Fatal(err)
	}
}
