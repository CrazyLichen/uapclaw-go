package ttse

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func newDreamCfg(dir string) *TTSEConfig {
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	cfg.DreamMinHours = 0
	cfg.DreamMinRules = 1
	cfg.DreamClusterMinSize = 2
	cfg.DreamSoftLo = 0.72
	cfg.DreamMaxLLMMerges = 5
	cfg.DreamMergeMaxRules = 10
	cfg.DreamCategoryMaxRules = 10
	cfg.DreamPurgeBatchSize = 10
	cfg.DreamPurgeMaxChars = 1000
	return cfg
}

func TestDream_StateClustersPersistenceAndHelpers(t *testing.T) {
	dir := t.TempDir()
	if got := LoadDreamState(""); got != (DreamState{}) {
		t.Fatalf("空路径应返回零值: %+v", got)
	}
	badState := filepath.Join(dir, "bad-state.json")
	if err := os.WriteFile(badState, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadDreamState(badState); got != (DreamState{}) {
		t.Fatalf("损坏状态应返回零值: %+v", got)
	}
	statePath := filepath.Join(dir, "dream-state.json")
	SaveDreamState("", DreamState{LastDreamAt: 1})
	SaveDreamState(statePath, DreamState{LastDreamAt: 1234, LastPruned: 2, LastMergedClusters: 3, LastPurgedTips: 4, NonFollowupCount: 5})
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "1970-01-01") && !strings.Contains(string(raw), "last_dream_at") {
		t.Fatalf("raw=%s", raw)
	}
	loadedState := LoadDreamState(statePath)
	if loadedState.LastDreamAt != 1234 || loadedState.LastPruned != 2 || loadedState.LastMergedClusters != 3 || loadedState.LastPurgedTips != 4 || loadedState.NonFollowupCount != 5 {
		t.Fatalf("loaded=%+v", loadedState)
	}
	// 负计数在 Bump 时归零；interval<1 归一为 1。
	negPath := filepath.Join(dir, "neg-state.json")
	if err := os.WriteFile(negPath, []byte(`{"non_followup_count": -5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	count, reached := BumpDreamSessionCount(negPath, 0)
	if count != 1 || !reached {
		t.Fatalf("count=%d reached=%v", count, reached)
	}

	// 簇持久化与多种 dict 形状。
	clustersPath := filepath.Join(dir, "clusters.json")
	SaveDreamClusters("", nil)
	SaveDreamClusters(clustersPath, []PersistedCluster{
		{ID: "c1", Track: "fact", Category: "cat", Description: "d", MemberTexts: []string{"a", "b"}, LastVerdict: "KEEP", Dirty: true, UpdatedAt: "2027-01-01 00:00:00"},
		{ID: "c2", Track: "tip", MemberTexts: []string{"  "}},
		{ID: "c3", Track: "tip", Category: "other", MemberTexts: []string{"x"}},
	})
	loaded := LoadDreamClusters(clustersPath)
	if len(loaded) != 2 || loaded[0].ID != "c1" || len(loaded[0].MemberTexts) != 2 {
		t.Fatalf("clusters=%+v", loaded)
	}
	if got := LoadDreamClusters(""); got != nil {
		t.Fatalf("空路径应返回 nil: %+v", got)
	}
	if got := LoadDreamClusters(filepath.Join(dir, "missing.json")); got != nil {
		t.Fatalf("缺失文件应返回 nil: %+v", got)
	}
	badClusters := filepath.Join(dir, "bad-clusters.json")
	if err := os.WriteFile(badClusters, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadDreamClusters(badClusters); got != nil {
		t.Fatalf("损坏簇文件应返回 nil: %+v", got)
	}
	mixed := filepath.Join(dir, "mixed-clusters.json")
	payload := map[string]any{"clusters": []any{
		map[string]any{"id": "c1", "track": "fact", "member_texts": []any{"a", "b"}, "dirty": "true"},
		map[string]any{"id": "bad", "track": "nope", "member_texts": []any{"a"}},
		map[string]any{"id": "c2", "track": "tip", "member_texts": []any{"tip text"}},
	}}
	rawMixed, _ := json.Marshal(payload)
	if err := os.WriteFile(mixed, rawMixed, 0o600); err != nil {
		t.Fatal(err)
	}
	gotMixed := LoadDreamClusters(mixed)
	if len(gotMixed) != 2 || gotMixed[0].Category != "other" || !gotMixed[0].Dirty || gotMixed[1].Track != "tip" {
		t.Fatalf("mixed=%+v", gotMixed)
	}
	if _, ok := persistedClusterFromDict(map[string]any{"id": "c9", "track": "FACT", "member_texts": []string{"m"}, "dirty": 1}); !ok {
		t.Fatal("[]string member_texts 应可解析")
	}
	if _, ok := persistedClusterFromDict(map[string]any{"id": "", "track": "fact"}); ok {
		t.Fatal("空 id 应拒绝")
	}

	// ReconcileDreamClusters：移除缺失成员、空簇丢弃、成员缺失时标记 dirty。
	rec := ReconcileDreamClusters([]PersistedCluster{
		{ID: "a", Track: "fact", MemberTexts: []string{"keep", "gone"}, Dirty: true},
		{ID: "b", Track: "fact", MemberTexts: []string{"gone2"}},
		{ID: "c", Track: "fact", MemberTexts: []string{"keep"}},
	}, map[string]struct{}{"keep": {}})
	if len(rec) != 2 || rec[0].ID != "a" || len(rec[0].MemberTexts) != 1 || !rec[0].Dirty || rec[1].ID != "c" {
		t.Fatalf("rec=%+v", rec)
	}

	// 辅助函数分支。
	if got := truncateThinking("  " + strings.Repeat("x", 350) + " "); !strings.HasSuffix(got, "...") || len([]rune(got)) != thinkingLogMax+3 {
		t.Fatalf("truncateThinking 长度=%d", len([]rune(got)))
	}
	if got := truncateThinking(" short "); got != "short" {
		t.Fatalf("got=%q", got)
	}
	thinking, reason, rest := parseThinkingReason("THINKING: inline\nmore\nREASON: why\nmore2\nVERDICT: MERGE")
	if thinking != "inline\nmore" || reason != "why\nmore2" || len(rest) != 1 || rest[0] != "VERDICT: MERGE" {
		t.Fatalf("thinking=%q reason=%q rest=%v", thinking, reason, rest)
	}
	if !isAllDigits("012") || isAllDigits("12a") || isAllDigits("") {
		t.Fatal("isAllDigits 分支错误")
	}
	if got := parseDreamIndexList("0, 2, x, 9, 0", 3); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("got=%v", got)
	}
	if got := dedupeDreamIndices([]int{2, 1, 2, 3}); len(got) != 3 || got[0] != 2 || got[2] != 3 {
		t.Fatalf("got=%v", got)
	}
	if bestCountText(nil) != "" {
		t.Fatal("空簇应返回空")
	}
	if got := bestCountText([]map[string]any{{"text": "low", "count": 1}, {"text": "high", "count": 5}}); got != "high" {
		t.Fatalf("got=%q", got)
	}
	if got := formatClusterMembers([]map[string]any{{"text": "a", "count": 2}}); !strings.Contains(got, "[0] count=2 text=a") {
		t.Fatalf("got=%q", got)
	}
	if got := formatRulesBlock([]map[string]any{{"text": "a", "count": 3}}); got != "0. count=3 | a" {
		t.Fatalf("got=%q", got)
	}
	records := []map[string]any{{"text": "a", "count": 1}, {"text": "b", "count": 5}, {"text": "c", "count": 2}}
	if all := allRuleIndices(3); len(all) != 3 || all[2] != 2 {
		t.Fatalf("all=%v", all)
	}
	kept, omitted := sampleRules(records, 0)
	if len(kept) != 0 || len(omitted) != 3 {
		t.Fatalf("sample 0: kept=%v omitted=%v", kept, omitted)
	}
	kept, omitted = sampleRules(records, -1)
	if len(kept) != 0 || len(omitted) != 3 {
		t.Fatalf("sample -1: kept=%v omitted=%v", kept, omitted)
	}
	kept, omitted = sampleRules(records, 2)
	if len(kept) != 2 || len(omitted) != 1 {
		t.Fatalf("sample 2: kept=%d omitted=%v", len(kept), omitted)
	}
	kept, omitted = sampleRules(records, 10)
	if len(kept) != 3 || len(omitted) != 0 {
		t.Fatalf("sample 10: kept=%d omitted=%v", len(kept), omitted)
	}
	// capClusterByCount 按 count 降序保留。
	kept, omitted = capClusterByCount(records, 2)
	if len(kept) != 2 || kept[0]["text"] != "b" || kept[1]["text"] != "c" || len(omitted) != 1 {
		t.Fatalf("cap kept=%v omitted=%v", kept, omitted)
	}
	kept, omitted = capClusterByCount(records, 0)
	if len(kept) != 0 || len(omitted) != 3 {
		t.Fatalf("cap 0: kept=%v omitted=%v", kept, omitted)
	}
	kept, omitted = capClusterByCount(records, -1)
	if len(kept) != 0 || len(omitted) != 3 {
		t.Fatalf("cap -1: kept=%v omitted=%v", kept, omitted)
	}
	kept, omitted = capClusterByCount(records, 10)
	if len(kept) != 3 || len(omitted) != 0 {
		t.Fatalf("cap 10: kept=%v omitted=%v", kept, omitted)
	}
	if tipCanonicalValid("not a tip", nil) {
		t.Fatal("非法 TIP 应拒绝")
	}
	if !tipCanonicalValid("When alpha appears: use bash to inspect files", nil) {
		t.Fatal("无能力白名单时合法形态应通过")
	}
	if tipCanonicalValid("When alpha appears: use bash to inspect files", map[string]struct{}{"other": {}}) {
		t.Fatal("能力不在白名单应失败")
	}
	if !tipCanonicalValid("When alpha appears: use bash to inspect files", map[string]struct{}{"bash": {}}) {
		t.Fatal("能力在白名单应通过")
	}
	if countNormText(records, "b") != 1 || countNormText(records, "zz") != 0 {
		t.Fatal("countNormText 错误")
	}

	// 记录/簇辅助。
	store := NewTTSERecordStore(newDreamCfg(dir))
	s := store
	if p := s.Config(); p == nil || p.StorePath == "" {
		t.Fatal("Config 应返回副本")
	}
	cfgNil := NewTTSERecordStore(nil)
	if cfgNil.Config() == nil || cfgNil.configSnapshot().StorePath == "" {
		t.Fatal("默认配置应可用")
	}
	if storeKey("") != "" || storeKey(filepath.Join(dir, "x.json")) == "" {
		t.Fatal("storeKey 错误")
	}
	r1 := s.AddRecordDirect("fact", "x", 1, nil, false)
	r2 := s.AddRecordDirect("fact", "x", 1, nil, false)
	if recordIdentity(nil) != 0 || recordIdentity(r1) == recordIdentity(r2) {
		t.Fatal("recordIdentity 应区分对象身份")
	}
	if got := clusterRecordsByText([]*PersistedCluster{{ID: "c", MemberTexts: []string{"x", "x"}}}, []map[string]any{{"text": "x"}}); len(got["c"]) != 1 {
		t.Fatalf("got=%v", got)
	}
	if got := filterCategoryClusters([]*PersistedCluster{{ID: "a", Track: "fact", Category: "cat"}, {ID: "b", Track: "tip", Category: "cat"}}, "fact", "cat"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("got=%v", got)
	}
	vals := clusterValues([]*PersistedCluster{{ID: "a", Track: "fact"}})
	if len(vals) != 1 || vals[0].ID != "a" {
		t.Fatalf("vals=%+v", vals)
	}
	if got := filterMemberTexts([]string{"x", "y"}, map[string]struct{}{"x": {}}); len(got) != 1 || got[0] != "x" {
		t.Fatalf("got=%v", got)
	}
	if id := newClusterID(); !strings.HasPrefix(id, "c_") || len(id) != 14 {
		t.Fatalf("id=%q", id)
	}
	s.AddTip("When alpha appears: use bash to inspect files")
	if got := bankTextSet(s, "fact"); len(got) != 1 {
		t.Fatalf("fact=%v", got)
	}
	if got := bankTextSet(s, "tip"); len(got) != 1 {
		t.Fatalf("tip=%v", got)
	}
	if v := dreamDisplayTS(map[string]any{"created_at": "2020-01-01 00:00:00"}); v <= 0 {
		t.Fatalf("v=%v", v)
	}
	if v := dreamDisplayTS(map[string]any{"last_injected_at": nil}); v != 0 {
		t.Fatalf("v=%v", v)
	}
	if pf, pt := PruneStale(store, nil, 1); pf != 0 || pt != 0 {
		t.Fatal("nil cfg prune 应为 0")
	}
	cfgNoPrune := newDreamCfg(dir)
	cfgNoPrune.DreamPruneEnabled = false
	if pf, pt := PruneStale(store, cfgNoPrune, 1); pf != 0 || pt != 0 {
		t.Fatal("禁用 prune 应为 0")
	}
	if ok, _ := ShouldRunDream(nil, DreamState{}, 1); ok {
		t.Fatal("nil cfg 应拒绝")
	}
	if ok, _ := ShouldRunDream(newDreamCfg(dir), DreamState{}, 0); !ok {
		t.Fatal("now<=0 应采用当前时间")
	}
}

func TestDream_ApplyMergeVerdictAndCategoryResult(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	store := NewTTSERecordStore(cfg)
	cat := "other"
	store.AddRecordDirect("fact", "dup rule", 2, &cat, false)
	store.AddRecordDirect("fact", "dup rule", 1, &cat, false)
	store.AddRecordDirect("fact", "dup rule", 3, &cat, false)
	recs := store.FactsRecords()
	if action, item := applyMergeVerdict(store, "fact", recs[:2], nil, nil); action != "keep" || item != nil {
		t.Fatalf("nil verdict action=%q item=%v", action, item)
	}
	if action, item := applyMergeVerdict(store, "fact", recs[:2], &MergeVerdict{Verdict: "KEEP_DISTINCT"}, nil); action != "keep" || item != nil {
		t.Fatalf("keep action=%q item=%v", action, item)
	}
	// 空 canonical 回落 bestCountText；同文本未选中记录触发按对象身份删除。
	action, item := applyMergeVerdict(store, "fact", []map[string]any{recs[0], recs[1]}, &MergeVerdict{Verdict: "MERGE", Reason: "r", Thinking: "t"}, nil)
	if action != "merge" || item == nil || item[0] != "dup rule" || item[1] != "fact" {
		t.Fatalf("action=%q item=%v", action, item)
	}
	if len(store.FactsRecords()) != 2 {
		t.Fatalf("同文本保留未选中记录后应有 2 条: %d", len(store.FactsRecords()))
	}

	// 常规整簇 REWRITE 合并。
	store2 := NewTTSERecordStore(newDreamCfg(dir))
	store2.AddRecordDirect("fact", "a rule", 2, &cat, false)
	store2.AddRecordDirect("fact", "b rule", 5, &cat, false)
	recs2 := store2.FactsRecords()
	action, item = applyMergeVerdict(store2, "fact", recs2, &MergeVerdict{Verdict: "REWRITE", Canonical: "rewritten rule", Thinking: "t"}, nil)
	if action != "rewrite" || item == nil || item[0] != "rewritten rule" || len(store2.FactsRecords()) != 1 || getInt(store2.FactsRecords()[0], "count") != 7 {
		t.Fatalf("action=%q item=%v facts=%v", action, item, store2.FactsRecords())
	}
	// 空 canonical 回落 bestCountText，并覆盖 keep_subset_too_small 分支。
	store3 := NewTTSERecordStore(newDreamCfg(dir))
	store3.AddRecordDirect("fact", "low rule", 1, &cat, false)
	store3.AddRecordDirect("fact", "high rule", 5, &cat, false)
	recs3 := store3.FactsRecords()
	if action, _ := applyMergeVerdict(store3, "fact", recs3, &MergeVerdict{Verdict: "MERGE", MergeIndices: []int{0}, KeepIndices: []int{2}}, nil); action != "keep" {
		t.Fatalf("keep_subset_too_small action=%q", action)
	}
	action, item = applyMergeVerdict(store3, "fact", recs3, &MergeVerdict{Verdict: "MERGE"}, nil)
	if action != "merge" || item == nil || item[0] != "high rule" {
		t.Fatalf("action=%q item=%v", action, item)
	}

	// TIP 非法 canonical 拒绝，合法 TIP REWRITE 通过。
	store4 := NewTTSERecordStore(newDreamCfg(dir))
	store4.AddRecordDirect("tip", "When alpha appears: use bash to inspect files", 1, nil, false)
	store4.AddRecordDirect("tip", "When alpha appears: use bash to inspect files now", 1, nil, false)
	tips := store4.TipsRecords()
	if action, item := applyMergeVerdict(store4, "tip", tips, &MergeVerdict{Verdict: "MERGE", Canonical: "bad canonical"}, map[string]struct{}{"bash": {}}); action != "keep_invalid_tip" || item != nil {
		t.Fatalf("action=%q item=%v", action, item)
	}
	action, item = applyMergeVerdict(store4, "tip", tips, &MergeVerdict{Verdict: "REWRITE", Canonical: "When beta appears: use bash to inspect files"}, map[string]struct{}{"bash": {}})
	if action != "rewrite" || item == nil || !strings.Contains(item[0], "When beta") {
		t.Fatalf("action=%q item=%v", action, item)
	}

	// applyCategoryMergeResult：正常/重叠/越界/非法 TIP 重试分支。
	store5 := NewTTSERecordStore(newDreamCfg(dir))
	for _, text := range []string{"r0", "r1", "r2", "r3"} {
		store5.AddRecordDirect("fact", text, 1, &cat, false)
	}
	g := store5.FactsRecords()
	merged, kept, added, retries := applyCategoryMergeResult(store5, "fact", g, &CategoryMergeResult{
		Thinking: "t",
		Reason:   "why",
		Decisions: []CategoryMergeDecision{
			{GroupID: 0, GroupIndices: []int{0, 1}, Verdict: "MERGE", Canonical: "m01", MergeIndices: []int{0, 1}},
			{GroupID: 1, GroupIndices: []int{0, 1}, Verdict: "MERGE", Canonical: "overlap"},
			{GroupID: 2, GroupIndices: []int{2}, Verdict: "MERGE", Canonical: "too small"},
			{GroupID: 3, GroupIndices: []int{2, 3}, Verdict: "KEEP_DISTINCT"},
			{GroupID: 4, GroupIndices: []int{90, 91}, Verdict: "MERGE"},
		},
	}, nil)
	if merged != 1 || kept != 1 || len(added) != 1 || len(retries) != 0 {
		t.Fatalf("merged=%d kept=%d added=%v retries=%v", merged, kept, added, retries)
	}
	store6 := NewTTSERecordStore(newDreamCfg(dir))
	store6.AddRecordDirect("tip", "tip zero text", 1, nil, false)
	store6.AddRecordDirect("tip", "tip one text", 1, nil, false)
	tg := store6.TipsRecords()
	merged, kept, added, retries = applyCategoryMergeResult(store6, "tip", tg, &CategoryMergeResult{
		Reason: "fallback",
		Decisions: []CategoryMergeDecision{
			{GroupID: 0, GroupIndices: []int{0, 1}, Verdict: "MERGE", Canonical: "bad tip"},
		},
	}, map[string]struct{}{"bash": {}})
	if merged != 0 || kept != 1 || len(added) != 0 || len(retries) != 1 {
		t.Fatalf("tip retry merged=%d kept=%d added=%v retries=%v", merged, kept, added, retries)
	}
}

func TestDream_EmbeddingMergeAndTipInvalid(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	cfg.Embedding = &seqEmbedding{id: "fake", model: "m", query: func(s string) ([]float64, error) {
		switch {
		case strings.Contains(s, "near"):
			return []float64{1, 0}, nil
		case strings.Contains(s, "other"):
			return []float64{0, 1}, nil
		default:
			return []float64{1, 0}, nil
		}
	}}
	store := NewTTSERecordStore(cfg)
	cat := "other"
	store.AddRecordDirect("fact", "near alpha one", 2, &cat, false)
	store.AddRecordDirect("fact", "near alpha two", 1, &cat, false)
	store.AddRecordDirect("fact", "other fact", 1, &cat, false)
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.HasPrefix(prompt, DreamMergeSystem) {
			return llmschema.NewAssistantMessage("THINKING:\n同义\nREASON: 合并\nVERDICT: MERGE\nCANONICAL: near alpha merged\nMERGE_INDICES:\nKEEP_INDICES:"), nil
		}
		return nil, errors.New("unexpected prompt")
	})
	merged, kept, items, _ := DreamMerge(context.Background(), store, "fact", model, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil)
	if merged != 1 || kept != 0 || len(items) != 1 || items[0][0] != "near alpha merged" {
		t.Fatalf("merged=%d kept=%d items=%v", merged, kept, items)
	}
	if len(store.FactsRecords()) != 2 {
		t.Fatalf("facts=%v", store.FactsRecords())
	}
	// 阈值过高时无簇。
	cfgHigh := newDreamCfg(dir)
	cfgHigh.Embedding = cfg.Embedding
	cfgHigh.DreamSoftLo = 1.5
	storeHigh := NewTTSERecordStore(cfgHigh)
	storeHigh.AddRecordDirect("fact", "near alpha one", 1, &cat, false)
	storeHigh.AddRecordDirect("fact", "near alpha two", 1, &cat, false)
	if m, k, it, _ := DreamMerge(context.Background(), storeHigh, "fact", model, "mock", cfgHigh.InduceLLMPolicy, cfgHigh, "bash", nil, nil); m != 0 || k != 0 || len(it) != 0 {
		t.Fatalf("无簇不应合并: m=%d k=%d it=%v", m, k, it)
	}
	// 记录数不足返回 0；LLM 禁用返回 skipped。
	storeSmall := NewTTSERecordStore(newDreamCfg(dir))
	storeSmall.AddRecordDirect("fact", "only", 1, &cat, false)
	if m, k, _, _ := DreamMerge(context.Background(), storeSmall, "fact", model, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil); m != 0 || k != 0 {
		t.Fatal("单条记录不应合并")
	}
	cfgNoCluster := newDreamCfg(dir)
	cfgNoCluster.DreamLLMClusterEnabled = false
	if m, k, it, _ := DreamMerge(context.Background(), storeSmall, "fact", model, "mock", cfgNoCluster.InduceLLMPolicy, cfgNoCluster, "bash", nil, nil); m != 0 || k != 0 || len(it) != 0 {
		t.Fatal("未启用 embedding 且 LLM 聚类禁用应跳过")
	}
	// TIP 非法 canonical 返回 keep_invalid_tip。
	storeTip := NewTTSERecordStore(cfg)
	storeTip.AddRecordDirect("tip", "near alpha tip one", 1, nil, false)
	storeTip.AddRecordDirect("tip", "near alpha tip two", 1, nil, false)
	modelBadTip := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.HasPrefix(prompt, DreamMergeSystem) {
			return llmschema.NewAssistantMessage("THINKING:\n同义\nREASON: 合并\nVERDICT: MERGE\nCANONICAL: invalid tip shape\nMERGE_INDICES:\nKEEP_INDICES:"), nil
		}
		return nil, errors.New("unexpected")
	})
	merged, kept, items, _ = DreamMerge(context.Background(), storeTip, "tip", modelBadTip, "mock", cfg.InduceLLMPolicy, cfg, "bash", map[string]struct{}{"bash": {}}, nil)
	if merged != 0 || kept != 1 || len(items) != 0 {
		t.Fatalf("invalid tip merged=%d kept=%d items=%v", merged, kept, items)
	}
}

func TestDream_LLMClusterCategoryMergePaths(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	cat := "other"
	store := NewTTSERecordStore(cfg)
	store.AddRecordDirect("fact", "alpha duplicate rule one", 2, &cat, false)
	store.AddRecordDirect("fact", "alpha duplicate rule two", 1, &cat, false)
	store.AddRecordDirect("fact", "beta distinct rule", 1, &cat, false)
	store.AddRecordDirect("fact", "gamma distinct rule", 1, &cat, false)

	phase := 0
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		switch {
		case strings.HasPrefix(prompt, DreamClusterSystem):
			phase = 1
			return llmschema.NewAssistantMessage("THINKING:\n比较\nREASON: 同义组\nGROUPS:\n- 0,1"), nil
		case strings.HasPrefix(prompt, DreamCategoryMergeSystem):
			phase = 2
			return llmschema.NewAssistantMessage("THINKING:\n合并\nREASON: 同类\nDECISIONS:\n- group=0 | ids=0,1 | VERDICT: MERGE | CANONICAL: alpha merged rule | MERGE_INDICES: 0,1 | KEEP_INDICES:"), nil
		default:
			return nil, errors.New("unexpected prompt")
		}
	})
	merged, kept, added, clusters := DreamMerge(context.Background(), store, "fact", model, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil)
	if phase != 2 || merged != 1 || kept != 0 || len(added) != 1 || added[0][0] != "alpha merged rule" {
		t.Fatalf("phase=%d merged=%d kept=%d added=%v clusters=%+v", phase, merged, kept, added, clusters)
	}
	if len(store.FactsRecords()) != 3 {
		t.Fatalf("合并后应保留 3 条: %v", store.FactsRecords())
	}
	if !strings.Contains(store.FactsRecords()[0]["text"].(string)+store.FactsRecords()[1]["text"].(string)+store.FactsRecords()[2]["text"].(string), "alpha merged rule") {
		t.Fatalf("应写入合并规则: %v", store.FactsRecords())
	}

	// 既有簇 + ATTACH 路径。
	dir2 := t.TempDir()
	cfg2 := newDreamCfg(dir2)
	store2 := NewTTSERecordStore(cfg2)
	store2.AddRecordDirect("fact", "old member rule", 2, &cat, false)
	store2.AddRecordDirect("fact", "new one rule", 1, &cat, false)
	store2.AddRecordDirect("fact", "new two rule", 1, &cat, false)
	store2.AddRecordDirect("fact", "extra rule", 1, &cat, false)
	existing := []PersistedCluster{{ID: "c_exist", Track: "fact", Category: "other", MemberTexts: []string{"old member rule"}, Dirty: false}}
	model2 := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		switch {
		case strings.HasPrefix(prompt, DreamClusterSystem):
			return llmschema.NewAssistantMessage("THINKING:\n挂接\nREASON: 同义\nGROUPS:\nNONE\nATTACH:\n- cluster=c_exist | ids=0,1"), nil
		case strings.HasPrefix(prompt, DreamCategoryMergeSystem):
			return llmschema.NewAssistantMessage("THINKING:\n合并\nREASON: 全并\nDECISIONS:\n- group=0 | ids=0,1,2 | VERDICT: MERGE | CANONICAL: merged all rules | MERGE_INDICES: 0,1,2 | KEEP_INDICES:"), nil
		default:
			return nil, errors.New("unexpected prompt")
		}
	})
	merged, kept, added, _ = DreamMerge(context.Background(), store2, "fact", model2, "mock", cfg2.InduceLLMPolicy, cfg2, "bash", nil, existing)
	if merged != 1 {
		t.Fatalf("attach 合并失败 merged=%d kept=%d added=%v", merged, kept, added)
	}

	// Phase1 非法输出（nil partition）路径。
	store3 := NewTTSERecordStore(newDreamCfg(t.TempDir()))
	store3.AddRecordDirect("fact", "p one", 1, &cat, false)
	store3.AddRecordDirect("fact", "p two", 1, &cat, false)
	modelNil := newTTSEFakeModel(t, func(_ context.Context, _ string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage("invalid reply"), nil
	})
	if m, k, it, _ := DreamMerge(context.Background(), store3, "fact", modelNil, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil); m != 0 || k != 0 || len(it) != 0 {
		t.Fatalf("非法 Phase1 应跳过: m=%d k=%d it=%v", m, k, it)
	}
	// Phase2 非法输出（mergeOut nil）路径。
	store4 := NewTTSERecordStore(newDreamCfg(t.TempDir()))
	store4.AddRecordDirect("fact", "q one", 1, &cat, false)
	store4.AddRecordDirect("fact", "q two", 1, &cat, false)
	modelNil2 := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.HasPrefix(prompt, DreamClusterSystem) {
			return llmschema.NewAssistantMessage("THINKING:\n分组\nREASON: 同义\nGROUPS:\n- 0,1"), nil
		}
		if strings.HasPrefix(prompt, DreamCategoryMergeSystem) {
			return llmschema.NewAssistantMessage("invalid reply"), nil
		}
		return nil, errors.New("unexpected")
	})
	if m, k, it, _ := DreamMerge(context.Background(), store4, "fact", modelNil2, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil); m != 0 || k != 0 || len(it) != 0 {
		t.Fatalf("非法 Phase2 应跳过: m=%d k=%d it=%v", m, k, it)
	}
	// Phase1 成功但无组（空 partition）路径。
	store5 := NewTTSERecordStore(newDreamCfg(t.TempDir()))
	store5.AddRecordDirect("fact", "r one", 1, &cat, false)
	store5.AddRecordDirect("fact", "r two", 1, &cat, false)
	modelNoGroups := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.HasPrefix(prompt, DreamClusterSystem) {
			return llmschema.NewAssistantMessage("THINKING:\n分组\nREASON: 无近重复\nGROUPS:\nNONE"), nil
		}
		return nil, errors.New("unexpected")
	})
	if m, k, it, _ := DreamMerge(context.Background(), store5, "fact", modelNoGroups, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil); m != 0 || k != 0 || len(it) != 0 {
		t.Fatalf("无组应返回 0: m=%d k=%d it=%v", m, k, it)
	}
}

func TestDream_PurgeAndPassSkipped(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	store := NewTTSERecordStore(cfg)
	store.AddTip("bad tip zero")
	store.AddTip("good tip one")
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.HasPrefix(prompt, DreamPurgeSystem) {
			return llmschema.NewAssistantMessage("INDEX: 0 | VERDICT: PURGE | REASON: tip_malformed\nINDEX: 1 | VERDICT: KEEP | REASON: ok"), nil
		}
		return nil, errors.New("unexpected prompt")
	})
	if got := DreamPurgeTips(context.Background(), store, model, "mock", cfg.InduceLLMPolicy, cfg); got != 1 {
		t.Fatalf("purged=%d", got)
	}
	if len(store.TipsRecords()) != 1 || len(store.TipsRecords()[0]) == 0 {
		t.Fatalf("tips=%v", store.TipsRecords())
	}
	if checked, _ := store.TipsRecords()[0]["form_checked"].(bool); !checked {
		t.Fatalf("保留 TIP 应标记 form_checked: %v", store.TipsRecords()[0])
	}
	// 再次调用无未检查 TIP，命中 idle。
	if got := DreamPurgeTips(context.Background(), store, model, "mock", cfg.InduceLLMPolicy, cfg); got != 0 {
		t.Fatalf("第二次清零失败: %d", got)
	}
	// LLM 错误路径。
	storeErr := NewTTSERecordStore(newDreamCfg(t.TempDir()))
	storeErr.AddTip("bad tip zero")
	modelErr := newTTSEFakeModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return nil, errors.New("llm down")
	})
	if got := DreamPurgeTips(context.Background(), storeErr, modelErr, "mock", cfg.InduceLLMPolicy, cfg); got != 0 {
		t.Fatalf("LLM 失败应返回 0: %d", got)
	}
	if got := packUncheckedTips(store.TipsRecords(), 0, 100); got != nil {
		t.Fatalf("非法 batchSize 应返回 nil: %v", got)
	}
	if got := packUncheckedTips([]map[string]any{{"text": ""}, {"text": "abc"}}, 10, 100); len(got) != 1 {
		t.Fatalf("空文本应跳过: %v", got)
	}
	// Pass skipped 分支。
	cfgSkip := newDreamCfg(dir)
	cfgSkip.DreamEnabled = false
	res, _, err := RunDreamPass(context.Background(), store, cfgSkip, model, "mock", "", nil, 0)
	if err != nil || !res.Skipped || res.SkipReason == "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestDream_FullPassWithEmbeddingAndPurge(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	cfg.Embedding = &seqEmbedding{id: "fake", model: "m", query: func(s string) ([]float64, error) {
		if strings.Contains(s, "near") {
			return []float64{1, 0}, nil
		}
		return []float64{0, 1}, nil
	}}
	store := NewTTSERecordStore(cfg)
	store.AddRecordDirect("tip", "When alpha appears: use bash to inspect files", 1, nil, false)
	store.AddRecordDirect("tip", "When beta appears: use bash to inspect files", 1, nil, false)
	cat := "other"
	store.AddRecordDirect("fact", "near fact one", 1, &cat, false)
	store.AddRecordDirect("fact", "near fact two", 1, &cat, false)
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		switch {
		case strings.HasPrefix(prompt, DreamMergeSystem):
			return llmschema.NewAssistantMessage("THINKING:\n同义\nREASON: 合并\nVERDICT: MERGE\nCANONICAL: near merged fact\nMERGE_INDICES:\nKEEP_INDICES:"), nil
		case strings.HasPrefix(prompt, DreamPurgeSystem):
			return llmschema.NewAssistantMessage("INDEX: 0 | VERDICT: KEEP | REASON: ok\nINDEX: 1 | VERDICT: KEEP | REASON: ok"), nil
		default:
			return nil, errors.New("unexpected prompt")
		}
	})
	res, state, err := RunDreamPass(context.Background(), store, cfg, model, "mock", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped || res.MergedClusters != 1 || res.PurgedTips != 0 {
		t.Fatalf("res=%+v", res)
	}
	if state.LastMergedClusters != 1 || state.NonFollowupCount != 0 || state.LastDreamAt <= 0 {
		t.Fatalf("state=%+v", state)
	}
	if _, err := os.Stat(cfg.ResolvedDreamStatePath()); err != nil {
		t.Fatal(err)
	}
}

func TestDream_EmbeddingMergeEdgeBranches(t *testing.T) {
	dir := t.TempDir()
	cfg := newDreamCfg(dir)
	cfg.Embedding = &seqEmbedding{id: "fake", model: "m", query: func(s string) ([]float64, error) {
		if strings.Contains(s, "near") {
			return []float64{1, 0}, nil
		}
		return []float64{0, 1}, nil
	}}
	cfg.DreamMaxLLMMerges = -1
	cfg.DreamMergeMaxRules = 0
	store := NewTTSERecordStore(cfg)
	catOther := "other"
	catSingle := "single"
	store.AddRecordDirect("fact", "near alpha one", 1, &catOther, false)
	store.AddRecordDirect("fact", "near alpha two", 1, &catOther, false)
	store.AddRecordDirect("fact", "lonely rule", 1, &catSingle, false)
	model := newTTSEFakeModel(t, func(_ context.Context, _ string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage("invalid merge output"), nil
	})
	if m, k, items, _ := DreamMerge(context.Background(), store, "fact", model, "mock", cfg.InduceLLMPolicy, cfg, "bash", nil, nil); m != 0 || k != 0 || len(items) != 0 {
		t.Fatalf("非法裁决应跳过: m=%d k=%d items=%v", m, k, items)
	}
	// budget=0 时循环直接 break。
	cfgZero := newDreamCfg(dir)
	cfgZero.Embedding = cfg.Embedding
	cfgZero.DreamMaxLLMMerges = 0
	storeZero := NewTTSERecordStore(cfgZero)
	storeZero.AddRecordDirect("fact", "near alpha one", 1, &catOther, false)
	storeZero.AddRecordDirect("fact", "near alpha two", 1, &catOther, false)
	if m, k, items, _ := DreamMerge(context.Background(), storeZero, "fact", model, "mock", cfgZero.InduceLLMPolicy, cfgZero, "bash", nil, nil); m != 0 || k != 0 || len(items) != 0 {
		t.Fatalf("零预算应跳过: m=%d k=%d items=%v", m, k, items)
	}
}
