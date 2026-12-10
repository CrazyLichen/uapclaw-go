//go:build integration

package workflow_diagnosis_graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"

	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	diagnosis "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/agent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	kbsearch "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
	harness "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	kbadmin "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

// diagGraphKB GraphKB 具体类型别名（factory 返回接口，deps 收具体类型）
type diagGraphKB = knowledgebase.GraphKnowledgeBase

// ──────────────────────────── 结构体 ────────────────────────────

// GraphSuite 31.9 三真实节点图装配全链套件（真实 KB 域 + 真实图引擎挂起/恢复）。
type GraphSuite struct {
	suite.Suite
	embedURL   string
	rerankURL  string
	rerankHits int
	dataDir    string
	origWd     string
	cfg        *diagstate.WorkflowConfig
	// classifierOverride 分类端点覆写（31.7b：纯否定零检索用例注入 supplement=""
	// 桩；nil = 既有用例降级兜底路径）
	classifierOverride *confirm.IntentClassifier
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestGraphSuite 套件入口。
func TestGraphSuite(t *testing.T) {
	suite.Run(t, new(GraphSuite))
}

// SetupSuite 网络边界端点 + 隔离数据目录 + 真实 KB 域（31.5 套件同构）。
func (s *GraphSuite) SetupSuite() {
	// embedding 端点（env 可覆盖为真实站点）：按 input 数量回显固定向量
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	s.T().Cleanup(embedSrv.Close)
	s.embedURL = embedSrv.URL
	if v := os.Getenv("UAPCLAW_IT_EMBED_URL"); v != "" {
		s.embedURL = v
	}

	// rerank 端点（env 可覆盖）：按文档序给分，首文档最高（命中计数供真触发断言）
	s.rerankHits = 0
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.rerankHits++
		var req struct {
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		results := make([]map[string]any, len(req.Documents))
		for i := range req.Documents {
			results[i] = map[string]any{"index": float64(i), "relevance_score": 1.0 - float64(i)*0.1}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	s.T().Cleanup(rerankSrv.Close)
	s.rerankURL = rerankSrv.URL
	if v := os.Getenv("UAPCLAW_IT_RERANK_URL"); v != "" {
		s.rerankURL = v
	}

	// 隔离数据目录 + sqlite vec0.so 相对路径前提（31.5 套件同款）
	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	if _, err := os.Stat(filepath.Join(s.dataDir, "third_party")); err != nil {
		_, file, _, _ := runtime.Caller(0)
		repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))
		s.Require().NoError(os.Symlink(filepath.Join(repoRoot, "third_party"),
			filepath.Join(s.dataDir, "third_party")))
	}
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "config"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: k-embed
  embed_base_url: %s
  embed_model: test-embed
rerank:
  api_key: k-rerank
  base_url: %s
  model: test-rerank
models:
  defaults: []
`, s.dataDir, s.embedURL, s.rerankURL)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dataDir, "config", "config.yaml"), []byte(yaml), 0o644))
	s.T().Setenv("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()

	// 诊断工作流配置（2026-12-06 收窄：组件清单段退役）
	s.cfg = diagstate.LoadWorkflowConfig("")
	s.cfg.GuidanceRoundsLimit = 3
}

// newCase 独立 KB 域 + 种子 + 全图装配 + 会话（用例间零泄漏）。
// 返回 (buildFn, session, historyKB, businessKB)——buildFn 每次调用产全新图实例
// （可重入口径；跨 Invoke 恢复须重建实例，复用实例会命中节点交互缓存旧应答）。
func (s *GraphSuite) newCase(seeds []common.TextChunk) (*workflow.Workflow, *session.Session, *diagGraphKB, *diagGraphKB) {
	d, err := kbadmin.NewIntegrationDomain(filepath.Join(s.dataDir, "cases", s.T().Name()))
	s.Require().NoError(err)
	s.Require().NoError(d.UpsertSystemKBs(context.Background()))
	hkbI, err := d.KB.Factory().CreateKnowledgeBase(context.Background(), "sys-diagnosis-history", "graph")
	s.Require().NoError(err)
	bkbI, err := d.KB.Factory().CreateKnowledgeBase(context.Background(), "sys-diagnosis-business", "graph")
	s.Require().NoError(err)
	hkb, bkb := hkbI.(*diagGraphKB), bkbI.(*diagGraphKB)
	if len(seeds) > 0 {
		emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
			ModelName: "test-embed", BaseURL: s.embedURL, APIKey: "k"})
		idx, err := d.KB.Factory().CreateIndexer(context.Background(), "sys-diagnosis-history")
		s.Require().NoError(err)
		for _, ic := range []common.IndexConfig{
			{IndexName: "kb_sys-diagnosis-history_chunks", IndexType: common.IndexTypeHybrid},
			{IndexName: "kb_sys-diagnosis-history_triples", IndexType: common.IndexTypeHybrid},
		} {
			ok, err := idx.BuildIndex(context.Background(), seeds, ic, emb)
			s.Require().NoError(err)
			s.Require().True(ok)
		}
	}
	g := guidance.NewGuidanceRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return `{"questions":[{"question":"偶发还是必现？","options":[{"label":"偶发","value":"偶发"},{"label":"必现","value":"必现"}],"multi_select":false,"header":"频率"}]}`, nil
	})
	w, err := diagnosis.NewDiagnosisWorkflow(s.cfg,
		kbsearch.RetrievalDeps{KB: hkb, History: true},
		kbsearch.RetrievalDeps{KB: bkb},
		g, nil, nil, s.classifierOverride, &agent.Deps{
			BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) {
				return nil, errors.New("agent node not exercised in this suite")
			},
			BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
				return map[string]any{"query": ""}
			},
		}, nil) // polishRt nil 降级确定性路径（31.5y 装配缝）
	s.Require().NoError(err)
	return w, session.NewSession(session.WithEnvs(map[string]any{})), hkb, bkb
}

// tripleChunk 带根因三元组的单条 chunk。
func tripleChunk(id, docID, symptom, rootCause, plan string) common.TextChunk {
	tr := map[string]any{"subject": symptom, "predicate": "根因", "object": rootCause,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	return common.TextChunk{ID: id, Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。", docID, symptom, rootCause, plan),
		DocID: docID, Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj), "hit_count": 3}}
}

// chunkOnly 无三元组 chunk（候选聚合空 → 无命中路径）。
func chunkOnly(id, docID, text string) common.TextChunk {
	return common.TextChunk{ID: id, Text: text, DocID: docID,
		Metadata: map[string]any{"doc_id": docID, "chunk_id": id}}
}

// invokeFirst 首跑（ProblemInput 平铺形态）。
func (s *GraphSuite) invokeFirst(w *workflow.Workflow, sess *session.Session) *workflowbase.WorkflowOutput {
	out, err := w.Invoke(context.Background(), map[string]any{
		"title": "收不到消息", "description": "发送消息后无任何响应",
	}, sess, nil, nil)
	s.Require().NoError(err)
	wo, ok := out.(*workflowbase.WorkflowOutput)
	s.Require().True(ok)
	return wo
}

// interactionFrame 提取挂起帧载荷（intent 套件同款）。
func (s *GraphSuite) interactionFrame(wo *workflowbase.WorkflowOutput) interaction.InteractionOutput {
	chunks, ok := wo.Result.([]stream.Schema)
	s.Require().True(ok, "Result 应为 Schema 列表，got %T", wo.Result)
	for _, c := range chunks {
		if sc, isSchema := c.(stream.OutputSchema); isSchema && sc.Type == interaction.InteractionType {
			if io, isIO := sc.Payload.(interaction.InteractionOutput); isIO {
				return io
			}
		}
	}
	s.Require().Fail("Result 应含 INTERACTION 帧: %v", wo.Result)
	return interaction.InteractionOutput{}
}

// resume 以 RawInputs 形态恢复（value 为点卡 map 或裸文本 string）。
// 通道纪律（31.5 实证）：同节点多轮挂起下 UserInputs 队列与重放 idx 错位，
// 生产投递走 workflow_state InteractiveInputKey（RawInputs，读后即清）；
// 诊断图同一时刻仅单节点挂起，RawInputs 寻址无歧义。
func (s *GraphSuite) resume(w *workflow.Workflow, sess *session.Session, value any) *workflowbase.WorkflowOutput {
	ii, err := interaction.NewInteractiveInput(value)
	s.Require().NoError(err)
	out, err := w.Invoke(context.Background(), ii, sess, nil, nil)
	s.Require().NoError(err)
	wo, ok := out.(*workflowbase.WorkflowOutput)
	s.Require().True(ok)
	return wo
}

// ──────────────────────────── 用例（resume/backfill 并档：审计规则每 _test.go 须含 suite.Run）────────────────────────────

// ──────────────────────────── I2/I3：intent 卡双形态恢复 → 单向命中 → 确认出口 ────────────────────────────

// singleHitSeeds 单三元组种子（单向命中）。
func singleHitSeeds() []common.TextChunk {
	return []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
}

// TestI2_单向命中确认出口（2026-12-06 收窄勘误：intent 卡退役——原"intent 卡
// 点卡恢复"前置删除）单三元组种子 → 首跑直达 history 真实检索单向命中 →
// ConfirmNode 挂起 → 保留字回调 → SettleNode 归档 → Completed。
func (s *GraphSuite) TestI2_单向命中确认出口() {
	w, sess, _, _ := s.newCase(singleHitSeeds())

	// 首跑：intent 直通（无挂起）→ 检索真链（rerank 计数递增）→ 单向命中 →
	// ConfirmNode 挂起 [31.7/31.8 接回更新：确认与产出分离——产出段经
	// WriteStream 代理，卡不外发]
	before := s.rerankHits
	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State, "单向命中应挂起 confirm 卡")
	s.Greater(s.rerankHits, before, "history 检索应真实触发 rerank 阶段")
	io := s.interactionFrame(out)
	s.Equal("confirm", io.ID, "挂起帧应寻址 confirm 节点")

	// 保留字回调 → SettleNode 归档 → 终态
	out2 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out2.State, "确认解决经 SettleNode 归档后终态")
}

// TestI3_裸文本未解决退回再确认（2026-12-06 收窄勘误：intent 裸文本 Extras
// 归并随组件判定退役；string 形态恢复语义由 confirm 未解决退回承载）→
// 单向命中 confirm 挂起 → 未解决裸文本 → 退回重检索 → resolved 终态。
func (s *GraphSuite) TestI3_裸文本未解决退回再确认() {
	w, sess, _, _ := s.newCase(singleHitSeeds())

	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State, "单向命中应挂起 confirm 卡")

	// 裸文本未解决 → confirm 退回 kbsearch 重检索 → 再挂 confirm 卡
	out2 := s.resume(w, sess, "高峰期才出现")
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State, "未解决文本应退回再挂 confirm 卡")

	// 保留字回调 → SettleNode 归档 → 终态
	out3 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out3.State, "确认解决经 SettleNode 归档后终态")
}

// TestI3b_纯否定退回零检索（spec 31.7b 决议 2/7）：纯否定（无补充信息）confirm
// 退回后 Extras 指纹未变 → kbsearch 缓存推进零检索（rerank 计数不增）——
// 堵死"否定结论→同结论反复提交"循环。
func (s *GraphSuite) TestI3b_纯否定退回零检索() {
	// 31.7b 契约走真实分类链：stub 恒判 unresolved_supplement + supplement=""
	//（纯否定无新信息——Extras 不并入 → 指纹未变 → 缓存推进）
	claSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"intent": "unresolved_supplement", "confidence": 0.95, "supplement": ""})
	}))
	defer claSrv.Close()
	s.classifierOverride = confirm.NewIntentClassifierFromEndpoint(claSrv.URL)
	w, sess, _, _ := s.newCase(singleHitSeeds())

	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State, "单向命中应挂起 confirm 卡")
	before := s.rerankHits

	// 纯否定（无新信息）→ confirm 退回 → 指纹未变缓存推进（升级 business→
	// agent 失败告知出口）→ 再挂 confirm 卡；全程零 history 重检索
	out2 := s.resume(w, sess, "结论不对")
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State, "纯否定应退回再挂 confirm 卡")
	s.Equal(before, s.rerankHits, "指纹未变不得重检索（缓存推进）")

	out3 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out3.State, "确认解决经 SettleNode 归档后终态")
}

// ──────────────────────────── I4/I7：多向判别引导多轮挂起恢复 → agent 出口 ────────────────────────────

// TestI4_I7_多向判别引导_多轮挂起恢复至agent出口 双三元组种子（双根因多向）→
// intent 点卡就绪 → history 检索：单表象多根因不发排查卡（2026-12-16 定稿）
// → Top1 根因直出结论 → confirm 卡挂起 → 未解决反馈退回 kbsearch_history
// （SentRootCauses 过滤推进）→ 下一根因直出结论 → confirm 再挂起 →
// 保留字回调 → SettleNode 归档 → Completed。
func (s *GraphSuite) TestI4_I7_多向判别引导_多轮挂起恢复至agent出口() {
	w, sess, _, _ := s.newCase([]common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
		tripleChunk("c-2", "doc-it-2", "收不到消息", "下游限流", "高峰期限流扩容推送网关"),
	})

	// 首跑（intent 直通，2026-12-06 收窄）→ history 双根因同表象 → Top1 直出
	// 结论 → confirm 卡挂起
	out2 := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State, "Top1 直出结论应挂 confirm 卡")
	io2 := s.interactionFrame(out2)
	s.Equal("confirm", io2.ID, "挂起帧应寻址 confirm")
	s.Contains(fmt.Sprintf("%v", io2.Value), "问题解决了吗", "应为确认卡")

	// 未解决反馈 → confirm 退回 kbsearch_history（SentRootCauses 过滤推进
	// 下一根因）→ 直出结论 → confirm 再挂起（同会话跨 Invoke 多轮中断恢复）
	out3 := s.resume(w, sess, map[string]any{
		"answers": map[string]any{"问题解决了吗？（确认解决请回复 resolved；未解决请直接描述现状）": "偶发"}})
	s.Equal(workflowbase.WorkflowExecutionStateInputRequired, out3.State, "未解决应退回重检索再挂 confirm 卡")
	io3 := s.interactionFrame(out3)
	s.Equal("confirm", io3.ID, "第二轮挂起帧仍应寻址 confirm")

	// 保留字回调 → SettleNode 归档 → 终态
	out4 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out4.State, "确认解决经 SettleNode 归档后终态")
}

// ──────────────────────────── I5/I6/I9：无命中升级 business → agent 出口（全链冒烟） ────────────────────────────

// TestI5_I6_I9_chunk无三元组_升级business_agent出口 历史库只种无三元组 chunk
// （空根因命中=异常态，用户裁决 2026-12-05：防御出口——Warn+升级，不直发空
// 结论）→ exitAction 升级 business（空库无果）→ ActAgent → agent（BuildAgent
// stub 失败）→ failOutput → confirm 卡挂起 → 保留字回调 → SettleNode 归档 →
// Completed。全链冒烟：intent 卡 → 恢复 → 双库检索真链 → 两级兜底出口 →
// 确认归档（升级→agent 失败出口链路的确定性覆盖）。
func (s *GraphSuite) TestI5_I6_I9_chunk无三元组_升级business_agent出口() {
	w, sess, _, _ := s.newCase([]common.TextChunk{
		chunkOnly("c-x", "doc-x", "历史工单 T-X：收不到消息，处理记录：重启推送服务后恢复。"),
	})

	// 首跑直达（intent 直通，2026-12-06 收窄）：空根因防御升级 → business
	// 空库 → agent 失败出口 → confirm 卡挂起
	before := s.rerankHits
	out2 := s.invokeFirst(w, sess)
	s.Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State)
	s.Greater(s.rerankHits, before, "history 检索应真实触发 rerank 阶段")
	io2 := s.interactionFrame(out2)
	s.Equal("confirm", io2.ID, "升级→agent 失败出口应收敛 confirm 卡")

	// 保留字回调 → SettleNode 归档 → 终态
	out3 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out3.State, "确认解决经 SettleNode 归档后终态")
}

// TestI8_断线重弹占位 断线重弹依赖 runner history 追加层（31.10 计划原文
// "history 追加与断线兜底"）——31.9 无 runner，挂起卡经 InteractiveInput 恢复
// 已由 I2-I4 覆盖；本用例显式登记顺延（规则 13.3：缺失项提出讨论非默默跳过）。
func (s *GraphSuite) TestI8_断线重弹占位() {
	s.T().Skip("⤴️31.10：断线重弹 = runner history 增量补弹（chat.ask_user_question 落 history + since 增量重放），31.9 图装配层无 history 面")
}

// ──────────────────────────── I1：漏斗②聚合清单 + 描述向量预计算（31.3 回填①） ────────────────────────────

// TestI1_漏斗2聚合清单与描述向量预计算_真实链 —— 2026-12-06 用户拍板组件
// 判定整体收窄（intent 不做组件判定、kbsearch 不按组件过滤），FunnelRuntime/
// 漏斗②③/库内聚合随语义退役，本用例整体退役（规则 13.3：显式登记非默默跳过）。
func (s *GraphSuite) TestI1_漏斗2聚合清单与描述向量预计算_真实链() {
	s.T().Skipf("⤴️退役登记：组件漏斗 2026-12-06 收窄退役（31.3 spec 勘误），聚合清单/embedding 预计算实证面随语义删除")
}

// TestI10_mode分流面契约 诊断模式分流前置面（31.10 envelope 层消费契约，
// 31.1 schema 常量 + modeMatrix 判前缀）：mode=agent.workflow.diagnosis 判
// workflow 族且与 chat/plan 族互斥；归一/弃用映射不受新域影响。
func (s *GraphSuite) TestI10_mode分流面契约() {
	s.True(schema.IsWorkflowMode("agent.workflow.diagnosis"), "诊断模式应命中 workflow 前缀")
	s.True(schema.IsWorkflowMode(" agent.workflow.diagnosis "), "前后空白应归一后命中")
	s.False(schema.IsWorkflowMode("agent.chat"), "chat 模式不应命中")
	s.False(schema.IsPlanMode("agent.workflow.diagnosis"), "诊断模式不应误判 plan 族")
	s.False(schema.IsTeamMode("agent.workflow.diagnosis"), "诊断模式不应误判 team 族")
	s.False(schema.IsSingleAgentMode("agent.workflow.diagnosis"), "诊断模式不应误判单 agent 族")
	s.Equal("agent.workflow.diagnosis", schema.CanonicalizeMode("agent.workflow.diagnosis"),
		"workflow 族不进 alias/deprecation 表，原样返回")
	s.Equal("agent.workflow.diagnosis", schema.DeprecateMode("agent.workflow.diagnosis"))
	s.Equal("agent.workflow.diagnosis", schema.CanonicalizeModeText(" Agent.Workflow.Diagnosis "))
	s.Equal("agent", schema.CanonicalizeModeText(""), "空串回落 agent")
	s.Equal("", schema.NormalizeWorkMode("diagnosis"), "诊断串非 work/code")
	s.Equal("code", schema.NormalizeWorkMode("code"))
	s.Equal("", schema.ReadRequestWorkMode(nil))
	s.Equal("agent.workflow.diagnosis", schema.BaseModeWithoutPlan("agent.workflow.diagnosis"),
		"非 plan 串原样返回")
}
