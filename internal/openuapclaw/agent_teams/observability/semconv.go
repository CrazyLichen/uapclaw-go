package observability

// uapclaw.* / agentteam.* / deepagent.* 项目扩展语义约定。
//
// 标准 GenAI 键在 gen_ai_semconv.go（生成件，整件替换）；本文件只收
// Python semconv.py 中的项目扩展键，wire 前缀按 22.3 品牌口径
// openjiuwen.* → uapclaw.*、openjiuwen.gen_ai.* → uapclaw.gen_ai.*。

// ──────────────────────────── 常量 ────────────────────────────

// uapclaw.* — 轨迹与关联属性。
// Python: extensions/observability/semconv.py:38-97（逐条对照，前缀替换）
const (
	// UCTraceRoot 根 span 标记
	// Python: semconv.py:38 OJ_TRACE_ROOT
	UCTraceRoot = "uapclaw.trace.root"
	// UCSpanInput 无专用标准载体的 span 输入（JSON 字符串，脱敏/截断同 prompt 策略）
	// Python: semconv.py:46 OJ_SPAN_INPUT
	UCSpanInput = "uapclaw.span.input"
	// UCSpanOutput 无专用标准载体的 span 输出（JSON 字符串）
	// Python: semconv.py:47 OJ_SPAN_OUTPUT
	UCSpanOutput = "uapclaw.span.output"
	// UCRequestID 请求标识
	// Python: semconv.py:48 OJ_REQUEST_ID
	UCRequestID = "uapclaw.request.id"
	// UCRequestMessageCount 请求消息条数
	// Python: semconv.py:49 OJ_REQUEST_MESSAGE_COUNT
	UCRequestMessageCount = "uapclaw.request.message_count"
	// UCRunID 运行标识
	// Python: semconv.py:50 OJ_RUN_ID
	UCRunID = "uapclaw.run.id"
	// UCTurnID 轮次标识
	// Python: semconv.py:51 OJ_TURN_ID
	UCTurnID = "uapclaw.turn.id"
	// UCTurnNumber 轮次序号（1 起）
	// Python: semconv.py:52 OJ_TURN_NUMBER
	UCTurnNumber = "uapclaw.turn.number"
	// UCStepID 步骤标识
	// Python: semconv.py:53 OJ_STEP_ID
	UCStepID = "uapclaw.step.id"
	// UCStepNumber 步骤序号
	// Python: semconv.py:54 OJ_STEP_NUMBER
	UCStepNumber = "uapclaw.step.number"
	// UCInferenceID 推理 span 标识
	// Python: semconv.py:55 OJ_INFERENCE_ID
	UCInferenceID = "uapclaw.inference.id"
	// UCInferenceInputObserved false=推理未观测到请求本身（缺省=已观测）
	// Python: semconv.py:60 OJ_INFERENCE_INPUT_OBSERVED
	UCInferenceInputObserved = "uapclaw.inference.input_observed"
	// UCRequestNumber 请求序号
	// Python: semconv.py:61 OJ_REQUEST_NUMBER
	UCRequestNumber = "uapclaw.request.number"
	// UCRequestPurpose 请求用途（assistant / compaction …）
	// Python: semconv.py:62 OJ_REQUEST_PURPOSE
	UCRequestPurpose = "uapclaw.request.purpose"
	// UCRequestRetryCount 传输层在本次响应前完成的重试次数
	// Python: semconv.py:67 OJ_REQUEST_RETRY_COUNT
	UCRequestRetryCount = "uapclaw.request.retry_count"
	// UCModelGroupID 模型组标识
	// Python: semconv.py:71 OJ_MODEL_GROUP_ID
	UCModelGroupID = "uapclaw.model_group.id"
	// UCModelGroupRouteID 模型组路由标识
	// Python: semconv.py:72 OJ_MODEL_GROUP_ROUTE_ID
	UCModelGroupRouteID = "uapclaw.model_group.route_id"
	// UCContextOperationID 上下文操作标识（压缩等）
	// Python: semconv.py:73 OJ_CONTEXT_OPERATION_ID
	UCContextOperationID = "uapclaw.context.operation.id"
	// UCCompactionNumber 压缩操作在主体内的序号（1 起）
	// Python: semconv.py:78 OJ_COMPACTION_NUMBER
	UCCompactionNumber = "uapclaw.compaction.number"
	// UCTrajectoryRecordKind 轨迹记录类别（闭集见 TrajectoryRecordKinds）
	// Python: semconv.py:79 OJ_TRAJECTORY_RECORD_KIND
	UCTrajectoryRecordKind = "uapclaw.trajectory.record.kind"
	// UCTrajectorySchemaVersion span 级单一契约版本
	// Python: semconv.py:82 OJ_TRAJECTORY_SCHEMA_VERSION
	UCTrajectorySchemaVersion = "uapclaw.trajectory.schema_version"
	// UCTrajectoryEventID v2 事件唯一标识
	// Python: semconv.py:84 OJ_TRAJECTORY_EVENT_ID
	UCTrajectoryEventID = "uapclaw.trajectory.event_id"
	// UCTrajectoryEventKind v2 事件类别（闭集见 TrajectoryEventKinds）
	// Python: semconv.py:85 OJ_TRAJECTORY_EVENT_KIND
	UCTrajectoryEventKind = "uapclaw.trajectory.event_kind"
	// UCTrajectorySubjectID 事件归属主体
	// Python: semconv.py:86 OJ_TRAJECTORY_SUBJECT_ID
	UCTrajectorySubjectID = "uapclaw.trajectory.subject_id"
	// UCTrajectorySequenceEpoch 序号纪元
	// Python: semconv.py:87 OJ_TRAJECTORY_SEQUENCE_EPOCH
	UCTrajectorySequenceEpoch = "uapclaw.trajectory.sequence_epoch"
	// UCTrajectorySubjectSequence 主体内单调序号
	// Python: semconv.py:88 OJ_TRAJECTORY_SUBJECT_SEQUENCE
	UCTrajectorySubjectSequence = "uapclaw.trajectory.subject_sequence"
	// UCTrajectoryRecordedAtUnixNano 记录时刻（纳秒）
	// Python: semconv.py:89 OJ_TRAJECTORY_RECORDED_AT_UNIX_NANO
	UCTrajectoryRecordedAtUnixNano = "uapclaw.trajectory.recorded_at_unix_nano"
	// UCTrajectoryPayload 事件载荷（JSON 字符串）
	// Python: semconv.py:90 OJ_TRAJECTORY_PAYLOAD
	UCTrajectoryPayload = "uapclaw.trajectory.payload"
	// UCAgentMode 宿主运行的规范 agent 模式
	// Python: semconv.py:91 OJ_AGENT_MODE
	UCAgentMode = "uapclaw.agent.mode"
	// UCExecutionSubjectID 执行主体标识
	// Python: semconv.py:92 OJ_EXECUTION_SUBJECT_ID
	UCExecutionSubjectID = "uapclaw.execution.subject.id"
	// UCExecutionSubjectDisplayName 执行主体展示名
	// Python: semconv.py:93 OJ_EXECUTION_SUBJECT_DISPLAY_NAME
	UCExecutionSubjectDisplayName = "uapclaw.execution.subject.display_name"
	// UCExecutionSubjectKind 执行主体类别
	// Python: semconv.py:94 OJ_EXECUTION_SUBJECT_KIND
	UCExecutionSubjectKind = "uapclaw.execution.subject.kind"
	// UCExecutionSubjectParentID 执行主体父标识
	// Python: semconv.py:95 OJ_EXECUTION_SUBJECT_PARENT_ID
	UCExecutionSubjectParentID = "uapclaw.execution.subject.parent_id"
	// UCExecutionSubjectSessionID 执行主体归属会话
	// Python: semconv.py:96 OJ_EXECUTION_SUBJECT_SESSION_ID
	UCExecutionSubjectSessionID = "uapclaw.execution.subject.session_id"
	// UCExecutionSubjectRequestNumber 执行主体请求序号
	// Python: semconv.py:97 OJ_EXECUTION_SUBJECT_REQUEST_NUMBER
	UCExecutionSubjectRequestNumber = "uapclaw.execution.subject.request.number"
	// UCEventSequence 事件序号
	// Python: semconv.py:144 OJ_EVENT_SEQUENCE
	UCEventSequence = "uapclaw.event.sequence"
	// UCToolResourceID 工具资源 id
	// Python: semconv.py:169 OJ_TOOL_RESOURCE_ID（wire 值勘误：原 Go 值 resource.id 对齐为 resource_id）
	UCToolResourceID = "uapclaw.tool.resource_id"
	// UCToolProtocol 工具协议
	// Python: semconv.py:170 OJ_TOOL_PROTOCOL
	UCToolProtocol = "uapclaw.tool.protocol"
	// UCToolAuthoritative 工具可归位到引发它的推理请求
	// Python: semconv.py:171 OJ_TOOL_AUTHORITATIVE
	UCToolAuthoritative = "uapclaw.tool.authoritative"
	// ErrorType 错误类别
	// Python: semconv.py:173 ERROR_TYPE
	ErrorType = "error.type"
)

// uapclaw.gen_ai.* — 标准不建模的事实的扩展命名空间。
// Python: semconv.py:99-142（前缀替换）
const (
	// UCGenAIUsageInputCost 输入费用
	// Python: semconv.py:99 OJ_GEN_AI_USAGE_INPUT_COST
	UCGenAIUsageInputCost = "uapclaw.gen_ai.usage.input_cost"
	// UCGenAIUsageOutputCost 输出费用
	// Python: semconv.py:100 OJ_GEN_AI_USAGE_OUTPUT_COST
	UCGenAIUsageOutputCost = "uapclaw.gen_ai.usage.output_cost"
	// UCGenAIUsageTotalCost 总费用
	// Python: semconv.py:101 OJ_GEN_AI_USAGE_TOTAL_COST
	UCGenAIUsageTotalCost = "uapclaw.gen_ai.usage.total_cost"
	// UCGenAIResponsePromptTokenIds 响应的 prompt token id 列表
	// Python: semconv.py:102 OJ_GEN_AI_RESPONSE_PROMPT_TOKEN_IDS
	UCGenAIResponsePromptTokenIds = "uapclaw.gen_ai.response.prompt_token_ids"
	// UCGenAIResponseCompletionTokenIds 响应的 completion token id 列表
	// Python: semconv.py:103 OJ_GEN_AI_RESPONSE_COMPLETION_TOKEN_IDS
	UCGenAIResponseCompletionTokenIds = "uapclaw.gen_ai.response.completion_token_ids"
	// UCGenAIResponseLogprobs 响应 logprobs
	// Python: semconv.py:104 OJ_GEN_AI_RESPONSE_LOGPROBS
	UCGenAIResponseLogprobs = "uapclaw.gen_ai.response.logprobs"
	// UCGenAIResponseParserResult 解析器结果
	// Python: semconv.py:105 OJ_GEN_AI_RESPONSE_PARSER_RESULT
	UCGenAIResponseParserResult = "uapclaw.gen_ai.response.parser_result"
	// UCGenAIResponseProviderMetadata 响应的厂商元数据
	// Python: semconv.py:106 OJ_GEN_AI_RESPONSE_PROVIDER_METADATA
	UCGenAIResponseProviderMetadata = "uapclaw.gen_ai.response.provider_metadata"
	// UCGenAIResponseProviderContent 响应的厂商原始内容
	// Python: semconv.py:107 OJ_GEN_AI_RESPONSE_PROVIDER_CONTENT
	UCGenAIResponseProviderContent = "uapclaw.gen_ai.response.provider_content"
	// UCGenAIInputMessageProvenance 输入消息来源（附件等）
	// Python: semconv.py:108 OJ_GEN_AI_INPUT_MESSAGE_PROVENANCE
	UCGenAIInputMessageProvenance = "uapclaw.gen_ai.input.message_provenance"
	// UCGenAIReasoningTiming 推理时序标注
	// Python: semconv.py:109 OJ_GEN_AI_REASONING_TIMING
	UCGenAIReasoningTiming = "uapclaw.gen_ai.reasoning.timing"
	// UCGenAIResponseTotalLatencyMs 整次调用端到端毫秒时长
	// Python: semconv.py:138 OJ_GEN_AI_RESPONSE_TOTAL_LATENCY_MS
	UCGenAIResponseTotalLatencyMs = "uapclaw.gen_ai.response.total_latency_ms"
	// UCGenAIResponseTpotMs 每输出 token 平均毫秒时长
	// Python: semconv.py:139 OJ_GEN_AI_RESPONSE_TPOT_MS
	UCGenAIResponseTpotMs = "uapclaw.gen_ai.response.tpot_ms"
	// UCGenAIResponseTimeToFirstByteMs 响应首字节时延（毫秒）
	// Python: semconv.py:140 OJ_GEN_AI_RESPONSE_TIME_TO_FIRST_BYTE_MS
	UCGenAIResponseTimeToFirstByteMs = "uapclaw.gen_ai.response.time_to_first_byte_ms"
	// UCGenAIResponseTimeToFirstTokenMs 首个携带模型输出块时延（毫秒，TTFT）
	// Python: semconv.py:141 OJ_GEN_AI_RESPONSE_TIME_TO_FIRST_TOKEN_MS
	UCGenAIResponseTimeToFirstTokenMs = "uapclaw.gen_ai.response.time_to_first_token_ms"
	// UCGenAIReasoningDurationMs 推理时长（毫秒）
	// Python: semconv.py:142 OJ_GEN_AI_REASONING_DURATION_MS
	UCGenAIReasoningDurationMs = "uapclaw.gen_ai.reasoning.duration_ms"
)

// uapclaw.stream.* — 模型流帧与 phase 标记。
// Python: semconv.py:145-167
const (
	// UCStreamKind 流类别
	// Python: semconv.py:145 OJ_STREAM_KIND
	UCStreamKind = "uapclaw.stream.kind"
	// UCStreamText 流文本片段
	// Python: semconv.py:146 OJ_STREAM_TEXT
	UCStreamText = "uapclaw.stream.text"
	// UCStreamToolCallArgumentsDelta 工具调用参数增量
	// Python: semconv.py:147 OJ_STREAM_TOOL_CALL_ARGUMENTS_DELTA
	UCStreamToolCallArgumentsDelta = "uapclaw.stream.tool_call.arguments_delta"
	// UCStreamFrameEvent 单个流帧（走 frame 通道避免 span 事件上限逐出）
	// Python: semconv.py:153 OJ_STREAM_FRAME_EVENT
	UCStreamFrameEvent = "uapclaw.stream.chunk"
	// UCStreamOpenEvent 流打开标记
	// Python: semconv.py:158 OJ_STREAM_OPEN_EVENT
	UCStreamOpenEvent = "uapclaw.stream.open"
	// UCStreamPhaseOpenEvent phase 打开标记
	// Python: semconv.py:159 OJ_STREAM_PHASE_OPEN_EVENT
	UCStreamPhaseOpenEvent = "uapclaw.stream.phase.open"
	// UCStreamPhaseCloseEvent phase 关闭标记
	// Python: semconv.py:160 OJ_STREAM_PHASE_CLOSE_EVENT
	UCStreamPhaseCloseEvent = "uapclaw.stream.phase.close"
	// UCStreamCloseEvent 流关闭标记
	// Python: semconv.py:161 OJ_STREAM_CLOSE_EVENT
	UCStreamCloseEvent = "uapclaw.stream.close"
	// UCStreamPhaseFirstSequence phase 起始帧序号
	// Python: semconv.py:165 OJ_STREAM_PHASE_FIRST_SEQUENCE
	UCStreamPhaseFirstSequence = "uapclaw.stream.phase.first_sequence"
	// UCStreamPhaseLastSequence phase 结束帧序号
	// Python: semconv.py:166 OJ_STREAM_PHASE_LAST_SEQUENCE
	UCStreamPhaseLastSequence = "uapclaw.stream.phase.last_sequence"
	// UCStreamFrameCount 帧总数
	// Python: semconv.py:167 OJ_STREAM_FRAME_COUNT
	UCStreamFrameCount = "uapclaw.stream.frame_count"
)

// GenAI 标准键以外的项目附属键。
const (
	// PromptAttachmentHistoryKind 附件历史条目类型值（callback_handler.py:1926）
	PromptAttachmentHistoryKind = "prompt_attachment_history"
)

// agentteam.* — Team 协作属性（监控处理器）。
// Python: semconv.py:179-209 AT_* 常量
const (
	// ATTeamName agentteam.team.name 属性键
	ATTeamName = "agentteam.team.name"
	// ATTeamDisplayName agentteam.team.display_name 属性键
	ATTeamDisplayName = "agentteam.team.display_name"
	// ATTeamID agentteam.team.id 属性键（Python semconv.py:179 AT_TEAM_ID，22.3 W4 补齐）
	ATTeamID = "agentteam.team.id"
	// ATTeamLeader agentteam.team.leader 属性键
	ATTeamLeader = "agentteam.team.leader"
	// ATEventType agentteam.event_type 属性键
	ATEventType = "agentteam.event_type"
	// ATAgentID agentteam.agent.id 属性键
	ATAgentID = "agentteam.agent.id"
	// ATAgentRole agentteam.agent.role 属性键
	ATAgentRole = "agentteam.agent.role"
	// ATAgentInput agentteam.agent.input 属性键
	ATAgentInput = "agentteam.agent.input"
	// ATAgentOutput agentteam.agent.output 属性键
	ATAgentOutput = "agentteam.agent.output"
	// ATMemberName agentteam.member.name 属性键
	ATMemberName = "agentteam.member.name"
	// ATMemberStatusOld agentteam.member.status.old 属性键
	ATMemberStatusOld = "agentteam.member.status.old"
	// ATMemberStatusNew agentteam.member.status.new 属性键
	ATMemberStatusNew = "agentteam.member.status.new"
	// ATMemberRestartReason agentteam.member.restart_reason 属性键
	ATMemberRestartReason = "agentteam.member.restart_reason"
	// ATMemberRestartCount agentteam.member.restart_count 属性键
	ATMemberRestartCount = "agentteam.member.restart_count"
	// ATMemberShutdownForce agentteam.member.shutdown_force 属性键
	ATMemberShutdownForce = "agentteam.member.shutdown_force"
	// ATMessageID agentteam.message.id 属性键
	ATMessageID = "agentteam.message.id"
	// ATMessageFrom agentteam.message.from 属性键
	ATMessageFrom = "agentteam.message.from"
	// ATMessageTo agentteam.message.to 属性键
	ATMessageTo = "agentteam.message.to"
	// ATMessageBroadcast agentteam.message.broadcast 属性键
	ATMessageBroadcast = "agentteam.message.broadcast"
	// ATTaskID agentteam.task.id 属性键
	ATTaskID = "agentteam.task.id"
	// ATTaskStatus agentteam.task.status 属性键
	ATTaskStatus = "agentteam.task.status"
	// ATTaskAssignee agentteam.task.assignee 属性键
	ATTaskAssignee = "agentteam.task.assignee"
	// ATTaskTag agentteam.task.tag 属性键
	// Python: semconv.py:203 AT_TASK_TAG
	ATTaskTag = "agentteam.task.tag"
	// ATTaskRecovered 暂停/恢复周期重建的任务 span 标记
	// Python: semconv.py:206 AT_TASK_RECOVERED
	ATTaskRecovered = "agentteam.task.recovered"
	// ATPlanApproved 计划已批准标记
	// Python: semconv.py:208 AT_PLAN_APPROVED
	ATPlanApproved = "agentteam.plan.approved"
	// ATPlanSubmittedBy 计划提交者
	// Python: semconv.py:209 AT_PLAN_SUBMITTED_BY
	ATPlanSubmittedBy = "agentteam.plan.submitted_by"
)

// deepagent.* — DeepAgent task-loop 属性（Rail）。
// Python: semconv.py:215-217 DA_* 常量
const (
	// DATaskIteration deepagent.task.iteration 属性键
	DATaskIteration = "deepagent.task.iteration"
	// DATaskIsFollowUp deepagent.task.is_follow_up 属性键
	DATaskIsFollowUp = "deepagent.task.is_follow_up"
	// DATaskLoopEvent 触发任务迭代的事件
	DATaskLoopEvent = "deepagent.task.loop_event"
)

// ToolReportedFailure 工具结果报告自身失败（区别于框架侧异常）。
// Python: extensions/observability/tool_outcome.py:27
const ToolReportedFailure = "ToolReportedFailure"

// TrajectorySpanSchemaVersion span 级单一契约版本。
// Python: semconv.py:83 TRAJECTORY_SPAN_SCHEMA_VERSION
const TrajectorySpanSchemaVersion = "2"

// TrajectoryRecordKindInference 推理记录类别。
// Python: semconv.py:226 "inference"
const TrajectoryRecordKindInference = "inference"

// TrajectoryRecordKinds OJ_TRAJECTORY_RECORD_KIND 取值闭集。
// Python: semconv.py:226 TRAJECTORY_RECORD_KINDS
var TrajectoryRecordKinds = map[string]struct{}{
	"turn": {}, "step": {}, "inference": {}, "reasoning": {}, "tool": {}, "agent": {}, "event": {},
}

// TrajectoryEventKinds OJ_TRAJECTORY_EVENT_KIND 取值闭集。
// Python: semconv.py:229-234 TRAJECTORY_EVENT_KINDS
var TrajectoryEventKinds = map[string]struct{}{
	"context.window.commit": {}, "compaction.completed": {}, "ask_user.requested": {}, "ask_user.resolved": {},
}

// GenAIReasoningTimingUnmeasured 无法测量推理时长时 OJ_GEN_AI_REASONING_TIMING 的取值。
// Python: semconv.py:239 OJ_GEN_AI_REASONING_TIMING_UNMEASURED
const GenAIReasoningTimingUnmeasured = "unmeasured: non-streaming call"
