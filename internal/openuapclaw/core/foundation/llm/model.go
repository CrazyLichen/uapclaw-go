package llm

import (
	"context"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionLike 会话最小接口，用于 BuildKVCacheInvokeKwargs 获取 session_id。
// Python: Model.build_kv_cache_invoke_kwargs() 中 session.get_session_id()
type SessionLike interface {
	// GetSessionID 返回会话唯一标识。
	GetSessionID() string
}

// Model 统一 LLM 调用入口（门面模式）。
// 职责：
//  1. 根据 ModelClientConfig 创建 BaseModelClient 实例
//  2. 在 Invoke/Stream 前后触发 CallbackFramework 回调事件
//  3. 对外暴露统一的 LLM 调用接口
//
// Python: openjiuwen/core/foundation/llm/model.py (Model)
//
// 使用方式：
//
//	示例: model, err := NewModel(clientConfig, modelConfig)
//	示例: result, err := model.Invoke(ctx, messages, opts...)
type Model struct {
	// ModelConfig 模型请求配置
	ModelConfig *llmschema.ModelRequestConfig
	// ClientConfig 模型客户端配置
	ClientConfig *llmschema.ModelClientConfig
	// client 底层模型客户端
	client model_clients.BaseModelClient
	// callbackFramework 回调框架实例
	callbackFramework *callback.CallbackFramework
}

// ModelOption Model 构造选项函数。
type ModelOption func(*Model)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

// streamDrainTimeout 流异常路径排空内层通道的最长等待。
// 正常客户端收到 cancel 后即关闭通道，排空是毫秒级；这里是兜底：
// 若某客户端忽略 ctx 又不停发，裸排空会永久挂住消费方。
var streamDrainTimeout = 2 * time.Second

// ──────────────────────────── 导出函数 ────────────────────────────

// NewModel 创建 Model 实例。
// Python: Model.__init__(model_client_config, model_config)
//
// 创建流程：
//  1. 校验 clientConfig 非空
//  2. 调用 CreateModelClient 创建底层客户端
//  3. 关联 CallbackFramework（默认使用全局实例）
func NewModel(
	clientConfig *llmschema.ModelClientConfig,
	modelConfig *llmschema.ModelRequestConfig,
	opts ...ModelOption,
) (*Model, error) {
	if clientConfig == nil {
		return nil, exception.NewBaseError(
			exception.NewStatusCode("MODEL_SERVICE_CONFIG_ERROR", 181002, ""),
			exception.WithMsg("模型客户端配置为空"),
		)
	}

	// 创建底层客户端
	client, err := model_clients.CreateModelClient(clientConfig, modelConfig)
	if err != nil {
		return nil, err
	}

	m := &Model{
		ModelConfig:       modelConfig,
		ClientConfig:      clientConfig,
		client:            client,
		callbackFramework: callback.GetCallbackFramework(),
	}

	// 应用选项
	for _, opt := range opts {
		opt(m)
	}

	return m, nil
}

// WithCallbackFramework 设置自定义回调框架实例。
func WithCallbackFramework(fw *callback.CallbackFramework) ModelOption {
	return func(m *Model) { m.callbackFramework = fw }
}

// WithClient 设置自定义底层客户端（主要用于测试注入 mock）。
func WithClient(client model_clients.BaseModelClient) ModelOption {
	return func(m *Model) { m.client = client }
}

// Invoke 非流式调用 LLM。
// Python: Model.invoke()
// 执行顺序：① transform_io input → ② emit_before → client.Invoke → ③ transform_io output → ④ emit_after
func (m *Model) Invoke(
	ctx context.Context,
	messages model_clients.MessagesParam,
	opts ...model_clients.InvokeOption,
) (*llmschema.AssistantMessage, error) {
	// Python: model.py L166 with LlmCallScope(unified_completion=True):
	// 作用域覆盖 transform_io → emit_before → client → emit_after 全程，
	// 保证每步触发的回调都能取到本次调用的 ID（spec 17.1a）。
	ctx, scopeDone := EnterCallScope(ctx, true)
	defer scopeDone()

	// 提取参数用于事件数据
	params := model_clients.NewInvokeParams(opts...)
	modelName := m.resolveModelName(params.Model)
	fw := m.callbackFramework
	// 字面量构造的 Model（测试/探测复印件）可能未关联回调框架：兜底回退全局
	// 单例，避免 nil receiver panic。Python: Model 始终持有全局 framework。
	if fw == nil {
		fw = callback.GetCallbackFramework()
	}

	// ① transform_io 输入变换（对齐 Python transform_io 的 input_fn）
	if transformed := fw.TransformLLMIOInput(ctx, callback.LLMInvokeInput, messages); transformed != nil {
		if v, ok := transformed.(model_clients.MessagesParam); ok {
			messages = v
		} else {
			logger.Warn(logComponent).
				Str("event", "TransformLLMIOInput").
				Str("expected", "MessagesParam").
				Str("actual", fmt.Sprintf("%T", transformed)).
				Msg("TransformIO return type mismatch, using original input")
		}
	}

	// ② emit_before: 触发 callback.LLMInvokeInput 事件（调用前）
	_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
		Event:         callback.LLMInvokeInput,
		ModelName:     modelName,
		ModelProvider: m.ClientConfig.ClientProvider,
		IsStream:      false,
		Messages:      messages,
		Extra: map[string]any{
			"model_config":        m.ModelConfig,
			"model_client_config": m.ClientConfig,
		},
	})

	// 调用底层客户端
	result, err := m.client.Invoke(ctx, messages, opts...)
	if err != nil {
		// 触发 callback.LLMCallError 事件
		_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
			Event:         callback.LLMCallError,
			ModelName:     modelName,
			ModelProvider: m.ClientConfig.ClientProvider,
			IsStream:      false,
			Messages:      messages,
			Error:         err,
			Extra: map[string]any{
				"model_config":        m.ModelConfig,
				"model_client_config": m.ClientConfig,
			},
		})
		return nil, err
	}

	// ③ transform_io 输出变换（对齐 Python transform_io 的 output_fn）
	if transformed := fw.TransformLLMIOOutput(ctx, callback.LLMInvokeOutput, result); transformed != nil {
		if v, ok := transformed.(*llmschema.AssistantMessage); ok {
			result = v
		} else {
			logger.Warn(logComponent).
				Str("event", "TransformLLMIOOutput").
				Str("expected", "*AssistantMessage").
				Str("actual", fmt.Sprintf("%T", transformed)).
				Msg("TransformIO return type mismatch, using original output")
		}
	}

	// ④ emit_after: 触发 callback.LLMInvokeOutput 事件（调用后）
	eventData := &callback.LLMCallEventData{
		Event:         callback.LLMInvokeOutput,
		ModelName:     modelName,
		ModelProvider: m.ClientConfig.ClientProvider,
		IsStream:      false,
		Response:      result,
		Extra: map[string]any{
			"model_config":        m.ModelConfig,
			"model_client_config": m.ClientConfig,
		},
	}
	if result != nil && result.UsageMetadata != nil {
		eventData.Usage = result.UsageMetadata
	}
	_ = fw.TriggerLLM(ctx, eventData)

	return result, nil
}

// Stream 流式调用 LLM。
// Python: Model.stream()
// 执行顺序：① transform_io input → ② emit_before → client.Stream → per-item { ③ transform_io output → ④ emit_after }
//
// Python: 装饰器链：
//
//	Python: fn = _fw.emit_before(LLM_STREAM_INPUT)(fn)
//	Python: fn = _fw.transform_io(LLM_STREAM_INPUT, LLM_STREAM_OUTPUT)(fn)
//	Python: fn = _fw.emit_after(LLM_STREAM_OUTPUT, item_key="result")(fn)
func (m *Model) Stream(
	ctx context.Context,
	messages model_clients.MessagesParam,
	opts ...model_clients.StreamOption,
) (<-chan *llmschema.AssistantMessageChunk, error) {
	// Python: model.py L236 with LlmCallScope(unified_completion=True):
	// 作用域覆盖 transform_io → emit_before → client 流式全程 → emit_after，
	// 保证每个分片回调都能取到本次调用的 ID（spec 17.1a）。
	ctx, scopeDone := EnterCallScope(ctx, true)
	defer scopeDone()

	// 提取参数用于事件数据
	params := model_clients.NewStreamParams(opts...)
	modelName := m.resolveStreamModelName(params.Model)
	fw := m.callbackFramework
	// 字面量构造的 Model（测试/探测复印件）可能未关联回调框架：兜底回退全局
	// 单例，避免 nil receiver panic。Python: Model 始终持有全局 framework。
	if fw == nil {
		fw = callback.GetCallbackFramework()
	}

	// ① transform_io 输入变换（对齐 Python transform_io 的 input_fn）
	if transformed := fw.TransformLLMIOInput(ctx, callback.LLMStreamInput, messages); transformed != nil {
		if v, ok := transformed.(model_clients.MessagesParam); ok {
			messages = v
		} else {
			logger.Warn(logComponent).
				Str("event", "TransformLLMIOInput").
				Str("expected", "MessagesParam").
				Str("actual", fmt.Sprintf("%T", transformed)).
				Msg("TransformIO return type mismatch, using original input")
		}
	}

	// ② emit_before: 触发 LLMStreamInput 事件（流开始前）
	_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
		Event:         callback.LLMStreamInput,
		ModelName:     modelName,
		ModelProvider: m.ClientConfig.ClientProvider,
		IsStream:      true,
		Messages:      messages,
		Extra: map[string]any{
			"model_config":        m.ModelConfig,
			"model_client_config": m.ClientConfig,
		},
	})

	// 调用底层客户端
	//
	// 帧超时需要主动断开底层流：派生可取消 ctx，超时即 cancel。
	// 注意 cancelStream 必须在包装 goroutine 里 defer（Stream 返回时不能取消）。
	streamCtx, cancelStream := context.WithCancel(ctx)
	chunkChan, err := m.client.Stream(streamCtx, messages, opts...)
	if err != nil {
		cancelStream()
		// 触发 callback.LLMCallError 事件
		_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
			Event:         callback.LLMCallError,
			ModelName:     modelName,
			ModelProvider: m.ClientConfig.ClientProvider,
			IsStream:      true,
			Messages:      messages,
			Error:         err,
			Extra: map[string]any{
				"model_config":        m.ModelConfig,
				"model_client_config": m.ClientConfig,
			},
		})
		return nil, err
	}

	// 包装 channel：per-item { ③ transform_io 输出变换 → ④ emit_after }
	out := make(chan *llmschema.AssistantMessageChunk)
	go func() {
		defer close(out)
		// 包装层兜底：钩子 panic 不能带走整个进程，转 StreamError 哨兵交给消费方，
		// 语义等价于 Python 生成器内抛异常被消费方 except 接住。
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error(logComponent).
					Str("event_type", "llm_stream_panic").
					Str("layer", "model").
					Str("stack", string(debug.Stack())).
					Err(fmt.Errorf("%v", rec)).
					Msg("stream wrapper panicked, converted to stream error")
				select {
				case out <- llmschema.NewAssistantMessageChunk("",
					llmschema.WithChunkStreamError(fmt.Errorf("stream wrapper panic: %v", rec))):
				case <-ctx.Done():
				}
			}
		}()
		defer cancelStream()

		// 帧超时预算（对齐 Python: model.py L228-229/257-330）：
		// 首帧预算作用于"首个携带输出"的分片；此后切到空闲预算。
		// waitedSinceProgress 只累计"等待 __anext__ 的时间"，框架帧（role/usage）
		// 既不重置也不计入首帧，避免心跳帧把卡死的流一直吊着。
		firstBudget := m.ClientConfig.StreamFirstChunkTimeout
		idleBudget := m.ClientConfig.StreamIdleTimeout
		chunkCount := 0
		tokenChunkCount := 0
		waitedSinceProgress := 0.0
		startedAt := time.Now()
		// 累计分片（Python: accumulated_chunk = accumulated_chunk + chunk，
		// model.py:345-349）——自然耗尽后合成 completed_message 供
		// LLM_STREAM_COMPLETED 携带。
		var accumulatedChunk *llmschema.AssistantMessageChunk

		for {
			budget := idleBudget
			stage := "idle_token"
			elapsedLabel := "idle_elapsed"
			if tokenChunkCount == 0 {
				budget, stage, elapsedLabel = firstBudget, "first_token", "first_token_elapsed"
			}

			waitStartedAt := time.Now()
			var chunk *llmschema.AssistantMessageChunk
			var ok bool
			if budget == nil {
				chunk, ok = <-chunkChan
			} else {
				remaining := *budget - waitedSinceProgress
				if remaining < 0 {
					remaining = 0
				}
				timer := time.NewTimer(time.Duration(remaining * float64(time.Second)))
				select {
				case chunk, ok = <-chunkChan:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
				case <-timer.C:
					if ctx.Err() != nil {
						// 父 ctx 取消优先：不构造超时错误，交给取消语义收尾
						if _, drained := utils.DrainWithTimeout(chunkChan, streamDrainTimeout); !drained {
							logger.Warn(logComponent).
								Str("event_type", "llm_stream_drain_timeout").
								Str("layer", "model").
								Msg("drain after cancel did not finish; client may ignore ctx")
						}
						return
					}
					now := time.Now()
					totalElapsed := now.Sub(startedAt).Seconds()
					waitElapsed := waitedSinceProgress + now.Sub(waitStartedAt).Seconds()
					cancelStream()
					if _, drained := utils.DrainWithTimeout(chunkChan, streamDrainTimeout); !drained {
						logger.Warn(logComponent).
							Str("event_type", "llm_stream_drain_timeout").
							Str("layer", "model").
							Str("stage", stage).
							Msg("drain after timeout did not finish; client may ignore ctx")
					}
					timeoutErr := exception.BuildError(exception.StatusModelCallFailed,
						exception.WithMsg(fmt.Sprintf(
							"LLM stream timeout: stream frame timeout: stage=%s, timeout=%ss, chunk_count=%d, token_chunk_count=%d, %s=%.2fs, total_elapsed=%.2fs, model=%s",
							stage, utils.PyFloatStr(*budget), chunkCount, tokenChunkCount,
							elapsedLabel, waitElapsed, totalElapsed, modelName)))
					_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
						Event:         callback.LLMCallError,
						ModelName:     modelName,
						ModelProvider: m.ClientConfig.ClientProvider,
						IsStream:      true,
						Error:         timeoutErr,
						Extra: map[string]any{
							"model_config":        m.ModelConfig,
							"model_client_config": m.ClientConfig,
						},
					})
					logger.Error(logComponent).
						Str("event_type", "LLM_CALL_ERROR").
						Str("stage", stage).
						Float64("timeout", *budget).
						Int("chunk_count", chunkCount).
						Int("token_chunk_count", tokenChunkCount).
						Float64("total_elapsed", totalElapsed).
						Msg("LLM stream timeout.")
					select {
					case out <- llmschema.NewAssistantMessageChunk("",
						llmschema.WithChunkStreamError(timeoutErr)):
					case <-ctx.Done():
					}
					return
				}
			}
			if !ok {
				break
			}

			// 累计分片（Python: model.py:345-349——AssistantMessageChunk 相加）。
			if chunk != nil {
				if accumulatedChunk == nil {
					accumulatedChunk = chunk
				} else {
					accumulatedChunk = accumulatedChunk.Merge(chunk)
				}
			}

			chunkCount++
			waitedSinceProgress += time.Since(waitStartedAt).Seconds()
			if chunk == nil || chunk.CarriesOutputToken() {
				tokenChunkCount++
				waitedSinceProgress = 0
			}

			// ③ transform_io 输出变换（对齐 Python transform_io 的 output_fn，per item）
			if transformed := fw.TransformLLMIOOutput(ctx, callback.LLMStreamOutput, chunk); transformed != nil {
				if v, ok := transformed.(*llmschema.AssistantMessageChunk); ok {
					chunk = v
				} else {
					logger.Warn(logComponent).
						Str("event", "TransformLLMIOOutput").
						Str("expected", "*AssistantMessageChunk").
						Str("actual", fmt.Sprintf("%T", transformed)).
						Msg("TransformIO return type mismatch, using original output")
				}
			}

			// ④ emit_after (per_item): 每 chunk 触发 LLMStreamOutput
			var usage *llmschema.UsageMetadata
			if chunk != nil && chunk.UsageMetadata != nil {
				usage = chunk.UsageMetadata
			}
			_ = fw.TriggerLLM(ctx, &callback.LLMCallEventData{
				Event:         callback.LLMStreamOutput,
				ModelName:     modelName,
				ModelProvider: m.ClientConfig.ClientProvider,
				IsStream:      true,
				Response:      chunk,
				Usage:         usage,
				Extra: map[string]any{
					"model_config":        m.ModelConfig,
					"model_client_config": m.ClientConfig,
				},
			})

			select {
			case out <- chunk:
			case <-ctx.Done():
				// 消费方放弃读取：必须排空内层，让客户端 goroutine 走到自己的
				// defer 收尾（关闭 resp.Body），否则连接与 goroutine 一起泄漏。
				drained, completed := utils.DrainWithTimeout(chunkChan, streamDrainTimeout)
				logger.Info(logComponent).
					Str("event_type", "llm_stream_consumer_abandoned").
					Str("layer", "model").
					Int("drained", drained).
					Bool("completed", completed).
					Msg("consumer abandoned stream, drained remaining chunks")
				return
			}
		}

		// 自然耗尽收尾（Python: model.py:352-361——流正常结束后触发
		// LLM_STREAM_COMPLETED，携带累计合成的 completed_message；异常路径
		// 与消费方放弃不触发）。该事件是流式 llm span 的统一收尾信号
		//（call_scope.go：经 Model 路由的调用以 LLM_STREAM_COMPLETED 终止），
		// 缺失会导致观测 handler 的 finalize 永不执行——22.9 真链实证：
		// llm span 被强制收口、gen_ai.usage.* 全丢、成本时间线 token 恒空。
		completedMessage := &llmschema.AssistantMessage{}
		if accumulatedChunk != nil {
			completedMessage = accumulatedChunk.ToAssistantMessage()
		}
		completedData := &callback.LLMCallEventData{
			Event:         callback.LLMStreamCompleted,
			ModelName:     modelName,
			ModelProvider: m.ClientConfig.ClientProvider,
			IsStream:      true,
			Response:      completedMessage,
			Extra: map[string]any{
				"model_config":        m.ModelConfig,
				"model_client_config": m.ClientConfig,
			},
		}
		if completedMessage.UsageMetadata != nil {
			completedData.Usage = completedMessage.UsageMetadata
		}
		_ = fw.TriggerLLM(ctx, completedData)
	}()

	return out, nil
}

// Release 释放模型缓存/资源。
// 仅 InferenceAffinity 客户端支持 KV Cache 释放，其他客户端返回不支持错误。
// Python: Model.release()
func (m *Model) Release(ctx context.Context, opts ...model_clients.ReleaseOption) (bool, error) {
	return m.client.Release(ctx, opts...)
}

// SupportsKVCacheRelease 检查底层客户端是否支持 KV cache release。
// 零副作用判断：委托给底层 client 的 SupportsKVCacheRelease 方法，
// 仅 InferenceAffinity 返回 true，其他客户端返回 false。
// Python: Model.supports_kv_cache_release()
//
//	Python 使用 isinstance(self._client, InferenceAffinityModelClient) 判断，
//	Go 通过接口方法实现等价语义。
func (m *Model) SupportsKVCacheRelease() bool {
	return m.client.SupportsKVCacheRelease()
}

// SupportsKVCacheAffinity 检查底层客户端是否支持 KV cache 亲和协议。
// 零副作用判断：委托给底层 client。
// Python: Model.supports_kv_cache_affinity()
func (m *Model) SupportsKVCacheAffinity() bool {
	return m.client.SupportsKVCacheAffinity()
}

// BuildKVCacheAffinityInvokeKwargs 构造父调用与重放共用的 affinity kwargs。
// Python: Model.build_kv_cache_affinity_invoke_kwargs()
func (m *Model) BuildKVCacheAffinityInvokeKwargs(
	sess any, sessionID, parentSessionID string, turnNum int,
) map[string]any {
	return m.client.BuildKVCacheAffinityInvokeKwargs(sess, sessionID, parentSessionID, turnNum)
}

// BuildKVCacheInvokeKwargs 为 InferenceAffinity 客户端构建额外参数。
// 仅当底层客户端支持 KV Cache 释放时才构建 kwargs，
// 其他客户端直接返回空 map，避免向 API 请求注入无意义参数。
// 当底层客户端为 InferenceAffinity 时：
//   - session_id: 使用 session.GetSessionID()
//   - enable_cache_sharing: 跟随 enableKVCacheRelease 参数
//
// Python: Model.build_kv_cache_invoke_kwargs()
func (m *Model) BuildKVCacheInvokeKwargs(session SessionLike, enableKVCacheRelease bool) map[string]any {
	// Python: 仅 InferenceAffinity 客户端需要构建 KV cache kwargs
	if !m.SupportsKVCacheRelease() {
		return map[string]any{}
	}

	extra := make(map[string]any)

	if session != nil {
		extra["session_id"] = session.GetSessionID()
	}
	if enableKVCacheRelease {
		extra["enable_cache_sharing"] = true
	}

	return extra
}

// EvictKvc 逐出 KV cache（best-effort，底层不支持或失败均静默返回 false）。
// Python: Model.evict_kvc()（model.py:416）经 _run_kv_cache_action 鸭子式委托底层客户端。
func (m *Model) EvictKvc(ctx context.Context, params *model_clients.KVCacheActionParams) bool {
	return m.runKVCacheAction(ctx, "evict", params)
}

// OffloadKvc 移出 KV cache（best-effort）。
// Python: Model.offload_kvc()（model.py:464）。
func (m *Model) OffloadKvc(ctx context.Context, params *model_clients.KVCacheActionParams) bool {
	return m.runKVCacheAction(ctx, "offload", params)
}

// PrefetchKvc 预取 KV cache（best-effort）。
// Python: Model.prefetch_kvc()（openai_model_client.py:855 同族）。
func (m *Model) PrefetchKvc(ctx context.Context, params *model_clients.KVCacheActionParams) bool {
	return m.runKVCacheAction(ctx, "prefetch", params)
}

// runKVCacheAction 鸭子式执行可选 KVC 动作，不向业务代码暴露失败。
// 底层客户端未实现 model_clients.KVCActionClient 时返回 false；
// 动作报错记录警告日志后返回 false。
// Python: Model._run_kv_cache_action()（model.py:400-415）。
func (m *Model) runKVCacheAction(ctx context.Context, action string, params *model_clients.KVCacheActionParams) bool {
	actionClient, ok := m.client.(model_clients.KVCActionClient)
	if !ok {
		return false
	}
	// Python target 默认 "session"（model.py:421 target: str = "session"）
	if params == nil {
		params = &model_clients.KVCacheActionParams{}
	}
	if params.Target == "" {
		params.Target = "session"
	}
	var actionFn func(context.Context, *model_clients.KVCacheActionParams) (bool, error)
	switch action {
	case "evict":
		actionFn = actionClient.EvictKvc
	case "offload":
		actionFn = actionClient.OffloadKvc
	case "prefetch":
		actionFn = actionClient.PrefetchKvc
	default:
		return false
	}
	got, err := actionFn(ctx, params)
	if err != nil {
		logger.Warn(logComponent).
			Str("event_type", "KV_CACHE_ACTION_FAILED").
			Str("action", action).
			Err(err).
			Msgf("KVC %s failed; continue normal flow", action)
		return false
	}
	return got
}

// GenerateImage 生成图片。
// Python: Model.generate_image()
func (m *Model) GenerateImage(
	ctx context.Context,
	messages []*llmschema.UserMessage,
	opts ...model_clients.GenerateImageOption,
) (*llmschema.ImageGenerationResponse, error) {
	return m.client.GenerateImage(ctx, messages, opts...)
}

// GenerateSpeech 生成语音。
// Python: Model.generate_speech()
func (m *Model) GenerateSpeech(
	ctx context.Context,
	messages []*llmschema.UserMessage,
	opts ...model_clients.GenerateSpeechOption,
) (*llmschema.AudioGenerationResponse, error) {
	return m.client.GenerateSpeech(ctx, messages, opts...)
}

// GenerateVideo 生成视频。
// Python: Model.generate_video()
func (m *Model) GenerateVideo(
	ctx context.Context,
	messages []*llmschema.UserMessage,
	opts ...model_clients.GenerateVideoOption,
) (*llmschema.VideoGenerationResponse, error) {
	return m.client.GenerateVideo(ctx, messages, opts...)
}

// GetClient 获取底层客户端实例。
// 用于类型断言（如判断是否为 InferenceAffinity 客户端），
// 大多数场景不需要直接访问底层客户端。
func (m *Model) GetClient() model_clients.BaseModelClient {
	return m.client
}

// Format 实现 fmt.Formatter 接口，支持格式化输出 Model 信息。
func (m *Model) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "Model(provider=%s, model=%s)",
		m.ClientConfig.ClientProvider,
		m.resolveModelName(""),
	)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveModelName 解析非流式调用的模型名称。
// 优先使用参数中指定的模型名称，其次使用 ModelConfig 中的默认值。
func (m *Model) resolveModelName(paramModel string) string {
	if paramModel != "" {
		return paramModel
	}
	if m.ModelConfig != nil {
		return m.ModelConfig.ModelName
	}
	return ""
}

// resolveStreamModelName 解析流式调用的模型名称。
func (m *Model) resolveStreamModelName(paramModel string) string {
	if paramModel != "" {
		return paramModel
	}
	if m.ModelConfig != nil {
		return m.ModelConfig.ModelName
	}
	return ""
}
