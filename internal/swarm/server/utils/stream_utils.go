package utils

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	commonutils "github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// UsageAccumulator usage 累加器。
// Python: process_message_stream_impl 中的 usage_accumulator (line 4514-4979)
type UsageAccumulator struct {
	// InputTokens 输入 token 数
	InputTokens int
	// OutputTokens 输出 token 数
	OutputTokens int
	// TotalTokens 总 token 数
	TotalTokens int
	// InputCost 输入成本
	InputCost float64
	// OutputCost 输出成本
	OutputCost float64
	// TotalCost 总成本
	TotalCost float64
}

// payloadSeenKey 递归遍历的循环检测键。
// T-04：只用指针地址会让「同一底层数组的两个不同子切片」撞键（slice 的 Pointer()
// 返回首元素地址），加长度后二者可区分；map/pointer 的长度位固定为 0。
type payloadSeenKey struct {
	// ptr 地址（map/slice/pointer 的 Pointer()）
	ptr uintptr
	// length 切片长度（非切片为 0）
	length int
}

// FindOption FindInteractionPayloads 可选参数。
type FindOption struct {
	// MaxDepth 最大递归深度，默认 8
	MaxDepth int
}

// ParseStreamChunkOption ParseStreamChunk 的可选参数。
type ParseStreamChunkOption struct {
	// Stage 当 payload 中无 stage 字段时的回退值（对应 Python _stage）
	Stage string
}

// ──────────────────────────── 枚举 ────────────────────────────
// InteractionConverterFunc 交互转换函数，用于自定义 __interaction__ 类型 chunk 的解析逻辑。
// Python: 不同 adapter 对 interaction payload 的转换方式不同，
// 通过此函数参数实现多态，避免 utils 包依赖具体 adapter。
// 入参固定为已桥接的 interactions 列表（元素已由 PayloadToMap 收敛为 map），
// 对齐 Python `convert_interactions_to_ask_user_question(state_outputs: list)`；
// 用具体类型而不是 any，把「传单个对象/非列表」从运行时静默失败变成编译期错误。
type InteractionConverterFunc func(interactions []map[string]any) map[string]any

// ──────────────────────────── 导出函数 ────────────────────────────
// ParseStreamChunk 解析流式 chunk。
// Python: interface_deep._parse_stream_chunk(chunk, _has_streamed_content, _stage)
// 对应 Python 源码：interface_deep.py L4982-5276
//
// 处理 15+ 种 chunk.Type，返回 payload dict。
// converter 参数用于自定义 __interaction__ 类型的交互转换逻辑，
// 若 converter 为 nil，则 ParseInteractionPayload 回退为默认行为。
// hasStreamedContent 对齐 Python 的 _has_streamed_content，用于 answer 分支判断 chat.delta/chat.final。
func ParseStreamChunk(output *stream.OutputSchema, usage *UsageAccumulator, emittedAskUserIDs map[string]bool, converter InteractionConverterFunc, hasStreamedContent bool, opts ...ParseStreamChunkOption) map[string]any {
	if output == nil {
		return nil
	}

	var fallbackStage string
	if len(opts) > 0 {
		fallbackStage = opts[0].Stage
	}

	chunkType := output.Type
	// 桥接结构体 payload（ControllerOutputPayload）为 map，对齐 Python dict 语义；
	// 只断言 map 会让 task_loop 产出的 task_failed/task_completion 被整块丢弃。
	// T-03：结构体桥接失败时丢弃该 chunk 并记 Error。原实现把 nil 兜成空 map，
	// default 分支会输出 content="map[]" 的伪帧；Python 侧空 dict 走 **payload 展开，
	// 不会产出 content。
	payload, bridgeErr := PayloadToMapChecked(output.Payload)
	if bridgeErr != nil {
		logger.Error(logComponent).
			Err(bridgeErr).
			Str("chunk_type", chunkType).
			Msg("failed to bridge stream payload, dropping chunk")
		return nil
	}
	if payload == nil {
		payload = make(map[string]any)
	}

	// 注意：llm_usage/llm_reasoning/llm_output 三种类型在 ProcessMessageStreamImpl
	// 的 goroutine 中直接处理（需要跨 chunk 累加状态），不经过 ParseStreamChunk。

	switch chunkType {
	case "controller_output":
		// S-04: 对齐 Python — 先搜索 __interaction__，找到则解析
		// Python: stream_utils._parse_typed_chunk controller_output 分支
		// Python: interactions = _find_interaction_payloads(payload)
		// Python: if interactions: return _parse_interaction_payload(interactions)
		interactions := FindInteractionPayloads(payload)
		if len(interactions) > 0 {
			return parseControllerOutputInteractions(interactions, converter)
		}
		// 未找到 interaction，走 inner type 判断
		innerType, _ := payload["type"].(string)
		switch innerType {
		case "task_completion":
			return nil
		case "task_failed":
			// Python: 从 data 列表找 .text 字段
			errorMsg := "任务执行失败"
			if data, ok := payload["data"].([]any); ok {
				for _, item := range data {
					if m, ok := item.(map[string]any); ok {
						if text, ok := m["text"].(string); ok && text != "" {
							errorMsg = text
							break
						}
					}
				}
			}
			return map[string]any{
				"event_type": "chat.error",
				"error":      errorMsg,
			}
		default:
			return map[string]any{
				"event_type": "chat.delta",
				"content":    payload,
			}
		}

	case "content_chunk":
		// Python: L5033-5039: 空内容返回 nil
		content := ExtractStringFromPayload(payload, "content")
		if content == "" || strings.TrimSpace(content) == "" {
			return nil
		}
		return map[string]any{"event_type": "chat.delta", "content": content}

	case "llm_output":
		// Python: interface_deep.py:21161-21164（_parse_stream_chunk 的 parse 路径
		// 分支，供循环外消费方使用；循环内联版在 :20290 有跨块 flush 语义）
		content := ExtractStringFromPayload(payload, "content")
		if content == "" {
			return nil
		}
		return map[string]any{"event_type": "chat.delta", "content": content}

	case "llm_reasoning":
		// Python: interface_deep.py:21166-21172（content 或 output 字段）
		content := ExtractStringFromPayload(payload, "content")
		if content == "" {
			content = ExtractStringFromPayload(payload, "output")
		}
		if content == "" {
			return nil
		}
		return map[string]any{"event_type": "chat.reasoning", "content": content}

	case "answer":
		// Python: interface_deep._parse_stream_chunk L5041-5066
		if payload["result_type"] == "error" {
			// M-02: 默认消息对齐 Python "未知错误"
			errorMsg := ExtractStringFromPayload(payload, "output")
			if errorMsg == "" {
				errorMsg = "未知错误"
			}
			return map[string]any{
				"event_type": "chat.error",
				"error":      errorMsg,
			}
		}
		var content string
		var isChunked bool
		if output, ok := payload["output"].(map[string]any); ok {
			content, _ = output["output"].(string)
			isChunked, _ = output["chunked"].(bool)
		} else {
			content = commonutils.PyText(payload["output"])
		}
		if content == "" || strings.TrimSpace(content) == "" {
			return nil
		}
		if hasStreamedContent && !isChunked {
			return map[string]any{"event_type": "chat.final", "content": content}
		}
		if isChunked {
			return map[string]any{"event_type": "chat.delta", "content": content}
		}
		return map[string]any{"event_type": "chat.final", "content": content}

	case "chat.symphony_status":
		// Python: interface_deep.py:21374-21380 原样展开 payload；
		// Go PayloadToMapChecked 已把非法 payload 在入口丢弃并记日志。
		statusResult := map[string]any{"event_type": "chat.symphony_status"}
		for k, v := range payload {
			statusResult[k] = SerializeValue(v)
		}
		statusResult["event_type"] = "chat.symphony_status"
		return statusResult

	case "tool_call":
		// Python: L5068-5072
		toolInfo := payload
		if sub, ok := payload["tool_call"].(map[string]any); ok {
			toolInfo = sub
		}
		// 原样透传，对齐 Python interface_deep._parse_stream_chunk 的 tool_call 分支
		// （只取 payload["tool_call"]，不做任何字段过滤）。
		// 历史：S-47/S-48 曾在此丢弃"增量碎片"（name/id 双空、arguments 不是合法 JSON）。
		// 根因其实是模型客户端的增量帧没有被合并（17b55eb8 用 ToolCallDeltaOptions 修复），
		// 合并修好后碎片到不了事件层，而"arguments 非合法 JSON"这条守卫会把
		// 模型输出单引号/尾逗号/被截断的**合法调用**整条吞掉，前端表现为
		// "有 tool_result 没有 tool_call 卡片"。防线已下沉到合并层单测。
		return map[string]any{
			"event_type": "chat.tool_call",
			"tool_call":  toolInfo,
		}

	case "tool_update":
		// Python: L5074-5087: 提取 tool_update 子对象
		var updatePayload map[string]any
		if sub, ok := payload["tool_update"].(map[string]any); ok {
			updatePayload = sub
		} else {
			updatePayload = map[string]any{"content": commonutils.PyText(payload["tool_update"])}
		}
		ret := map[string]any{"event_type": "chat.tool_update"}
		for k, v := range updatePayload {
			ret[k] = v
		}
		return ret

	case "tool_result":
		// Python: L5089-5116: 提取 tool_result 子对象 + 字段映射
		resultInfo := payload
		if sub, ok := payload["tool_result"].(map[string]any); ok {
			resultInfo = sub
		}
		// 对齐 Python result_info.get("result", str(result_info))：
		// 键存在即采用（空串也是合法结果——工具执行失败时 result 就是 ""），
		// 只有键缺失才回退整体字符串。此前按"空串"回退，导致失败工具的结果
		// 被渲染成 map[result: tool_call_id:… tool_name:…]，把内部结构泄漏到前端。
		resultVal := ""
		if rawResult, ok := resultInfo["result"]; ok {
			if s, isString := rawResult.(string); isString {
				resultVal = s
			} else {
				resultVal = commonutils.PyText(rawResult)
			}
		} else {
			resultVal = commonutils.PyText(resultInfo)
		}
		result := map[string]any{
			"result": resultVal,
		}
		// tool_name: 优先 tool_name，回退 name
		if tn, ok := resultInfo["tool_name"].(string); ok && tn != "" {
			result["tool_name"] = tn
		} else if n, ok := resultInfo["name"].(string); ok {
			result["tool_name"] = n
		}
		// tool_call_id: 优先 tool_call_id，回退 toolCallId
		if tcid, ok := resultInfo["tool_call_id"].(string); ok && tcid != "" {
			result["tool_call_id"] = tcid
		} else if tcid2, ok := resultInfo["toolCallId"].(string); ok {
			result["tool_call_id"] = tcid2
		}
		// raw_output: 优先 raw_output，回退 rawOutput
		if ro, ok := resultInfo["raw_output"]; ok {
			result["raw_output"] = ro
		} else if ro2, ok := resultInfo["rawOutput"]; ok {
			result["raw_output"] = ro2
		}
		// 字段并集：interface_deep.py:21239-21285（含 error/reviewer_metadata）
		// + stream_utils.py:460-490；raw_output 已保留（planned_graph 在其内）。
		for _, key := range []string{
			"rendered_result", "success", "status", "is_error", "error",
			"summary", "reviewer_metadata", "graph_status", "graph_build",
			"direct_display", "display_format", "mermaid",
		} {
			if v, exists := resultInfo[key]; exists {
				result[key] = v
			}
		}
		ret := map[string]any{"event_type": "chat.tool_result"}
		for k, v := range result {
			ret[k] = v
		}
		return ret

	case "error":
		// Python: L5118-5124
		errorMsg := ExtractStringFromPayload(payload, "error")
		if errorMsg == "" {
			errorMsg = commonutils.PyText(payload)
		}
		return map[string]any{
			"event_type": "chat.error",
			"error":      errorMsg,
		}

	case "thinking":
		// Python: L5126-5131: processing_status 而非 thinking
		return map[string]any{
			"event_type":    "chat.processing_status",
			"is_processing": true,
			"current_task":  "thinking",
		}

	case "todo.updated":
		// Python: L5133-5135: 提取 todos 列表。
		// Python 的 list 不携带元素类型，payload["todos"] 直接可用；Go 里同一字段
		// 可能是 []any（JSON 反序列化）或 []map[string]any（formatTodosForFrontend
		// 直接构造），只断言 []any 会让后者被兜成空列表——前端任务栏因此永远
		// 显示「暂无任务」（2026-11-03 修复）。
		todos, ok := ExtractAnySliceFromPayload(payload, "todos")
		if !ok {
			logger.Warn(logComponent).
				Str("event_type", "todo.updated").
				Str("key", "todos").
				Str("actual_type", fmt.Sprintf("%T", payload["todos"])).
				Msg("todo.updated todos type assertion failed, using empty list")
			todos = []any{}
		}
		return map[string]any{
			"event_type": "todo.updated",
			"todos":      todos,
		}

	case "context.usage":
		// 载荷是 context-usage.v1 快照（usage.BuildSnapshot），必须整份展开：
		// 前端 parseContextUsageSnapshot 会校验 schema_version/phase/request_id/
		// product_session_id/context_window/parts，缺一项整条丢弃。
		// 旧实现只透传 {rate, context_max, tokens_used}，快照切换后三个键恒为 0，
		// 上下文指示器因此彻底失效（2026-11-06 修）。
		result := map[string]any{"event_type": "context.usage"}
		for k, v := range payload {
			result[k] = SerializeValue(v)
		}
		result["event_type"] = "context.usage" // 确保 event_type 正确
		return result

	case "context.compression_state":
		// M-01: 对齐 Python — payload 所有键展开到顶层（不再只提取 5 个固定字段）
		// Python: interface_deep._parse_stream_chunk L5147-5157
		result := map[string]any{"event_type": "context.compression_state"}
		// T-02：使用函数开头已桥接的 payload。原先对 output.Payload 做裸类型断言，
		// 结构体 payload 断言失败后只剩 event_type，压缩状态字段全丢。
		for k, v := range payload {
			result[k] = SerializeValue(v)
		}
		result["event_type"] = "context.compression_state" // 确保 event_type 正确
		return result

	case "ask_user_question":
		// S-05: 对齐 Python — payload 展开到顶层而非嵌套
		// Python: interface_deep._parse_stream_chunk L5159-5163
		requestID, _ := payload["request_id"].(string)
		if requestID != "" && emittedAskUserIDs[requestID] {
			return nil // 去重：已发送过的 ask_user
		}
		if requestID != "" {
			emittedAskUserIDs[requestID] = true
		}
		result := map[string]any{
			"event_type": "chat.ask_user_question",
		}
		for k, v := range payload {
			result[k] = SerializeValue(v)
		}
		return result

	case "__interaction__":
		// S-03: 对齐 Python — 先检查 activate_confirm，再走 converter
		// Python: interface_deep._parse_stream_chunk L5165-5179
		return ParseInteractionPayload(payload, converter)

	case "message":
		// S-04: 对齐 Python — harness.message 事件
		// Python: interface_deep._parse_stream_chunk L5182-5208
		content := ExtractStringFromPayload(payload, "content")
		if content == "" {
			content = commonutils.PyText(payload["content"])
		}
		if content == "" {
			content = commonutils.PyText(payload)
		}
		stage := ExtractStringFromPayload(payload, "stage")
		if stage == "" {
			stage = fallbackStage
		}
		result := map[string]any{
			"event_type": "harness.message",
			"content":    content,
			"stage":      stage,
		}
		// 透传 stages/pipeline/metadata
		if stages, ok := payload["stages"]; ok {
			result["stages"] = stages
		}
		if pipeline, ok := payload["pipeline"]; ok {
			result["pipeline"] = pipeline
		}
		if metadata, ok := payload["metadata"]; ok {
			result["metadata"] = metadata
		}
		return result

	case "stage_result":
		// S-04: 对齐 Python — harness.stage_result 事件
		// Python: interface_deep._parse_stream_chunk L5211-5227
		if _, ok := payload["stage"]; !ok && len(payload) == 0 {
			return nil
		}
		stage := ExtractStringFromPayload(payload, "stage")
		if stage == "" {
			stage = fallbackStage
		}
		return map[string]any{
			"event_type":      "harness.stage_result",
			"stage":           stage,
			"status":          ExtractStringFromPayload(payload, "status"),
			"error":           ExtractStringFromPayload(payload, "error"),
			"messages":        payload["messages"],
			"metrics":         payload["metrics"],
			"scope":           ExtractStringFromPayload(payload, "scope"),
			"parent_stage":    ExtractStringFromPayload(payload, "parent_stage"),
			"extension_stage": ExtractStringFromPayload(payload, "extension_stage"),
			"extension_name":  ExtractStringFromPayload(payload, "extension_name"),
			"task_id":         ExtractStringFromPayload(payload, "task_id"),
		}

	case "extension_ready":
		// S-04: 对齐 Python — harness.extension_ready 事件
		// Python: interface_deep._parse_stream_chunk L5230-5243
		return map[string]any{
			"event_type":             "harness.extension_ready",
			"extension_name":         ExtractStringFromPayload(payload, "extension_name"),
			"runtime_path":           ExtractStringFromPayload(payload, "runtime_path"),
			"session_runtime_path":   ExtractStringFromPayload(payload, "session_runtime_path"),
			"extension_runtime_path": ExtractStringFromPayload(payload, "extension_runtime_path"),
			"config_path":            ExtractStringFromPayload(payload, "config_path"),
			"runtime_extensions":     payload["runtime_extensions"],
			"verify_report":          payload["verify_report"],
			"components_summary":     payload["components_summary"],
		}

	case "harness_session_finished":
		// S-04: 对齐 Python — harness.session_finished 事件
		// Python: interface_deep._parse_stream_chunk L5245-5258
		if len(payload) > 0 {
			isTerminal := true
			if v, ok := payload["is_terminal"].(bool); ok {
				isTerminal = v
			}
			return map[string]any{
				"event_type":    "harness.session_finished",
				"pipeline":      ExtractStringFromPayload(payload, "pipeline"),
				"status":        ExtractStringFromPayload(payload, "status"),
				"results_count": ExtractIntFromPayload(payload, "results_count"),
				"is_terminal":   isTerminal,
			}
		}
		return map[string]any{
			"event_type":  "harness.session_finished",
			"status":      "success",
			"is_terminal": true,
		}

	case "activate_testing_guide":
		// S-04: 对齐 Python — chat.delta 事件
		// Python: interface_deep._parse_stream_chunk L5261-5266
		text := ExtractStringFromPayload(payload, "text")
		if text == "" {
			return nil
		}
		return map[string]any{"event_type": "chat.delta", "content": text}

	default:
		// Python: L5268-5276: payload 是 dict 时检查 traceId/invokeId
		if len(payload) > 0 {
			// 跳过含 traceId/invokeId 的内部帧
			if _, ok := payload["traceId"]; ok {
				return nil
			}
			if _, ok := payload["invokeId"]; ok {
				return nil
			}
			// team 命名空间事件直传
			if innerEventType, ok := payload["event_type"].(string); ok {
				if strings.HasPrefix(innerEventType, "team.") {
					result := map[string]any{}
					for k, v := range payload {
						result[k] = SerializeValue(v)
					}
					return result
				}
				// chat.tracer_agent 特殊处理（对齐 Python: _serialize_chunk_recursive 递归序列化）
				if innerEventType == "chat.tracer_agent" {
					result := map[string]any{"event_type": "chat." + chunkType}
					for k, v := range payload {
						result[k] = serializeChunkRecursive(v)
					}
					return result
				}
			}
			// 其他事件：透传所有键（对齐 Python: **{k: _serialize_value(v) for k, v in payload.items()}）
			result := map[string]any{"event_type": "chat." + chunkType}
			for k, v := range payload {
				result[k] = SerializeValue(v)
			}
			// 保留空白内容过滤
			content := ""
			if c, ok := result["content"].(string); ok && c != "" {
				content = c
			}
			if content == "" {
				if o, ok := result["output"].(string); ok && o != "" {
					content = o
				}
			}
			if content == "" || strings.TrimSpace(content) == "" {
				return nil
			}
			return result
		}
		// payload 为空 → 作为 content
		return map[string]any{
			"event_type": "chat." + chunkType,
			"content":    commonutils.PyText(payload),
		}
	}
}

// ParseActivateConfirm 识别并转换 activate_confirm 交互载荷。
// M-04：仓库原有三份近乎相同的实现（本文件 ParseInteractionPayload、
// parseControllerOutputInteractions，以及 adapter 包的 parseInteractionPayloadUtils），
// 其中 parseControllerOutputInteractions 那份键名与事件名双错（查 m["__interaction__"]、
// 返回 interaction.activate_confirm），导致真实信封永不命中、即便命中也没有消费端。
// 此处收口为唯一实现，三处调用点共用。
// Python: stream_utils.py:356-372 / interface_deep.py:5166-5183
// 返回 (事件 map, 是否命中)。
func ParseActivateConfirm(m map[string]any) (map[string]any, bool) {
	if m == nil || m["interaction_type"] != "activate_confirm" {
		return nil, false
	}
	extRuntimePath := ExtractStringFromPayload(m, "extension_runtime_path")
	if extRuntimePath == "" {
		extRuntimePath = ExtractStringFromPayload(m, "runtime_path")
	}
	options := []string{"accept", "reject"}
	if opts, ok := m["options"].([]any); ok && len(opts) > 0 {
		options = make([]string, 0, len(opts))
		for _, o := range opts {
			if s, ok := o.(string); ok {
				options = append(options, s)
			}
		}
	}
	return map[string]any{
		"event_type":             "harness.activate_interaction",
		"interaction_type":       "activate_confirm",
		"interaction_id":         ExtractStringFromPayload(m, "interaction_id"),
		"extension_name":         ExtractStringFromPayload(m, "extension_name"),
		"runtime_path":           ExtractStringFromPayload(m, "runtime_path"),
		"session_runtime_path":   ExtractStringFromPayload(m, "session_runtime_path"),
		"extension_runtime_path": extRuntimePath,
		"options":                options,
	}, true
}

// ParseInteractionPayload 解析 __interaction__ 类型的 payload。
// Python: interface_deep._parse_stream_chunk L5165-5179
// 先检查 activate_confirm 交互类型（返回 harness.activate_interaction 事件），
// 否则委托 converter 进行交互转换；
// 若 converter 为 nil，回退为默认行为，直接返回 chat.interaction 事件。
func ParseInteractionPayload(payload map[string]any, converter InteractionConverterFunc) map[string]any {
	// 先检查 activate_confirm（唯一实现见 ParseActivateConfirm）
	if event, ok := ParseActivateConfirm(payload); ok {
		return event
	}
	if converter != nil {
		// Python: interface_deep.py L5179 → convert_interactions_to_ask_user_question([payload])
		// 必须包成列表：converter 契约是「interactions 列表」，直接传单个对象会让
		// 列表归一化失败、交互事件静默丢失
		return converter([]map[string]any{payload})
	}
	return map[string]any{
		"event_type":  "chat.interaction",
		"interaction": payload,
	}
}

// AccumulateUsage 累加 llm_usage chunk 的用量。
// Python: interface_deep.py L4723-4736
//
//	usage_meta = chunk.payload.get("usage_metadata", {})
//	usage_accumulator[token] += usage_meta.get(token, 0)
//
// 生产端 llm_usage（react_model_call.go）写的是嵌套形状
// {"usage_metadata": {...}, "result_type": "answer"}；payload 顶层没有 token 键，
// 因此必须读嵌套，否则累加值恒为 0、chat.usage_summary 被
// usage.TotalTokens > 0 门禁整条吞掉（2026-11-03 集成用例
// SessionUsageIsolationSuite 锁定）。usage_metadata 既可能是 map（JSON 往返后），
// 也可能是 *llmschema.UsageMetadata（内存直传），统一走 PayloadToMap 桥接。
func AccumulateUsage(usage *UsageAccumulator, payload map[string]any) {
	if payload == nil || usage == nil {
		return
	}
	nested, ok := payload["usage_metadata"]
	if !ok || nested == nil {
		return
	}
	source := PayloadToMap(nested)
	if source == nil {
		return
	}
	usage.InputTokens += ExtractIntFromPayload(source, "input_tokens")
	usage.OutputTokens += ExtractIntFromPayload(source, "output_tokens")
	usage.TotalTokens += ExtractIntFromPayload(source, "total_tokens")
	usage.InputCost += ExtractFloatFromPayload(source, "input_cost")
	usage.OutputCost += ExtractFloatFromPayload(source, "output_cost")
	usage.TotalCost += ExtractFloatFromPayload(source, "total_cost")
}

// ExtractStringFromPayload 从 payload 提取字符串值。
func ExtractStringFromPayload(payload map[string]any, key string) string {
	v, ok := payload[key]
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

// ExtractIntFromPayload 从 payload 提取整数值。
func ExtractIntFromPayload(payload map[string]any, key string) int {
	v, ok := payload[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		logger.Warn(logComponent).
			Str("key", key).
			Str("actual_type", fmt.Sprintf("%T", v)).
			Msg("ExtractIntFromPayload type assertion failed, using default 0")
		return 0
	}
}

// ExtractFloatFromPayload 从 payload 提取浮点数值。
func ExtractFloatFromPayload(payload map[string]any, key string) float64 {
	v, ok := payload[key]
	if !ok {
		return 0
	}
	switch f := v.(type) {
	case float64:
		return f
	case int:
		return float64(f)
	default:
		logger.Warn(logComponent).
			Str("key", key).
			Str("actual_type", fmt.Sprintf("%T", v)).
			Msg("ExtractFloatFromPayload type assertion failed, using default 0")
		return 0
	}
}

// ExtractAnySliceFromPayload 从 payload 提取列表字段，收敛为 []any。
// payload 里的 list 在进程内有两种形态：
//   - []any：JSON 反序列化产物（跨进程 chunk、落盘重放、测试夹具）；
//   - []map[string]any：业务代码直接构造（todo.updated 的 todos 由
//     stream_event_emit.formatTodosForFrontend 产出）。
//
// 只断言 []any 会把后者整块吞成空列表（前端右侧任务栏「永远暂无任务」）；
// 只断言 []map[string]any 又会让前者塌陷。两条路径都真实存在，故两者都接受。
// 返回 ok=false 表示键存在、值非 nil，但不是上述两种形态——调用方据此记
// Warn，避免再次静默降级为空列表。
func ExtractAnySliceFromPayload(payload map[string]any, key string) ([]any, bool) {
	v, ok := payload[key]
	if !ok || v == nil {
		return []any{}, true
	}
	switch items := v.(type) {
	case []any:
		return items, true
	case []map[string]any:
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

// SerializeValue 将非 JSON 原生值序列化为前端安全的 payload。
// Python: _serialize_value(value) (stream_utils.py L472-483)
func SerializeValue(value any) any {
	switch v := value.(type) {
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return v
	}
}

// FindInteractionPayloads 递归搜索 __interaction__ 载荷。
// Python: _find_interaction_payloads(obj, _depth=0, _seen=None) (stream_utils.py L378-432)
//
// 两种命中特征（与 Python 一致）：
//   - `type == "__interaction__"` → 返回其 payload
//   - `event_type == "chat.ask_user_question"` → 还原成 {id, value:{questions}}
//
// 信封形态的来源（为何 controller_output 里会有 interaction）：Python
// `workflow_task_executor._handle_interruption`（workflow_task_executor.py L192-235）
// 在写独立 `__interaction__` chunk 之后，又把同一个 chunk 放进
// `WorkflowOutput.result`，随 `ControllerOutputPayload.data=[JsonDataFrame(...)]`
// 一起作为 task_interaction 事件携带；适配器因此需要从信封里把它挖出来。
// Go 现状：`application/workflow_agent` 层尚未移植（internal/openuapclaw/core/workflow 仅
// base.go），故当前没有生产者会产出信封形态；本函数保留为移植后的对齐点，
// 届时无需再改消费端。不要当作死代码删除。
func FindInteractionPayloads(obj any, opts ...FindOption) []any {
	// T-01：MaxDepth 原先被丢弃、实现里硬编码 8。改为真正生效，未传或非正时
	// 沿用 defaultInteractionMaxDepth（与桥接摊平递归同源）。
	maxDepth := defaultInteractionMaxDepth
	if len(opts) > 0 && opts[0].MaxDepth > 0 {
		maxDepth = opts[0].MaxDepth
	}
	return findInteractionPayloadsRecursive(obj, 0, maxDepth, nil)
}

// FindInteractionPayload 返回第一个匹配的 __interaction__ 载荷。
// Python: _find_interaction_payload(obj) (stream_utils.py L435-443)
func FindInteractionPayload(obj any, opts ...FindOption) any {
	matches := FindInteractionPayloads(obj, opts...)
	if len(matches) == 0 {
		return nil
	}
	return matches[0]
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// serializeChunkRecursive 递归序列化嵌套 dict/list（对齐 Python: _serialize_chunk_recursive）。
// Python: stream_utils._serialize_chunk_recursive(v) — 对 dict/list 递归调用 _serialize_value
func serializeChunkRecursive(v any) any {
	switch val := v.(type) {
	case map[string]any:
		result := make(map[string]any, len(val))
		for k, v2 := range val {
			result[k] = serializeChunkRecursive(v2)
		}
		return result
	case []any:
		result := make([]any, len(val))
		for i, v2 := range val {
			result[i] = serializeChunkRecursive(v2)
		}
		return result
	default:
		return SerializeValue(val)
	}
}

// strValAny 按顺序取第一个命中的字符串值（用于兼容 Go 结构体无 tag 时的大写键名）。
func strValAny(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s
		}
	}
	return ""
}

// findInteractionPayloadsRecursive 递归搜索 __interaction__ 载荷。
// Python: _find_interaction_payloads 内部递归逻辑 (stream_utils.py L378-432)
//
// 与 Python 的差异补偿：Python 用 `getattr(obj, "type")` 直接读对象属性，
// Go 的结构体必须先桥接成 map，因此非 map/slice 的值（结构体及其指针）走
// PayloadToMap 后再递归。另外 Go 结构体若缺 json tag，桥接后键名保持大写
// （如 stream.OutputSchema 的 Type/Payload），故 type/Type 两种键名都认。
func findInteractionPayloadsRecursive(obj any, depth, maxDepth int, seen map[payloadSeenKey]bool) []any {
	if obj == nil || depth > maxDepth {
		return nil
	}
	// 循环检测：map/slice/ptr 取地址作 seen 标记。
	// T-04：键必须带长度——slice 的 Pointer() 返回「底层数组首元素地址」，同一数组的
	// 两个不同子切片会撞键、被误判成已访问而漏检（Python 用 id(obj)，不会撞）。
	rv := reflect.ValueOf(obj)
	if rv.Kind() == reflect.Map || rv.Kind() == reflect.Slice || rv.Kind() == reflect.Pointer {
		key := payloadSeenKey{ptr: rv.Pointer()}
		if rv.Kind() == reflect.Slice {
			key.length = rv.Len()
		}
		if seen == nil {
			seen = make(map[payloadSeenKey]bool)
		}
		if seen[key] {
			return nil
		}
		seen[key] = true
	}

	switch v := obj.(type) {
	case map[string]any:
		// Python: getattr(obj, "type") / obj.get("type")；无 tag 结构体桥接后是 "Type"
		if strValAny(v, "type", "Type") == "__interaction__" {
			if payload, ok := v["payload"]; ok {
				return []any{payload}
			}
			// 无 tag 结构体（如 stream.OutputSchema）桥接后键名为 "Payload"
			return []any{v["Payload"]}
		}
		if strValAny(v, "event_type", "EventType") == "chat.ask_user_question" {
			return []any{map[string]any{
				"id":    v["request_id"],
				"value": map[string]any{"questions": v["questions"]},
			}}
		}
		var found []any
		// T-01：Python 的 dict 保插入序，Go 的 map 无序；按 key 排序遍历保证
		// 「多个 interaction 同时存在时命中第一个」是确定行为。
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			found = append(found, findInteractionPayloadsRecursive(v[k], depth+1, maxDepth, seen)...)
		}
		return found
	case []any:
		// 切片本身有序（插入序），无需排序
		var found []any
		for _, val := range v {
			found = append(found, findInteractionPayloadsRecursive(val, depth+1, maxDepth, seen)...)
		}
		return found
	case []map[string]any:
		var found []any
		for _, val := range v {
			found = append(found, findInteractionPayloadsRecursive(val, depth+1, maxDepth, seen)...)
		}
		return found
	default:
		// Python: hasattr(obj, "type") 与 model_dump / 属性兜底分支；
		// Go 等价：结构体先桥接为 map 再递归（非结构体由 PayloadToMap 返回 nil）
		if m := PayloadToMap(obj); m != nil {
			return findInteractionPayloadsRecursive(m, depth+1, maxDepth, seen)
		}
		return nil
	}
}

// parseControllerOutputInteractions 解析 controller_output 中发现的 __interaction__ 载荷列表。
// Python: stream_utils._parse_interaction_payload(interactions)
//
// 先检查是否存在 activate_confirm 类型（返回 interaction.activate_confirm 事件），
// 否则委托 converter 进行交互转换；若 converter 为 nil，回退为默认行为。
func parseControllerOutputInteractions(interactions []any, converter InteractionConverterFunc) map[string]any {
	// M-04: 对齐 Python _parse_interaction_payload — 遍历 interactions 检查 activate_confirm。
	// 原实现查 m["__interaction__"]（那是 chunk 类型标记，不是载荷字段），且返回的
	// interaction.activate_confirm 事件全仓零消费端；现统一委托 ParseActivateConfirm。
	// 元素统一桥接为 map（producer 可能给 map，也可能给结构体）。
	bridged := PayloadsToMaps(interactions)
	for _, m := range bridged {
		if event, ok := ParseActivateConfirm(m); ok {
			return event
		}
	}
	// 默认：委托 converter 转为 ask_user_question
	// Python: return convert_interactions_to_ask_user_question(interactions)
	if converter != nil {
		return converter(bridged)
	}
	return map[string]any{
		"event_type":  "chat.interaction",
		"interaction": bridged,
	}
}
