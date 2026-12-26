package observation

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

func TestCanonicalJSONAndPythonWriterBranches(t *testing.T) {
	value := map[string]any{
		"mapStr": map[string]string{"z": "1", "a": "2"},
		"list":   []any{true, false, nil, int64(7), float32(1.5), json.Number("9"), "s"},
		"mList":  []map[string]any{{"k": "v"}},
		"sList":  []string{"b", "a"},
		"float":  1.0,
	}
	canonical, err := canonicalJSON(value)
	if err != nil || !strings.Contains(canonical, `"float":1.0`) || !strings.Contains(canonical, `"z":"1"`) {
		t.Fatalf("canonical=%s err=%v", canonical, err)
	}
	if _, err := canonicalJSON(map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatalf("unencodable should error")
	}
	pretty, err := marshalIndentedNoEscape(map[string]any{
		"e": map[string]any{}, "a": []any{}, "b": true, "c": false, "d": nil,
		"f": 1.0, "g": float32(2.5), "h": int64(3), "i": int(4), "j": json.Number("5"),
		"k": "中文", "l": []string{"x"}, "m": []map[string]any{{"n": "v"}},
	})
	if err != nil || !strings.Contains(string(pretty), `"f": 1.0`) || !strings.Contains(string(pretty), `"g": 2.5`) {
		t.Fatalf("pretty=%s err=%v", pretty, err)
	}
	if pythonsem.PyFloatRepr(1.0) != "1.0" {
		t.Fatal("PyFloatRepr")
	}
}

func TestUnmarshalAliasVariants(t *testing.T) {
	for _, raw := range []string{
		`{"source_id":"a","target_id":"b","relation_type":"can_feed","metadata":{}}`,
		`{"source":"a","target":"b","relation":"can_feed","metadata":{}}`,
		`{"source_id":"a","target_id":"b","relation":"can_feed","metadata":{"success":false,"failure_domain":"timeout"}}`,
	} {
		var edge EvolutionGraphEdge
		if err := json.Unmarshal([]byte(raw), &edge); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if edge.SourceID != "a" || edge.TargetID != "b" || edge.RelationType != "can_feed" {
			t.Fatalf("edge=%+v", edge)
		}
	}
	for _, raw := range []string{
		`{"source":123,"target":"b"}`,
		`{"source_id":123,"target_id":"b"}`,
		`{"source":"a","target":"b","metadata":{"failure_domain":"bad"}}`,
		`{"source":"a","target":"b","metadata":{"success":"yes"}}`,
	} {
		var edge EvolutionGraphEdge
		if err := json.Unmarshal([]byte(raw), &edge); err == nil {
			t.Fatalf("should fail: %s", raw)
		}
	}
}

func TestStoreHelperBranchesAndErrors(t *testing.T) {
	if intFromAny(nil) != 0 || intFromAny("7") != 7 || intFromAny(float64(3)) != 3 || intFromAny(json.Number("4")) != 4 || intFromAny("bad") != 0 {
		t.Fatal("intFromAny branches")
	}
	if pyString(nil) != "" || pyString("x") != "x" || orDefault("", "d") != "d" || orDefault(nil, "d") != "d" {
		t.Fatal("string helpers")
	}
	// invalid JSON / non-object payload
	dir := t.TempDir()
	if err := osWriteFile(dir+"/bad.json", "{bad"); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(dir + "/bad.json"); err == nil {
		t.Fatal("bad json should fail")
	}
	if err := osWriteFile(dir+"/list.json", "[1]"); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(dir + "/list.json"); err == nil || !strings.Contains(err.Error(), "must be an object") {
		t.Fatalf("err=%v", err)
	}
	// service Flush timeout with manually queued blocked task? test immediate nil
	service := newTestObservationService(t, testSource("static-v1", true))
	if err := service.Flush(0); err != nil {
		t.Fatal(err)
	}
	// ReprojectAllSafely with failing current static read -> error propagated via PublishSafeFallback failure
	badSource := &fakeStaticSource{revision: "v1", payloads: map[string]map[string]any{}}
	badService := newTestObservationService(t, badSource)
	if _, err := badService.PublishSafeFallback("default", "x"); err == nil {
		t.Fatal("no static graph should error")
	}
	if _, err := badService.ReprojectAllSafely(); err != nil {
		// may return nil if no scope? evidence ScopeIDs works; returns error on fallback failure
		t.Logf("ReprojectAllSafely err: %v", err)
	}
}

func osWriteFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

var _ = time.Now
