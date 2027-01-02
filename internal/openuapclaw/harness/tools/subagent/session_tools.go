package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/rail"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionsListInput sessions_list 工具的输入参数（无参数）。
type SessionsListInput struct{}

// SessionsSpawnInput sessions_spawn 工具的输入参数。
type SessionsSpawnInput struct {
	// SubagentType 子 agent 类型
	SubagentType string `json:"subagent_type"`
	// TaskDescription 任务描述
	TaskDescription string `json:"task_description"`
}

// SessionsCancelInput sessions_cancel 工具的输入参数。
type SessionsCancelInput struct {
	// TaskID 要取消的任务 ID
	TaskID string `json:"task_id"`
}

// SessionTaskRow 会话任务行（业务视图）。
// Python: SessionTaskRow
type SessionTaskRow struct {
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// SubSessionID 子会话标识
	SubSessionID string `json:"sub_session_id"`
	// Description 任务描述
	Description string `json:"description"`
	// Status 任务状态
	Status string `json:"status"`
	// Result 执行结果
	Result string `json:"result,omitempty"`
	// Error 错误信息
	Error string `json:"error,omitempty"`
}

// SessionToolkit 会话任务注册表，跟踪异步子任务状态。
// Python: SessionToolkit
type SessionToolkit struct {
	// rows 任务行映射
	rows map[string]*SessionTaskRow
	// mu 读写互斥锁
	mu sync.RWMutex
}

// SessionsSpawnTool 异步子代理派生工具。
// Python: SessionsSpawnTool (session_tools.py:244)
type SessionsSpawnTool struct {
	// Tool 底层工具实现（Card/Invoke/Stream/GetCallTimeout 透传）
	tool.Tool
	// allowedMu 允许类型集合读写锁
	allowedMu sync.RWMutex
	// allowedSubagentTypes 允许通过本工具派生的类型集合（nil = 不限制）
	allowedSubagentTypes map[string]struct{}
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponent 日志组件标识
	logComponent = logger.ComponentAgentCore
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSessionToolkit 创建会话任务注册表。
func NewSessionToolkit() *SessionToolkit {
	return &SessionToolkit{
		rows: make(map[string]*SessionTaskRow),
	}
}

// UpsertRunning 插入或更新任务为运行中状态。
// Python: SessionToolkit.upsert_running
func (t *SessionToolkit) UpsertRunning(taskID, subSessionID, description string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows[taskID] = &SessionTaskRow{
		TaskID:       taskID,
		SubSessionID: subSessionID,
		Description:  description,
		Status:       "running",
	}
}

// MarkCompleted 标记任务为已完成。
// Python: SessionToolkit.mark_completed
func (t *SessionToolkit) MarkCompleted(taskID, result string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if row, ok := t.rows[taskID]; ok {
		row.Status = "completed"
		row.Result = result
	}
}

// MarkFailed 标记任务为已失败。
// Python: SessionToolkit.mark_failed
func (t *SessionToolkit) MarkFailed(taskID, err string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if row, ok := t.rows[taskID]; ok {
		row.Status = "error"
		row.Error = err
	}
}

// MarkCanceled 标记任务为已取消。
// Python: SessionToolkit.mark_canceled
func (t *SessionToolkit) MarkCanceled(taskID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if row, ok := t.rows[taskID]; ok {
		row.Status = "canceled"
	}
}

// ListAll 返回所有任务行的值拷贝。
// Python: SessionToolkit.list_all
//
// 返回值切片（非指针）：asyncio 单线程下 Python 返回共享引用无碍，
// Go 真并行下调用方锁外读 row 字段会与 MarkXxx 并发写构成 DATA RACE
// （map 锁只保护 map 结构不保护 row 字段），故锁内深拷贝值返回。
func (t *SessionToolkit) ListAll() []SessionTaskRow {
	t.mu.RLock()
	defer t.mu.RUnlock()
	result := make([]SessionTaskRow, 0, len(t.rows))
	for _, row := range t.rows {
		result = append(result, *row)
	}
	return result
}

// Get 按 ID 获取任务行的值拷贝。
// Python: SessionToolkit.get
//
// 返回 (值, 是否存在)：不存在时返回零值（TaskID 为空串），
// 存在时返回锁内拷贝，调用方读字段无并发写风险（同 ListAll）。
func (t *SessionToolkit) Get(taskID string) (SessionTaskRow, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if row, ok := t.rows[taskID]; ok {
		return *row, true
	}
	return SessionTaskRow{}, false
}

// Clear 清空所有任务行。
// Python: SessionToolkit.clear
func (t *SessionToolkit) Clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows = make(map[string]*SessionTaskRow)
}

// NewSessionsListTool 创建查看子任务列表工具。
// Python: SessionsListTool.__init__
func NewSessionsListTool(toolkit *SessionToolkit, language, agentID string) tool.Tool {
	card, _ := tools.BuildToolCard("sessions_list", "SessionsListTool", language, nil, agentID)

	fn := func(_ context.Context, _ SessionsListInput, _ ...tool.ToolOption) (map[string]any, error) {
		lines := make([]string, 0)
		tasks := toolkit.ListAll()
		for _, task := range tasks {
			lines = append(lines, fmt.Sprintf(
				"task_id=%s | description=%s | status=%s | result=%s | error=%s",
				task.TaskID, task.Description, task.Status, task.Result, task.Error,
			))
		}

		var data string
		if len(lines) > 0 {
			data = strings.Join(lines, "\n")
		} else if language == "cn" {
			data = "当前会话没有后台子任务"
		} else {
			data = "No background tasks for this session"
		}

		return map[string]any{"success": true, "data": data}, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card))
	return invokeFn
}

// NewSessionsSpawnTool 创建异步子代理派生工具。
// Python: SessionsSpawnTool.__init__
func NewSessionsSpawnTool(provider interfaces.DeepAgentInterface, toolkit *SessionToolkit, language, availableAgents, agentID string) *SessionsSpawnTool {
	var formatArgs map[string]string
	if availableAgents != "" {
		formatArgs = map[string]string{"available_agents": availableAgents}
	}
	card, _ := tools.BuildToolCard("sessions_spawn", "SessionsSpawnTool", language, formatArgs, agentID)
	spawnTool := &SessionsSpawnTool{}

	fn := func(ctx context.Context, input SessionsSpawnInput, opts ...tool.ToolOption) (map[string]any, error) {
		// 步骤 1：校验 enable_task_loop
		dc := provider.DeepConfig()
		if dc == nil || !dc.EnableTaskLoop {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "enable_task_loop is required for session spawn"),
			)
		}

		// 步骤 2：获取 LoopController 和 TaskManager
		loopCtrl := provider.LoopController()
		if loopCtrl == nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "loop_controller not available"),
			)
		}
		tm := loopCtrl.TaskManager()
		if tm == nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "task loop handler/task_manager not available"),
			)
		}

		// 步骤 3：生成 task_id 和 sub_session_id
		// Python: uuid.uuid4().hex — 32 位纯十六进制，不带连字符
		taskID := strings.ReplaceAll(uuid.New().String(), "-", "")
		callOpts := tool.NewToolCallOptions(opts...)
		session := callOpts.Session
		if session == nil {
			return nil, exception.BuildError(exception.StatusToolSessionToolInvoked,
				exception.WithParam("error_msg", "SessionsSpawnTool 需要 kwargs 中包含有效的 session"))
		}
		parentSessionID := session.GetSessionID()
		subSessionID := fmt.Sprintf("%s_sub_%s", parentSessionID, generateTokenHex(4))

		// 步骤 4：添加任务到 TaskManager
		coreTask := &cschema.Task{
			SessionID:   parentSessionID,
			TaskID:      taskID,
			TaskType:    hschema.SessionSpawnTaskType,
			Description: input.TaskDescription,
			Status:      cschema.TaskSubmitted,
			Metadata: map[string]any{
				"subagent_type":     input.SubagentType,
				"task_description":  input.TaskDescription,
				"sub_session_id":    subSessionID,
				"parent_session_id": parentSessionID,
				"delegation_id":     taskID,
			},
		}
		// 用量归属血缘：调度器执行子任务时据此绑定委派归属。
		// Python: session_tools.py L331-338
		if parentInvocationID := rail.CurrentUsageInvocationID(ctx); parentInvocationID != "" {
			coreTask.Metadata["parent_invocation_id"] = parentInvocationID
		}
		if parentAttribution := rail.CurrentUsageAttribution(ctx); len(parentAttribution) > 0 {
			coreTask.Metadata["parent_usage_attribution"] = parentAttribution
		}
		if err := tm.AddTask(ctx, coreTask); err != nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", fmt.Sprintf("Failed to add task: %s", err.Error())),
			)
		}

		// 步骤 5：更新 SessionToolkit
		toolkit.UpsertRunning(taskID, subSessionID, input.TaskDescription)

		// 步骤 6：日志
		logger.Info(logComponent).
			Str("task_id", taskID).
			Str("sub_session_id", subSessionID).
			Str("subagent_type", input.SubagentType).
			Msg("SessionsSpawnTool submitting async subtask")

		// 步骤 7：返回结果（嵌套结构，对齐 Python: ToolOutput(success=True, data={...})）
		var message string
		if language == "cn" {
			message = fmt.Sprintf("子任务 %s 已提交后台执行，你可以继续发送其他问题", input.TaskDescription)
		} else {
			message = fmt.Sprintf("Task %s submitted to background, you can continue to send other questions", input.TaskDescription)
		}

		return map[string]any{
			"success": true,
			"data": map[string]any{
				"status":  "pending",
				"message": message,
			},
		}, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card))
	spawnTool.Tool = invokeFn
	return spawnTool
}

// Invoke 校验允许类型后交由底层工具执行。
// 允许类型校验在底层 NewTool 包装之前执行，确保错误状态码为 TOOL_SESSION_TOOL_INVOKED（对齐 Python）。
func (t *SessionsSpawnTool) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	var rawType any
	if inputs != nil {
		rawType = inputs["subagent_type"]
	}
	normalizedType := ""
	if rawType != nil {
		normalizedType = strings.TrimSpace(stringifyValue(rawType))
	}
	if !t.isAllowedSubagentType(normalizedType) {
		return nil, exception.BuildError(
			exception.StatusToolSessionToolInvoked,
			exception.WithParam("reason", fmt.Sprintf(
				"Subagent type '%s' is not available through sessions_spawn", normalizedType)),
		)
	}
	return t.Tool.Invoke(ctx, inputs, opts...)
}

// SetAllowedSubagentTypes 限制可通过 sessions_spawn 派生的子代理类型（nil = 不限制）。
// Python: SubagentSpawnTool.set_allowed_subagent_types (subagent_tools.py:125)
func (t *SessionsSpawnTool) SetAllowedSubagentTypes(allowedSubagentTypes []string) {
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

// NewSessionsCancelTool 创建取消子代理任务工具。
// Python: SessionsCancelTool.__init__
func NewSessionsCancelTool(provider interfaces.DeepAgentInterface, toolkit *SessionToolkit, language, agentID string) tool.Tool {
	card, _ := tools.BuildToolCard("sessions_cancel", "SessionsCancelTool", language, nil, agentID)

	fn := func(ctx context.Context, input SessionsCancelInput, _ ...tool.ToolOption) (map[string]any, error) {
		// 步骤 1：校验 task_id 非空（对齐 Python: if not task_id）
		if input.TaskID == "" {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "task_id is required"),
			)
		}

		// 步骤 2：校验任务存在于 toolkit
		task, ok := toolkit.Get(input.TaskID)
		if !ok {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", fmt.Sprintf("Task %s not found", input.TaskID)),
			)
		}

		// 步骤 2：获取 LoopController 和 TaskScheduler
		loopCtrl := provider.LoopController()
		if loopCtrl == nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "loop_controller not available"),
			)
		}
		scheduler := loopCtrl.TaskScheduler()
		if scheduler == nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", "task_scheduler not available"),
			)
		}

		// 步骤 3：通过 scheduler 取消任务
		success, cancelErr := scheduler.CancelTask(ctx, input.TaskID)
		if cancelErr != nil {
			return nil, exception.BuildError(
				exception.StatusToolSessionToolInvoked,
				exception.WithParam("reason", fmt.Sprintf("Failed to cancel task: %s", cancelErr.Error())),
			)
		}
		if !success {
			var msg string
			if language == "cn" {
				msg = fmt.Sprintf("任务 %s 取消失败", input.TaskID)
			} else {
				msg = fmt.Sprintf("Task %s cancel failed", input.TaskID)
			}
			return map[string]any{
				"success": false,
				"data": map[string]any{
					"task_id": input.TaskID,
					"status":  task.Status,
					"message": msg,
				},
			}, nil
		}

		// 步骤 4：更新 toolkit 状态
		// 终态守卫：scheduler 对终态任务（COMPLETED/FAILED/CANCELED）幂等返回 true
		// （对齐 Python cancel_task 终态幂等），但 toolkit 不应把已完成/已失败
		// 覆盖为 canceled——Python 场景6 依赖第二轮 ClearState 保证此语义，
		// Go 的 kept-alive 分支（goroutine 异步清理竞态）会保留 controller 使
		// 任务仍在 taskManager，故此处显式守卫，等价对齐可观测行为：
		// 取消已完成任务后状态保持 completed。
		if task.Status != "completed" && task.Status != "error" {
			toolkit.MarkCanceled(input.TaskID)
		}

		// 步骤 5：日志
		logger.Info(logComponent).
			Str("task_id", input.TaskID).
			Msg("SessionsCancelTool task cancelled")

		// 步骤 6：返回结果（嵌套结构，对齐 Python: ToolOutput(success=True, data={...})）
		var msg string
		if language == "cn" {
			msg = fmt.Sprintf("任务 %s 取消成功", input.TaskID)
		} else {
			msg = fmt.Sprintf("Task %s cancel success", input.TaskID)
		}
		// status 反映 toolkit 真实状态（终态守卫后 completed/error 保持原状态）
		finalStatus := "canceled"
		if row, ok := toolkit.Get(input.TaskID); ok {
			finalStatus = row.Status
		}
		return map[string]any{
			"success": true,
			"data": map[string]any{
				"task_id": input.TaskID,
				"status":  finalStatus,
				"message": msg,
			},
		}, nil
	}

	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card))
	return invokeFn
}

// BuildSessionTools 构建会话工具列表（list, spawn, cancel）。
// Python: build_session_tools
func BuildSessionTools(
	provider interfaces.DeepAgentInterface,
	toolkit *SessionToolkit,
	language string,
	availableAgents string,
	agentID string,
) []tool.Tool {
	return []tool.Tool{
		NewSessionsListTool(toolkit, language, agentID),
		NewSessionsSpawnTool(provider, toolkit, language, availableAgents, agentID),
		NewSessionsCancelTool(provider, toolkit, language, agentID),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isAllowedSubagentType 判断类型是否在允许集合内（未限制时全部允许）。
func (t *SessionsSpawnTool) isAllowedSubagentType(normalizedType string) bool {
	t.allowedMu.RLock()
	defer t.allowedMu.RUnlock()
	if t.allowedSubagentTypes == nil {
		return true
	}
	_, ok := t.allowedSubagentTypes[normalizedType]
	return ok
}

// generateTokenHex 生成指定字节数的随机十六进制字符串。
// Python: secrets.token_hex(n)
func generateTokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
