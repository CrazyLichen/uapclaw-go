// Package model orchestration 内部调用原生模型的助手（invoke_json/model_identity/使用上下文）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/model.py（一比一）。
// 偏差说明（语言层包结构）：Python 为 orchestration/model.py 模块；Go 侧因
// graph/matcher → orchestration 会构成导入环（orchestration service → graph →
// matcher），按语言层约束落为 orchestration/model 子包，方法归属与步骤不变。
// Python 该模块归属 16.6 计划行，但其首个消费方是 16.3 的 OntologyMatcher，
// 随 16.3 原位落全量（148 行全量对齐，无遗留）。
package model

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	jsonrepair "github.com/RealAlexandreAI/json-repair"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/reasoning"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 编排模型助手日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

// modelUsageContextKey 模型使用上下文 ctx 键（对齐 model.py:20 ContextVar）
type modelUsageContextKey struct{}

// defaultModelUsageContext 默认使用上下文（对齐 default=("unknown", None)）
func defaultModelUsageContext() (string, string) { return "unknown", "" }

// ──────────────────────────── 导出函数 ────────────────────────────

// WithModelUsageContext 标注编排模型调用（对齐 model.py:24 model_usage_context；
// Python contextmanager → Go ctx 传值）。
func WithModelUsageContext(ctx context.Context, stage, operation string) context.Context {
	return context.WithValue(ctx, modelUsageContextKey{}, [2]string{stage, operation})
}

// ModelUsageFromCtx 读取使用上下文（对齐 _MODEL_USAGE_CONTEXT.get()）。
func ModelUsageFromCtx(ctx context.Context) (string, string) {
	if value, ok := ctx.Value(modelUsageContextKey{}).([2]string); ok {
		return value[0], value[1]
	}
	return defaultModelUsageContext()
}

// InvokeJSON 调用模型并返回修复后的 JSON 文本（对齐 model.py:31 invoke_json；
// model 收 core 具体类型，对齐 Python model: Model——16.3 审查拍板：取消适配器）。
func InvokeJSON(
	ctx context.Context,
	model *corellm.Model,
	systemPrompt, userContent string,
	timeout *float64,
	errorContext string,
	responseObserver interfaces.ModelResponseObserver,
) (string, error) {
	// disabled_thinking_fallback_scope 作用域包裹调用（对齐 with disabled_thinking_fallback_scope()）
	ctx = reasoning.WithDisabledThinkingFallback(ctx)
	invokeOpts := []model_clients.InvokeOption{}
	if timeout != nil {
		invokeOpts = append(invokeOpts, model_clients.WithInvokeTimeout(*timeout))
	}
	response, err := model.Invoke(ctx, model_clients.NewDictsMessagesParam([]map[string]any{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userContent},
	}), invokeOpts...)
	if err != nil {
		return "", fmt.Errorf("%s request failed: %w", errorContext, err)
	}
	content := extractTextContent(response)
	if content == "" {
		return "", fmt.Errorf("response content is empty")
	}
	if err := observeResponse(ctx, responseObserver, response); err != nil {
		logger.Warn(logComponent).Err(err).Msg("Symphony model response observer failed.")
	}
	repaired, _ := jsonrepair.RepairJSON(content)
	return repaired, nil
}

// ModelIdentity 稳定模型身份字段（无凭据/易变 ID；对齐 model.py:66 model_identity）。
// 参数对齐 Python duck-typing（getattr(model, "model_config")）：接受 *corellm.Model
// 本体，或暴露 CoreModel() 能力接口的适配器包装（16.3 审查修复 F1：适配器形态
// 此前传 nil 导致模型身份缺失、换模型不失效缓存）。
func ModelIdentity(model any) map[string]any {
	var requestConfig *schema.ModelRequestConfig
	var clientConfig *schema.ModelClientConfig
	switch typed := model.(type) {
	case *corellm.Model:
		if typed != nil {
			requestConfig = typed.ModelConfig
			clientConfig = typed.ClientConfig
		}
	case interface{ CoreModel() *corellm.Model }:
		return ModelIdentity(typed.CoreModel())
	}
	requestIdentity := shared.SanitizeMetadata(configDictRequest(requestConfig))
	clientValues := configDictClient(clientConfig)
	delete(clientValues, "client_id")
	clientIdentity := shared.SanitizeMetadata(clientValues)
	var modelName any
	var temperature, topP any
	var maxTokens, stop any
	if requestConfig != nil {
		if requestConfig.ModelName != "" {
			modelName = requestConfig.ModelName
		}
		temperature = floatPtrToAny(requestConfig.Temperature)
		topP = floatPtrToAny(requestConfig.TopP)
		maxTokens = intPtrToAny(requestConfig.MaxTokens)
		stop = stringPtrToAny(requestConfig.Stop)
	}
	var backend any
	if clientConfig != nil && clientConfig.ClientProvider != "" {
		backend = clientConfig.ClientProvider
	}
	metadata := map[string]any{
		"model":                 modelName,
		"backend":               backend,
		"temperature":           temperature,
		"top_p":                 topP,
		"max_tokens":            maxTokens,
		"stop":                  stop,
		"request_config_sha256": shared.StableMetadataSHA256(requestIdentity),
		"client_config_sha256":  shared.StableMetadataSHA256(clientIdentity),
	}
	if _, ok := clientIdentity["api_base_sha256"]; ok {
		metadata["api_base_sha256"] = clientIdentity["api_base_sha256"]
	}
	return metadata
}

// ThinkingDisabledRequestOverrides 思考禁用请求覆盖（对齐 model.py:92）。
func ThinkingDisabledRequestOverrides() map[string]any {
	return map[string]any{
		"extra_body": map[string]any{"thinking": map[string]any{"type": "disabled"}},
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// observeResponse 观察响应（对齐 model.py:97 _observe_response；异常吞掉记 Warn）。
func observeResponse(ctx context.Context, observer interfaces.ModelResponseObserver, response any) error {
	if observer == nil {
		return nil
	}
	stage, operation := ModelUsageFromCtx(ctx)
	if err := observer(response, stage, operation); err != nil {
		return err
	}
	return nil
}

// extractTextContent 提取文本内容（对齐 model.py:112 _extract_text_content）。
func extractTextContent(response any) string {
	// assistant-message 对象形态：优先 Content 字段
	if message, ok := response.(interface{ GetContent() any }); ok {
		if content := message.GetContent(); content != nil {
			return contentText(content)
		}
	}
	if message, ok := response.(interface {
		GetContentString() string
	}); ok {
		content := message.GetContentString()
		if content != "" {
			return trimSpace(content)
		}
	}
	// core assistant-message 形态（对齐 getattr(response, "content")）
	if message, ok := response.(*schema.AssistantMessage); ok {
		if message.Content.IsText() {
			return trimSpace(message.Content.Text())
		}
	}
	// dict 形态（对齐 isinstance(response, Mapping) 分支）
	if mapping, ok := response.(map[string]any); ok {
		if content, present := mapping["content"]; present && content != nil {
			return contentText(content)
		}
	}
	return ""
}

// contentText 内容值取文本（对齐 model.py:123 _content_part_text 聚合）。
func contentText(content any) string {
	if text, ok := content.(string); ok {
		return trimSpace(text)
	}
	if items, ok := content.([]any); ok {
		var builder string
		for _, item := range items {
			builder += contentPartText(item)
		}
		return trimSpace(builder)
	}
	return ""
}

// contentPartText 单内容片段取文本（对齐 model.py:130）。
func contentPartText(item any) string {
	if text, ok := item.(string); ok {
		return text
	}
	if mapping, ok := item.(map[string]any); ok {
		value := mapping["text"]
		if value == nil {
			value = mapping["content"]
		}
		if value == nil {
			return ""
		}
		if text, ok := value.(string); ok {
			return text
		}
	}
	return ""
}

// configDictRequest 请求配置转字典（对齐 model.py:142 _config_dict）。
func configDictRequest(config *schema.ModelRequestConfig) map[string]any {
	if config == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return map[string]any{}
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return map[string]any{}
	}
	return result
}

// configDictClient 客户端配置转字典（对齐 _config_dict 同分支）。
func configDictClient(config *schema.ModelClientConfig) map[string]any {
	if config == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return map[string]any{}
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return map[string]any{}
	}
	return result
}

// ──────────────────────────── 指针转 any 助手 ────────────────────────────

// floatPtrToAny 浮点指针转 any（nil→nil）
func floatPtrToAny(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// intPtrToAny 整型指针转 any（nil→nil）
func intPtrToAny(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

// stringPtrToAny 字符串指针转 any（nil→nil）
func stringPtrToAny(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// trimSpace 去首尾空白
func trimSpace(text string) string {
	return strings.TrimSpace(text)
}
