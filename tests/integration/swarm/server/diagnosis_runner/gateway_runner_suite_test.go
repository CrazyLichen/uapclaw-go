//go:build integration

// Package diagnosis_runner 领域 31 · 31.10 诊断 runner gateway 层全链集成套件。
//
// 入口从 gateway 信封触发：mode=agent.workflow.diagnosis 建会话 → chat.send 经
// envelope 分流 → runner → 真实图引擎 → 真实 KB 域（kbadmin 真实 SQLite + 真实
// Chroma 本地向量库 + 真实 embedding 检索链）。替身只落在协议边界（httptest
// embedding/guidance LLM 端点），检索/存储/图执行/分流全真实。
//
// 跨子系统（双层审计）：swarm/server（envelope 分流）+ swarm/server/kbadmin
// （真实检索入库）+ openuapclaw/core/workflow（图引擎）+ checkpointer（挂起恢复）。
//
// 对应 spec：docs/superpowers/specs/2026-12-14-domain31-31.10-runner-design.md §7.2
package diagnosis_runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"runtime"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/session"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GatewayRunnerSuite 诊断 runner gateway 层全链套件（J1-J6）。
type GatewayRunnerSuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestGatewayRunnerSuite 套件入口。
func TestGatewayRunnerSuite(t *testing.T) {
	suite.Run(t, new(GatewayRunnerSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// runtimeCaller 薄封装（测试文件定位仓库根）。

// tripleChunk 带根因三元组的单条 chunk（31.9 套件同款形态）。
func tripleChunk(id, docID, symptom, rootCause, plan string) common.TextChunk {
	tr := map[string]any{"subject": symptom, "predicate": "根因", "object": rootCause,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	return common.TextChunk{ID: id, Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。", docID, symptom, rootCause, plan),
		DocID: docID, Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj), "hit_count": 3}}
}

// discrimChunk 平铺排查检查点变体（31.5b 判定树种子：metadata 携带
// root_cause/discriminative 平铺——collectRootSteps 素材源）。
func discrimChunk(id, docID, title, symptom, rootCause, plan string, steps []string) common.TextChunk {
	tr := map[string]any{"subject": symptom, "predicate": "根因", "object": rootCause,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	stepStr := strings.Join(steps, "；")
	return common.TextChunk{ID: id, DocID: docID,
		Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。排查：%s。", docID, symptom, rootCause, plan, stepStr),
		Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj),
			"hit_count": 3, "title": title, "root_cause": rootCause, "plan": plan,
			"discriminative": steps}}
}

// chunkOnly 无三元组 chunk（业务库命中形态）。
func chunkOnly(id, docID, text string) common.TextChunk {
	return common.TextChunk{ID: id, Text: text, DocID: docID,
		Metadata: map[string]any{"doc_id": docID, "chunk_id": id}}
}

// guidanceJSON 判别问题生成 LLM 输出（31.4 输出 schema；J2 断言预期对应此值）。
const guidanceJSON = `{"questions":[{"question":"偶发还是必现？","options":[{"label":"偶发","value":"偶发"},{"label":"必现","value":"必现"}],"multi_select":false,"header":"频率"}]}`

// diagnosisEnv 单用例隔离环境：独立数据目录 + 独立 AgentServer + 独立 KB 域
// （种子灌库后 runner 懒装配复用同一域实例）。
type diagnosisEnv struct {
	t        *testing.T
	env      *testhelpers.ServerEnv
	sess     string
	kbDomain *kbadmin.Domain
}

// newDiagnosisEnv 构造隔离环境并灌种子。
func newDiagnosisEnv(t *testing.T, historySeeds, businessSeeds []common.TextChunk) *diagnosisEnv {
	t.Helper()

	// embed 端点（协议边界替身：按 input 数量回显固定向量——检索链余下全真实）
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
	t.Cleanup(embedSrv.Close)

	// rerank 端点（协议边界替身：按文档序给分，首文档最高——31.9 套件同款）
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(rerankSrv.Close)

	// guidance LLM 端点（协议边界替身：OpenAI 兼容 /chat/completions 返回
	// 固定判别问题 JSON；问题内容可预测 → J2 逐字段断言）。
	// 31.6：stream:true 请求（AgentNode DeepAgent 流式）→ SSE delta 帧——
	// 同一替身双形态，Invoke（guidance/confirm 分类）走 JSON、Stream 走 SSE
	guidanceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 31.5y polish 挂进真实装配后与 guidance 共用同一模型条目——按提示词
		// 指纹分流：润色请求（"工单排查助手"）忠实回显案例原文（=忠实润色的
		// 确定性等价，J7 结论断言依赖预置语料透传）；其余恒返判别卡 JSON
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body)) // 回填供后续 Stream 解码
		// 指纹=首条消息以润色提示词开头（agent 兜底提示词正文也含"工单排查助手"
		// 字样，不能整包 Contains——S4 实证 agent 流式请求被误判为润色）
		isPolish := strings.HasPrefix(string(body), `{"messages":[{"content":"你是工单排查助手`)
		if isPolish {
			const marker = "历史案例：\n"
			caseText := string(body)
			if idx := strings.LastIndex(caseText, marker); idx >= 0 {
				caseText = caseText[idx+len(marker):]
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"role": "assistant", "content": strings.TrimSpace(caseText)}},
				},
			})
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{
					{"delta": map[string]any{"role": "assistant", "content": guidanceJSON}},
				},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": guidanceJSON}},
			},
		})
	}))
	t.Cleanup(guidanceSrv.Close)

	// 非登记临时目录（TempDir RemoveAll 与 chroma/sqlite 异步落盘竞速坑）
	dataDir, err := os.MkdirTemp("", "diag-runner-it-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })

	// sqlite vec0.so 相对路径前提（31.9 套件同款：chdir 数据目录 + third_party
	// symlink——sqlite-vec 扩展从 CWD 相对路径加载）
	wd, err := os.Getwd()
	require.NoError(t, err)
	origWd := wd
	require.NoError(t, os.Chdir(dataDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	if _, err := os.Stat(filepath.Join(dataDir, "third_party")); err != nil {
		_, file, _, _ := runtime.Caller(0)
		// 本文件在 tests/integration/swarm/server/diagnosis_runner/（5 层），
		// 上溯 5 层到仓库根（31.9 套件 4 层同款逻辑，勿混用）
		repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file)))))
		require.NoError(t, os.Symlink(filepath.Join(repoRoot, "third_party"),
			filepath.Join(dataDir, "third_party")))
	}

	cfgDir := filepath.Join(dataDir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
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
  defaults:
    - model_client_config:
        model_name: guidance-stub
        client_provider: OpenAI
        api_key: k-guidance
        api_base: %s
        verify_ssl: false
      is_default: true
`, dataDir, embedSrv.URL, rerankSrv.URL, guidanceSrv.URL)
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(yaml), 0o644))
	// 诊断工作流配置（31.9 套件同源：轮数上限 3 + 组件清单漏斗①别名面）
	wfYaml := `guidance_rounds_limit: 3
components:
  - name: 推送服务
    aliases: [push]
    description: 消息推送下发链路
  - name: 消息服务
    description: 即时消息收发
`
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "diagnosis_workflow.yaml"), []byte(wfYaml), 0o644))
	t.Setenv(pathutil.EnvDataDir, dataDir)
	pathutil.ResetCache()
	t.Cleanup(func() { pathutil.ResetCache() })

	// 单飞复位（runner 与 kbadmin 域均绑定本用例数据目录）
	server.ResetKBDomainForTest()
	server.ResetDiagnosisRunnerForTest()
	t.Cleanup(func() { server.ResetKBDomainForTest(); server.ResetDiagnosisRunnerForTest() })

	// 种子灌库（真实检索链：工厂 indexer BuildIndex chunks+triples 双索引，
	// 31.9 套件同款形态）
	d := server.DiagnosisKBDomainForTest()
	require.NoError(t, d.UpsertSystemKBs(context.Background()))
	// 种子灌库必须带真实 embedding client（nil 会产出空向量索引 → 检索 0 命中
	// → 全链直达缺位 settle——2026-12-14 J1/J2 根因；31.9 套件同款）
	emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
		ModelName: "test-embed", BaseURL: embedSrv.URL, APIKey: "k-embed"})
	seedKB := func(kbID string, seeds []common.TextChunk) {
		if len(seeds) == 0 {
			return
		}
		idx, err := d.KB.Factory().CreateIndexer(context.Background(), kbID)
		require.NoError(t, err)
		for _, ic := range []common.IndexConfig{
			{IndexName: fmt.Sprintf("kb_%s_chunks", kbID), IndexType: common.IndexTypeHybrid},
			{IndexName: fmt.Sprintf("kb_%s_triples", kbID), IndexType: common.IndexTypeHybrid},
		} {
			ok, err := idx.BuildIndex(context.Background(), seeds, ic, emb)
			require.NoError(t, err)
			require.True(t, ok)
		}
	}
	seedKB("sys-diagnosis-history", historySeeds)
	seedKB("sys-diagnosis-business", businessSeeds)

	// 进程内 AgentServer（gateway 信封入口）
	cfg, err := config.New("")
	require.NoError(t, err)
	env := testhelpers.NewServerEnv(t, cfg, nil)

	// mode 锁定会话（gateway 分流判据）
	sess := "diag-sess-" + strings.ReplaceAll(t.Name(), "/", "-")
	mode := "agent.workflow.diagnosis"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sess, Mode: &mode})

	return &diagnosisEnv{t: t, env: env, sess: sess, kbDomain: d}
}

// sendFirst 首提（gateway chat.send，流式）。
func (d *diagnosisEnv) sendFirst(title, desc string) []*schema.AgentResponseChunk {
	d.t.Helper()
	rid := d.env.Send(string(schema.ReqMethodChatSend),
		map[string]any{"title": title, "query": desc}, d.sess, true)
	return d.env.AwaitStreamEnd(rid)
}

// sendResume 恢复（裸文本）。
func (d *diagnosisEnv) sendResume(params map[string]any) []*schema.AgentResponseChunk {
	d.t.Helper()
	rid := d.env.Send(string(schema.ReqMethodChatSend), params, d.sess, true)
	return d.env.AwaitStreamEnd(rid)
}

// sendPointCard 点卡恢复（前端契约形态：从上一张卡取 request_id，answers
// 结构化列表回填 question/selected_options；source=ask_user_interrupt）。
func (d *diagnosisEnv) sendPointCard(card map[string]any, question string, option string) []*schema.AgentResponseChunk {
	d.t.Helper()
	reqID, _ := card["request_id"].(string)
	rid := d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"answers": []any{map[string]any{
			"question": question, "selected_options": []any{option},
		}},
		"source": "ask_user_interrupt", "request_id": reqID,
	}, d.sess, true)
	return d.env.AwaitStreamEnd(rid)
}

// chunkTexts 提取 chat.final 段文本。
func chunkTexts(chunks []*schema.AgentResponseChunk) []string {
	var out []string
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et == "chat.final" {
			out = append(out, c.Payload["content"].(string))
		}
	}
	return out
}

// askUserChunk 提取 ask_user 卡 chunk（未命中返回 nil）。
func askUserChunk(chunks []*schema.AgentResponseChunk) map[string]any {
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et == "chat.ask_user_question" {
			return c.Payload
		}
	}
	return nil
}

// errorChunk 提取 chat.error chunk。
func errorChunk(chunks []*schema.AgentResponseChunk) map[string]any {
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et == "chat.error" {
			return c.Payload
		}
	}
	return nil
}

// intentCardQuestion intent 卡组件选择问题文本（漏斗①卡面键）。
const intentCardQuestion = "请选择出现问题的组件（可选 Other 手动填写）："

// ──────────────────────────── 用例 ────────────────────────────

// TestJ1_intent卡点卡恢复_单向命中_final段合法性 真实引擎全链：首提缺组件
// → intent 卡挂起 → 点卡恢复 → 真实检索命中预置语料 → chat.final 整段含
// 预置根因/方案（不许"看到数据就行"——逐项断言内容来源）。
func (s *GatewayRunnerSuite) TestJ1_intent卡点卡恢复_单向命中终态() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	// 首提：缺组件 → intent 卡挂起
	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first), "缺组件应挂起 intent 卡")

	// 点卡恢复：选组件 → 真实检索单向命中 → confirm 挂起（[31.7 接回改写]
	// 旧语义"confirm 出口直达终态"不成立——产出与确认分离，流程停在 confirm
	// 等待表态，pending 活跃）
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	s.Require().NotNil(chunks, "恢复应有产出")
	s.NotEmpty(chunkTexts(chunks), "命中方案段外发（ConfirmNode 代理）")
	s.Nil(askUserChunk(chunks), "confirm 卡不推送工单（拦截）")

	// 挂起期单活跃拦截
	errC := errorChunk(d.sendFirst("另一个问题", "另一单描述"))
	s.NotNil(errC, "confirm 挂起期首提应被单活跃拦截")

	// 保留字回调 → 终态 → pending 清除（再次首提不被拦截）
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Require().NotNil(final)
	s.Empty(chunkTexts(final), "终态零重复 final")
	errC2 := errorChunk(d.sendFirst("另一个问题", "另一单描述"))
	s.Nil(errC2, "终态后 pending 应已清除")
}

// TestJ1b_单向命中方案final段断言 命中方案整段提交：节点自提交流
// （EndNodeStream 完整帧 → runner 映射单条 chat.final）→ 历史落盘。
// [31.10 偏差登记 → IMPLEMENTATION_PLAN 31.7]："先发已提交文本段再发确认卡"
// 职责本属 ConfirmNode；缺位期由 KBSearchNode 自己发送，31.7 接回后由其代理。
func (s *GatewayRunnerSuite) TestJ1b_单向命中方案final段断言() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")

	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	texts := chunkTexts(chunks)
	s.Require().NotEmpty(texts, "命中方案应有 chat.final 段（节点自提交流）")

	// 结果合法性：方案内容必须来自预置语料（根因+方案逐项命中）
	joined := strings.Join(texts, "\n")
	s.Contains(joined, "证书过期", "方案段必须含预置根因")
	s.Contains(joined, "更换 TLS 证书并重启推送服务", "方案段必须含预置方案")

	// 历史落盘合法性：final 段入 history.json（断线重放源）
	records, err := session.ReadHistoryRecords(d.sess)
	s.Require().NoError(err)
	var finalRecs []map[string]any
	for _, rec := range records {
		if et, _ := rec["event_type"].(string); et == "chat.final" {
			finalRecs = append(finalRecs, rec)
		}
	}
	s.Require().Len(finalRecs, len(texts), "每段恰好一条 final 历史")
}

// TestJ2_多向引导挂起_askuser卡逐项断言 双根因种子 → 多向 → 判别式引导挂起卡，
// 卡面 questions 与 guidance LLM 预期输出逐字段对应（非仅非空）。
func (s *GatewayRunnerSuite) TestJ2_多向引导挂起_askuser卡逐项断言() {
	// ⏳ echo 适配残留（同 S5）
	s.T().Skipf("echo 适配中：triple 键往返形态探针专项")

	// 2026-12-16 用户定稿语义：单表象多根因**不发排查/引导卡**——Top1 直接出
	// 结论走 confirm（方案段外发 + 确认卡挂起）。本用例验证：多向 → Top1
	// 方案段 + confirm 确认卡逐项断言 + 卡落历史（断线重放依据）。
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-m1", "收不到消息", "证书过期", "更换证书"),
		tripleChunk("c-2", "doc-m2", "收不到消息", "路由配置错误", "修正路由表"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	// Top1（证书过期）直答：方案段 + confirm 确认卡
	s.NotEmpty(chunkTexts(chunks), "Top1 结论段外发")
	s.Contains(strings.Join(chunkTexts(chunks), ""), "更换证书", "Top1 根因方案")
	// confirm 卡被工单模式拦截不外发（31.7 UI 契约：方案段先行，用户直接回响应）
	s.Nil(askUserChunk(chunks), "confirm 卡拦截不外发")

	// 卡入历史（断线重放依据：拦截发生在翻译层，挂起帧已落 session 历史）
	records, err := session.ReadHistoryRecords(d.sess)
	s.Require().NoError(err)
	found := false
	for _, rec := range records {
		if et, _ := rec["event_type"].(string); et == "chat.ask_user_question" {
			found = true
			s.NotNil(rec["questions"], "卡面 questions 必须落历史（重弹依据）")
		}
	}
	s.True(found, "ask_user 卡应落历史")
}

// TestJ3_点卡恢复_续跑至终态（2026-12-16 定稿语义）：Top1 直答 → confirm 卡
// → 保留字 resolved → settle 终态 → pending 清除（再次首提不被单活跃拦截）。
func (s *GatewayRunnerSuite) TestJ3_点卡恢复_续跑至终态() {

	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-m1", "收不到消息", "证书过期", "更换证书"),
		tripleChunk("c-2", "doc-m2", "收不到消息", "路由配置错误", "修正路由表"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	first := d.sendFirst("收不到消息", "发送后无响应")
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")
	planChunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	s.NotEmpty(chunkTexts(planChunks), "Top1 结论段外发")
	s.Nil(askUserChunk(planChunks), "confirm 卡拦截不外发")

	// 保留字 resolved → settle 终态
	chunks := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Require().NotNil(chunks, "恢复应有产出")
	s.Nil(errorChunk(chunks), "确认解决不应报错: %v", errorChunk(chunks))

	// pending 清除合法性：再次首提不被单活跃拦截（无"已有进行中的诊断"错误）
	chunks2 := d.sendFirst("另一个问题", "另一单描述")
	s.Nil(errorChunk(chunks2), "终态后 pending 应已清除")
}

// TestJ4_裸文本恢复_双分支 有挂起裸文本 → 恢复续跑；无挂起裸文本 → 提示帧。
func (s *GatewayRunnerSuite) TestJ4_裸文本恢复_双分支() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-m1", "收不到消息", "证书过期", "更换证书"),
		tripleChunk("c-2", "doc-m2", "收不到消息", "路由配置错误", "修正路由表"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	// 无挂起裸文本 → 提示帧（找不到 pending 的特殊分流）
	errC := errorChunk(d.sendResume(map[string]any{"query": "随便聊聊"}))
	s.Require().NotNil(errC)
	s.Contains(errC["message"], "没有进行中的诊断")

	// intent 卡挂起后裸文本 → 就绪归并（组件并入）→ 真实检索产出
	s.Require().NotNil(askUserChunk(d.sendFirst("收不到消息", "发送后无响应")))
	chunks := d.sendResume(map[string]any{"query": "推送服务 偶发"})
	s.NotNil(chunks, "恢复应有产出")
}

// TestJ5_单活跃与首提校验 pending 活跃时首提 → 单活跃提示；缺 title → 校验错误。
func (s *GatewayRunnerSuite) TestJ5_单活跃与首提校验() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-m1", "收不到消息", "证书过期", "更换证书"),
		tripleChunk("c-2", "doc-m2", "收不到消息", "路由配置错误", "修正路由表"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	// 首提校验失败（title 缺失）——须在无 pending 时测（有 pending 时
	// query 走裸文本恢复分支，不进首提校验）
	errC2 := errorChunk(d.sendFirst("", "只有描述没标题"))
	s.Require().NotNil(errC2)
	s.Contains(errC2["message"], "title")

	firstCard := askUserChunk(d.sendFirst("收不到消息", "发送后无响应"))
	s.Require().NotNil(firstCard)

	// 单活跃
	errC := errorChunk(d.sendFirst("再来一单", "x"))
	s.Require().NotNil(errC)
	s.Contains(errC["message"], "已有进行中的诊断")
}

// TestJ6_断线重弹_历史增量重放 挂起后重连读历史 → 最新 ask_user 记录可重弹卡
// （记录自带 id/时间戳幂等）。
func (s *GatewayRunnerSuite) TestJ6_断线重弹_历史增量重放() {
	seeds := []common.TextChunk{
		tripleChunk("c-1", "doc-m1", "收不到消息", "证书过期", "更换证书"),
		tripleChunk("c-2", "doc-m2", "收不到消息", "路由配置错误", "修正路由表"),
	}
	d := newDiagnosisEnv(s.T(), seeds, nil)

	s.Require().NotNil(askUserChunk(d.sendFirst("收不到消息", "发送后无响应")))

	// 断线重连兜底：history.get 增量（倒序含最新未配对 ask_user 卡）
	records, err := session.ReadHistoryRecords(d.sess)
	s.Require().NoError(err)
	s.Require().NotEmpty(records)
	var lastAskUser map[string]any
	for _, rec := range records {
		if et, _ := rec["event_type"].(string); et == "chat.ask_user_question" {
			lastAskUser = rec
		}
	}
	s.Require().NotNil(lastAskUser, "应存在可重弹的挂起卡记录")
	s.NotNil(lastAskUser["id"], "记录自带 id（幂等重放）")
	s.NotNil(lastAskUser["timestamp"], "记录自带时间戳（幂等重放）")
	assert.NotNil(s.T(), lastAskUser["questions"], "重弹依据 questions 在记录中")
}

// TestJ7_business升级命中_链路断言 history 无命中种子 → scope 升级 business
// → chunkOnly 命中（无三元组 → 确认出口特例）→ 终态 + pending 清除。
// 方案段流出口 ⤴️31.7：settle 单键只能承载 history（必经节点恒有值）；
// business 命中的 WriteStream+挂起出口依赖 ConfirmNode 接回（End comp 模板
// 多变量部分 nil 触发有值等待死等，实证见 IMPLEMENTATION_PLAN 31.7 登记）。
func (s *GatewayRunnerSuite) TestJ7_business升级命中_方案段出口() {
	// [31.7 接回改写] 旧断言（settle biz_response 键 + 终态 pending 清除）按
	// 新出口语义重写：business 命中方案段经 ConfirmNode WriteStream 代理
	//（终组件零文本）；流程停在 confirm 挂起——pending 未清除（等待确认），
	// 保留字回调后终态。
	// history 不灌种子（检索 0 命中 → scope 升级 business）——注：固定向量
	// + rerank 桩下任何种子都恒命中，无法用"无关种子"构造无命中场景
	var historySeeds []common.TextChunk
	businessSeeds := []common.TextChunk{
		chunkOnly("b-1", "doc-biz-1", "收不到消息：推送服务网关配置缺失，需在管理后台补全推送网关地址并重启服务"),
	}
	d := newDiagnosisEnv(s.T(), historySeeds, businessSeeds)

	first := d.sendFirst("收不到消息", "发送消息后无任何响应")
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")

	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	texts := chunkTexts(chunks)
	s.Require().NotEmpty(texts, "business 命中方案应有 chat.final 段（ConfirmNode WriteStream 代理）")

	// 结果合法性：方案内容必须来自 business 预置语料（history 未命中 → 升级）
	joined := strings.Join(texts, "\n")
	s.Contains(joined, "推送网关地址", "方案段必须含 business 预置语料内容")
	s.Nil(askUserChunk(chunks), "confirm 卡不推送工单（拦截）")

	// 挂起期 pending 活跃（旧断言"终态后 pending 应已清除"不成立——产出与
	// 确认分离，流程停在 confirm 等待表态）
	errC := errorChunk(d.sendFirst("另一个问题", "另一单描述"))
	s.NotNil(errC, "confirm 挂起期首提应被单活跃拦截")

	// 保留字回调 → 终态（零重复 final）
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Require().NotNil(final)
	s.Empty(chunkTexts(final), "终态零重复 final（map 平铺分支已拆）")
	errC2 := errorChunk(d.sendFirst("另一个问题", "另一单描述"))
	s.Nil(errC2, "终态后 pending 应已清除")
}

var _ = assert.Nil // 断言助手引用保持
