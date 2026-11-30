package intent

import (
	"context"
	"errors"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// TestMergeVisionFindings 多图合并去重 + provenance（spec 31.3 §3 第 3 条）
func TestMergeVisionFindings(t *testing.T) {
	a := map[string]any{"error_code": "500", "error_messages": []any{"timeout"}, "stack_snippets": []any{}, "ui_state": "红色告警", "timestamps": []any{"14:00"}}
	b := map[string]any{"error_code": "500", "error_messages": []any{"timeout", "retry"}, "stack_snippets": []any{"db.getConnection"}, "ui_state": "", "timestamps": []any{}}
	mf := MergeVisionFindings([]map[string]any{a, b}, []string{"error.png", "log.png"})
	if len(mf.ErrorCodes) != 1 || mf.ErrorCodes[0] != "500" {
		t.Fatalf("错误码去重: %v", mf.ErrorCodes)
	}
	if len(mf.Messages) != 3 { // timestamps 并入 Messages（时间戳属错误消息原文域）
		t.Fatalf("消息合并: %v", mf.Messages)
	}
	if len(mf.StackSnippets) != 1 || mf.UIState != "红色告警" {
		t.Fatalf("堆栈/UI: %+v", mf)
	}
	if len(mf.Sources) != 2 {
		t.Fatalf("provenance: %v", mf.Sources)
	}
}

// TestVisionExtractDisabled vision 未装配降级：返回空 Findings 不报错（spec §3 降级条款）
func TestVisionExtractDisabled(t *testing.T) {
	ex := NewVisionExtractor(nil)
	mf, err := ex.ExtractImages(context.Background(), []diagstate.ProblemAttachment{{Kind: "image", Path: "/tmp/a.png", Filename: "a.png"}})
	if err != nil {
		t.Fatalf("降级不应报错: %v", err)
	}
	if len(mf.ErrorCodes) != 0 || len(mf.Sources) != 0 {
		t.Fatalf("降级应空结果: %+v", mf)
	}
}

// visionInvokeFn 注入式 Invoke（仿 captioner_test 的 stub client 模式，走真实 Model.Invoke 链）
type visionInvokeFn func(ctx context.Context, messages model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error)

type visionStubClient struct{ fn visionInvokeFn }

func (s *visionStubClient) Invoke(ctx context.Context, p model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return s.fn(ctx, p, opts...)
}
func (s *visionStubClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, errors.New("not implemented")
}
func (s *visionStubClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *visionStubClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *visionStubClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *visionStubClient) TranscribeAudio(_ context.Context, _ string, _ ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("not implemented")
}
func (s *visionStubClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (s *visionStubClient) SupportsKVCacheRelease() bool { return false }

// SupportsKVCacheAffinity 测试替身：不支持 KV 亲和。
func (s *visionStubClient) SupportsKVCacheAffinity() bool { return false }

// BuildKVCacheAffinityInvokeKwargs 测试替身：返回空亲和参数。
func (s *visionStubClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// newVisionTestModel 构造带 stub 的真实 Model（WithClient 注入）
func newVisionTestModel(t *testing.T, fn visionInvokeFn) *llm.Model {
	t.Helper()
	clientCfg, err := llmschema.NewModelClientConfig("openai", "test-key", "https://mock.test", llmschema.WithVerifySSL(false))
	if err != nil {
		t.Fatalf("构造客户端配置失败: %v", err)
	}
	modelCfg := llmschema.NewModelRequestConfig(llmschema.WithModelName("qwen3-vl-plus"))
	model, err := llm.NewModel(clientCfg, modelCfg, llm.WithClient(&visionStubClient{fn: fn}))
	if err != nil {
		t.Fatalf("构造 Model 失败: %v", err)
	}
	return model
}

// writeTempImage 写最小 PNG 文件供真实读取
func writeTempVisionImage(t *testing.T, name string) string {
	t.Helper()
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestVisionExtractImages_RealChain 真实 Invoke 链：断言请求含 image_url 与
// 提示词 schema 键；坏 JSON 输出经 llmjson 修复链解析（spec §3 修复链拍板）
func TestVisionExtractImages_RealChain(t *testing.T) {
	var gotPrompt, gotImageURL bool
	fn := func(_ context.Context, messages model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
		for _, m := range messages.Messages() {
			for _, part := range m.GetContent().Parts() {
				if part.Type == "text" && strings.Contains(part.Text, "error_code") {
					gotPrompt = true
				}
				if part.Type == "image_url" && part.ImageURL != nil && strings.HasPrefix(part.ImageURL.URL, "data:image/png;base64,") {
					gotImageURL = true
				}
			}
		}
		// 坏 JSON（尾逗号+截断）——llmjson.ParseLLMJSON 修复链应修复
		return llmschema.NewAssistantMessage(`废话 {"error_code": "500", "error_messages": ["timeout",]} 尾巴`), nil
	}
	ex := NewVisionExtractor(newVisionTestModel(t, fn))
	img := writeTempVisionImage(t, "error.png")
	mf, err := ex.ExtractImages(context.Background(), []diagstate.ProblemAttachment{{Kind: "image", Path: img, Filename: "error.png", MimeType: "image/png"}})
	if err != nil {
		t.Fatalf("抽取不应报错: %v", err)
	}
	if !gotPrompt || !gotImageURL {
		t.Fatalf("请求形态: prompt=%v image_url=%v", gotPrompt, gotImageURL)
	}
	if len(mf.ErrorCodes) != 1 || mf.ErrorCodes[0] != "500" || len(mf.Messages) != 1 {
		t.Fatalf("修复链抽取结果: %+v", mf)
	}
	if len(mf.Sources) != 1 || mf.Sources[0] != "error.png" {
		t.Fatalf("provenance: %v", mf.Sources)
	}
}

// TestVisionExtractImages_ParseFail 单图解析失败 Warn 跳过不中断其余图（spec §3）
func TestVisionExtractImages_ParseFail(t *testing.T) {
	calls := 0
	fn := func(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
		calls++
		return llmschema.NewAssistantMessage("完全不是 JSON"), nil
	}
	ex := NewVisionExtractor(newVisionTestModel(t, fn))
	img1 := writeTempVisionImage(t, "a.png")
	img2 := writeTempVisionImage(t, "b.png")
	mf, err := ex.ExtractImages(context.Background(), []diagstate.ProblemAttachment{
		{Kind: "image", Path: img1, Filename: "a.png", MimeType: "image/png"},
		{Kind: "image", Path: img2, Filename: "b.png", MimeType: "image/png"},
	})
	if err != nil {
		t.Fatalf("解析失败不应报错: %v", err)
	}
	if calls != 2 {
		t.Fatalf("两图都应被调用: %d", calls)
	}
	if len(mf.ErrorCodes) != 0 {
		t.Fatalf("全失败应空: %+v", mf)
	}
}

// TestVisionJSONSchema schema 五要素（错误码/消息/堆栈/界面/时间戳）
func TestVisionJSONSchema(t *testing.T) {
	for _, k := range []string{"error_code", "error_messages", "stack_snippets", "ui_state", "timestamps"} {
		if _, ok := VisionJSONSchema[k]; !ok {
			t.Fatalf("缺 schema 键: %s", k)
		}
	}
	_ = llmjson.FieldString // 引用防 unused import 漂移
}
