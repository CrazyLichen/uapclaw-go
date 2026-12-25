package personal_context

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDbgSelection(t *testing.T) {
	raw, err := os.ReadFile("/tmp/dbg_cursor.json")
	if err != nil {
		t.Skip(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	cursor, _ := envelope["cursor"].(map[string]any)
	// 与游标收据同 stable_id/revision 的候选（应被过滤）
	candidates := []map[string]any{
		{
			"relative_path": "note-a.md",
			"path":          "/tmp/TestFetchLocalFilesSuite1038502230/002/note-a.md",
			"mtime_ns":      int64(1798218437755170000),
			"size":          int64(28),
			"extension":     ".md",
			"stable_id":     "/tmp/TestFetchLocalFilesSuite1038502230/002/note-a.md",
			"revision_id":   "2c2bbeebda84412e48df37732b067ed51ce9bd9aa0cf721848afc817224294ae",
			"candidate_time": "2026-12-25T17:27:17.755170Z",
			"resource_lane": "file",
			"locator":       "/tmp/TestFetchLocalFilesSuite1038502230/002/note-a.md",
			"root_dir":      "/tmp/TestFetchLocalFilesSuite1038502230/002",
		},
	}
	selected, err := SelectLatestCandidates(candidates, cursor, 100, false)
	t.Logf("selected=%d err=%v", len(selected), err)
}
