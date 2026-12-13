package tree

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// oneShotValidateSample 合法样例应答（目录树 + JSON 分配）。
const oneShotValidateSample = "```text\nskills/\n└── media/\n```\n```json\n" +
	`{"skills/media": ["s1", "s2"], "skills/docs": ["s3"]}` + "\n```"

// TestOneShotValidateResponse 路径/kebab/覆盖全链
func TestOneShotValidateResponse(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	b.config = NewDynamicTreeConfig()
	osh := &OneShotSkillTreeBuilder{
		client:        b.state.Client,
		clientBaseURL: b.baseURL,
		model:         "m",
		config:        NewOneShotTreeBuildConfig(),
	}
	skills := []OneShotSkill{
		NewOneShotSkill("s1", "d1", "", ""),
		NewOneShotSkill("s2", "", "", ""),
		NewOneShotSkill("s3", "d3", "", ""),
	}
	leaves, diagnostics, err := osh.validateResponse(oneShotValidateSample, skills, false)
	if err != nil {
		t.Fatalf("校验失败: %v", err)
	}
	if len(leaves) != 2 {
		t.Fatalf("叶数=%d", len(leaves))
	}
	if leaves[0].Path[0] != "docs" || len(leaves[0].Skills) != 1 {
		t.Fatalf("排序/成员漂移: %+v", leaves[0])
	}
	if leaves[1].Summary != "Skills related to media." {
		t.Fatalf("摘要漂移: %s", leaves[1].Summary)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("诊断漂移: %v", diagnostics)
	}

	// 缺失且不允许 → 校验失败（未知名诊断）
	_, _, err = osh.validateResponse(`{"skills/media": ["s1"]}`, skills, false)
	if err == nil || !strings.Contains(err.Error(), "model omitted") {
		t.Fatalf("缺失应报错: %v", err)
	}
	// 非法 kebab
	_, _, err = osh.validateResponse(`{"skills/Bad_Dir": ["s1","s2","s3"]}`, skills, true)
	if err == nil || !strings.Contains(err.Error(), "non-kebab-case") {
		t.Fatalf("kebab 应报错: %v", err)
	}
	// 禁词类目
	_, _, err = osh.validateResponse(`{"skills/mcp-tools": ["s1","s2","s3"]}`, skills, true)
	if err == nil || !strings.Contains(err.Error(), "forbidden mechanism-based") {
		t.Fatalf("禁词应报错: %v", err)
	}
	// 叶含子目录冲突
	_, _, err = osh.validateResponse(`{"skills/a": ["s1"], "skills/a/b": ["s2","s3"]}`, skills, true)
	if err == nil || !strings.Contains(err.Error(), "child directories") {
		t.Fatalf("前缀冲突应报错: %v", err)
	}
}

// TestOneShotCompileTree 编译确定性
func TestOneShotCompileTree(t *testing.T) {
	skills := []OneShotSkill{
		NewOneShotSkill("s1", "desc1", "worker-1", "/p1"),
		NewOneShotSkill("s2", "desc2", "worker-2", ""),
		NewOneShotSkill("s3", "desc3", "", ""),
	}
	leaves := []OneShotLeaf{
		{Path: []string{"media"}, Summary: "", Skills: []string{"s1"}},
		{Path: []string{"docs"}, Summary: "Skills related to docs.", Skills: []string{"s2", "s3"}},
	}
	preset := compileOneShotTree(leaves, skills)
	nodes, _ := preset["nodes"].([]map[string]any)
	if len(nodes) != 5 { // docs(branch)+2 leaf + media(branch)+1 leaf
		t.Fatalf("节点数=%d", len(nodes))
	}
	// worker/skill cid 唯一
	cids := map[string]bool{}
	for _, n := range nodes {
		cid, _ := n["cid"].(string)
		if cids[cid] {
			t.Fatalf("cid 重复: %s", cid)
		}
		cids[cid] = true
	}
	// skill_path 条件透传
	var leafWithPaths []map[string]any
	for _, n := range nodes {
		if n["type"] == "leaf" {
			leafWithPaths = append(leafWithPaths, n)
		}
	}
	if len(leafWithPaths) != 3 {
		t.Fatalf("叶数=%d", len(leafWithPaths))
	}
	foundPath := false
	for _, n := range leafWithPaths {
		if _, ok := n["skill_path"]; ok {
			foundPath = true
		}
	}
	if !foundPath {
		t.Fatal("skill_path 应透传")
	}
}

// TestOneShotBuildWithRepair 覆盖修复链全流程
func TestOneShotBuildWithRepair(t *testing.T) {
	calls := 0
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var user string
		for _, m := range req.Messages {
			if m.Role == "user" {
				user = m.Content
			}
		}
		if strings.Contains(user, "s3") && calls == 1 {
			// 首轮漏掉 s3 → 触发修复
			makeJSONResponse(w, map[string]any{"skills/media": []string{"s1", "s2"}})
			return
		}
		makeJSONResponse(w, map[string]any{"skills/docs": []string{"s3"}})
	})
	defer closeSrv()
	cfg := NewOneShotTreeBuildConfig()
	osh, err := NewOneShotSkillTreeBuilder(b.state.Client, b.baseURL, "test-model", cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, err := osh.Build([]OneShotSkill{
		NewOneShotSkill("s1", "d", "", ""), NewOneShotSkill("s2", "", "", ""),
		NewOneShotSkill("s3", "d", "", ""),
	})
	if err != nil {
		t.Fatalf("建树失败: %v", err)
	}
	if result.LLMCalls != 2 {
		t.Fatalf("调用数=%d", result.LLMCalls)
	}
	foundRepair := false
	for _, d := range result.Diagnostics {
		if strings.Contains(d, "repaired 1 missing") {
			foundRepair = true
		}
	}
	if !foundRepair {
		t.Fatalf("修复诊断缺失: %v", result.Diagnostics)
	}
	nodes, _ := result.TreePreset["nodes"].([]map[string]any)
	if len(nodes) < 3 {
		t.Fatalf("节点数=%d", len(nodes))
	}
}

// TestOneShotNormalizeSkills 查重排序
func TestOneShotNormalizeSkills(t *testing.T) {
	_, err := normalizeOneShotSkills([]OneShotSkill{{Name: "A"}, {Name: "a"}})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("查重漂移: %v", err)
	}
	out, err := normalizeOneShotSkills([]OneShotSkill{{Name: "B"}, {Name: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Name != "a" {
		t.Fatalf("排序漂移: %v", out)
	}
}

// TestOneShotLiteralFormat 字面花括号模板
func TestOneShotLiteralFormat(t *testing.T) {
	out := pyLiteralFormat("count={n} json={{\"k\": \"v\"}}", map[string]string{"n": "3"})
	if out != "count=3 json={\"k\": \"v\"}" {
		t.Fatalf("字面花括号漂移: %s", out)
	}
}

// TestOneShotConfigValidate 限额校验
func TestOneShotConfigValidate(t *testing.T) {
	if err := NewOneShotTreeBuildConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	cfg := &OneShotTreeBuildConfig{MaxDepth: 0, MaxOutputTokens: 1, TimeoutSeconds: 1}
	if err := cfg.Validate(); err == nil {
		t.Fatal("depth=0 应报错")
	}
}
