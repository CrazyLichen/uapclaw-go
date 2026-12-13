package tree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSkillsmpRootCategories表 预设类目快照（数量与键序）
func TestSkillsmpRootCategories表(t *testing.T) {
	if len(skillsmpRootCategories) != 12 {
		t.Fatalf("预设根类目数=%d 应为 12", len(skillsmpRootCategories))
	}
	wantFirst := "tools"
	if skillsmpRootCategories[0]["id"] != wantFirst {
		t.Fatalf("首类目=%v", skillsmpRootCategories[0]["id"])
	}
	wantLast := "blockchain"
	if skillsmpRootCategories[len(skillsmpRootCategories)-1]["id"] != wantLast {
		t.Fatalf("尾类目=%v", skillsmpRootCategories[len(skillsmpRootCategories)-1]["id"])
	}
}

// TestCidTerm 驼峰化与 N 前缀
func TestCidTerm(t *testing.T) {
	if got := cidTerm("web-apps", "Node"); got != "WebApps" {
		t.Fatalf("got %q", got)
	}
	if got := cidTerm("", "Node"); got != "Node" {
		t.Fatalf("got %q", got)
	}
	if got := cidTerm("123", "Node"); got != "N123" {
		t.Fatalf("数字开头应加 N 前缀, got %q", got)
	}
}

// TestPresetSlugTerm 与 schema slugTerm 的差异实现（无哈希回退）
func TestPresetSlugTerm(t *testing.T) {
	if got := presetSlugTerm("Web Apps!!", "node"); got != "web-apps" {
		t.Fatalf("got %q", got)
	}
	if got := presetSlugTerm("中文", "node"); got != "node" {
		t.Fatalf("无哈希回退分支应直接取 fallback, got %q", got)
	}
	if got := presetSlugTerm("9x", "node"); got != "n-9x" {
		t.Fatalf("got %q", got)
	}
}

// TestCompactLeafCidSeed displayName 两 token 直用 / 噪声剥离 / 尾 4 词截断
func TestCompactLeafCidSeed(t *testing.T) {
	if got := compactLeafCidSeed("w", "Data Analysis Pro", ""); got != "Data Analysis Pro" {
		t.Fatalf("两 token 以上应直用 displayName, got %q", got)
	}
	if got := compactLeafCidSeed("claude-code-template-skill-x", "", ""); got != "skill x" {
		// Python 语义：while len>2 循环弹出头部噪声至剩 2 个即停，skill x 为真实产物
		t.Fatalf("头部噪声剥离漂移, got %q", got)
	}
	if got := compactLeafCidSeed("a-b-c-d-e", "", ""); got != "b c d e" {
		t.Fatalf("尾 4 词截断漂移, got %q", got)
	}
	if got := compactLeafCidSeed("", "", ""); got != "Skill" {
		t.Fatalf("全空应取 Skill, got %q", got)
	}
}

// TestJoinCidParentCidOf 拼接与父段
func TestJoinCidParentCidOf(t *testing.T) {
	if joinCid("", "x") != "x" || joinCid("a", "b") != "a.b" {
		t.Fatal("joinCid 漂移")
	}
	if parentCidOf("a.b.c") != "a.b" || parentCidOf("a") != "" {
		t.Fatal("parentCidOf 漂移")
	}
	if lastSegment("a.b.c") != "c" || lastSegment("a") != "a" {
		t.Fatal("lastSegment 漂移")
	}
}

// TestUniqueChildCid 冲突 -2 起递增并占坑
func TestUniqueChildCid(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	used := map[string]bool{}
	first := w.uniqueChildCid("p", "s", used)
	if first != "p.s" {
		t.Fatalf("first=%q", first)
	}
	second := w.uniqueChildCid("p", "s", used)
	if second != "p.s-2" {
		t.Fatalf("second=%q", second)
	}
	third := w.uniqueChildCid("p", "s", used)
	if third != "p.s-3" {
		t.Fatalf("third=%q", third)
	}
}

// TestExtractKeywords 长度/停用词/去重/limit
func TestExtractKeywords(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	got := w.extractKeywords("The Data Analysis and the data-tool")
	if len(got) != 2 || got[0] != "data" || got[1] != "analysis" {
		t.Fatalf("got %v", got)
	}
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, strings.Repeat("t", 3+1)+strings.Repeat("x", i))
	}
	if len(w.extractKeywords(many...)) != 8 {
		t.Fatal("limit=8 未生效")
	}
}

// TestFlattenCapabilityTree root 判定/排序/leaf 产出
func TestFlattenCapabilityTree(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	treeDict := map[string]any{
		"id":   "root",
		"name": "Root",
		"children": []any{
			map[string]any{
				"id":          "dom-b",
				"name":        "域B",
				"description": "desc-b",
				"skills": []any{
					map[string]any{"id": "sk1", "name": "Skill One", "description": "d1"},
				},
			},
			map[string]any{
				"id":          "dom-a",
				"name":        "域A",
				"description": "desc-a",
			},
		},
	}
	nodes := w.FlattenCapabilityTree(treeDict)
	// 排序后 dom-a 先展开
	if nodes[0]["cid"] != "DomA" {
		t.Fatalf("排序漂移: %v", nodes[0]["cid"])
	}
	var branchCids, leafCids []string
	for _, n := range nodes {
		if n["type"] == "branch" {
			branchCids = append(branchCids, n["cid"].(string))
		} else {
			leafCids = append(leafCids, n["cid"].(string))
		}
	}
	if len(branchCids) != 2 || len(leafCids) != 1 {
		t.Fatalf("branch=%v leaf=%v", branchCids, leafCids)
	}
	if leafCids[0] != "dom-b.SkillOne" {
		t.Fatalf("leaf cid=%q", leafCids[0])
	}
}

// TestRenameLeafNodes 叶 cid 重命名不与 branch 冲突
func TestRenameLeafNodes(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	nodes := []map[string]any{
		{"cid": "root.br", "type": "branch"},
		{"cid": "root.br.cl", "type": "branch"},
		{"cid": "root.br.cl.1", "type": "leaf", "worker_id": "a-b-c"},
	}
	updated := w.RenameLeafNodes(nodes)
	branchSet := map[string]bool{}
	for _, n := range updated {
		if n["type"] == "branch" {
			branchSet[n["cid"].(string)] = true
		}
	}
	for _, n := range updated {
		if n["type"] == "leaf" {
			cid := n["cid"].(string)
			if branchSet[cid] {
				t.Fatalf("leaf cid=%q 与 branch 碰撞", cid)
			}
		}
	}
}

// TestBuildTreeSketch 非空树产出速览头
func TestBuildTreeSketch(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	if got := w.BuildTreeSketch(nil); got != "" {
		t.Fatalf("空树应空串, got %q", got)
	}
	nodes := []map[string]any{
		{"cid": "a", "type": "branch", "description": "D"},
		{"cid": "a.leaf", "type": "leaf", "worker_id": "w"},
	}
	sketch := w.BuildTreeSketch(nodes)
	for _, want := range []string{"Global Tree Sketch", "descendant_leaves=1", "a: D"} {
		if !strings.Contains(sketch, want) {
			t.Fatalf("sketch 缺 %q:\n%s", want, sketch)
		}
	}
}

// TestWriteYaml 输出文件与父目录创建
func TestWriteYaml(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sub", "tree.yaml")
	w := NewTreePresetWriter(&TreeBuilder{outputPath: out})
	if err := w.WriteYaml(map[string]any{"id": "root", "name": "R"}); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "id: root") {
		t.Fatalf("内容漂移: %s", data)
	}
}

// TestNodeToDict 条件落键
func TestNodeToDict(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	n := NewTreeNode("n", "N")
	n.SelectWhen = "s"
	n.Children = []*TreeNode{NewTreeNode("c", "C")}
	payload := w.nodeToDict(n)
	if payload["select_when"] != "s" {
		t.Fatal("select_when 漂移")
	}
	if children, ok := payload["children"].([]any); !ok || len(children) != 1 {
		t.Fatalf("children 漂移: %v", payload["children"])
	}
}

// TestRoutingTextForNode 三段拼接
func TestRoutingTextForNode(t *testing.T) {
	got := routingTextForNode(map[string]any{
		"description":      "D",
		"select_when":      "s",
		"dont_select_when": "d",
	})
	want := "D\nSelect when: s\nDon't select when: d"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestCountSkillsInDict 栈遍历计数
func TestCountSkillsInDict(t *testing.T) {
	treeDict := map[string]any{
		"skills": []any{map[string]any{}},
		"children": []any{
			map[string]any{"skills": []any{map[string]any{}, map[string]any{}}},
		},
	}
	if got := CountSkillsInDict(treeDict); got != 3 {
		t.Fatalf("got %d", got)
	}
}

// TestTreeToOrchestratorPreset 预设两键结构
func TestTreeToOrchestratorPreset(t *testing.T) {
	w := NewTreePresetWriter(&TreeBuilder{})
	treeDict := map[string]any{"id": "dom", "name": "D"}
	preset := w.TreeToOrchestratorPreset(treeDict)
	nodes, _ := preset["nodes"].([]map[string]any)
	if len(nodes) != 1 || nodes[0]["type"] != "branch" {
		t.Fatalf("preset nodes 漂移: %v", preset["nodes"])
	}
	if sketch, _ := preset["tree_sketch"].(string); sketch == "" {
		t.Fatal("tree_sketch 不应为空")
	}
}
