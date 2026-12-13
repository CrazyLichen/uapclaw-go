package tree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGenerateHTML 递归形态产物与统计
func TestGenerateHTML(t *testing.T) {
	tree := map[string]any{
		"name":        "Root",
		"id":          "root",
		"description": "root desc",
		"type":        "root",
		"children": []any{
			map[string]any{
				"name": "Media", "id": "media", "type": "category",
				"children": []any{
					map[string]any{"name": "S1", "id": "s1", "type": "skill", "description": "d",
						"worker_id": "s1", "author": "a", "stars": 3, "github_url": "u"},
				},
			},
		},
	}
	out := filepath.Join(t.TempDir(), "sub", "tree.html")
	if err := GenerateHTML(tree, out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(raw)
	if !strings.Contains(htmlText, "<h1>Root</h1>") {
		t.Fatal("标题缺失")
	}
	if !strings.Contains(htmlText, "author: a") || !strings.Contains(htmlText, "stars: 3") {
		t.Fatal("技能 meta 缺失")
	}
	if !strings.Contains(htmlText, `class="stat"><strong>1</strong><span>Skills`) {
		t.Fatal("统计缺失")
	}
	// raw JSON 段
	if !strings.Contains(htmlText, `class="raw"`) {
		t.Fatal("raw 段缺失")
	}
}

// TestNormalizeTreeLegacy legacy domains 形态
func TestNormalizeTreeLegacy(t *testing.T) {
	tree := map[string]any{
		"domains": map[string]any{
			"d1": map[string]any{
				"name": "Domain",
				"types": map[string]any{
					"t1": map[string]any{"name": "Type", "skills": []any{
						map[string]any{"id": "s1", "name": "S1"},
					}},
				},
			},
		},
	}
	root := normalizeTreeForHTML(tree)
	if root["type"] != "root" {
		t.Fatal("root 形态漂移")
	}
	stats := treeStatsForHTML(root)
	if stats["skills"] != 1 || stats["categories"] != 2 || stats["depth"] != 4 { // Python 同构：叶技能在 depth=4
		t.Fatalf("统计漂移: %v", stats)
	}
}

// TestIsLeafSkillNode 叶判定双形态
func TestIsLeafSkillNode(t *testing.T) {
	if !isLeafSkillNode(map[string]any{"type": "leaf"}) {
		t.Fatal("type=leaf 应命中")
	}
	if !isLeafSkillNode(map[string]any{"worker_id": "w"}) {
		t.Fatal("worker_id 无子应命中")
	}
	if isLeafSkillNode(map[string]any{"children": []any{map[string]any{}}}) {
		t.Fatal("有子不应命中")
	}
}
