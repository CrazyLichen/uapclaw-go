package agent

// AgentNode 单测（真实链纪律：真 harness 工厂 + stub 模型客户端注册，非窄替身）。
// 帧透传断言以集成套件为准（测试会话 StreamWriterManager=nil 时 WriteStream no-op，
// confirm 测试同款惯例）；本文件断言结论捕获/回写/失败出口/上下文播种。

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
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessionconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 结构体 ────────────────────────────

// agentInnerSession 测试用内层会话（settleInnerSession 同款管线）。
type agentInnerSession struct {
	id string
}

func (f *agentInnerSession) Config() sessionconfig.SessionConfig {
	return sessionconfig.NewSessionConfig(context.Background())
}
func (f *agentInnerSession) State() state.SessionState { return state.NewInMemoryWorkflowState() }
func (f *agentInnerSession) Tracer() *tracer.Tracer    { return nil }
func (f *agentInnerSession) StreamWriterManager() *stream.StreamWriterManager {
	return nil
}
func (f *agentInnerSession) SessionID() string                        { return f.id }
func (f *agentInnerSession) Checkpointer() interfaces.Checkpointer    { return nil }
func (f *agentInnerSession) ActorManager() *stream_actor.ActorManager { return nil }
func (f *agentInnerSession) Close() error                             { return nil }

// scriptedClient 脚本化假模型客户端：Invoke/Stream 产 llm_output 累计文本
// （单轮模式无显式 answer 帧——节点侧 llm_output 攒段回落承载，resultFromStreamChunk
// 同款语义）；invokeErr 非 nil 时 Invoke/Stream 报错（失败路径用例）。
type scriptedClient struct {
	parts     []string
	invokeErr error
}

func (c *scriptedClient) Invoke(context.Context, model_clients.MessagesParam,
	...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	if c.invokeErr != nil {
		return nil, c.invokeErr
	}
	return &llmschema.AssistantMessage{
		DefaultMessage: llmschema.DefaultMessage{Content: llmschema.NewTextContent(strings.Join(c.parts, ""))},
	}, nil
}

func (c *scriptedClient) Stream(context.Context, model_clients.MessagesParam,
	...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	if c.invokeErr != nil {
		return nil, c.invokeErr
	}
	ch := make(chan *llmschema.AssistantMessageChunk, len(c.parts)+1)
	for _, p := range c.parts {
		ch <- llmschema.NewAssistantMessageChunk(p)
	}
	close(ch)
	return ch, nil
}

func (c *scriptedClient) GenerateImage(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *scriptedClient) GenerateSpeech(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *scriptedClient) GenerateVideo(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("不支持")
}
func (c *scriptedClient) TranscribeAudio(context.Context, string,
	...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("不支持")
}
func (c *scriptedClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (c *scriptedClient) SupportsKVCacheRelease() bool { return false }

// SupportsKVCacheAffinity 测试替身：不支持 KV 亲和。
func (c *scriptedClient) SupportsKVCacheAffinity() bool { return false }

// BuildKVCacheAffinityInvokeKwargs 测试替身：返回空亲和参数。
func (c *scriptedClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// newAgentTestSession 真实 NodeSessionFacade（settle newSettleTestSession 同款管线）。
func newAgentTestSession(t *testing.T) *session.NodeSessionFacade {
	t.Helper()
	// 会话 ID 按用例唯一（checkpointer 全局按 ID 存对话——同 ID 跨用例互串，
	// KReal4 顺序污染实证；生产键=诊断会话 ID 天然唯一）
	parent := &agentInnerSession{id: strings.ReplaceAll(t.Name(), "/", "-")}
	vsess := session.NewWorkflowVertexSession(parent, NodeID, NodeID, false)
	compSess, err := session.NewComponentSession(vsess, false)
	if err != nil {
		t.Fatal(err)
	}
	return compSess
}

// newScriptedAgent 真 harness 工厂 + 脚本化客户端（真实链：CreateDeepAgent 全装配）。
func newScriptedAgent(t *testing.T, parts []string, invokeErr error,
	buildInputs func(*diagstate.DiagnosisState) map[string]any) (*AgentNode, *session.NodeSessionFacade) {
	t.Helper()
	provider := fmt.Sprintf("mock_agent_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(provider, "llm",
		func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
			return &scriptedClient{parts: parts, invokeErr: invokeErr}, nil
		})
	model, err := llm.NewModel(
		&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "mock-agent-model"},
	)
	require.NoError(t, err)
	return &AgentNode{deps: Deps{
		BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) {
			ag, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
				SystemPrompt: "你是问题定位诊断助手。",
				Model:        model,
			})
			fmt.Fprintf(os.Stderr, "BUILDDBG ag=%p invokeErr=%v\n", ag, invokeErr)
			return ag, err
		},
		BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
			if buildInputs != nil {
				return buildInputs(st)
			}
			return map[string]any{"query": "诊断指引"}
		},
	}}, newAgentTestSession(t)
}

// readAgentState comp state 读回。
func readAgentState(t *testing.T, sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(diagstate.StateKey()))
	if err != nil || v == nil {
		t.Fatalf("agent 状态缺失: %v %v", v, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("状态形态: %T", v)
	}
	st := diagstate.FromMap(map[string]any{diagstate.StateKey(): m})
	if st == nil {
		t.Fatal("FromMap nil")
	}
	return st
}

// TestAgentNode_结论捕获与回写 单轮 llm_output 攒段 → proposal → Conclusion +
// assistant History 事件 → confirm 出口。
func TestAgentNode_结论捕获与回写(t *testing.T) {
	n, sess := newScriptedAgent(t, []string{"诊断", "结论全文"}, nil, nil)
	st := &diagstate.DiagnosisState{}
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "kb_business", Text: "检索无果"})
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": st}, sess)
	require.NoError(t, err)
	assert.Equal(t, ActionOutConfirm, out["action"])
	assert.Equal(t, "诊断结论全文", out["proposal"])
	fin := readAgentState(t, sess)
	assert.Equal(t, "诊断结论全文", fin.Conclusion.Solution)
	assert.Equal(t, diagstate.ScopeAgent, fin.Conclusion.SourceScope)
	require.Len(t, fin.History, 2)
	assert.Equal(t, "assistant", fin.History[1].Role)
	assert.Equal(t, "agent", fin.History[1].Stage)
	assert.Equal(t, "诊断结论全文", fin.History[1].Text)
}

// TestAgentNode_失败出口经Confirm invoke 报错 → proposal=失败告知 + History 失败凭据
// + action=confirm（凡出口经确认，spec 31.6 §6）。
func TestAgentNode_失败出口经Confirm(t *testing.T) {
	n, sess := newScriptedAgent(t, nil, errors.New("model down"), nil)
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": &diagstate.DiagnosisState{}}, sess)
	require.NoError(t, err, "失败也走 confirm 出口不返回 error")
	assert.Equal(t, ActionOutConfirm, out["action"])
	assert.Equal(t, failureNotice, out["proposal"])
	fin := readAgentState(t, sess)
	require.Len(t, fin.History, 1)
	assert.Equal(t, failureNotice, fin.History[0].Text)
}

// TestAgentNode_帧泵_answer捕获与tool计数 帧泵语义：answer 帧捕获不透传、
// tool_call 计数、其余透传（31.6 KReal4 帧泵重构回归锚）。
// TestAgentNode_consumeStream_answer帧优先 answer 帧捕获不透传（段出口统一
// confirm——防同文双发 final）；tool_call 计数（31.6 回归锚）。
func TestAgentNode_consumeStream_answer帧优先(t *testing.T) {
	n := &AgentNode{}
	ch := make(chan stream.Schema, 4)
	ch <- stream.OutputSchema{Type: "content_chunk", Payload: map[string]any{"content": "x"}}
	ch <- stream.OutputSchema{Type: "tool_call", Payload: map[string]any{
		"tool_call": map[string]any{"name": "read_file"}}}
	ch <- stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "流式文本"}}
	ch <- stream.OutputSchema{Type: "answer", Payload: map[string]any{
		"output": "answer 结论", "result_type": "answer"}}
	close(ch)
	st := &diagstate.DiagnosisState{}
	proposal, toolCalls, streamErr := n.consumeStream(context.Background(), newAgentTestSession(t), ch, st)
	require.NoError(t, streamErr)
	assert.Equal(t, "answer 结论", proposal, "answer 帧捕获")
	assert.Equal(t, 1, toolCalls)
	// 31.6b：tool 证据入 History（agent_tool 事件）——恢复重放免重取只读工具
	toolEvents := make([]string, 0, len(st.History))
	for _, ev := range st.History {
		if ev.Stage == "agent_tool" {
			toolEvents = append(toolEvents, ev.Text)
		}
	}
	require.Len(t, toolEvents, 1, "tool_call 一条入 History: %v", toolEvents)
	assert.Contains(t, toolEvents[0], "read_file")
}

// TestAgentNode_consumeStream_error帧 result_type=error answer 帧 → 失败 error。
func TestAgentNode_consumeStream_error帧(t *testing.T) {
	n := &AgentNode{}
	ch := make(chan stream.Schema, 1)
	ch <- stream.OutputSchema{Type: "answer", Payload: map[string]any{
		"output": "[123003] boom", "result_type": "error"}}
	close(ch)
	_, _, err := n.consumeStream(context.Background(), newAgentTestSession(t), ch, &diagstate.DiagnosisState{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
}

// TestAgentNode_会话键派生 problem_id → diag_agent_<pid>（31.6 KReal4 修订：
// 会话经 AgentOption 显式传入——inputs 不再携带 conversation_id，派生函数为
// 会话键唯一事实源）。
func TestAgentNode_会话键与会话覆写(t *testing.T) {
	assert.Equal(t, "diag_agent_T-9", agentSessionID(&diagstate.DiagnosisState{Input: diagstate.ProblemInput{ProblemID: "T-9"}}))
}
