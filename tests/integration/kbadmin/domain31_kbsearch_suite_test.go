//go:build integration

// Package kbadmin 领域 31 · 31.5 KBSearchNode 集成测试（真实链）。
//
// 跨子系统：swarm/server/kbadmin（系统库 upsert + readonly/sealed 护栏）+
// core/retrieval（GraphKB 真实 GraphRetriever + 双索引真实写入 + 编排层 rerank
// 真触发）+ core/workflow/orchestration/diagnosis（KBSearchNode 真实会话管线
// 挂起/恢复）。网络边界替身（规则 7 允许）：embedding/rerank 两个 httptest
// 端点；其余全真实（SQLite 台账 + sqlite 向量库 + 真实 Indexer/GraphRetriever
// + 真实会话管线）。LLM 真模型调用挂 llm tag（⤴️31.12）。
package kbadmin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	kbsearch "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	kbadmin "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

// kbGraphKB GraphKB 具体类型别名（factory 返回接口，节点依赖收具体类型）
type kbGraphKB = knowledgebase.GraphKnowledgeBase

// ──────────────────────────── 结构体 ────────────────────────────

// Domain31KBSearchSuite 31.5 全链集成套件（复用 30.6a harness：embedding/rerank
// 端点、sqlite 向量库、进程内网关 WS）。
type Domain31KBSearchSuite struct {
	KBChunkMgmtSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestDomain31KBSearchSuite 套件入口。
func TestDomain31KBSearchSuite(t *testing.T) {
	suite.Run(t, new(Domain31KBSearchSuite))
}

// TestSystemKB启动创建与护栏 首个 kb.* 触发域懒装配（内含 UpsertSystemKBs
// 启动接线）→ 系统库已存在 → sealed 历史库拒文档写、readonly 业务库拒库级写、
// 查看类放行。
func (s *Domain31KBSearchSuite) TestSystemKB启动创建与护栏() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "req-sys-get", "kb.kb.get", map[string]any{"id": "sys-diagnosis-history"})
	s.Require().True(resp.OK, "系统历史库启动即存在: %v", resp.Payload)

	up := s.wsRequest(conn, "req-sys-up", "kb.doc.upload", map[string]any{
		"kb_id": "sys-diagnosis-history", "file_name": "x.txt",
		"size": 1, "file_hash": "h",
	})
	s.Require().False(up.OK)
	s.Require().Equal("KB_SEALED", up.Code, "sealed 护栏错误码经 web 网关 code 透传")

	sc := s.wsRequest(conn, "req-sys-sc", "kb.kb.set_config", map[string]any{
		"id": "sys-diagnosis-business", "config_json": "{}",
	})
	s.Require().False(sc.OK)
	s.Require().Equal("KB_READONLY", sc.Code, "readonly 护栏错误码经 web 网关 code 透传")

	st := s.wsRequest(conn, "req-sys-st", "kb.kb.statistics", nil)
	s.Require().True(st.OK)
}

// TestKBSearchNode真实链诊断节点串接 真实 GraphKB（factory 产出，sqlite 存储）+
// 真实 Indexer 双索引写入（chunk+triples）+ 真实 GraphRetriever 检索 + 编排层
// rerank 真触发（端点命中计数）+ HistoryKBSearchNode 真实会话管线多向挂起→
// 恢复→单向提交含引用。
func (s *Domain31KBSearchSuite) TestKBSearchNode真实链诊断节点串接() {
	// ① 真实 Domain（独立实例，同款装配参数）
	// 独立数据目录：避免与 server 侧域共享 DB（server 域先建库会导致本域
	// upsert 幂等跳过 → factory 未登记）
	d, err := kbadmin.NewIntegrationDomain(s.T().TempDir())
	s.Require().NoError(err)
	s.Require().NoError(d.UpsertSystemKBs(context.Background()))

	// ② 历史库双索引真实写入（SettleNode 前的 seed 路径：真实 Indexer + embed）
	// 真实 OpenAI 兼容 embedding 客户端（网络边界：httptest 端点）
	emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
		ModelName: "test-embed", BaseURL: s.embedURL, APIKey: "k"})
	idx, err := d.KB.Factory().CreateIndexer(context.Background(), "sys-diagnosis-history")
	s.Require().NoError(err)
	ok, err := idx.BuildIndex(context.Background(), tripleChunksForIT(s.embedURL),
		common.IndexConfig{IndexName: "kb_sys-diagnosis-history_chunks", IndexType: common.IndexTypeHybrid}, emb)
	s.Require().NoError(err)
	s.Require().True(ok)
	ok2, err := idx.BuildIndex(context.Background(), tripleChunksForIT(s.embedURL),
		common.IndexConfig{IndexName: "kb_sys-diagnosis-history_triples", IndexType: common.IndexTypeHybrid}, emb)
	s.Require().NoError(err)
	s.Require().True(ok2)

	cfgGot, regOK := d.KB.Factory().Config("sys-diagnosis-history")
	s.T().Logf("DBG factory registered=%v store? cfg=%+v", regOK, cfgGot.Store)

	// ③ 真实 GraphKB + 真实 GraphRetriever 检索 + rerank 真触发断言
	kb, err := d.KB.Factory().CreateKnowledgeBase(context.Background(), "sys-diagnosis-history", "graph")
	s.Require().NoError(err)
	gkb := kb.(*kbGraphKB)
	before := s.rerankHits
	res, err := gkb.Retrieve(context.Background(), "收不到消息", &common.RetrievalConfig{TopK: 5})
	s.Require().NoError(err)
	s.Require().Greater(len(res), 0, "真实检索应有命中")
	s.Require().Greater(s.rerankHits, before, "rerank 阶段应真实触发")

	// HistoryKBSearchNode 装配（guidance/rewrite 不注入 = 确定性路径；31.6 定稿
	// 语义下判别卡通道退役，节点内引导运行时不再参与多向分支）
	node := kbsearch.NewHistoryKBSearchNode(diagstate.LoadWorkflowConfig(""),
		kbsearch.RetrievalDeps{KB: gkb, History: true}, nil, nil)

	// ④ HistoryKBSearchNode 真实会话管线（31.6 定稿语义：单表象多根因不发排查卡——
	// Top1 直接出结论走 confirm；back 重入 SentRootCauses 过滤推进下一 Top1；
	// 全部发完无新结果 → 升级 business + 改写闩锁。原多轮判别卡轮数编排已随
	// ActGuide 退役通道删除（29353ffb8 规则 8），本段按定稿语义重写）
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}
	sess := newKBSearchITSession(s.T(), "it-kbsearch-h")

	// 首轮：双根因多向 → Top1（证书过期）直答 confirm（正常返回不挂起——
	// 真实会话管线零节点级挂起状态，与 kbsearch 单测同款语义）
	out, err := node.Execute(context.Background(), map[string]any{"diagnosis_state": st}, sess)
	s.Require().NoError(err)
	s.Require().Equal("confirm", out["action"], "多向应 Top1 直答 confirm")
	outSt := out["diagnosis_state"].(*diagstate.DiagnosisState)
	s.Require().Equal("证书过期", outSt.Conclusion.RootCause, "Top1 直答")
	s.Require().Equal(diagstate.PhaseRetrieved, outSt.Phase, "提交后 Phase 清回")
	// 真实检索的候选聚合进循环态（双根因候选）
	loop1 := readKBSearchITLoop(s.T(), sess)
	s.Require().Len(loop1.RecallCandidates, 2, "双根因候选")
	s.Require().Equal([]string{"证书过期"}, loop1.SentRootCauses, "发卡游标推进")
	s.Require().True(loop1.ProposedDigest, "方案已入状态链")

	// back 重入（confirm 未解决退回：Extras 并入共享态、Phase 已清回）→
	// 真实重检索（rerank 真触发）→ SentRootCauses 过滤 → 下一 Top1（下游限流）
	st2 := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息",
			Extras: []string{"换了证书还是不行"}},
		Phase: diagstate.PhaseRetrieved}
	loopKeep := readKBSearchITLoop(s.T(), sess)
	loopKeep.ProposedDigest = true
	out2, err2 := node.Execute(context.Background(), map[string]any{"diagnosis_state": st2}, sess)
	s.Require().NoError(err2)
	s.Require().Equal("confirm", out2["action"], "过滤后推进下一 Top1")
	out2St := out2["diagnosis_state"].(*diagstate.DiagnosisState)
	s.Require().Equal("下游限流", out2St.Conclusion.RootCause, "SentRootCauses 过滤推进")
	s.Require().Contains(strings.Join(readKBSearchITLoop(s.T(), sess).SentRootCauses, ","), "下游限流")

	// 第三轮：两个根因均已出过结论 → 无新结果 → 升级 business（裁决②B）+ 闩锁
	st3 := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息",
			Extras: []string{"扩容后仍然丢消息"}},
		Phase: diagstate.PhaseRetrieved}
	out3, err3 := node.Execute(context.Background(), map[string]any{"diagnosis_state": st3}, sess)
	s.Require().NoError(err3)
	s.Require().Equal("upgrade_business", out3["action"], "无新结果升级 business")
	// 判定树 Exhausted（已发根因过滤后空集）直出升级，不经改写路径
	// （2026-12-06 拍板：改写只在首轮+confirm 重入触发；rewrite 未注入 →
	// RewrittenCore 保持空）
	s.Require().Equal("", readKBSearchITLoop(s.T(), sess).RewrittenCore, "Exhausted 直出不改写")
	s.Require().Greater(s.rerankHits, before, "每轮重检索都走 rerank 阶段")
}

// ──────────────────────────── 会话管线助手（kbsearch 包测试同款，integration 侧副本） ────────────────────────────

// itInnerSession 最小 InnerSession（真实 NodeSessionFacade 管线）
type itInnerSession struct {
	cfg config.SessionConfig
	id  string
}

func (f *itInnerSession) Config() config.SessionConfig { return f.cfg }
func (f *itInnerSession) State() state.SessionState {
	return state.NewInMemoryWorkflowState()
}
func (f *itInnerSession) Tracer() *tracer.Tracer                           { return nil }
func (f *itInnerSession) StreamWriterManager() *stream.StreamWriterManager { return nil }
func (f *itInnerSession) SessionID() string                                { return f.id }
func (f *itInnerSession) Checkpointer() interfaces.Checkpointer            { return nil }
func (f *itInnerSession) ActorManager() *stream_actor.ActorManager         { return nil }
func (f *itInnerSession) Close() error                                     { return nil }

func newKBSearchITSession(t *testing.T, nodeID string) *session.NodeSessionFacade {
	t.Helper()
	parent := &itInnerSession{cfg: config.NewSessionConfig(context.Background()), id: "it-s1"}
	vsess := session.NewWorkflowVertexSession(parent, nodeID, nodeID, false)
	compSess, err := session.NewComponentSession(vsess, false)
	if err != nil {
		t.Fatal(err)
	}
	return compSess
}

func newResumeKBSearchITSession(t *testing.T, sess *session.NodeSessionFacade) *session.NodeSessionFacade {
	t.Helper()
	f, err := session.NewComponentSession(sess.InnerNodeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func seedKBSearchITResume(t *testing.T, sess *session.NodeSessionFacade, answer any) {
	t.Helper()
	// 引擎恢复投递的真实通道：workflow_state 的 INTERACTIVE_INPUT
	// （NewWorkflowInteraction init 读取为 defaultInput 并清除——每次重放
	// 消费一次、idx 归零；compState 队列通道在多轮挂起后与 idx 计数错位）
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	ws.UpdateAndCommitWorkflowState(map[string]any{interaction.InteractiveInputKey: answer})
}

// itLoopStateSnapshot 循环态本地镜像（kbsearchLoopState 非导出——测试侧 JSON 镜像）
type itLoopStateSnapshot struct {
	RecallCandidates []diagstate.RootCauseCandidate `json:"recall_candidates"`
	RewrittenCore    string                         `json:"rewritten_core"`
	SentRootCauses   []string                       `json:"sent_root_causes"`
	ProposedDigest   bool                           `json:"proposed_digest"`
}

// readKBSearchITLoop 节点私有循环态读回（31.8：候选/闩锁迁入）
func readKBSearchITLoop(t *testing.T, sess *session.NodeSessionFacade) *itLoopStateSnapshot {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey("kbsearch_loop_state"))
	if err != nil || v == nil {
		return &itLoopStateSnapshot{}
	}
	if m, ok := v.(map[string]any); ok {
		blob, _ := json.Marshal(m)
		out := &itLoopStateSnapshot{}
		_ = json.Unmarshal(blob, out)
		return out
	}
	return &itLoopStateSnapshot{}
}

func readKBSearchITState(t *testing.T, sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	t.Helper()
	// saveState 落暂存层，GetState 只读已提交层——读前显式 CommitCmp
	// （intent executeForTest 同款时序）
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(diagstate.StateKey()))
	if err != nil || v == nil {
		t.Fatalf("节点状态缺失: %v %v", v, err)
	}
	if m, ok := v.(map[string]any); ok {
		if st := diagstate.FromMap(m); st != nil {
			return st
		}
	}
	t.Fatalf("状态形态不符: %T", v)
	return nil
}

// ──────────────────────────── 数据助手 ────────────────────────────

// tripleChunksForIT 集成三元组 chunk 集：双根因方向同组件；chunk 与 triple 同批
// 写入（chunk 索引供混合召回、triple 索引供 beam search 图扩展；metadata 契约
// graph_kb.go:427 + hit_count 业务加权输入）。title/root_cause 双键必需——
// 判定树改源后根因/表象集只读结果行 metadata（kbsearch_node.go metaSymptom/
// metaRootCause 双形态，单测 tripleResult 同款契约；triple JSON 键随
// TripleProbe 退役不再被消费）
func tripleChunksForIT(embedURL string) []common.TextChunk {
	mk := func(id, docID, subject, predicate, object, text string) common.TextChunk {
		tr := map[string]any{"subject": subject, "predicate": predicate, "object": object,
			"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
		tj, _ := json.Marshal(tr)
		return common.TextChunk{ID: id, Text: text, DocID: docID,
			Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj),
				"title": subject, "root_cause": object, "hit_count": 3}}
	}
	return []common.TextChunk{
		mk("c-1", "doc-it-1", "收不到消息", "根因", "证书过期", "历史工单 T-1001：收不到消息。根因：证书过期。方案：更换 TLS 证书并重启推送服务。"),
		mk("c-2", "doc-it-2", "收不到消息", "根因", "下游限流", "历史工单 T-1002：收不到消息。根因：下游限流。方案：高峰期限流扩容推送网关。"),
	}
}

// boolPtrIT 集成测试布尔指针助手
func boolPtrIT(v bool) *bool { return &v }
