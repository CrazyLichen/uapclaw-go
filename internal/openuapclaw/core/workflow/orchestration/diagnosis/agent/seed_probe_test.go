package agent

// 播种探针（KReal4 真模型缺陷诊断沉淀为回归用例）：
// CreateNewContextEngine 播种 History 与首条 query（BuildUserPrompt 产物形态）
// 是否都出现在 Stream 首轮模型消息里。2026-12-05 实证缺陷：react 取用键
// "default_context_id" vs 播种键 "default_context_id" 不一致 → 播种静默失效
// （deep_agent.go 已修，本用例钉住哨兵）。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
)

// ──────────────────────────── 结构体 ────────────────────────────

// echoClient 内容感知假模型：检查模型消息里是否包含播种/首条/附件三个标记。
type echoClient struct {
	// seen 探针结果（Invoke 时刻快照）
	seen map[string]bool
	// msgCount 消息条数
	msgCount int
}

func (c *echoClient) Invoke(_ context.Context, mp model_clients.MessagesParam,
	_ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	c.seen = map[string]bool{"seed": false, "query": false, "doc": false}
	for _, m := range mp.Messages() {
		text := m.GetContent().Text()
		c.msgCount++
		if strings.Contains(text, "SEEDMARK-首问：推送服务异常") {
			c.seen["seed"] = true
		}
		if strings.Contains(text, "QUERYMARK-诊断指引") {
			c.seen["query"] = true
		}
		if strings.Contains(text, "diag-attach-pushsvc.log") {
			c.seen["doc"] = true
		}
	}
	fmt.Fprintln(os.Stderr, "ECHODBG msgs:")
	for i, m := range mp.Messages() {
		fmt.Fprintf(os.Stderr, "ECHODBG [%d] %.80s\n", i, m.GetContent().Text())
	}
	return &llmschema.AssistantMessage{DefaultMessage: llmschema.DefaultMessage{
		Content: llmschema.NewTextContent(fmt.Sprintf("ECHO(seed=%v,query=%v,doc=%v)",
			c.seen["seed"], c.seen["query"], c.seen["doc"]))}}, nil
}

func (c *echoClient) Stream(_ context.Context, mp model_clients.MessagesParam,
	_ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	msg, err := c.Invoke(context.Background(), mp)
	if err != nil {
		return nil, err
	}
	ch := make(chan *llmschema.AssistantMessageChunk, 1)
	ch <- llmschema.NewAssistantMessageChunk(msg.Content.Text())
	close(ch)
	return ch, nil
}

func (c *echoClient) GenerateImage(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *echoClient) GenerateSpeech(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *echoClient) GenerateVideo(context.Context, []*llmschema.UserMessage, ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *echoClient) TranscribeAudio(context.Context, string, ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("不支持")
}
func (c *echoClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (c *echoClient) SupportsKVCacheRelease() bool  { return false }
func (c *echoClient) SupportsKVCacheAffinity() bool { return false }
func (c *echoClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestAgentNode_上下文播种与首条消息 钉住三要素齐达模型消息面：
// ①History 播种 ②首条 query（BuildUserPrompt 产物形态）③附件路径。
// （31.6 spec §2 拍板"明确正确的上下文和提示词注入"的回归锚。）
func TestAgentNode_上下文播种与首条消息(t *testing.T) {
	client := &echoClient{}
	provider := fmt.Sprintf("mock_echo_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(provider, "llm",
		func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
			return client, nil
		})
	model, err := llm.NewModel(
		&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "echo"})
	require.NoError(t, err)

	ag, err := harness.CreateDeepAgent(context.Background(), hconfig.CreateDeepAgentParams{
		SystemPrompt: "诊断指引 QUERYMARK-诊断指引（文档附件 diag-attach-pushsvc.log 请 read_file）",
		Model:        model,
	})
	require.NoError(t, err)
	fmt.Fprintf(os.Stderr, "SEEDDBG ag=%p\n", ag)

	// AgentNode 执行体路径：EnsureInitialized → CreateNewContextEngine(播种) → Stream
	n := &AgentNode{deps: Deps{
		BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) { return ag, nil },
		BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
			return map[string]any{"query": "QUERYMARK-诊断指引 附件 diag-attach-pushsvc.log"}
		},
	}}
	sess := newAgentTestSession(t)
	st := &diagstate.DiagnosisState{}
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "kb_business",
		Text: "SEEDMARK-首问：推送服务异常"})
	out, execErr := n.Execute(context.Background(), map[string]any{"diagnosis_state": st}, sess)
	require.NoError(t, execErr)

	fmt.Fprintf(os.Stderr, "SEEDDBG seen=%v\n", client.seen)
	require.NotNil(t, client.seen, "echo 未被调用")
	require.True(t, client.seen["seed"], "History 播种应达模型消息面（31.6 播种键修复回归锚）")
	require.True(t, client.seen["query"], "首条 query 应达模型消息面")
	assert.True(t, client.seen["doc"], "附件路径应随首条消息注入（SystemPrompt 指引）")
	require.Contains(t, out["proposal"], "ECHO")
}
