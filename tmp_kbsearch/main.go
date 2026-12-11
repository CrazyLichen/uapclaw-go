// tmp_kbsearch 图检索 query 依赖性复现驱动（真实文档 + 生产切分 + chroma+bleve 组合库）。
// 用法：CHROMA_LIB_PATH=third_party_cache/chroma-shim/libchroma_shim.so go run ./tmp_kbsearch <doc.txt>
// 流程：真实解析/切分 → chunk 索引 →（先检索=图谱未建期）→ 每块一条三元组建 triple 索引
// →（再检索=图谱建好后）→ 多查询×重复轮次，打印融合结果与 graph_expanded/溯源标记，
// 对比前后与跨查询排序，验证"上一次检索结论影响后续检索"的怀疑。
package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	vf "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	kparser "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/parser"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	vs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
	kbadmin "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

// ──────────────────────────── 确定性嵌入 ────────────────────────────

// hashEmbed 确定性词袋嵌入：CJK 单字 + ASCII 词 hash 进 512 维，L2 归一。
// 同文本恒同向量、不同文本可区分——足以检验管线排序的 query 依赖性。
type hashEmbed struct{}

func (hashEmbed) Dimension() int { return 512 }
func (hashEmbed) DimensionWithContext(context.Context) (int, error) {
	return 512, nil
}
func (h hashEmbed) EmbedQuery(ctx context.Context, text string, _ ...embedding.EmbedOption) ([]float64, error) {
	return h.embed(text), nil
}
func (h hashEmbed) EmbedDocuments(ctx context.Context, texts []string, _ ...embedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i, t := range texts {
		out[i] = h.embed(t)
	}
	return out, nil
}

// MaxBatchSize MaxBatchSizeProvider 断言消费（beam search embedBatch 必需）
func (hashEmbed) MaxBatchSize() int { return 64 }

func (hashEmbed) embed(text string) []float64 {
	v := make([]float64, 512)
	runes := []rune(strings.ToLower(text))
	for i, r := range runes {
		h := int(r) * 2654435761
		v[h%512] += 1
		if i+1 < len(runes) {
			h2 := (int(r)*31 + int(runes[i+1])) * 2654435761
			v[h2%512] += 0.7
		}
	}
	norm := 0.0
	for _, x := range v {
		norm += x * x
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return v
	}
	for i := range v {
		v[i] /= norm
	}
	return v
}

// ──────────────────────────── 主流程 ────────────────────────────

const kbID = "kbsearch-t1"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./tmp_kbsearch <doc.txt>")
		os.Exit(2)
	}
	docPath := os.Args[1]
	// 日志落 stderr 便于现场观察（输出目录显式指到 /tmp）
	_ = logger.Setup(logger.WithOutputDir("/tmp/kbsearch-logs"), logger.WithLogLevel("debug"))
	// chroma 运行库（仓库内 shim）
	if _, ok := os.LookupEnv("CHROMA_LIB_PATH"); !ok {
		_ = os.Setenv("CHROMA_LIB_PATH", "third_party_cache/chroma-shim/libchroma_shim.so")
	}
	dataDir := "/tmp/kbsearch-data"
	_ = os.RemoveAll(filepath.Join(dataDir, kbID))
	_ = os.MkdirAll(filepath.Join(dataDir, kbID), 0o755)

	// 1. 真实解析 + 生产切分
	parser, err := kparser.NewAutoParser(nil, nil)
	if err != nil {
		panic(err)
	}
	docs, err := parser.Parse(context.Background(), docPath)
	if err != nil {
		panic(err)
	}
	var rrDocs []reranker.Document
	for i, d := range docs {
		rrDocs = append(rrDocs, reranker.Document{ID: fmt.Sprintf("doc-%d", i), Text: d.Text, Metadata: map[string]any{}})
	}
	chunks := kbadmin.SplitDocText(rrDocs, kbadmin.ChunkerConfig{Type: "auto", ChunkSize: 256, ChunkOverlap: 40})
	// 生产 pipeline.go:222 同款：chunk_id 键回填（切分 wire 层不填，入库前补）
	for i := range chunks {
		chunks[i].Metadata["chunk_id"] = chunks[i].ID
	}
	fmt.Printf("== 切分完成: %d chunks ==\n", len(chunks))
	if len(chunks) > 0 {
		keys := make([]string, 0, len(chunks[0].Metadata))
		for k := range chunks[0].Metadata {
			keys = append(keys, k)
		}
		fmt.Printf("== chunk[0] metadata keys: %v ID=%s ==\n", keys, chunks[0].ID)
	}

	// 2. 组合库 + 索引管理器
	vsConfig := common.VectorStoreConfig{
		CollectionName: "kb_" + kbID,
		DistanceMetric: common.DistanceMetricCosine,
		StoreProvider:  common.StoreTypeChroma,
		DatabaseName:   "kb_" + kbID,
	}
	store, err := vs.NewChromaBleveStore(vsConfig,
		filepath.Join(dataDir, kbID, "chroma"), filepath.Join(dataDir, kbID, "bleve"),
		"content", vf.NewDefaultChromaVectorField(), "sparse_vector", "metadata", "document_id")
	if err != nil {
		panic(err)
	}
	idx := indexer.NewChromaBleveIndexer(store)
	emb := hashEmbed{}
	ctx := context.Background()

	// 3. chunk 索引（图谱未建期）
	if _, err := idx.BuildIndex(ctx, chunks, common.IndexConfig{IndexName: "kb_" + kbID + "_chunks", IndexType: "hybrid"}, emb); err != nil {
		panic(err)
	}

	// 4. 构造 GraphKB（use_graph）
	kbCfg := common.KnowledgeBaseConfig{
		KBID: kbID, IndexType: "hybrid", UseGraph: true, ChunkSize: 256, ChunkOverlap: 40,
	}
	kb, err := knowledgebase.NewGraphKnowledgeBase(kbCfg, nil, nil,
		knowledgebase.WithVectorStore(store), knowledgebase.WithEmbedModel(emb))
	if err != nil {
		panic(err)
	}
	kb.AttachWriterComponents(nil, idx)
	_ = idx

	queries := []string{"需求内容有什么", "项目背景是什么", "测试方案怎么执行", "上线部署计划"}
	topK := 10
	runSearch := func(stage string) {
		fmt.Printf("\n======== %s ========\n", stage)
		for _, q := range queries {
			res, err := kb.Retrieve(ctx, q, &common.RetrievalConfig{TopK: topK, UseGraph: boolPtr(true)})
			if err != nil {
				fmt.Printf("query=%q 检索失败: %v\n", q, err)
				continue
			}
			fmt.Printf("-- query=%q top%d:\n", q, len(res))
			for i, r := range res {
				ge := r.Annot != nil && r.Annot.GraphExpanded
				mark := ""
				if ge {
					mark = " [图扩展]"
				}
				fmt.Printf("   #%d chunk_id=%v%s text=%.40q\n", i+1, r.Metadata["chunk_id"], mark, r.Text)
			}
		}
	}

	runSearch("阶段A：仅 chunk 索引（图谱未建，复现用户'最开始上传后检索'）")

	// 5. 三元组 → triple 索引（模拟图谱抽取完成）：
	// 前四块各 1 条「<块主题> 属于 园区平台」；最后一块（需求使用人员）为枢纽 3 条，
	// 实体"园区平台/需求处理部门/需求处理人"横跨多块——模拟真实 LLM 抽取的星型图。
	var triples []common.Triple
	topics := []string{"项目背景", "需求管理流程", "测试方案", "上线部署计划", "需求使用人员"}
	for i, c := range chunks {
		cid, _ := c.Metadata["chunk_id"].(string)
		if cid == "" {
			cid = c.ID
		}
		topic := topics[i%len(topics)]
		triples = append(triples, common.Triple{
			Subject: topic, Predicate: "属于", Object: "园区平台",
			Metadata: map[string]any{"doc_id": c.DocID, "chunk_id": cid},
		})
		if i == len(chunks)-1 { // 枢纽块追加两条，制造星型枢纽
			triples = append(triples,
				common.Triple{Subject: "园区平台产品开发部系统部市场技术组", Predicate: "是", Object: "需求所属处理部门",
					Metadata: map[string]any{"doc_id": c.DocID, "chunk_id": cid}},
				common.Triple{Subject: "刘少辉", Predicate: "是", Object: "需求处理人",
					Metadata: map[string]any{"doc_id": c.DocID, "chunk_id": cid}},
			)
		}
	}
	if err := kb.AddTripleIndex(ctx, triples); err != nil {
		panic(err)
	}
	fmt.Printf("\n== triple 索引已建: %d 条 ==\n", len(triples))

	runSearch("阶段B：triple 索引建好后（复现用户'所有流程完成后'）")
	runSearch("阶段C：同批查询第二轮（跨查询污染对比）")
}

func boolPtr(v bool) *bool { return &v }
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
