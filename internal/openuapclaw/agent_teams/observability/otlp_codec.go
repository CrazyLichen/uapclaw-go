package observability

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/golang/protobuf/jsonpb" //nolint:staticcheck // 需 EnumsAsInts 选项，protojson 无等价物
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	otlpcollectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// snapshotReadOnlySpan 运行中 span 的只读快照：属性/事件/链接切片拷贝防突变，end 为零。
// Python: otlp_codec.py:snapshot_readable_span（ReadableSpan(end_time=None) 语义）。
type snapshotReadOnlySpan struct {
	sdktrace.ReadOnlySpan
	attrs  []attribute.KeyValue
	events []sdktrace.Event
	links  []sdktrace.Link
}

// Attributes 返回只读快照 span 的属性集合。
func (s *snapshotReadOnlySpan) Attributes() []attribute.KeyValue { return s.attrs }

// Events 返回只读快照 span 的事件列表。
func (s *snapshotReadOnlySpan) Events() []sdktrace.Event { return s.events }

// Links 返回只读快照 span 的链接列表。
func (s *snapshotReadOnlySpan) Links() []sdktrace.Link { return s.links }

// EndTime 返回零值时间（只读快照无结束时间）。
func (s *snapshotReadOnlySpan) EndTime() time.Time { return time.Time{} }

// ──────────────────────────── 全局变量 ────────────────────────────
// hexIDKeys OTLP JSON 中需由 base64 重写为小写 hex 的标识字段。
// Python: otlp_codec.py:_HEX_ID_KEYS
var hexIDKeys = map[string]bool{"traceId": true, "spanId": true, "parentSpanId": true}

// ADDRESSED_ATTRIBUTE_KEYS 每轮重述的会话属性闭集（数组/标量均视为序列）。
// Python: otlp_codec.py:75。寻址编码本体 ⤵️ 22.6（D-22.2-1），常量先行落位。
var ADDRESSED_ATTRIBUTE_KEYS = map[string]bool{
	GenAIInputMessages:      true,
	GenAIOutputMessages:     true,
	GenAISystemInstructions: true,
	GenAIToolDefinitions:    true,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// EncodeSpanToOTLPJSON 编码一个已结束 span 为 UTF-8 单行 OTLP ExportTraceServiceRequest。
// trace/span/parent 标识为小写 hex，可直接被既有 JSONL exporter 重放、被轨迹数据面消费。
// Python: otlp_codec.py:encode_span_to_otlp_json
func EncodeSpanToOTLPJSON(span sdktrace.ReadOnlySpan) []byte {
	return encodeReadableSpan(span)
}

// EncodeRecordingSpanSnapshotToOTLPJSON 编码运行中 span 的当前状态快照（无 end time）。
// 产物具 OTLP JSON 形状但不是已结束 span 导出。
// Python: otlp_codec.py:encode_recording_span_snapshot_to_otlp_json
func EncodeRecordingSpanSnapshotToOTLPJSON(span sdktrace.ReadOnlySpan) []byte {
	return encodeReadableSpan(snapshotOf(span))
}

// EncodeSpanWithAddressedSequences 存储路径编码：restated 属性替换为内容寻址引用。
// exporter 路径继续收到完整 span；存储路径没有义务重复它已持有的内容。
// 编码已构建解码后的文档，寻址只比原路径多一次属性遍历，不需要下游二次解析。
// 返回携带引用的 OTLP JSON 与全部被引用序列（读者重建 span 需要）。
// Python: otlp_codec.py:83-123 encode_span_with_addressed_sequences
func EncodeSpanWithAddressedSequences(span sdktrace.ReadOnlySpan) ([]byte, []AddressedSequence) {
	request := buildSpanProto(span)
	marshaler := jsonpb.Marshaler{EnumsAsInts: true}
	payload, err := marshaler.MarshalToString(request)
	if err != nil {
		// 防御性日志（规则 3.4）：序列化失败时丢弃该行但不中断导出链
		logger.Error(logComponent).Str("span_name", span.Name()).Err(err).
			Msg("otlp_codec: failed to marshal span")
		return nil, nil
	}
	var node any
	if jsonErr := json.Unmarshal([]byte(payload), &node); jsonErr != nil {
		logger.Error(logComponent).Str("span_name", span.Name()).Err(jsonErr).
			Msg("otlp_codec: failed to re-parse marshaled span")
		return nil, nil
	}
	fixHexIds(node)

	// Python: for attribute in addressable_attributes(payload, ADDRESSED_ATTRIBUTE_KEYS)
	// 文档序遍历，命中闭集且为 stringValue 的属性以寻址序列替换原值
	sequences := make([]AddressedSequence, 0, 4)
	for _, entry := range addressableAttributes(node) {
		stated, ok := entry["value"].(map[string]any)["stringValue"].(string)
		if !ok {
			continue
		}
		key, _ := entry["key"].(string)
		sequence := BuildSequence(key, stated)
		if sequence == nil {
			continue
		}
		sequences = append(sequences, *sequence)
		entry["value"].(map[string]any)["stringValue"] = SequenceReference(sequence.SeqHash, sequence.Depth)
	}

	// Go json 默认转义 < > 等；用 Encoder+SetEscapeHTML(false) 对齐 Python ensure_ascii=False
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if encodeErr := encoder.Encode(node); encodeErr != nil {
		logger.Error(logComponent).Str("span_name", span.Name()).Err(encodeErr).
			Msg("otlp_codec: failed to encode span json")
		return nil, nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), sequences
}

// addressableAttributes 按 OTLP 文档序收集闭集命中的属性条目（原地可替换）。
// Python: content_addressing.py:209-243 addressable_attributes
func addressableAttributes(payload any) []map[string]any {
	root, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	var found []map[string]any
	resourceSpans, _ := root["resourceSpans"].([]any)
	for _, rs := range resourceSpans {
		rsMap, _ := rs.(map[string]any)
		scopeSpans, _ := rsMap["scopeSpans"].([]any)
		for _, ss := range scopeSpans {
			ssMap, _ := ss.(map[string]any)
			spans, _ := ssMap["spans"].([]any)
			for _, sp := range spans {
				spanMap, _ := sp.(map[string]any)
				attributes, _ := spanMap["attributes"].([]any)
				for _, attr := range attributes {
					attrMap, ok := attr.(map[string]any)
					if !ok {
						continue
					}
					key, _ := attrMap["key"].(string)
					if ADDRESSED_ATTRIBUTE_KEYS[key] {
						found = append(found, attrMap)
					}
				}
			}
		}
	}
	return found
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// b64ToHex 将 protobuf-JSON base64 标识转小写 hex；失败原样返回。
// Python: otlp_codec.py:_b64_to_hex
func b64ToHex(value string) string {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return value
	}
	return hex.EncodeToString(raw)
}

// fixHexIds 原地递归重写 node 中所有 OTLP 标识字段。
// Python: otlp_codec.py:_fix_hex_ids（dict 逐键 / list 逐项递归）
func fixHexIds(node any) {
	switch typed := node.(type) {
	case map[string]any:
		for key, value := range typed {
			if hexIDKeys[key] {
				if text, ok := value.(string); ok {
					typed[key] = b64ToHex(text)
				}
				continue
			}
			fixHexIds(value)
		}
	case []any:
		for _, item := range typed {
			fixHexIds(item)
		}
	}
}

// buildSpanProto 将只读 span 手工映射为 ExportTraceServiceRequest（单 span 信封）。
// 对齐 Python encode_spans + MessageToDict 的产物形状：resourceSpans → scopeSpans → spans。
func buildSpanProto(span sdktrace.ReadOnlySpan) *otlpcollectorpb.ExportTraceServiceRequest {
	traceID := span.SpanContext().TraceID()
	spanID := span.SpanContext().SpanID()
	protoSpan := &tracepb.Span{
		TraceId:                traceID[:],
		SpanId:                 spanID[:],
		TraceState:             traceStateText(span),
		Flags:                  uint32(span.SpanContext().TraceFlags()) << 8, // Python encode_spans: trace_flags << 8
		Name:                   span.Name(),
		Kind:                   spanKindProto(span.SpanKind()),
		StartTimeUnixNano:      uint64(span.StartTime().UnixNano()),
		EndTimeUnixNano:        uint64(span.EndTime().UnixNano()),
		Attributes:             attrsToProto(span.Attributes()),
		DroppedAttributesCount: uint32(span.DroppedAttributes()),
		Events:                 eventsToProto(span.Events()),
		DroppedEventsCount:     uint32(span.DroppedEvents()),
		Links:                  linksToProto(span.Links()),
		DroppedLinksCount:      uint32(span.DroppedLinks()),
		Status:                 statusToProto(span.Status()),
	}
	if parent := span.Parent(); parent.IsValid() {
		parentSpanID := parent.SpanID()
		protoSpan.ParentSpanId = parentSpanID[:]
	}
	return &otlpcollectorpb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: resourceToProto(span.Resource()),
			ScopeSpans: []*tracepb.ScopeSpans{{
				Scope: &commonpb.InstrumentationScope{
					Name:    span.InstrumentationScope().Name,
					Version: span.InstrumentationScope().Version,
				},
				Spans: []*tracepb.Span{protoSpan},
			}},
		}},
	}
}

// traceStateText 提取 tracestate 文本（空则空串，jsonpb 省略零值字段）。
func traceStateText(span sdktrace.ReadOnlySpan) string {
	return span.SpanContext().TraceState().String()
}

// spanKindProto 映射 otel SpanKind 到 proto 枚举（两套常量数值一致：0-5）。
func spanKindProto(kind trace.SpanKind) tracepb.Span_SpanKind {
	switch kind {
	case trace.SpanKindInternal:
		return tracepb.Span_SPAN_KIND_INTERNAL
	case trace.SpanKindServer:
		return tracepb.Span_SPAN_KIND_SERVER
	case trace.SpanKindClient:
		return tracepb.Span_SPAN_KIND_CLIENT
	case trace.SpanKindProducer:
		return tracepb.Span_SPAN_KIND_PRODUCER
	case trace.SpanKindConsumer:
		return tracepb.Span_SPAN_KIND_CONSUMER
	default:
		return tracepb.Span_SPAN_KIND_UNSPECIFIED
	}
}

// statusToProto 映射 span 状态；恒返回非 nil（UNSET 输出空对象，对齐 Python）。
func statusToProto(status sdktrace.Status) *tracepb.Status {
	protoStatus := &tracepb.Status{}
	switch status.Code {
	case codes.Ok:
		protoStatus.Code = tracepb.Status_STATUS_CODE_OK
	case codes.Error:
		protoStatus.Code = tracepb.Status_STATUS_CODE_ERROR
		if status.Description != "" {
			protoStatus.Message = status.Description
		}
	default: // codes.Unset
		protoStatus.Code = tracepb.Status_STATUS_CODE_UNSET
	}
	return protoStatus
}

// attrValueToProto 将单个属性值映射为 AnyValue（bool/int64/float64/string/切片五臂）。
func attrValueToProto(value attribute.Value) *commonpb.AnyValue {
	switch value.Type() {
	case attribute.BOOL:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: value.AsBool()}}
	case attribute.INT64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: value.AsInt64()}}
	case attribute.FLOAT64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: value.AsFloat64()}}
	case attribute.STRING:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value.AsString()}}
	case attribute.BOOLSLICE:
		values := make([]*commonpb.AnyValue, 0, len(value.AsBoolSlice()))
		for _, item := range value.AsBoolSlice() {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: item}})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	case attribute.INT64SLICE:
		values := make([]*commonpb.AnyValue, 0, len(value.AsInt64Slice()))
		for _, item := range value.AsInt64Slice() {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: item}})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	case attribute.FLOAT64SLICE:
		values := make([]*commonpb.AnyValue, 0, len(value.AsFloat64Slice()))
		for _, item := range value.AsFloat64Slice() {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: item}})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	case attribute.STRINGSLICE:
		values := make([]*commonpb.AnyValue, 0, len(value.AsStringSlice()))
		for _, item := range value.AsStringSlice() {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: item}})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	default: // attribute.INVALID
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: ""}}
	}
}

// attrsToProto 按原序映射属性键值对（Python protobuf 保序）。
func attrsToProto(attrs []attribute.KeyValue) []*commonpb.KeyValue {
	out := make([]*commonpb.KeyValue, 0, len(attrs))
	for _, kv := range attrs {
		out = append(out, &commonpb.KeyValue{
			Key:   string(kv.Key),
			Value: attrValueToProto(kv.Value),
		})
	}
	return out
}

// eventsToProto 映射 span 事件。
func eventsToProto(events []sdktrace.Event) []*tracepb.Span_Event {
	out := make([]*tracepb.Span_Event, 0, len(events))
	for _, event := range events {
		out = append(out, &tracepb.Span_Event{
			TimeUnixNano:           uint64(event.Time.UnixNano()),
			Name:                   event.Name,
			Attributes:             attrsToProto(event.Attributes),
			DroppedAttributesCount: uint32(event.DroppedAttributeCount),
		})
	}
	return out
}

// linksToProto 映射 span 链接。
func linksToProto(links []sdktrace.Link) []*tracepb.Span_Link {
	out := make([]*tracepb.Span_Link, 0, len(links))
	for _, link := range links {
		linkTraceID := link.SpanContext.TraceID()
		linkSpanID := link.SpanContext.SpanID()
		out = append(out, &tracepb.Span_Link{
			TraceId:                linkTraceID[:],
			SpanId:                 linkSpanID[:],
			TraceState:             traceStateOf(link.SpanContext),
			Flags:                  uint32(link.SpanContext.TraceFlags()),
			Attributes:             attrsToProto(link.Attributes),
			DroppedAttributesCount: uint32(link.DroppedAttributeCount),
		})
	}
	return out
}

// traceStateOf 提取任意 SpanContext 的 tracestate 文本（空则空串）。
func traceStateOf(sc trace.SpanContext) string {
	return sc.TraceState().String()
}

// resourceToProto 映射资源属性。
func resourceToProto(res *resource.Resource) *resourcepb.Resource {
	if res == nil {
		return &resourcepb.Resource{}
	}
	return &resourcepb.Resource{Attributes: attrsToProto(res.Attributes())}
}

// encodeReadableSpan 编码单 span 为一行 OTLP JSON（UTF-8、无缩进、无 HTML 转义）。
// Python: otlp_codec.py:_encode_readable_span——encode_spans → MessageToDict(枚举整数) → fix_hex_ids → dumps。
func encodeReadableSpan(span sdktrace.ReadOnlySpan) []byte {
	request := buildSpanProto(span)
	marshaler := jsonpb.Marshaler{EnumsAsInts: true}
	payload, err := marshaler.MarshalToString(request)
	if err != nil {
		// 防御性日志（规则 3.4）：序列化失败时丢弃该行但不中断导出链
		logger.Error(logComponent).Str("span_name", span.Name()).Err(err).
			Msg("otlp_codec: failed to marshal span")
		return nil
	}
	var node any
	if jsonErr := json.Unmarshal([]byte(payload), &node); jsonErr != nil {
		logger.Error(logComponent).Str("span_name", span.Name()).Err(jsonErr).
			Msg("otlp_codec: failed to re-parse marshaled span")
		return nil
	}
	fixHexIds(node)

	// Go json 默认转义 < > \u003c 等；用 Encoder+SetEscapeHTML(false) 对齐 Python ensure_ascii=False
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if encodeErr := encoder.Encode(node); encodeErr != nil {
		logger.Error(logComponent).Str("span_name", span.Name()).Err(encodeErr).
			Msg("otlp_codec: failed to encode span json")
		return nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// snapshotOf 冻结 span 当前状态：拷贝容器切片，身份字段沿用原值。
// Python: snapshot_readable_span——比编码便宜两个数量级，供延迟敏感线程先冻结后异步编码。
func snapshotOf(span sdktrace.ReadOnlySpan) sdktrace.ReadOnlySpan {
	attrs := make([]attribute.KeyValue, len(span.Attributes()))
	copy(attrs, span.Attributes())
	events := make([]sdktrace.Event, len(span.Events()))
	copy(events, span.Events())
	links := make([]sdktrace.Link, len(span.Links()))
	copy(links, span.Links())
	return &snapshotReadOnlySpan{
		ReadOnlySpan: span,
		attrs:        attrs,
		events:       events,
		links:        links,
	}
}
