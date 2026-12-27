package offlinememory

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// fakeLLMResponse 一条脚本化模型响应。
type fakeLLMResponse struct {
	content string
	err     error
}

// fakeModelClient 测试用 BaseModelClient，只实现 Invoke（其余方法由嵌入接口兜底）。
type fakeModelClient struct {
	model_clients.BaseModelClient

	mu      sync.Mutex
	script  []fakeLLMResponse
	calls   []model_clients.MessagesParam
	callIdx int
}

// Invoke 依次消费脚本响应，并记录传入消息。
func (f *fakeModelClient) Invoke(
	_ context.Context, messages model_clients.MessagesParam, _ ...model_clients.InvokeOption,
) (*llmschema.AssistantMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, messages)
	idx := f.callIdx
	f.callIdx++
	if idx >= len(f.script) {
		// 脚本耗尽返回无效 JSON，避免无意成功
		return llmschema.NewAssistantMessage("not json"), nil
	}
	resp := f.script[idx]
	if resp.err != nil {
		return nil, resp.err
	}
	return llmschema.NewAssistantMessage(resp.content), nil
}

// callCount 返回 Invoke 调用次数。
func (f *fakeModelClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// callMessages 返回第 idx 次调用消息文本列表。
func (f *fakeModelClient) callTexts(t *testing.T, idx int) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Less(t, idx, len(f.calls))
	texts := []string{}
	for _, msg := range f.calls[idx].Messages() {
		texts = append(texts, msg.GetContent().Text())
	}
	return texts
}

// newFakeModel 构造注入 fakeModelClient 的 *llm.Model。
func newFakeModel(t *testing.T, responses ...fakeLLMResponse) (*llm.Model, *fakeModelClient) {
	t.Helper()
	client := &fakeModelClient{script: responses}
	model, err := llm.NewModel(
		&llmschema.ModelClientConfig{
			ClientProvider: "OpenAI",
			ClientID:       "offline-memory-mock",
			APIKey:         "mock-key",
			APIBase:        "http://127.0.0.1:1",
			VerifySSL:      false,
		},
		&llmschema.ModelRequestConfig{ModelName: "mock-model"},
		llm.WithClient(client),
	)
	require.NoError(t, err)
	return model, client
}

// textResp 构造文本响应快捷函数。
func textResp(content string) fakeLLMResponse {
	return fakeLLMResponse{content: content}
}
