package observation

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
)

type testStaticSource struct {
	root  string
	store *artifactstore.GraphArtifactStore
}

func newTestStaticSource(t *testing.T) *testStaticSource {
	t.Helper()
	root := t.TempDir()
	return &testStaticSource{root: root, store: artifactstore.NewGraphArtifactStore(root)}
}

func (s *testStaticSource) publish(t *testing.T, version string, payload map[string]any) {
	t.Helper()
	if _, err := s.store.Publish(payload, version); err != nil {
		t.Fatalf("publish static %s: %v", version, err)
	}
}

func testStaticPayload(version string, includeEdge bool, targetHash string) map[string]any {
	contentHashes := map[string]any{"skill:extract": "content-extract-v1", "skill:summarize": targetHash}
	capabilities := []any{
		map[string]any{"capability_id": "extract", "capability_type": "skill", "name": "Extract", "inputs": []any{}, "outputs": []any{map[string]any{"name": "text", "type": "text"}}},
		map[string]any{"capability_id": "summarize", "capability_type": "skill", "name": "Summarize", "inputs": []any{}, "outputs": []any{}},
	}
	edges := []any{}
	if includeEdge {
		edges = append(edges, map[string]any{
			"source": "capability:extract", "target": "capability:summarize", "type": "can_feed", "confidence": 0.8,
			"evidence": map[string]any{"supporting_fields": map[string]any{"port_mappings": []any{map[string]any{"source_output": "text", "target_input": "text"}}}},
		})
	}
	return map[string]any{
		"schema_version":        "1.0",
		"generated_at":          "2026-08-25T00:00:0" + version[len(version)-1:] + "+00:00",
		"source_snapshot":       map[string]any{"snapshot_id": version},
		"capabilities":          capabilities,
		"nodes":                 []any{map[string]any{"id": "capability:extract", "type": "skill"}, map[string]any{"id": "capability:summarize", "type": "skill"}},
		"edges":                 edges,
		"lookup":                map[string]any{},
		"capability_hashes":     contentHashes,
		"graph_identity_hashes": map[string]any{"skill:extract": "graph-extract-v1", "skill:summarize": "graph-summarize-v1"},
		"build_protocol_hash":   "protocol-v1",
	}
}

func testSource(t *testing.T, version string, includeEdge bool) *testStaticSource {
	t.Helper()
	source := newTestStaticSource(t)
	source.publish(t, version, testStaticPayload(version, includeEdge, "content-summarize-v1"))
	return source
}

func tbool(value bool) *bool { return &value }

func testEvidenceInput(evidenceID, sessionID, staticRevision string) GraphEvolutionInput {
	strength := EvidenceStrengthStrong
	label := TaskOutcomeVerifiedSuccess
	return GraphEvolutionInput{
		SchemaVersion: GraphEvolutionInputSchema, EvidenceID: evidenceID, GraphScopeID: "default",
		ObservedAt:    time.Date(2026, 8, 25, 1, 2, 3, 0, time.UTC),
		GraphSnapshot: GraphSnapshotRef{StaticRevision: staticRevision, ObservationRevision: "observation-v0"},
		Trace:         TraceEvidence{TrajectoryID: "trajectory-" + evidenceID, SessionID: sessionID, CaptureMode: "agent"},
		Task:          TaskEvidence{Outcome: TaskOutcome{Label: label, EvidenceStrength: strength}},
		ExecutionGraph: EvolutionGraph{
			Type: "execution_graph", Directed: true, ID: stringPtr("execution-" + evidenceID),
			Nodes: map[string]EvolutionGraphNode{
				"extract":   {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				"summarize": {Label: "skill", Metadata: map[string]any{"capability_type": "skill", "version": "1.0.0"}},
			},
			Edges: []EvolutionGraphEdge{{
				SourceID: "extract", TargetID: "summarize", RelationType: "can_feed",
				Metadata: EvolutionEdgeMetadata{Success: tbool(true)},
			}},
		},
	}
}

func stringPtr(value string) *string { return &value }

func newTestObservationService(t *testing.T, source *testStaticSource) *GraphObservationService {
	t.Helper()
	service := NewGraphObservationService(source.root)
	t.Cleanup(func() { _ = service.Close() })
	return service
}

func onlyEdgeStats(t *testing.T, snapshot *GraphSnapshot) map[string]any {
	t.Helper()
	edges, ok := snapshot.Overlay["edges"].(map[string]any)
	if !ok || len(edges) == 0 {
		t.Fatalf("no edges in overlay: %#v", snapshot.Overlay)
	}
	for _, value := range edges {
		if stats, ok := value.(map[string]any); ok {
			return stats
		}
	}
	t.Fatalf("no edge stats: %#v", edges)
	return nil
}

func approx(t *testing.T, got any, want float64) {
	t.Helper()
	value := float64(0)
	switch typed := got.(type) {
	case float64:
		value = typed
	case int:
		value = float64(typed)
	case int64:
		value = float64(typed)
	default:
		t.Fatalf("not numeric: %#v", got)
	}
	if math.Abs(value-want) > 1e-9 {
		t.Fatalf("got %v want %v", value, want)
	}
}

func TestService_VerifiedSuccessIdempotentWeakAudit(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	evidence := testEvidenceInput("evidence-1", "session-1", "static-v1")
	receipt, err := service.Submit(&evidence)
	if err != nil || receipt.Status != "accepted" || receipt.Sequence != 1 {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.Submit(&evidence)
	if err != nil || duplicate.Status != "duplicate" {
		t.Fatalf("duplicate=%+v err=%v", duplicate, err)
	}
	weak := testEvidenceInput("evidence-weak", "session-weak", "static-v1")
	weak.Task.Outcome.EvidenceStrength = EvidenceStrengthWeak
	weakReceipt, err := service.Submit(&weak)
	if err != nil || weakReceipt.Status != "audit_only" || weakReceipt.Reason != "outcome_not_strong" {
		t.Fatalf("weak=%+v err=%v", weakReceipt, err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	stats := onlyEdgeStats(t, snapshot)
	approx(t, stats["success_count"], 1)
	approx(t, stats["attempt_count"], 1)
	approx(t, stats["runtime_weight"], 1.05)
	if stats["binding_status"] != "active_static" {
		t.Fatalf("binding = %v", stats["binding_status"])
	}
	rows, _ := service.evidenceStore.IterAfter("default", 0)
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	raw, _ := canonicalJSON(rows[0].Payload)
	if strings.Contains(raw, "session-1") || strings.Contains(raw, "private") || strings.Contains(raw, "evidence_refs") {
		t.Fatalf("canonical payload leaked: %s", raw)
	}
}

func TestService_RuntimeOnlyAndRebinding(t *testing.T) {
	source := newTestStaticSource(t)
	source.publish(t, "static-v1", testStaticPayload("static-v1", false, "content-summarize-v1"))
	service := newTestObservationService(t, source)
	for _, id := range []string{"runtime-1", "runtime-2"} {
		evidence := testEvidenceInput(id, "session-"+id, "static-v1")
		if _, err := service.Submit(&evidence); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	stats := onlyEdgeStats(t, snapshot)
	if stats["binding_status"] != "active_runtime_only" {
		t.Fatalf("binding = %v", stats["binding_status"])
	}
	if _, ok := stats["success_sessions_by_revision"].(map[string]any); !ok {
		t.Fatalf("revision sessions missing: %#v", stats)
	}
	// switch static revision with content change -> invalidated
	source.publish(t, "static-v2", testStaticPayload("static-v2", false, "content-summarize-v2"))
	snapshot, err = service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	if onlyEdgeStats(t, snapshot)["binding_status"] != "invalidated" {
		t.Fatalf("binding = %v", onlyEdgeStats(t, snapshot)["binding_status"])
	}
	// remove summarize endpoint -> orphaned
	payload := testStaticPayload("static-v3", false, "content-summarize-v1")
	payload["capabilities"] = []any{map[string]any{"capability_id": "extract", "capability_type": "skill", "name": "Extract"}}
	payload["capability_hashes"] = map[string]any{"skill:extract": "content-extract-v1"}
	source.publish(t, "static-v3", payload)
	snapshot, err = service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	if onlyEdgeStats(t, snapshot)["binding_status"] != "orphaned" {
		t.Fatalf("binding = %v", onlyEdgeStats(t, snapshot)["binding_status"])
	}
}

func TestService_ExplicitOrchestrationFailureChangesWeight(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	success := testEvidenceInput("success", "session-1", "static-v1")
	if _, err := service.Submit(&success); err != nil {
		t.Fatal(err)
	}
	external := testEvidenceInput("external-failure", "session-2", "static-v1")
	external.Task.Outcome.Label = TaskOutcomeVerifiedFailure
	external.Task.Outcome.FailureDomain = ptrDomain(FailureDomainExternalService)
	external.ExecutionGraph.Edges[0].Metadata.Success = tbool(false)
	external.ExecutionGraph.Edges[0].Metadata.FailureDomain = ptrDomain(FailureDomainExternalService)
	externalReceipt, err := service.Submit(&external)
	if err != nil || externalReceipt.Status != "audit_only" || !strings.Contains(externalReceipt.Reason, "no_qualified_edge_outcome") {
		t.Fatalf("external receipt=%+v err=%v", externalReceipt, err)
	}
	explicit := testEvidenceInput("orchestration-failure", "session-3", "static-v1")
	explicit.Task.Outcome.Label = TaskOutcomeVerifiedFailure
	explicit.Task.Outcome.FailureDomain = ptrDomain(FailureDomainOrchestration)
	explicit.ExecutionGraph.Edges[0].Metadata.Success = tbool(false)
	explicit.ExecutionGraph.Edges[0].Metadata.FailureDomain = ptrDomain(FailureDomainOrchestration)
	explicitReceipt, err := service.Submit(&explicit)
	if err != nil || explicitReceipt.Status != "accepted" {
		t.Fatalf("explicit receipt=%+v err=%v", explicitReceipt, err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	stats := onlyEdgeStats(t, snapshot)
	approx(t, stats["success_count"], 1)
	approx(t, stats["failure_count"], 1)
	approx(t, stats["attempt_count"], 2)
	approx(t, stats["runtime_weight"], 1.0)
}

func TestService_QuarantineAndFreshRevalidation(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	for _, id := range []string{"old-1", "old-2"} {
		evidence := testEvidenceInput(id, "session-"+id, "static-v1")
		if _, err := service.Submit(&evidence); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	source.publish(t, "static-v2", testStaticPayload("static-v2", false, "content-summarize-v1"))
	snapshot, err := service.Reproject("default")
	if err != nil {
		t.Fatal(err)
	}
	if onlyEdgeStats(t, snapshot)["binding_status"] != "quarantined" {
		t.Fatalf("binding = %v", onlyEdgeStats(t, snapshot)["binding_status"])
	}
	new1 := testEvidenceInput("new-1", "session-new-1", "static-v2")
	if _, err := service.Submit(&new1); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshot, _ = service.GetSnapshot("default", "")
	if onlyEdgeStats(t, snapshot)["binding_status"] != "insufficient_evidence" {
		t.Fatalf("binding = %v", onlyEdgeStats(t, snapshot)["binding_status"])
	}
	new2 := testEvidenceInput("new-2", "session-new-2", "static-v2")
	if _, err := service.Submit(&new2); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshot, _ = service.GetSnapshot("default", "")
	if onlyEdgeStats(t, snapshot)["binding_status"] != "active_runtime_only" {
		t.Fatalf("binding = %v", onlyEdgeStats(t, snapshot)["binding_status"])
	}
}

func TestService_MergedRevisionPinnedAndMismatchReasons(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	first := testEvidenceInput("first", "session-1", "static-v1")
	if _, err := service.Submit(&first); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	pinned, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	second := testEvidenceInput("second", "session-2", "static-v1")
	if _, err := service.Submit(&second); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	current, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	if current.MergedRevision == pinned.MergedRevision {
		t.Fatal("merged revision should advance")
	}
	approx(t, onlyEdgeStats(t, current)["success_count"], 2)
	old, err := service.GetSnapshot("default", pinned.MergedRevision)
	if err != nil {
		t.Fatal(err)
	}
	approx(t, onlyEdgeStats(t, old)["success_count"], 1)
	// mismatch merged snapshot reference qualification
	bad := testEvidenceInput("bad", "session-bad", "static-v1")
	bad.GraphSnapshot.MergedRevision = stringPtr(pinned.MergedRevision)
	bad.GraphSnapshot.ObservationRevision = "observation-other"
	receipt, err := service.Submit(&bad)
	if err != nil || receipt.Status == "accepted" || !strings.Contains(receipt.Reason, "merged_observation_revision_mismatch") {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
}

func TestService_SafeFallbackAndUnknownStaticRevision(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	// unknown static revision -> audit_only with prefix
	unknown := testEvidenceInput("unknown", "session-u", "static-missing")
	receipt, err := service.Submit(&unknown)
	if err != nil || receipt.Status != "audit_only" || !strings.HasPrefix(receipt.Reason, "unknown_static_revision") {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	fallback, err := service.PublishSafeFallback("default", "projection_boom")
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Overlay["projection_status"] != "safe_fallback" || fallback.HighWaterSequence != 0 {
		t.Fatalf("fallback = %+v", fallback)
	}
	if edges, _ := fallback.Overlay["edges"].(map[string]any); len(edges) != 0 {
		t.Fatalf("edges = %v", fallback.Overlay["edges"])
	}
	if reprojected, reprojectErr := service.Reproject("default"); reprojectErr != nil {
		t.Fatalf("reproject err: %v", reprojectErr)
	} else if reprojected.Overlay["projection_status"] != "ready" {
		t.Fatalf("reprojected status = %v", reprojected.Overlay["projection_status"])
	}
	// next snapshot retries projection (safe_fallback triggers reproject)
	snapshot, err := service.GetSnapshot("default", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Overlay["projection_status"] != "ready" {
		t.Fatalf("status = %v", snapshot.Overlay["projection_status"])
	}
}

func TestService_ReprojectAllSafelyAndFlushClosed(t *testing.T) {
	source := testSource(t, "static-v1", true)
	service := newTestObservationService(t, source)
	evidence := testEvidenceInput("e1", "session-1", "static-v1")
	if _, err := service.Submit(&evidence); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	snapshots, err := service.ReprojectAll()
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("snapshots=%v err=%v", snapshots, err)
	}
	safe, err := service.ReprojectAllSafely()
	if err != nil || len(safe) != 1 {
		t.Fatalf("safe=%v err=%v", safe, err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestService_NoStaticGraphError(t *testing.T) {
	service := newTestObservationService(t, newTestStaticSource(t))
	evidence := testEvidenceInput("e1", "session-1", "static-v1")
	if _, err := service.Submit(&evidence); err == nil || !strings.Contains(err.Error(), "Symphony static graph must be published before observations are accepted.") {
		t.Fatalf("err = %v", err)
	}
	if _, err := service.GetSnapshot("default", ""); err == nil || !strings.Contains(err.Error(), "Symphony static graph must be published") {
		t.Fatalf("err = %v", err)
	}
}

func TestRuntimeAdjustment_Bounds(t *testing.T) {
	cases := []struct {
		stats *EdgeStats
		want  float64
	}{
		{&EdgeStats{SuccessCount: 1, FailureCount: 0}, 0.05},
		{&EdgeStats{SuccessCount: 0, FailureCount: 1}, -0.05},
		{&EdgeStats{SuccessCount: 100, FailureCount: 0}, 1.0},
		{&EdgeStats{SuccessCount: 0, FailureCount: 100}, -1.0},
	}
	for i, tc := range cases {
		if got := runtimeAdjustment(tc.stats); math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("case %d got %v want %v", i, got, tc.want)
		}
	}
	if fmt.Sprint(privateHash("abc")) == "" || len(privateHash("abc")) != 64 {
		t.Fatal("private hash")
	}
}
