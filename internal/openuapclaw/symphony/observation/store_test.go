package observation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvidenceStore_AppendIdempotentAndConflict(t *testing.T) {
	root := t.TempDir()
	store := NewEvidenceStore(root)
	payload := NormalizedEvidence{SchemaVersion: GraphEvolutionInputSchema, EvidenceID: "e1", Edges: []NormalizedEdge{}}
	first, err := store.Append("default", "e1", "2026-08-25T01:02:03+00:00", true, "", payload)
	if err != nil || first.Sequence != 1 || first.Duplicate || !first.Eligible {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	second, err := store.Append("default", "e1", "2026-08-25T01:02:03+00:00", true, "", payload)
	if err != nil || second.Sequence != 1 || !second.Duplicate {
		t.Fatalf("second = %+v err=%v", second, err)
	}
	_, err = store.Append("default", "e1", "2026-08-25T01:02:03+00:00", true, "", NormalizedEvidence{SchemaVersion: GraphEvolutionInputSchema, EvidenceID: "e1", Edges: []NormalizedEdge{{EdgeIdentity: "x"}}})
	if err == nil || !strings.Contains(err.Error(), "evidence_id already refers to different evidence: e1") {
		t.Fatalf("conflict err = %v", err)
	}
	if _, err := store.Append("other", "e2", "t", false, "audit", payload); err != nil {
		t.Fatal(err)
	}
	records, err := store.IterAfter("default", 0)
	if err != nil || len(records) != 1 || records[0].Sequence != 1 {
		t.Fatalf("records = %+v err=%v", records, err)
	}
	if records, _ = store.IterAfter("default", 1); len(records) != 0 {
		t.Fatalf("cursor should skip: %+v", records)
	}
	scopes, err := store.ScopeIDs()
	if err != nil || len(scopes) != 2 || scopes[0] != "default" || scopes[1] != "other" {
		t.Fatalf("scopes = %v err=%v", scopes, err)
	}
	if _, err := os.Stat(filepath.Join(root, "evolution", "evidence.sqlite3")); err != nil {
		t.Fatalf("db file missing: %v", err)
	}
}

func TestRevisionStore_PublishReadImmutableAndErrors(t *testing.T) {
	root := t.TempDir()
	store := NewRevisionStore(root)
	if overlay, err := store.ReadOverlay("scope1"); err != nil || overlay != nil {
		t.Fatalf("empty overlay = %v err=%v", overlay, err)
	}
	snapshot, err := store.Publish("scope1", "static-v1", 2, map[string]*EdgeStats{
		"edge": {BindingStatus: "active_static", RuntimeWeight: 1.0, SuccessCount: 2},
	}, "2026-08-25T01:02:03+00:00", "ready", []string{"b", "a", "a", ""})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(snapshot.ObservationRevision, "observation-") || len(snapshot.ObservationRevision) != len("observation-")+20 {
		t.Fatalf("observation revision = %q", snapshot.ObservationRevision)
	}
	if !strings.HasPrefix(snapshot.MergedRevision, "merged-") || snapshot.HighWaterSequence != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.Overlay["schema_version"] != ObservationSchema {
		t.Fatalf("overlay schema = %v", snapshot.Overlay["schema_version"])
	}
	diagnostics, ok := snapshot.Overlay["diagnostics"].([]any)
	if !ok || len(diagnostics) != 2 || diagnostics[0] != "a" || diagnostics[1] != "b" {
		t.Fatalf("diagnostics = %#v", snapshot.Overlay["diagnostics"])
	}
	read, err := store.ReadSnapshot("scope1", "")
	if err != nil || read.ObservationRevision != snapshot.ObservationRevision {
		t.Fatalf("read = %+v err=%v", read, err)
	}
	pinned, err := store.ReadSnapshot("scope1", snapshot.MergedRevision)
	if err != nil || pinned.MergedRevision != snapshot.MergedRevision {
		t.Fatalf("pinned = %+v err=%v", pinned, err)
	}
	if _, err := store.ReadSnapshot("scope1", "merged-unknown"); err == nil || !strings.Contains(err.Error(), "Unknown Symphony merged revision") {
		t.Fatalf("unknown merged err = %v", err)
	}
	// immutable conflict: write different content to same revision path and publish same revision input
	scopeRoot := store.scopeRoot("scope1")
	overlayPath := filepath.Join(scopeRoot, "observations", snapshot.ObservationRevision, "overlay.json")
	raw, _ := os.ReadFile(overlayPath)
	var tampered map[string]any
	_ = json.Unmarshal(raw, &tampered)
	tampered["projection_status"] = "tampered"
	encoded, _ := json.Marshal(tampered)
	if err := os.WriteFile(overlayPath, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = store.Publish("scope1", "static-v1", 2, map[string]*EdgeStats{
		"edge": {BindingStatus: "active_static", RuntimeWeight: 1.0, SuccessCount: 2},
	}, "2026-08-25T01:02:03+00:00", "ready", []string{"b", "a"})
	if err == nil || !strings.Contains(err.Error(), "Immutable Symphony revision already exists with different content:") {
		t.Fatalf("immutable err = %v", err)
	}
	// same content different generated_at idempotent
	release, err := store.ProjectionLock("scope1")
	if err != nil {
		t.Fatal(err)
	}
	release()
}
