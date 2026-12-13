package tree

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// openai_client.go：OpenAI 兼容直连客户端（落地件，非 PY 对应——拍板方案 A：
// LLMConfig 直连 OpenAI 兼容端点，TreeLLMRuntime 自管重试与 extra_body，
// 不穿 core 层）。

// ──────────────────────────── 结构体 ────────────────────────────

// ChatMessage 单条对话消息（对齐 {"role","content"} dict）。
type ChatMessage struct {
	// Role 角色
	Role string
	// Content 内容
	Content string
}

// ChatRequest chat completions 请求体。
type ChatRequest struct {
	// Model 模型名
	Model string
	// Messages 消息序列
	Messages []ChatMessage
	// MaxTokens 最大输出 token
	MaxTokens int
	// TimeoutSeconds 请求超时秒（对齐 create(timeout=...)）
	TimeoutSeconds float64
	// ExtraBody 额外请求体字段（seed/temperature/thinking 等，平铺进 body）
	ExtraBody map[string]any
}

// ChatChoice 单候选（对齐 response.choices[0]）。
type ChatChoice struct {
	// FinishReason 结束原因（"length"=截断）
	FinishReason string
	// MessageContent 回复内容
	MessageContent string
}

// apiHTTPError 非 200 响应错误（状态码保留供鉴权/瞬态判定）。
type apiHTTPError struct {
	// Status HTTP 状态码
	Status int
	// Body 响应体
	Body string
}

// Error 实现 error。
func (e *apiHTTPError) Error() string {
	return fmt.Sprintf("api error %d: %s", e.Status, truncateStr(e.Body, 500))
}

// asAPIHTTPError 类型断言（errors.As 等价单层）。
func asAPIHTTPError(err error, target **apiHTTPError) bool {
	if e, ok := err.(*apiHTTPError); ok {
		*target = e
		return true
	}
	return false
}

// ChatResponse chat completions 响应体。
type ChatResponse struct {
	// Choices 候选列表
	Choices []ChatChoice
	// RawStatus HTTP 状态码（鉴权/瞬态判定用）
	RawStatus int
	// RawBody 原始响应体（错误文本判定用）
	RawBody string
	// Usage token 用量（one_shot 统计用；缺失为零值）
	Usage ChatUsage
}

// ChatUsage token 用量（对齐 response.usage）。
type ChatUsage struct {
	// PromptTokens 提示词 token
	PromptTokens int
	// CompletionTokens 补全 token
	CompletionTokens int
	// TotalTokens 总 token
	TotalTokens int
}

// ChatClient LLM 调用面公开别名（workflows/toolkit 侧构造 TreeBuilder 用；
// Python OpenAI 客户端实例传参形态的等价承载）。
type ChatClient = chatClient

// chatClient LLM 调用面（TreeBuilder.state.client 的类型；fake 实现注入测试）。
type chatClient interface {
	// ChatCompletion 发送 chat completions 请求。
	ChatCompletion(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
}

// openaiClient OpenAI 兼容 HTTP 客户端（对齐 OpenAI(api_key, base_url) 构造形态）。
type openaiClient struct {
	// apiKey 鉴权密钥
	apiKey string
	// baseURL 端点基址
	baseURL string
	// http HTTP 客户端
	http *http.Client
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewOpenAIClient 构造 OpenAI 兼容客户端（对齐 OpenAI(api_key=..., base_url=...)）。
func NewOpenAIClient(apiKey, baseURL string) chatClient {
	return &openaiClient{
		apiKey:  apiKey,
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{},
	}
}

// BaseURL 端点基址访问器（one_shot reasoning plan 用）。
func (c *openaiClient) BaseURL() string { return c.baseURL }

// ChatCompletion 发送 chat completions 请求（POST {base_url}/chat/completions；
// Bearer 鉴权；timeout 从请求超时推导；extra_body 平铺进请求体）。
func (c *openaiClient) ChatCompletion(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	if req.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSeconds*float64(time.Second)))
		defer cancel()
	}
	body := map[string]any{
		"model":      req.Model,
		"messages":   encodeMessages(req.Messages),
		"max_tokens": req.MaxTokens,
	}
	for k, v := range req.ExtraBody {
		body[k] = v
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // 静读场景关闭失败无需上抛
	raw, err := io.ReadAll(bufio.NewReader(resp.Body))
	if err != nil {
		return nil, err
	}
	out := &ChatResponse{RawStatus: resp.StatusCode, RawBody: string(raw)}
	if resp.StatusCode != http.StatusOK {
		return out, &apiHTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return out, err
	}
	out.Usage = ChatUsage{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		TotalTokens:      parsed.Usage.TotalTokens,
	}
	for _, choice := range parsed.Choices {
		out.Choices = append(out.Choices, ChatChoice{
			FinishReason:   choice.FinishReason,
			MessageContent: contentToString(choice.Message.Content),
		})
	}
	return out, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// encodeMessages 编码消息序列。
func encodeMessages(messages []ChatMessage) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		out = append(out, map[string]any{"role": m.Role, "content": m.Content})
	}
	return out
}

// contentToString content 字段双形态（str 或分块 list）取文本。
func contentToString(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					sb.WriteString(text)
				}
			}
		}
		return sb.String()
	default:
		return ""
	}
}

// truncateStr 截断字符串。
func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// goroutineID 当前 goroutine id（threading.local 等价键，D-L2 伴生件）。
func goroutineID() string {
	buf := make([]byte, 64)
	n := runtime.Stack(buf, false)
	// 形如 "goroutine 123 [running]:"
	fields := strings.Fields(string(buf[:n]))
	if len(fields) >= 2 {
		return fields[1]
	}
	return strconv.Itoa(0)
}
