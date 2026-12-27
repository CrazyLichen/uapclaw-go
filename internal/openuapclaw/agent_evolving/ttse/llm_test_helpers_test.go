package ttse

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

type ttseFakeClient struct {
	invokeFn func(ctx context.Context, prompt string) (*llmschema.AssistantMessage, error)
}

func (m *ttseFakeClient) Invoke(ctx context.Context, messages model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	prompt := messages.Text()
	if prompt == "" {
		for _, msg := range messages.Messages() {
			if msg != nil {
				prompt += msg.GetContent().String()
			}
		}
	}
	if m.invokeFn != nil {
		return m.invokeFn(ctx, prompt)
	}
	return nil, errors.New("mock invoke not configured")
}
func (m *ttseFakeClient) Stream(context.Context, model_clients.MessagesParam, ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseFakeClient) GenerateImage(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseFakeClient) GenerateSpeech(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseFakeClient) GenerateVideo(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseFakeClient) TranscribeAudio(context.Context, string, ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("not implemented")
}
func (m *ttseFakeClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (m *ttseFakeClient) SupportsKVCacheRelease() bool  { return false }
func (m *ttseFakeClient) SupportsKVCacheAffinity() bool { return false }
func (m *ttseFakeClient) BuildKVCacheAffinityInvokeKwargs(any, string, string, int) map[string]any {
	return map[string]any{}
}

func newTTSEFakeModel(t *testing.T, fn func(ctx context.Context, prompt string) (*llmschema.AssistantMessage, error)) *llm.Model {
	t.Helper()
	client := &ttseFakeClient{invokeFn: fn}
	provider := fmt.Sprintf("mock_ttse_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(provider, "llm", func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
		return client, nil
	})
	model, err := llm.NewModel(&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "test-model"})
	if err != nil {
		t.Fatalf("create fake model: %v", err)
	}
	return model
}

func newTTSEConstModel(t *testing.T, response string) *llm.Model {
	t.Helper()
	return newTTSEFakeModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage(response), nil
	})
}
