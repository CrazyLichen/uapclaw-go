//go:build integration

package ttse

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chromaTestEmbedding 确定性 4 维 embedding provider（用于本地 Chroma 集成测试）。
type chromaTestEmbedding struct {
	id        string
	model     string
	failQuery bool
}

func (e *chromaTestEmbedding) ID() string { return e.id }

func (e *chromaTestEmbedding) Model() string { return e.model }

func (e *chromaTestEmbedding) vec(text string) []float64 {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "alpha"):
		return []float64{1, 0, 0, 0}
	case strings.Contains(lower, "beta"):
		return []float64{0, 1, 0, 0}
	default:
		return []float64{0, 0, 1, 0}
	}
}

func (e *chromaTestEmbedding) EmbedQuery(_ context.Context, text string) ([]float64, error) {
	if e.failQuery {
		return nil, errors.New("embed down")
	}
	return e.vec(text), nil
}

func (e *chromaTestEmbedding) EmbedDocuments(_ context.Context, texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i, text := range texts {
		out[i] = e.vec(text)
	}
	return out, nil
}

func newChromaTestStore(t *testing.T, dir string, e EmbeddingProvider) *TTSERecordStore {
	t.Helper()
	ResetSharedStoresForTest()
	t.Cleanup(ResetSharedStoresForTest)
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	cfg.Embedding = e
	return NewTTSERecordStore(cfg)
}

// TestChroma_本地重建后可检索 验证 Chroma 懒重建、指纹落盘与过滤检索。
func TestChroma_本地重建后可检索(t *testing.T) {
	if testing.Short() {
		t.Skip("真实 chroma-local")
	}
	dir := t.TempDir()
	e := &chromaTestEmbedding{id: "fake", model: "m1"}
	store := newChromaTestStore(t, dir, e)
	store.AddFact("alpha widget fact")
	store.AddFact("beta widget fact")
	idx := store.indexRef()
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "chroma", "fingerprint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "fake:m1") {
		t.Fatalf("fingerprint=%s", raw)
	}
	hits, err := idx.SearchChroma(context.Background(), store, "alpha widget query", "fact", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].ID == "" {
		t.Fatalf("hits=%+v", hits)
	}
	facts := store.FactsRecords()
	var alphaID string
	for _, rec := range facts {
		if strings.Contains(getString(rec, "text"), "alpha") {
			alphaID = EnsureID(rec, "fact")
		}
	}
	if hits[0].ID != alphaID {
		t.Fatalf("top hit=%s want alpha=%s", hits[0].ID, alphaID)
	}
	tipHits, err := idx.SearchChroma(context.Background(), store, "alpha widget query", "tip", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(tipHits) != 0 {
		t.Fatalf("track 过滤失败 tips=%+v", tipHits)
	}
}

// TestChroma_指纹变化触发重建 验证 provider 指纹变化后重新全量构建。
func TestChroma_指纹变化触发重建(t *testing.T) {
	dir := t.TempDir()
	e := &chromaTestEmbedding{id: "fake", model: "m1"}
	store := newChromaTestStore(t, dir, e)
	store.AddFact("alpha widget fact")
	idx := store.indexRef()
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	e2 := &chromaTestEmbedding{id: "fake", model: "m2"}
	store.AttachEmbedding(e2)
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "chroma", "fingerprint.json"))
	if err != nil || !strings.Contains(string(raw), "m2") {
		t.Fatalf("raw=%s err=%v", raw, err)
	}
	hits, err := idx.SearchChroma(context.Background(), store, "alpha query", "fact", "", 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
}

// TestChroma_增量写入删除与类目迁移 验证单条 upsert/delete/move 与 Chroma 同步。
func TestChroma_增量写入删除与类目迁移(t *testing.T) {
	dir := t.TempDir()
	e := &chromaTestEmbedding{id: "fake", model: "m1"}
	store := newChromaTestStore(t, dir, e)
	store.AddFact("alpha widget fact")
	idx := store.indexRef()
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	store.AddFact("gamma widget fact")
	hits, err := idx.SearchChroma(context.Background(), store, "gamma query", "fact", "", 1)
	if err != nil || len(hits) == 0 {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
	var gammaID string
	for _, rec := range store.FactsRecords() {
		if strings.Contains(getString(rec, "text"), "gamma") {
			gammaID = EnsureID(rec, "fact")
		}
	}
	if hits[0].ID != gammaID {
		t.Fatalf("gamma hit=%s want=%s", hits[0].ID, gammaID)
	}
	store.DeleteRecord("gamma widget fact", "fact", false)
	hits, err = idx.SearchChroma(context.Background(), store, "gamma query", "fact", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		if hit.ID == gammaID {
			t.Fatalf("删除后仍命中 gamma: %+v", hits)
		}
	}
	store.SetCategories([]CategoryAssignment{{
		Text: "alpha widget fact", RType: "fact", Category: "software-engineering-devops",
	}})
	categorized, err := idx.SearchChroma(context.Background(), store, "alpha query", "fact", "software-engineering-devops", 1)
	if err != nil || len(categorized) != 1 {
		t.Fatalf("新类目检索失败 hits=%+v err=%v", categorized, err)
	}
	oldCategory, err := idx.SearchChroma(context.Background(), store, "alpha query", "fact", "other", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range oldCategory {
		if strings.Contains(hit.ID, "alpha") {
			t.Fatalf("旧类目不应命中 alpha: %+v", oldCategory)
		}
	}
}

// TestChroma_失败降级 验证探测失败与 Chroma 不可用时回退 BM25 且不穿透错误。
func TestChroma_失败降级(t *testing.T) {
	dir := t.TempDir()
	e := &chromaTestEmbedding{id: "fake", model: "m1"}
	store := newChromaTestStore(t, dir, e)
	store.AddFact("alpha widget fact")
	store.AddFact("beta widget fact")
	idx := store.indexRef()
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	idx.chromaMu.Lock()
	idx.chromaFailed = true
	idx.chroma = nil
	idx.chromaMu.Unlock()
	facts := store.FactsRecords()
	hits, mode := idx.RankTrack(facts, "alpha", 1, 60, "", "fact", "hybrid")
	if mode != retrieveModeBM25 || len(hits) != 1 || !strings.Contains(getString(hits[0], "text"), "alpha") {
		t.Fatalf("Chroma 不可用应回退 bm25: mode=%s hits=%+v", mode, hits)
	}
	// provider 探测失败：EnsureChroma 直接返回且 RankTrack 降级。
	dir2 := t.TempDir()
	failing := &chromaTestEmbedding{id: "bad", model: "m1", failQuery: true}
	store2 := newChromaTestStore(t, dir2, failing)
	store2.AddFact("alpha widget fact")
	store2.AddFact("beta widget fact")
	hits2, mode2 := store2.indexRef().RankTrack(store2.FactsRecords(), "alpha", 1, 60, "", "fact", "hybrid")
	if mode2 != retrieveModeBM25 || len(hits2) != 1 {
		t.Fatalf("探针失败应回退 bm25: mode=%s hits=%+v", mode2, hits2)
	}
	fn, _ := store2.indexRef().SearchChroma(context.Background(), store2, "alpha", "fact", "", 2)
	if len(fn) != 0 {
		t.Fatalf("探针失败不应返回向量结果: %+v", fn)
	}
}
