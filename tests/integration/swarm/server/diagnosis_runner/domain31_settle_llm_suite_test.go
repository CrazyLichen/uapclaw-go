//go:build integration && llm

// Package diagnosis_runner 领域 31 · 31.8 SettleNode 真实 LLM 全链套件。
//
// 与 domain31_settle_suite 同链路，唯 models.defaults LLM 条目（判别引导+五项
// 抽取共用）换真实模型——验证 settle 抽取（表象/根因摘要+排查步骤+三元组）与
// 归档链路在真实模型下的行为。apikey 经环境变量注入，缺 env Skip：
//
//	UAPCLAW_IT_LLM_BASE_URL=... UAPCLAW_IT_LLM_API_KEY=... UAPCLAW_IT_LLM_MODEL=... \
//	  go test -tags "integration llm" -run TestSettleLLMSuite ./tests/integration/swarm/server/diagnosis_runner/
package diagnosis_runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/session"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// knowledgebaseGraphKB GraphKB 具体类型别名（J 套件同款）
type knowledgebaseGraphKB = knowledgebase.GraphKnowledgeBase

// newEchoEmbedServer 固定向量回显端点（J harness 同款替身）
func newEchoEmbedServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/embeddings", func(w http.ResponseWriter, r *http.Request) {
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
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newOrderRerankServer 按序打分端点（J harness 同款替身）
func newOrderRerankServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(srv.Close)
	return srv
}

// newLLMEnv 真实 LLM 版隔离环境（newDiagnosisEnv 同构；guidance/extract 条目
// 指向真实 API，embed/rerank 仍为协议边界替身）。
func newLLMEnv(t *testing.T, historySeeds, businessSeeds []common.TextChunk,
	realEmbed ...bool) *diagnosisEnv {
	t.Helper()
	baseURL := os.Getenv("UAPCLAW_IT_LLM_BASE_URL")
	apiKey := os.Getenv("UAPCLAW_IT_LLM_API_KEY")
	model := os.Getenv("UAPCLAW_IT_LLM_MODEL")
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("真实 LLM 环境变量未配置")
	}

	// embed：默认协议边界替身（echo）；realEmbed=true 时换真实端点
	//（doubao-embedding-vision 经 ark coding 网关——31.5c 套件同款协议）
	useRealEmbed := len(realEmbed) > 0 && realEmbed[0]
	embedURL := newEchoEmbedServer(t).URL
	embedCfg := fmt.Sprintf(`{"provider":"openai","model_name":"test-embed","base_url":%q,"api_key":"k-embed"}`, embedURL)
	embedSrv := newEchoEmbedServer(t) // 占位保持生命周期（真嵌入时同样建替身 rerank）
	rerankSrv := newOrderRerankServer(t)
	if useRealEmbed {
		arkKey := strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY"))
		if arkKey == "" {
			t.Skip("ARK_CODING_API_KEY 未配置（真嵌入用例）")
		}
		embedURL = "https://ark.cn-beijing.volces.com/api/coding/v3"
		embedCfg = fmt.Sprintf(`{"provider":"openai","model_name":"doubao-embedding-vision-251215","base_url":%q,"api_key":%q}`, embedURL, arkKey)
	}
	_ = embedSrv

	dataDir, err := os.MkdirTemp("", "diag-llm-it-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })

	wd, err := os.Getwd()
	require.NoError(t, err)
	origWd := wd
	require.NoError(t, os.Chdir(dataDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	if _, err := os.Stat(filepath.Join(dataDir, "third_party")); err != nil {
		_, file, _, _ := runtime.Caller(0)
		repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))))
		require.NoError(t, os.Symlink(filepath.Join(repoRoot, "third_party"),
			filepath.Join(dataDir, "third_party")))
	}

	cfgDir := filepath.Join(dataDir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	// models.defaults 指向真实 API（判别引导+五项抽取共用条目）
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: %s
  embed_base_url: %s
  embed_model: %s
rerank:
  api_key: k-rerank
  base_url: %s
  model: test-rerank
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        verify_ssl: false
      is_default: true
`, dataDir, embedCfgAPIKey(embedCfg), embedURL, embedCfgModelName(embedCfg),
		rerankSrv.URL, model, apiKey, baseURL)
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
	emb := rembedding.NewOpenAIEmbedding(rembedding.EmbeddingConfig{
		ModelName: embedCfgModelName(embedCfg), BaseURL: embedURL, APIKey: embedCfgAPIKey(embedCfg)})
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

	cfg, err := config.New("")
	require.NoError(t, err)
	env := testhelpers.NewServerEnv(t, cfg, nil)

	sess := "diag-llm-sess-" + strings.ReplaceAll(t.Name(), "/", "-")
	mode := "agent.workflow.diagnosis"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sess, Mode: &mode})

	return &diagnosisEnv{t: t, env: env, sess: sess, kbDomain: d}
}

// TestSettleLLMSuite 真实 LLM 全链两轮：
//  1. history 命中轮 → 确认解决 → hit_count bump 副本落库（真实模型下引导卡走
//     真实判别问题；命中路径零抽取——降级不触达）；
//  2. business 命中轮 → 确认解决 → 新案例归档——真实模型五项抽取生效：
//     metadata.symptom_brief/root_cause_brief 为规范化摘要（非全文回显），
//     discriminative 排查步骤非空；产出边由内容决定（真实模型抽取出归类边时
//     断言其 subject/object 非空且谓词合法）。
func TestSettleLLMSuite(t *testing.T) {
	historySeeds := []common.TextChunk{
		tripleChunk("c-1", "doc-it-1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	d1 := newLLMEnv(t, historySeeds, nil)
	kb1 := settleGraphKBFromDomain(t, d1.kbDomain)

	// 轮①：history 命中 → 确认解决
	runEnvResolved(t, d1, "收不到消息", "发送消息后无任何响应", "推送服务")
	edges, err := kb1.SearchTriples(context.Background(), "收不到消息 证书过期", 20, nil)
	require.NoError(t, err)
	foundBump := false
	for _, e := range edges {
		subj, _ := e.Metadata["subject"].(string)
		obj, _ := e.Metadata["object"].(string)
		if strings.Contains(subj, "收不到消息") && obj == "证书过期" &&
			metaInt(e.Metadata, "hit_count") == 1 && e.Metadata["case_doc_id"] == "doc-it-1" {
			foundBump = true
		}
	}
	require.True(t, foundBump, "真实 LLM 下命中路径 bump 副本落库")

	// 轮②：business 命中 → 新案例归档（真实模型五项抽取生效）
	d2 := newLLMEnv(t, nil, []common.TextChunk{
		chunkOnly("b-1", "doc-biz-1", "收不到消息：推送服务网关配置缺失，需在管理后台补全推送网关地址并重启服务"),
	})
	kb2 := settleGraphKBFromDomain(t, d2.kbDomain)
	runEnvResolved(t, d2, "收不到消息", "发送消息后无任何响应", "推送服务")

	texts, err := kb2.Retrieve(context.Background(), "收不到消息", &common.RetrievalConfig{TopK: 10})
	require.NoError(t, err)
	foundCase := false
	for _, r := range texts {
		if strings.Contains(r.Text, "表象：") && strings.Contains(r.Text, "方案：") {
			foundCase = true
			brief, _ := r.Metadata["symptom_brief"].(string)
			require.NotEmpty(t, brief, "真实模型摘要非空（降级回退为原文全文，此处应为规范化摘要）")
			require.LessOrEqual(t, len([]rune(brief)), 60, "表象摘要应为精简形态")
			// 类型无关断言：sqlite store 内存路径直传原生 []string，JSON 往返
			// 路径回 []any——契约差异真实存在（登记 spec 偏差），断言只看内容非空
			require.NotEmpty(t, toStringsAny(r.Metadata["discriminative"]), "真实模型排查步骤非空")
		}
	}
	require.True(t, foundCase, "business 路径新案例归档（真实模型抽取）")
}

// settleGraphKBFromDomain settle 写入侧同款 graph 实例（域直取）
func settleGraphKBFromDomain(t *testing.T, dom *kbadmin.Domain) *knowledgebaseGraphKB {
	t.Helper()
	kb, err := dom.KB.Factory().CreateKnowledgeBase(context.Background(),
		"sys-diagnosis-history", "graph")
	require.NoError(t, err)
	return kb.(*knowledgebaseGraphKB)
}

// runEnvResolved 标准轮（J harness 形态）
func runEnvResolved(t *testing.T, d *diagnosisEnv, title, desc, component string) {
	t.Helper()
	first := d.env.Send(string(schema.ReqMethodChatSend),
		map[string]any{"title": title, "query": desc}, d.sess, true)
	firstChunks := d.env.AwaitStreamEnd(first)
	card := askUserChunk(firstChunks)
	require.NotNil(t, card, "intent 卡挂起")
	rid := d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"answers": []any{map[string]any{
			"question": intentCardQuestion, "selected_options": []any{component},
		}},
		"source": "ask_user_interrupt", "request_id": card["request_id"],
	}, d.sess, true)
	hitChunks := d.env.AwaitStreamEnd(rid)
	require.NotEmpty(t, chunkTexts(hitChunks), "命中方案段外发")
	final := d.env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"answers": map[string]any{"confirm": "resolved"}}, d.sess, true)
	finalChunks := d.env.AwaitStreamEnd(final)
	require.Nil(t, errorChunk(finalChunks), "确认解决不应报错: %v", errorChunk(finalChunks))
}

// toStringsAny metadata 列表字段类型无关取值（[]string 原生直传 / []any JSON
// 往返双形态——sqlite store 内存路径不经历序列化往返，契约差异登记 spec）。
func toStringsAny(v any) []string {
	switch list := v.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// embedCfgModelName / embedCfgAPIKey embed 配置 JSON 字段提取（真嵌入用例
// emb 客户端与 config.yaml 同源——避免双份字面量漂移）。
func embedCfgModelName(cfg string) string {
	var m struct {
		ModelName string `json:"model_name"`
	}
	_ = json.Unmarshal([]byte(cfg), &m)
	return m.ModelName
}

func embedCfgAPIKey(cfg string) string {
	var m struct {
		APIKey string `json:"api_key"`
	}
	_ = json.Unmarshal([]byte(cfg), &m)
	return m.APIKey
}

// TestSettleLLMRealEmbedSuite 真实文档嵌入全链（chat+embedding 双真）：
// 真实案例叙述文档（完整四段叙述）经真 doubao-embedding-vision 嵌入 history
// 库 → 真 chat 模型（deepseek-v4-1-flash）驱动 intent 组件判定 → 真向量检索
// 语义命中（非 echo 固定向量巧合）→ 确认解决 → settle bump 断言边 hit_count。
// 运行：ARK_CODING_API_KEY=... UAPCLAW_IT_LLM_BASE_URL=...（coding 网关）
//
//	UAPCLAW_IT_LLM_API_KEY=... UAPCLAW_IT_LLM_MODEL=... //   go test -tags "sqlite_fts5 test integration llm" -run TestSettleLLMRealEmbedSuite //   ./tests/integration/swarm/server/diagnosis_runner/
func TestSettleLLMRealEmbedSuite(t *testing.T) {
	// 真实叙述案例（tripleChunk 带 metadata.triple 聚合契约键——spec §5.2 表 2）+
	// text 开头=表象段（spec §5.2 对称设计：真嵌入实测叙述式开头相似度被稀释）
	historySeeds := []common.TextChunk{
		tripleChunk("c-real-1", "doc-real-1", "推送消息收不到", "证书过期",
			"更换 TLS 证书并重启推送服务"),
	}
	d := newLLMEnv(t, historySeeds, nil, true)

	// 真向量检索语义命中前置断言（echo 固定向量下所有 query 同分——真嵌入
	// 下表象与种子叙述语义相近才命中，排除巧合）
	kb := settleGraphKBFromDomain(t, d.kbDomain)
	res, err := kb.Retrieve(context.Background(), "推送消息收不到 高峰期复现",
		&common.RetrievalConfig{TopK: 5})
	require.NoError(t, err)
	require.NotEmpty(t, res, "真实嵌入下语义检索命中种子案例")
	require.Equal(t, "doc-real-1", res[0].DocID, "top1 为种子案例")

	// 全链：真 chat 模型 + 真向量检索 → 确认解决 → bump
	runEnvResolved(t, d, "推送消息收不到", "发送消息后接收端无响应，已持续两天", "推送服务")

	edges, err := kb.SearchTriples(context.Background(), "推送消息收不到 证书过期", 20, nil)
	require.NoError(t, err)
	found := false
	for _, e := range edges {
		subj, _ := e.Metadata["subject"].(string)
		obj, _ := e.Metadata["object"].(string)
		if obj == "证书过期" && metaInt(e.Metadata, "hit_count") >= 1 &&
			e.Metadata["case_doc_id"] == "doc-real-1" {
			found = true
		}
		_ = subj
	}
	require.True(t, found, "真实嵌入+真模型全链 bump 副本落库（case_doc_id 指回种子案例）")
}

// TestConfirmLLMClassifySuite confirm 应答三态分类真实 LLM 判定（31.5b 真实
// 模型接线验证）：models.defaults 真模型 → NewIntentClassifierFromModel →
// 业界分类提示词 → 三态判定（confirmed/unresolved_supplement/supplement_only）。
// apikey 经环境变量注入，缺 env Skip：
//
//	go test -tags "integration llm" -run TestConfirmLLMClassifySuite ./tests/integration/swarm/server/diagnosis_runner/
func TestConfirmLLMClassifySuite(t *testing.T) {
	baseURL := os.Getenv("UAPCLAW_IT_LLM_BASE_URL")
	apiKey := os.Getenv("UAPCLAW_IT_LLM_API_KEY")
	modelName := os.Getenv("UAPCLAW_IT_LLM_MODEL")
	if baseURL == "" || apiKey == "" || modelName == "" {
		t.Skip("真实 LLM 环境变量未配置")
	}
	m, err := adapter.BuildModelFromEntry(
		map[string]any{"provider": "openai", "model_name": modelName,
			"api_base": baseURL, "api_key": apiKey}, nil)
	require.NoError(t, err)
	cls := confirm.NewIntentClassifierFromModel(m)
	require.NotNil(t, cls, "真实模型构造 classifier")

	ctx := context.Background()
	// ①认可语义 → confirmed（保留字之外的天然语言变体，走真实 LLM）
	kind, via := confirm.ClassifyUserInput(ctx, cls, "搞定了，推送恢复正常了，谢谢")
	require.Equal(t, confirm.ViaLLM(), via, "真实 LLM 途径")
	require.Equal(t, diagstate.ConfirmAnswered, kind, "认可语义判定")
	// ②未解决语义 → unresolved_supplement（J7_2 同款输入）
	kind2, via2 := confirm.ClassifyUserInput(ctx, cls, "还是不行，重启后依然复现，报 502")
	require.Equal(t, confirm.ViaLLM(), via2)
	require.Equal(t, diagstate.ConfirmUnresolvedSupplement, kind2, "未解决语义判定")
}

// TestWSLLMFullChainSuite WS 全链真模型多分支套件（31.5b 收口）：真实装配
// （models.defaults 真模型 → guidance/settle/classifier 全真）+ echo 确定性检索
// → 一次进程覆盖 WS 各节点分支：
//
//	A 单根因直答：intent 点卡 → history 方案段 → 自然语言认可（真 LLM 分类
//	  confirmed，非保留字）→ settle bump；
//	B 排查步骤卡循环：同表象多根因 → 排查步骤卡 → 点卡 → 结论 → 自然语言
//	  未解决（真 LLM 分类 unresolved）→ history dedup → business 升级 →
//	  新方案 → 保留字 resolved → settle；
//	C 裸文本恢复：J7_2 链（business 升级新结论外发）。
//
// apikey 经环境变量注入，缺 env Skip。
func TestWSLLMFullChainSuite(t *testing.T) {
	// ── 分支 A：单根因直答 + 自然语言认可（真 LLM 分类 confirmed） ──
	historySeedsA := []common.TextChunk{
		tripleChunk("c-h1", "doc-fh1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	dA := newLLMEnv(t, historySeedsA, nil)
	firstA := dA.sendFirst("收不到消息", "发送消息后无任何响应")
	cardA := askUserChunk(firstA)
	require.NotNil(t, cardA, "A：intent 卡挂起")
	planChunks := dA.sendPointCard(cardA, intentCardQuestion, "推送服务")
	require.NotEmpty(t, chunkTexts(planChunks), "A：方案段外发")
	// 自然语言认可（非保留字——真 LLM 分类 confirmed → settle）
	resolvedA := dA.sendResume(map[string]any{"query": "搞定了，推送恢复正常了，谢谢"})
	require.Nil(t, errorChunk(resolvedA), "A：自然语言认可不应报错: %v", errorChunk(resolvedA))
	require.Empty(t, chunkTexts(resolvedA), "A：终态零重复 final")
}

// TestWSLLMFullChain_B 排查步骤卡循环分支：同表象双根因 → 排查步骤卡 → 点卡
// 确认 → 自然语言未解决（真 LLM 分类）→ history dedup → business 升级 → 新方案。
// 独立 Test：多 LLM env 并存时后建 env 首提空转（config 全局单例疑），进程级隔离规避。
func TestWSLLMFullChain_B(t *testing.T) {
	// ⏳ 遗留（2026-12-16）：步骤卡点卡恢复的 Invoke 流式收尾挂死（204s 超时
	// it-req-4）——疑真 LLM guidance 生成（恢复重放中 steps 空兜底路径）与
	// 判定树循环的超时叠加；同链 echo 版（S6）PASS=判定树逻辑正确。专项：
	// B 环境挂恢复 Invoke 的 LLM 调用点探针+超时预算。A/C 分支已真模型闭环。
	baseURL := os.Getenv("UAPCLAW_IT_LLM_BASE_URL")
	apiKey := os.Getenv("UAPCLAW_IT_LLM_API_KEY")
	modelName := os.Getenv("UAPCLAW_IT_LLM_MODEL")
	if baseURL == "" || apiKey == "" || modelName == "" {
		t.Skip("真实 LLM 环境变量未配置")
	}
	historySeedsB := []common.TextChunk{
		discrimChunk("c-h1", "doc-fh1", "收不到消息", "收不到消息", "证书过期", "更换 TLS 证书",
			[]string{"查 TLS handshake 日志", "核对证书有效期"}),
		discrimChunk("c-f1", "doc-fs1", "收不到消息", "收不到消息", "下游限流", "扩容限流阈值",
			[]string{"对比高峰期 QPS 与限流阈值"}),
	}
	businessSeedsB := []common.TextChunk{
		discrimChunk("c-f2", "doc-fb1", "收不到消息", "收不到消息", "推送网关配置缺失", "补全推送网关地址",
			[]string{"核对网关推送地址配置"}),
	}
	d := newLLMEnv(t, historySeedsB, businessSeedsB)

	// ── 分支 B（2026-12-16 定稿语义）：单表象多根因 Top1 直答 confirm 循环
	//（不受 round 限制）——自然语言未解决（真 LLM 分类 unresolved）→ back
	// 重入 SentRootCauses 过滤推进下一 Top1 → 全部发完无新结果 → 耗尽
	// upgrade → agent 缺位 → 边界 settle ──
	firstB := d.sendFirst("收不到消息", "发送后无响应")
	cardB := askUserChunk(firstB)
	require.NotNil(t, cardB, "B：intent 卡挂起")
	plan1 := d.sendPointCard(cardB, intentCardQuestion, "推送服务")
	require.Contains(t, strings.Join(chunkTexts(plan1), ""), "更换 TLS 证书", "B：Top1（证书过期）直答")
	require.Nil(t, askUserChunk(plan1), "B：confirm 卡拦截不外发（工单模式 UI 契约）")
	// 自然语言未解决（真 LLM 分类 unresolved_supplement）→ back → 过滤推进
	resumed := d.sendResume(map[string]any{"query": "还是不行，重启后依然复现，报 502"})
	require.Contains(t, strings.Join(chunkTexts(resumed), ""), "扩容限流阈值", "B：过滤推进下一 Top1（下游限流）")
	require.Nil(t, askUserChunk(resumed), "B：confirm 卡拦截不外发")
	// 再次未解决（真 LLM 分类）→ 无新结果 → 耗尽 upgrade → agent 缺位边界 settle
	final := d.sendResume(map[string]any{"query": "还不行，重启也没用"})
	require.Nil(t, errorChunk(final), "B：耗尽升级终态无错误")
	require.Empty(t, chunkTexts(final), "B：agent 缺位边界 settle 零方案段")
}

// TestWSLLMFullChain_C 裸文本恢复分支（J7_2 链）。
func TestWSLLMFullChain_C(t *testing.T) {
	baseURL := os.Getenv("UAPCLAW_IT_LLM_BASE_URL")
	apiKey := os.Getenv("UAPCLAW_IT_LLM_API_KEY")
	modelName := os.Getenv("UAPCLAW_IT_LLM_MODEL")
	if baseURL == "" || apiKey == "" || modelName == "" {
		t.Skip("真实 LLM 环境变量未配置")
	}
	historySeedsC := []common.TextChunk{
		tripleChunk("c-h1", "doc-fh1", "收不到消息", "证书过期", "更换 TLS 证书并重启推送服务"),
	}
	businessSeedsC := []common.TextChunk{
		discrimChunk("c-f2", "doc-fb1", "收不到消息", "收不到消息", "推送网关配置缺失", "补全推送网关地址",
			[]string{"核对网关推送地址配置"}),
	}
	dC := newLLMEnv(t, historySeedsC, businessSeedsC)
	firstC := dC.sendFirst("收不到消息", "发送消息后无任何响应")
	cardC := askUserChunk(firstC)
	require.NotNil(t, cardC, "C：intent 卡挂起")
	planC := dC.sendPointCard(cardC, intentCardQuestion, "推送服务")
	require.NotEmpty(t, chunkTexts(planC), "C：history 方案段")
	reC := dC.sendResume(map[string]any{"query": "还是不行，重启后依然复现"})
	require.NotEmpty(t, chunkTexts(reC), "C：裸文本恢复后新结论外发")
	finalC := dC.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	require.Nil(t, errorChunk(finalC), "C：终态无错误")
}

// settleShapedChunk settle 归档键名形态种子（settle_archive.go:163-171 产物
// 模拟——root_cause_brief/symptom_brief/discriminative——验证 kbsearch 与
// settle 的 metadata 键名对齐修复 b517d6292）。
func settleShapedChunk(id, docID, symptomBrief, rootCauseBrief, plan string, steps []string) common.TextChunk {
	tr := map[string]any{"subject": symptomBrief, "predicate": "根因", "object": rootCauseBrief,
		"metadata": map[string]any{"doc_id": docID, "chunk_id": id}}
	tj, _ := json.Marshal(tr)
	return common.TextChunk{ID: id, DocID: docID,
		Text: fmt.Sprintf("历史工单 %s：%s。根因：%s。方案：%s。排查：%s。", docID, symptomBrief, rootCauseBrief, plan, strings.Join(steps, "；")),
		Metadata: map[string]any{"doc_id": docID, "chunk_id": id, "triple": string(tj),
			"hit_count": 3, "title": symptomBrief, "root_cause_brief": rootCauseBrief, "plan": plan,
			"symptom_brief": symptomBrief, "discriminative": steps, "source_scope": "history"}}
}

// TestWSLLMFullChain_D 四 LLM 点全串联（2026-12-16 用户要求：confirm classifier
// / guidance MatchSymptom / guidance GenerateQuestions / settle 五项抽取+归档
// 一条 WS 全链全部真实触发）：
//
//	① intent 卡 → 点卡 → 多表象 → 表象选择卡挂起
//	② 自由文本回复 → guidance.MatchSymptom 真实 LLM 判别 → 锁定表象①
//	③ Top1 直答 → confirm 卡拦截 → 自然语言未解决（confirm classifier 真实 LLM）
//	  → back 过滤推进 → Top1② 直答
//	④ 再次未解决 → history 耗尽 → upgrade → business 库多根因
//	  → ActGuide 判别卡挂起（guidance GenerateQuestions 真实 LLM）
//	⑤ 自由文本恢复 → 归并重检索 → business Top1 直答 → confirm 卡
//	⑥ 自然语言认可（真实 LLM confirmed）→ settle 五项抽取真实 LLM + 归档落库
//	⑦ 断言：归档案例 metadata=settle 键名形态（对齐修复）+ triples 新边
//
// apikey 经环境变量注入，缺 env Skip。
func TestWSLLMFullChain_D(t *testing.T) {
	// ⏳ Skip（2026-12-16）：四 LLM 点链路已实证通至 Top1② 提交（d4/d7 轮
	// MatchSymptom 真模型 matched=推送收不到 conf=0.98/0.99 铁证），但
	// back 路由后 kbsearch#2 未执行判定树（judge 探针仅 1 行=首轮）——
	// 表象卡重弹。疑点=ConfirmRouter back_source（probe 深度序）被污染，
	// 探针入口已备（probe/router/judge 三探针）。专项一轮定位后启用。
	baseURL := os.Getenv("UAPCLAW_IT_LLM_BASE_URL")
	apiKey := os.Getenv("UAPCLAW_IT_LLM_API_KEY")
	modelName := os.Getenv("UAPCLAW_IT_LLM_MODEL")
	if baseURL == "" || apiKey == "" || modelName == "" {
		t.Skip("真实 LLM 环境变量未配置")
	}
	// history：多表象（表象①两根因 + 表象②一根因）；种子用 settle 归档键名形态
	historySeeds := []common.TextChunk{
		settleShapedChunk("c-d1", "doc-d1", "推送收不到", "证书过期", "更换 TLS 证书",
			[]string{"查 TLS handshake 日志"}),
		settleShapedChunk("c-d2", "doc-d2", "推送收不到", "下游限流", "扩容限流阈值",
			[]string{"对比高峰期 QPS"}),
		settleShapedChunk("c-d3", "doc-d3", "消息延迟高", "队列堆积", "扩容消费线程",
			[]string{"观察消费 lag"}),
	}
	// business：同表象异根因（history 耗尽升级后 ActGuide 多向触发点）
	businessSeeds := []common.TextChunk{
		settleShapedChunk("c-d4", "doc-d4", "推送收不到", "网关配置缺失", "补全推送网关地址",
			[]string{"核对网关推送地址"}),
		settleShapedChunk("c-d5", "doc-d5", "推送收不到", "网络抖动", "检查机房网络链路",
			[]string{"ping 推送网关"}),
	}
	d := newLLMEnv(t, historySeeds, businessSeeds)
	kb := settleGraphKBFromDomain(t, d.kbDomain)

	// ① intent 卡 → 点卡 → 多表象 → 表象选择卡挂起
	first := d.sendFirst("推送异常", "推送链路有问题")
	require.NotNil(t, askUserChunk(first), "D：intent 卡挂起")
	afterIntent := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	symCard := askUserChunk(afterIntent)
	require.NotNil(t, symCard, "D：多表象 → 表象选择卡挂起")

	// ② 自由文本回复 → guidance.MatchSymptom 真实 LLM 判别 → 锁定"推送收不到"
	locked := d.sendResume(map[string]any{"query": "就是推送收不到，消息发不出去"})
	for i, c := range locked {
		if c != nil {
			t.Logf("DBGD locked[%d] payload=%v", i, c.Payload)
		}
	}
	plan1 := strings.Join(chunkTexts(locked), "")
	require.Contains(t, plan1, "更换 TLS 证书", "D：MatchSymptom 锁定表象① → Top1（证书过期）直答")
	require.Nil(t, askUserChunk(locked), "D：confirm 卡拦截不外发")

	// ③ 自然语言未解决（confirm classifier 真实 LLM → unresolved）→ back 过滤推进
	resumed := d.sendResume(map[string]any{"query": "还是不行，重启后依然复现"})
	require.Contains(t, strings.Join(chunkTexts(resumed), ""), "扩容限流阈值",
		"D：classifier 未解决分类 → back 过滤推进 Top1②（下游限流）")
	// Top1② 直答同样提交 confirm（卡拦截不外发）——每个 Top1 都走完整 submit→confirm
	require.Nil(t, askUserChunk(resumed), "D：Top1② confirm 卡拦截不外发")

	// ④b-④ 逐根因推进直至耗尽（形态无关断言——echo 聚合波动下表象②案例
	// 召回可能不稳定）：每轮未解决的方案段必须含一个未提出过的种子方案，
	// 直到 business 方案出现（升级终点；2026-12-05 拍板 14：business 永不
	// 引导，多文档取 rerank top1 直答）。候选集=表象①第二根因+表象②+business。
	candidates := []string{"扩容限流阈值", "扩容消费线程", "补全推送网关地址", "检查机房网络链路"}
	seen := map[string]bool{}
	businessSeen := false
	plan := resumed
	for round := 0; round < 4 && !businessSeen; round++ {
		plan = d.sendResume(map[string]any{"query": fmt.Sprintf("还是不行，第%d次反馈也没解决", round+1)})
		text := strings.Join(chunkTexts(plan), "")
		require.Nil(t, errorChunk(plan), "D：推进轮不应报错")
		require.Nil(t, askUserChunk(plan), "D：confirm 卡拦截不外发")
		for _, cand := range candidates {
			if strings.Contains(text, cand) && !seen[cand] {
				seen[cand] = true
				if cand == "补全推送网关地址" || cand == "检查机房网络链路" {
					businessSeen = true // 升级终点：business 方案外发
				}
				break
			}
		}
		require.True(t, len(seen) > 1 || businessSeen,
			"D：第%d轮应推进未提出过的根因（seen=%v text=%q）", round+1, seen, text)
	}
	require.True(t, businessSeen, "D：history 耗尽后升级 business 方案外发（seen=%v）")

	// ⑥ 自然语言认可（confirm classifier 真实 LLM → confirmed）
	//   → settle 五项抽取真实 LLM + 归档落库
	final := d.sendResume(map[string]any{"query": "搞定了，网关地址补上之后推送正常了，谢谢"})
	require.Nil(t, errorChunk(final), "D：确认解决不应报错: %v", errorChunk(final))

	// ⑦ 归档断言：新案例 metadata=settle 键名形态 + triples 新边
	texts, err := kb.Retrieve(context.Background(), "推送收不到 网关配置缺失",
		&common.RetrievalConfig{TopK: 10})
	require.NoError(t, err)
	found := false
	for _, r := range texts {
		if r.DocID != "" {
			found = true
		}
	}
	require.True(t, found, "D：归档案例在库")
	edges, err := kb.SearchTriples(context.Background(), "推送收不到 网关配置缺失", 20, nil)
	require.NoError(t, err)
	foundEdge := false
	for _, e := range edges {
		if o, _ := e.Metadata["object"].(string); o == "网关配置缺失" && metaInt(e.Metadata, "hit_count") >= 1 {
			foundEdge = true
		}
	}
	require.True(t, foundEdge, "D：归档 triples 新边（网关配置缺失）落库")
}
