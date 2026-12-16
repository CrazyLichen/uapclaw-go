package vector_store

// chroma_restart_test.go 生产构造"写入→重启→查询"回归（2026-12-16 批）：
// kb.search 重启后恒 0 hits 的最小复现/回归用例——生产同款构造
// （PersistentClient + GetOrCreateCollection HNSW options + Upsert）写入后
// 关闭重开查询，通过=持久化闭环；复现 0=缺陷仍在本层。
import (
	"context"
	"path/filepath"
	"testing"

	chromav2 "github.com/amikos-tech/chroma-go/pkg/api/v2"
	"github.com/amikos-tech/chroma-go/pkg/embeddings"
)

func TestChromaV2_生产构造写入重启后可查询(t *testing.T) {
	if testing.Short() {
		t.Skip("chroma FFI 实测")
	}
	chromaPath := t.TempDir()
	client, err := CreateChromaClient("kb_testkb", chromaPath)
	if err != nil {
		t.Fatalf("CreateChromaClient: %v", err)
	}
	// 对齐生产：EF 显式注入（nil 时 v2 走 ONNX 分支报 null pointer）
	col, err := client.GetOrCreateCollection(context.Background(), "kb_testkb",
		append(
			buildChromaHNSWCreateOptions("cosine",
				map[string]any{"space": "cosine"},
				map[string]any{"ef_search": 100}),
			chromav2.WithEmbeddingFunctionCreate(embeddings.NewConsistentHashEmbeddingFunction()),
		)...,
	)
	if err != nil {
		t.Fatalf("GetOrCreateCollection: %v", err)
	}
	err = col.Upsert(context.Background(),
		chromav2.WithIDs("a", "b", "c"),
		chromav2.WithEmbeddings(embeddings.NewEmbeddingFromFloat64([]float64{1, 0, 0, 0}),
			embeddings.NewEmbeddingFromFloat64([]float64{0, 1, 0, 0}),
			embeddings.NewEmbeddingFromFloat64([]float64{0, 0, 1, 0})),
	)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// 盘上形态取证（对照生产"hnsw 目录缺失"）
	if entries, err := filepath.Glob(filepath.Join(chromaPath, "*")); err == nil {
		for _, e := range entries {
			t.Logf("[盘上] %s", e)
		}
	}
	client2, err := CreateChromaClient("kb_testkb", chromaPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = client2.Close() }()
	col2, err := client2.GetCollection(context.Background(), "kb_testkb")
	if err != nil {
		t.Fatalf("reopen get: %v", err)
	}
	res, qerr := col2.Query(context.Background(),
		chromav2.WithQueryEmbeddings(embeddings.NewEmbeddingFromFloat64([]float64{1, 0, 0, 0})),
		chromav2.WithNResults(3),
		chromav2.WithInclude(chromav2.IncludeDocuments, chromav2.IncludeMetadatas, chromav2.IncludeDistances),
	)
	if qerr != nil {
		t.Fatalf("query: %v", qerr)
	}
	got := 0
	if groups := res.GetIDGroups(); len(groups) > 0 {
		got = len(groups[0])
	}
	t.Logf("[生产构造] 重启后查询命中 %d 条", got)
	if got != 3 {
		t.Fatalf("生产构造重启后应命中 3 条, got %d", got)
	}
}
