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
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/intent"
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

	// 诊断工作流配置（静态组件清单——漏斗①别名面）
	s.cfg = diagstate.LoadWorkflowConfig("")
	s.cfg.GuidanceRoundsLimit = 3
	s.cfg.Components = []diagstate.ComponentConfig{
		{Name: "推送服务", Aliases: []string{"push"}, Description: "消息推送下发链路"},
		{Name: "消息服务", Description: "即时消息收发"},
	}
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
	w, err := diagnosis.NewDiagnosisWorkflow(s.cfg, nil,
		kbsearch.RetrievalDeps{KB: hkb, History: true},
		kbsearch.RetrievalDeps{KB: bkb},
		g, nil, nil, nil, &agent.Deps{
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

// TestI2_intent卡点卡恢复_单向命中确认出口 单三元组种子 → 点卡（map 形态）
// 恢复 → 就绪 → history 真实检索单向命中 → ActConfirm 缺位直达 settle 终组件
// （边界出口）→ Completed。
func (s *GraphSuite) TestI2_intent卡点卡恢复_单向命中确认出口() {
	w, sess, _, _ := s.newCase(singleHitSeeds())

	// 首跑：缺组件 → INPUT_REQUIRED，挂起帧寻址 intent
	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State)
	io := s.interactionFrame(out)
	s.Equal("intent", io.ID, "挂起帧应寻址 intent 节点")

	// 卡契约：组件选项为合并清单（含推送服务；漏斗①别名面）
	card, ok := io.Value.(map[string]any)
	s.Require().True(ok)
	s.Contains(fmt.Sprintf("%v", card), "推送服务")

	// 点卡恢复 → 检索真链（rerank 计数递增）→ 单向命中 → ConfirmNode 挂起
	// [31.7/31.8 接回更新：确认与产出分离——产出段经 WriteStream 代理，卡不外发]
	before := s.rerankHits
	out2 := s.resume(w, sess, map[string]any{
		"answers": map[string]any{"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务"},
	})
	s.Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State, "单向命中应挂起 confirm 卡")
	s.Greater(s.rerankHits, before, "history 检索应真实触发 rerank 阶段")
	// 保留字回调 → SettleNode 归档 → 终态
	out3 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out3.State, "确认解决经 SettleNode 归档后终态")
}

// TestI3_intent卡裸文本恢复_Extras并入再就绪 string 形态恢复（文本直答）→
// 漏斗①未命中进 Extras → 再挂起 → 点卡就绪 → 单向命中 → 确认出口。
func (s *GraphSuite) TestI3_intent卡裸文本恢复_Extras并入再就绪() {
	w, sess, _, _ := s.newCase(singleHitSeeds())

	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State)

	// 裸文本恢复：漏斗①不命中 → Extras 并入 → 轮数+1 → 再挂起
	out2 := s.resume(w, sess, "高峰期才出现")
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State, "文本直答未命中组件应再挂起")

	// 点卡恢复 → 就绪 → 检索 → [31.7/31.8 接回更新] ConfirmNode 挂起 → 确认 → 终态
	out3 := s.resume(w, sess, map[string]any{
		"answers": map[string]any{"请选择出现问题的组件（可选 Other 手动填写）：": "push"},
	})
	s.Equal(workflowbase.WorkflowExecutionStateInputRequired, out3.State, "别名 push 命中后应挂起 confirm 卡")
	out4 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out4.State, "确认解决经 SettleNode 归档后终态")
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

	// 首跑 → intent 卡挂起
	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State)

	// 点卡就绪 → history 双根因同表象 → Top1 直出结论 → confirm 卡挂起
	out2 := s.resume(w, sess, map[string]any{
		"answers": map[string]any{"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务"},
	})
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

	// 首跑挂起 → 点卡恢复
	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State)
	before := s.rerankHits
	out2 := s.resume(w, sess, map[string]any{
		"answers": map[string]any{"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务"},
	})

	// 空根因防御升级 → business 空库 → agent 失败出口 → confirm 卡挂起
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

// TestI1_漏斗2聚合清单与描述向量预计算_真实链 FunnelRuntime 注入：合并清单
// （静态 + 库内聚合计入"通知渠道"）+ 原型向量经真实 embedding 端点预计算 +
// 漏斗③ HintInvoker 脚本桩（LLM 边界替身）→ 裸文本恢复"消息推送失败"经
// ②近邻+③交叉验证采信 → 就绪 → 检索确认出口。
func (s *GraphSuite) TestI1_漏斗2聚合清单与描述向量预计算_真实链() {
	w0, _, hkb, bkb := s.newCase([]common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	})
	_ = w0

	// 漏斗运行时：合并清单（静态 + 库内聚合计入项）+ 原型向量真实预计算
	emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
		ModelName: "test-embed", BaseURL: s.embedURL, APIKey: "k"})
	comps := append([]diagstate.ComponentConfig{}, s.cfg.Components...)
	comps = append(comps, diagstate.ComponentConfig{Name: "通知渠道", Description: "通知消息下发渠道"})
	vecs := map[string][][]float64{}
	for _, c := range comps {
		v, err := emb.EmbedDocuments(context.Background(), []string{c.Description})
		s.Require().NoError(err, "描述向量预计算应走真实 embedding 端点")
		vecs[c.Name] = v
	}
	s.Require().NotEmpty(vecs["通知渠道"][0], "预计算向量非空")
	funnel := &intent.FunnelRuntime{
		Components: comps,
		Vecs:       vecs,
		Embedder:   emb,
		HintInvoker: func(symptom string) (string, bool) {
			// 漏斗③ LLM 边界替身：与 ② 近邻一致（全等向量平序 top1=推送服务）
			// → 交叉采信；"通知渠道"（库内聚合计入项）已实证于卡 options
			return "推送服务", true
		},
	}

	g := guidance.NewGuidanceRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return `{"questions":[{"question":"偶发还是必现？","options":[{"label":"偶发","value":"偶发"},{"label":"必现","value":"必现"}],"multi_select":false,"header":"频率"}]}`, nil
	})
	w, err := diagnosis.NewDiagnosisWorkflow(s.cfg, funnel,
		kbsearch.RetrievalDeps{KB: hkb, History: true},
		kbsearch.RetrievalDeps{KB: bkb},
		g, nil, nil, nil, &agent.Deps{
			BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) {
				return nil, errors.New("agent node not exercised in this suite")
			},
			BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
				return map[string]any{"query": ""}
			},
		}, nil) // polishRt nil 降级确定性路径（31.5y 装配缝）
	s.Require().NoError(err)

	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	out := s.invokeFirst(w, sess)
	s.Require().Equal(workflowbase.WorkflowExecutionStateInputRequired, out.State)
	s.Contains(fmt.Sprintf("%v", s.interactionFrame(out).Value), "通知渠道",
		"合并清单应含库内聚合计入项（漏斗②清单+向量预计算面）")

	// 裸文本恢复：漏斗①未命中 → ②近邻+③交叉一致 → 采信 → 就绪
	// （卡 options 断言聚合清单：见首跑卡帧含"通知渠道"——库内聚合计入项）
	// [31.7/31.8 接回更新] 就绪 → 检索命中 → ConfirmNode 挂起（确认与产出分离）→
	// 保留字回调 → SettleNode 真实归档 → 终态
	out2 := s.resume(w, sess, "消息推送失败")
	s.Equal(workflowbase.WorkflowExecutionStateInputRequired, out2.State,
		"②③交叉采信就绪后检索命中应挂起 confirm 卡")
	out3 := s.resume(w, sess, map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Equal(workflowbase.WorkflowExecutionStateCompleted, out3.State,
		"确认解决应经 SettleNode 归档后终态")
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
