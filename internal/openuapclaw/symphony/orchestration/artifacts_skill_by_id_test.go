package orchestration

import (
	"reflect"
	"testing"
)

func TestGraphArtifacts_SkillByID(t *testing.T) {
	a := &GraphArtifacts{Skills: []map[string]any{
		{"id": "a", "name": "A"},
		{"id": "b", "name": "B"},
		{"name": "ghost"}, // 空 id 剔除（Python `{item["id"]: item for item in self.skills if item.get("id")}`）
	}}
	got := a.SkillByID()
	if len(got) != 2 || got["a"]["name"] != "A" || got["b"]["name"] != "B" {
		t.Fatalf("SkillByID = %v", got)
	}
	if _, ok := got[""]; ok {
		t.Fatal("空 id 不应入表")
	}
	if !reflect.DeepEqual(got["a"], a.Skills[0]) {
		t.Fatal("条目应为原 map 引用")
	}
}
