package ttse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) (*TTSERecordStore, *TTSEConfig, string) {
	t.Helper()
	ResetSharedStoresForTest()
	dir := t.TempDir()
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, ".ttse", "work", "bank.json")
	store := NewTTSERecordStore(cfg)
	t.Cleanup(func() {
		store.CancelInjectPersist()
		ResetSharedStoresForTest()
	})
	return store, cfg, dir
}

func TestSharedStore_同路径共享与空路径不缓存(t *testing.T) {
	ResetSharedStoresForTest()
	dir := t.TempDir()
	cfg1 := NewTTSEConfig()
	cfg1.StorePath = filepath.Join(dir, "a", "..", "bank.json")
	cfg2 := NewTTSEConfig()
	cfg2.StorePath = filepath.Join(dir, "bank.json")
	s1 := SharedStore(cfg1)
	s2 := SharedStore(cfg2)
	if s1 != s2 {
		t.Fatalf("同路径应共享同一实例")
	}
	emptyCfg1 := NewTTSEConfig()
	emptyCfg1.StorePath = ""
	emptyCfg2 := NewTTSEConfig()
	emptyCfg2.StorePath = ""
	empty1 := SharedStore(emptyCfg1)
	empty2 := SharedStore(emptyCfg2)
	if empty1 == empty2 {
		t.Fatalf("空 store_path 不应缓存")
	}
	ResetSharedStoresForTest()
}

func TestStore_添加去重合并与持久化(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	if store.AddFact("  ") {
		t.Fatalf("空文本不应新增")
	}
	if !store.AddFact("matplotlib 默认字体缺中文字形") {
		t.Fatalf("首次 FACT 应新增")
	}
	if store.AddFact("matplotlib 默认字体缺中文字形") {
		t.Fatalf("重复 FACT 不应算新增")
	}
	if store.AddFact("Windows 环境 matplotlib 默认字体缺中文字形需要设置字体") {
		// 子串包含（已有是新的子串）→ 合并
		t.Fatalf("应被子串去重合并（不应记为新增）")
	}
	recs := store.FactsRecords()
	if len(recs) != 1 || getInt(recs[0], "count") != 3 {
		t.Fatalf("合并次数不符: %+v", recs)
	}
	if !store.AddTip("When a chart needs Chinese labels: use python_exec to set Microsoft YaHei") {
		t.Fatalf("TIP 首次应新增")
	}
	if got := len(store.TipsTexts()); got != 1 {
		t.Fatalf("tips=%d", got)
	}
	// count 更新后按 desc 排序。
	store.AddTip("When another condition: use bash to do something")
	store.AddTip("When a chart needs Chinese labels: use python_exec to set Microsoft YaHei")
	tips := store.TipsRecords()
	if len(tips) != 2 || getInt(tips[0], "count") != 2 {
		t.Fatalf("count 排序不符: %+v", tips)
	}
	// JSON 持久化字段。
	raw, err := os.ReadFile(cfg.StorePath)
	if err != nil {
		t.Fatalf("读取 bank 失败: %v", err)
	}
	var payload map[string][]map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("bank JSON 非法: %v", err)
	}
	if len(payload["facts"]) != 1 || len(payload["tips"]) != 2 || len(payload["retired"]) != 0 {
		t.Fatalf("bank 结构不符: %+v", payload)
	}
	if _, exists := payload["facts"][0]["last_injected_at"]; !exists {
		t.Fatalf("缺少 last_injected_at 字段")
	}
	if strings.Contains(string(raw), ".tmp") {
		t.Fatalf("不应残留 tmp")
	}
	if got := store.Stats(); got["facts"] != 1 || got["tips"] != 2 || got["retired"] != 0 {
		t.Fatalf("stats=%v", got)
	}
}

func TestStore_Retire与Delete与BumpCount(t *testing.T) {
	store, _, _ := newTestStore(t)
	store.AddTip("tip one")
	store.AddTip("tip two")
	if got := store.BumpCount("tip", "TIP ONE"); got != 2 {
		t.Fatalf("BumpCount=%d want 2", got)
	}
	if got := store.BumpCount("tip", "none"); got != 0 {
		t.Fatalf("不存在规则 BumpCount 应为 0")
	}
	if got := store.Retire("tip one", "tip", "wrong", "task-1", true); got != 1 {
		t.Fatalf("Retire=%d", got)
	}
	if got := store.Retire("tip one", "tip", "again", "", true); got != 0 {
		t.Fatalf("重复 Retire 应为 0")
	}
	if got := len(store.TipsTexts()); got != 1 {
		t.Fatalf("retire 后 active tips=%d", got)
	}
	if got := store.Stats()["retired"]; got != 1 {
		t.Fatalf("retired=%d", got)
	}
	if got := store.DeleteRecord("tip two", "tip", true); got != 1 {
		t.Fatalf("DeleteRecord=%d", got)
	}
	if len(store.TipsRecords()) != 0 || store.Stats()["retired"] != 1 {
		t.Fatalf("DeleteRecord 不应入 retired")
	}
}

func TestStore_MarkInjected与Flush(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	cfg.InjectPersistMinSecs = 3600
	cfg.InjectPersistMinHits = 1000
	store.AddFact("fact one")
	facts, _ := store.ConsultPool("")
	if updated := store.MarkInjected(append(facts, map[string]any{})); updated != 1 {
		t.Fatalf("MarkInjected=%d want 1 (空 map 跳过)", updated)
	}
	if got := store.FactsRecords()[0]["inject_hits"]; getInt(map[string]any{"v": got}, "v") != 1 {
		t.Fatalf("inject_hits=%v", got)
	}
	store.CancelInjectPersist()
	if !store.FlushInjectMetadata() {
		t.Fatalf("FlushInjectMetadata 应返回 true")
	}
	if store.FlushInjectMetadata() {
		t.Fatalf("再次 Flush 应返回 false")
	}
	raw, _ := os.ReadFile(cfg.StorePath)
	if !strings.Contains(string(raw), `"inject_hits": 1`) {
		t.Fatalf("注入时钟未落盘: %s", raw)
	}
}

func TestStore_ReloadIfDiskNewer与迁移(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	store.AddFact("old fact")
	legacy := map[string]any{
		"facts": []any{
			map[string]any{"text": "legacy fact", "count": float64(2), "created_at": float64(1700000000)},
		},
		"tips":    []any{},
		"retired": []any{},
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(cfg.StorePath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(cfg.StorePath, future, future); err != nil {
		t.Fatal(err)
	}
	if !store.ReloadIfDiskNewer() {
		t.Fatalf("应检测到磁盘更新并重载")
	}
	facts := store.FactsRecords()
	if len(facts) != 1 || getString(facts[0], "text") != "legacy fact" {
		t.Fatalf("reload 结果不符: %+v", facts)
	}
	if _, ok := facts[0]["updated_at"].(string); !ok {
		t.Fatalf("updated_at 应迁移为字符串: %+v", facts[0])
	}
	if _, ok := facts[0]["last_injected_at"].(string); !ok {
		t.Fatalf("last_injected_at 缺省应补 created_at: %+v", facts[0])
	}
	if getInt(facts[0], "count") != 2 {
		t.Fatalf("count 迁移不符")
	}
}

func TestStore_损坏文件与SetCategories与Catalog(t *testing.T) {
	ResetSharedStoresForTest()
	dir := t.TempDir()
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	if err := os.WriteFile(cfg.StorePath, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewTTSERecordStore(cfg)
	if len(store.FactsRecords()) != 0 {
		t.Fatalf("损坏文件应按空库处理")
	}
	store.AddFact("fact a")
	store.AddTip("tip a")
	if updated := store.SetCategories([]CategoryAssignment{
		{Text: "fact a", RType: "fact", Category: "data-analytics-and-visualization"},
		{Text: "tip a", RType: "tip", Category: "bogus"},
	}); updated != 2 {
		t.Fatalf("SetCategories=%d want 2", updated)
	}
	if got := store.RecordCategory(store.FactsRecords()[0]); got != "data-analytics-and-visualization" {
		t.Fatalf("fact 类目=%q", got)
	}
	if got := store.RecordCategory(store.TipsRecords()[0]); got != OtherCategory {
		t.Fatalf("非法类目应归 other: %q", got)
	}
	counts := store.CatalogCounts()
	if counts["data-analytics-and-visualization"] != 1 || counts[OtherCategory] != 1 {
		t.Fatalf("catalog counts=%v", counts)
	}
	facts, tips := store.ConsultPool("data-analytics-and-visualization")
	if len(facts) != 1 || len(tips) != 0 {
		t.Fatalf("consult pool 类目过滤不符: facts=%d tips=%d", len(facts), len(tips))
	}
	flat := store.SnapshotFlat()
	if len(flat) != 2 || flat[0].RType != "fact" || flat[1].RType != "tip" {
		t.Fatalf("snapshot flat=%v", flat)
	}
	if got := store.SetCategories(nil); got != 0 {
		t.Fatalf("空 assignments 应返回 0")
	}
}

func TestStore_AddRecordDirect与RetiredSaveFalse(t *testing.T) {
	store, _, _ := newTestStore(t)
	cat := "media-multimodal-and-creative"
	rec := store.AddRecordDirect("fact", "direct fact", 3, &cat, false)
	if getInt(rec, "count") != 3 || getString(rec, "category") != cat {
		t.Fatalf("direct 记录不符: %+v", rec)
	}
	store.AddFact("temp fact")
	if got := store.Retire("temp fact", "fact", "r", "t", false); got != 1 {
		t.Fatalf("save=false Retire=%d", got)
	}
	store.CancelInjectPersist()
}

func TestStore_RetiredRecords与NormalizeRuleText(t *testing.T) {
	store, _, _ := newTestStore(t)
	if !store.AddFact("alpha rule text") {
		t.Fatal("AddFact 失败")
	}
	if removed := store.Retire("alpha rule text", "fact", "wrong", "task-1", true); removed != 1 {
		t.Fatalf("Retire removed=%d want 1", removed)
	}
	retired := store.RetiredRecords()
	if len(retired) != 1 {
		t.Fatalf("retired len=%d", len(retired))
	}
	if retired[0]["text"] != "alpha rule text" || retired[0]["rtype"] != "fact" ||
		retired[0]["reason"] != "wrong" || retired[0]["retired_at_task"] != "task-1" {
		t.Fatalf("retired record=%+v", retired[0])
	}
	// 返回副本：修改不影响内部状态。
	retired[0]["text"] = "mutated"
	if got := store.RetiredRecords()[0]["text"]; got != "alpha rule text" {
		t.Fatalf("RetiredRecords 应为副本, got %v", got)
	}
	if got := NormalizeRuleText("  A\t b \n"); got != "a b" {
		t.Fatalf("NormalizeRuleText=%q want %q", got, "a b")
	}
}

func TestStore_Config副本与SetConfig并发安全(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	cfg.ConsultTopK = 7
	store.SetConfig(*cfg)
	got1 := store.Config()
	if got1.ConsultTopK != 7 {
		t.Fatalf("SetConfig 后 ConsultTopK=%d want 7", got1.ConsultTopK)
	}
	got1.ConsultTopK = 99
	if got2 := store.Config(); got2.ConsultTopK != 7 {
		t.Fatalf("Config 必须返回副本，修改副本不应影响 store: %d", got2.ConsultTopK)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				next := *cfg
				next.ConsultTopK = (worker+j)%10 + 1
				next.ConsultRetrieveMode = []string{"bm25", "hybrid", "embed"}[j%3]
				store.SetConfig(next)
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				snapshot := store.Config()
				if snapshot == nil {
					t.Error("Config 不应为 nil")
					return
				}
				_ = snapshot.ConsultTopK
				_ = snapshot.ConsultRetrieveMode
				_ = snapshot.StorePath
			}
		}()
	}
	wg.Wait()
}
