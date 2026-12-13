package workflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// TestIsDescendantCid 后代判定
func TestIsDescendantCid(t *testing.T) {
	if !IsDescendantCid("a.b.c", "a") || !IsDescendantCid("a.b", "a.b") == false {
		// 自身不算后代
	}
	if IsDescendantCid("a.b", "a.b") {
		t.Fatal("自身不应算后代")
	}
	if IsDescendantCid("", "a") || IsDescendantCid("a", "") {
		t.Fatal("空 cid 应 false")
	}
	if IsDescendantCid("ab.c", "a") {
		t.Fatal("前缀误判")
	}
}

// TestNormalizeLLMSubtreeGroups 白名单/去重/缺失回收
func TestNormalizeLLMSubtreeGroups(t *testing.T) {
	valid := map[string]bool{"w1": true, "w2": true, "w3": true}
	payload := map[string]any{"groups": []any{
		map[string]any{"id": "g1", "name": "G1", "description": "d", "skill_ids": []any{"w1", "w2", "w1"}},
		map[string]any{"id": "g2", "skill_ids": []any{"unknown"}},
	}}
	groups := NormalizeLLMSubtreeGroups(payload, valid)
	if len(groups) != 1 {
		t.Fatalf("组数=%d", len(groups))
	}
	ids, _ := groups[0]["skill_ids"].([]string)
	// 缺失 w3 并入最大组（唯一组即最大组）
	if len(ids) != 3 || ids[0] != "w1" || ids[1] != "w2" || ids[2] != "w3" {
		t.Fatalf("成员/回收漂移: %v", ids)
	}
	// 非法 payload
	if NormalizeLLMSubtreeGroups(map[string]any{}, valid) != nil {
		t.Fatal("非法应 nil")
	}
	// 全无效组 + 缺失 → nil
	if NormalizeLLMSubtreeGroups(map[string]any{"groups": []any{
		map[string]any{"skill_ids": []any{"zzz"}}}}, valid) != nil {
		t.Fatal("全无效应 nil")
	}
}

// TestBuildSubtreeFromLLMGroups 重挂与叶 cid 重分配
func TestBuildSubtreeFromLLMGroups(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "root", "type": "branch"},
		{"cid": "root.g1", "type": "branch", "description": "old"},
		{"cid": "root.g1.w1", "type": "leaf", "worker_id": "w1", "description": "d1"},
		{"cid": "root.g1.w2", "type": "leaf", "worker_id": "w2", "description": "d2"},
		{"cid": "outside.w3", "type": "leaf", "worker_id": "w3", "description": "d3"},
	}
	leaves := []map[string]any{
		{"worker_id": "w1", "cid": "root.g1.w1", "description": "d1"},
		{"worker_id": "w2", "cid": "root.g1.w2", "description": "d2"},
	}
	groups := []map[string]any{
		{"id": "newgrp", "name": "New Group", "description": "nd", "skill_ids": []string{"w1", "w2"}},
	}
	records := map[string]build.CatalogRecord{
		"w1": {WorkerID: "w1", Description: "record desc"},
	}
	out := BuildSubtreeFromLLMGroups(nodes, "root", leaves, groups, records, 5)
	cids := map[string]map[string]any{}
	for _, n := range out {
		cids[pyStr(n["cid"])] = n
	}
	// 根与外部保留
	if cids["root"] == nil || cids["outside.w3"] == nil {
		t.Fatalf("保留漂移: %v", cids)
	}
	// 旧子树被替换
	if cids["root.g1"] != nil {
		t.Fatal("旧分支应被移除")
	}
	// 新分支 newgrp + 重挂叶
	var branchCid string
	for cid, n := range cids {
		if pyStr(n["type"]) == "branch" && cid != "root" {
			branchCid = cid
		}
	}
	if !strings.Contains(branchCid, "newgrp") {
		t.Fatalf("新分支漂移: %v", branchCid)
	}
	// 叶 cid 归于新分支下
	countLeaf := 0
	for cid := range cids {
		if strings.HasPrefix(cid, branchCid+".") {
			countLeaf++
		}
	}
	if countLeaf != 2 {
		t.Fatalf("重挂叶数=%d", countLeaf)
	}
	// 记录描述覆写
	for cid, n := range cids {
		if strings.HasPrefix(cid, branchCid+".") && pyStr(n["worker_id"]) == "w1" {
			if n["description"] != "record desc" {
				t.Fatalf("记录描述漂移: %v", n["description"])
			}
		}
	}
	// cid 排序
	prev := ""
	for _, n := range out {
		cid := pyStr(n["cid"])
		if prev != "" && cid < prev {
			t.Fatal("排序漂移")
		}
		prev = cid
	}
}

// TestExtractJSONObject 直解与切片
func TestExtractJSONObject(t *testing.T) {
	if ExtractJSONObject(`{"a":1}`)["a"] == nil {
		t.Fatal("直解漂移")
	}
	if ExtractJSONObject("noise {\"b\": 2} tail")["b"] == nil {
		t.Fatal("切片漂移")
	}
	if ExtractJSONObject("no json") == nil {
		t.Fatal("应空 dict 非 nil")
	}
	if ExtractJSONObject("{broken") == nil {
		t.Fatal("坏 JSON 应空 dict")
	}
}

// TestIncrementalSubtreeRebuilderFullChain LLM 全链
func TestIncrementalSubtreeRebuilderFullChain(t *testing.T) {
	server := httptestServerFor(func(prompt string) map[string]any {
		return map[string]any{"groups": []any{
			map[string]any{"id": "grp-a", "name": "Group A", "description": "da",
				"skill_ids": []any{"w1", "w2"}},
			map[string]any{"id": "grp-b", "skill_ids": []any{"w3"}},
		}}
	})
	defer server.Close()
	config := &ResolvedBuildConfig{LLMModel: "m", TreeLLMAPIKey: "k", TreeLLMBaseURL: server.srv.URL,
		TreeMaxDepth: 4}
	r := NewIncrementalSubtreeRebuilder(config)
	nodes := []map[string]any{
		{"cid": "root", "type": "branch"},
		{"cid": "root.g1", "type": "branch", "description": "old"},
		{"worker_id": "w1", "cid": "root.g1.w1", "type": "leaf", "description": "d1"},
		{"worker_id": "w2", "cid": "root.g1.w2", "type": "leaf", "description": "d2"},
		{"worker_id": "w3", "cid": "root.g1.w3", "type": "leaf", "description": "d3"},
	}
	records := map[string]build.CatalogRecord{
		"w1": {WorkerID: "w1", Name: "W1", Description: "rd1"},
		"w2": {WorkerID: "w2", Name: "W2", Description: "rd2"},
		"w3": {WorkerID: "w3", Name: "W3", Description: "rd3"},
	}
	out := r.Rebuild(nodes, "root.g1", records, 2)
	if out == nil {
		t.Fatal("重建应成功")
	}
	foundGroups := 0
	for _, n := range out {
		if pyStr(n["type"]) == "branch" && strings.HasPrefix(pyStr(n["cid"]), "root.g1.") {
			foundGroups++
		}
	}
	if foundGroups < 2 {
		t.Fatalf("重建组数=%d", foundGroups)
	}
	// 无模型 → nil
	r2 := NewIncrementalSubtreeRebuilder(&ResolvedBuildConfig{})
	if r2.Rebuild(nodes, "root.g1", records, 2) != nil {
		t.Fatal("无模型应 nil")
	}
	// 无根 → nil
	if r.Rebuild(nodes, "missing", records, 2) != nil {
		t.Fatal("无根应 nil")
	}
}

// TestCidDepth 层级
func TestCidDepth(t *testing.T) {
	if cidDepth("a.b.c") != 3 || cidDepth("") != 0 {
		t.Fatal("层级漂移")
	}
}

// TestSubtreeRebuildHTML 产物侧写
func TestSubtreeRebuildHTML(t *testing.T) {
	// WriteIndexOutputs HTML 开关走 GenerateHTML
	tmp := t.TempDir()
	nodes := []map[string]any{{"cid": "Skills", "type": "branch", "description": "root"}}
	records := []build.CatalogRecord{}
	enriched, err := WriteIndexOutputs(tmp, []string{}, nodes, records, "incremental", "skill", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(enriched) != 1 {
		t.Fatal("增补节点漂移")
	}
	if _, err := os.Stat(filepath.Join(tmp, build.TreeHTMLFilename)); err != nil {
		t.Fatal("HTML 应生成")
	}
}
