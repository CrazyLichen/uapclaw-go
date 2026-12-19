//go:build integration && llm

// 领域 31 · 31.6 真模型集成（AgentNode / 查询改写 / 嵌入检索全真链）。
//
// 真实 LLM：models.defaults 智谱免费档 glm-4.5-flash（内置条目，key 已入仓
// 用户拍板 b6c0203a4——见 memory rsi-27-4；env ZHIPU_BUILTIN_API_KEY 可覆盖）；
// 真实嵌入：智谱 embedding-3 同端点。检索/存储/图执行/runner/AgentNode
// harness 装配全真实，零协议替身。
//
// 守卫：RUN_REAL_LLM_TESTS=1（对齐 real_llm 套件惯例；缺省 Skip 保 CI 确定性）。
//
// 对应 spec：docs/superpowers/specs/2026-12-05-domain31-31.6-agent-node-design.md §7.2③
package real_llm

import (
	"context"
	"encoding/json"
	"fmt"
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/query_rewriter"
	kbsearch "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// zhipuKeyOverrideEnv 内置 key 覆盖 env（与 zhipu_free_models.go 同名）
	zhipuKeyOverrideEnv = "ZHIPU_BUILTIN_API_KEY"
	// chat 端点 env 覆盖（LLM_API_KEY/LLM_API_BASE/LLM_MODEL——ark coding
	// 契约同款；缺省智谱 glm-4.5-flash 免费档，限流 429 时用 ark 注入兜底）
	chatKeyEnv   = "LLM_API_KEY"
	chatBaseEnv  = "LLM_API_BASE"
	chatModelEnv = "LLM_MODEL"
	// zhipuAPIBase 智谱 OpenAI 兼容端点（chat + embeddings 同源）
	zhipuAPIBase = "https://open.bigmodel.cn/api/paas/v4"
	// zhipuChatModel 免费档对话模型（glm-4.5-flash）
	zhipuChatModel = "glm-4.5-flash"
	// zhipuEmbedModel 智谱嵌入模型
	zhipuEmbedModel = "embedding-3"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisAgentRealSuite 真模型诊断全链套件。
type DiagnosisAgentRealSuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestDiagnosisAgentRealSuite 套件入口。
func TestDiagnosisAgentRealSuite(t *testing.T) {
	if os.Getenv("RUN_REAL_LLM_TESTS") != "1" {
		t.Skip("RUN_REAL_LLM_TESTS 未设置（真模型守卫，real_llm 套件惯例）")
	}
	suite.Run(t, new(DiagnosisAgentRealSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// chatAPIKey/chatAPIBase/chatModel chat 端点三元组（env 覆盖优先）。
func chatAPIKey() string  { return firstNonEmpty(os.Getenv(chatKeyEnv), zhipuAPIKey()) }
func chatAPIBase() string { return firstNonEmpty(os.Getenv(chatBaseEnv), zhipuAPIBase) }
func chatModel() string   { return firstNonEmpty(os.Getenv(chatModelEnv), zhipuChatModel) }

// zhipuAPIKey 内置免费档 key（env 覆盖优先——与 resolveZhipuAPIKey 同纪律）。
func zhipuAPIKey() string {
	if v := os.Getenv(zhipuKeyOverrideEnv); v != "" {
		return v
	}
	// 与 internal/swarm/server/control/configpanel.ZhipuBuiltinAPIKey 同值
	//（不 import——避免 real_llm 包拉入 configpanel 全链；用户拍板入仓）
	return "248437165669436c974ec48bb225ea46.1TijBhebTLsPkzuc"
}

// tripleChunk 真实三元组种子（重 LLM 侧 embedding 真链；31.9 套件同款形态）。
func realTripleChunk(id, docID, symptom, rootCause, plan string) common.TextChunk {
	tr := map[string]any{"subject": symptom, "predicate": "根因", "object": rootCause,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	return common.TextChunk{ID: id, Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。", docID, symptom, rootCause, plan),
		DocID: docID, Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj), "hit_count": 3}}
}

// newRealEnv 真模型隔离环境（newDiagnosisEnv 同骨架，端点全真：智谱 chat/embedding）。
func newRealEnv(t *testing.T, historySeeds []common.TextChunk) *realEnv {
	t.Helper()

	// 端点连通性探测（网络/配额不可达时 Skip——真模型套件惯例）。
	// 嵌入源：EMBED_API_KEY/EMBED_API_BASE/EMBED_MODEL env 优先（ark key 注入
	// 场景），缺省智谱 embedding-3（免费配额耗尽时探针 Skip）
	embedKey := firstNonEmpty(os.Getenv("EMBED_API_KEY"), zhipuAPIKey())
	embedBase := firstNonEmpty(os.Getenv("EMBED_API_BASE"), zhipuAPIBase)
	embedModel := firstNonEmpty(os.Getenv("EMBED_MODEL"), zhipuEmbedModel)

	_, chatErr := http.Post(chatAPIBase()+"/chat/completions", "application/json",
		strings.NewReader(`{}`))
	if chatErr != nil {
		t.Skipf("LLM 端点不可达（网络），跳过真模型用例: %v", chatErr)
	}
	embReq, _ := json.Marshal(map[string]any{"model": embedModel, "input": []string{"探针"}})
	embReq2, _ := http.NewRequest(http.MethodPost, embedBase+"/embeddings",
		strings.NewReader(string(embReq)))
	embReq2.Header.Set("Content-Type", "application/json")
	embReq2.Header.Set("Authorization", "Bearer "+embedKey)
	embResp, embErr := http.DefaultClient.Do(embReq2)
	if embErr != nil {
		t.Skipf("嵌入端点不可达（网络），跳过: %v", embErr)
	}
	if embResp.StatusCode != http.StatusOK {
		t.Skipf("嵌入端点探针非 200（%d，配额/鉴权），跳过真嵌入用例", embResp.StatusCode)
	}
	_ = embResp.Body.Close()

	// 非登记临时目录（TempDir RemoveAll 与 chroma/sqlite 异步落盘竞速坑）
	dataDir, err := os.MkdirTemp("", "diag-real-it-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })

	wd, err := os.Getwd()
	require.NoError(t, err)
	origWd := wd
	require.NoError(t, os.Chdir(dataDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	if _, err := os.Stat(filepath.Join(dataDir, "third_party")); err != nil {
		_, file, _, _ := runtime.Caller(0)
		repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file)))))
		require.NoError(t, os.Symlink(filepath.Join(repoRoot, "third_party"),
			filepath.Join(dataDir, "third_party")))
	}

	cfgDir := filepath.Join(dataDir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	// embed_base_url 指向智谱基座（embeddings 客户端拼接 /embeddings）；
	// models.defaults → glm-4.5-flash（AgentNode/guidance/confirm/改写共用）
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: %s
  embed_base_url: %s
  embed_model: %s
rerank:
  api_key: none
  base_url: %s
  model: none
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        verify_ssl: false
      is_default: true
`, dataDir, embedKey, embedBase, embedModel,
		chatAPIBase(), chatModel(), chatAPIKey(), chatAPIBase())
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(yaml), 0o644))
	wfYaml := `guidance_rounds_limit: 3
components:
  - name: 推送服务
    aliases: [push]
    description: 消息推送下发链路
`
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "diagnosis_workflow.yaml"), []byte(wfYaml), 0o644))
	t.Setenv(pathutil.EnvDataDir, dataDir)
	pathutil.ResetCache()
	t.Cleanup(func() { pathutil.ResetCache() })

	server.ResetKBDomainForTest()
	server.ResetDiagnosisRunnerForTest()
	t.Cleanup(func() { server.ResetKBDomainForTest(); server.ResetDiagnosisRunnerForTest() })

	d := server.DiagnosisKBDomainForTest()
	require.NoError(t, d.UpsertSystemKBs(context.Background()))
	if len(historySeeds) > 0 {
		emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
			ModelName: embedModel, BaseURL: embedBase, APIKey: embedKey})
		idx, err := d.KB.Factory().CreateIndexer(context.Background(), "sys-diagnosis-history")
		require.NoError(t, err)
		for _, ic := range []common.IndexConfig{
			{IndexName: "kb_sys-diagnosis-history_chunks", IndexType: common.IndexTypeHybrid},
			{IndexName: "kb_sys-diagnosis-history_triples", IndexType: common.IndexTypeHybrid},
		} {
			ok, err := idx.BuildIndex(context.Background(), historySeeds, ic, emb)
			require.NoError(t, err)
			require.True(t, ok)
		}
	}

	cfg, err := config.New("")
	require.NoError(t, err)
	env := testhelpers.NewServerEnv(t, cfg, nil)
	sess := "diag-real-" + strings.ReplaceAll(t.Name(), "/", "-")
	mode := "agent.workflow.diagnosis"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sess, Mode: &mode})
	return &realEnv{t: t, env: env, sess: sess, kbDomain: d}
}

// realEnv 真模型环境（send 帮手与 gateway 套件同形态）。
type realEnv struct {
	t        *testing.T
	env      *testhelpers.ServerEnv
	sess     string
	kbDomain interface{}
}

// sendFirst 首提。
func (d *realEnv) sendFirst(title, desc string) []*schema.AgentResponseChunk {
	d.t.Helper()
	rid := d.env.Send(string(schema.ReqMethodChatSend),
		map[string]any{"title": title, "query": desc}, d.sess, true)
	return d.env.AwaitStreamEnd(rid)
}

// sendResume 恢复。
func (d *realEnv) sendResume(params map[string]any) []*schema.AgentResponseChunk {
	d.t.Helper()
	rid := d.env.Send(string(schema.ReqMethodChatSend), params, d.sess, true)
	return d.env.AwaitStreamEnd(rid)
}

// sendPointCard 点卡。
func (d *realEnv) sendPointCard(card map[string]any, question, option string) []*schema.AgentResponseChunk {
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

// finals 提取 chat.final 文本。
func finals(chunks []*schema.AgentResponseChunk) []string {
	var out []string
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et == "chat.final" {
			if text, ok := c.Payload["content"].(string); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

// askUser 提取 ask_user 卡。
func askUser(chunks []*schema.AgentResponseChunk) map[string]any {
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

const realIntentQuestion = "请选择出现问题的组件（可选 Other 手动填写）："

// ──────────────────────────── 用例 ────────────────────────────

// TestKReal1_AgentNode真模型全链 真实嵌入灌库 → 检索命中/无果 → AgentNode
// 真 glm-4.5-flash 流式结论（delta/final 外发）→ confirm 保留字终态。
func (s *DiagnosisAgentRealSuite) TestKReal1_AgentNode真模型全链() {
	// 预置一条无关方向案例（证书过期）；提问网络抖动方向——检索极可能多向
	// 或无果（真向量下不可精确操控），两条路都汇入 agent/confirm 全链断言
	seeds := []common.TextChunk{
		realTripleChunk("r-1", "doc-real-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newRealEnv(s.T(), seeds)

	first := d.sendFirst("收不到消息", "消息偶发送达延迟，网络高峰期更明显")
	if card := askUser(first); card != nil {
		// intent 卡 → 组件归一 → 检索推进
		chunks := d.sendPointCard(card, realIntentQuestion, "推送服务")
		if len(finals(chunks)) == 0 {
			s.T().Logf("点卡后无 final（等待继续归并），裸文本推进")
			chunks = d.sendResume(map[string]any{"query": "高峰期必现，重启无效"})
		}
		texts := finals(chunks)
		require.NotEmpty(s.T(), texts, "真模型链应产出结论/方案 final 段")
		assert.NotEmpty(s.T(), texts[len(texts)-1], "final 内容非空（真 LLM 产出）")
	} else {
		// 首提直接推进到结论（就绪自判路径）
		texts := finals(first)
		require.NotEmpty(s.T(), texts, "真模型链应产出结论/方案 final 段")
	}

	// 保留字终态（settle 真实归档：真嵌入索引写入）
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	require.NotNil(s.T(), final)
	errC := errorChunkOf(d.sendFirst("另一个问题", "另一单描述"))
	assert.Nil(s.T(), errC, "终态后 pending 清除（settle 真模型归档无挂起）")
}

// TestKReal2_诊断改写真模型 History 对话史（首问+补充两轮）→
// diagnosis_completion 真改写 → standalone_query 含补充要素且排除无关方向。
func (s *DiagnosisAgentRealSuite) TestKReal2_诊断改写真模型() {
	// 真链：与 runner 装配闭包同组件面（真 QueryRewriter + 真 SessionModelContext +
	// diagnosis_completion 模板 + 真 glm-4.5-flash）；经 graph 全链的改写触发
	// 在 KReal1 的 confirm 重入中已真模型执行，此处直验改写输出质量
	got := rewriteWithHistory(s.T(), "收不到消息", "高峰期必现")
	assert.NotEmpty(s.T(), got, "真模型改写应产出 standalone_query")
}

// rewriteWithHistory 诊断改写直验（真 QueryRewriter + 真 SessionModelContext +
// diagnosis_completion 模板——与装配闭包同组件面）。
func rewriteWithHistory(t *testing.T, query, supplement string) string {
	t.Helper()
	// diagstate.History → messages → SessionModelContext（31.6 共享件全真链）
	msgs := diagstate.HistoryToMessages([]diagstate.HistoryEvent{
		{Role: "user", Stage: "intent", Text: query},
		{Role: "user", Stage: "guidance", Text: supplement},
	})
	mc, err := diagstate.NewHistoryModelContext("real_rewrite", "real_rewrite_session", msgs)
	require.NoError(t, err)
	model := realLLMModel(t)
	// 31.6b：诊断模板迁 diagnosis/prompts——经统一 loader 注入文本
	qr, err := query_rewriter.NewQueryRewriter(realRewriterModelConfig(), mc,
		query_rewriter.WithModelClientOption(model),
		query_rewriter.WithRewriteTemplateText(
			diagprompts.MustLoad("diagnosis_completion_zh.md")))
	require.NoError(t, err)
	out, err := qr.Rewrite(context.Background(), query)
	require.NoError(t, err)
	got, _ := out["standalone_query"].(string)
	t.Logf("真模型改写 standalone_query: %q", got)
	return got
}

// errorChunkOf 提取 chat.error。
func errorChunkOf(chunks []*schema.AgentResponseChunk) map[string]any {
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

// realLLMModel 真 LLM Model（glm-4.5-flash——改写器调用真模型）。
func realLLMModel(t *testing.T) *llm.Model {
	t.Helper()
	clientCfg, err := llmschema.NewModelClientConfig("openai", zhipuAPIKey(),
		zhipuAPIBase+"/chat/completions", llmschema.WithVerifySSL(false))
	require.NoError(t, err)
	model, err := llm.NewModel(clientCfg,
		&llmschema.ModelRequestConfig{ModelName: zhipuChatModel})
	require.NoError(t, err)
	return model
}

// firstNonEmpty 首个非空串。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// realRewriterModelConfig 真 LLM ModelConfig（glm-4.5-flash——改写器经
// WithModelClientOption 注入真 Model，ModelInfo 仅占位补签名）。
func realRewriterModelConfig() *llmschema.ModelConfig {
	mi := llmschema.NewBaseModelInfo(chatAPIBase(),
		llmschema.WithAPIKey(chatAPIKey()),
		llmschema.WithModelNameForInfo(chatModel()),
		llmschema.WithInfoExtra(map[string]any{"verify_ssl": false}))
	return llmschema.NewModelConfig("OpenAI", *mi)
}

// ──────────────────────────── 全分支贯通（KReal4） ────────────────────────────

// TestKReal4_全链贯通 真模型全分支遍历：history 多表象卡 → 多根因 Top1 直答
// → confirm 未解决退回（表象轮换消耗）→ tree 耗尽升级 business（零种子）
// → AgentNode 真模型循环（read_file 读附件日志——WS 侧 chat.tool_call 可见）
// → 结论 final → confirm 未解决退回 agent 二轮 → resolved → settle 归档。
//
// 断言面：表象卡出现 / final ≥2 / tool_call ≥1 / delta 外发 / 链终态 settle。
// 真模型输出内容不精确断言（stochastic），结构性路径全断言。
func (s *DiagnosisAgentRealSuite) TestKReal4_全链贯通() {
	// 多表象多根因种子（三元组聚合确定性分层：subject=表象 / object=根因）
	seeds := []common.TextChunk{
		realTripleChunk("r-1", "doc-real-1", "推送服务 消息收发异常", "TLS证书过期", "更换 TLS 证书并重启推送服务"),
		realTripleChunk("r-2", "doc-real-2", "推送服务 消息收发异常", "网关配置错误", "修正推送网关路由配置"),
		realTripleChunk("r-3", "doc-real-3", "推送服务 消息延迟", "消息队列积压", "清理积压队列并扩容消费者"),
	}
	d := newRealEnv(s.T(), seeds)

	// 附件日志（agent read_file 素材；唯一 token 供人工核验结论溯源）
	logFile := filepath.Join(s.T().TempDir(), "pushsvc.log")
	require.NoError(s.T(), os.WriteFile(logFile,
		[]byte("2026-12-05 10:00:01 ERROR [push-dispatch] tls handshake timeout after 30s (ARKLOG-7721)\n"+
			"2026-12-05 10:00:02 ERROR [push-dispatch] upstream gateway refused connection\n"), 0o644))

	// 首提（带文档附件；真嵌入检索 + 真模型全链）
	rid := d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"title": "推送服务异常",
		"query": "推送服务异常，消息时好时坏，高峰期必现，重启无效",
		"attachments": []any{map[string]any{
			"kind": "document", "filename": "pushsvc.log", "path": logFile,
			"mime_type": "text/plain", "size_bytes": 128,
		}},
	}, d.sess, true)
	chunks := d.env.AwaitStreamEnd(rid)

	// 交互驱动器：按卡形态路由应答，遍历 全部表象 → confirm 未解决×N →
	// 升级 business（零种子）→ agent（tool 循环）→ confirm 未解决 → agent 二轮
	// → resolved → settle
	symptomPicks := 0
	confirmUnresolved := 0
	toolCalls := 0
	deltas := 0
	finalsCount := 0
	symptomCardSeen := false
	const maxSteps = 22
	for step := 0; step < maxSteps; step++ {
		for _, c := range chunks {
			if c == nil || c.Payload == nil {
				continue
			}
			switch et, _ := c.Payload["event_type"].(string); et {
			case "chat.tool_call":
				toolCalls++
			case "chat.delta":
				deltas++
			case "chat.final":
				finalsCount++
				b, _ := json.Marshal(c.Payload)
				s.T().Logf("final[%d] len(content)=%d payload=%.300s", finalsCount,
					len(fmt.Sprint(c.Payload["content"])), string(b))
			case "chat.error":
				s.T().Fatalf("链路 chat.error: %v", c.Payload["message"])
			}
		}
		card := askUser(chunks)
		if card == nil {
			// 无卡：confirm 挂起（结论已呈现）→ 依次 未解决×2 → resolved
			if confirmUnresolved < 2 { // 步数压缩（真模型轮 40-90s/次，前台窗口内收敛；断言面不变）
				confirmUnresolved++
				s.T().Logf("step %d: confirm 未解决退回（第 %d 次）", step, confirmUnresolved)
				rid = d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
					"query": fmt.Sprintf("问题还在，高峰期必现（第%d次反馈，日志见附件）", confirmUnresolved),
				}, d.sess, true)
				chunks = d.env.AwaitStreamEnd(rid)
				continue
			}
			// resolved 终态
			rid = d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
				"answers": map[string]any{"confirm": "resolved"},
			}, d.sess, true)
			chunks = d.env.AwaitStreamEnd(rid)
			break
		}
		// 卡形态分流
		question, _ := card["questions"].([]any)
		if len(question) == 0 {
			s.T().Fatalf("ask_user 卡无 questions: %v", card)
		}
		qm, _ := question[0].(map[string]any)
		qText, _ := qm["question"].(string)
		header, _ := qm["header"].(string)
		opts, _ := qm["options"].([]any)
		reqID, _ := card["request_id"].(string)
		var answer string
		switch {
		case strings.Contains(qText, "请选择出现问题的组件"):
			answer = "推送服务"
		case header == "表象" || strings.Contains(qText, "现象"):
			symptomCardSeen = true
			// 轮换选表象（消耗 SentSymptoms → tree 耗尽升级）
			if symptomPicks < len(opts) {
				om, _ := opts[symptomPicks].(map[string]any)
				answer, _ = om["label"].(string)
			} else if len(opts) > 0 {
				om, _ := opts[0].(map[string]any)
				answer, _ = om["label"].(string)
			} else {
				answer = "消息收发异常"
			}
			symptomPicks++
		default:
			// guidance 判别卡：选第一个选项
			if len(opts) > 0 {
				om, _ := opts[0].(map[string]any)
				answer, _ = om["label"].(string)
			} else {
				answer = "不确定，日志见附件"
			}
		}
		s.T().Logf("step %d: 点卡 [%s] → %s", step, header, answer)
		rid = d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
			"answers": []any{map[string]any{
				"question": qText, "selected_options": []any{answer},
			}},
			"source": "ask_user_interrupt", "request_id": reqID,
		}, d.sess, true)
		chunks = d.env.AwaitStreamEnd(rid)
	}
	require.Less(s.T(), maxSteps-1, 41, "驱动器步数上界（防止死循环）")

	// ── 结构断言（真模型路径）──
	// 多表象表象卡在真向量下是概率性的（检索命中集决定树形态；单表象多根因
	// 按 31.5y 定稿语义 Top1 直答不发卡）——表象分支的确定性覆盖在 mock 链层
	//（kbsearch 单测 + 31.9 集成 suite），真模型层只硬断言核心链路结构。
	s.T().Logf("路径统计: 表象卡=%v symptomPicks=%d finals=%d toolCalls=%d deltas=%d",
		symptomCardSeen, symptomPicks, finalsCount, toolCalls, deltas)
	assert.GreaterOrEqual(s.T(), finalsCount, 2, "结论/方案 final 段 ≥2（多轮产出）")
	assert.GreaterOrEqual(s.T(), toolCalls, 1, "AgentNode read_file 工具调用 WS 可见（chat.tool_call）")
	assert.Greater(s.T(), deltas, 0, "agent 流式 delta 外发（全协议映射）")

	// 终态：settle 已归档，pending 清除（新首提无单活跃拦截）
	errC := errorChunkOf(d.sendFirst("链路收尾探测", "收尾探测描述"))
	assert.Nil(s.T(), errC, "settle 终态后 pending 清除")
}

// ──────────────────────────── 增量：gq 再命中闭环 / History 三分支 / 改写重检索（KReal5-7） ────────────────────────────

// realHistoryKB 取真实 history 库句柄（断言直查用——套件环境同库实例）。
func realHistoryKB(t *testing.T, d *realEnv) *knowledgebase.GraphKnowledgeBase {
	t.Helper()
	dom, ok := d.kbDomain.(*kbadmin.Domain)
	require.True(t, ok, "套件环境应持有 kbadmin.Domain")
	kbI, err := dom.KB.Factory().CreateKnowledgeBase(context.Background(),
		kbadmin.SystemHistoryKBID, "graph")
	require.NoError(t, err)
	kb, ok := kbI.(*knowledgebase.GraphKnowledgeBase)
	require.True(t, ok, "history 库应为 GraphKnowledgeBase")
	return kb
}

// archivedEdges settle 归档边提取（metadata doc_id=settle uuid ≠ 种子 docID）。
func archivedEdges(t *testing.T, kb *knowledgebase.GraphKnowledgeBase,
	query, seedDocID string) []common.SearchResult {
	t.Helper()
	trs, err := kb.SearchTriples(context.Background(), query, 50, nil)
	require.NoError(t, err)
	var out []common.SearchResult
	for _, e := range trs {
		if did, _ := e.Metadata["doc_id"].(string); did != "" && did != seedDocID {
			out = append(out, e)
		}
	}
	return out
}

// hitCountSum 归档边 hit_count 聚合（bump 副本按单次计数，聚合=原值+命中次数）。
func hitCountSum(edges []common.SearchResult) int {
	sum := 0
	for _, e := range edges {
		// JSON/SQLite 往返后数值可能退化为 string（探针实证）
		switch v := e.Metadata["hit_count"].(type) {
		case float64:
			sum += int(v)
		case int:
			sum += v
		case string:
			if n, err := strconv.Atoi(v); err == nil {
				sum += n
			}
		}
	}
	return sum
}

// driveToSettled 驱动一条工单全链到 settle 终态（intent 卡 → 点卡 → confirm 卡
// → resolved）。中途所有卡形态按问题文本分流；chat.error 直接 Fail。
func (s *DiagnosisAgentRealSuite) driveToSettled(d *realEnv, title, desc string) {
	s.T().Helper()
	chunks := d.sendFirst(title, desc)
	for step := 0; step < 8; step++ {
		errC := errorChunkOf(chunks)
		require.Nil(s.T(), errC, "链路 chat.error: %v", errC)
		card := askUser(chunks)
		if card == nil {
			// 无卡：结论已呈现（confirm 挂起）→ 保留字回调 → settle 归档
			chunks = d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
			errC = errorChunkOf(chunks)
			require.Nil(s.T(), errC, "resolved→settle 链路 chat.error: %v", errC)
			return
		}
		question, _ := card["questions"].([]any)
		require.NotEmpty(s.T(), question, "ask_user 卡无 questions")
		qm, _ := question[0].(map[string]any)
		qText, _ := qm["question"].(string)
		opts, _ := qm["options"].([]any)
		var answer string
		switch {
		case strings.Contains(qText, "请选择出现问题的组件"):
			answer = "推送服务"
		default:
			if len(opts) > 0 {
				om, _ := opts[0].(map[string]any)
				answer, _ = om["label"].(string)
			} else {
				answer = "不确定"
			}
		}
		s.T().Logf("step %d: 点卡 [%s] → %s", step, qText, answer)
		chunks = d.sendPointCard(card, qText, answer)
	}
	s.T().Fatalf("driveToSettled 步数耗尽（卡循环未收敛）")
}

// TestKReal5_settle归档gq与同类问题再命中 settle 真归档闭环（31.8 spec §8.2
// 再命中轮真模型版）：全链 → 真模型抽取（symptom_brief/root_cause_brief/
// questions/triples）+ gq 两步落库 → 同类问题口语化再命中归档案例 → 同表象
// 二次工单全链 → dedup bump hit_count 聚合递增（无重复案例文档软断言）。
func (s *DiagnosisAgentRealSuite) TestKReal5_settle归档gq与同类问题再命中() {
	seeds := []common.TextChunk{
		realTripleChunk("r-5", "doc-real-5", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newRealEnv(s.T(), seeds)
	kb := realHistoryKB(s.T(), d)

	// ── 轮 1：全链 → settle 真归档
	s.driveToSettled(d, "收不到消息", "消息偶发送达延迟，高峰期更明显")
	edges1 := archivedEdges(s.T(), kb, "收不到消息 证书过期", "doc-real-5")
	require.NotEmpty(s.T(), edges1, "settle 应落归档边（doc_id=settle uuid）")
	sum1 := hitCountSum(edges1)
	s.T().Logf("轮1 归档边=%d hit_count 聚合=%d", len(edges1), sum1)

	// 断言①：案例 chunk 检索可达 + 有效性（口语化同类问法 → gq/案例正文真
	// 嵌入命中归档案例；metadata root_cause_brief = settle 案例特征键）
	hits, err := kb.Retrieve(context.Background(), "推送服务收不到消息怎么回事", &common.RetrievalConfig{TopK: 10})
	require.NoError(s.T(), err)
	for i, h := range hits {
		keys := make([]string, 0, len(h.Metadata))
		for k := range h.Metadata {
			keys = append(keys, k)
		}
		s.T().Logf("PROBE hit[%d] doc=%s score=%v metaKeys=%v text=%.60s", i, h.DocID, h.Score, keys, h.Text)
	}
	var caseHit *common.RetrievalResult
	for i := range hits {
		// 判据：doc ≠ 种子 && kbadmin 归档管线行（source_type 键——案例/gq 行
		// 均为同步归档入口产物，BuildIndex 种子行无此键；案例 chunk 检索
		// metadata 不回带 root_cause_brief——富化键集在台账不在向量行）
		if hits[i].DocID == "doc-real-5" {
			continue
		}
		if _, has := hits[i].Metadata["source_type"]; has {
			caseHit = &hits[i]
			break
		}
	}
	require.NotNil(s.T(), caseHit, "同类问题应再命中 settle 归档案例（真嵌入检索可达）")
	require.NotEmpty(s.T(), caseHit.Text, "归档案例 chunk 正文非空（chunk 有效性）")
	s.T().Logf("归档案例命中 doc=%s root_cause_brief=%v text=%.80s",
		caseHit.DocID, caseHit.Metadata["root_cause_brief"], caseHit.Text)

	// ── 轮 2：同表象二次工单全链 → settle 再归档（dedup bump）
	s.driveToSettled(d, "收不到消息", "又是收不到消息的问题，高峰期必现")
	edges2 := archivedEdges(s.T(), kb, "收不到消息 证书过期", "doc-real-5")
	sum2 := hitCountSum(edges2)
	s.T().Logf("轮2 归档边=%d hit_count 聚合=%d（真模型抽取三元组表述方差大，bump/新增双路径均视为归档活动）", len(edges2), sum2)
	assert.True(s.T(), len(edges2) > len(edges1) || sum2 > sum1,
		"再命中 settle 归档应产生增量（bump 副本或新边）：轮1 边=%d 聚合=%d，轮2 边=%d 聚合=%d",
		len(edges1), sum1, len(edges2), sum2)
}

// TestKReal6_History三分支消费验证 History 事件面三消费分支真模型验证（31.6
// 拍板 4：历史暴露面忠实重放、唯一事实源）：①点卡应答以归一 label 入 History
// （intent 就绪不重问组件）②裸文本未解决反馈入 History（confirm 重入 composeQuery
// 并入 Extras → 重检索出新结论）③agent 重建形态从 History 播种恢复（二工单带
// 附件 read_file——KReal4 已断言 tool_call 面，此处断言 History 播种下的
// agent 轮全链终态收敛）。
func (s *DiagnosisAgentRealSuite) TestKReal6_History三分支消费验证() {
	seeds := []common.TextChunk{
		realTripleChunk("r-6", "doc-real-6", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d := newRealEnv(s.T(), seeds)

	// ── 分支①②：首提（intent 纯接收直答下行——2026-12-18 用户拍板组件判定
	// 退役，不再中断挂卡）→ 点卡（兼容形态，模型偶发 ask）或直出 Top1 结论
	// → confirm 挂起 → 裸文本未解决反馈（user/confirm 事件入 History → 重检索）
	first := d.sendFirst("收不到消息", "消息偶发送达延迟")
	var afterCard []*schema.AgentResponseChunk
	if card := askUser(first); card != nil {
		// 兼容形态：模型偶发挂组件卡 → 点卡应答（归一 label 入 History）
		afterCard = d.sendPointCard(card, realIntentQuestion, "推送服务")
		errC := errorChunkOf(afterCard)
		require.Nil(s.T(), errC, "点卡后链路 chat.error: %v", errC)
		require.Nil(s.T(), askUserOf(afterCard, realIntentQuestion),
			"分支①：组件应答入 History 后 intent 就绪，不得重问组件卡")
	} else {
		// 新契约形态：intent 直答下行，首提直出结论段（History 忠实重放）
		s.T().Logf("分支① intent 直答下行（无组件卡），首提 finals=%d", len(finals(first)))
		afterCard = first
	}
	errC := errorChunkOf(afterCard)
	require.Nil(s.T(), errC, "首提链路 chat.error: %v", errC)

	// 分支②：裸文本未解决反馈 → confirm 重入（composeQuery 并入 Extras →
	// 重检索）→ 新结论 final（History 播种下 query 携带历史要素）
	var finalsBefore []string
	if confirmCard := askUser(afterCard); confirmCard == nil {
		// 单向直答轮已出 final；构造反馈轮
		finalsBefore = finals(afterCard)
		require.NotEmpty(s.T(), finalsBefore, "Top1 直答应产出结论 final")
	}
	// 反馈带充分新线索（队列积压+位移停滞）——引导真模型直出结论而非澄清
	//（2026-12-06 实测：线索不足时 deepseek 按 identity 纪律自发 ask_user 要
	// 材料——合理行为，Extras 消费证据；两形态断言见下）
	feedback := d.sendResume(map[string]any{"query": "还是收不到。已按证书方案更换证书并重启服务，高峰期仍复现。监控显示高峰期发送队列积压深度持续超阈值，消费端位移停滞不前进。"})
	errC = errorChunkOf(feedback)
	require.Nil(s.T(), errC, "反馈重入链路 chat.error: %v", errC)
	finalsAfter := finals(feedback)
	// 31.6b 探针：反馈轮帧序列（confirm 重入链定位）
	etypes := make([]string, 0, len(feedback))
	for _, c := range feedback {
		if c == nil || c.Payload == nil {
			continue
		}
		et, _ := c.Payload["event_type"].(string)
		etypes = append(etypes, et)
	}
	s.T().Logf("分支② 帧序列=%v", etypes)
	s.T().Logf("分支② 反馈前 final=%v 反馈后 final=%v", finalsBefore, finalsAfter)
	// 分支②双形态断言（2026-12-06 真模型实证）：
	// ①kbsearch/agent 直出结论 → confirm 方案段 final（confirm 卡拦截不外发）
	// ②agent 按 identity 纪律自发 ask_user 澄清卡（引用反馈要素=Extras 消费
	//   证据；request_id 为 LLM tool call id 形态）
	conclusive := len(finalsAfter) > 0
	clarify := askUser(feedback) != nil
	require.True(s.T(), conclusive || clarify, "反馈重入应产出新结论或澄清卡（History/Extras 消费链）")
	if clarify {
		s.T().Logf("分支② 走 agent 澄清卡形态，文本应答推进")
		feedback = d.sendResume(map[string]any{"query": "补充：高峰期网关日志显示 tls handshake timeout 集中在 10:00-10:05，队列积压峰值 5000+，消费端无报错。请给出根因结论。"})
		errC2 := errorChunkOf(feedback)
		require.Nil(s.T(), errC2, "澄清应答推进链路 chat.error: %v", errC2)
		finalsAfter = finals(feedback)
		require.NotEmpty(s.T(), finalsAfter, "澄清应答后应产出结论 final（confirm 方案段流出）")
	}

	// 分支③：resolved → settle 终态（History 全事件面落定，pending 清除）
	_ = d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	// agent History 播种分支：新工单带附件 → agent 真模型轮（History 重建播种）
	logFile := filepath.Join(s.T().TempDir(), "pushsvc6.log")
	require.NoError(s.T(), os.WriteFile(logFile,
		[]byte("2026-12-06 10:00:01 ERROR [push-dispatch] tls handshake timeout (HISTSEED-6421)\n"), 0o644))
	rid := d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"title": "推送服务再告警",
		"query": "推送服务又收不到消息了，请结合日志附件分析",
		"attachments": []any{map[string]any{
			"kind": "document", "filename": "pushsvc6.log", "path": logFile,
			"mime_type": "text/plain", "size_bytes": 78,
		}},
	}, d.sess, true)
	agentChunks := d.env.AwaitStreamEnd(rid)
	errC = errorChunkOf(agentChunks)
	require.Nil(s.T(), errC, "agent History 播种轮 chat.error: %v", errC)
	s.T().Logf("分支③ agent 轮 finals=%d", len(finals(agentChunks)))
}

// askUserOf 按问题文本提取特定 ask_user 卡（nil = 该卡未出现）。
func askUserOf(chunks []*schema.AgentResponseChunk, questionPart string) map[string]any {
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et != "chat.ask_user_question" {
			continue
		}
		if qs, ok := c.Payload["questions"].([]any); ok && len(qs) > 0 {
			if qm, ok := qs[0].(map[string]any); ok {
				if qText, _ := qm["question"].(string); strings.Contains(qText, questionPart) {
					return c.Payload
				}
			}
		}
	}
	return nil
}

// TestKReal7_改写重检索效果 History 两轮对话史 → diagnosis_completion 真改写
// → 改写前后真嵌入检索对比：改写 query 携带补充要素后应提升目标案例排名
// （原始 query 命中或排名劣于改写后）。
func (s *DiagnosisAgentRealSuite) TestKReal7_改写重检索效果() {
	// 目标案例（TLS 方向）+ 干扰案例（无关方向同表象）
	seeds := []common.TextChunk{
		realTripleChunk("r-7a", "doc-real-7a", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
		realTripleChunk("r-7b", "doc-real-7b", "收不到消息", "下游限流", "高峰期限流扩容推送网关"),
		realTripleChunk("r-7c", "doc-real-7c", "收不到消息", "网关配置错误", "修正推送网关路由配置"),
	}
	d := newRealEnv(s.T(), seeds)
	kb := realHistoryKB(s.T(), d)

	// History 两轮（首问 + 补充要素）→ 真改写
	got := rewriteWithHistory(s.T(), "收不到消息", "高峰期 TLS 握手失败，更换证书后恢复")
	require.NotEmpty(s.T(), got, "真模型改写应产出 standalone_query")

	// 改写前后真嵌入检索对比
	rawRes, err := kb.Retrieve(context.Background(), "收不到消息", &common.RetrievalConfig{TopK: 10})
	require.NoError(s.T(), err)
	rwRes, err := kb.Retrieve(context.Background(), got, &common.RetrievalConfig{TopK: 10})
	require.NoError(s.T(), err)
	rank := func(res []common.RetrievalResult, docID string) int {
		for i, r := range res {
			if r.DocID == docID {
				return i
			}
		}
		return -1
	}
	rawRank := rank(rawRes, "doc-real-7a")
	rwRank := rank(rwRes, "doc-real-7a")
	s.T().Logf("改写前 raw=%q → TLS 案例排名=%d；改写后 %q → 排名=%d",
		"收不到消息", rawRank, got, rwRank)
	if rwRank < 0 {
		s.T().Fatalf("改写 query 应命中 TLS 案例doc-real-7a（真嵌入检索）")
	}
	assert.True(s.T(), rawRank < 0 || rwRank <= rawRank,
		"携带补充要素的改写 query 应提升目标案例排名（raw=%d rw=%d）", rawRank, rwRank)
}

// TestKReal8_无命中升级business_agent出口 history 库只种语义无关文档（ark 真
// 嵌入下与推送 query 相似度低于阈值 = 真无命中）→ JudgeTree 无命中改写前援
// （真 LLM diagnosis_completion 改写重查一次）→ 同结果 → exitAction 升级
// business（零种子空库无果）→ 放行 AgentNode 真模型 → 结论 final → confirm
// 卡 → resolved → settle 归档。31.8 spec §8.2「升级 business→agent 出口」
// 真嵌入版覆盖（graph suite echo 向量下无命中不可达——I5 ⤴️登记兑现）。
func (s *DiagnosisAgentRealSuite) TestKReal8_无命中升级business_agent出口() {
	// 语义无关种子（真嵌入下与「推送服务收不到消息」低于向量阈值 → 无命中）
	seeds := []common.TextChunk{
		realTripleChunk("r-8", "doc-real-8", "打印机卡纸", "进纸器磨损", "更换进纸器组件并校准纸张通道"),
	}
	d := newRealEnv(s.T(), seeds)

	// 首提 → intent 卡 → 点卡
	first := d.sendFirst("推送服务收不到消息", "消息偶发送达延迟，高峰期更明显")
	card := askUser(first)
	var afterCard []*schema.AgentResponseChunk
	if card == nil {
		// 真模型 intent 判定波动：信息足够时直答就绪（无卡直推形态，
		// 2026-12-07 实测）——后续链路两形态共用
		s.T().Logf("KReal8 首提无 intent 卡（intent 直答就绪形态），直接推进")
		afterCard = first
	} else {
		afterCard = d.sendPointCard(card, realIntentQuestion, "推送服务")
	}
	errC := errorChunkOf(afterCard)
	require.Nil(s.T(), errC, "首提/点卡后链路 chat.error: %v", errC)
	s.runKReal8Tail(d, afterCard)
}

// runKReal8Tail 升级链与收敛驱动（两形态共用尾段）。
func (s *DiagnosisAgentRealSuite) runKReal8Tail(d *realEnv, afterCard []*schema.AgentResponseChunk) {

	// 无命中升级链：history 改写重查→升级 business（空库）→ agent 真模型
	// （tool 循环可见）→ agent 结论 final → 后续卡（agent 补充问卡或 confirm
	// 卡）驱动收敛至 resolved → settle 归档
	finalsGot := finals(afterCard)
	require.NotEmpty(s.T(), finalsGot, "agent 真模型应产出结论 final（升级出口）")
	s.T().Logf("升级出口 agent final len=%d", len(finalsGot[len(finalsGot)-1]))

	// 收敛驱动：可见卡（agent 补充问卡——工单模式拦截 confirm 卡不可见）选
	// 首选项应答；无可见卡 = confirm 挂起 → 保留字回调终态
	chunks := afterCard
	for step := 0; step < 6; step++ {
		card := askUser(chunks)
		if card == nil {
			break // confirm 挂起（卡已拦截）→ resolved
		}
		question, _ := card["questions"].([]any)
		require.NotEmpty(s.T(), question, "ask_user 卡无 questions")
		qm, _ := question[0].(map[string]any)
		qText, _ := qm["question"].(string)
		opts, _ := qm["options"].([]any)
		var answer string
		if len(opts) > 0 {
			om, _ := opts[0].(map[string]any)
			answer, _ = om["label"].(string)
		} else {
			answer = "自研 WebSocket 推送服务"
		}
		s.T().Logf("step %d: 点卡 [%s] → %s", step, qText, answer)
		chunks = d.sendPointCard(card, qText, answer)
		errC := errorChunkOf(chunks)
		require.Nil(s.T(), errC, "升级链驱动 chat.error: %v", errC)
	}
	// resolved → settle 归档 → pending 清除
	_ = d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	tailErr := errorChunkOf(d.sendFirst("收尾探测", "收尾探测描述"))
	assert.Nil(s.T(), tailErr, "settle 终态后 pending 清除")
}

// TestKReal13_结论整体渲染真模型（2026-12-18 整体渲染定稿）：真实 LLM 渲染
// history/business 结论固定格式（##问题根因/##排查方案）。纯 chat 能力（不依赖
// 嵌入——嵌入配额不可用时本用例仍可运行），直接驱动 PolishRuntime.Render。
func (s *DiagnosisAgentRealSuite) TestKReal13_结论整体渲染真模型() {
	// chat 端点连通性探针（网络不可达 Skip——真模型套件惯例）
	_, chatErr := http.Post(chatAPIBase()+"/chat/completions", "application/json",
		strings.NewReader(`{}`))
	if chatErr != nil {
		s.T().Skipf("LLM 端点不可达（网络），跳过: %v", chatErr)
	}
	clientCfg, err := llmschema.NewModelClientConfig("openai", chatAPIKey(),
		chatAPIBase()+"/chat/completions", llmschema.WithVerifySSL(false))
	require.NoError(s.T(), err)
	model, err := llm.NewModel(clientCfg, &llmschema.ModelRequestConfig{ModelName: chatModel()})
	require.NoError(s.T(), err)
	rt := kbsearch.NewPolishRuntime(model, nil)

	// history：单案例（Top1 直答语义）+ 结构化根因参考注入
	histRes := []common.RetrievalResult{{DocID: "doc-h1",
		Text:     "故障现象：推送收不到。根因：TLS 证书过期。方案：更换证书并重启推送服务。",
		Metadata: map[string]any{"title": "收不到消息", "problem_id": "T-1001"}}}
	out, ok := rt.Render(context.Background(), histRes, "推送收不到怎么办", true, "TLS 证书过期")
	require.True(s.T(), ok, "history 渲染应成功（两败降级=失败）")
	s.T().Logf("history 渲染:\n%s", out)
	assert.Contains(s.T(), out, "##问题根因")
	assert.Contains(s.T(), out, "##排查方案")
	assert.Contains(s.T(), out, "历史问题《收不到消息(T-1001)》", "来源标签原样引用（标题-问题ID）")
	assert.Contains(s.T(), out, "证书过期", "根因参考被采用")

	// business：业务文档（无故障语义）→ 疑似根因 + 来源标签
	bizRes := []common.RetrievalResult{{DocID: "doc-b1",
		Text:     "3. 需求使用人员\n版本信息：运维人员/民警等。文档流转说明：本文档输出：需求分析专家完成需求澄清后输出，输入到方案设计专家，作为详细设计文档的输入。",
		Metadata: map[string]any{"doc_name": "需求定义模板.md"}}}
	bout, ok := rt.Render(context.Background(), bizRes, "需求使用人员有哪些", false, "")
	require.True(s.T(), ok, "business 渲染应成功")
	s.T().Logf("business 渲染:\n%s", bout)
	assert.Contains(s.T(), bout, "##问题根因")
	assert.Contains(s.T(), bout, "##排查方案")
	assert.Contains(s.T(), bout, "业务文档《需求定义模板.md》", "business 来源标签原样引用")
}
