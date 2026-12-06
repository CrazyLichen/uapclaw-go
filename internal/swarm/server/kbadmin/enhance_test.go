package kbadmin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rembeddingpkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
)

// ──────────────────────────── 测试助手 ────────────────────────────

// stubEnhanceClient 30.4 单测 LLM 边界替身（WithClient 注入，走真实 Invoke 链；
// captioner_test 同款接口形状）。invokeFn 由用例注入。
type stubEnhanceClient struct {
	invokeFn func(prompt string) (string, error)
}

func (s *stubEnhanceClient) Invoke(_ context.Context, p model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	if s.invokeFn == nil {
		return llmschema.NewAssistantMessage(""), nil
	}
	msgs := p.Messages()
	prompt := ""
	if len(msgs) > 0 {
		prompt = msgs[0].GetContent().Text()
	}
	out, err := s.invokeFn(prompt)
	if err != nil {
		return nil, err
	}
	return llmschema.NewAssistantMessage(out), nil
}

// Stream 流式桩：invokeFn 文本按 rune 分片逐块下发（kb.search.stream 答案流
// 消费面替身；文本为空则直发 EOF）
func (s *stubEnhanceClient) Stream(_ context.Context, p model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	out := make(chan *llmschema.AssistantMessageChunk)
	text := ""
	if s.invokeFn != nil {
		msgs := p.Messages()
		if len(msgs) > 0 {
			if outText, err := s.invokeFn(msgs[0].GetContent().Text()); err == nil {
				text = outText
			}
		}
	}
	go func() {
		defer close(out)
		for _, r := range text {
			out <- llmschema.NewAssistantMessageChunk(string(r))
		}
	}()
	return out, nil
}
func (s *stubEnhanceClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *stubEnhanceClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *stubEnhanceClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *stubEnhanceClient) TranscribeAudio(_ context.Context, _ string, _ ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *stubEnhanceClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (s *stubEnhanceClient) SupportsKVCacheRelease() bool  { return false }
func (s *stubEnhanceClient) SupportsKVCacheAffinity() bool { return false }
func (s *stubEnhanceClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// newEnhanceJob 落库真实 Store：kb/doc/N chunk 行，构造 ParseJob
func newEnhanceJob(t *testing.T, cfg KBConfig, chunkCount int) (*pipelineEnv, *ParseJob, []string) {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().Unix()
	if err := st.KB().Create(&KBInfo{ID: "k1", Name: "kb", Type: "document",
		CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("create kb: %v", err)
	}
	if err := st.Doc().Create(&KBDoc{ID: "d1", KBID: "k1", FileName: "doc.txt",
		ParseStatus: "processing", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("create doc: %v", err)
	}
	ids := make([]string, 0, chunkCount)
	for i := 0; i < chunkCount; i++ {
		id := fmt.Sprintf("c%d", i)
		ids = append(ids, id)
		if err := st.Chunk().CreateMeta(&KBChunkMeta{ID: id, DocID: "d1", KBID: "k1",
			ChunkType: "text", Enabled: true, Revision: 1}); err != nil {
			t.Fatalf("create chunk meta: %v", err)
		}
	}
	chunks := make([]common.TextChunk, 0, chunkCount)
	for i, id := range ids {
		chunks = append(chunks, common.TextChunk{ID: id, Text: fmt.Sprintf("chunk %d 正文", i), DocID: "d1"})
	}
	// 31.5m：enhance 运行时配置由 job.Enhance 承载（KB 级摘除，测试默认开启问句生成）
	job := &ParseJob{TaskID: "t1", DocID: "d1", KBID: "k1", KBType: "document",
		Config: cfg, Enhance: EnhanceConfig{Enabled: true, QuestionCount: defaultQuestionCount},
		docName: "doc.txt", chunks: chunks}
	return &pipelineEnv{store: st}, job, ids
}

// mustDoc 读回 kb_doc（失败即 Fatal）
func mustDoc(t *testing.T, env *pipelineEnv, id string) *KBDoc {
	t.Helper()
	doc, err := env.store.Doc().Get(id)
	if err != nil {
		t.Fatalf("read doc: %v", err)
	}
	return doc
}

// mustChunkMeta 读回 chunk meta
func mustChunkMeta(t *testing.T, env *pipelineEnv, id string) *KBChunkMeta {
	t.Helper()
	m, err := env.store.Chunk().GetMeta(id)
	if err != nil {
		t.Fatalf("read chunk meta: %v", err)
	}
	return m
}

// injectClient 把 stub 客户端装进 env（runEnhance 走 resolveEnhanceLLM 会读
// GetDefaultModels——为单测确定性，这里旁路装配直接以同款子项函数驱动；
// 全链装配行为由 Task7 worker 测试与集成测试覆盖）
// 简化：直接测 runEnhance 需要注入 LLM——本文件改测子项函数 + runEnhance
// 以包装 resolveEnhanceLLM 的钩子驱动。

// ──────────────────────────── 子项函数测试 ────────────────────────────

func newTestModel(t *testing.T, fn func(prompt string) (string, error)) *llm.Model {
	t.Helper()
	clientCfg, err := llmschema.NewModelClientConfig("openai", "test-key", "https://mock.test", llmschema.WithVerifySSL(false))
	if err != nil {
		t.Fatalf("构造客户端配置失败: %v", err)
	}
	modelCfg := llmschema.NewModelRequestConfig(llmschema.WithModelName("test-model"))
	model, err := llm.NewModel(clientCfg, modelCfg, llm.WithClient(&stubEnhanceClient{invokeFn: fn}))
	if err != nil {
		t.Fatalf("构造 Model 失败: %v", err)
	}
	return model
}

// TestEnhanceSummaryAndTags_成功 30.4：WK 画像 JSON → summary+TagsJSON
func TestEnhanceSummaryAndTags_成功(t *testing.T) {
	env, job, _ := newEnhanceJob(t, ParseKBConfig(""), 2)
	client := newTestModel(t, func(string) (string, error) {
		return `{"summary":"文档摘要","topics":["标签A","标签B"]}`, nil
	})
	s, tg, err := enhanceSummaryAndTags(context.Background(), client, job)
	if err != nil || s != "文档摘要" {
		t.Fatalf("summary 解析失败: %q %v", s, err)
	}
	if tg != `["标签A","标签B"]` {
		t.Fatalf("tags JSON 不符: %s", tg)
	}
	_ = env
}

// TestEnhanceSummaryAndTags_坏JSON 30.4：非 JSON 返回 → error（外层降级）
func TestEnhanceSummaryAndTags_坏JSON(t *testing.T) {
	_, job, _ := newEnhanceJob(t, ParseKBConfig(""), 1)
	client := newTestModel(t, func(string) (string, error) {
		return "这不是 JSON", nil
	})
	if _, _, err := enhanceSummaryAndTags(context.Background(), client, job); err == nil {
		t.Fatalf("坏 JSON 应返回 error")
	}
}

// TestEnhanceQuestions_成功逐chunk落库 30.4
func TestEnhanceQuestions_成功逐chunk落库(t *testing.T) {
	env, job, ids := newEnhanceRealEnv(t, "")
	client := newTestModel(t, func(string) (string, error) {
		return "问题一\n问题二\n问题三\n", nil
	})
	if state := enhanceQuestions(context.Background(), client, job, env); state != enhanceStateSucceeded {
		t.Fatalf("state 应 succeeded, got %s", state)
	}
	for _, id := range ids {
		m := mustChunkMeta(t, env, id)
		if !strings.Contains(m.QuestionsJSON, "问题一") {
			t.Fatalf("chunk %s 问题未落库: %s", id, m.QuestionsJSON)
		}
	}
}

// TestEnhanceQuestions_单chunk失败其余照常 30.4：部分成功语义
func TestEnhanceQuestions_单chunk失败其余照常(t *testing.T) {
	env, job, ids := newEnhanceRealEnv(t, "")
	calls := 0
	client := newTestModel(t, func(string) (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("llm boom")
		}
		return "问题一\n问题二\n问题三", nil
	})
	if state := enhanceQuestions(context.Background(), client, job, env); state != enhanceStateFailed {
		t.Fatalf("任一 chunk 失败应 questions_state=failed, got %s", state)
	}
	// 失败 chunk 落空数组
	if got := mustChunkMeta(t, env, ids[0]).QuestionsJSON; got != "[]" {
		t.Fatalf("失败 chunk 问题应空数组, got %s", got)
	}
	// 成功 chunk 照常落库
	if got := mustChunkMeta(t, env, ids[1]).QuestionsJSON; !strings.Contains(got, "问题一") {
		t.Fatalf("成功 chunk 问题应照常落库: %s", got)
	}
}

// TestSplitQuestionLines_去序号钳条数 30.4
func TestSplitQuestionLines_去序号钳条数(t *testing.T) {
	got := splitQuestionLines("1. 问题一\n2、问题二\n3: 问题三\n问题四\n问题五\n问题六", 3)
	if len(got) != 3 || got[0] != "问题一" || got[1] != "问题二" || got[2] != "问题三" {
		t.Fatalf("序号剥离/钳制不符: %v", got)
	}
}

// TestFallbackSummary_首chunk截断 30.4：降级兜底 first_chunk/empty 两分支
func TestFallbackSummary_首chunk截断(t *testing.T) {
	long := strings.Repeat("长", enhanceSummaryTruncate+10)
	job := &ParseJob{chunks: []common.TextChunk{{ID: "c0", Text: long}}}
	got := fallbackSummary(job)
	if len(got) != enhanceSummaryTruncate {
		t.Fatalf("降级摘要应截断 512, got %d", len(got))
	}
	empty := fallbackSummary(&ParseJob{})
	if empty != "" {
		t.Fatalf("无 chunk 降级应为空串(fallback=empty)")
	}
}

// ──────────────────────────── runEnhance 编排测试 ────────────────────────────

// TestRunEnhance_全成功 30.4（经编排钩子注入 stub LLM）
func TestRunEnhance_全成功(t *testing.T) {
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(prompt string) (string, error) {
			if strings.Contains(prompt, "question generation assistant") {
				return "问题一\n问题二\n问题三", nil
			}
			return `{"summary":"文档摘要","topics":["标签A","标签B"]}`, nil
		}), "alias"
	}
	defer func() { enhanceLLMHook = old }()

	env, job, ids := newEnhanceRealEnv(t, "")
	runEnhance(context.Background(), job, env)

	doc := mustDoc(t, env, job.DocID)
	if doc.SummaryState != "succeeded" || doc.Summary != "文档摘要" {
		t.Fatalf("summary 未落库: %+v", doc)
	}
	if doc.TagsState != "succeeded" {
		t.Fatalf("tags_state 应 succeeded")
	}
	if !strings.Contains(doc.TagsJSON, "标签A") {
		t.Fatalf("topics 未落 TagsJSON: %s", doc.TagsJSON)
	}
	if doc.QuestionsState != "succeeded" {
		t.Fatalf("questions_state 应 succeeded")
	}
	for _, id := range ids {
		m := mustChunkMeta(t, env, id)
		if !strings.Contains(m.QuestionsJSON, "问题一") {
			t.Fatalf("chunk %s 问题未落库", id)
		}
	}
}

// TestRunEnhance_摘要失败降级 30.4：LLM 全失败 → 三 failed + 降级摘要
func TestRunEnhance_摘要失败降级(t *testing.T) {
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) {
			return "", errors.New("llm down")
		}), "none"
	}
	defer func() { enhanceLLMHook = old }()

	env, job, ids := newEnhanceJob(t, ParseKBConfig(""), 1)
	runEnhance(context.Background(), job, env)
	doc := mustDoc(t, env, job.DocID)
	if doc.SummaryState != "failed" || doc.TagsState != "failed" || doc.QuestionsState != "failed" {
		t.Fatalf("三状态应 failed: %s/%s/%s", doc.SummaryState, doc.TagsState, doc.QuestionsState)
	}
	if doc.Summary == "" {
		t.Fatalf("降级摘要应落首 chunk 截断（fallback=first_chunk）")
	}
	if doc.TagsJSON != "[]" {
		t.Fatalf("降级标签应空数组: %s", doc.TagsJSON)
	}
	if got := mustChunkMeta(t, env, ids[0]).QuestionsJSON; got != "[]" {
		t.Fatalf("失败 chunk 问题应空数组")
	}
}

// TestRunEnhance_开关关闭跳过questions 30.4：enabled=false → questions 维持 none
func TestRunEnhance_开关关闭跳过questions(t *testing.T) {
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, func(string) (string, error) {
			return `{"summary":"s","topics":["t"]}`, nil
		}), "alias"
	}
	defer func() { enhanceLLMHook = old }()

	// 31.5m：开关在 job.Enhance（KB 级摘除）——helper 默认开，此处显式关闭
	env, job, _ := newEnhanceJob(t, ParseKBConfig(``), 1)
	job.Enhance.Enabled = false
	runEnhance(context.Background(), job, env)
	doc := mustDoc(t, env, job.DocID)
	if doc.QuestionsState != "none" {
		t.Fatalf("开关关闭 questions_state 应维持 none, got %s", doc.QuestionsState)
	}
	if doc.SummaryState != "succeeded" {
		t.Fatalf("摘要子项应照常成功")
	}
}

// TestRunEnhance_LLM未装配三子项failed 30.4：装配返回 nil → 三 failed
func TestRunEnhance_LLM未装配三子项failed(t *testing.T) {
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "none" }
	defer func() { enhanceLLMHook = old }()

	env, job, _ := newEnhanceJob(t, ParseKBConfig(""), 1)
	runEnhance(context.Background(), job, env)
	doc := mustDoc(t, env, job.DocID)
	if doc.SummaryState != "failed" || doc.TagsState != "failed" || doc.QuestionsState != "failed" {
		t.Fatalf("LLM 未装配三状态应 failed: %s/%s/%s", doc.SummaryState, doc.TagsState, doc.QuestionsState)
	}
}

// ──────────────────────────── Task6 真链测试 ────────────────────────────

// newEnhanceRealEnv sqlite provider 真链环境：真实 SQLite 台账 + 真向量库
// （FTS5+vec）+ httptest embedding 端点（网络边界替身，worker_test 同款）
func newEnhanceRealEnv(t *testing.T, enhanceCfg string) (*pipelineEnv, *ParseJob, []string) {
	t.Helper()
	embedURL := newFixedEmbeddingServer(t)
	configJSON := `{"store":{"provider":"chroma"},"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}` + enhanceCfg
	st, err := OpenStore(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().Unix()
	if err := st.KB().Create(&KBInfo{ID: "k1", Name: "kb", Type: "document",
		ConfigJSON: configJSON, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("create kb: %v", err)
	}
	if err := st.Doc().Create(&KBDoc{ID: "d1", KBID: "k1", FileName: "doc.txt",
		ParseStatus: "processing", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("create doc: %v", err)
	}
	ids := []string{"c0", "c1"}
	for _, id := range ids {
		if err := st.Chunk().CreateMeta(&KBChunkMeta{ID: id, DocID: "d1", KBID: "k1",
			ChunkType: "text", Enabled: true, Revision: 1}); err != nil {
			t.Fatalf("create chunk meta: %v", err)
		}
	}
	factory := NewRetrievalKBFactory(t.TempDir())
	if err := factory.CreateCollection(context.Background(), "k1", configJSON); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	cfg := ParseKBConfig(configJSON)
	embedModel := rembeddingpkg.NewOpenAIEmbedding(rembeddingpkg.EmbeddingConfig{
		ModelName: cfg.Embedding.ModelName, BaseURL: cfg.Embedding.BaseURL, APIKey: cfg.Embedding.APIKey})
	chunks := []common.TextChunk{
		{ID: "c0", Text: "chunk0 正文", DocID: "d1"},
		{ID: "c1", Text: "chunk1 正文", DocID: "d1"},
	}
	// 31.5m：enhance 运行时配置由 job.Enhance 承载（KB 级摘除，测试默认开启问句生成）
	job := &ParseJob{TaskID: "t1", DocID: "d1", KBID: "k1", KBType: "document",
		Config: cfg, Enhance: EnhanceConfig{Enabled: true, QuestionCount: defaultQuestionCount},
		docName: "doc.txt", chunks: chunks}
	return &pipelineEnv{store: st, kbFactory: factory, embedModel: embedModel}, job, ids
}

// countQuestionVectors 真链统计问题条目数（Bleve 稀疏半边——本地 chroma
// 向量查询受 EF 限制返回空，仓内已知：CI 以 query_texts 变通）。
// 问题条目 ID 形如 c0-gq1，按 -gq 后缀识别。
func countQuestionVectors(t *testing.T, env *pipelineEnv, queryText string) int {
	t.Helper()
	sto := env.kbFactory.stores["k1"]
	if sto == nil {
		t.Fatalf("collection 未登记")
	}
	res, err := sto.SparseSearch(context.Background(), queryText, 100, nil)
	if err != nil {
		t.Fatalf("sparse search: %v", err)
	}
	n := 0
	for _, r := range res {
		if strings.Contains(r.ID, "-gq") {
			n++
		}
	}
	return n
}

// TestQuestionEntry_元数据 30.4：条目 ID/kind/chunk_id 纯函数断言（chroma
// 侧 metadata 读受 EF 限制，仓内已知；真链写入见下一用例）
func TestQuestionEntry_元数据(t *testing.T) {
	job := &ParseJob{DocID: "d1", KBID: "k1"}
	qc := questionEntry(job, "c0", "钱多久到账？", 1)
	if qc.ID != "c0-gq1" {
		t.Fatalf("条目 ID 应 chunkID-gq1, got %s", qc.ID)
	}
	if qc.DocID != "d1" || qc.Text != "钱多久到账？" {
		t.Fatalf("DocID/Text 不符: %+v", qc)
	}
	if qc.Metadata["kind"] != "generated_question" || qc.Metadata["chunk_id"] != "c0" ||
		qc.Metadata["doc_id"] != "d1" || qc.Metadata["kb_id"] != "k1" {
		t.Fatalf("metadata 不符: %+v", qc.Metadata)
	}
}

// TestBuildQuestionIndex_真链写入 30.4：真实 BuildIndex 后稀疏半边可查
func TestBuildQuestionIndex_真链写入(t *testing.T) {
	env, job, ids := newEnhanceRealEnv(t, "")
	if err := buildQuestionIndex(context.Background(), env, job, ids[0], "钱多久到账？", 1); err != nil {
		t.Fatalf("build question index: %v", err)
	}
	if n := countQuestionVectors(t, env, "到账"); n != 1 {
		t.Fatalf("应有 1 条问题向量, got %d", n)
	}
}

// TestCleanupGeneratedQuestions_重置JSON 30.4：DAO 半边重置（向量半边由
// reparse embedStep DeleteIndex(docID) 双删——Task7 reparse 用例覆盖）
func TestCleanupGeneratedQuestions_重置JSON(t *testing.T) {
	env, job, ids := newEnhanceRealEnv(t, "")
	for _, id := range ids {
		m, _ := env.store.Chunk().GetMeta(id)
		m.QuestionsJSON = `["旧问题"]`
		_ = env.store.Chunk().UpdateMeta(m)
	}
	cleanupGeneratedQuestions(env, job)
	for _, id := range ids {
		if got := mustChunkMeta(t, env, id).QuestionsJSON; got != "[]" {
			t.Fatalf("chunk %s QuestionsJSON 应重置, got %s", id, got)
		}
	}
}

// TestEnhanceQuestions_真链建向量 30.4：enhanceQuestions 成功路径逐条建向量条目
func TestEnhanceQuestions_真链建向量(t *testing.T) {
	env, job, _ := newEnhanceRealEnv(t, "")
	client := newTestModel(t, func(string) (string, error) {
		return "问题一\n问题二", nil
	})
	if state := enhanceQuestions(context.Background(), client, job, env); state != enhanceStateSucceeded {
		t.Fatalf("state 应 succeeded, got %s", state)
	}
	if n := countQuestionVectors(t, env, "问题"); n != 4 { // 2 chunk × 2 问
		t.Fatalf("问题向量应 2 条, got %d", n)
	}
}
