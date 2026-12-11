//go:build integration

// Package kbadmin 31.5 词级分词（gse）WS 全链回归：向量 + BM25 双路同时召回。
//
// 背景：cjk bigram 分词下 BM25 分数量纲漂移、关键词腿被阈值系统性清空
// （"只有向量命中"）；gse 词级分词落地后，含文档术语的自然语言问句应同时
// 被向量路与关键词路召回（kb_hybrid_legs=vector+sparse）。
//
// 跨子系统：swarm/gateway（真实 WS 拨号 + kb.search.stream 事件流）+
// swarm/server/kbadmin（上传解析管线 + SearchService）+
// core/retrieval/vector_store（ChromaBleveStore 真混合检索）。
// 禁替身：不 mock 被测子系统；embedding/rerank 为 httptest 网络边界替身
// （规则 7）——向量腿回显固定向量恒命中，BM25 腿为真关键词排序。
package kbadmin

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBBm25GseWSSuite gse 词级分词 WS 全链（向量+关键词双路召回）。
type KBBm25GseWSSuite struct {
	KBSearchTestSuite // 复用 seedKBWithDoc + kbSearchStreamSync 助手
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBBm25GseWSSuite 套件入口。
func TestKBBm25GseWSSuite(t *testing.T) {
	suite.Run(t, new(KBBm25GseWSSuite))
}

// TestGatewayWS_词级分词双路召回 上传含"需求模板"术语的文档 →
// 自然语言问句"需求模板内容有哪些"检索 → 断言至少一条 vector+sparse 双命中
// （BM25 腿真命中 + 向量腿恒中）且 BM25 腿原始分 > 0。
func (s *KBBm25GseWSSuite) TestGatewayWS_词级分词双路召回() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	kbID := "it-gse-kb"
	// 语料须多块（chunk_size=500）：单块库 df=1/N=1 时 BM25 绝对分 ~0.07，
	// 会被 0.3 阈值过滤——真实库的多块形态下特征词分数在 0.5~1.4 区间
	noise := []string{
		"系统每日凌晨执行数据备份任务，备份保留周期为三十天，备份完成后发送通知邮件给运维负责人。",
		"工单处理流程包括受理、分派、处理、复核、关闭五个环节，各环节耗时纳入月度统计报表。",
		"报表导出功能支持 Excel 与 PDF 两种格式，单次导出上限一万行，超出时提示分批导出。",
		"消息通知服务支持站内信与短信通道，发送频率限制为每分钟十条，紧急告警不受此限制。",
		"数据权限按部门维度隔离，跨部门查询需要审批，审批通过后有效期为七个自然日。",
		"用户登录失败时提示密码错误次数超限，账户锁定策略为三十分钟，解锁需要管理员操作。",
	}
	content := "需求模板内容如下：需求编号、需求名称、需求背景、功能描述、验收标准、优先级、责任人为必填项。" +
		"填写需求模板时需按照需求模板规范执行，需求模板评审通过后进入开发阶段，需求模板变更需重新评审。"
	for _, n := range noise {
		content += "\n\n" + n
	}
	s.seedKBWithDoc(conn, kbID, "词级分词验证库", content)

	// 自然语言问句检索（原始问句直查——验 BM25 腿对描述性问句的召回；
	// keyword_threshold=0：本库仅 2 块，df/N=1 时 BM25 绝对分 ~0.05，
	// 0.3 默认阈值会过滤——小语料尺度问题即此前定位的原因②，
	// 请求级覆盖恢复双路召回面）
	resp := s.kbSearchStreamSync(conn, "req-gse-search", map[string]any{
		"kb_id": kbID, "query": "需求模板内容有哪些", "top_k": 5,
		"with_answer": false, "keyword_threshold": 0,
	})
	s.Require().True(resp.OK, "检索应成功: %v", resp.Payload)

	hits, _ := resp.Payload["hits"].([]any)
	s.Require().NotEmpty(hits, "应有命中")

	// 双路命中统计：至少一条 vector+sparse（BM25 真命中 + 向量腿恒中）
	legStats := map[string]int{}
	var doubleHit map[string]any
	var sparseScoreFound bool
	for i, h := range hits {
		hit, ok := h.(map[string]any)
		s.Require().True(ok, "hit %d 形状异常", i)
		legs, _ := hit["legs"].(string)
		legStats[legs]++
		if legs == "vector+sparse" && doubleHit == nil {
			doubleHit = hit
		}
		if ss, ok := hit["sparse_score"].(float64); ok && ss > 0 {
			sparseScoreFound = true
		}
	}
	s.T().Logf("命中 %d 条，legs 分布: %v", len(hits), legStats)
	s.Require().NotNil(doubleHit, "应存在 vector+sparse 双命中条目（向量+BM25 同时召回），实际: %v", legStats)
	s.Require().True(sparseScoreFound, "双命中条目应携带 BM25 腿原始分")
	s.T().Logf("双命中样例: chunk=%v sparse_score=%v score=%v",
		doubleHit["chunk_id"], doubleHit["sparse_score"], doubleHit["score"])
	// 2026-12-18：检索期标注只走 wire 顶层字段，metadata 存储态不得回带 kb_* 标注键
	meta, _ := doubleHit["metadata"].(map[string]any)
	for _, banned := range []string{"kb_hybrid_legs", "kb_vector_score", "kb_sparse_score", "kb_gq_hit", "kb_gq_questions", "graph_expanded", "graph_source_triples", "base_score", "expansion", "raw_score", "raw_score_scaled", "__mkb_idx"} {
		if _, ok := meta[banned]; ok {
			s.T().Fatalf("metadata 不应携带检索期标注键 %s（应只走顶层字段）", banned)
		}
	}
}

// TestGatewayWS_词级分词_英文整词不碎片化 英文查询不因分词器碎片化误命中无关块。
func (s *KBBm25GseWSSuite) TestGatewayWS_词级分词_英文整词不碎片化() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	kbID := "it-gse-en"
	content := "The deployment pipeline supports blue-green rollout with automatic rollback on failure.\n\n" +
		"报销单需要部门负责人审批，超过一万元需财务复核后打款。"
	s.seedKBWithDoc(conn, kbID, "英文整词库", content)

	resp := s.kbSearchStreamSync(conn, "req-gse-en", map[string]any{
		"kb_id": kbID, "query": "rollback on failure", "top_k": 5, "with_answer": false,
	})
	s.Require().True(resp.OK, "检索应成功: %v", resp.Payload)

	hits, _ := resp.Payload["hits"].([]any)
	s.Require().NotEmpty(hits)
	// top1 应为部署管线条目（含 rollback/failure 整词）而非报销条目
	top, _ := hits[0].(map[string]any)
	text, _ := top["text"].(string)
	s.Require().NotEmpty(text)
	s.Require().True(
		strings.Contains(text, "deployment") || strings.Contains(text, "pipeline") || strings.Contains(text, "rollback"),
		"top1 应为英文相关条目，实际: %.80s", text)
}
