package subagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/rail"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/execution_subject"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	subagentlifecycle "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// observableStreamSubagent 具备公共流能力的子代理可选接口。
// Python: getattr(subagent, "stream", None)（task_tool.py:120）
type observableStreamSubagent interface {
	// Stream 流式执行子代理并返回流块通道
	Stream(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (<-chan stream.Schema, error)
}

// taskToolForwardingSubagent 把子代理流块转发给事件钩子的代理包装。
// Python: task_tool_events._ActivityForwardingSubagent（流块先 forward 再交给 TaskTool）
type taskToolForwardingSubagent struct {
	// DeepAgentInterface 被包装的真实子代理
	interfaces.DeepAgentInterface
	// forwarder 事件钩子注入的流块转发器
	forwarder TaskToolChunkForwarder
}

// taskChildSession 亲和子代理会话能力（创建后需 PreRun/PostRun 生命周期）。
// Python: kv_cache_subagent_lifecycle.create_subagent_session 返回的 Session。
type taskChildSession interface {
	sessioninterfaces.SessionFacade
	// PreRun 会话预运行
	PreRun(ctx context.Context, inputs ...map[string]any) error
	// PostRun 会话收尾
	PostRun(ctx context.Context) error
}

// TaskTool 委派任务给隔离上下文的临时子代理的工具。
// Python: TaskTool (task_tool.py:177)
type TaskTool struct {
	// card 工具配置卡片
	card *tool.ToolCard
	// parentAgent 父代理（克隆配置并创建子代理）
	parentAgent interfaces.DeepAgentInterface
	// language 提示词语言（cn/en）
	language string
	// allowedMu 保护允许类型集合
	allowedMu sync.RWMutex
	// allowedSubagentTypes 允许通过同步 task_tool 派生的类型集合（nil = 不限制）
	allowedSubagentTypes map[string]struct{}
	// observability 观测根 span 别名端口（装配层构造注入）
	observability subagent_runtime.ObservabilityPort
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// DefaultSubagentTaskTimeoutS 委派超时默认上限（秒）。
	// Python: DEFAULT_SUBAGENT_TASK_TIMEOUT_S (task_tool.py:54)
	DefaultSubagentTaskTimeoutS = 720.0
	// SubagentTaskTimeoutEnv 任务超时环境变量名。
	// Python: SUBAGENT_TASK_TIMEOUT_ENV (task_tool.py:59)
	SubagentTaskTimeoutEnv = "OPENJIUWEN_SUBAGENT_TASK_TIMEOUT_S"
	// ExecutionDeadlineStateKey 父会话外层执行期限状态键（rail 写入、TaskTool 读取）。
	// Python: EXECUTION_DEADLINE_STATE_KEY (task_tool.py:57)
	ExecutionDeadlineStateKey = "__subagent_execution_deadline_at__"
	// BrowserParentQueryStateKey 浏览器父查询原文状态键（rail 写入，25.8b 浏览器路径读取）。
	// Python: BROWSER_PARENT_QUERY_STATE_KEY (task_tool.py:58)
	BrowserParentQueryStateKey = "__browser_parent_user_query__"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// explicitResumeSubagentTypes 支持显式 resume_task_id 的子代理类型（按字典序）。
// Python: _EXPLICIT_RESUME_SUBAGENT_TYPES (task_tool.py:117)
var explicitResumeSubagentTypes = []string{"browser_agent", "cua_agent"}

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveSubagentTaskTimeoutS 返回委派超时秒数：环境变量有效时覆盖，否则用默认值。
// Python: resolve_subagent_task_timeout_s (task_tool.py:68)
func ResolveSubagentTaskTimeoutS() float64 {
	raw := strings.TrimSpace(os.Getenv(SubagentTaskTimeoutEnv))
	if raw == "" {
		return DefaultSubagentTaskTimeoutS
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		value = 0.0
	}
	if value <= 0 {
		logger.Warn(logComponent).
			Str("env", SubagentTaskTimeoutEnv).
			Str("value", raw).
			Float64("default_timeout_s", DefaultSubagentTaskTimeoutS).
			Msg("[TaskTool] ignoring invalid subagent task timeout (need a positive number of seconds); using default")
		return DefaultSubagentTaskTimeoutS
	}
	return value
}

// NewTaskTool 创建 task_tool 工具实例。
// Python: TaskTool.__init__ (task_tool.py:187) + create_task_tool (task_tool.py:1345)
func NewTaskTool(
	parentAgent interfaces.DeepAgentInterface,
	availableAgents, language, agentID string,
	allowedSubagentTypes []string,
	observability ...subagent_runtime.ObservabilityPort,
) *TaskTool {
	lang := "cn"
	if language == "en" {
		lang = "en"
	}
	card, _ := tools.BuildToolCard("task_tool", "TaskTool", lang, map[string]string{
		"available_agents": availableAgents,
	}, agentID)
	if card.Properties == nil {
		card.Properties = make(map[string]any)
	}
	card.Properties["resilience"] = map[string]any{
		"timeout_s": ResolveSubagentTaskTimeoutS(),
	}
	t := &TaskTool{
		card:        card,
		parentAgent: parentAgent,
		language:    lang,
	}
	if len(observability) > 0 {
		t.observability = observability[0]
	} else if parentAgent != nil {
		t.observability = parentAgent.SubagentObservabilityPort()
	}
	t.SetAllowedSubagentTypes(allowedSubagentTypes)
	return t
}

// Card 返回工具卡片。
func (t *TaskTool) Card() *tool.ToolCard { return t.card }

// SetAllowedSubagentTypes 限制哪些已配置子代理可使用同步委派（nil = 不限制）。
// Python: TaskTool.set_allowed_subagent_types (task_tool.py:227)
func (t *TaskTool) SetAllowedSubagentTypes(allowedSubagentTypes []string) {
	var allowed map[string]struct{}
	if allowedSubagentTypes != nil {
		allowed = make(map[string]struct{}, len(allowedSubagentTypes))
		for _, name := range allowedSubagentTypes {
			trimmed := strings.TrimSpace(name)
			if trimmed == "" {
				continue
			}
			allowed[trimmed] = struct{}{}
		}
	}
	t.allowedMu.Lock()
	t.allowedSubagentTypes = allowed
	t.allowedMu.Unlock()
}

// Invoke 执行任务：把任务委派给隔离子代理并返回其最终结果。
// Python: TaskTool.invoke (task_tool.py:1230)；25.8a 仅实现非 browser/cua 主路径。
func (t *TaskTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	parentSession := extractTaskToolSession(opts)
	if parentSession == nil {
		return nil, taskToolInvokedError("TaskTool requires a valid session in kwargs", nil)
	}

	normalizedType, taskDescription, resumeTaskID, err := t.parseInvocationInputs(inputs)
	if err != nil {
		return nil, err
	}
	runtimeParentSessionID := parentSession.GetSessionID()
	affinityEnabled := subagentlifecycle.AffinityEnabled(t.parentAgent)
	parentCacheID := runtimeParentSessionID
	if affinityEnabled {
		// ⤵️25.8c resolve_subagent_parent_cache_id 真实化（KVC 亲和归因链）
		parentCacheID = runtimeParentSessionID
	}
	// ⤵️25.8b browser_agent / cua_agent 专门化分支（browser query 状态、resume、cua 超时预算）

	subSessionID, err := buildSubSessionID(runtimeParentSessionID, normalizedType, resumeTaskID)
	if err != nil {
		return nil, taskToolInvokedError(err.Error(), nil)
	}
	if affinityEnabled && resumeTaskID == "" {
		// ⤵️25.8c scope_sub_session_id（Team 成员子代理标识消歧）
	}

	logger.Info(logComponent).
		Str("subagent_type", normalizedType).
		Str("runtime_parent_session", runtimeParentSessionID).
		Str("cache_parent_session", parentCacheID).
		Str("sub_session", subSessionID).
		Msg("[TaskTool] Creating subagent")

	querySummary := summarizeTaskDescription(taskDescription)
	logger.Info(logComponent).
		Str("sub_session_id", subSessionID).
		Str("subagent_type", normalizedType).
		Any("query_summary", querySummary).
		Msg("[TaskTool] Invoking subagent with isolated session")

	subagent, err := t.createSubagent(ctx, normalizedType, subSessionID)
	if err != nil {
		return nil, err
	}

	// 外层执行期限：父会话状态中的 __subagent_execution_deadline_at__（rail 写入）。
	invokeCtx := ctx
	deadlineApplied := false
	if outerDeadline, ok := readOuterDeadline(parentSession); ok {
		remaining := outerDeadline - float64(time.Now().UnixNano())/1e9
		if remaining < 0 {
			remaining = 0
		}
		var cancel context.CancelFunc
		invokeCtx, cancel = context.WithTimeout(ctx, time.Duration(remaining*float64(time.Second)))
		defer cancel()
		deadlineApplied = true
	}

	req := TaskToolEventRequest{
		ParentSession:   parentSession,
		ParentSessionID: runtimeParentSessionID,
		SubSessionID:    subSessionID,
		NormalizedType:  normalizedType,
		DisplayName:     taskToolDisplayName(subagent, normalizedType),
		TaskDescription: stringifyValue(taskDescription),
		Subagent:        subagent,
		TaskTool:        t,
	}
	run := func(forwarder TaskToolChunkForwarder) (map[string]any, error) {
		return t.invokeCreatedSubagent(
			invokeCtx,
			subagent,
			normalizedType,
			taskDescription,
			subSessionID,
			runtimeParentSessionID,
			parentCacheID,
			parentSession,
			affinityEnabled,
			forwarder,
		)
	}
	var result map[string]any
	if hook := getTaskToolEventHook(); hook != nil {
		result, err = hook.Invoke(invokeCtx, req, run)
	} else {
		result, err = run(nil)
	}
	if err != nil {
		if deadlineApplied && invokeCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	return result, nil
}

// Stream 不支持流式调用。
func (t *TaskTool) Stream(
	_ context.Context,
	_ map[string]any,
	_ ...tool.ToolOption,
) (<-chan tool.StreamChunk, error) {
	return nil, tool.NewErrStreamNotSupported(t.card.String())
}

// GetCallTimeout 返回外层调用预算，沿用卡片级策略。
func (t *TaskTool) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return tool.BaseCallTimeout(inputs, defaultTimeout)
}

// Stream 流式执行：子代理流块先转发给事件钩子再交给结果收集。
func (s *taskToolForwardingSubagent) Stream(
	ctx context.Context,
	inputs map[string]any,
	opts ...agentinterfaces.AgentOption,
) (<-chan stream.Schema, error) {
	inner, ok := s.DeepAgentInterface.(observableStreamSubagent)
	if !ok {
		return nil, fmt.Errorf("subagent stream is unavailable")
	}
	source, err := inner.Stream(ctx, inputs, opts...)
	if err != nil {
		if s.forwarder != nil {
			s.forwarder.Flush(ctx)
		}
		return nil, err
	}
	out := make(chan stream.Schema)
	go func() {
		defer close(out)
		defer func() {
			if s.forwarder != nil {
				s.forwarder.Flush(ctx)
			}
		}()
		for chunk := range source {
			if s.forwarder != nil {
				_ = s.forwarder.ForwardChunk(ctx, chunk)
			}
			out <- chunk
		}
	}()
	return out, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseInvocationInputs 解析并校验调用入参。
// Python: TaskTool._parse_invocation_inputs (task_tool.py:510)
func (t *TaskTool) parseInvocationInputs(inputs map[string]any) (string, any, string, error) {
	if inputs == nil {
		return "", nil, "", taskToolInvokedError("Invalid inputs type: <nil>", nil)
	}
	subagentType := inputs["subagent_type"]
	taskDescription := inputs["task_description"]
	resumeTaskID := ""
	if rawResume := inputs["resume_task_id"]; isTruthyValue(rawResume) {
		resumeTaskID = strings.TrimSpace(stringifyValue(rawResume))
	}
	if !isTruthyValue(subagentType) || !isTruthyValue(taskDescription) {
		return "", nil, "", taskToolInvokedError("Both 'subagent_type' and 'task' are required", nil)
	}
	normalizedType := strings.TrimSpace(stringifyValue(subagentType))
	if !t.isAllowedSubagentType(normalizedType) {
		return "", nil, "", taskToolInvokedError(
			fmt.Sprintf("Subagent type '%s' is not available through task_tool", normalizedType),
			nil,
		)
	}
	if normalizedType != "browser_agent" {
		if resumeTaskID != "" && !isExplicitResumeSubagentType(normalizedType) {
			return "", nil, "", taskToolInvokedError(
				fmt.Sprintf(
					"'resume_task_id' is supported only for %s",
					formatPythonStringList(explicitResumeSubagentTypes),
				),
				nil,
			)
		}
		return normalizedType, taskDescription, resumeTaskID, nil
	}
	// ⤵️25.8b browser_capabilities 解析分支（browser_agent 专属）
	return normalizedType, taskDescription, resumeTaskID, nil
}

// createSubagent 创建子代理实例，失败时包装为 TOOL_TASK_TOOL_INVOKED。
// Python: TaskTool._create_subagent (task_tool.py:749)
func (t *TaskTool) createSubagent(
	ctx context.Context,
	normalizedType, subSessionID string,
) (interfaces.DeepAgentInterface, error) {
	subagent, err := t.parentAgent.CreateSubagent(ctx, normalizedType, subSessionID)
	if err != nil {
		logger.Error(logComponent).
			Str("subagent_type", normalizedType).
			Err(err).
			Msg("[TaskTool] Subagent creation failed")
		return nil, taskToolInvokedError(
			fmt.Sprintf("Subagent %s creation failed: %v", normalizedType, err),
			err,
		)
	}
	return subagent, nil
}

// invokeCreatedSubagent 执行已创建的子代理并构造任务输出。
// Python: TaskTool._invoke_created_subagent (task_tool.py:990)；25.8a 仅非 browser/cua 主路径。
func (t *TaskTool) invokeCreatedSubagent(
	ctx context.Context,
	subagent interfaces.DeepAgentInterface,
	normalizedType string,
	taskDescription any,
	subSessionID, parentSessionID, parentCacheID string,
	parentSession sessioninterfaces.SessionFacade,
	affinityEnabled bool,
	forwarder TaskToolChunkForwarder,
) (result map[string]any, err error) {
	succeeded := false
	var childSession taskChildSession
	parentSubject := executionsubject.ExecutionSubjectFromCtx(ctx)
	parentSubjectID := "main"
	if parentSubject != nil {
		parentSubjectID = parentSubject.SubjectID
	}
	subject := executionsubject.ExecutionSubject{
		SubjectID:       "subagent:" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		DisplayName:     taskToolSubjectDisplayName(subagent, normalizedType),
		Kind:            "subagent",
		ParentSubjectID: parentSubjectID,
		SessionID:       subSessionID,
	}
	// 观测根 span 别名：父运行根 span 注册到子代理隔离会话（对齐 Python try 段）
	// Python: TaskTool._invoke_created_subagent (task_tool.py:1018-1031)
	ownerRoot := t.bindObservabilityOwner(parentSessionID, subSessionID)
	ctx = executionsubject.WithExecutionSubject(ctx, subject)
	defer func() {
		// Python: finally 顺序 unregister → cleanup → finish → post_run（task_tool.py:1168-1193）
		t.unbindObservabilityOwner(ownerRoot, subSessionID)
		func() {
			defer func() {
				if childSession != nil && affinityEnabled {
					if finishErr := subagentlifecycle.FinishSubagentSession(
						ctx, childSession, normalizedType, succeeded,
					); finishErr != nil {
						logger.Warn(logComponent).
							Str("subagent_type", normalizedType).
							Err(finishErr).
							Msg("[TaskTool] finish subagent session failed")
					}
				}
				if childSession != nil {
					if postErr := childSession.PostRun(ctx); postErr != nil {
						logger.Warn(logComponent).
							Str("subagent_type", normalizedType).
							Err(postErr).
							Msg("[TaskTool] subagent child session post_run failed")
					}
				}
			}()
			subagentlifecycle.CleanupSubagentTaskResources(ctx, subagent)
		}()
	}()

	if prepErr := subagentlifecycle.PrepareSubagentTaskResources(ctx, subagent); prepErr != nil {
		return nil, taskToolExecutionFailed(normalizedType, prepErr)
	}
	parentInvocationID := rail.CurrentUsageInvocationID(ctx)
	if affinityEnabled {
		var card any
		if subagentCard := subagent.Card(); subagentCard != nil {
			card = subagentCard
		}
		if created := subagentlifecycle.CreateSubagentSession(
			parentSession, subSessionID, parentCacheID, card,
		); created != nil {
			if session, ok := created.(taskChildSession); ok {
				childSession = session
			}
		}
	}
	subagentInputs := buildSubagentInputs(
		taskDescription,
		subSessionID,
		parentCacheID,
		parentInvocationID,
		affinityEnabled,
	)
	if childSession != nil {
		if preErr := childSession.PreRun(ctx, subagentInputs); preErr != nil {
			return nil, taskToolExecutionFailed(normalizedType, preErr)
		}
	}
	if childSession != nil && affinityEnabled {
		if prepErr := subagentlifecycle.PrepareSubagent(ctx, childSession, normalizedType); prepErr != nil {
			return nil, taskToolExecutionFailed(normalizedType, prepErr)
		}
	}
	observableSubagent := subagent
	if forwarder != nil {
		if _, ok := subagent.(observableStreamSubagent); ok {
			observableSubagent = &taskToolForwardingSubagent{
				DeepAgentInterface: subagent,
				forwarder:          forwarder,
			}
		}
	}
	var sessionFacade sessioninterfaces.SessionFacade
	if childSession != nil {
		sessionFacade = childSession
	}
	subResult, execErr := t.invokeWithUsageDelegation(
		ctx,
		observableSubagent,
		subagentInputs,
		parentSessionID,
		subSessionID,
		parentInvocationID,
		sessionFacade,
	)
	if execErr != nil {
		return nil, taskToolExecutionFailed(normalizedType, execErr)
	}
	succeeded = true
	return t.buildTaskOutput(
		subResult,
		normalizedType,
		subSessionID,
		subagent,
	), nil
}

// bindObservabilityOwner 把父运行根 span 别名到子代理隔离会话。
// Python: TaskTool._invoke_created_subagent (task_tool.py:1018-1031)
func (t *TaskTool) bindObservabilityOwner(parentSessionID, subSessionID string) trace.Span {
	var ownerRoot trace.Span
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Debug(logComponent).
					Any("error", rec).
					Msg("[TaskTool] Failed to bind subagent observability owner")
			}
		}()
		if t.observability.GetRootSpan == nil {
			return
		}
		root := t.observability.GetRootSpan(parentSessionID)
		if root != nil && root.IsRecording() {
			if t.observability.RegisterRunRootSpan != nil {
				t.observability.RegisterRunRootSpan(root, subSessionID)
			}
			ownerRoot = root
		}
	}()
	return ownerRoot
}

// unbindObservabilityOwner 移除子代理隔离会话的根 span 别名。
// Python: TaskTool._invoke_created_subagent finally (task_tool.py:1168-1173)
func (t *TaskTool) unbindObservabilityOwner(ownerRoot trace.Span, subSessionID string) {
	if ownerRoot == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Debug(logComponent).
				Any("error", rec).
				Msg("[TaskTool] Failed to unbind subagent observability owner")
		}
	}()
	if t.observability.UnregisterRunRootSpan != nil {
		t.observability.UnregisterRunRootSpan(ownerRoot, subSessionID)
	}
}

// invokeSubagent 子代理执行派发接缝（宿主侧追踪不改写 TaskTool 行为）。
// Python: TaskTool._invoke_subagent (task_tool.py:810)
func (t *TaskTool) invokeSubagent(
	ctx context.Context,
	subagent interfaces.DeepAgentInterface,
	subagentInputs map[string]any,
	parentSessionID string,
	session sessioninterfaces.SessionFacade,
) (map[string]any, error) {
	_ = parentSessionID
	return runSubagentWithObservableStream(ctx, subagent, subagentInputs, session)
}

// invokeWithUsageDelegation 绑定用量委派归因后执行子代理。
// Python: TaskTool._invoke_with_usage_delegation (task_tool.py:826)
func (t *TaskTool) invokeWithUsageDelegation(
	ctx context.Context,
	subagent interfaces.DeepAgentInterface,
	subagentInputs map[string]any,
	parentSessionID, subSessionID, parentInvocationID string,
	session sessioninterfaces.SessionFacade,
) (map[string]any, error) {
	delegationAgentID := ""
	if delegationCard := subagent.Card(); delegationCard != nil {
		delegationAgentID = delegationCard.ID
	}
	invokeCtx := rail.BindUsageDelegation(ctx, rail.BuildUsageDelegationAttribution(
		ctx,
		delegationAgentID,
		parentSessionID,
		subSessionID,
		nil,
		parentInvocationID,
	))
	return t.invokeSubagent(invokeCtx, subagent, subagentInputs, parentSessionID, session)
}

// buildTaskOutput 组装成功任务输出（success/data/__mapped_content）。
// Python: TaskTool._build_task_output (task_tool.py:857)
func (t *TaskTool) buildTaskOutput(
	result map[string]any,
	normalizedType, subSessionID string,
	subagent interfaces.DeepAgentInterface,
) map[string]any {
	output, ok := result["output"]
	if !ok {
		output = ""
	}
	agentID := ""
	if subagentCard := subagent.Card(); subagentCard != nil {
		agentID = subagentCard.ID
	}
	data := buildTaskResultData(result, output, agentID, normalizedType, subSessionID)
	rendered := renderTaskOutputText(output)
	return map[string]any{
		"success":          true,
		"data":             data,
		"__mapped_content": rendered,
	}
}

// buildTaskResultData 构造任务输出 data 字段集（非 browser/cua 字段）。
// Python: TaskTool._build_result_data (task_tool.py:283)
func buildTaskResultData(
	result map[string]any,
	output any,
	agentID, subagentType, subSessionID string,
) map[string]any {
	_ = result
	data := map[string]any{
		"output":         output,
		"agent_id":       agentID,
		"subagent_type":  subagentType,
		"sub_session_id": subSessionID,
	}
	// ⤵️25.8b browser_agent / cua_agent 专属字段（resume_task_id/browser_result/cua_result 等）
	return data
}

// runSubagentWithObservableStream 经子代理公共流执行并返回 invoke 风格结果。
// Python: _run_subagent_with_observable_stream (task_tool.py:145)
func runSubagentWithObservableStream(
	ctx context.Context,
	subagent interfaces.DeepAgentInterface,
	inputs map[string]any,
	childSession sessioninterfaces.SessionFacade,
) (map[string]any, error) {
	var invokeOpts []agentinterfaces.AgentOption
	if childSession != nil {
		invokeOpts = append(invokeOpts, agentinterfaces.WithSession(childSession))
	}
	streamer, ok := subagent.(observableStreamSubagent)
	if !ok {
		return subagent.Invoke(ctx, inputs, invokeOpts...)
	}

	outputParts := make([]string, 0)
	var terminalResult map[string]any
	chunks, err := streamer.Stream(ctx, inputs, invokeOpts...)
	if err != nil {
		return nil, err
	}
	for chunk := range chunks {
		chunkType, payload, ok := extractStreamChunk(chunk)
		if !ok {
			continue
		}
		if chunkType == "llm_output" {
			if content, ok := payload["content"].(string); ok {
				outputParts = append(outputParts, content)
			}
			continue
		}
		if chunkType != "answer" {
			continue
		}
		terminalResult = make(map[string]any, len(payload))
		for key, value := range payload {
			terminalResult[key] = value
		}
		if _, exists := terminalResult["result_type"]; !exists {
			terminalResult["result_type"] = "answer"
		}
		if _, exists := terminalResult["output"]; !exists {
			if content, ok := terminalResult["content"].(string); ok {
				terminalResult["output"] = content
			}
		}
	}

	if terminalResult == nil {
		terminalResult = map[string]any{
			"output":      strings.Join(outputParts, ""),
			"result_type": "answer",
		}
	}
	_, hasBrowserResult := terminalResult["authoritative_browser_result"].(map[string]any)
	if resultType, _ := terminalResult["result_type"].(string); resultType == "error" && !hasBrowserResult {
		reason := "subagent failed"
		if rawOutput := terminalResult["output"]; isTruthyValue(rawOutput) {
			reason = stringifyValue(rawOutput)
		}
		return nil, taskToolInvokedError(reason, nil)
	}
	return terminalResult, nil
}

// buildSubagentInputs 构造子代理执行输入。
// Python: TaskTool._build_subagent_inputs (task_tool.py:781)
func buildSubagentInputs(
	taskDescription any,
	subSessionID, parentSessionID, parentInvocationID string,
	affinityEnabled bool,
) map[string]any {
	subagentInputs := map[string]any{
		"query":           taskDescription,
		"conversation_id": subSessionID,
	}
	// ⤵️25.8b browser_query / cua_resume 的 run.context.extra 注入
	if !affinityEnabled {
		return subagentInputs
	}
	subagentInputs["parent_session_id"] = parentSessionID
	subagentInputs["delegation_id"] = subSessionID
	if parentInvocationID != "" {
		subagentInputs["parent_invocation_id"] = parentInvocationID
	}
	return subagentInputs
}

// buildSubSessionID 构建子会话 ID。
// Python: TaskTool._build_sub_session_id (task_tool.py:236)
func buildSubSessionID(parentSessionID, subagentType, resumeTaskID string) (string, error) {
	normalizedType := strings.TrimSpace(subagentType)
	normalizedResumeID := strings.TrimSpace(resumeTaskID)
	if normalizedResumeID != "" {
		expectedPrefix := fmt.Sprintf("%s_sub_%s_", parentSessionID, normalizedType)
		if !isExplicitResumeSubagentType(normalizedType) ||
			!strings.HasPrefix(normalizedResumeID, expectedPrefix) {
			return "", fmt.Errorf("resume_task_id is not valid for this parent task")
		}
		return normalizedResumeID, nil
	}
	if subagentlifecycle.IsStickySubagentType(normalizedType) {
		return fmt.Sprintf("%s_sub_%s", parentSessionID, normalizedType), nil
	}
	return fmt.Sprintf("%s_sub_%s_%s", parentSessionID, normalizedType, generateTokenHex(4)), nil
}

// summarizeTaskDescription 生成任务描述脱敏摘要（日志用）。
// Python: _summarize_task_description (task_tool.py:127)
func summarizeTaskDescription(taskDescription any) map[string]any {
	taskText := ""
	if taskDescription != nil {
		taskText = stringifyValue(taskDescription)
	}
	taskHash := ""
	if taskText != "" {
		sum := sha256.Sum256([]byte(taskText))
		taskHash = hex.EncodeToString(sum[:])[:12]
	}
	return map[string]any{
		"redacted":  true,
		"length":    utf8.RuneCountInString(taskText),
		"sha256_12": taskHash,
	}
}

// extractTaskToolSession 从 ToolOption 提取 SessionFacade。
func extractTaskToolSession(opts []tool.ToolOption) sessioninterfaces.SessionFacade {
	callOpts := tool.NewToolCallOptions(opts...)
	return callOpts.Session
}

// isAllowedSubagentType 判断类型是否在允许集合内（nil 集合不限制）。
func (t *TaskTool) isAllowedSubagentType(normalizedType string) bool {
	t.allowedMu.RLock()
	allowed := t.allowedSubagentTypes
	t.allowedMu.RUnlock()
	if allowed == nil {
		return true
	}
	_, ok := allowed[normalizedType]
	return ok
}

// isExplicitResumeSubagentType 判断是否支持显式 resume_task_id 的类型。
func isExplicitResumeSubagentType(subagentType string) bool {
	for _, candidate := range explicitResumeSubagentTypes {
		if subagentType == candidate {
			return true
		}
	}
	return false
}

// formatPythonStringList 按 Python list[str] 的 str() 形态格式化字符串列表。
func formatPythonStringList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		quoted = append(quoted, "'"+item+"'")
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// readOuterDeadline 读取父会话状态中的外层执行期限（秒级时间戳）。
func readOuterDeadline(parentSession sessioninterfaces.SessionFacade) (float64, bool) {
	raw, err := parentSession.GetState(state.StringKey(ExecutionDeadlineStateKey))
	if err != nil || raw == nil {
		return 0, false
	}
	var value float64
	switch typed := raw.(type) {
	case float64:
		value = typed
	case float32:
		value = float64(typed)
	case int:
		value = float64(typed)
	case int32:
		value = float64(typed)
	case int64:
		value = float64(typed)
	default:
		return 0, false
	}
	if value <= 0 {
		return 0, false
	}
	return value, true
}

// extractStreamChunk 从流块中提取 type 与 dict 形态 payload（支持值与指针 OutputSchema）。
func extractStreamChunk(chunk stream.Schema) (string, map[string]any, bool) {
	if chunk == nil {
		return "", nil, false
	}
	switch typed := chunk.(type) {
	case stream.OutputSchema:
		payload, ok := typed.Payload.(map[string]any)
		return typed.Type, payload, ok
	case *stream.OutputSchema:
		if typed == nil {
			return "", nil, false
		}
		payload, ok := typed.Payload.(map[string]any)
		return typed.Type, payload, ok
	}
	mapped := chunk.ToMap()
	chunkType, _ := mapped["type"].(string)
	payload, ok := mapped["payload"].(map[string]any)
	return chunkType, payload, ok
}

// renderTaskOutputText 渲染任务输出为模型可见文本。
// Python: TaskTool.render_for_llm (task_tool.py:1322) 非 browser 分支。
func renderTaskOutputText(output any) string {
	text := renderTaskPayloadText(output)
	if text == "" {
		return "Subagent finished without output."
	}
	return text
}

// renderTaskPayloadText 把 ToolOutput.data 负载渲染为文本。
// Python: render_payload_text (foundation/tool/base.py:33)
func renderTaskPayloadText(data any) string {
	if data == nil {
		return ""
	}
	if m, ok := data.(map[string]any); ok {
		if content, exists := m["content"]; exists {
			data = content
			if data == nil {
				return ""
			}
		}
	}
	if text, ok := data.(string); ok {
		return text
	}
	return marshalJSONLikePython(data)
}

// taskToolDisplayName 返回事件钩子使用的展示名（card.Name → 类型 → "subagent"）。
// Python: task_tool_events._display_name (task_tool_events.py:48)
func taskToolDisplayName(subagent interfaces.DeepAgentInterface, normalizedType string) string {
	name := taskToolSubjectDisplayName(subagent, normalizedType)
	if name == "" {
		return "subagent"
	}
	return name
}

// taskToolSubjectDisplayName 返回执行主体展示名（card.Name → 类型）。
// Python: _invoke_created_subagent display_name (task_tool.py:1007)
func taskToolSubjectDisplayName(subagent interfaces.DeepAgentInterface, normalizedType string) string {
	if subagent != nil {
		if card := subagent.Card(); card != nil && card.Name != "" {
			return card.Name
		}
	}
	return normalizedType
}

// taskToolInvokedError 构造 TOOL_TASK_TOOL_INVOKED 错误。
func taskToolInvokedError(reason string, cause error) *exception.BaseError {
	opts := []exception.ErrorOption{exception.WithParam("reason", reason)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return exception.BuildError(exception.StatusToolTaskToolInvoked, opts...)
}

// taskToolExecutionFailed 记录执行失败日志并包装为 TOOL_TASK_TOOL_INVOKED 错误。
func taskToolExecutionFailed(normalizedType string, err error) *exception.BaseError {
	logger.Error(logComponent).
		Str("subagent_type", normalizedType).
		Err(err).
		Msg("[TaskTool] Subagent execution failed")
	return taskToolInvokedError(
		fmt.Sprintf("Subagent %s execution failed: %v", normalizedType, err),
		err,
	)
}
