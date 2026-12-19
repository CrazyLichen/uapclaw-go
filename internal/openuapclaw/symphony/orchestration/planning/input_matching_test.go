package planning

import (
	"testing"
)

func TestMissingInputs_Required过滤(t *testing.T) {
	skill := map[string]any{"inputs": []any{
		map[string]any{"name": "r1", "type": "text", "required": true},
		map[string]any{"name": "opt", "type": "text", "required": false},
	}}
	got := MissingInputs(skill, nil)
	if len(got) != 1 || got[0]["name"] != "r1" {
		t.Fatalf("missing = %v", got)
	}
}

func TestArtifactMatches_Unknown互通(t *testing.T) {
	avail := map[[2]string]bool{{"report", "text"}: true}
	if !ArtifactMatches([2]string{"report", "unknown"}, avail) {
		t.Fatal("unknown type 应互通")
	}
	if !ArtifactMatches([2]string{"report", "unknown"}, map[[2]string]bool{{"report", "unknown"}: true}) {
		t.Fatal("精确命中应通过")
	}
	if ArtifactMatches([2]string{"other", "text"}, avail) {
		t.Fatal("不同名不应命中")
	}
}

func TestOutputKeys_空名剔除(t *testing.T) {
	got := OutputKeys(map[string]any{"outputs": []any{
		map[string]any{"name": "report", "type": "text"},
		map[string]any{"type": "text"},
		map[string]any{"name": "doc"},
	}})
	if len(got) != 2 {
		t.Fatalf("OutputKeys = %v", got)
	}
	if _, ok := got[[2]string{"report", "text"}]; !ok {
		t.Fatalf("缺 report: %v", got)
	}
	if _, ok := got[[2]string{"doc", "unknown"}]; !ok {
		t.Fatalf("缺 type 默认 unknown: %v", got)
	}
}
