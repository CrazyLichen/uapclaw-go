package personal_context

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func fakeChatCompletionText(content string) map[string]any {
	return map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "fake",
		"choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": content},
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
	}
}

func fakeChatCompletionToolCall(callID, toolName string, args map[string]any) map[string]any {
	encoded, _ := json.Marshal(args)
	return map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "fake",
		"choices": []any{map[string]any{
			"index": 0, "finish_reason": "tool_calls",
			"message": map[string]any{
				"role": "assistant", "content": "",
				"tool_calls": []any{map[string]any{
					"id": callID, "type": "function",
					"function": map[string]any{"name": toolName, "arguments": string(encoded)},
				}},
			},
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
	}
}

// fakeOpenAIServer 按调用序号返回脚本化 OpenAI chat.completion 响应。
func fakeOpenAIServer(t *testing.T, next func(call int, body map[string]any) map[string]any) *httptest.Server {
	t.Helper()
	var counter atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		call := int(counter.Add(1))
		if os.Getenv("PC_DEBUG") == "1" {
			encoded, _ := json.Marshal(body)
			t.Logf("HTTP call %d body=%s", call, string(encoded))
		}
		response := next(call, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(server.Close)
	return server
}

func fakeModelConfigs(server *httptest.Server) (*llmschema.ModelClientConfig, *llmschema.ModelRequestConfig) {
	client := &llmschema.ModelClientConfig{
		ClientID:       "pc-agent-test",
		ClientProvider: "OpenAI",
		APIKey:         "test-key",
		APIBase:        server.URL,
		Timeout:        30,
		MaxRetries:     1,
	}
	request := &llmschema.ModelRequestConfig{ModelName: "fake-model"}
	return client, request
}

func TestRunPersonalContextAgent_写页并校验通过(t *testing.T) {
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		if call == 1 {
			return fakeChatCompletionToolCall("call-1", "write_file", map[string]any{
				"file_path": "context/安全/零信任.md",
				"content":   "# 零信任网关\n\n证书轮换。\n",
			})
		}
		return fakeChatCompletionText("已完成")
	})
	client, request := fakeModelConfigs(server)
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "description.md"), []byte("# 根\n"), 0o644))
	got, err := runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		ModelClient:  client,
		ModelRequest: request,
		SandboxPath:  sandbox,
		Messages:     []llmschema.BaseMessage{llmschema.NewUserMessage("请把 batch 整理进 context")},
		ValidateResult: func(text, candidate string) []string {
			raw, readErr := os.ReadFile(filepath.Join(candidate, "context", "安全", "零信任.md"))
			if readErr != nil || !strings.Contains(string(raw), "零信任网关") {
				return []string{"missing page"}
			}
			return nil
		},
		MaxPagesPerDirectory:          20,
		MaxSubdirectoriesPerDirectory: 20,
	})
	require.NoError(t, err)
	require.Contains(t, got, "已完成")
	raw, err := os.ReadFile(filepath.Join(sandbox, "context", "安全", "零信任.md"))
	require.NoError(t, err)
	require.Contains(t, string(raw), "零信任网关")
}

func TestRunPersonalContextAgent_Repair原地修复成功(t *testing.T) {
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		switch call {
		case 1:
			return fakeChatCompletionText("先返回结果但没写页")
		case 2:
			return fakeChatCompletionToolCall("call-repair", "write_file", map[string]any{
				"file_path": "context/主题/修复页.md",
				"content":   "# 修复页\n\n内容。\n",
			})
		default:
			return fakeChatCompletionText("已原地修复")
		}
	})
	client, request := fakeModelConfigs(server)
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "description.md"), []byte("# 根\n"), 0o644))
	got, err := runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		ModelClient:  client,
		ModelRequest: request,
		SandboxPath:  sandbox,
		Messages:     []llmschema.BaseMessage{llmschema.NewUserMessage("写修复页")},
		ValidateResult: func(text, candidate string) []string {
			raw, readErr := os.ReadFile(filepath.Join(candidate, "context", "主题", "修复页.md"))
			if readErr != nil || !strings.Contains(string(raw), "修复页") {
				return []string{"page missing"}
			}
			return nil
		},
		MaxPagesPerDirectory:          20,
		MaxSubdirectoriesPerDirectory: 20,
	})
	require.NoError(t, err)
	require.Contains(t, got, "已原地修复")
	_, err = os.Stat(filepath.Join(sandbox, "context", "主题", "修复页.md"))
	require.NoError(t, err)
}

func TestRunPersonalContextAgent_CleanRedo基线恢复(t *testing.T) {
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		switch call {
		case 1:
			return fakeChatCompletionToolCall("dirty", "write_file", map[string]any{
				"file_path": "context/脏目录/脏页.md",
				"content":   "# 脏页\n",
			})
		case 2, 3:
			return fakeChatCompletionText("仍缺少目标页")
		case 4:
			// 重做会话首轮：写合法目标页
			return fakeChatCompletionToolCall("clean", "write_file", map[string]any{
				"file_path": "context/干净目录/目标页.md",
				"content":   "# 目标页\n\n正确内容。\n",
			})
		default:
			return fakeChatCompletionText("重做完成")
		}
	})
	client, request := fakeModelConfigs(server)
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "description.md"), []byte("# 根\n"), 0o644))
	validateCalls := 0
	got, err := runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		ModelClient:  client,
		ModelRequest: request,
		SandboxPath:  sandbox,
		Messages:     []llmschema.BaseMessage{llmschema.NewUserMessage("写目标页")},
		ValidateResult: func(text, candidate string) []string {
			validateCalls++
			if _, statErr := os.Stat(filepath.Join(candidate, "context", "脏目录", "脏页.md")); statErr == nil {
				return []string{"dirty page present"}
			}
			raw, readErr := os.ReadFile(filepath.Join(candidate, "context", "干净目录", "目标页.md"))
			if readErr != nil || !strings.Contains(string(raw), "正确内容") {
				return []string{"target page missing"}
			}
			return nil
		},
		MaxPagesPerDirectory:          20,
		MaxSubdirectoriesPerDirectory: 20,
	})
	require.NoError(t, err)
	require.Contains(t, got, "重做完成")
	require.GreaterOrEqual(t, validateCalls, 2)
	_, err = os.Stat(filepath.Join(sandbox, "context", "脏目录", "脏页.md"))
	require.True(t, os.IsNotExist(err), "clean redo 前必须恢复基线，脏页不得残留")
	_, err = os.Stat(filepath.Join(sandbox, "context", "干净目录", "目标页.md"))
	require.NoError(t, err)
	// 无基线/临时目录残留
	entries, err := os.ReadDir(filepath.Dir(sandbox))
	require.NoError(t, err)
	for _, entry := range entries {
		require.False(t, strings.HasPrefix(entry.Name(), "agent-baseline-"), "baseline 目录应被清理: %s", entry.Name())
	}
	_ = fmt.Sprintf
}

func TestRunPersonalContextAgent_长度截断续写(t *testing.T) {
	var calls atomic.Int32
	server := fakeOpenAIServer(t, func(call int, body map[string]any) map[string]any {
		calls.Store(int32(call))
		if call == 1 {
			response := fakeChatCompletionText("被截断的半句")
			response["choices"].([]any)[0].(map[string]any)["finish_reason"] = "length"
			return response
		}
		return fakeChatCompletionText("续写完成")
	})
	client, request := fakeModelConfigs(server)
	sandbox := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "context"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "context", "description.md"), []byte("# 根\n"), 0o644))
	got, err := runPersonalContextAgent(context.Background(), RunPersonalContextAgentOptions{
		ModelClient:                   client,
		ModelRequest:                  request,
		SandboxPath:                   sandbox,
		Messages:                      []llmschema.BaseMessage{llmschema.NewUserMessage("继续任务")},
		ValidateResult:                func(text, candidate string) []string { return nil },
		MaxPagesPerDirectory:          20,
		MaxSubdirectoriesPerDirectory: 20,
	})
	require.NoError(t, err)
	require.Contains(t, got, "续写完成")
	require.GreaterOrEqual(t, calls.Load(), int32(2), "长度截断应触发续写调用")
}
