package ttse

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestBM25Index_增删改分词与打分(t *testing.T) {
	idx := NewBM25Index()
	idx.AddDocument("d1", "matplotlib Chinese chart font")
	idx.AddDocument("d2", "python open-meteo weather data")
	idx.AddDocument("d3", "matplotlib chart styling")
	scores := idx.Score("matplotlib chart")
	if scores["d1"] <= 0 || scores["d3"] <= 0 || scores["d2"] != 0 {
		t.Fatalf("BM25 打分不符: %v", scores)
	}
	if scores["d3"] <= scores["d2"] {
		t.Fatalf("d2 不应得分: %v", scores)
	}
	// 重复 add 同 id 替换。
	idx.AddDocument("d2", "matplotlib matplotlib matplotlib")
	if idx.docCount != 3 {
		t.Fatalf("docCount=%d want 3", idx.docCount)
	}
	if idx.Score("matplotlib")["d2"] <= 0 {
		t.Fatalf("替换后的文档应得分")
	}
	if !idx.RemoveDocument("d2") || idx.RemoveDocument("d2") {
		t.Fatalf("删除语义不符")
	}
	if idx.docCount != 2 {
		t.Fatalf("删除后 docCount=%d want 2", idx.docCount)
	}
	// 中文切词也可检索。
	idx.AddDocument("zh", "配置 matplotlib 中文字体设置")
	if idx.Score("中文字体")["zh"] <= 0 {
		t.Fatalf("中文查询应命中")
	}
	// JSON 往返。
	data := idx.ToJSON()
	restored := BM25IndexFromJSON(data)
	if restored.docCount != idx.docCount || len(restored.docs) != len(idx.docs) {
		t.Fatalf("JSON 往返不一致: %+v", restored)
	}
	// 版本不匹配回空索引。
	data["tokenizer"] = "old"
	if got := BM25IndexFromJSON(data); got.docCount != 0 {
		t.Fatalf("tokenizer 不匹配应回空索引")
	}
}

func TestTTSEIndex_Sidecar持久化与Align(t *testing.T) {
	root := t.TempDir()
	idx := NewTTSEIndex(root)
	rec := map[string]any{"text": "matplotlib chart font", "count": 1}
	idx.UpsertBM25(rec, "fact", "data-analytics-and-visualization")
	if getString(rec, "id") == "" {
		t.Fatalf("upsert 应写入稳定 id")
	}
	allPath := filepath.Join(root, "bm25", "all_fact.json")
	catPath := filepath.Join(root, "bm25", "data-analytics-and-visualization_fact.json")
	for _, path := range []string{allPath, catPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("缺 sidecar %s: %v", path, err)
		}
	}
	// 新索引从磁盘恢复。
	idx2 := NewTTSEIndex(root)
	if got := idx2.ScoreBM25("matplotlib", "fact", ""); got[getString(rec, "id")] <= 0 {
		t.Fatalf("sidecar 恢复打分不符: %v", got)
	}
	// Move 迁移类目。
	idx2.Move(rec, "fact", "data-analytics-and-visualization", "software-engineering-devops")
	if _, err := os.Stat(catPath); err == nil {
		// 旧 cache 仍在但文档为空；文件可保留空索引（Python persist 仍写旧 key 空索引）。
		old := idx2.loadBM25("data-analytics-and-visualization", "fact")
		if _, exists := old.docs[getString(rec, "id")]; exists {
			t.Fatalf("旧类目不应仍含文档")
		}
	}
	if got := idx2.ScoreBM25("matplotlib", "fact", "software-engineering-devops"); got[getString(rec, "id")] <= 0 {
		t.Fatalf("新类目未索引: %v", got)
	}
	// Delete 清理 all 与 category。
	idx2.DeleteBM25(rec, "fact", "software-engineering-devops")
	if got := idx2.ScoreBM25("matplotlib", "fact", ""); len(got) != 0 {
		t.Fatalf("删除后 all 仍命中: %v", got)
	}
	// Align 清理 stale sidecar 并重建。
	stale := filepath.Join(root, "bm25", "stale_fact.json")
	if err := os.WriteFile(stale, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	facts := []map[string]any{{"text": "alpha beta", "count": 1, "category": "other"}}
	tips := []map[string]any{{"text": "When x: use bash to run", "count": 1, "category": "other"}}
	idx3 := NewTTSEIndex(root)
	catFn := func(r map[string]any) string { return NormalizeCategory(getString(r, "category")) }
	idx3.Align(facts, tips, catFn)
	if _, err := os.Stat(stale); err == nil {
		t.Fatalf("stale sidecar 未清理")
	}
	if got := idx3.ScoreBM25("alpha", "fact", ""); len(got) != 1 {
		t.Fatalf("align 后 all_fact 打分数不符: %v", got)
	}
	if got := idx3.ScoreBM25("bash", "tip", "other"); len(got) != 1 {
		t.Fatalf("align 后 category_tip 打分数不符: %v", got)
	}
	// 二次 Align 幂等（不报错）。
	idx3.Align(facts, tips, catFn)
}

func TestTTSEIndex_RankTrack与Retrieve(t *testing.T) {
	root := t.TempDir()
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(root, "bank.json")
	cfg.ConsultRetrieveMode = "bm25"
	ResetSharedStoresForTest()
	store := NewTTSERecordStore(cfg)
	defer ResetSharedStoresForTest()
	// 池大小 2，top_k=1 → BM25 排序。
	store.AddFact("matplotlib Chinese chart font rendering")
	store.AddFact("open-meteo weather temperature chart")
	idx := store.indexRef()
	facts, _ := store.ConsultPool("")
	hits, mode := idx.RankTrack(facts, "matplotlib font", 1, 60, "", "fact", "bm25")
	if mode != "bm25" || len(hits) != 1 || getString(hits[0], "text") != "matplotlib Chinese chart font rendering" {
		t.Fatalf("RankTrack bm25 不符: mode=%s hits=%+v", mode, hits)
	}
	// pool <= top_k → dump。
	hits, mode = idx.RankTrack(facts, "anything", 5, 60, "", "fact", "hybrid")
	if mode != "dump" || len(hits) != 2 {
		t.Fatalf("pool<=topK 应 dump: mode=%s len=%d", mode, len(hits))
	}
	// 空池。
	hits, mode = idx.RankTrack(nil, "q", 5, 60, "", "fact", "bm25")
	if mode != "dump" || len(hits) != 0 {
		t.Fatalf("空池应 dump")
	}
	// hybrid/embed 无 embedding 时降级 bm25。
	hits, mode = idx.RankTrack(facts, "open-meteo weather", 1, 60, "", "fact", "hybrid")
	if mode != "bm25" || len(hits) != 1 || getString(hits[0], "text") != "open-meteo weather temperature chart" {
		t.Fatalf("hybrid 降级不符: mode=%s hits=%+v", mode, hits)
	}
	_, mode = idx.RankTrack(facts, "zzz-no-match", 1, 60, "", "fact", "embed")
	if mode != "dump" {
		t.Fatalf("无分应 dump: %s", mode)
	}
	res := idx.Retrieve(store, "matplotlib", "", 1, 60, "")
	if res.FactMode != "bm25" || len(res.Facts) != 1 || len(res.Tips) != 0 || res.Mode() != "bm25" {
		t.Fatalf("Retrieve 不符: %+v", res)
	}
	emptyQuery := idx.Retrieve(store, "  ", "", 1, 60, "")
	if emptyQuery.FactMode != "dump" || len(emptyQuery.Facts) != 2 {
		t.Fatalf("空 query 应 dump: %+v", emptyQuery)
	}
	// Mode 取较强者。
	if got := (RetrieveRulesResult{FactMode: "dump", TipMode: "hybrid"}).Mode(); got != "hybrid" {
		t.Fatalf("Mode 取强者不符: %s", got)
	}
}

func TestStore_IndexHooks联动(t *testing.T) {
	ResetSharedStoresForTest()
	dir := t.TempDir()
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	store := NewTTSERecordStore(cfg)
	defer ResetSharedStoresForTest()
	store.AddFact("hook fact alpha")
	facts := store.FactsRecords()
	id := EnsureID(facts[0], "fact")
	idx := store.indexRef()
	if got := idx.ScoreBM25("alpha", "fact", "other"); got[id] <= 0 {
		t.Fatalf("新增后 all/category BM25 未含记录: %v", got)
	}
	store.SetCategories([]CategoryAssignment{{Text: "hook fact alpha", RType: "fact", Category: "software-engineering-devops"}})
	if got := idx.ScoreBM25("alpha", "fact", "software-engineering-devops"); got[id] <= 0 {
		t.Fatalf("分类迁移后新类目未索引: %v", got)
	}
	if got := idx.ScoreBM25("alpha", "fact", "other"); len(got) != 0 {
		t.Fatalf("分类迁移后旧类目仍命中: %v", got)
	}
	store.Retire("hook fact alpha", "fact", "bad", "", true)
	if got := idx.ScoreBM25("alpha", "fact", ""); len(got) != 0 {
		t.Fatalf("retire 后索引未删: %v", got)
	}
}

func TestTTSEIndex_并发RetrieveAlign与写路径无竞争(t *testing.T) {
	store, _, _ := newTestStore(t)
	store.AddFact("matplotlib Chinese chart font")
	idx := store.indexRef()
	facts := store.FactsRecords()
	tips := store.TipsRecords()
	catFn := func(r map[string]any) string {
		return NormalizeCategory(getString(r, "category"))
	}
	for _, r := range append(append([]map[string]any{}, facts...), tips...) {
		EnsureID(r, "fact")
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				_ = idx.Retrieve(store, "matplotlib", "", 1, 60, "bm25")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				idx.Align(facts, tips, catFn)
			}
		}()
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				rec := map[string]any{"text": fmt.Sprintf("concurrent rule %d %d", worker, j)}
				idx.UpsertBM25(rec, "fact", "other")
				_ = idx.ScoreBM25("concurrent", "fact", "")
				idx.Move(rec, "fact", "other", "software-engineering-devops")
				idx.DeleteBM25(rec, "fact", "software-engineering-devops")
			}
		}(i)
	}
	wg.Wait()
}
