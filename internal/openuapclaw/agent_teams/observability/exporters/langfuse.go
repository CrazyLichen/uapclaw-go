package exporters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ──────────────────────────── 常量 ────────────────────────────

// Langfuse OTel 摄取私有属性键（对齐 Langfuse SDK LangfuseOtelSpanAttributes；
// "session.id" 不带 "langfuse." 命名空间）。
// Python: langfuse.py:60-65
const (
	// LangfuseTraceName 根 span 上的 trace 名称
	LangfuseTraceName = "langfuse.trace.name"
	// LangfuseTraceTags 根 span 上的 trace 标签（team 名单元素数组）
	LangfuseTraceTags = "langfuse.trace.tags"
	// LangfuseSessionID 会话标识（无命名空间）
	LangfuseSessionID = "session.id"
	// LangfuseObservationInput observation 输入
	LangfuseObservationInput = "langfuse.observation.input"
	// LangfuseObservationOutput observation 输出
	LangfuseObservationOutput = "langfuse.observation.output"
	// LangfuseObservationType observation 类型（generation/embedding/tool/agent/retriever/chain/span）
	LangfuseObservationType = "langfuse.observation.type"
	// LangfuseIngestionVersionHeader 选择 Langfuse v4 OTLP 摄取的请求头
	LangfuseIngestionVersionHeader = "x-langfuse-ingestion-version"
)

// generationOperations generation 类操作名闭集。
// Python: langfuse.py:_GENERATION_OPERATIONS
var generationOperations = map[string]bool{
	"chat": true, "generate_content": true, "text_completion": true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// LangfuseExporterConfig 投影旋钮，与共享观测配置隔离。
// Python: langfuse.py:73 LangfuseExporterConfig
type LangfuseExporterConfig struct {
	// IngestionVersion Langfuse 摄取协议主版本；v4 经 x-langfuse-ingestion-version: 4 头选择
	IngestionVersion int
	// LegacyPromptProjection 额外发射废弃的 gen_ai.prompt.{i}.* / gen_ai.completion.{i}.* 属性（旧自建 Langfuse）
	LegacyPromptProjection bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ProjectLangfuseAttributes 派生单 span 的 Langfuse 投影属性。
// 返回映射只含 langfuse.*、session.id，以及 legacy 开启时的 gen_ai.prompt.*/completion.*。
// Python: langfuse.py:project_langfuse_attributes
func ProjectLangfuseAttributes(span sdktrace.ReadOnlySpan, config *LangfuseExporterConfig) []attribute.KeyValue {
	if config == nil {
		config = &LangfuseExporterConfig{IngestionVersion: 4}
	}
	attrs := span.Attributes()
	derived := make([]attribute.KeyValue, 0, 8)

	// session.id（gen_ai.conversation.id 非空才发射）
	if sessionID, ok := attrString(attrs, "gen_ai.conversation.id"); ok && sessionID != "" {
		derived = append(derived, attribute.String(LangfuseSessionID, sessionID))
	}

	observationType := observationTypeOf(attrs)
	kind := ""
	if value, ok := attrString(attrs, "openjiuwen.trajectory.record.kind"); ok {
		kind = value
	}
	derived = append(derived, attribute.String(LangfuseObservationType, observationType))

	if inputValue := observationInput(attrs, observationType, kind); inputValue != nil {
		derived = append(derived, attribute.String(LangfuseObservationInput, *inputValue))
	}
	if outputValue := observationOutput(attrs, observationType, kind); outputValue != nil {
		derived = append(derived, attribute.String(LangfuseObservationOutput, *outputValue))
	}

	// trace 级属性只挂 trace 根（无 parent）
	if !span.Parent().IsValid() {
		derived = append(derived, attribute.String(LangfuseTraceName, span.Name()))
		if teamName, ok := attrString(attrs, "agentteam.team.name"); ok && teamName != "" {
			derived = append(derived, attribute.StringSlice(LangfuseTraceTags, []string{teamName}))
		}
	}

	if config.LegacyPromptProjection {
		derived = append(derived, legacyPromptAttributes(attrs)...)
	}
	return derived
}

// ProjectLangfuseSpan 返回 Langfuse 投影拷贝；输入不被突变。
// Python: langfuse.py:project_langfuse_span
func ProjectLangfuseSpan(span sdktrace.ReadOnlySpan, config *LangfuseExporterConfig) sdktrace.ReadOnlySpan {
	attrs := make([]attribute.KeyValue, 0, len(span.Attributes())+8)
	attrs = append(attrs, span.Attributes()...)
	attrs = append(attrs, ProjectLangfuseAttributes(span, config)...)
	return CloneReadableSpan(span, attrs)
}

// BuildLangfuseAuthHeaders 构建 Langfuse Basic-auth 与摄取版本请求头。
// Python: langfuse.py:build_langfuse_auth_headers
func BuildLangfuseAuthHeaders(publicKey, secretKey string, ingestionVersion int) map[string]string {
	headers := map[string]string{}
	if publicKey != "" && secretKey != "" {
		credentials := base64.StdEncoding.EncodeToString(
			fmt.Appendf(nil, "%s:%s", publicKey, secretKey))
		headers["authorization"] = "Basic " + string(credentials)
	}
	if ingestionVersion == 4 {
		headers[LangfuseIngestionVersionHeader] = "4"
	}
	return headers
}

// LangfuseExporterParams langfuse 发运 exporter 的全部构造参数
// （父包 setup.go 组装；exporters 包不反向 import 父包）。
type LangfuseExporterParams struct {
	// Endpoint Langfuse OTLP HTTP 路由（.../api/public/otel/v1/traces 语义）
	Endpoint string
	// PublicKey/SecretKey Basic auth 双 key
	PublicKey string
	SecretKey string
	// IngestionVersion 摄取协议主版本（3/4）
	IngestionVersion int
	// LegacyPromptProjection legacy prompt 投影开关
	LegacyPromptProjection bool
}

// BuildLangfuseSpanExporter 构建投影适配器之后的 OTLP HTTP exporter。
// Python: langfuse.py:build_langfuse_span_exporter——内层复用 OTLP HTTP exporter，
// 认证头经请求头注入；endpoint 拆分（hostPort/urlPath/insecure）由父包
// ParseOTLPEndpoint 完成后传入（exporters 包不反向 import 父包）。
func BuildLangfuseSpanExporter(ctx context.Context, params LangfuseExporterParams,
	hostPort, urlPath string, insecure bool) (sdktrace.SpanExporter, error) {
	adapterConfig := &LangfuseExporterConfig{
		IngestionVersion:       params.IngestionVersion,
		LegacyPromptProjection: params.LegacyPromptProjection,
	}
	headers := BuildLangfuseAuthHeaders(params.PublicKey, params.SecretKey, adapterConfig.IngestionVersion)
	opts := []otlptracehttp.Option{otlptracehttp.WithEndpoint(hostPort)}
	if urlPath != "" && urlPath != "/" {
		opts = append(opts, otlptracehttp.WithURLPath(urlPath))
	}
	if insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	if len(headers) > 0 {
		opts = append(opts, otlptracehttp.WithHeaders(headers))
	}
	inner, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return NewTransformingSpanExporter(inner, ProjectLangfuseSpanTransform(adapterConfig)), nil
}

// ProjectLangfuseSpanTransform 返回 Langfuse 投影变换函数（供 TransformingSpanExporter）。
func ProjectLangfuseSpanTransform(config *LangfuseExporterConfig) SpanTransform {
	return func(span sdktrace.ReadOnlySpan) (sdktrace.ReadOnlySpan, error) {
		return ProjectLangfuseSpan(span, config), nil
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// attrString 按键查字符串属性值（缺失返回 false）。
func attrString(attrs []attribute.KeyValue, key string) (string, bool) {
	for _, kv := range attrs {
		if string(kv.Key) == key && kv.Value.Type() == attribute.STRING {
			return kv.Value.AsString(), true
		}
	}
	return "", false
}

// jsonList 解析 JSON 字符串为数组；非 JSON 或非数组返回 nil。
// Python: langfuse.py:_json_list
func jsonList(value any) []any {
	text, ok := value.(string)
	if !ok || text == "" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	if list, ok := parsed.([]any); ok {
		return list
	}
	return nil
}

// textOf 将属性值渲染为 Langfuse 兼容文本。
// Python: langfuse.py:_text
func textOf(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	default:
		// 数值/布尔等经 JSON 序列化（对齐 json.dumps default=str 兜底）
		data, err := json.Marshal(value)
		if err != nil {
			return fmt.Sprintf("%v", value)
		}
		return string(data)
	}
}

// partsText 拼接一条结构化消息的 parts 文本。
// Python: langfuse.py:_parts_text
func partsText(message map[string]any) string {
	parts, ok := message["parts"].([]any)
	if !ok {
		if content, present := message["content"]; present && content != nil && content != "" {
			return textOf(content)
		}
		return ""
	}
	var fragments []string
	for _, part := range parts {
		if partMap, ok := part.(map[string]any); ok {
			if content := partMap["content"]; content != nil && content != "" {
				fragments = append(fragments, textOf(content))
			}
		} else {
			fragments = append(fragments, textOf(part))
		}
	}
	return joinStrings(fragments)
}

// joinStrings 无分隔拼接。
func joinStrings(items []string) string {
	out := ""
	for _, item := range items {
		out += item
	}
	return out
}

// observationTypeOf 将 canonical 操作名/记录类别映射为 Langfuse observation 类型。
// Python: langfuse.py:_observation_type（六分支闭集）
func observationTypeOf(attrs []attribute.KeyValue) string {
	operation, _ := attrString(attrs, "gen_ai.operation.name")
	kind, _ := attrString(attrs, "openjiuwen.trajectory.record.kind")
	if generationOperations[operation] {
		return "generation"
	}
	if operation == "embeddings" {
		return "embedding"
	}
	if operation == "execute_tool" || kind == "tool" {
		return "tool"
	}
	if operation == "invoke_agent" || kind == "agent" {
		return "agent"
	}
	if operation == "retrieval" || kind == "retrieval" {
		return "retriever"
	}
	if operation == "workflow" || kind == "workflow" {
		return "chain"
	}
	return "span"
}

// generationInput 合并 system instructions 与 input messages 为 observation input。
// Python: langfuse.py:_generation_input
func generationInput(attrs []attribute.KeyValue) *string {
	systemParts := jsonListAttr(attrs, "gen_ai.system.instructions")
	inputMessages := jsonListAttr(attrs, "gen_ai.input.messages")

	combined := make([]any, 0, len(systemParts)+len(inputMessages))
	if len(systemParts) > 0 {
		combined = append(combined, map[string]any{"role": "system", "parts": systemParts})
	}
	combined = append(combined, inputMessages...)
	if len(combined) == 0 {
		return nil
	}
	data, err := json.Marshal(combined)
	if err != nil {
		return nil
	}
	out := string(data)
	return &out
}

// jsonListAttr 按键取字符串属性并解析为 JSON 数组。
func jsonListAttr(attrs []attribute.KeyValue, key string) []any {
	value, ok := attrString(attrs, key)
	if !ok {
		return nil
	}
	return jsonList(value)
}

// observationInput 按 observation 类型解析输入文本。
// Python: langfuse.py:_observation_input（分支结构一比一）
func observationInput(attrs []attribute.KeyValue, observationType, kind string) *string {
	if observationType == "generation" || observationType == "embedding" {
		return generationInput(attrs)
	}
	if observationType == "tool" {
		if value, ok := attrString(attrs, "gen_ai.tool.call.arguments"); ok && value != "" {
			out := value
			return &out
		}
		return nil
	}
	if observationType == "agent" {
		return attrText(attrs, "openjiuwen.span.input")
	}
	if kind == "reasoning" {
		// reasoning span 无 input 占位；由适配器决定而非采集层
		return nil
	}
	return attrText(attrs, "openjiuwen.span.input")
}

// observationOutput 按 observation 类型解析输出文本。
// Python: langfuse.py:_observation_output
func observationOutput(attrs []attribute.KeyValue, observationType, kind string) *string {
	if observationType == "generation" || observationType == "embedding" || kind == "reasoning" {
		if value, ok := attrString(attrs, "gen_ai.output.messages"); ok && value != "" {
			out := value
			return &out
		}
		return nil
	}
	if observationType == "tool" {
		if value, ok := attrString(attrs, "gen_ai.tool.call.result"); ok && value != "" {
			out := value
			return &out
		}
		return nil
	}
	return attrText(attrs, "openjiuwen.span.output")
}

// attrText 取字符串属性为指针（空串/缺失返回 nil）。
func attrText(attrs []attribute.KeyValue, key string) *string {
	if value, ok := attrString(attrs, key); ok && value != "" {
		return &value
	}
	return nil
}

// legacyPromptAttributes 投影废弃的带序号 prompt/completion 属性（opt-in）。
// Python: langfuse.py:_legacy_prompt_attributes
func legacyPromptAttributes(attrs []attribute.KeyValue) []attribute.KeyValue {
	derived := make([]attribute.KeyValue, 0, 8)
	inputMessages := jsonListAttr(attrs, "gen_ai.input.messages")
	for index, message := range inputMessages {
		messageMap, ok := message.(map[string]any)
		if !ok {
			continue
		}
		if role, present := messageMap["role"]; present && role != nil {
			derived = append(derived, attribute.String(
				fmt.Sprintf("gen_ai.prompt.%d.role", index), textOf(role)))
		}
		if content := partsText(messageMap); content != "" {
			derived = append(derived, attribute.String(
				fmt.Sprintf("gen_ai.prompt.%d.content", index), content))
		}
	}
	outputMessages := jsonListAttr(attrs, "gen_ai.output.messages")
	for index, message := range outputMessages {
		messageMap, ok := message.(map[string]any)
		if !ok {
			continue
		}
		if role, present := messageMap["role"]; present && role != nil {
			derived = append(derived, attribute.String(
				fmt.Sprintf("gen_ai.completion.%d.role", index), textOf(role)))
		}
		if content := partsText(messageMap); content != "" {
			derived = append(derived, attribute.String(
				fmt.Sprintf("gen_ai.completion.%d.content", index), content))
		}
	}
	return derived
}
