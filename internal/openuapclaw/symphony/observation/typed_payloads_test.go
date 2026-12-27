package observation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTypedOverlayBoundaryAndReaderErrors(t *testing.T) {
	overlay := &ObservationOverlay{
		SchemaVersion:       ObservationSchema,
		GraphScopeID:        "default",
		StaticRevision:      "static-v1",
		HighWaterSequence:   3,
		ProjectionStatus:    "ready",
		Diagnostics:         []string{"d1", "d2"},
		ObservationRevision: "observation-x",
		GeneratedAt:         "2026-08-25T01:02:03+00:00",
		Edges: map[string]*EdgeStats{
			"nil-edge": nil,
			"edge-a": {
				IdentitySchema:            PointEdgeIdentitySchema,
				EdgeIdentity:              "edge-a",
				SuccessCount:              2,
				SuccessSessionHashes:      []string{"s1"},
				SuccessSessionsByRevision: map[string][]string{"static-v1": {"s1"}},
				TaskClusterIDs:            []string{"c1"},
			},
		},
	}
	boundary := overlay.toMap()
	edges, ok := boundary["edges"].(map[string]any)
	if !ok {
		t.Fatalf("edges type = %T", boundary["edges"])
	}
	stats, ok := edges["edge-a"].(map[string]any)
	if !ok || stats["success_count"] != 2 {
		t.Fatalf("stats = %#v", edges["edge-a"])
	}
	if _, ok := stats["success_sessions_by_revision"].(map[string]any); !ok {
		t.Fatalf("sessions type = %T", stats["success_sessions_by_revision"])
	}
	if len(edges) != 1 {
		t.Fatalf("nil edge should be omitted: %#v", edges)
	}
	if diagnostics, ok := boundary["diagnostics"].([]any); !ok || len(diagnostics) != 2 {
		t.Fatalf("diagnostics = %#v", boundary["diagnostics"])
	}
	values := []string{"b"}
	appendUniqueValue(&values, "")
	appendUniqueValue(&values, "b")
	appendUniqueValue(&values, "a")
	if strings.Join(values, ",") != "a,b" {
		t.Fatalf("values = %v", values)
	}
	// invalid observation overlay / revision pointer inputs
	dir := t.TempDir()
	overlayPath := filepath.Join(dir, "overlay.json")
	for _, content := range []string{"[]", "null", "{bad"} {
		if err := os.WriteFile(overlayPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readObservationOverlay(overlayPath); err == nil {
			t.Fatalf("overlay %q should fail", content)
		}
	}
	if _, err := readObservationOverlay(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing overlay should fail")
	}
	if _, err := marshalIndentedNoEscape(map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("unencodable pretty payload should fail")
	}
	if err := os.WriteFile(overlayPath, []byte(`{"edges":null}`), 0o644); err != nil {
		t.Fatal(err)
	}
	parsed, err := readObservationOverlay(overlayPath)
	if err != nil || parsed.Edges == nil || parsed.Diagnostics == nil {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	pointerPath := filepath.Join(dir, "pointer.json")
	if err := os.WriteFile(pointerPath, []byte("[1]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readRevisionPointer(pointerPath); err == nil {
		t.Fatal("non-object pointer should fail")
	}
	if err := os.WriteFile(pointerPath, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readRevisionPointer(pointerPath); err == nil {
		t.Fatal("bad pointer should fail")
	}
}

func TestRevisionStore_CorruptOverlayAndManifestErrors(t *testing.T) {
	root := t.TempDir()
	store := NewRevisionStore(root)
	snapshot, err := store.Publish("scope", "static-v1", 0, map[string]*EdgeStats{}, "2026-08-25T01:02:03+00:00", "ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	scopeRoot := store.scopeRoot("scope")
	overlayPath := filepath.Join(scopeRoot, "observations", snapshot.ObservationRevision, "overlay.json")
	if err := os.WriteFile(overlayPath, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadOverlay("scope"); err == nil {
		t.Fatal("corrupt overlay ReadOverlay should fail")
	}
	if _, err := store.ReadSnapshot("scope", ""); err == nil {
		t.Fatal("corrupt overlay ReadSnapshot should fail")
	}
	if _, err := store.ReadSnapshot("scope", snapshot.MergedRevision); err == nil {
		t.Fatal("corrupt overlay pinned snapshot should fail")
	}
	manifestPath := filepath.Join(scopeRoot, "merged", snapshot.MergedRevision, "manifest.json")
	if err := os.WriteFile(manifestPath, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadSnapshot("scope", snapshot.MergedRevision); err == nil {
		t.Fatal("corrupt manifest should fail")
	}
}

func TestNormalizeJSONValueStructTags(t *testing.T) {
	ptr := "yes"
	type sample struct {
		Name string   `json:"name"`
		Skip string   `json:"skip,omitempty"`
		Dash string   `json:"-"`
		Ptr  *string  `json:"ptr"`
		Nums []int    `json:"nums"`
		Nil  []string `json:"nil"`
	}
	canonical, err := canonicalJSON(sample{Name: "中文", Skip: "", Dash: "x", Ptr: &ptr, Nums: []int{2, 1}, Nil: nil})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name":"中文","nil":[],"nums":[2,1],"ptr":"yes"}`
	if canonical != want {
		t.Fatalf("canonical = %s want %s", canonical, want)
	}
}
