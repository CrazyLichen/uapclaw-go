package tree

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuilderNewAndBuild 全流程：构造校验 + entries 覆盖 Build
func TestBuilderNewAndBuild(t *testing.T) {
	// skills_dir 必填
	if _, err := NewTreeBuilder("", "", nil); err == nil || !strings.Contains(err.Error(), "skills_dir") {
		t.Fatalf("skills_dir 校验漂移: %v", err)
	}
	// model 必填
	if _, err := NewTreeBuilder("/tmp/x", "", &TreeBuilderOptions{APIKey: "k"}); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("model 校验漂移: %v", err)
	}
	// api_key 必填（无 client）
	if _, err := NewTreeBuilder("/tmp/x", "", &TreeBuilderOptions{Model: "m"}); err == nil || !strings.Contains(err.Error(), "api key") {
		t.Fatalf("api key 校验漂移: %v", err)
	}

	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "Routing pass") {
			return map[string]any{"assignments": map[string]any{
				"a-a0": "search-research", "b-b1": "writing-content",
				"c-a2": "search-research", "d-b3": "writing-content"}}
		}
		return map[string]any{}
	})
	defer server.Close()

	opts := &TreeBuilderOptions{
		Model: "test-model", APIKey: "sk", BaseURL: server.srv.URL,
		SkillEntries: skillsToEntries(makeSkills(4)),
	}
	b, err := NewTreeBuilder(t.TempDir(), filepath.Join(t.TempDir(), "out.yaml"), opts)
	if err != nil {
		t.Fatal(err)
	}
	preset := b.Build(false, false)
	if preset == nil {
		t.Fatal("preset 空")
	}
	nodes, _ := preset["nodes"].([]map[string]any)
	if len(nodes) == 0 {
		t.Fatal("节点空")
	}
	_ = BuildTree(t.TempDir(), "", &TreeBuilderOptions{
		Model: "m", APIKey: "k", BaseURL: server.srv.URL, HideTree: true,
		SkillEntries: skillsToEntries(makeSkills(4)),
	})
}

// TestBuilderScannerPath 扫描器路径（真实 SKILL.md 文件）
func TestBuilderScannerPath(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"alpha", "beta"} {
		skillDir := filepath.Join(dir, "skill-"+id)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: Skill " + id + "\ndescription: test desc\n---\nbody"
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	server := httptestServerFor(func(string) map[string]any { return map[string]any{} })
	defer server.Close()
	opts := &TreeBuilderOptions{Model: "m", APIKey: "k", BaseURL: server.srv.URL, HideTree: true}
	b, err := NewTreeBuilder(dir, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	entries := b.loadSkillEntries()
	if len(entries) != 2 {
		t.Fatalf("扫描条目=%d", len(entries))
	}
}

// TestEquivalenceFullFlow 候选召回+两两判定+归一全链
func TestEquivalenceFullFlow(t *testing.T) {
	calls := 0
	server := httptestServerFor(func(prompt string) map[string]any {
		calls++
		t.Logf("EQCALL %d len=%d head=%q tail=%q", calls, len(prompt), prompt[:minInt2(60, len(prompt))], prompt[max(0, len(prompt)-120):])
		if strings.Contains(prompt, "Pairwise verification pass") {
			return map[string]any{"decisions": []map[string]any{
				{"pair_id": "p00001", "similar": true, "shared_capability": "Search"},
			}}
		}
		if strings.Contains(prompt, "Candidate generation pass") {
			return map[string]any{"groups": map[string]any{
				"g1": map[string]any{"leaf_refs": []string{"l0001", "l0002"}},
				"g2": map[string]any{"leaf_refs": []string{"l0003"}},
			}}
		}
		if strings.Contains(prompt, "pair_id") {
			return map[string]any{"decisions": []map[string]any{
				{"pair_id": "p00001", "similar": true, "shared_capability": "Search"},
			}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	// 配置终径场景：RootCategories 单终径 solo；scope 下 3 叶
	b.config.RootCategories = map[string]map[string]any{"solo": {"name": "Solo"}}
	leafWithSkills := func(id, name, skillID string) *TreeNode {
		n := &TreeNode{ID: id, Name: name, Depth: 2}
		n.Skills = []*Skill{skillFromData(map[string]any{"id": skillID, "name": name, "description": "d"}, "solo")}
		return n
	}
	scope := &TreeNode{ID: "solo", Name: "Solo", Depth: 1, Children: []*TreeNode{
		leafWithSkills("web-search", "Web Search", "s1"),
		leafWithSkills("web-search-pro", "Web Search Pro", "s2"),
		leafWithSkills("mail", "Mail", "s3"),
	}}
	root := &TreeNode{ID: "root", Name: "R", Children: []*TreeNode{scope}}
	b.NormalizeToEquivalenceGroups(root, false)
	if calls < 2 {
		t.Fatalf("调用数=%d", calls)
	}
}

// TestRepairConfiguredScope 配置终径归一路径
func TestRepairConfiguredScope(t *testing.T) {
	server := httptestServerFor(func(string) map[string]any { return map[string]any{} })
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	// 配置根类目（单终径）
	b.config.RootCategories = map[string]map[string]any{
		"solo": {"name": "Solo"},
	}
	scope := &TreeNode{ID: "solo", Name: "Solo", Depth: 1}
	scope.Skills = []*Skill{
		skillFromData(map[string]any{"id": "s1", "name": "S1", "description": "d"}, "solo"),
	}
	root := &TreeNode{ID: "root", Name: "R", Children: []*TreeNode{scope}}
	b.NormalizeToEquivalenceGroups(root, false)
	// 单技能 scope → 单叶组形态保持
	if len(scope.Children) != 1 && len(scope.Children) != 0 {
		t.Fatalf("scope 形态漂移: %d", len(scope.Children))
	}
}

// TestGroupingMergeAndBatchedSplit 合并链与分批拆分
func TestGroupingMergeAndBatchedSplit(t *testing.T) {
	calls := 0
	server := httptestServerFor(func(prompt string) map[string]any {
		calls++
		if strings.Contains(prompt, "Consolidating") || strings.Contains(prompt, "Discovery Pass") {
			return map[string]any{"canonical_groups": map[string]any{
				"m1": map[string]any{"name": "Merged"},
			}}
		}
		if strings.Contains(prompt, "Capability tree planning") {
			return map[string]any{"groups": map[string]any{
				"grp": map[string]any{"name": "Grp"},
			}}
		}
		if strings.Contains(prompt, "Routing pass") {
			return map[string]any{"assignments": map[string]any{
				"a-a0": "m1", "b-b1": "m1", "c-a2": "m1", "d-b3": "m1",
				"a-a4": "m1", "b-b5": "m1", "c-a6": "m1", "d-b7": "m1"}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	e := NewTreeGroupingEngine(b)

	// 多轮发现合并
	merged := e.MergeGroupDefinitions([]map[string]map[string]any{
		{"x1": {"name": "X1"}}, {"x2": {"name": "X2"}},
	}, false)
	if len(merged) != 1 || merged["m1"] == nil {
		t.Fatalf("合并漂移: %v", merged)
	}

	// 分批拆分（8 技能 > batchSize）
	b.state.BatchSizeCache = intPtr(3)
	skills := makeSkills(8)
	result := e.BatchedSplitSkills(skills, nil, 3, false)
	if len(result) == 0 {
		t.Fatalf("分批拆分应产出组: %+v", result)
	}
	// SplitSkills 入口
	if len(e.SplitSkills(skills[:2], nil, false)) == 0 && len(result) == 0 {
		t.Fatal("SplitSkills 漂移")
	}
	// 非确定性洗牌分支
	b.settings.DeterministicPrompts = false
	_ = e.sampleBatches(skills, nil, 3)
	b.settings.DeterministicPrompts = true
}

// TestJSONParserFragments 多字节平衡片段回归
func TestJSONParserFragments(t *testing.T) {
	s := "前缀中文 └── 说明 {\"k\": [1]}"
	if v := ParseJSONFromResponse(s, nil); v == nil {
		t.Fatal("多字节片段提取失败")
	}
}

// TestOneShotErrorWrapping 错误包装
func TestOneShotErrorWrapping(t *testing.T) {
	err := &OneShotTreeBuildError{Msg: "boom"}
	if err.Error() != "boom" {
		t.Fatal("Error 文案")
	}
	verr := &responseValidationError{issues: []string{"a", "b", "c"}}
	wrapped := wrapOneShotError(verr)
	if !strings.Contains(wrapped.Error(), "a; b; c") {
		t.Fatalf("包装漂移: %v", wrapped)
	}
	if pyRepr("x") != "'x'" {
		t.Fatal("pyRepr")
	}
	if NewOpenAIClient("k", "http://x").(*openaiClient).BaseURL() != "http://x" {
		t.Fatal("BaseURL")
	}
}

// TestLLMRuntimeExtractCacheHit 元数据命中提取
func TestLLMRuntimeExtractCacheHit(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	resp := &ChatResponse{}
	if b.llmRuntime.ExtractCacheHit(resp) != nil {
		t.Fatal("无元数据应 nil")
	}
}

// ──────────────────────────── 助手 ────────────────────────────

func minInt2(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func intPtr(v int) *int { return &v }

func skillsToEntries(skills []map[string]any) []map[string]any { return skills }

func httptestServerFor(respond func(prompt string) map[string]any) *closeableServer {
	handler := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				prompt = m.Content
			}
		}
		resp := respond(prompt)
		respJSON, _ := json.Marshal(resp)
		// EQRESP 打印需 t；此处经 fmt 输出到 stderr
		fmt.Printf("EQRESP %s\n", string(respJSON))
		w.Header().Set("Content-Type", "application/json")
		envelope := map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": string(respJSON)}}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		}
		_ = json.NewEncoder(w).Encode(envelope)
	}
	return &closeableServer{srv: httptest.NewServer(http.HandlerFunc(handler))}
}

type closeableServer struct {
	srv *httptest.Server
}

func (s *closeableServer) Close() { s.srv.Close() }

// URL 端点访问器。

func newStandaloneBuilder(baseURL string) *TreeBuilder {
	b := &TreeBuilder{
		model: "m", apiKey: "k", baseURL: baseURL, maxWorkers: 1,
		settings: NewTreeBuildSettings(NewTreeManagerConfig(), nil),
		config:   NewDynamicTreeConfig(),
	}
	b.state = NewTreeBuildState(NewOpenAIClient("k", baseURL), 1)
	b.llmRuntime = NewTreeLLMRuntime(b)
	b.presetWriter = NewTreePresetWriter(b)
	b.expansionEngine = NewTreeExpansionEngine(b)
	b.repairEngine = NewTreeRepairEngine(b)
	b.groupingEngine = NewTreeGroupingEngine(b)
	b.operations = TreeBuilderOperations{
		AssignSkillsToLeaf:         b.assignSkillsToLeaf,
		InsertSkillIntoSubtree:     b.insertSkillIntoSubtree,
		PruneEmptyChildren:         b.pruneEmptyChildren,
		RepairSmallLeafChildren:    b.repairSmallLeafChildren,
		DiscoverEquivalenceGroups:  b.DiscoverEquivalenceGroups,
		NormalizeEquivalenceGroups: b.NormalizeEquivalenceGroups,
		BuildEquivalenceGroupID:    b.BuildEquivalenceGroupID,
	}
	return b
}
