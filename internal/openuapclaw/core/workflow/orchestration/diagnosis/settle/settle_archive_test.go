package settle

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试桩（边界替身：真实 GraphKB 管线） ────────────────────────────

// settleChunker 单块直切（沉淀案例整段单 chunk 语义，与 history 库 4000/0 配置一致）
type settleChunker struct{}

func (s *settleChunker) ChunkText(text string) ([]string, error) { return []string{text}, nil }
func (s *settleChunker) ChunkDocuments(ctx context.Context, docs []reranker.Document) ([]common.TextChunk, error) {
	out := make([]common.TextChunk, 0, len(docs))
	for _, d := range docs {
		out = append(out, common.TextChunk{ID: d.ID, Text: d.Text, DocID: d.ID, Metadata: d.Metadata})
	}
	return out, nil
}
func (s *settleChunker) Process(ctx context.Context, docs []reranker.Document) ([]common.TextChunk, error) {
	return s.ChunkDocuments(ctx, docs)
}

// settleIndexer 构建捕获桩（记录 chunk/cfg 调用，模拟成功）
type settleIndexer struct {
	calls []common.TextChunk
}

func (s *settleIndexer) Close() error { return nil }
func (s *settleIndexer) BuildIndex(ctx context.Context, chunks []common.TextChunk, config common.IndexConfig, embedModel embedding.BaseEmbedding, opts ...indexer.IndexOption) (bool, error) {
	s.calls = append(s.calls, chunks...)
	return true, nil
}
func (s *settleIndexer) UpdateIndex(ctx context.Context, chunks []common.TextChunk, docID string, config common.IndexConfig, embedModel embedding.BaseEmbedding, opts ...indexer.IndexOption) (bool, error) {
	return true, nil
}
func (s *settleIndexer) DeleteIndex(ctx context.Context, docID string, indexName string) (bool, error) {
	return true, nil
}
func (s *settleIndexer) IndexExists(ctx context.Context, indexName string) (bool, error) {
	return true, nil
}
func (s *settleIndexer) GetIndexInfo(ctx context.Context, indexName string) (map[string]any, error) {
	return nil, nil
}
func (s *settleIndexer) DatabaseName() string      { return "db" }
func (s *settleIndexer) DistanceMetric() string    { return "cosine" }
func (s *settleIndexer) TextField() string         { return "text" }
func (s *settleIndexer) VectorField() any          { return "embedding" }
func (s *settleIndexer) SparseVectorField() string { return "" }
func (s *settleIndexer) MetadataField() string     { return "metadata" }
func (s *settleIndexer) DocIDField() string        { return "doc_id" }

// settleStore 空实现桩（BuildIndex 不触真实存储；DatabaseName 校验消费）
type settleStore struct {
	vector_store.VectorStore
}

func (s *settleStore) DatabaseName() string      { return "db" }
func (s *settleStore) CheckVectorField() error   { return nil }
func (s *settleStore) DistanceMetric() string    { return "cosine" }
func (s *settleStore) TextField() string         { return "text" }
func (s *settleStore) VectorField() any          { return "embedding" }
func (s *settleStore) SparseVectorField() string { return "" }
func (s *settleStore) MetadataField() string     { return "metadata" }
func (s *settleStore) DocIDField() string        { return "doc_id" }

// newArchiveKB 真实 GraphKnowledgeBase（chunker/indexer/store 桩装配）
func newArchiveKB(t *testing.T) (*knowledgebase.GraphKnowledgeBase, *settleIndexer) {
	t.Helper()
	idx := &settleIndexer{}
	kb, err := knowledgebase.NewGraphKnowledgeBase(
		common.KnowledgeBaseConfig{KBID: "sys-diagnosis-history", IndexType: common.IndexTypeVector, UseGraph: true},
		nil, nil,
		knowledgebase.WithChunker(&settleChunker{}),
		knowledgebase.WithIndexManager(idx),
		knowledgebase.WithVectorStore(&settleStore{}),
		knowledgebase.WithStrictValidationFalse())
	require.NoError(t, err)
	return kb, idx
}

// stubState 归档输入态（history 命中 / agent 新案例）
func stubState(scope diagstate.DiagnosisScope, citations []string) *diagstate.DiagnosisState {
	return &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "推送收不到"},
		Input: diagstate.ProblemInput{
			Title: "推送收不到", Description: "高峰期必现", ProblemID: "T-123",
		},
		Conclusion: diagstate.DiagnosisConclusion{
			RootCause: "证书过期", Troubleshooting: "查 TLS 日志", Solution: "更换证书并轮换",
			Citations: citations, SourceScope: scope,
		},
	}
}

// stubLookup 按 doc_id 返回既有边（key=doc_id）
func stubLookup(byCase map[string][]common.Triple) EdgeLookup {
	return func(ctx context.Context, filter map[string]string) ([]common.Triple, error) {
		return byCase[filter["doc_id"]], nil
	}
}

// stubLookupEmpty 恒空（新问题场景）
func stubLookupEmpty() EdgeLookup {
	return func(ctx context.Context, filter map[string]string) ([]common.Triple, error) {
		return nil, nil
	}
}

// stubNeighbor 恒无近邻（保留原名）
func stubNeighbor() EntityNeighbor {
	return func(ctx context.Context, text string, topK int) ([]ScoredEntity, error) {
		return nil, nil
	}
}

// extractJSON stub 抽取输出
const stubExtractJSON = `{"symptom_brief":"推送收不到","root_cause_brief":"证书过期","component":"推送服务",
 "steps":["检查证书有效期"],"triples":[{"subject":"推送收不到","predicate":"归类","object":"证书过期"},
 {"subject":"证书过期","predicate":"方案","object":"更换证书"}]}`

func stubExtractRT() *ExtractRuntime {
	return NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return stubExtractJSON, nil
	})
}

func failExtractRT() *ExtractRuntime {
	return NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "", exception.BuildError(exception.StatusToolExecutionError, exception.WithMsg("llm down"))
	})
}

// ──────────────────────────── 用例 ────────────────────────────

// TestArchive_HitCountPath 历史命中：既有边 bump 副本写入（聚合语义=hit_count+1），
// 案例文档零新增（零重抽）
func TestArchive_HitCountPath(t *testing.T) {
	kb, idx := newArchiveKB(t)
	existingEdge := edgeTriple("推送收不到", "归类", "证书过期")
	existingEdge.Metadata = map[string]any{"doc_id": "case_001", "hit_count": 3}
	d := &Deps{KB: kb, Lookup: stubLookup(map[string][]common.Triple{"case_001": {existingEdge}}),
		SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor()}
	st := stubState(diagstate.ScopeHistory, []string{"case_001"})
	require.NoError(t, Archive(context.Background(), d, st))
	// bump 副本：hit_count=1 新副本 + doc_id=case_001（聚合=3+1）
	require.Len(t, idx.calls, 1)
	assert.Equal(t, 1, idx.calls[0].Metadata["hit_count"])
	assert.Equal(t, "case_001", idx.calls[0].Metadata["doc_id"])
	assert.Equal(t, "归类", idx.calls[0].Metadata["predicate"])
}

// TestArchive_AgentPath_NewCase agent 路径：案例文档+边双写+metadata 全套+演进信号
func TestArchive_AgentPath_NewCase(t *testing.T) {
	kb, idx := newArchiveKB(t)
	_ = idx
	evolved := false
	// 31.5x：案例文档走 Archive 闭包（kbadmin 同步入口测试替身——捕获 doc 断言）
	var archivedDoc *reranker.Document
	d := &Deps{KB: kb, Archive: func(ctx context.Context, docID string, caseDoc reranker.Document, extraDocs []reranker.Document) (string, string, error) {
		archivedDoc = &caseDoc
		return "parent-x", "child-x", nil
	}, Lookup: stubLookupEmpty(), SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(),
		Extract:  stubExtractRT(),
		EvolveFn: func(ctx context.Context, st *diagstate.DiagnosisState) { evolved = true },
		Now:      func() time.Time { return time.Unix(1700000000, 0) }}
	st := stubState(diagstate.ScopeAgent, nil)
	require.NoError(t, Archive(context.Background(), d, st))
	require.True(t, evolved, "agent 路径演进信号触发")
	// 案例文档（Archive 捕获；chunks 台账/向量写入由 kbadmin ArchiveCaseDoc 承担）
	require.NotNil(t, archivedDoc, "案例文档应经 Archive 归档")
	caseChunk := *archivedDoc
	assert.Equal(t, "T-123", caseChunk.Metadata["problem_id"])
	assert.Equal(t, "推送收不到", caseChunk.Metadata["title"])
	assert.Equal(t, int64(1700000000), caseChunk.Metadata["settled_at"])
	assert.Equal(t, []string{"检查证书有效期"}, caseChunk.Metadata["discriminative"])
	assert.Contains(t, caseChunk.Text, "表象：推送收不到")
	assert.Contains(t, caseChunk.Text, "方案：更换证书并轮换")
	// 边（BuildIndex 调用 = triples collection；案例 chunk 已走 Archive 闭包）
	require.GreaterOrEqual(t, len(idx.calls), 2, "边2条")
	edgeChunks := idx.calls
	for _, ec := range edgeChunks {
		assert.Equal(t, ec.DocID, ec.Metadata["doc_id"], "doc_id=案例 doc 级联删边契约")
		assert.Equal(t, "child-x", ec.Metadata["chunk_id"], "边锚首子块——图扩锚定契约")
		assert.Equal(t, 1, ec.Metadata["hit_count"])
	}
}

// TestArchive_BusinessPath_无根因降级 business 命中（结论无根因）→ 抽取照跑、
// 归类边按内容取舍（可能无归类边），案例照常归档
func TestArchive_BusinessPath_无根因降级(t *testing.T) {
	kb, _ := newArchiveKB(t)
	archived := 0
	d := &Deps{KB: kb, Archive: func(ctx context.Context, docID string, caseDoc reranker.Document, extraDocs []reranker.Document) (string, string, error) {
		archived++
		return "parent-x", "child-x", nil
	}, Lookup: stubLookupEmpty(), SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(),
		Extract: NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
			return `{"symptom_brief":"推送断连","root_cause_brief":"","component":"推送服务",
				"steps":[],"triples":[]}`, nil
		})}
	st := stubState(diagstate.ScopeBusiness, nil)
	st.Conclusion.RootCause = ""
	require.NoError(t, Archive(context.Background(), d, st))
	require.Equal(t, 1, archived, "案例文档照常归档")
}

// TestArchive_抽取失败降级 LLM 整体失败 → 案例以确定性字段归档（无摘要 metadata
// 为状态兜底值），Error 后链路不中断（spec §5.4）
func TestArchive_抽取失败降级(t *testing.T) {
	kb, _ := newArchiveKB(t)
	var archivedDoc *reranker.Document
	d := &Deps{KB: kb, Archive: func(ctx context.Context, docID string, caseDoc reranker.Document, extraDocs []reranker.Document) (string, string, error) {
		archivedDoc = &caseDoc
		return "parent-x", "child-x", nil
	}, Lookup: stubLookupEmpty(), SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(),
		Extract: failExtractRT()}
	st := stubState(diagstate.ScopeAgent, nil)
	require.NoError(t, Archive(context.Background(), d, st), "降级不中断闭环")
	require.NotNil(t, archivedDoc)
	assert.Equal(t, "推送收不到", archivedDoc.Metadata["symptom_brief"], "降级回退确定性字段")
	assert.Equal(t, "证书过期", archivedDoc.Metadata["root_cause_brief"])
}

// TestArchive_Lookup失败命中路径 bump 查边失败 → 降级跳过不中断（增量是优化不是闸门）
func TestArchive_Lookup失败命中路径(t *testing.T) {
	kb, idx := newArchiveKB(t)
	d := &Deps{KB: kb, Lookup: func(ctx context.Context, filter map[string]string) ([]common.Triple, error) {
		return nil, exception.BuildError(exception.StatusToolExecutionError, exception.WithMsg("lookup down"))
	}}
	st := stubState(diagstate.ScopeHistory, []string{"case_001"})
	require.NoError(t, Archive(context.Background(), d, st))
	assert.Empty(t, idx.calls, "查边失败零写入")
}

// TestDeriveSteps_steps确定性兜底（2026-12-16 真模型实证 deepseek 偶发省略
// steps 键；排查步骤主料=结论，分句合成 ≤3 条）。
func TestDeriveSteps(t *testing.T) {
	cases := []struct {
		name string
		c    diagstate.DiagnosisConclusion
		want int
	}{
		{"trouble+solution分句", diagstate.DiagnosisConclusion{
			Troubleshooting: "查日志有无 TLS 错误；核对证书有效期。",
			Solution:        "更换证书并重启服务"}, 3},
		{"仅solution", diagstate.DiagnosisConclusion{Solution: "补全网关地址并重启服务"}, 1},
		{"全空", diagstate.DiagnosisConclusion{}, 0},
	}
	for _, tc := range cases {
		got := deriveSteps(tc.c)
		if len(got) != tc.want {
			t.Fatalf("%s: got %d steps %v", tc.name, len(got), got)
		}
	}
}
