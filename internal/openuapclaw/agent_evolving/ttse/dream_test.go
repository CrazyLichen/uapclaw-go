package ttse

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func TestParseMergeVerdict_保留合法子集(t *testing.T) {
	text := "THINKING:\n比较两条近似规则\nREASON: 同一操作\nVERDICT: MERGE\nCANONICAL: 使用 alpha 工具\nMERGE_INDICES: 0,1\nKEEP_INDICES: 1"
	got := ParseMergeVerdict(text, 3)
	if got == nil || got.Canonical != "使用 alpha 工具" || !reflect.DeepEqual(got.MergeIndices, []int{0, 1}) {
		t.Fatalf("got=%+v", got)
	}
	if v := ParseMergeVerdict("VERDICT: MERGE\nCANONICAL: x", 2); v != nil {
		t.Fatalf("缺少 THINKING/REASON 应拒绝: %+v", v)
	}
}

func TestNormalizeMergeSubset_保护与补全(t *testing.T) {
	merge, keep := NormalizeMergeSubset(3, "MERGE", nil, nil)
	if !reflect.DeepEqual(merge, []int{0, 1, 2}) || len(keep) != 0 {
		t.Fatalf("merge=%v keep=%v", merge, keep)
	}
	merge, keep = NormalizeMergeSubset(3, "KEEP_DISTINCT", []int{0}, []int{1})
	if len(merge) != 0 || !reflect.DeepEqual(keep, []int{0, 1, 2}) {
		t.Fatalf("merge=%v keep=%v", merge, keep)
	}
	merge, keep = NormalizeMergeSubset(3, "MERGE", []int{0}, []int{2})
	if len(merge) != 0 || !reflect.DeepEqual(keep, []int{0, 1, 2}) {
		t.Fatalf("单条合并应退化 keep-all: %v %v", merge, keep)
	}
	merge, keep = NormalizeMergeSubset(3, "MERGE", []int{0, 1}, []int{2})
	if !reflect.DeepEqual(merge, []int{0, 1}) || !reflect.DeepEqual(keep, []int{2}) {
		t.Fatalf("merge=%v keep=%v", merge, keep)
	}
}

func TestParsePurgeVerdicts_边界与原因(t *testing.T) {
	text := "INDEX: 0 | VERDICT: KEEP | REASON: ok\nINDEX: 1 | VERDICT: PURGE | REASON: tip_too_generic_action\nINDEX: 9 | VERDICT: PURGE | REASON: x"
	got := ParsePurgeVerdicts(text, 2)
	if len(got) != 2 || got[0].Verdict != "KEEP" || got[1].Index != 1 {
		t.Fatalf("got=%+v", got)
	}
}

func TestParseClusterGroups_分组与挂接(t *testing.T) {
	text := "THINKING:\n比较\nREASON: 两组\nGROUPS:\n- 0,2\n- 1\nATTACH:\n- cluster=c_abc | ids=3"
	got := ParseClusterGroups(text, 4, 2, map[string]struct{}{"c_abc": {}})
	if got == nil || len(got.Groups) != 1 || !reflect.DeepEqual(got.Groups[0], []int{0, 2}) {
		t.Fatalf("got=%+v", got)
	}
	if len(got.Attaches) != 1 || got.Attaches[0].ClusterID != "c_abc" || !reflect.DeepEqual(got.Attaches[0].Indices, []int{3}) {
		t.Fatalf("attaches=%+v", got.Attaches)
	}
}

func TestParseCategoryMergeDecisions_匹配与缺失补齐(t *testing.T) {
	text := "THINKING:\n比较\nREASON: 决定\nDECISIONS:\n- group=0 | ids=0,2 | VERDICT: MERGE | CANONICAL: 合并规则 | MERGE_INDICES: 0,2 | KEEP_INDICES:"
	got := ParseCategoryMergeDecisions(text, [][]int{{0, 2}, {1, 3}}, 4)
	if got == nil || len(got.Decisions) != 2 || got.Decisions[0].Verdict != "MERGE" || got.Decisions[1].Verdict != "KEEP_DISTINCT" {
		t.Fatalf("got=%+v", got)
	}
}

func TestDreamState_持久化legacy与计数(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dream-state.json")
	if err := os.WriteFile(path, []byte(`{"last_dream_at": 123.0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state := LoadDreamState(path)
	if state.LastDreamAt != 123 || state.NonFollowupCount != 0 {
		t.Fatalf("state=%+v", state)
	}
	count, reached := BumpDreamSessionCount(path, 2)
	if count != 1 || reached {
		t.Fatalf("count=%d reached=%v", count, reached)
	}
	count, reached = BumpDreamSessionCount(path, 2)
	if count != 2 || !reached {
		t.Fatalf("count=%d reached=%v", count, reached)
	}
	SaveDreamState(path, state)
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "last_dream_at") {
		t.Fatalf("raw=%s", raw)
	}
}

func TestShouldRunDream_门禁(t *testing.T) {
	cfg := NewTTSEConfig()
	cfg.DreamEnabled = false
	if ok, reason := ShouldRunDream(cfg, DreamState{}, 1000); ok || !strings.Contains(reason, "dream_enabled=False") {
		t.Fatal(ok, reason)
	}
	cfg.DreamEnabled = true
	cfg.DreamMinHours = 24
	if ok, _ := ShouldRunDream(cfg, DreamState{LastDreamAt: 1000}, 1000+3600); ok {
		t.Fatal("应被 min_hours 拒绝")
	}
	if ok, _ := ShouldRunDream(cfg, DreamState{LastDreamAt: 1000}, 1000+24*3600); !ok {
		t.Fatal("应允许")
	}
}

func TestDreamPrune_MergePurge与Pass(t *testing.T) {
	dir := t.TempDir()
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	cfg.DreamMinHours = 0
	cfg.DreamMinRules = 1
	store := NewTTSERecordStore(cfg)
	now := 200000.0
	store.AddFact("old fact")
	store.AddFact("keep fact with alpha")
	store.AddFact("keep fact with beta")
	store.AddTip("bad tip")
	// 将 old fact 的时钟设为 100 天前，使其被 prune。
	store.mu.Lock()
	for _, r := range store.facts {
		if getString(r, "text") == "old fact" {
			r["created_at"] = formatTS(now - 100*86400)
		}
	}
	store.mu.Unlock()
	// TIP 进入未检查状态（AddTip 默认可能无 form_checked）。
	responses := []string{
		"THINKING:\n合并 alpha beta\nREASON: 同义\nVERDICT: MERGE\nCANONICAL: keep fact with alpha\nMERGE_INDICES: 0,1\nKEEP_INDICES:",
		"THINKING:\n两条规则\nREASON: 保留\nVERDICT: KEEP_DISTINCT\nCANONICAL:\nMERGE_INDICES:\nKEEP_INDICES: 0,1",
		"THINKING:\n只有一个规则\nREASON: 保留\nVERDICT: KEEP_DISTINCT\nCANONICAL:\nMERGE_INDICES:\nKEEP_INDICES: 0",
		"INDEX: 0 | VERDICT: PURGE | REASON: tip_fact_shaped",
	}
	idx := 0
	model := newTTSEFakeModel(t, func(_ context.Context, _ string) (*llmschema.AssistantMessage, error) {
		resp := responses[idx]
		if idx < len(responses)-1 {
			idx++
		}
		return llmschema.NewAssistantMessage(resp), nil
	})
	result, state, err := RunDreamPass(context.Background(), store, cfg, model, "mock", "", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped || result.PrunedFacts != 1 || state.LastDreamAt != now {
		t.Fatalf("result=%+v state=%+v", result, state)
	}
	if _, err := os.Stat(cfg.ResolvedDreamStatePath()); err != nil {
		t.Fatal(err)
	}
	if state.NonFollowupCount != 0 {
		t.Fatalf("pass 后应清零: %+v", state)
	}
}

func TestPackUncheckedTips_超大单条与字符预算(t *testing.T) {
	records := []map[string]any{
		{"text": strings.Repeat("x", 20)},
		{"text": "short", "form_checked": true},
		{"text": "abcdef"},
	}
	got := packUncheckedTips(records, 10, 10)
	if len(got) != 1 || getString(got[0], "text") != strings.Repeat("x", 20) {
		t.Fatalf("got=%v", got)
	}
	got = packUncheckedTips(records, 10, 30)
	if len(got) != 2 {
		t.Fatalf("got=%v", got)
	}
}
