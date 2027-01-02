package subagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	toolspkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// subagentToolControl 工具层使用的子代理控制表窄接口。
// Python: subagent_tools.py 中 control 对象（SubagentControl 的鸭子类型）。
type subagentToolControl interface {
	// Spawn 派生持久化子代理并入队首轮任务
	Spawn(ctx context.Context, subagentType, query string, options subagent_runtime.SpawnOptions) (subagent_runtime.SpawnResult, error)
	// Wait 等待指定子代理达到终态或超时
	Wait(ctx context.Context, subagentIDs []string, timeoutMs int) subagent_runtime.WaitResult
	// DescribeList 返回活跃与已关闭子代理的统一列表视图
	DescribeList() map[string]any
	// SendInput 入队后续输入并返回新任务标识
	SendInput(ctx context.Context, subagentID, query string, interrupt bool) (string, error)
	// GetStatus 返回实例当前状态快照
	GetStatus(subagentID string) subagent_runtime.SubagentStatus
	// Resume 从检查点恢复已关闭/驱逐的子代理
	Resume(ctx context.Context, subagentID string) (subagent_runtime.ResumeResult, error)
	// Close 关闭非运行中的子代理
	Close(ctx context.Context, subagentID, reason string) (subagent_runtime.SubagentStatus, error)
	// EmitStatusUpdate 向父会话流推送一条子代理状态更新
	EmitStatusUpdate(ctx context.Context, subagentID string, session subagent_runtime.StreamWriter)
}

// subagentToolBase 运行时子代理工具共享底座（卡片与默认调用预算）。
type subagentToolBase struct {
	// card 工具配置卡片
	card *tool.ToolCard
}

// SubagentSpawnInput subagent_spawn 工具输入参数。
type SubagentSpawnInput struct {
	// SubagentType 子代理类型
	SubagentType string `json:"subagent_type"`
	// TaskDescription 首轮任务描述
	TaskDescription string `json:"task_description"`
	// DisplayName 界面展示名
	DisplayName string `json:"display_name"`
	// Role 本轮子任务角色
	Role string `json:"role"`
	// BrowserCapabilities 浏览器能力列表（仅 browser_agent）
	BrowserCapabilities []string `json:"browser_capabilities,omitempty"`
}

// SubagentWaitInput subagent_wait 工具输入参数。
type SubagentWaitInput struct {
	// SubagentIDs 等待目标子代理标识列表
	SubagentIDs []string `json:"subagent_ids"`
	// TimeoutMs 等待超时（毫秒）
	TimeoutMs int `json:"timeout_ms"`
}

// SubagentListInput subagent_list 工具输入参数（无参数）。
type SubagentListInput struct{}

// SubagentSendInputInput subagent_send_input 工具输入参数。
type SubagentSendInputInput struct {
	// SubagentID 目标子代理标识
	SubagentID string `json:"subagent_id"`
	// Query 后续任务提示
	Query string `json:"query"`
	// Interrupt 是否先中止当前轮
	Interrupt bool `json:"interrupt"`
}

// SubagentCloseInput subagent_close 工具输入参数。
type SubagentCloseInput struct {
	// SubagentID 要关闭的子代理标识
	SubagentID string `json:"subagent_id"`
}

// SubagentResumeInput subagent_resume 工具输入参数。
type SubagentResumeInput struct {
	// SubagentID 要恢复的子代理标识
	SubagentID string `json:"subagent_id"`
}

// SubagentSpawnTool 派生持久化子代理工具。
// Python: SubagentSpawnTool (subagent_tools.py:110)
type SubagentSpawnTool struct {
	subagentToolBase
	// parentAgent 父代理（用于按父会话取控制表）
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
	// allowedMu 保护允许类型集合
	allowedMu sync.RWMutex
	// allowedSubagentTypes 允许通过本工具派生的类型集合（nil = 不限制）
	allowedSubagentTypes map[string]struct{}
}

// SubagentWaitTool 等待子代理达到终态并聚合结果工具。
// Python: SubagentWaitTool (subagent_tools.py:190)
type SubagentWaitTool struct {
	subagentToolBase
	// parentAgent 父代理
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
}

// SubagentListTool 列出父会话下子代理与容量工具。
// Python: SubagentListTool (subagent_tools.py:253)
type SubagentListTool struct {
	subagentToolBase
	// parentAgent 父代理
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
}

// SubagentSendInputTool 向已存在子代理投递后续消息工具。
// Python: SubagentSendInputTool (subagent_tools.py:290)
type SubagentSendInputTool struct {
	subagentToolBase
	// parentAgent 父代理
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
}

// SubagentCloseTool 关闭子代理并释放名额工具。
// Python: SubagentCloseTool (subagent_tools.py:352)
type SubagentCloseTool struct {
	subagentToolBase
	// parentAgent 父代理
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
}

// SubagentResumeTool 从检查点恢复子代理工具。
// Python: SubagentResumeTool (subagent_tools.py:395)
type SubagentResumeTool struct {
	subagentToolBase
	// parentAgent 父代理
	parentAgent interfaces.DeepAgentInterface
	// language 语言偏好
	language string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// waitCallTimeoutS wait 工具卡片声明的超时秒数（WAIT_TIMEOUT_MS_DEFAULT / 1000.0）
	waitCallTimeoutS = float64(subagent_runtime.WaitTimeoutMsDefault) / 1000.0
)

// ──────────────────────────── 全局变量 ────────────────────────────

// subagentRowKeys 子代理列表行渲染的固定键序。
// Python: _SUBAGENT_ROW_KEYS (subagent_tools.py:23)
var subagentRowKeys = []string{
	"subagent_id",
	"display_name",
	"subagent_type",
	"role",
	"status",
	"turn_outcome",
	"closed_reason",
	"error",
	"task_description",
}

// spawnRequiredFields spawn 必填字段顺序。
// Python: _SPAWN_REQUIRED_FIELDS (subagent_tools.py:82)
var spawnRequiredFields = []string{"subagent_type", "task_description", "display_name", "role"}

// spawnOutputKeys spawn 返回 data 渲染键序（对齐 Python dict 插入序）。
var spawnOutputKeys = []string{"subagent_id", "sub_session_id", "task_id", "status"}

// waitResultKeys wait 渲染段落中首行字段键序。
var waitResultKeys = []string{"subagent_id", "status", "output_file"}

// sendInputOutputKeys send_input 返回 data 渲染键序。
var sendInputOutputKeys = []string{"subagent_id", "task_id", "status"}

// closeOutputKeys close 返回 data 渲染键序。
var closeOutputKeys = []string{"subagent_id", "previous_status"}

// resumeOutputKeys resume 返回 data 渲染键序。
var resumeOutputKeys = []string{"subagent_id", "status", "turn_outcome", "restored", "message"}

// getToolSubagentControl 工具层取控制表的函数级接缝（测试注入点，对齐 Python
// mock.patch("...get_subagent_control")）。
var getToolSubagentControl = func(
	parent interfaces.DeepAgentInterface,
	session sessioninterfaces.SessionFacade,
) (subagentToolControl, error) {
	sessionID, err := requireSubagentSession(session)
	if err != nil {
		return nil, err
	}
	control := GetSubagentControl(parent, sessionID)
	if control == nil {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "subagent control is unavailable"),
		)
	}
	return control, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentSpawnTool 创建派生持久化子代理工具。
// Python: SubagentSpawnTool.__init__ (subagent_tools.py:113)
func NewSubagentSpawnTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
	allowedSubagentTypes []string,
) *SubagentSpawnTool {
	t := &SubagentSpawnTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
	t.SetAllowedSubagentTypes(allowedSubagentTypes)
	return t
}

// NewSubagentWaitTool 创建等待子代理工具。
// Python: SubagentWaitTool.__init__ (subagent_tools.py:193)
func NewSubagentWaitTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
) *SubagentWaitTool {
	return &SubagentWaitTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
}

// NewSubagentListTool 创建列出子代理工具。
// Python: SubagentListTool.__init__ (subagent_tools.py:256)
func NewSubagentListTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
) *SubagentListTool {
	return &SubagentListTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
}

// NewSubagentSendInputTool 创建投递后续消息工具。
// Python: SubagentSendInputTool.__init__ (subagent_tools.py:293)
func NewSubagentSendInputTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
) *SubagentSendInputTool {
	return &SubagentSendInputTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
}

// NewSubagentCloseTool 创建关闭子代理工具。
// Python: SubagentCloseTool.__init__ (subagent_tools.py:355)
func NewSubagentCloseTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
) *SubagentCloseTool {
	return &SubagentCloseTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
}

// NewSubagentResumeTool 创建恢复子代理工具。
// Python: SubagentResumeTool.__init__ (subagent_tools.py:398)
func NewSubagentResumeTool(
	card *tool.ToolCard,
	parentAgent interfaces.DeepAgentInterface,
	language string,
) *SubagentResumeTool {
	return &SubagentResumeTool{
		subagentToolBase: subagentToolBase{card: card},
		parentAgent:      parentAgent,
		language:         language,
	}
}

// BuildSubagentTools 构建 6 个运行时子代理工具（spawn/wait/list/send_input/close/resume）。
// Python: build_subagent_tools (subagent_tools.py:444)
func BuildSubagentTools(
	parent interfaces.DeepAgentInterface,
	language, availableAgents, agentID string,
	allowedTypes []string,
) []tool.Tool {
	formatArgs := map[string]string{"available_agents": availableAgents}
	spawnCard, _ := toolspkg.BuildToolCard("subagent_spawn", "subagent_spawn", language, formatArgs, agentID)
	waitCard, _ := toolspkg.BuildToolCard("subagent_wait", "subagent_wait", language, nil, agentID)
	attachCallTimeout(waitCard, waitCallTimeoutS)
	listCard, _ := toolspkg.BuildToolCard("subagent_list", "subagent_list", language, nil, agentID)
	sendInputCard, _ := toolspkg.BuildToolCard("subagent_send_input", "subagent_send_input", language, nil, agentID)
	closeCard, _ := toolspkg.BuildToolCard("subagent_close", "subagent_close", language, nil, agentID)
	resumeCard, _ := toolspkg.BuildToolCard("subagent_resume", "subagent_resume", language, nil, agentID)
	return []tool.Tool{
		NewSubagentSpawnTool(spawnCard, parent, language, allowedTypes),
		NewSubagentWaitTool(waitCard, parent, language),
		NewSubagentListTool(listCard, parent, language),
		NewSubagentSendInputTool(sendInputCard, parent, language),
		NewSubagentCloseTool(closeCard, parent, language),
		NewSubagentResumeTool(resumeCard, parent, language),
	}
}

// SetAllowedSubagentTypes 限制可通过 subagent_spawn 派生的子代理类型（nil = 不限制）。
// Python: SubagentSpawnTool.set_allowed_subagent_types (subagent_tools.py:125)
func (t *SubagentSpawnTool) SetAllowedSubagentTypes(allowedSubagentTypes []string) {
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

// Invoke 派生持久化子代理并入队首轮任务（不阻塞）。
// Python: SubagentSpawnTool.invoke (subagent_tools.py:140)
func (t *SubagentSpawnTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	payload := normalizePayload(inputs)

	subagentType := payload["subagent_type"]
	taskDescription := payload["task_description"]
	displayName := payload["display_name"]
	role := payload["role"]
	if err := validateSpawnPayload(payload); err != nil {
		return nil, err
	}

	normalizedType := strings.TrimSpace(stringifyValue(subagentType))
	if !t.isAllowedSubagentType(normalizedType) {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", fmt.Sprintf(
				"Subagent type '%s' is not available through subagent_spawn",
				normalizedType,
			)),
		)
	}

	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}
	browserCapabilities, err := parseBrowserCapabilities(payload, normalizedType)
	if err != nil {
		return nil, err
	}
	input := SubagentSpawnInput{
		SubagentType:        normalizedType,
		TaskDescription:     stringifyValue(taskDescription),
		DisplayName:         stringifyValue(displayName),
		Role:                stringifyValue(role),
		BrowserCapabilities: browserCapabilities,
	}
	result, err := control.Spawn(ctx, normalizedType, input.TaskDescription, subagent_runtime.SpawnOptions{
		DisplayName:         &input.DisplayName,
		Role:                &input.Role,
		BrowserCapabilities: input.BrowserCapabilities,
	})
	if err != nil {
		return nil, err
	}
	control.EmitStatusUpdate(ctx, result.SubagentID, session)
	data := map[string]any{
		"subagent_id":    result.SubagentID,
		"sub_session_id": result.SubagentID,
		"task_id":        result.TaskID,
		"status":         string(result.Status.Kind),
	}
	return buildSubagentToolOutput(data, renderSpawnOutput(data)), nil
}

// Invoke 阻塞等待子代理达到终态并返回聚合结果。
// Python: SubagentWaitTool.invoke (subagent_tools.py:203)
func (t *SubagentWaitTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	payload := normalizePayload(inputs)
	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}

	subagentIDs := parseSubagentIDs(payload)
	if len(subagentIDs) == 0 {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'subagent_ids' must be a non-empty list"),
		)
	}
	timeoutMs, err := parseWaitTimeoutMs(payload)
	if err != nil {
		return nil, err
	}

	input := SubagentWaitInput{SubagentIDs: subagentIDs, TimeoutMs: timeoutMs}
	result := control.Wait(ctx, input.SubagentIDs, input.TimeoutMs)
	for _, sid := range input.SubagentIDs {
		control.EmitStatusUpdate(ctx, sid, session)
	}
	statuses := make(map[string]string, len(result.Statuses))
	for sid, status := range result.Statuses {
		statuses[sid] = string(status.Kind)
	}
	results := make(map[string]string, len(result.Results))
	for sid, value := range result.Results {
		results[sid] = value
	}
	outputFiles := make(map[string]string, len(result.OutputFiles))
	for sid, value := range result.OutputFiles {
		outputFiles[sid] = value
	}
	data := map[string]any{
		"statuses":     statuses,
		"results":      results,
		"output_files": outputFiles,
		"timed_out":    result.TimedOut,
	}
	return buildSubagentToolOutput(data, renderWaitOutput(data, input.SubagentIDs)), nil
}

// Invoke 列出父会话下的子代理与容量占用。
// Python: SubagentListTool.invoke (subagent_tools.py:266)
func (t *SubagentListTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	_ = inputs
	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}
	data := control.DescribeList()
	return buildSubagentToolOutput(data, renderListOutput(data)), nil
}

// Invoke 向已存在的子代理投递后续消息并立即返回新 task_id。
// Python: SubagentSendInputTool.invoke (subagent_tools.py:303)
func (t *SubagentSendInputTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	payload := normalizePayload(inputs)
	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}

	subagentID, _ := payload["subagent_id"].(string)
	if subagentID == "" {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'subagent_id' is required"),
		)
	}
	query, isString := payload["query"].(string)
	if !isString || query == "" || strings.TrimSpace(query) == "" {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'query' is required"),
		)
	}
	interrupt := false
	if rawInterrupt, ok := payload["interrupt"]; ok {
		value, okBool := rawInterrupt.(bool)
		if !okBool {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "'interrupt' must be a boolean"),
			)
		}
		interrupt = value
	}
	input := SubagentSendInputInput{
		SubagentID: subagentID,
		Query:      query,
		Interrupt:  interrupt,
	}

	taskID, err := control.SendInput(ctx, input.SubagentID, input.Query, input.Interrupt)
	if err != nil {
		return nil, err
	}
	control.EmitStatusUpdate(ctx, input.SubagentID, session)
	view := MapStatusToView(control.GetStatus(input.SubagentID))
	data := map[string]any{
		"subagent_id": input.SubagentID,
		"task_id":     taskID,
		"status":      view["status"],
	}
	return buildSubagentToolOutput(data, renderSendInputOutput(data)), nil
}

// Invoke 关闭非运行中的子代理实例。
// Python: SubagentCloseTool.invoke (subagent_tools.py:365)
func (t *SubagentCloseTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	payload := normalizePayload(inputs)
	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}

	subagentID, _ := payload["subagent_id"].(string)
	if subagentID == "" {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'subagent_id' is required"),
		)
	}
	input := SubagentCloseInput{SubagentID: subagentID}

	previous, err := control.Close(ctx, input.SubagentID, "manual")
	if err != nil {
		return nil, err
	}
	control.EmitStatusUpdate(ctx, input.SubagentID, session)
	data := map[string]any{
		"subagent_id":     input.SubagentID,
		"previous_status": string(previous.Kind),
	}
	return buildSubagentToolOutput(data, renderCloseOutput(data)), nil
}

// Invoke 从检查点恢复已关闭或驱逐的子代理（不投递任务）。
// Python: SubagentResumeTool.invoke (subagent_tools.py:408)
func (t *SubagentResumeTool) Invoke(
	ctx context.Context,
	inputs map[string]any,
	opts ...tool.ToolOption,
) (map[string]any, error) {
	payload := normalizePayload(inputs)
	session := tool.NewToolCallOptions(opts...).Session
	control, err := getToolSubagentControl(t.parentAgent, session)
	if err != nil {
		return nil, err
	}

	subagentID, _ := payload["subagent_id"].(string)
	if subagentID == "" {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'subagent_id' is required"),
		)
	}
	input := SubagentResumeInput{SubagentID: subagentID}

	result, err := control.Resume(ctx, input.SubagentID)
	if err != nil {
		return nil, err
	}
	control.EmitStatusUpdate(ctx, input.SubagentID, session)
	view := MapStatusToView(result.Status)
	data := map[string]any{
		"subagent_id":  input.SubagentID,
		"status":       view["status"],
		"turn_outcome": view["turn_outcome"],
		"restored":     result.Restored,
	}
	message := ""
	if result.Message != nil {
		message = *result.Message
	}
	if message != "" {
		data["message"] = message
	}
	if status, _ := view["status"].(string); status == "idle" {
		guidance := subagentResumeIdleMessage(t.language)
		if message != "" {
			data["message"] = message + "\n" + guidance
		} else {
			data["message"] = guidance
		}
	}
	return buildSubagentToolOutput(data, renderResumeOutput(data)), nil
}

// RenderFields 将扁平记录渲染为 "key: value" 序列（模型可见文本）。
// Python: render_fields (harness/tools/base_tool.py:10-30)——None 与空串跳过，
// 字符串原样，其余按 Python json.dumps 语义编码（ensure_ascii=False）。
// keys 指定渲染键序（Python dict 插入序）；为 nil 时按 key 字典序排序。
func RenderFields(fields map[string]any, keys []string, separator string) string {
	if keys == nil {
		keys = make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
	}
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		value, ok := fields[key]
		if !ok || value == nil {
			continue
		}
		if text, ok := value.(string); ok {
			if text == "" {
				continue
			}
			pairs = append(pairs, key+": "+text)
			continue
		}
		pairs = append(pairs, key+": "+marshalJSONLikePython(value))
	}
	return strings.Join(pairs, separator)
}

// Card 返回工具卡片。
func (t *subagentToolBase) Card() *tool.ToolCard { return t.card }

// Stream 不支持流式调用。
func (t *subagentToolBase) Stream(_ context.Context, _ map[string]any, _ ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.NewErrStreamNotSupported(t.card.String())
}

// GetCallTimeout 返回外层调用预算，沿用卡片级策略。
func (t *subagentToolBase) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return tool.BaseCallTimeout(inputs, defaultTimeout)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizePayload 将可能为 nil 的入参归一为空 map（Go 签名已限定 dict 形态）。
func normalizePayload(inputs map[string]any) map[string]any {
	if inputs == nil {
		return map[string]any{}
	}
	return inputs
}

// isAllowedSubagentType 判断类型是否在允许集合内（nil 集合不限制）。
func (t *SubagentSpawnTool) isAllowedSubagentType(normalizedType string) bool {
	t.allowedMu.RLock()
	allowed := t.allowedSubagentTypes
	t.allowedMu.RUnlock()
	if allowed == nil {
		return true
	}
	_, ok := allowed[normalizedType]
	return ok
}

// attachCallTimeout 为工具卡片附加调用超时属性。
// Python: _attach_call_timeout (subagent_tools.py:46)
func attachCallTimeout(card *tool.ToolCard, timeoutS float64) *tool.ToolCard {
	if card == nil {
		return nil
	}
	if card.Properties == nil {
		card.Properties = map[string]any{}
	}
	card.Properties["resilience"] = map[string]any{"timeout_s": timeoutS}
	return card
}

// parseBrowserCapabilities 解析 browser_agent 的浏览器能力列表。
// Python: _parse_browser_capabilities (subagent_tools.py:54)
func parseBrowserCapabilities(payload map[string]any, subagentType string) ([]string, error) {
	if subagentType != "browser_agent" {
		return nil, nil
	}
	rawCapabilities, ok := payload["browser_capabilities"]
	if !ok || rawCapabilities == nil {
		return []string{}, nil
	}
	switch raw := rawCapabilities.(type) {
	case []string:
		result := make([]string, len(raw))
		copy(result, raw)
		return result, nil
	case []any:
		result := make([]string, 0, len(raw))
		for _, item := range raw {
			capability, isString := item.(string)
			if !isString {
				return nil, exception.BuildError(
					exception.StatusToolSessionToolInvoked,
					exception.WithParam("reason", "'browser_capabilities' must be a list of strings"),
				)
			}
			result = append(result, capability)
		}
		return result, nil
	default:
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", "'browser_capabilities' must be a list of strings"),
		)
	}
}

// validateSpawnPayload 校验 spawn 四个必填字段均非空。
// Python: _validate_spawn_payload (subagent_tools.py:85)
func validateSpawnPayload(payload map[string]any) error {
	missing := false
	for _, name := range spawnRequiredFields {
		if !isTruthyValue(payload[name]) {
			missing = true
			break
		}
	}
	if !missing {
		return nil
	}
	return exception.BuildError(
		exception.StatusToolSessionToolInvoked,
		exception.WithParam("reason", "'subagent_type', 'task_description', 'display_name', and 'role' are required"),
	)
}

// parseSubagentIDs 归一 wait 的 subagent_ids 入参（兼容模型误传 subagent_id 与单串）。
// Python: _parse_subagent_ids (subagent_tools.py:98)
func parseSubagentIDs(payload map[string]any) []string {
	raw, ok := payload["subagent_ids"]
	if !ok || raw == nil {
		raw = payload["subagent_id"]
	}
	var items []any
	switch value := raw.(type) {
	case string:
		items = []any{value}
	case []string:
		items = make([]any, len(value))
		for i, item := range value {
			items[i] = item
		}
	case []any:
		items = value
	default:
		return []string{}
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, isString := item.(string)
		if !isString {
			continue
		}
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}
		result = append(result, trimmed)
	}
	return result
}

// parseWaitTimeoutMs 解析 wait 的 timeout_ms（缺省 WAIT_TIMEOUT_MS_DEFAULT，须为整数）。
// Python: SubagentWaitTool.invoke timeout_ms 校验 (subagent_tools.py:214)
func parseWaitTimeoutMs(payload map[string]any) (int, error) {
	raw, ok := payload["timeout_ms"]
	if !ok {
		return subagent_runtime.WaitTimeoutMsDefault, nil
	}
	if value, okInt := intValue(raw); okInt {
		return value, nil
	}
	return 0, exception.BuildError(
		exception.StatusToolSessionToolInvoked,
		exception.WithParam("reason", "'timeout_ms' must be an integer"),
	)
}

// intValue 将输入值解析为 int（接受 JSON 解码产生的整值 float64）。
func intValue(raw any) (int, bool) {
	switch value := raw.(type) {
	case int:
		return value, true
	case int32:
		return int(value), true
	case int64:
		return int(value), true
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) {
			return 0, false
		}
		return int(value), true
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// stringifyValue 对齐 Python str(value) 的常用语义。
func stringifyValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// isTruthyValue 对齐 Python 真值判断（用于必填字段非空校验）。
func isTruthyValue(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case string:
		return typed != ""
	case bool:
		return typed
	case int:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case []string:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

// subagentResumeIdleMessage 按语言取 resume idle 引导文案（未知语言回退 cn）。
// Python: SUBAGENT_RESUME_IDLE_MESSAGE.get(language, ...["cn"]) (subagent_tools.py:432)
func subagentResumeIdleMessage(language string) string {
	if message, ok := toolspkg.SubagentResumeIdleMessage[language]; ok {
		return message
	}
	return toolspkg.SubagentResumeIdleMessage["cn"]
}

// buildSubagentToolOutput 构造工具统一返回 map（success/data/__mapped_content）。
func buildSubagentToolOutput(data map[string]any, rendered string) map[string]any {
	return map[string]any{
		"success":          true,
		"data":             data,
		"__mapped_content": rendered,
	}
}

// renderSubagentRows 渲染子代理列表节。
// Python: _render_subagent_rows (subagent_tools.py:36)
func renderSubagentRows(title string, rows []map[string]any) string {
	if len(rows) == 0 {
		return title + ": none"
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		fields := make(map[string]any, len(subagentRowKeys))
		for _, key := range subagentRowKeys {
			fields[key] = row[key]
		}
		lines = append(lines, "- "+RenderFields(fields, subagentRowKeys, " | "))
	}
	return title + ":\n" + strings.Join(lines, "\n")
}

// renderSpawnOutput 渲染 spawn 结果。
// Python: SubagentSpawnTool.render_for_llm (subagent_tools.py:182)
func renderSpawnOutput(data map[string]any) string {
	return RenderFields(data, spawnOutputKeys, "\n")
}

// renderWaitOutput 渲染 wait 结果（每个目标一段，超时时追加尾句）。
// Python: SubagentWaitTool.render_for_llm (subagent_tools.py:237)
func renderWaitOutput(data map[string]any, requestedIDs []string) string {
	statuses, _ := data["statuses"].(map[string]string)
	results, _ := data["results"].(map[string]string)
	outputFiles, _ := data["output_files"].(map[string]string)
	timedOut, _ := data["timed_out"].(bool)

	sections := make([]string, 0, len(statuses)+1)
	for _, sid := range orderedStatusKeys(statuses, requestedIDs) {
		status := statuses[sid]
		fields := map[string]any{
			"subagent_id": sid,
			"status":      status,
		}
		if outputFile, ok := outputFiles[sid]; ok && outputFile != "" {
			fields["output_file"] = outputFile
		}
		result := results[sid]
		if result == "" {
			result = "(no result)"
		}
		sections = append(sections,
			RenderFields(fields, waitResultKeys, "\n")+"\nresult:\n"+result)
	}
	if timedOut {
		sections = append(sections, "Timed out before every subagent reached a final status.")
	}
	return strings.Join(sections, "\n\n")
}

// renderListOutput 渲染 list 结果（容量首行 + 存活/已关闭两节）。
// Python: SubagentListTool.render_for_llm (subagent_tools.py:274)
func renderListOutput(data map[string]any) string {
	capacity := data["capacity"]
	capacityLine := fmt.Sprintf(
		"Capacity: %s/%s subagents in use.",
		renderScalar(capacityField(capacity, "used")),
		renderScalar(capacityField(capacity, "max")),
	)
	return strings.Join([]string{
		capacityLine,
		renderSubagentRows("Live subagents", asRowList(data["live_subagents"])),
		renderSubagentRows("Closed subagents (resumable)", asRowList(data["closed_subagents"])),
	}, "\n\n")
}

// renderSendInputOutput 渲染 send_input 结果。
// Python: SubagentSendInputTool.render_for_llm (subagent_tools.py:344)
func renderSendInputOutput(data map[string]any) string {
	return RenderFields(data, sendInputOutputKeys, "\n")
}

// renderCloseOutput 渲染 close 结果。
// Python: SubagentCloseTool.render_for_llm (subagent_tools.py:387)
func renderCloseOutput(data map[string]any) string {
	return RenderFields(data, closeOutputKeys, "\n")
}

// renderResumeOutput 渲染 resume 结果。
// Python: SubagentResumeTool.render_for_llm (subagent_tools.py:436)
func renderResumeOutput(data map[string]any) string {
	return RenderFields(data, resumeOutputKeys, "\n")
}

// orderedStatusKeys 按请求顺序返回状态键，剩余键字典序补充（对齐 Python dict 迭代序）。
func orderedStatusKeys(statuses map[string]string, preferred []string) []string {
	seen := make(map[string]struct{}, len(statuses))
	keys := make([]string, 0, len(statuses))
	for _, sid := range preferred {
		if _, exists := statuses[sid]; !exists {
			continue
		}
		if _, duplicate := seen[sid]; duplicate {
			continue
		}
		seen[sid] = struct{}{}
		keys = append(keys, sid)
	}
	rest := make([]string, 0)
	for sid := range statuses {
		if _, exists := seen[sid]; !exists {
			rest = append(rest, sid)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

// asRowList 将列表值归一为 []map[string]any。
func asRowList(value any) []map[string]any {
	switch rows := value.(type) {
	case []map[string]any:
		return rows
	case []any:
		result := make([]map[string]any, 0, len(rows))
		for _, item := range rows {
			if row, ok := item.(map[string]any); ok {
				result = append(result, row)
			}
		}
		return result
	default:
		return nil
	}
}

// capacityField 从容量 map 中取字段（兼容 map[string]int 与 map[string]any）。
func capacityField(capacity any, key string) any {
	switch typed := capacity.(type) {
	case map[string]int:
		if value, ok := typed[key]; ok {
			return value
		}
	case map[string]any:
		return typed[key]
	}
	return nil
}

// renderScalar 将容量数值渲染为字符串（对齐 Python f-string 字形）。
func renderScalar(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// marshalJSONLikePython 按 Python json.dumps(ensure_ascii=False) 默认分隔符编码值。
func marshalJSONLikePython(value any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return fmt.Sprintf("%v", value)
	}
	compact := strings.TrimSuffix(buf.String(), "\n")
	return addJSONSeparatorSpaces(compact)
}

// addJSONSeparatorSpaces 在 JSON 字符串外的 `,` 与 `:` 后补空格（Python 默认分隔符）。
func addJSONSeparatorSpaces(raw string) string {
	var builder strings.Builder
	builder.Grow(len(raw) + 8)
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		builder.WriteByte(ch)
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case ',', ':':
			builder.WriteByte(' ')
		}
	}
	return builder.String()
}
