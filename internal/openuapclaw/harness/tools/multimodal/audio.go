package multimodal

import (
	"context"
	"fmt"
	"os"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients/openai"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AudioTranscriptionInput audio_transcription 工具的输入参数
type AudioTranscriptionInput struct {
	// AudioPathOrURL 本地音频路径或公网 http(s) 音频 URL
	AudioPathOrURL string `json:"audio_path_or_url"`
}

// AudioQAInput audio_question_answering 工具的输入参数
type AudioQAInput struct {
	// AudioPathOrURL 本地音频路径或公网 http(s) 音频 URL
	AudioPathOrURL string `json:"audio_path_or_url"`
	// Question 要基于音频内容回答的问题
	Question string `json:"question"`
}

// AudioMetadataInput audio_metadata 工具的输入参数
type AudioMetadataInput struct {
	// AudioPathOrURL 本地音频路径或公网 http(s) 音频 URL
	AudioPathOrURL string `json:"audio_path_or_url"`
}

// ──────────────────────────── 全局变量 ────────────────────────────
// modelClientFactory 模型客户端工厂（测试注入点：单测以桩替换实现
// mock 注入，对齐 Python 测试 monkeypatch OpenAI 客户端的手法）。
var modelClientFactory = func(apiKey, apiBase, model string, maxRetries int) modelclients.BaseModelClient {
	m, err := llm.InitModel("OpenAI", model, apiKey, apiBase,
		llm.WithInitMaxRetries(maxRetries),
		llm.WithInitVerifySSL(false),
	)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("model_name", model).
			Msg("multimodal model client build failed")
		return nil
	}
	return m.GetClient()
}

// audioTranscribeFn 音频转写调用点（函数级接缝，测试注入点）。
// Python: _invoke_audio_transcription(config, audio_path)——工具层直接调
// OpenAI 兼容端点的转写 API，不经模型客户端公共接口（Python Model 无
// transcribe 能力，对齐后 BaseModelClient 亦不再含 TranscribeAudio）。
var audioTranscribeFn = func(ctx context.Context, config *hschema.AudioModelConfig,
	audioPath string, opts ...llmschema.TranscribeAudioOption,
) (*llmschema.TranscriptionResponse, error) {
	client := clientFromAudioConfig(config)
	oc, ok := client.(*openai.OpenAIModelClient)
	if !ok {
		return nil, exception.NewBaseError(
			exception.StatusToolMultimodalAudioConfigInvalid,
			exception.WithMsg("audio transcription requires an OpenAI-compatible model client"),
		)
	}
	return oc.TranscribeAudio(ctx, audioPath, opts...)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewAudioTranscriptionTool 创建音频转写工具。
// Python: AudioTranscriptionTool.__init__ + AudioTranscriptionTool.invoke
// 使用 TranscribeAudio 接口调用 /audio/transcriptions
func NewAudioTranscriptionTool(
	config *hschema.AudioModelConfig,
	language, agentID string,
) tool.Tool {
	card, _ := tools.BuildToolCard("audio_transcription", "AudioTranscriptionTool", language, nil, agentID)

	fn := func(ctx context.Context, input AudioTranscriptionInput, opts ...tool.ToolOption) (map[string]any, error) {
		// Python: AudioTranscriptionTool.invoke 的 try/except + finally 清理
		result, err := func() (map[string]any, error) {
			// 校验配置（对齐 Python: _require_audio_model_config + _build_openai_client——
			// client 在调用期自建，等价 Python invoke 内 _build_openai_client）
			if config == nil || config.BaseURL == "" {
				return nil, exception.NewBaseError(
					exception.StatusToolMultimodalAudioConfigInvalid,
					exception.WithMsg("audio model config invalid: base_url is required"),
				)
			}
			if config.APIKey == "" {
				return nil, exception.NewBaseError(
					exception.StatusToolMultimodalAudioConfigInvalid,
					exception.WithMsg("audio model config invalid: api_key is required"),
				)
			}

			// 解析路径（可能下载到临时文件）
			audioPath, shouldDelete, err := ResolveAudioPath(ctx, input.AudioPathOrURL, config)
			if err != nil {
				return nil, err
			}
			defer func() {
				if shouldDelete {
					_ = os.Remove(audioPath)
				}
			}()

			// 调用转写（对齐 Python: _call_with_retries(config,
			// _invoke_audio_transcription, audio_path)；转写调用点为函数级接缝，
			// Python monkeypatch OpenAI 客户端同款注入手法）
			var resp *llmschema.TranscriptionResponse
			retryErr := callWithRetries(config.MaxRetries, func() error {
				var invokeErr error
				resp, invokeErr = audioTranscribeFn(ctx, config, audioPath,
					llmschema.WithTranscriptionModel(config.TranscriptionModel))
				return invokeErr
			})
			if retryErr != nil {
				return nil, retryErr
			}

			return map[string]any{
				"text":  resp.Text,
				"model": config.TranscriptionModel,
			}, nil
		}()
		if err != nil {
			logger.Error(logComponent).Err(err).
				Str("event_type", "TOOL_CALL_ERROR").Str("tool_name", "audio_transcription").
				Msg("AudioTranscriptionTool call failed")
			return nil, exception.NewBaseError(
				exception.StatusToolMultimodalAudioInvokeFailed,
				exception.WithMsg(err.Error()),
			)
		}
		return result, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// NewAudioQATool 创建音频问答工具。
// Python: AudioQuestionAnsweringTool.__init__ + AudioQuestionAnsweringTool.invoke
// 使用 input_audio content block + chat.completions
func NewAudioQATool(
	config *hschema.AudioModelConfig,
	language, agentID string,
) tool.Tool {
	card, _ := tools.BuildToolCard("audio_question_answering", "AudioQuestionAnsweringTool", language, nil, agentID)

	fn := func(ctx context.Context, input AudioQAInput, opts ...tool.ToolOption) (map[string]any, error) {
		result, err := func() (map[string]any, error) {
			// 校验配置（client 调用期自建，同 transcription）
			if config == nil || config.BaseURL == "" {
				return nil, exception.NewBaseError(
					exception.StatusToolMultimodalAudioConfigInvalid,
					exception.WithMsg("audio model config invalid: base_url is required"),
				)
			}

			// 解析路径
			audioPath, shouldDelete, err := ResolveAudioPath(ctx, input.AudioPathOrURL, config)
			if err != nil {
				return nil, err
			}
			defer func() {
				if shouldDelete {
					_ = os.Remove(audioPath)
				}
			}()

			// 编码音频 + 获取时长（对齐 Python: _encode_audio_file + _get_audio_duration）
			encoded, format, err := EncodeAudioFile(audioPath)
			if err != nil {
				return nil, err
			}
			duration, _ := GetAudioDuration(audioPath)

			// 构造 input_audio 消息（对齐 Python: _invoke_audio_question_answering）
			// 系统消息: "You are a helpful assistant specializing in audio analysis."
			// 用户消息: 文本部分 + 音频输入部分
			audioPart := llmschema.ContentPart{
				Type:       "input_audio",
				InputAudio: &llmschema.InputAudio{Data: encoded, Format: format},
			}
			questionText := fmt.Sprintf("Answer the following question based on the given audio information:\n\n%s", input.Question)
			textPart := llmschema.ContentPart{Type: "text", Text: questionText}
			userMsg := llmschema.NewUserMessage("", llmschema.WithMultiModalContent(textPart, audioPart))
			systemMsg := llmschema.NewSystemMessage(audioQASystemPrompt)

			messages := modelclients.NewMessagesParam(systemMsg, userMsg)

			// 调用 chat.completions（对齐 Python: _call_with_retries(config,
			// _invoke_audio_question_answering, audio_path, question)；client
			// 调用期自建）
			client := clientFromAudioConfig(config)
			var resp *llmschema.AssistantMessage
			retryErr := callWithRetries(config.MaxRetries, func() error {
				var invokeErr error
				resp, invokeErr = client.Invoke(ctx, messages,
					modelclients.WithInvokeModel(config.QAModel),
				)
				return invokeErr
			})
			if retryErr != nil {
				return nil, retryErr
			}

			answer := extractResponseText(resp)
			if answer == "" {
				return nil, exception.NewBaseError(
					exception.StatusToolMultimodalAudioInvokeFailed,
					exception.WithMsg("audio question answering returned empty content"),
				)
			}

			return map[string]any{
				"answer":           answer,
				"duration_seconds": duration,
				"model":            config.QAModel,
			}, nil
		}()
		if err != nil {
			logger.Error(logComponent).Err(err).
				Str("event_type", "TOOL_CALL_ERROR").Str("tool_name", "audio_question_answering").
				Msg("AudioQATool call failed")
			return nil, exception.NewBaseError(
				exception.StatusToolMultimodalAudioInvokeFailed,
				exception.WithMsg(err.Error()),
			)
		}
		return result, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// NewAudioMetadataTool 创建音频元数据工具。
// Python: AudioMetadataTool.__init__ + AudioMetadataTool.invoke
// 获取时长 + ACRCloud 识别
func NewAudioMetadataTool(
	config *hschema.AudioModelConfig,
	language, agentID string,
) tool.Tool {
	card, _ := tools.BuildToolCard("audio_metadata", "AudioMetadataTool", language, nil, agentID)

	fn := func(ctx context.Context, input AudioMetadataInput, opts ...tool.ToolOption) (map[string]any, error) {
		result, err := func() (map[string]any, error) {
			// 校验配置（client 调用期自建，同 transcription）
			if config == nil || config.BaseURL == "" {
				return nil, exception.NewBaseError(
					exception.StatusToolMultimodalAudioConfigInvalid,
					exception.WithMsg("audio model config invalid: base_url is required"),
				)
			}

			// 解析路径
			audioPath, shouldDelete, err := ResolveAudioPath(ctx, input.AudioPathOrURL, config)
			if err != nil {
				return nil, err
			}
			defer func() {
				if shouldDelete {
					_ = os.Remove(audioPath)
				}
			}()

			// 获取时长（对齐 Python: _get_audio_duration）
			duration, _ := GetAudioDuration(audioPath)

			// 初始化元数据（对齐 Python: result = {"duration_seconds": round(duration, 2), ...}）
			metadata := map[string]any{
				"duration_seconds": roundDuration(duration),
				"title":            nil,
				"artist":           nil,
				"release_date":     nil,
				"score":            nil,
				"identified":       false,
				"note":             nil,
			}

			// ACR 识别（对齐 Python: _invoke_audio_metadata 的条件判断）
			if config.ACRAccessKey == "" || config.ACRAccessSecret == "" {
				// Python: "Title and artist identification is disabled because ACR credentials are not configured."
				metadata["note"] = "Title and artist identification is disabled because ACR credentials are not configured."
				return metadata, nil
			}

			if duration > 15.0 {
				// Python: "Audio metadata identification works best for clips shorter than 15 seconds."
				metadata["note"] = "Audio metadata identification works best for clips shorter than 15 seconds."
				return metadata, nil
			}

			// 调用 ACR（对齐 Python: _call_with_retries(config, _invoke_audio_metadata, audio_path)）
			var acrResult map[string]any
			retryErr := callWithRetries(config.MaxRetries, func() error {
				var invokeErr error
				acrResult, invokeErr = InvokeACRMetadata(ctx, audioPath, config)
				return invokeErr
			})
			if retryErr == nil && acrResult != nil {
				// 合并 ACR 结果
				for k, v := range acrResult {
					if k == "duration_seconds" {
						continue // 时长用我们自己计算的
					}
					metadata[k] = v
				}
				metadata["duration_seconds"] = roundDuration(duration)
				metadata["identified"] = true
			} else if retryErr != nil {
				metadata["note"] = fmt.Sprintf("ACR identification failed: %s", retryErr.Error())
			}

			return metadata, nil
		}()
		if err != nil {
			logger.Error(logComponent).Err(err).
				Str("event_type", "TOOL_CALL_ERROR").Str("tool_name", "audio_metadata").
				Msg("AudioMetadataTool call failed")
			return nil, exception.NewBaseError(
				exception.StatusToolMultimodalAudioInvokeFailed,
				exception.WithMsg(err.Error()),
			)
		}
		return result, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// CreateAudioTools 创建音频工具集。
// Python: create_audio_tools(language, audio_model_config, agent_id) -> list[Tool]
func CreateAudioTools(
	config *hschema.AudioModelConfig,
	language, agentID string,
) []tool.Tool {
	return []tool.Tool{
		NewAudioTranscriptionTool(config, language, agentID),
		NewAudioQATool(config, language, agentID),
		NewAudioMetadataTool(config, language, agentID),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// roundDuration 四舍五入到2位小数（对齐 Python: round(duration, 2)）
func roundDuration(d float64) float64 {
	return float64(int(d*100+0.5)) / 100
}

// clientFromAudioConfig 音频模型客户端（invoke 期自建）。
// Python: _build_openai_client(audio_model_config)（invoke 内）——Go 镜像
// 该语义。仅 QA/对话路使用；转写走 audioTranscribeFn 接缝。
func clientFromAudioConfig(config *hschema.AudioModelConfig) modelclients.BaseModelClient {
	if config == nil {
		return nil
	}
	return modelClientFactory(config.APIKey, config.BaseURL, config.QAModel, config.MaxRetries)
}
