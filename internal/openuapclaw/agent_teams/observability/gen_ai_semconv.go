package observability

// GenAI 语义约定属性键——上游标准生成件。
//
// 逐字翻译自 open-telemetry/semantic-conventions-genai 注册表
// （Python 真相源: extensions/observability/gen_ai_semconv.py，174 行）。
//
// Revision: fee465db333bdd6a7d2faa320edab5cf3101a4f4
//
// 本文件只收上游标准键；项目扩展键一律进 semconv.go（Python: semconv.py）。
// 上游注册表升级时本文件整体替换，禁止在文件内追加项目键。

// ──────────────────────────── 常量 ────────────────────────────

const (
	// GenAISemconvRevision GenAI semconv 注册表 revision
	// Python: GEN_AI_SEMCONV_REVISION
	GenAISemconvRevision = "fee465db333bdd6a7d2faa320edab5cf3101a4f4"
	// GenAISemconvSchemaURL GenAI semconv schema url
	// Python: GEN_AI_SEMCONV_SCHEMA_URL
	GenAISemconvSchemaURL = "https://opentelemetry.io/schemas/gen-ai-dev/1.42.0-dev"
	// GenAICoreSemconvSchemaURL GenAI core semconv schema url
	// Python: GEN_AI_CORE_SEMCONV_SCHEMA_URL
	GenAICoreSemconvSchemaURL = "https://opentelemetry.io/schemas/1.44.0"
	// GenAISemconvAttributeCount 注册表标准键数（与 Python GEN_AI_SEMCONV_ATTRIBUTE_COUNT 对齐）
	GenAISemconvAttributeCount = 72
)

// 标准键全集（键名字符串与 Python 注册表逐字节一致；Go 常量名沿用包内既有命名）。
const (
	// GenAIAgentDescription gen_ai.agent.description
	// Python: GEN_AI_AGENT_DESCRIPTION
	GenAIAgentDescription = "gen_ai.agent.description"
	// GenAIAgentID gen_ai.agent.id
	// Python: GEN_AI_AGENT_ID
	GenAIAgentID = "gen_ai.agent.id"
	// GenAIAgentName gen_ai.agent.name
	// Python: GEN_AI_AGENT_NAME
	GenAIAgentName = "gen_ai.agent.name"
	// GenAIAgentVersion gen_ai.agent.version
	// Python: GEN_AI_AGENT_VERSION
	GenAIAgentVersion = "gen_ai.agent.version"
	// GenAIConversationCompacted gen_ai.conversation.compacted
	// Python: GEN_AI_CONVERSATION_COMPACTED（全树零发射点，注册表常量）
	GenAIConversationCompacted = "gen_ai.conversation.compacted"
	// GenAIConversationID gen_ai.conversation.id
	// Python: GEN_AI_CONVERSATION_ID
	GenAIConversationID = "gen_ai.conversation.id"
	// GenAIDataSourceID gen_ai.data_source.id（发射点在 legacy tracer_otel，常量落位发射不移植）
	// Python: GEN_AI_DATA_SOURCE_ID
	GenAIDataSourceID = "gen_ai.data_source.id"
	// GenAIEmbeddingsDimensionCount gen_ai.embeddings.dimension.count
	// Python: GEN_AI_EMBEDDINGS_DIMENSION_COUNT（零发射点）
	GenAIEmbeddingsDimensionCount = "gen_ai.embeddings.dimension.count"
	// GenAIEvaluationExplanation gen_ai.evaluation.explanation
	// Python: GEN_AI_EVALUATION_EXPLANATION（零发射点）
	GenAIEvaluationExplanation = "gen_ai.evaluation.explanation"
	// GenAIEvaluationName gen_ai.evaluation.name
	// Python: GEN_AI_EVALUATION_NAME（零发射点）
	GenAIEvaluationName = "gen_ai.evaluation.name"
	// GenAIEvaluationScoreLabel gen_ai.evaluation.score.label
	// Python: GEN_AI_EVALUATION_SCORE_LABEL（零发射点）
	GenAIEvaluationScoreLabel = "gen_ai.evaluation.score.label"
	// GenAIEvaluationScoreValue gen_ai.evaluation.score.value
	// Python: GEN_AI_EVALUATION_SCORE_VALUE（零发射点）
	GenAIEvaluationScoreValue = "gen_ai.evaluation.score.value"
	// GenAIInputMessages gen_ai.input.messages
	// Python: GEN_AI_INPUT_MESSAGES
	GenAIInputMessages = "gen_ai.input.messages"
	// GenAIMemoryQueryText gen_ai.memory.query.text（发射点在 legacy tracer_otel）
	// Python: GEN_AI_MEMORY_QUERY_TEXT
	GenAIMemoryQueryText = "gen_ai.memory.query.text"
	// GenAIMemoryRecordCount gen_ai.memory.record.count（发射点在 legacy tracer_otel）
	// Python: GEN_AI_MEMORY_RECORD_COUNT
	GenAIMemoryRecordCount = "gen_ai.memory.record.count"
	// GenAIMemoryRecordID gen_ai.memory.record.id（发射点在 legacy tracer_otel）
	// Python: GEN_AI_MEMORY_RECORD_ID
	GenAIMemoryRecordID = "gen_ai.memory.record.id"
	// GenAIMemoryRecords gen_ai.memory.records（发射点在 legacy tracer_otel）
	// Python: GEN_AI_MEMORY_RECORDS
	GenAIMemoryRecords = "gen_ai.memory.records"
	// GenAIMemoryStoreID gen_ai.memory.store.id（发射点在 legacy tracer_otel）
	// Python: GEN_AI_MEMORY_STORE_ID
	GenAIMemoryStoreID = "gen_ai.memory.store.id"
	// GenAIOperationName gen_ai.operation.name
	// Python: GEN_AI_OPERATION_NAME
	GenAIOperationName = "gen_ai.operation.name"
	// GenAIOutputMessages gen_ai.output.messages
	// Python: GEN_AI_OUTPUT_MESSAGES
	GenAIOutputMessages = "gen_ai.output.messages"
	// GenAIOutputType gen_ai.output.type
	// Python: GEN_AI_OUTPUT_TYPE（零发射点）
	GenAIOutputType = "gen_ai.output.type"
	// GenAIPromptName gen_ai.prompt.name
	// Python: GEN_AI_PROMPT_NAME（零发射点）
	GenAIPromptName = "gen_ai.prompt.name"
	// GenAIPromptVariable gen_ai.prompt.variable
	// Python: GEN_AI_PROMPT_VARIABLE（零发射点）
	GenAIPromptVariable = "gen_ai.prompt.variable"
	// GenAIPromptVersion gen_ai.prompt.version
	// Python: GEN_AI_PROMPT_VERSION（零发射点）
	GenAIPromptVersion = "gen_ai.prompt.version"
	// GenAIProviderName gen_ai.provider.name
	// Python: GEN_AI_PROVIDER_NAME
	GenAIProviderName = "gen_ai.provider.name"
	// GenAIRequestChoiceCount gen_ai.request.choice.count
	// Python: GEN_AI_REQUEST_CHOICE_COUNT
	GenAIRequestChoiceCount = "gen_ai.request.choice.count"
	// GenAIRequestEncodingFormats gen_ai.request.encoding_formats
	// Python: GEN_AI_REQUEST_ENCODING_FORMATS（零发射点）
	GenAIRequestEncodingFormats = "gen_ai.request.encoding_formats"
	// GenAIRequestFrequencyPenalty gen_ai.request.frequency_penalty
	// Python: GEN_AI_REQUEST_FREQUENCY_PENALTY
	GenAIRequestFrequencyPenalty = "gen_ai.request.frequency_penalty"
	// GenAIRequestMaxTokens gen_ai.request.max_tokens
	// Python: GEN_AI_REQUEST_MAX_TOKENS
	GenAIRequestMaxTokens = "gen_ai.request.max_tokens"
	// GenAIRequestModel gen_ai.request.model
	// Python: GEN_AI_REQUEST_MODEL
	GenAIRequestModel = "gen_ai.request.model"
	// GenAIRequestPresencePenalty gen_ai.request.presence_penalty
	// Python: GEN_AI_REQUEST_PRESENCE_PENALTY
	GenAIRequestPresencePenalty = "gen_ai.request.presence_penalty"
	// GenAIRequestPreviousResponseID gen_ai.request.previous_response.id
	// Python: GEN_AI_REQUEST_PREVIOUS_RESPONSE_ID（零发射点）
	GenAIRequestPreviousResponseID = "gen_ai.request.previous_response.id"
	// GenAIRequestReasoningLevel gen_ai.request.reasoning.level
	// Python: GEN_AI_REQUEST_REASONING_LEVEL
	GenAIRequestReasoningLevel = "gen_ai.request.reasoning.level"
	// GenAIRequestSeed gen_ai.request.seed
	// Python: GEN_AI_REQUEST_SEED
	GenAIRequestSeed = "gen_ai.request.seed"
	// GenAIRequestStopSequences gen_ai.request.stop_sequences
	// Python: GEN_AI_REQUEST_STOP_SEQUENCES
	GenAIRequestStopSequences = "gen_ai.request.stop_sequences"
	// GenAIRequestStream gen_ai.request.stream
	// Python: GEN_AI_REQUEST_STREAM
	GenAIRequestStream = "gen_ai.request.stream"
	// GenAIRequestStreamCursor gen_ai.request.stream_cursor
	// Python: GEN_AI_REQUEST_STREAM_CURSOR（零发射点）
	GenAIRequestStreamCursor = "gen_ai.request.stream_cursor"
	// GenAIRequestTemperature gen_ai.request.temperature
	// Python: GEN_AI_REQUEST_TEMPERATURE
	GenAIRequestTemperature = "gen_ai.request.temperature"
	// GenAIRequestTopK gen_ai.request.top_k
	// Python: GEN_AI_REQUEST_TOP_K
	GenAIRequestTopK = "gen_ai.request.top_k"
	// GenAIRequestTopP gen_ai.request.top_p
	// Python: GEN_AI_REQUEST_TOP_P
	GenAIRequestTopP = "gen_ai.request.top_p"
	// GenAIResponseFinishReasons gen_ai.response.finish_reasons
	// Python: GEN_AI_RESPONSE_FINISH_REASONS
	GenAIResponseFinishReasons = "gen_ai.response.finish_reasons"
	// GenAIResponseID gen_ai.response.id
	// Python: GEN_AI_RESPONSE_ID
	GenAIResponseID = "gen_ai.response.id"
	// GenAIResponseModel gen_ai.response.model
	// Python: GEN_AI_RESPONSE_MODEL
	GenAIResponseModel = "gen_ai.response.model"
	// GenAIResponseStatus gen_ai.response.status
	// Python: GEN_AI_RESPONSE_STATUS（零发射点）
	GenAIResponseStatus = "gen_ai.response.status"
	// GenAIResponseTimeToFirstChunk gen_ai.response.time_to_first_chunk
	// Python: GEN_AI_RESPONSE_TIME_TO_FIRST_CHUNK
	GenAIResponseTimeToFirstChunk = "gen_ai.response.time_to_first_chunk"
	// GenAIRetrievalDocuments gen_ai.retrieval.documents（发射点在 legacy tracer_otel）
	// Python: GEN_AI_RETRIEVAL_DOCUMENTS
	GenAIRetrievalDocuments = "gen_ai.retrieval.documents"
	// GenAIRetrievalQueryText gen_ai.retrieval.query.text（发射点在 legacy tracer_otel）
	// Python: GEN_AI_RETRIEVAL_QUERY_TEXT
	GenAIRetrievalQueryText = "gen_ai.retrieval.query.text"
	// GenAIRetrievalTopK gen_ai.retrieval.top_k（发射点在 legacy tracer_otel）
	// Python: GEN_AI_RETRIEVAL_TOP_K
	GenAIRetrievalTopK = "gen_ai.retrieval.top_k"
	// GenAISystemInstructions gen_ai.system_instructions
	// Python: GEN_AI_SYSTEM_INSTRUCTIONS
	GenAISystemInstructions = "gen_ai.system_instructions"
	// GenAITokenType gen_ai.token.type
	// Python: GEN_AI_TOKEN_TYPE（零发射点）
	GenAITokenType = "gen_ai.token.type"
	// GenAIToolCallArguments gen_ai.tool.call.arguments
	// Python: GEN_AI_TOOL_CALL_ARGUMENTS
	GenAIToolCallArguments = "gen_ai.tool.call.arguments"
	// GenAIToolCallID gen_ai.tool.call.id
	// Python: GEN_AI_TOOL_CALL_ID
	GenAIToolCallID = "gen_ai.tool.call.id"
	// GenAIToolCallResult gen_ai.tool.call.result
	// Python: GEN_AI_TOOL_CALL_RESULT
	GenAIToolCallResult = "gen_ai.tool.call.result"
	// GenAIToolDefinitions gen_ai.tool.definitions
	// Python: GEN_AI_TOOL_DEFINITIONS
	GenAIToolDefinitions = "gen_ai.tool.definitions"
	// GenAIToolDescription gen_ai.tool.description
	// Python: GEN_AI_TOOL_DESCRIPTION
	GenAIToolDescription = "gen_ai.tool.description"
	// GenAIToolName gen_ai.tool.name
	// Python: GEN_AI_TOOL_NAME
	GenAIToolName = "gen_ai.tool.name"
	// GenAIToolType gen_ai.tool.type
	// Python: GEN_AI_TOOL_TYPE
	GenAIToolType = "gen_ai.tool.type"
	// GenAIUsageAudioCacheReadInputTokens gen_ai.usage.audio.cache_read.input_tokens
	// Python: GEN_AI_USAGE_AUDIO_CACHE_READ_INPUT_TOKENS（零发射点）
	GenAIUsageAudioCacheReadInputTokens = "gen_ai.usage.audio.cache_read.input_tokens"
	// GenAIUsageAudioInputTokens gen_ai.usage.audio.input_tokens
	// Python: GEN_AI_USAGE_AUDIO_INPUT_TOKENS（零发射点）
	GenAIUsageAudioInputTokens = "gen_ai.usage.audio.input_tokens"
	// GenAIUsageAudioOutputTokens gen_ai.usage.audio.output_tokens
	// Python: GEN_AI_USAGE_AUDIO_OUTPUT_TOKENS（零发射点）
	GenAIUsageAudioOutputTokens = "gen_ai.usage.audio.output_tokens"
	// GenAIUsageCacheReadInputTokens gen_ai.usage.cache_read.input_tokens
	// Python: GEN_AI_USAGE_CACHE_READ_INPUT_TOKENS
	GenAIUsageCacheReadInputTokens = "gen_ai.usage.cache_read.input_tokens"
	// GenAIUsageCacheWriteInputTokens gen_ai.usage.cache_write.input_tokens
	// Python: GEN_AI_USAGE_CACHE_WRITE_INPUT_TOKENS
	GenAIUsageCacheWriteInputTokens = "gen_ai.usage.cache_write.input_tokens"
	// GenAIUsageImageCacheReadInputTokens gen_ai.usage.image.cache_read.input_tokens
	// Python: GEN_AI_USAGE_IMAGE_CACHE_READ_INPUT_TOKENS（零发射点）
	GenAIUsageImageCacheReadInputTokens = "gen_ai.usage.image.cache_read.input_tokens"
	// GenAIUsageImageInputTokens gen_ai.usage.image.input_tokens
	// Python: GEN_AI_USAGE_IMAGE_INPUT_TOKENS（零发射点）
	GenAIUsageImageInputTokens = "gen_ai.usage.image.input_tokens"
	// GenAIUsageImageOutputTokens gen_ai.usage.image.output_tokens
	// Python: GEN_AI_USAGE_IMAGE_OUTPUT_TOKENS（零发射点）
	GenAIUsageImageOutputTokens = "gen_ai.usage.image.output_tokens"
	// GenAIUsageInputTokens gen_ai.usage.input_tokens
	// Python: GEN_AI_USAGE_INPUT_TOKENS
	GenAIUsageInputTokens = "gen_ai.usage.input_tokens"
	// GenAIUsageOutputTokens gen_ai.usage.output_tokens
	// Python: GEN_AI_USAGE_OUTPUT_TOKENS
	GenAIUsageOutputTokens = "gen_ai.usage.output_tokens"
	// GenAIUsageReasoningOutputTokens gen_ai.usage.reasoning.output_tokens
	// Python: GEN_AI_USAGE_REASONING_OUTPUT_TOKENS
	GenAIUsageReasoningOutputTokens = "gen_ai.usage.reasoning.output_tokens"
	// GenAIUsageTextCacheReadInputTokens gen_ai.usage.text.cache_read.input_tokens
	// Python: GEN_AI_USAGE_TEXT_CACHE_READ_INPUT_TOKENS（零发射点）
	GenAIUsageTextCacheReadInputTokens = "gen_ai.usage.text.cache_read.input_tokens"
	// GenAIUsageTextInputTokens gen_ai.usage.text.input_tokens
	// Python: GEN_AI_USAGE_TEXT_INPUT_TOKENS（零发射点）
	GenAIUsageTextInputTokens = "gen_ai.usage.text.input_tokens"
	// GenAIUsageTextOutputTokens gen_ai.usage.text.output_tokens
	// Python: GEN_AI_USAGE_TEXT_OUTPUT_TOKENS（零发射点）
	GenAIUsageTextOutputTokens = "gen_ai.usage.text.output_tokens"
	// GenAIWorkflowName gen_ai.workflow.name
	// Python: GEN_AI_WORKFLOW_NAME（零发射点）
	GenAIWorkflowName = "gen_ai.workflow.name"
)
