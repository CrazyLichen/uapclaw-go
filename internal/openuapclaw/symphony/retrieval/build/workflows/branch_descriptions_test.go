package workflows

import (
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// TestEnrichBranchDescriptions 分支描述增补全链
func TestEnrichBranchDescriptions(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "a", "type": "branch", "description": "A base\n\nRepresentative descendants: old"},
		{"cid": "a.b", "type": "skill", "description": "leaf"},
	}
	records := []build.CatalogRecord{
		{WorkerID: "w1", CID: "a.b.c1", Name: "Alpha Tool", Description: "alpha desc for testing"},
		{WorkerID: "w2", CID: "a.b.c2", Name: "Beta Mail", Description: "beta mail handling"},
	}
	out := EnrichBranchDescriptions(nodes, records)
	if len(out) != 2 {
		t.Fatalf("节点数=%d", len(out))
	}
	desc := out[0]["description"].(string)
	if !strings.HasPrefix(desc, "A base") {
		t.Fatalf("基础段应剥曝光保留: %q", desc)
	}
	if !strings.Contains(desc, "Covers 2 descendant skills.") {
		t.Fatalf("覆盖数缺失: %q", desc)
	}
	if !strings.Contains(desc, "Representative keywords:") {
		t.Fatal("关键词段缺失")
	}
	if !strings.Contains(desc, "Representative descendants: ") {
		t.Fatal("样本段缺失")
	}
	// 叶节点不动
	if out[1]["description"] != "leaf" {
		t.Fatal("叶描述被改")
	}
}

// TestStripBranchExposure 剥段
func TestStripBranchExposure(t *testing.T) {
	if got := StripBranchExposure("head\n\nRepresentative descendants: x"); got != "head" {
		t.Fatalf("got %q", got)
	}
	if got := StripBranchExposure("no marker"); got != "no marker" {
		t.Fatalf("无标记应原样: %q", got)
	}
}

// TestSampleCatalogRecords 新颖度贪心
func TestSampleCatalogRecords(t *testing.T) {
	records := []build.CatalogRecord{
		{WorkerID: "dup-a", CID: "x.1", Name: "Same Name", Description: "shared keywords only here and there"},
		{WorkerID: "dup-b", CID: "x.2", Name: "Same Name", Description: "shared keywords only here and there"},
		{WorkerID: "uniq", CID: "x.3", Name: "Unique Widget", Description: "completely different vocabulary terms"},
	}
	samples := SampleCatalogRecords(records, 2)
	if len(samples) != 2 {
		t.Fatalf("样本数=%d", len(samples))
	}
	ids := map[string]bool{}
	for _, s := range samples {
		ids[s.WorkerID] = true
	}
	// 新颖度高的 uniq 应入选
	if !ids["uniq"] {
		t.Fatalf("新颖度采样漂移: %v", ids)
	}
	if len(SampleCatalogRecords(records, 0)) != 0 {
		t.Fatal("limit=0 应空")
	}
}

// TestFormatCatalogRecordSnippet 摘要行
func TestFormatCatalogRecordSnippet(t *testing.T) {
	long := strings.Repeat("字", 120)
	rec := build.CatalogRecord{WorkerID: "w", Name: "N", Description: long}
	got := FormatCatalogRecordSnippet(rec)
	if !strings.HasSuffix(got, "...") || len([]rune(got)) > 96+3+len("N: ") {
		t.Fatalf("截断漂移: %d", len([]rune(got)))
	}
	// 空描述回退纯名
	if got := FormatCatalogRecordSnippet(build.CatalogRecord{WorkerID: "w", Name: ""}); got != "w" {
		t.Fatalf("got %q", got)
	}
}

// TestCollectBranchKeywords 词频排序
func TestCollectBranchKeywords(t *testing.T) {
	records := []build.CatalogRecord{
		{WorkerID: "a", CID: "x", Name: "mail send", Description: "mail send mail"},
		{WorkerID: "b", CID: "y", Name: "mail reply", Description: "reply"},
	}
	keywords := CollectBranchKeywords(records, 2)
	if len(keywords) != 2 || keywords[0] != "mail" {
		t.Fatalf("词频序漂移: %v", keywords)
	}
	if CollectBranchKeywords(nil, 8) != nil {
		t.Fatal("空应 nil")
	}
}
