// 图检索策略工厂：GraphRetriever 扩展内核可替换（beam search / LightRAG
// 一跳扩展）。
// LightRAG 复刻对应 lightrag/operate.py kg_query 的策略选择维度——原库
// 按 mode（local/global/mix）分发，本仓按配置 graph_strategy 分发整个
// 扩展内核，mode 语义保持不变。
//
// 文件目录：
//
//	（见 retriever/doc.go）
package retriever

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphSearchStrategy 图检索扩展策略：给定 chunk 种子与三元组种子，产出
// 扩展融合后的 chunk 结果。GraphRetriever.Retrieve 的扩展内核按此接口分发，
// 策略实现之间互不感知。
type GraphSearchStrategy interface {
	// Name 策略名（GraphStrategyBeam / GraphStrategyOneHop）
	Name() string
	// Expand 执行图扩展：chunks=向量腿种子 chunk；triples=query 种子直查
	// 三元组（beam 策略消费，one_hop 走实体/关系库独立入口）；topk 可为 nil。
	Expand(ctx context.Context, query string, chunks, triples []common.RetrievalResult,
		topk *int, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error)
}

// BeamSearchStrategy beam search 扩展策略：委托 GraphRetriever.GraphExpansion
// 现有路径，行为与工厂引入前逐字一致（Python graph_expansion L435-526）。
type BeamSearchStrategy struct {
	// g 所属图检索器（扩展内核的唯一宿主）
	g *GraphRetriever
}

// OneHopStrategy LightRAG 一跳扩展策略（复刻 kg_query local/global 检索链，
// 见 graph_one_hop.go）。
type OneHopStrategy struct {
	// g 所属图检索器（实体/关系 collection、嵌入模型经它取用）
	g *GraphRetriever
	// llm 关键词抽取 LLM 客户端（nil = query 全文直查降级，spec §五-3）
	llm keywordExtractor
	// chunkPickMethod chunk 选择法（VECTOR / WEIGHT，LightRAG
	// DEFAULT_KG_CHUNK_PICK_METHOD = "VECTOR"）
	chunkPickMethod string
	// maxRelatedChunks 每组 chunk 配额（LightRAG DEFAULT_RELATED_CHUNK_NUMBER=5）
	maxRelatedChunks int
	// relatedHops 关系扩展跳数（2026-12-13 增强项：1=默认一跳 / 2=对端实体
	// 再扩一阶；LightRAG 固定一跳，本字段为登记增强）
	relatedHops int
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// GraphStrategyBeam beam search 扩展策略（13.23 现状，默认值；空串同）
	GraphStrategyBeam = "beam"
	// GraphStrategyOneHop LightRAG 一跳扩展策略（2026-12-11 spec，
	// docs/superpowers/specs/2026-12-11-lightrag-onehop-graph-strategy-design.md）
	GraphStrategyOneHop = "one_hop"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGraphSearchStrategy 按配置名构造图检索扩展策略。
// 空串回落 beam（存量库兼容；2026-12-13 拍板：beam 为默认图策略——运维
// 多跳集 MRR 1.0 vs onehop 0.70）；未知名字报错不静默回退（spec §三）。
// keywordExtraction：OneHop 关键词抽取 LLM 开关（2026-12-12 拍板：默认
// false=嵌入直查——LLM 抽取单查询 1.5~110s 长尾在线不可接受，实测运维
// 语料嵌入直查召回无损失；true=keywords_extraction LLM 抽取，spec §五-3
// 降级路径升级为默认）。
// relatedHops：OneHop 关系扩展跳数（1=默认一跳 / 2=对端实体再扩一阶）。
func NewGraphSearchStrategy(name string, g *GraphRetriever, keywordExtraction bool, relatedHops int) (GraphSearchStrategy, error) {
	if name == "" {
		name = GraphStrategyBeam
	}
	switch name {
	case GraphStrategyBeam:
		return &BeamSearchStrategy{g: g}, nil
	case GraphStrategyOneHop:
		oh := &OneHopStrategy{
			g:                g,
			chunkPickMethod:  defaultKGChunkPickMethod,
			maxRelatedChunks: defaultRelatedChunkNumber,
			relatedHops:      relatedHops,
		}
		if oh.relatedHops <= 0 {
			oh.relatedHops = 1
		}
		if keywordExtraction {
			oh.llm = g.llm
		}
		return oh, nil
	default:
		return nil, exception.BuildError(
			exception.StatusRetrievalRetrieverIndexTypeNotSupport,
			exception.WithParam("error_msg", fmt.Sprintf("Unsupported graph_strategy=%s; allowed: %s, %s",
				name, GraphStrategyBeam, GraphStrategyOneHop)),
		)
	}
}

// Name 策略名。
func (s *BeamSearchStrategy) Name() string { return GraphStrategyBeam }

// Expand 委托现有 GraphExpansion beam search 路径（行为逐字一致——
// 空 chunks sparse 回落 / fetchTriples 锚定合并 / beam search / RRF 融合
// 全在 GraphExpansion 内，不搬家）。
func (s *BeamSearchStrategy) Expand(ctx context.Context, query string, chunks, triples []common.RetrievalResult,
	topk *int, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error) {
	return s.g.GraphExpansion(ctx, query, chunks, triples, topk, mode, opts...)
}

// Name 策略名。
func (s *OneHopStrategy) Name() string { return GraphStrategyOneHop }
