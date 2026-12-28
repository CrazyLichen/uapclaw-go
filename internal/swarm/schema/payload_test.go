package schema

import (
	"encoding/json"
	"testing"
)

// TestExtractMapSliceFromPayload 覆盖 canonical 形态、JSON 边界形态与非法形态。
func TestExtractMapSliceFromPayload(t *testing.T) {
	canonical := []map[string]any{{"id": "1"}, {"id": "2"}}
	raw := json.RawMessage(`[{"id":"9"}]`)

	tests := []struct {
		name    string
		payload map[string]any
		wantLen int
		wantOK  bool
		wantID  string
	}{
		{name: "键缺失", payload: map[string]any{}, wantLen: 0, wantOK: true},
		{name: "值为nil", payload: map[string]any{"todos": nil}, wantLen: 0, wantOK: true},
		{name: "规范map切片", payload: map[string]any{"todos": canonical}, wantLen: 2, wantOK: true, wantID: "1"},
		{name: "JSON反序列化any切片", payload: map[string]any{"todos": []any{map[string]any{"id": "1"}}}, wantLen: 1, wantOK: true, wantID: "1"},
		{name: "RawMessage", payload: map[string]any{"todos": raw}, wantLen: 1, wantOK: true, wantID: "9"},
		{name: "RawMessage非法", payload: map[string]any{"todos": json.RawMessage(`{"id":1}`)}, wantLen: 0, wantOK: false},
		{name: "any切片含非map", payload: map[string]any{"todos": []any{"x"}}, wantLen: 0, wantOK: false},
		{name: "字符串非法", payload: map[string]any{"todos": "not-a-list"}, wantLen: 0, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ExtractMapSliceFromPayload(tt.payload, "todos")
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if len(got) != tt.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tt.wantLen)
			}
			if tt.wantID != "" && got[0]["id"] != tt.wantID {
				t.Fatalf("got[0][id] = %v, want %v", got[0]["id"], tt.wantID)
			}
		})
	}
}
