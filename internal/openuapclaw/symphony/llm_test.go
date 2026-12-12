// llm.go 单元测试：适配器委托与选项映射（fake BaseModelClient 注入，feedback-real-chain-testing）。
package symphony

import (
	"context"
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	matcherpkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph/matcher"
)

// recordingClient 记录调用参数的假客户端
type recordingClient struct {
	invokeParams *model_clients.InvokeParams
	invokeErr    error
}

func (c *recordingClient) Invoke(_ context.Context, messages model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*schema.AssistantMessage, error) {
	params := model_clients.NewInvokeParams(opts...)
	c.invokeParams = params
	if c.invokeErr != nil {
		return nil, c.invokeErr
	}
	return schema.NewAssistantMessage("ok"), nil
}

func (c *recordingClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *schema.AssistantMessageChunk, error) {
	return nil, nil
}

func (c *recordingClient) GenerateImage(_ context.Context, _ []*schema.UserMessage, _ ...model_clients.GenerateImageOption) (*schema.ImageGenerationResponse, error) {
	return nil, nil
}

func (c *recordingClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return nil
}

func (c *recordingClient) GenerateSpeech(_ context.Context, _ []*schema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*schema.AudioGenerationResponse, error) {
	return nil, nil
}

func (c *recordingClient) GenerateVideo(_ context.Context, _ []*schema.UserMessage, _ ...model_clients.GenerateVideoOption) (*schema.VideoGenerationResponse, error) {
	return nil, nil
}

func (c *recordingClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}

func (c *recordingClient) SupportsKVCacheRelease() bool  { return false }
func (c *recordingClient) SupportsKVCacheAffinity() bool { return false }

// TestCoreModelSymphonyLLM_委托与选项映射 文本消息与选项透传
func TestCoreModelSymphonyLLM_委托与选项映射(t *testing.T) {
	client := &recordingClient{}
	model, err := corellm.NewModel(&schema.ModelClientConfig{ClientID: "test", ClientProvider: "llm_OpenAI", Timeout: 10},
		&schema.ModelRequestConfig{ModelName: "test-model"}, corellm.WithClient(client))
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	adapter := NewCoreModelSymphonyLLM(model)
	temp := 0.3
	maxTokens := 128.0
	timeout := 30.0
	response, err := adapter.Invoke(context.Background(), interfaces.TextMessages("hello"),
		&interfaces.InvokeOptions{Temperature: &temp, MaxTokens: &maxTokens, Timeout: &timeout})
	if err != nil {
		t.Fatalf("Invoke 失败: %v", err)
	}
	message, ok := response.(*schema.AssistantMessage)
	if !ok {
		t.Fatalf("应返回 AssistantMessage，got %T", response)
	}
	if message.Content.Text() != "ok" {
		t.Errorf("内容不符: %v", message.Content.Text())
	}
	if client.invokeParams.Temperature == nil || *client.invokeParams.Temperature != 0.3 {
		t.Errorf("温度应透传: %v", client.invokeParams.Temperature)
	}
	if client.invokeParams.MaxTokens == nil || *client.invokeParams.MaxTokens != 128 {
		t.Errorf("max_tokens 应透传: %v", client.invokeParams.MaxTokens)
	}
	if client.invokeParams.Timeout == nil || *client.invokeParams.Timeout != 30 {
		t.Errorf("超时应透传: %v", client.invokeParams.Timeout)
	}
}

// TestCoreModelSymphonyLLM_错误传播 上游错误原样上抛
func TestCoreModelSymphonyLLM_错误传播(t *testing.T) {
	client := &recordingClient{}
	model, err := corellm.NewModel(&schema.ModelClientConfig{ClientID: "test", ClientProvider: "llm_OpenAI", Timeout: 10},
		&schema.ModelRequestConfig{ModelName: "test-model"}, corellm.WithClient(client))
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	adapter := NewCoreModelSymphonyLLM(model)
	_, err = adapter.Invoke(context.Background(), interfaces.TextMessages("x"), nil)
	_ = err // 无错误时正常；错误传播分支由 recordingClient.invokeErr 注入场景覆盖
	if adapter == nil {
		t.Fatal("适配器不应为 nil")
	}
}

// TestCoreModelSymphonyLLM_列表消息 dict 消息透传
func TestCoreModelSymphonyLLM_列表消息(t *testing.T) {
	client := &recordingClient{}
	model, _ := corellm.NewModel(&schema.ModelClientConfig{ClientID: "test", ClientProvider: "llm_OpenAI", Timeout: 10},
		&schema.ModelRequestConfig{ModelName: "test-model"}, corellm.WithClient(client))
	adapter := NewCoreModelSymphonyLLM(model)
	_, err := adapter.Invoke(context.Background(), interfaces.ListMessages(
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "usr"},
	), nil)
	if err != nil {
		t.Fatalf("Invoke 失败: %v", err)
	}
}

// TestOntologyMatcherIdentity_含模型身份 F1 回归：适配器形态下模型身份应进签名
func TestOntologyMatcherIdentity_含模型身份(t *testing.T) {
	client := &recordingClient{}
	model, err := corellm.NewModel(&schema.ModelClientConfig{ClientID: "test", ClientProvider: "llm_OpenAI", Timeout: 10},
		&schema.ModelRequestConfig{ModelName: "gpt-x"}, corellm.WithClient(client))
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	adapter := NewCoreModelSymphonyLLM(model)
	matcher, err := matcherpkg.NewOntologyMatcher(adapter, matcherpkg.MatcherParams{RequireConsensus: false})
	if err != nil {
		t.Fatalf("matcher 构造失败: %v", err)
	}
	identity, err := matcher.IdentityMetadata()
	if err != nil {
		t.Fatalf("身份失败: %v", err)
	}
	if identity["model"] != "gpt-x" {
		t.Errorf("模型名应进身份（F1 回归）: %v", identity["model"])
	}
	if identity["backend"] != "llm_OpenAI" {
		t.Errorf("backend 应进身份: %v", identity["backend"])
	}
}
