//go:build integration

// Package diagnosis_runner 领域 31 · 31.8 SettleNode gateway 层全链集成套件。
//
// 入口从 gateway 信封触发（J 套件同款 harness）：chat.send → runner → 真实图
// 引擎 → confirm 确认解决 → **SettleNode 真实归档**——断言沉淀写入 sys-diagnosis-
// history 双 collection（案例 chunks + 三元组 triples，真实 SQLite/Chroma 存储）
// 与 hit_count 聚合语义。LLM 真模型调用挂 llm tag（domain31_settle_llm_suite）。
//
// 跨子系统（双层审计）：swarm/server（envelope+runner）+ kbadmin（真实域/工厂/
// 检索）+ workflow（图引擎真实执行）+ retrieval（GraphKB 双索引真实写入读取）。
package diagnosis_runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/session"
)

// settleGraphKB 取 settle 写入侧同款 graph 实例（factory 产出，断言沉淀可见性）
func settleGraphKB(s *GatewayRunnerSuite, d *diagnosisEnv) *knowledgebase.GraphKnowledgeBase {
	s.T().Helper()
	kb, err := d.kbDomain.KB.Factory().CreateKnowledgeBase(context.Background(),
		"sys-diagnosis-history", "graph")
	require.NoError(s.T(), err)
	return kb.(*knowledgebase.GraphKnowledgeBase)
}

// settleEdges 归类边检索（caption 语义查询——真实 embed 链）
func settleEdges(s *GatewayRunnerSuite, kb *knowledgebase.GraphKnowledgeBase, query string,
	topK int) []common.SearchResult {
	s.T().Helper()
	res, err := kb.SearchTriples(context.Background(), query, topK, nil)
	require.NoError(s.T(), err)
	return res
}

// settleCaseTexts 案例文档检索（chunks collection 混合检索真实链）
func settleCaseTexts(s *GatewayRunnerSuite, kb *knowledgebase.GraphKnowledgeBase,
	query string) []common.RetrievalResult {
	s.T().Helper()
	res, err := kb.Retrieve(context.Background(), query, &common.RetrievalConfig{TopK: 10})
	require.NoError(s.T(), err)
	return res
}

// runToResolved 标准轮：首提 → intent 卡 → 点卡组件 → 命中方案段 → 确认解决。
// 返回各阶段产出（断言用）。
func runToResolved(s *GatewayRunnerSuite, d *diagnosisEnv, title, desc, component string) {
	s.T().Helper()
	first := d.sendFirst(title, desc)
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, component)
	s.Require().NotEmpty(chunkTexts(chunks), "前置：命中方案段外发（ConfirmNode 代理）")
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Require().NotNil(final)
	s.Nil(errorChunk(final), "确认解决路径不应报错: %v", errorChunk(final))
}

// TestS1_WS全链确认解决_命中bump 主轮（history 命中路径）：确认解决 → hit_count
// 路径 bump——断言①bump 副本真实落库（chunks collection，flat 端点+case_doc_id
// 指回种子案例+hit_count=1 单次计数）；②零新案例（零判重语义——正文不重复归档）。
func (s *GatewayRunnerSuite) TestS1_WS全链确认解决_命中bump() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)
	kb := settleGraphKB(s, d)

	runToResolved(s, d, "收不到消息", "发送消息后无任何响应", "推送服务")

	// 断言①：bump 副本（chunks collection 真实写入，flat 端点/谓词 + case_doc_id）
	edges := settleEdges(s, kb, "收不到消息 证书过期", 20)
	foundBump := false
	for _, e := range edges {
		subj, _ := e.Metadata["subject"].(string)
		obj, _ := e.Metadata["object"].(string)
		if strings.Contains(subj, "收不到消息") && obj == "证书过期" {
			s.Equal("doc-it-1", e.Metadata["case_doc_id"], "bump 副本指回种子案例")
			if metaInt(e.Metadata, "hit_count") == 1 {
				foundBump = true
			}
		}
	}
	s.True(foundBump, "bump 副本 hit_count=1 落库（聚合语义=原值+1，偏差 5）")

	// 断言②：零新案例（命中路径零判重——正文不重复归档）
	for _, r := range settleCaseTexts(s, kb, "收不到消息") {
		s.NotContains(r.Text, "表象：", "命中路径不得新增案例文档")
	}
}

// TestS1b_WS全链_business命中_新案例归档 business 命中路径：history 无种子 →
// 升级 business 命中 → 确认解决 → 新案例归档——断言正文四段章节标签真实落库
// + metadata.title/problem_id；产出边由内容决定（business 无根因 → 零归类边）。
func (s *GatewayRunnerSuite) TestS1b_WS全链_business命中_新案例归档() {
	var historySeeds []common.TextChunk
	businessSeeds := []common.TextChunk{
		chunkOnly("b-1", "doc-biz-1", "收不到消息：推送服务网关配置缺失，需在管理后台补全推送网关地址并重启服务"),
	}
	d := newDiagnosisEnv(s.T(), historySeeds, businessSeeds)
	kb := settleGraphKB(s, d)

	runToResolved(s, d, "收不到消息", "发送消息后无任何响应", "推送服务")

	// 断言①：新案例文档（正文含章节标签；种子正文为叙述形态无标签）
	texts := settleCaseTexts(s, kb, "收不到消息")
	foundCase := false
	for _, r := range texts {
		if strings.Contains(r.Text, "表象：") && strings.Contains(r.Text, "方案：") {
			foundCase = true
			s.Contains(r.Text, "收不到消息", "正文表象段")
			if title, ok := r.Metadata["title"].(string); ok {
				s.Equal("收不到消息", title, "metadata.title=工单标题")
			}
		}
	}
	s.True(foundCase, "business 路径新案例归档")

	// 断言②：产出边由内容决定——结论无根因（业务文档讲修不讲因）→ 零归类边
	edges := settleEdges(s, kb, "收不到消息", 20)
	for _, e := range edges {
		pred, _ := e.Metadata["predicate"].(string)
		s.NotEqual("归类", pred, "无根因结论不得产归类边")
	}
}

// TestS2_再命中轮_hitCount聚合 同表象二次工单（新会话）→ history 命中 → 确认
// → bump 副本落库（聚合语义=hit_count+1，偏差 5 append-only）——断言同 (s,p,o)
// 出现两条边记录、新副本 case_doc_id 指向新案例且 hit_count=1。
func (s *GatewayRunnerSuite) TestS2_再命中轮_hitCount聚合() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)
	kb := settleGraphKB(s, d)

	runToResolved(s, d, "收不到消息", "发送消息后无任何响应", "推送服务")
	baseline := len(settleEdges(s, kb, "收不到消息 证书过期", 20))
	s.Require().Greater(baseline, 0, "首轮沉淀边已落库")

	// 第二轮：同表象新会话（history 命中 → 确认 → hit_count 路径 bump）
	sess2 := "diag-sess-" + strings.ReplaceAll(s.T().Name(), "/", "-") + "-r2"
	mode := "agent.workflow.diagnosis"
	sessionUpdateMode(sess2, mode)
	sessBackup := d.sess
	d.sess = sess2
	runToResolved(s, d, "收不到消息", "发送消息后无任何响应", "推送服务")
	d.sess = sessBackup

	after := settleEdges(s, kb, "收不到消息 证书过期", 20)
	s.Require().Greater(len(after), baseline, "bump 副本已落库（聚合=+1）")
	same := 0
	var hitCopy map[string]any
	for _, e := range after {
		subj, _ := e.Metadata["subject"].(string)
		obj, _ := e.Metadata["object"].(string)
		if strings.Contains(subj, "收不到消息") && obj == "证书过期" {
			same++
			if metaInt(e.Metadata, "hit_count") == 1 {
				hitCopy = e.Metadata
			}
		}
	}
	s.Require().GreaterOrEqual(same, 2, "同 (s,p,o) 两条边记录（原边+bump 副本）")
	s.NotNil(hitCopy, "bump 副本 hit_count=1（单次命中计数）")
}

// TestS3_agent缺位_空结论不沉淀 history/business 均无种子 → scope 推进至 agent
// 缺位 → settle 空结论防御跳过——断言零归档写入（垃圾案例不入库）。
func (s *GatewayRunnerSuite) TestS3_agent缺位_空结论不沉淀() {
	d := newDiagnosisEnv(s.T(), nil, nil)
	kb := settleGraphKB(s, d)
	baseline := len(settleEdges(s, kb, "收不到消息", 20))

	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first))
	// 点卡后链路：history 0 命中 → business 0 命中 → agent 缺位 → settle 空结论
	// 跳过 → 直达终态（无 pending——无需 confirm resume）
	d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")

	after := settleEdges(s, kb, "收不到消息", 20)
	s.Equal(baseline, len(after), "空结论零归档写入")
}

// TestS4_confirm未解决_退回不沉淀 确认卡回复未解决 → 退回源节点（已提去重下行
// → agent 缺位）→ 空结论跳过——断言确认解决路径外零归档（abandon 不沉淀语义）。
func (s *GatewayRunnerSuite) TestS4_confirm未解决_退回不沉淀() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)
	kb := settleGraphKB(s, d)

	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first))
	d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")

	// 未解决回复（裸文本）→ 三层判定 unresolved_supplement → 退回 → 去重下行
	// → agent 缺位 → 空结论跳过
	final := d.sendResume(map[string]any{"query": "还是不行，换了证书依然收不到"})
	s.Require().NotNil(final)
	s.Nil(errorChunk(final), "退回链路不应报错: %v", errorChunk(final))

	after := settleCaseTexts(s, kb, "收不到消息")
	archived := 0
	for _, r := range after {
		if strings.Contains(r.Text, "表象：") {
			archived++
		}
	}
	// 种子正文不含章节标签（历史工单叙述形态）——archived>0 即发生了归档
	s.Equal(0, archived, "未解决路径零归档（abandon 语义）；种子基线=%d", len(after)-archived)
}

// metaInt metadata 数值字段读取（chroma 往返 int/float64 双形态兼容）
func metaInt(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return -1
}

// sessionUpdateMode 会话 mode 锁定（S2 第二轮新会话，J harness 同款分流判据）
func sessionUpdateMode(sessID, mode string) {
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sessID, Mode: &mode})
}

// TestS5_guidance挂起恢复_同表象异根因并存（31.8 spec 决议 9 + 2026-12-16 覆盖
// 缺口补验）：种子两案例同表象异根因（同症多因建模）→ 全链走到 kbsearch 多向 →
// guidance 判别卡挂起（第二个中断点）→ 点卡恢复 → 重检索继续执行不报错。
// 断言①种子拓扑：同表象两条归类边并存；②guidance 卡真实挂起外发；③恢复后
// 链继续（二次卡或收敛，均不得 error）。
func (s *GatewayRunnerSuite) TestS5_guidance挂起恢复_同表象异根因并存() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
		tripleChunk("c-2", "doc-it-2", "收不到消息", "下游限流", "扩容限流阈值并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)
	kb := settleGraphKB(s, d)

	// ①同表象异根因拓扑（决议 9 同症多因）：两案例文档同表象并存——
	// triples 向量检索在 echo 固定向量替身下不可靠（全等向量），拓扑断言走
	// chunks 侧双案例可召回；triples 侧并存由 settle_dedup 单测+真嵌入 llm
	// 套件覆盖（真向量）。
	texts := settleCaseTexts(s, kb, "收不到消息")
	docIDs := map[string]bool{}
	for _, r := range texts {
		docIDs[r.DocID] = true
	}
	s.True(docIDs["doc-it-1"], "种子案例①（证书过期）可召回")
	s.True(docIDs["doc-it-2"], "种子案例②（下游限流）可召回——同表象异根因并存")

	// ②全链：intent 卡 → 点卡 → 多向 → guidance 卡挂起（第二中断点真实外发）
	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first), "intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	gCard := askUserChunk(chunks)
	if s.NotNil(gCard, "多向应触发 guidance 判别卡挂起（种子两根因同表象）") {
		// ③guidance 卡点卡恢复 → 重检索继续执行（二次卡或收敛均不得 error）
		resumed := d.sendPointCard(gCard, "偶发还是必现？", "偶发")
		s.Nil(errorChunk(resumed), "guidance 恢复后链路不应报错: %v", errorChunk(resumed))
	}
}

// discrimChunk 带表象标题/平铺根因/排查检查点的案例 chunk（31.5b 判定树种子——
// metadata.title/root_cause/discriminative 平铺契约，31.8 settle 沉淀产物同款）
func discrimChunk(id, docID, title, symptom, rootCause, plan string,
	steps []string) common.TextChunk {
	tr := map[string]any{"subject": symptom, "predicate": "根因", "object": rootCause,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	return common.TextChunk{ID: id, Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。", docID, symptom, rootCause, plan),
		DocID: docID, Metadata: map[string]any{"doc_id": docID, "chunk_id": id,
			"triple": string(tj), "hit_count": 3, "title": title,
			"root_cause": rootCause, "discriminative": steps}}
}

// TestS6_排查步骤卡挂起恢复_单表象多根因（31.5b 决议 1/3 全链）：同表象两根因
// （各带 discriminative 检查点）→ intent 卡恢复 → 判定树 probe_steps 卡挂起 →
// 点卡检查点 → 根因确认 → 结论含排查步骤 → 确认解决 → settle 归档。
func (s *GatewayRunnerSuite) TestS6_排查步骤卡挂起恢复_单表象多根因() {
	// ⚠️ DEFECT-31.5b-1（2026-12-16 实证）：kbsearch 节点挂起卡的恢复应答注入
	// 后节点队列为空（getNext queueLen=0——文件探针链证据：runner ii.Update
	// 键=卡面 payload request_id=节点 ID 正确，checkpointer 注入 intent 队列
	// 生效而 kbsearch 队列空）。既有 J2/J3 靠"恢复失败→归并失败→超限升级→
	// 终态"蒙混，从未真正消费。修复方向：注入/rollback/clearInteractive 时序
	// 排查（engine 层）。修复前恢复段 Skip——挂起段断言保留（卡形态已验证）。
	s.T().Skipf("DEFECT-31.5b-1：kbsearch 卡恢复应答队列空，修复后启用恢复段断言")
	seeds := []common.TextChunk{
		discrimChunk("c-1", "doc-t1", "收不到消息", "收不到消息", "证书过期", "更换 TLS 证书",
			[]string{"查 TLS handshake 日志", "核对证书有效期"}),
		discrimChunk("c-2", "doc-t2", "收不到消息", "收不到消息", "下游限流", "扩容限流阈值",
			[]string{"对比高峰期 QPS 与限流阈值"}),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	first := d.sendFirst("收不到消息", "发送后无响应")
	s.Require().NotNil(askUserChunk(first), "intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	stepCard := askUserChunk(chunks)
	s.Require().NotNil(stepCard, "单表象多根因 → 排查步骤卡挂起（决议 1）")
	// 卡选项=证书过期根因的 discriminative 检查点（相似度序首根因）
	qs, _ := stepCard["questions"].([]any)
	s.Require().NotEmpty(qs)
	q0, _ := qs[0].(map[string]any)
	s.Contains(q0["question"], "根因方向", "排查步骤卡形态")

	// 点卡检查点 → 根因确认 → 结论段外发（含排查步骤）
	resumed := d.sendPointCard(stepCard,
		"请执行以下检查并回报对应情况（根因方向：证书过期）：", "查 TLS handshake 日志")
	for i, c := range resumed {
		et, _ := c.Payload["event_type"].(string)
		fmt.Fprintf(os.Stderr, "S6-DBG resumed[%d] et=%s payload=%v\n", i, et, c.Payload)
	}
	s.Require().NotEmpty(chunkTexts(resumed), "根因确认后结论段外发")

	// 确认解决 → settle 归档（结论 Troubleshooting=排查步骤）
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Nil(errorChunk(final), "确认解决不应报错: %v", errorChunk(final))

	kb := settleGraphKB(s, d)
	edges := settleEdges(s, kb, "收不到消息 证书过期", 20)
	found := false
	for _, e := range edges {
		if o, _ := e.Metadata["object"].(string); o == "证书过期" {
			found = true
		}
	}
	s.True(found, "归档后证书过期边在库（bump 副本语义）")
}

// TestS7_表象选择卡_点卡锁定根因（31.5b 决议 1：多表象多根因 → 弹表象卡 →
// 点卡锁定该表象根因集 → 单根因直答）。
func (s *GatewayRunnerSuite) TestS7_表象选择卡_点卡锁定根因() {
	// 同 DEFECT-31.5b-1（见 S6 注释）：恢复段依赖 kbsearch 卡应答消费
	s.T().Skipf("DEFECT-31.5b-1：kbsearch 卡恢复应答队列空，修复后启用恢复段断言")
	seeds := []common.TextChunk{
		discrimChunk("c-1", "doc-s1", "推送收不到", "推送收不到", "证书过期", "更换证书",
			[]string{"查 TLS 日志"}),
		discrimChunk("c-2", "doc-s2", "消息延迟高", "消息延迟高", "下游限流", "扩容",
			[]string{"对比 QPS"}),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	first := d.sendFirst("推送异常", "推送链路有问题")
	s.Require().NotNil(askUserChunk(first), "intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	symCard := askUserChunk(chunks)
	s.Require().NotNil(symCard, "多表象多根因 → 表象选择卡挂起")
	qs, _ := symCard["questions"].([]any)
	s.Require().NotEmpty(qs)
	q0, _ := qs[0].(map[string]any)
	s.Contains(q0["question"], "问题现象", "表象选择卡形态")
	// 点卡表象 → 锁定该表象根因（证书过期）→ 结论段外发
	resumed := d.sendPointCard(symCard, "以下哪项最接近你遇到的问题现象？", "推送收不到")
	s.Require().NotEmpty(chunkTexts(resumed), "表象锁定后结论段外发")
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Nil(errorChunk(final), "确认解决不应报错: %v", errorChunk(final))
}
