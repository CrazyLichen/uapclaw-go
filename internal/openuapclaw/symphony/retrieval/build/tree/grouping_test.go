package tree

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// groupingStage 标记 fake 端点当前应答阶段（discover/classify）。
var groupingStage = "discover"

// newGroupingBuilder 构造带阶段化 fake 端点的 builder。
func newGroupingBuilder(t *testing.T) (*TreeBuilder, func()) {
	return newTestBuilder(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := req.Messages[len(req.Messages)-1].Content
		var payload map[string]any
		switch {
		case strings.Contains(prompt, "Capability tree planning"):
			payload = map[string]any{"groups": map[string]any{
				"grp-writing": map[string]any{"name": "Writing", "description": "d1", "select_when": "s1", "dont_select_when": "n1"},
				"grp-search":  map[string]any{"name": "Search"},
			}}
		case strings.Contains(prompt, "Routing pass"):
			assignments := map[string]any{}
			extracted := extractSkillIDs(prompt)
			for _, id := range extracted {
				if strings.Contains(id, "-a") || strings.Contains(id, "-c") || strings.Contains(id, "-e") {
					assignments[id] = "grp-writing"
				} else {
					assignments[id] = "grp-search"
				}
			}
			payload = map[string]any{"assignments": assignments}
		default:
			payload = map[string]any{}
		}
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		// OpenAI 兼容信封：choices[0].message.content 承载 JSON 字符串
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": string(body)}}},
		})
	})
}

// extractSkillIDs 从提示词清单行提取技能 id（"- id: name" 行）。
func extractSkillIDs(prompt string) []string {
	var ids []string
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "- ") && strings.Contains(line, ": ") {
			ids = append(ids, strings.TrimSuffix(strings.Fields(line[2:])[0], ":"))
		}
	}
	return ids
}

// makeSkills 造 n 个技能条目。
func makeSkills(n int) []map[string]any {
	skills := make([]map[string]any, n)
	for i := range skills {
		kind := "a"
		if i%2 == 1 {
			kind = "b"
		}
		skills[i] = map[string]any{"id": string(rune('a'+i)) + "-" + kind + string(rune('0'+i)), "name": "Skill", "description": "d"}
	}
	return skills
}

// TestGroupingFormatSkillsList 截断与 id 回退
func TestGroupingFormatSkillsList(t *testing.T) {
	e := NewTreeGroupingEngine(&TreeBuilder{settings: NewTreeBuildSettings(NewTreeManagerConfig(), nil)})
	long := strings.Repeat("字", 200)
	out := e.FormatSkillsList([]map[string]any{
		{"id": "s1", "name": "A", "description": long},
		{"id": "s2"},
	})
	if !strings.Contains(out, "- s1: A") || !strings.Contains(out, "- s2: s2") {
		t.Fatalf("渲染漂移:\n%s", out)
	}
	if !strings.Contains(out, "...\n") && !strings.Contains(out, "...") {
		t.Fatal("截断省略号缺失")
	}
	if strings.Count(out, "字") != SkillDescriptionMaxLength {
		t.Fatalf("截断长度=%d", strings.Count(out, "字"))
	}
}

// TestGroupingSortedSkills 确定性排序
func TestGroupingSortedSkills(t *testing.T) {
	e := NewTreeGroupingEngine(&TreeBuilder{settings: NewTreeBuildSettings(NewTreeManagerConfig(), nil)})
	skills := []map[string]any{{"id": "b"}, {"id": "a", "name": "n"}}
	got := e.SortedSkills(skills)
	if got[0]["id"] != "a" {
		t.Fatal("排序漂移")
	}
	items := e.IterGroupItems(map[string]map[string]any{"b2": {}, "a1": {}})
	if items[0].ID != "a1" || items[1].ID != "b2" {
		t.Fatal("组键序漂移")
	}
}

// TestGroupingSamplingSeed 与 Python sha256 前 8 hex 基准对拍
func TestGroupingSamplingSeed(t *testing.T) {
	b := &TreeBuilder{settings: NewTreeBuildSettings(NewTreeManagerConfig(), nil)}
	e := NewTreeGroupingEngine(b)
	b.settings.DiscoverySeed = 42
	if got := e.SamplingSeed(nil, 3); got != 1600902836 {
		t.Fatalf("seed(nil,3)=%d want 1600902836", got)
	}
	if got := e.SamplingSeed(map[string]any{"name": "Parent", "description": "Desc"}, 7); got != 1299578486 {
		t.Fatalf("seed(parent,7)=%d want 1299578486", got)
	}
}

// TestGroupingSampleBatches 确定性洗牌与 Python random.Random(seed).shuffle
// 基准对拍（MT19937 逐位一致；基准 seed='42|||3' 十二元素序列）。
func TestGroupingSampleBatches(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	b.settings.DiscoverySeed = 42
	e := NewTreeGroupingEngine(b)
	// 十二技能、batchSize=4 → 3 批；洗牌后切批
	skills := make([]map[string]any, 12)
	for i := range skills {
		skills[i] = map[string]any{"id": string(rune('a' + i))}
	}
	batches := e.sampleBatches(skills, nil, 4)
	// Python: random.Random(sha256('42|||12')[:8]).shuffle(range(12))
	// = [2,6,5,9,3,0,4,11,10,1,8,7] → 批 [2,6,5,9],[3,0,4,11],[10,1,8,7]
	firstIDs := []string{}
	for _, s := range batches[0] {
		firstIDs = append(firstIDs, s["id"].(string))
	}
	if strings.Join(firstIDs, ",") != "c,g,f,j" {
		t.Fatalf("首批漂移: %v", firstIDs)
	}
	// 批数上限 5
	if len(batches) != 3 {
		t.Fatalf("批数=%d", len(batches))
	}
}

// TestGroupingSplitSkillsSingle 全链：发现→指派→恢复→构造
func TestGroupingSplitSkillsSingle(t *testing.T) {
	b, closeSrv := newGroupingBuilder(t)
	defer closeSrv()
	b.config = NewDynamicTreeConfig()
	e := NewTreeGroupingEngine(b)
	skills := makeSkills(4)
	groups := e.DiscoverGroups(skills, nil, false)
	t.Logf("DEBUG groups=%v", groups)
	assignments := e.ClassifySkills(skills, groups, false)
	t.Logf("DEBUG assignments=%v", assignments)
	result := e.SplitSkillsSingle(skills, nil, false)
	if len(result) != 2 {
		t.Fatalf("组数=%d", len(result))
	}
	writing := result["grp-writing"]
	if writing == nil {
		t.Fatal("grp-writing 缺失")
	}
	ids := writing["skill_ids"].([]string)
	if len(ids) != 2 {
		t.Fatalf("grp-writing 成员=%v", ids)
	}
	if writing["name"] != "Writing" || writing["select_when"] != "s1" {
		t.Fatalf("载荷漂移: %v", writing)
	}
}

// TestGroupingValidateAndRecover 缺失半数内重试+兜底最大组
func TestGroupingValidateAndRecover(t *testing.T) {
	b, closeSrv := newGroupingBuilder(t)
	defer closeSrv()
	b.config = NewDynamicTreeConfig()
	e := NewTreeGroupingEngine(b)
	skills := makeSkills(4)
	groups := map[string]map[string]any{
		"grp-writing": {"name": "W"},
		"grp-search":  {"name": "S"},
	}
	// 半数缺失（2/4）→ 触发重试链（fake 会补全）
	assignments := map[string]string{"a-a0": "grp-writing", "b-b1": "grp-search"}
	recovered := e.ValidateAndRecover(skills, groups, assignments, false)
	if len(recovered) != 4 {
		t.Fatalf("恢复后=%v", recovered)
	}
	// 全空 → 原样返回（Panel 分支）
	if got := e.ValidateAndRecover(skills, groups, map[string]string{}, false); len(got) != 0 {
		t.Fatal("空指派应原样返回")
	}
	// 超半数缺失 → 兜底最大组
	assignments2 := map[string]string{"a-a0": "grp-writing"}
	recovered2 := e.ValidateAndRecover(skills, groups, assignments2, false)
	for _, id := range []string{"b-b1", "c-a2", "d-b3"} {
		if recovered2[id] != "grp-writing" {
			t.Fatalf("兜底漂移 id=%q got=%q", id, recovered2[id])
		}
	}
}

// TestGroupingLargestGroupID 并列字典序
func TestGroupingLargestGroupID(t *testing.T) {
	groups := map[string]map[string]any{"b": nil, "a": nil, "c": nil}
	if got := largestGroupID(groups, map[string]string{}); got != "a" {
		t.Fatalf("并列应取字典序最小, got %s", got)
	}
}

// TestGroupingNormalizeGroupID 下划线归一命中白名单
func TestGroupingNormalizeGroupID(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	e := NewTreeGroupingEngine(b)
	valid := map[string]bool{"grp-writing": true}
	if got := e.normalizeGroupID("GRP_WRITING", valid); got != "grp-writing" {
		t.Fatalf("归一漂移: %s", got)
	}
	if got := e.normalizeGroupID("unknown", valid); got != "unknown" {
		t.Fatalf("未命中应原样: %s", got)
	}
}

// TestGroupingBuildGroupsFromAssignments 空组剔除/children 透传
func TestGroupingBuildGroupsFromAssignments(t *testing.T) {
	b, closeSrv := newTestBuilder(nil)
	defer closeSrv()
	e := NewTreeGroupingEngine(b)
	groups := map[string]map[string]any{
		"g1": {"name": "G1", "children": []map[string]any{{"name": "c"}}},
		"g2": {"name": "G2"},
	}
	result := e.BuildGroupsFromAssignments(groups, map[string]string{"s1": "g1"})
	if _, ok := result["g2"]; ok {
		t.Fatal("空组应剔除")
	}
	if len(result["g1"]["children"].([]map[string]any)) != 1 {
		t.Fatal("children 应透传")
	}
	if !reflect.DeepEqual(result["g1"]["skill_ids"].([]string), []string{"s1"}) {
		t.Fatal("成员漂移")
	}
}
