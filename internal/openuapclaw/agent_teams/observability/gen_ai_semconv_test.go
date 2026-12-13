package observability

import "testing"

// TestGenAISemconv_注册表完整性 校验 72 键全量落位、无重复键值、元常量与 Python 注册表一致。
func TestGenAISemconv_注册表完整性(t *testing.T) {
	all := map[string]string{
		GenAIAgentDescription:                "gen_ai.agent.description",
		GenAIAgentID:                         "gen_ai.agent.id",
		GenAIAgentName:                       "gen_ai.agent.name",
		GenAIAgentVersion:                    "gen_ai.agent.version",
		GenAIConversationCompacted:           "gen_ai.conversation.compacted",
		GenAIConversationID:                  "gen_ai.conversation.id",
		GenAIDataSourceID:                    "gen_ai.data_source.id",
		GenAIEmbeddingsDimensionCount:        "gen_ai.embeddings.dimension.count",
		GenAIEvaluationExplanation:           "gen_ai.evaluation.explanation",
		GenAIEvaluationName:                  "gen_ai.evaluation.name",
		GenAIEvaluationScoreLabel:            "gen_ai.evaluation.score.label",
		GenAIEvaluationScoreValue:            "gen_ai.evaluation.score.value",
		GenAIInputMessages:                   "gen_ai.input.messages",
		GenAIMemoryQueryText:                 "gen_ai.memory.query.text",
		GenAIMemoryRecordCount:               "gen_ai.memory.record.count",
		GenAIMemoryRecordID:                  "gen_ai.memory.record.id",
		GenAIMemoryRecords:                   "gen_ai.memory.records",
		GenAIMemoryStoreID:                   "gen_ai.memory.store.id",
		GenAIOperationName:                   "gen_ai.operation.name",
		GenAIOutputMessages:                  "gen_ai.output.messages",
		GenAIOutputType:                      "gen_ai.output.type",
		GenAIPromptName:                      "gen_ai.prompt.name",
		GenAIPromptVariable:                  "gen_ai.prompt.variable",
		GenAIPromptVersion:                   "gen_ai.prompt.version",
		GenAIProviderName:                    "gen_ai.provider.name",
		GenAIRequestChoiceCount:              "gen_ai.request.choice.count",
		GenAIRequestEncodingFormats:          "gen_ai.request.encoding_formats",
		GenAIRequestFrequencyPenalty:         "gen_ai.request.frequency_penalty",
		GenAIRequestMaxTokens:                "gen_ai.request.max_tokens",
		GenAIRequestModel:                    "gen_ai.request.model",
		GenAIRequestPresencePenalty:          "gen_ai.request.presence_penalty",
		GenAIRequestPreviousResponseID:       "gen_ai.request.previous_response.id",
		GenAIRequestReasoningLevel:           "gen_ai.request.reasoning.level",
		GenAIRequestSeed:                     "gen_ai.request.seed",
		GenAIRequestStopSequences:            "gen_ai.request.stop_sequences",
		GenAIRequestStream:                   "gen_ai.request.stream",
		GenAIRequestStreamCursor:             "gen_ai.request.stream_cursor",
		GenAIRequestTemperature:              "gen_ai.request.temperature",
		GenAIRequestTopK:                     "gen_ai.request.top_k",
		GenAIRequestTopP:                     "gen_ai.request.top_p",
		GenAIResponseFinishReasons:           "gen_ai.response.finish_reasons",
		GenAIResponseID:                      "gen_ai.response.id",
		GenAIResponseModel:                   "gen_ai.response.model",
		GenAIResponseStatus:                  "gen_ai.response.status",
		GenAIResponseTimeToFirstChunk:        "gen_ai.response.time_to_first_chunk",
		GenAIRetrievalDocuments:              "gen_ai.retrieval.documents",
		GenAIRetrievalQueryText:              "gen_ai.retrieval.query.text",
		GenAIRetrievalTopK:                   "gen_ai.retrieval.top_k",
		GenAISystemInstructions:              "gen_ai.system_instructions",
		GenAITokenType:                       "gen_ai.token.type",
		GenAIToolCallArguments:               "gen_ai.tool.call.arguments",
		GenAIToolCallID:                      "gen_ai.tool.call.id",
		GenAIToolCallResult:                  "gen_ai.tool.call.result",
		GenAIToolDefinitions:                 "gen_ai.tool.definitions",
		GenAIToolDescription:                 "gen_ai.tool.description",
		GenAIToolName:                        "gen_ai.tool.name",
		GenAIToolType:                        "gen_ai.tool.type",
		GenAIUsageAudioCacheReadInputTokens:  "gen_ai.usage.audio.cache_read.input_tokens",
		GenAIUsageAudioInputTokens:           "gen_ai.usage.audio.input_tokens",
		GenAIUsageAudioOutputTokens:          "gen_ai.usage.audio.output_tokens",
		GenAIUsageCacheReadInputTokens:       "gen_ai.usage.cache_read.input_tokens",
		GenAIUsageCacheWriteInputTokens:      "gen_ai.usage.cache_write.input_tokens",
		GenAIUsageImageCacheReadInputTokens:  "gen_ai.usage.image.cache_read.input_tokens",
		GenAIUsageImageInputTokens:           "gen_ai.usage.image.input_tokens",
		GenAIUsageImageOutputTokens:          "gen_ai.usage.image.output_tokens",
		GenAIUsageInputTokens:                "gen_ai.usage.input_tokens",
		GenAIUsageOutputTokens:               "gen_ai.usage.output_tokens",
		GenAIUsageReasoningOutputTokens:      "gen_ai.usage.reasoning.output_tokens",
		GenAIUsageTextCacheReadInputTokens:   "gen_ai.usage.text.cache_read.input_tokens",
		GenAIUsageTextInputTokens:            "gen_ai.usage.text.input_tokens",
		GenAIUsageTextOutputTokens:           "gen_ai.usage.text.output_tokens",
		GenAIWorkflowName:                    "gen_ai.workflow.name",
	}
	if len(all) != GenAISemconvAttributeCount {
		t.Fatalf("键数 %d != 注册表声明 %d", len(all), GenAISemconvAttributeCount)
	}
	seen := map[string]bool{}
	for goName, wire := range all {
		if goName != wire {
			t.Fatalf("常量值漂移: %s != %s", goName, wire)
		}
		if seen[wire] {
			t.Fatalf("重复键: %s", wire)
		}
		seen[wire] = true
	}
	if GenAISemconvRevision != "fee465db333bdd6a7d2faa320edab5cf3101a4f4" {
		t.Fatalf("revision 漂移: %s", GenAISemconvRevision)
	}
	if GenAISemconvSchemaURL != "https://opentelemetry.io/schemas/gen-ai-dev/1.42.0-dev" {
		t.Fatalf("schema url 漂移: %s", GenAISemconvSchemaURL)
	}
	if GenAICoreSemconvSchemaURL != "https://opentelemetry.io/schemas/1.44.0" {
		t.Fatalf("core schema url 漂移: %s", GenAICoreSemconvSchemaURL)
	}
}
