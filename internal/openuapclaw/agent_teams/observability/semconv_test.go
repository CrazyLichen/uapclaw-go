package observability

import (
	"testing"
)

func TestGenAI常量值与Python一致(t *testing.T) {
	tests := []struct {
		name     string
		got      string
		expected string
	}{
		// legacy OpenLLMetry 键已随 22.4 删除（gen_ai.system / gen_ai.prompt /
		// gen_ai.completion / usage.prompt_tokens 族 / finish_reason 单数 /
		// time_to_first_token_ms / tool.input / tool.output / tool.id），
		// v2 标准键对齐见 TestGenAISemconv_注册表完整性。
		{"GenAIRequestModel", GenAIRequestModel, "gen_ai.request.model"},
		{"GenAIRequestTemperature", GenAIRequestTemperature, "gen_ai.request.temperature"},
		{"GenAIRequestTopP", GenAIRequestTopP, "gen_ai.request.top_p"},
		{"GenAIRequestMaxTokens", GenAIRequestMaxTokens, "gen_ai.request.max_tokens"},
		{"GenAIResponseModel", GenAIResponseModel, "gen_ai.response.model"},
		{"GenAIToolName", GenAIToolName, "gen_ai.tool.name"},
		{"GenAIToolCallID", GenAIToolCallID, "gen_ai.tool.call.id"},
		{"GenAIToolCallArguments", GenAIToolCallArguments, "gen_ai.tool.call.arguments"},
		{"GenAIToolCallResult", GenAIToolCallResult, "gen_ai.tool.call.result"},
	}
	for _, tt := range tests {
		if tt.got != tt.expected {
			t.Errorf("%s: 期望 %q，实际 %q", tt.name, tt.expected, tt.got)
		}
	}
}

func TestAgentTeam常量值与Python一致(t *testing.T) {
	tests := []struct {
		name     string
		got      string
		expected string
	}{
		{"ATTeamName", ATTeamName, "agentteam.team.name"},
		{"ATTeamDisplayName", ATTeamDisplayName, "agentteam.team.display_name"},
		{"ATEventType", ATEventType, "agentteam.event_type"},
		{"ATAgentID", ATAgentID, "agentteam.agent.id"},
		{"ATMemberName", ATMemberName, "agentteam.member.name"},
		{"ATTaskID", ATTaskID, "agentteam.task.id"},
		{"ATMessageID", ATMessageID, "agentteam.message.id"},
	}
	for _, tt := range tests {
		if tt.got != tt.expected {
			t.Errorf("%s: 期望 %q，实际 %q", tt.name, tt.expected, tt.got)
		}
	}
}

func TestDeepAgent常量值与Python一致(t *testing.T) {
	if DATaskIteration != "deepagent.task.iteration" {
		t.Errorf("期望 deepagent.task.iteration，实际 %s", DATaskIteration)
	}
	if DATaskIsFollowUp != "deepagent.task.is_follow_up" {
		t.Errorf("期望 deepagent.task.is_follow_up，实际 %s", DATaskIsFollowUp)
	}
}

// TestSemconvV2键齐备 验证轨迹 schema v2 语义约定键全集与 Python 一致。
// Python: extensions/observability/semconv.py + gen_ai_semconv.py + tool_outcome.py:27
func TestSemconvV2键齐备(t *testing.T) {
	if TrajectorySpanSchemaVersion != "2" {
		t.Fatalf("schema version 漂移: %q", TrajectorySpanSchemaVersion)
	}
	keys := map[string]string{
		// openjiuwen.* 轨迹与关联（semconv.py:47-125）
		UCTraceRoot:                     "uapclaw.trace.root",
		UCSpanInput:                     "uapclaw.span.input",
		UCSpanOutput:                    "uapclaw.span.output",
		UCRequestID:                     "uapclaw.request.id",
		UCRequestMessageCount:           "uapclaw.request.message_count",
		UCRunID:                         "uapclaw.run.id",
		UCTurnID:                        "uapclaw.turn.id",
		UCTurnNumber:                    "uapclaw.turn.number",
		UCStepID:                        "uapclaw.step.id",
		UCStepNumber:                    "uapclaw.step.number",
		UCInferenceID:                   "uapclaw.inference.id",
		UCInferenceInputObserved:        "uapclaw.inference.input_observed",
		UCRequestNumber:                 "uapclaw.request.number",
		UCRequestPurpose:                "uapclaw.request.purpose",
		UCTrajectoryRecordKind:          "uapclaw.trajectory.record.kind",
		UCTrajectorySchemaVersion:       "uapclaw.trajectory.schema_version",
		UCTrajectoryEventID:             "uapclaw.trajectory.event_id",
		UCTrajectoryEventKind:           "uapclaw.trajectory.event_kind",
		UCTrajectorySubjectID:           "uapclaw.trajectory.subject_id",
		UCTrajectorySequenceEpoch:       "uapclaw.trajectory.sequence_epoch",
		UCTrajectorySubjectSequence:     "uapclaw.trajectory.subject_sequence",
		UCTrajectoryRecordedAtUnixNano:  "uapclaw.trajectory.recorded_at_unix_nano",
		UCTrajectoryPayload:             "uapclaw.trajectory.payload",
		UCAgentMode:                     "uapclaw.agent.mode",
		UCExecutionSubjectID:            "uapclaw.execution.subject.id",
		UCExecutionSubjectDisplayName:   "uapclaw.execution.subject.display_name",
		UCExecutionSubjectKind:          "uapclaw.execution.subject.kind",
		UCExecutionSubjectParentID:      "uapclaw.execution.subject.parent_id",
		UCExecutionSubjectSessionID:     "uapclaw.execution.subject.session_id",
		UCExecutionSubjectRequestNumber: "uapclaw.execution.subject.request.number",
		UCGenAIUsageTotalCost:           "uapclaw.gen_ai.usage.total_cost",
		UCGenAIInputMessageProvenance:   "uapclaw.gen_ai.input.message_provenance",
		UCGenAIResponseTotalLatencyMs:   "uapclaw.gen_ai.response.total_latency_ms",
		UCToolAuthoritative:             "uapclaw.tool.authoritative",
		ErrorType:                       "error.type",
		// 标准 GenAI 键（gen_ai_semconv.py）
		GenAIConversationID:             "gen_ai.conversation.id",
		GenAIOperationName:              "gen_ai.operation.name",
		GenAIAgentName:                  "gen_ai.agent.name",
		GenAIProviderName:               "gen_ai.provider.name",
		GenAIRequestTopK:                "gen_ai.request.top_k",
		GenAIRequestSeed:                "gen_ai.request.seed",
		GenAIRequestChoiceCount:         "gen_ai.request.choice.count",
		GenAIRequestPresencePenalty:     "gen_ai.request.presence_penalty",
		GenAIRequestFrequencyPenalty:    "gen_ai.request.frequency_penalty",
		GenAIRequestReasoningLevel:      "gen_ai.request.reasoning.level",
		GenAIRequestStream:              "gen_ai.request.stream",
		GenAIRequestStopSequences:       "gen_ai.request.stop_sequences",
		GenAIResponseFinishReasons:      "gen_ai.response.finish_reasons",
		GenAIResponseID:                 "gen_ai.response.id",
		GenAIResponseTimeToFirstChunk:   "gen_ai.response.time_to_first_chunk",
		GenAIUsageInputTokens:           "gen_ai.usage.input_tokens",
		GenAIUsageOutputTokens:          "gen_ai.usage.output_tokens",
		GenAIUsageCacheReadInputTokens:  "gen_ai.usage.cache_read.input_tokens",
		GenAIUsageReasoningOutputTokens: "gen_ai.usage.reasoning.output_tokens",
		GenAIToolCallArguments:          "gen_ai.tool.call.arguments",
		GenAIToolCallID:                 "gen_ai.tool.call.id",
		GenAIToolCallResult:             "gen_ai.tool.call.result",
		GenAIToolDefinitions:            "gen_ai.tool.definitions",
		GenAISystemInstructions:         "gen_ai.system_instructions",
		GenAIInputMessages:              "gen_ai.input.messages",
		GenAIOutputMessages:             "gen_ai.output.messages",
	}
	for got, want := range keys {
		if got != want {
			t.Fatalf("semconv 键漂移: got %q want %q", got, want)
		}
	}
	if ToolReportedFailure != "ToolReportedFailure" {
		t.Fatalf("tool_outcome 常量漂移: %q", ToolReportedFailure)
	}
}

// TestTrajectory闭集 验证 record kind 与 event kind 闭集成员与 Python 一致。
// Python: semconv.py:225-236
func TestTrajectory闭集(t *testing.T) {
	wantKinds := []string{"turn", "step", "inference", "reasoning", "tool", "agent", "event"}
	if len(TrajectoryRecordKinds) != len(wantKinds) {
		t.Fatalf("record kind 闭集成员数漂移: %v", TrajectoryRecordKinds)
	}
	for _, kind := range wantKinds {
		if _, ok := TrajectoryRecordKinds[kind]; !ok {
			t.Fatalf("record kind 缺失: %q", kind)
		}
	}
	wantEvents := []string{"context.window.commit", "compaction.completed", "ask_user.requested", "ask_user.resolved"}
	if len(TrajectoryEventKinds) != len(wantEvents) {
		t.Fatalf("event kind 闭集成员数漂移: %v", TrajectoryEventKinds)
	}
	for _, kind := range wantEvents {
		if _, ok := TrajectoryEventKinds[kind]; !ok {
			t.Fatalf("event kind 缺失: %q", kind)
		}
	}
}

// TestSemconv扩展键对照Python 22.4 批补齐的 uapclaw.* 扩展键全表，
// 逐键对照 Python semconv.py（openjiuwen.* → uapclaw.* 前缀替换）。
func TestSemconv扩展键对照Python(t *testing.T) {
	cases := []struct {
		got  string
		want string // Python wire 值前缀替换后
	}{
		// gen_ai 扩展命名空间（semconv.py:99-142）
		{UCGenAIUsageInputCost, "uapclaw.gen_ai.usage.input_cost"},
		{UCGenAIUsageOutputCost, "uapclaw.gen_ai.usage.output_cost"},
		{UCGenAIUsageTotalCost, "uapclaw.gen_ai.usage.total_cost"},
		{UCGenAIResponsePromptTokenIds, "uapclaw.gen_ai.response.prompt_token_ids"},
		{UCGenAIResponseCompletionTokenIds, "uapclaw.gen_ai.response.completion_token_ids"},
		{UCGenAIResponseLogprobs, "uapclaw.gen_ai.response.logprobs"},
		{UCGenAIResponseParserResult, "uapclaw.gen_ai.response.parser_result"},
		{UCGenAIResponseProviderMetadata, "uapclaw.gen_ai.response.provider_metadata"},
		{UCGenAIResponseProviderContent, "uapclaw.gen_ai.response.provider_content"},
		{UCGenAIInputMessageProvenance, "uapclaw.gen_ai.input.message_provenance"},
		{UCGenAIReasoningTiming, "uapclaw.gen_ai.reasoning.timing"},
		{UCGenAIResponseTotalLatencyMs, "uapclaw.gen_ai.response.total_latency_ms"},
		{UCGenAIResponseTpotMs, "uapclaw.gen_ai.response.tpot_ms"},
		{UCGenAIResponseTimeToFirstByteMs, "uapclaw.gen_ai.response.time_to_first_byte_ms"},
		{UCGenAIResponseTimeToFirstTokenMs, "uapclaw.gen_ai.response.time_to_first_token_ms"},
		{UCGenAIReasoningDurationMs, "uapclaw.gen_ai.reasoning.duration_ms"},
		// stream 族（semconv.py:145-167）
		{UCEventSequence, "uapclaw.event.sequence"},
		{UCStreamKind, "uapclaw.stream.kind"},
		{UCStreamText, "uapclaw.stream.text"},
		{UCStreamToolCallArgumentsDelta, "uapclaw.stream.tool_call.arguments_delta"},
		{UCStreamFrameEvent, "uapclaw.stream.chunk"},
		{UCStreamOpenEvent, "uapclaw.stream.open"},
		{UCStreamPhaseOpenEvent, "uapclaw.stream.phase.open"},
		{UCStreamPhaseCloseEvent, "uapclaw.stream.phase.close"},
		{UCStreamCloseEvent, "uapclaw.stream.close"},
		{UCStreamPhaseFirstSequence, "uapclaw.stream.phase.first_sequence"},
		{UCStreamPhaseLastSequence, "uapclaw.stream.phase.last_sequence"},
		{UCStreamFrameCount, "uapclaw.stream.frame_count"},
		// 轨迹补漏（semconv.py:39-97）
		{UCTraceComplete, "uapclaw.trace.complete"},
		{UCTraceForcedClose, "uapclaw.trace.forced_close"},
		{UCSpanForcedClose, "uapclaw.span.forced_close"},
		{UCSpanForcedCloseReason, "uapclaw.span.forced_close.reason"},
		{UCToolResourceID, "uapclaw.tool.resource_id"},
		{UCToolProtocol, "uapclaw.tool.protocol"},
		{UCModelGroupID, "uapclaw.model_group.id"},
		{UCModelGroupRouteID, "uapclaw.model_group.route_id"},
		{UCRequestRetryCount, "uapclaw.request.retry_count"},
		{UCContextOperationID, "uapclaw.context.operation.id"},
		{UCCompactionNumber, "uapclaw.compaction.number"},
		// agentteam 补漏（semconv.py:203-209）
		{ATTeamLeader, "agentteam.team.leader"},
		{ATTaskTag, "agentteam.task.tag"},
		{ATTaskRecovered, "agentteam.task.recovered"},
		{ATPlanApproved, "agentteam.plan.approved"},
		{ATPlanSubmittedBy, "agentteam.plan.submitted_by"},
		// deepagent 补漏（semconv.py:217）
		{DATaskLoopEvent, "deepagent.task.loop_event"},
		// 值常量（semconv.py:239）
		{GenAIReasoningTimingUnmeasured, "unmeasured: non-streaming call"},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("扩展键漂移: got %q want %q", c.got, c.want)
		}
		if seen[c.got] {
			t.Errorf("重复键: %q", c.got)
		}
		seen[c.got] = true
	}
}
