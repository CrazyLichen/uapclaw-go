package ttse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderCatalogMarkdown(t *testing.T) {
	if got := RenderCatalogMarkdown(map[string]int{}, nil); !strings.Contains(got, "(empty)") {
		t.Fatalf("空目录应含 (empty): %s", got)
	}
	got := RenderCatalogMarkdown(map[string]int{
		"data-analytics-and-visualization": 2,
		"other":                            1,
		"software-engineering-devops":      0,
	}, nil)
	if !strings.Contains(got, "- `data-analytics-and-visualization` — Data analytics, BI and visualization (2)") {
		t.Fatalf("数据类目行不符: %s", got)
	}
	if !strings.Contains(got, "- `other` — Other (1)") || strings.Contains(got, "software-engineering-devops") {
		t.Fatalf("零计数应跳过且 other 保留: %s", got)
	}
}

func TestProjectCatalog_文件投影与清理(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	store.AddFact("fact a")
	store.AddTip("tip a")
	store.SetCategories([]CategoryAssignment{
		{Text: "fact a", RType: "fact", Category: "data-analytics-and-visualization"},
		{Text: "tip a", RType: "tip", Category: "data-analytics-and-visualization"},
	})
	root := filepath.Dir(cfg.StorePath)
	// 预置一个 stale 类目目录，应被清理。
	stale := filepath.Join(root, "by_cat", "old-cat")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	ProjectCatalog(store)
	catMD, err := os.ReadFile(filepath.Join(root, "CATALOG.md"))
	if err != nil || !strings.Contains(string(catMD), "data-analytics-and-visualization` — Data analytics, BI and visualization (2)") {
		t.Fatalf("CATALOG.md 不符: %v %s", err, catMD)
	}
	raw, err := os.ReadFile(filepath.Join(root, "index.json"))
	if err != nil {
		t.Fatalf("index.json 缺失: %v", err)
	}
	var index map[string]any
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatalf("index.json 非法: %v", err)
	}
	counts, _ := index["counts"].(map[string]any)
	if len(counts) != 1 || counts["data-analytics-and-visualization"].(float64) != 2 {
		t.Fatalf("index counts=%v", index)
	}
	if _, ok := index["updated_at"]; !ok {
		t.Fatalf("index 缺 updated_at")
	}
	summary, err := os.ReadFile(filepath.Join(root, "by_cat", "data-analytics-and-visualization", "SUMMARY.md"))
	if err != nil || !strings.Contains(string(summary), "# Environment Facts") || !strings.Contains(string(summary), "# Task Tactics") {
		t.Fatalf("SUMMARY.md 不符: %v %s", err, summary)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatalf("stale by_cat 目录未清理")
	}
	// 空 store_path 无操作。
	emptyCfg := NewTTSEConfig()
	emptyCfg.StorePath = ""
	ProjectCatalog(NewTTSERecordStore(emptyCfg))
	// safeCategoryID 归一。
	if got := safeCategoryID("bogus/路径"); got != OtherCategory {
		t.Fatalf("safeCategoryID=%q", got)
	}
	if got := safeCategoryID("media-multimodal-and-creative"); got != "media-multimodal-and-creative" {
		t.Fatalf("safeCategoryID=%q", got)
	}
	if got := CatalogDir(""); got != "." {
		t.Fatalf("CatalogDir 空=%q", got)
	}
}
