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
func (s *stubEnhanceClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, errors.New("not implemented")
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
	job := &ParseJob{TaskID: "t1", DocID: "d1", KBID: "k1", KBType: "document",
		Config: cfg, docName: "doc.txt", chunks: chunks}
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
	env, job, ids := newEnhanceJob(t, ParseKBConfig(""), 2)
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
	env, job, ids := newEnhanceJob(t, ParseKBConfig(""), 2)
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

	env, job, ids := newEnhanceJob(t, ParseKBConfig(""), 2)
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

	cfg := ParseKBConfig(`{"enhance":{"enabled":false}}`)
	env, job, _ := newEnhanceJob(t, cfg, 1)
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
