package symphony

import (
	"os"
	"path/filepath"
	"testing"
)

func writePackPageFixture(t *testing.T, packDir string) {
	t.Helper()
	body := "---\nname: demo-pack\nkind: skillpack\ndescription: Demo pack\nskills:\n  - skill-a\n  - skill-b\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\n1. run skill-a\n## Failure handling\nx\n## Final output\nx\n"
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWebGraphPayload_PackNodesAndMemberFallback(t *testing.T) {
	root := t.TempDir()
	skillsRoot := filepath.Join(root, "skills")
	writePackPageFixture(t, filepath.Join(skillsRoot, "demo-pack"))
	artifact := map[string]any{
		"capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "diagnostics": []any{}, "config": map[string]any{},
	}
	payload := WebGraphPayload(artifact, filepath.Join(root, "graph"), 0.5, nil, skillsRoot)
	graph := payload["graph"].(map[string]any)
	packNodes := graph["pack_nodes"].([]map[string]any)
	packEdges := graph["pack_edges"].([]map[string]any)
	if len(packNodes) != 1 || packNodes[0]["id"] != "pack:demo-pack" || packNodes[0]["type"] != "skill_pack" {
		t.Fatalf("packNodes=%+v", packNodes)
	}
	if len(packEdges) != 2 || packEdges[0]["type"] != "contains" || packEdges[0]["confidence"] != 1.0 {
		t.Fatalf("packEdges=%+v", packEdges)
	}
	nodes := graph["nodes"].([]map[string]any)
	foundA, foundB := false, false
	for _, n := range nodes {
		if n["id"] == "skill:skill-a" {
			foundA = true
		}
		if n["id"] == "skill:skill-b" {
			foundB = true
		}
	}
	if !foundA || !foundB {
		t.Fatalf("应补成员节点: %+v", nodes)
	}
	props := packNodes[0]["properties"].(map[string]any)
	if props["execution_narrative"] == "" || props["description"] != "Demo pack" || props["task_description"] != "Demo pack" {
		t.Fatalf("props=%+v", props)
	}
}

func TestWebGraphPayload_DefaultSkillsRootAndExistingMemberNode(t *testing.T) {
	root := t.TempDir()
	skillsRoot := filepath.Join(root, "skills")
	writePackPageFixture(t, filepath.Join(skillsRoot, "demo-pack"))
	// 主图已有 skill-a 能力/节点，不应再补成员节点
	artifact := map[string]any{
		"capabilities": []any{map[string]any{"id": "skill-a", "name": "skill-a", "type": "skill"}},
		"nodes":        []any{map[string]any{"id": "skill:skill-a", "type": "skill"}},
		"edges":        []any{}, "diagnostics": []any{}, "config": map[string]any{},
	}
	// graphDir = root/graph => parent.parent=root? root/graph parent=root, parent=..., so use nested root/x/graph -> parent.parent=root
	graphDir := filepath.Join(root, "workspace", "graph")
	defaultSkills := filepath.Join(root, "workspace", "skills")
	writePackPageFixture(t, filepath.Join(defaultSkills, "demo-pack"))
	payload := WebGraphPayload(artifact, graphDir, 0.5, nil, "")
	graph := payload["graph"].(map[string]any)
	if len(graph["pack_nodes"].([]map[string]any)) != 1 {
		t.Fatalf("默认 skillsRoot 推导失败: %+v", graph)
	}
	nodes := graph["nodes"].([]map[string]any)
	countA := 0
	for _, n := range nodes {
		if n["id"] == "skill:skill-a" {
			countA++
		}
	}
	if countA != 1 {
		t.Fatalf("已有成员节点不应重复补: %+v", nodes)
	}
	// 禁用能力时 pack 仍按 Python 逻辑包含成员 edges（成员在主图被 disabled 时 webNodeRefs 无条目→补节点）
	payload2 := WebGraphPayload(artifact, filepath.Join(root, "workspace", "graph"), 0.5, []string{"skill-a"}, "")
	graph2 := payload2["graph"].(map[string]any)
	if len(graph2["pack_edges"].([]map[string]any)) != 2 {
		t.Fatalf("disabled 场景 pack_edges=%+v", graph2["pack_edges"])
	}
}
