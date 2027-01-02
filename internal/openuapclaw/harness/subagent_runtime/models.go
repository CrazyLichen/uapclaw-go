package subagent_runtime

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentOp 子代理实例串行操作接口（UserInputOp / ShutdownOp）。
// Python: SubagentOp = Union[UserInputOp, ShutdownOp] (models.py:67)
type SubagentOp interface {
	// isSubagentOp 私有标记方法，限定实现集合。
	isSubagentOp()
}

// SubagentStatus 不可变子代理状态快照。
// Python: SubagentStatus (models.py:25)
type SubagentStatus struct {
	// Kind 生命周期状态种类
	Kind SubagentStatusKind `json:"kind"`
	// Message 可选消息（完成/错误）
	Message *string `json:"message,omitempty"`
	// ErrorCode 可选错误码
	ErrorCode *string `json:"error_code,omitempty"`
	// CloseReason 可选关闭原因
	CloseReason *string `json:"close_reason,omitempty"`
}

// UserInputOp 入队到串行 worker 的用户输入。
// Python: UserInputOp (models.py:70)
type UserInputOp struct {
	// Query 父代理下发的任务查询
	Query string `json:"query"`
	// TaskID 任务标识
	TaskID string `json:"task_id"`
}

// ShutdownOp 入队到串行 worker 的关闭请求。
// Python: ShutdownOp (models.py:78)
type ShutdownOp struct {
	// Reason 关闭原因
	Reason string `json:"reason"`
}

// SubagentMetadata 活跃子代理实例的注册表元数据。
// Python: SubagentMetadata (models.py:88)
type SubagentMetadata struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// SubagentType 子代理类型
	SubagentType string `json:"subagent_type"`
	// DisplayName 展示名称
	DisplayName string `json:"display_name"`
	// Role 角色描述
	Role string `json:"role"`
	// ParentSessionID 父会话标识
	ParentSessionID string `json:"parent_session_id"`
	// CreatedAt 创建时间（单调时钟秒）
	CreatedAt float64 `json:"created_at"`
	// LastUsedAt 最近使用时间（单调时钟秒）
	LastUsedAt float64 `json:"last_used_at"`
	// CurrentTaskID 当前任务标识
	CurrentTaskID *string `json:"current_task_id,omitempty"`
	// TaskDescription 任务描述
	TaskDescription string `json:"task_description"`
	// CreatedAtMs 创建时间（Unix 毫秒）
	CreatedAtMs float64 `json:"created_at_ms"`
	// UpdatedAtMs 更新时间（Unix 毫秒）
	UpdatedAtMs float64 `json:"updated_at_ms"`
	// ClosedAtMs 关闭时间（Unix 毫秒）
	ClosedAtMs *float64 `json:"closed_at_ms,omitempty"`
}

// SubagentMetadataBuildParams 构造活跃子代理元数据的输入参数。
// Python: SubagentMetadataBuildParams (models.py:106)
type SubagentMetadataBuildParams struct {
	// SubagentID 子代理标识
	SubagentID string
	// SubagentType 子代理类型
	SubagentType string
	// TaskID 任务标识
	TaskID string
	// DisplayName 展示名称
	DisplayName string
	// Role 角色描述
	Role string
	// TaskDescription 任务描述
	TaskDescription string
}

// SpawnResult 控制层 spawn 响应形态。
// Python: SpawnResult (models.py:157)
type SpawnResult struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// Status 状态快照
	Status SubagentStatus `json:"status"`
}

// WaitResult 控制层 wait 响应形态。
// Python: WaitResult (models.py:166)
type WaitResult struct {
	// Statuses 各目标最新状态
	Statuses map[string]SubagentStatus
	// Results 各目标结果文本
	Results map[string]string
	// OutputFiles 各目标输出文件路径
	OutputFiles map[string]string
	// TimedOut 是否在全部达到终态前超时
	TimedOut bool
}

// ResumeResult 控制层 resume 响应形态。
// Python: ResumeResult (models.py:176)
type ResumeResult struct {
	// Status 恢复后的状态快照
	Status SubagentStatus
	// Restored 是否从持久化记录恢复
	Restored bool
	// Message 可选提示消息
	Message *string
}

// SubagentRecord 父会话下单个子代理的持久化记录。
// Python: SubagentRecord (models.py:185)
type SubagentRecord struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// SubagentType 子代理类型
	SubagentType string `json:"subagent_type"`
	// DisplayName 展示名称
	DisplayName string `json:"display_name"`
	// Role 角色描述
	Role string `json:"role"`
	// TaskDescription 任务描述
	TaskDescription string `json:"task_description"`
	// CreatedAtMs 创建时间（Unix 毫秒）
	CreatedAtMs float64 `json:"created_at_ms"`
	// UpdatedAtMs 更新时间（Unix 毫秒）
	UpdatedAtMs float64 `json:"updated_at_ms"`
	// ClosedAtMs 关闭时间（Unix 毫秒）
	ClosedAtMs *float64 `json:"closed_at_ms,omitempty"`
	// ClosedReason 关闭原因
	ClosedReason *string `json:"closed_reason,omitempty"`
}

// SubagentTurn 子代理单轮：父提示与最终回答。
// Python: SubagentTurn (models.py:231)
type SubagentTurn struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// Seq 轮次序号
	Seq int `json:"seq"`
	// Prompt 父代理下发的提示
	Prompt string `json:"prompt"`
	// Answer 最终回答
	Answer *string `json:"answer,omitempty"`
	// ClosedReason 关闭原因
	ClosedReason *string `json:"closed_reason,omitempty"`
	// CreatedAtMs 创建时间（Unix 毫秒）
	CreatedAtMs float64 `json:"created_at_ms"`
	// OutputFile 输出文件路径
	OutputFile *string `json:"output_file,omitempty"`
}

// SubagentActivity 父会话活动流中的一条子代理活动里程碑。
// Python: SubagentActivity (models.py:272)
type SubagentActivity struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// Seq 活动序号
	Seq int `json:"seq"`
	// Kind 活动类别
	Kind string `json:"kind"`
	// Summary 摘要文本
	Summary string `json:"summary"`
	// ToolName 工具名称
	ToolName *string `json:"tool_name,omitempty"`
	// ToolCallID 工具调用标识
	ToolCallID *string `json:"tool_call_id,omitempty"`
	// OK 工具调用是否成功
	OK *bool `json:"ok,omitempty"`
	// AtMs 事件时间（Unix 毫秒）
	AtMs float64 `json:"at_ms"`
	// Dropped 丢弃计数
	Dropped *int `json:"dropped,omitempty"`
	// PhaseID 思考阶段标识
	PhaseID int `json:"phase_id"`
}

// SubagentMessage 用于持久历史的完整保真子代理转写事件。
// Python: SubagentMessage (models.py:320)
type SubagentMessage struct {
	// SubagentID 子代理标识
	SubagentID string `json:"subagent_id"`
	// ParentSessionID 父会话标识
	ParentSessionID string `json:"parent_session_id"`
	// TaskID 任务标识
	TaskID string `json:"task_id"`
	// Seq 消息序号
	Seq int `json:"seq"`
	// Role 角色
	Role string `json:"role"`
	// EventType 事件类型
	EventType string `json:"event_type"`
	// Content 文本内容
	Content string `json:"content"`
	// ReasoningContent 推理内容
	ReasoningContent *string `json:"reasoning_content,omitempty"`
	// ToolName 工具名称
	ToolName *string `json:"tool_name,omitempty"`
	// ToolCallID 工具调用标识
	ToolCallID *string `json:"tool_call_id,omitempty"`
	// Success 是否成功
	Success *bool `json:"success,omitempty"`
	// Extra 扩展载荷
	Extra map[string]any `json:"extra,omitempty"`
	// AtMs 事件时间（Unix 毫秒）
	AtMs float64 `json:"at_ms"`
	// PhaseID 思考阶段标识
	PhaseID int `json:"phase_id"`
}

// SubagentSnapshot 父会话子代理与问答历史的只读视图。
// Python: SubagentSnapshot (models.py:391)
type SubagentSnapshot struct {
	// Subagents 子代理视图列表
	Subagents []map[string]any
	// Turns 轮次列表
	Turns []SubagentTurn
	// Activities 活动列表
	Activities []SubagentActivity
	// Cursor 分页游标
	Cursor *string
}

// ──────────────────────────── 枚举 ────────────────────────────

// SubagentStatusKind 子代理实例生命周期状态种类。
// Python: SubagentStatusKind (models.py:13)
type SubagentStatusKind string

const (
	// SubagentStatusPendingInit 待初始化
	SubagentStatusPendingInit SubagentStatusKind = "pending_init"
	// SubagentStatusRunning 运行中
	SubagentStatusRunning SubagentStatusKind = "running"
	// SubagentStatusCompleted 本轮完成
	SubagentStatusCompleted SubagentStatusKind = "completed"
	// SubagentStatusInterrupted 被中断
	SubagentStatusInterrupted SubagentStatusKind = "interrupted"
	// SubagentStatusErrored 出错
	SubagentStatusErrored SubagentStatusKind = "errored"
	// SubagentStatusClosed 实例已关闭
	SubagentStatusClosed SubagentStatusKind = "closed"
	// SubagentStatusNotFound 未找到
	SubagentStatusNotFound SubagentStatusKind = "not_found"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// processStart 进程启动时间，用于计算单调时钟秒（对应 Python time.monotonic）。
var processStart = time.Now()

// ──────────────────────────── 导出函数 ────────────────────────────

// PendingInitStatus 构造 pending_init 状态。
// Python: SubagentStatus.pending_init() (models.py:38)
func PendingInitStatus() SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusPendingInit}
}

// RunningStatus 构造 running 状态。
// Python: SubagentStatus.running() (models.py:42)
func RunningStatus() SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusRunning}
}

// CompletedStatus 构造 completed 状态。
// Python: SubagentStatus.completed() (models.py:46)
func CompletedStatus(message *string) SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusCompleted, Message: message}
}

// InterruptedStatus 构造 interrupted 状态。
// Python: SubagentStatus.interrupted() (models.py:50)
func InterruptedStatus() SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusInterrupted}
}

// ErroredStatus 构造 errored 状态。
// Python: SubagentStatus.errored() (models.py:54)
func ErroredStatus(message string, code *string) SubagentStatus {
	return SubagentStatus{
		Kind:      SubagentStatusErrored,
		Message:   stringPtr(message),
		ErrorCode: code,
	}
}

// ClosedStatus 构造 closed 状态。
// Python: SubagentStatus.closed() (models.py:58)
func ClosedStatus(reason string) SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusClosed, CloseReason: stringPtr(reason)}
}

// NotFoundStatus 构造 not_found 状态。
// Python: SubagentStatus.not_found() (models.py:62)
func NotFoundStatus() SubagentStatus {
	return SubagentStatus{Kind: SubagentStatusNotFound}
}

// IsFinal 判断状态是否为终态（completed/errored/closed/not_found）。
// Python: SubagentStatus.is_final() (models.py:66)
func (s SubagentStatus) IsFinal() bool {
	switch s.Kind {
	case SubagentStatusPendingInit, SubagentStatusRunning, SubagentStatusInterrupted:
		return false
	default:
		return true
	}
}

// ToMetadata 根据构建参数生成元数据。
// Python: SubagentMetadataBuildParams.to_metadata() (models.py:119)
func (p SubagentMetadataBuildParams) ToMetadata(parentSessionID string) SubagentMetadata {
	nowMono := monotonicNow()
	nowMs := float64(time.Now().UnixNano()) / 1e6
	taskID := p.TaskID
	return SubagentMetadata{
		SubagentID:      p.SubagentID,
		SubagentType:    p.SubagentType,
		DisplayName:     p.DisplayName,
		Role:            p.Role,
		ParentSessionID: parentSessionID,
		CreatedAt:       nowMono,
		LastUsedAt:      nowMono,
		CurrentTaskID:   &taskID,
		TaskDescription: p.TaskDescription,
		CreatedAtMs:     nowMs,
		UpdatedAtMs:     nowMs,
	}
}

// ResolvePresentation 规范化展示字段（显示名、角色）。
// Python: resolve_presentation (models.py:135)
func ResolvePresentation(subagentType string, displayName, role *string, agentCard any) (string, string) {
	cardName := ""
	cardRole := ""
	if agentCard != nil {
		cardName = strings.TrimSpace(cardStringField(agentCard, "name"))
		cardDesc := strings.TrimSpace(cardStringField(agentCard, "description"))
		if runes := []rune(cardDesc); len(runes) > 200 {
			cardDesc = string(runes[:200])
		}
		cardRole = cardDesc
	}
	dn := strings.TrimSpace(derefString(displayName))
	if dn == "" {
		dn = cardName
	}
	if dn == "" {
		dn = subagentType
	}
	rl := strings.TrimSpace(derefString(role))
	if rl == "" {
		rl = cardRole
	}
	return dn, rl
}

// IsSubagentOp 标记 UserInputOp 实现 SubagentOp。
func (UserInputOp) isSubagentOp() {}

// IsSubagentOp 标记 ShutdownOp 实现 SubagentOp。
func (ShutdownOp) isSubagentOp() {}

// ToDict 转换为持久化字典。
// Python: SubagentRecord.to_dict() (models.py:203)
func (r SubagentRecord) ToDict() map[string]any {
	return map[string]any{
		"subagent_id":      r.SubagentID,
		"subagent_type":    r.SubagentType,
		"display_name":     r.DisplayName,
		"role":             r.Role,
		"task_description": r.TaskDescription,
		"created_at_ms":    r.CreatedAtMs,
		"updated_at_ms":    r.UpdatedAtMs,
		"closed_at_ms":     floatPtrValue(r.ClosedAtMs),
		"closed_reason":    stringPtrValue(r.ClosedReason),
	}
}

// SubagentRecordFromDict 从持久化字典还原记录。
// Python: SubagentRecord.from_dict() (models.py:216)
func SubagentRecordFromDict(raw map[string]any) SubagentRecord {
	return SubagentRecord{
		SubagentID:      asString(raw["subagent_id"]),
		SubagentType:    asString(raw["subagent_type"]),
		DisplayName:     asString(raw["display_name"]),
		Role:            asString(raw["role"]),
		TaskDescription: asString(raw["task_description"]),
		CreatedAtMs:     asFloat(raw["created_at_ms"]),
		UpdatedAtMs:     asFloat(raw["updated_at_ms"]),
		ClosedAtMs:      optionalFloat(raw["closed_at_ms"]),
		ClosedReason:    optionalStr(raw["closed_reason"]),
	}
}

// IsClosed 记录是否已关闭。
// Python: SubagentRecord.is_closed (models.py:228)
func (r SubagentRecord) IsClosed() bool {
	return r.ClosedAtMs != nil
}

// ToDict 转换为持久化字典。
// Python: SubagentTurn.to_dict() (models.py:248)
func (t SubagentTurn) ToDict() map[string]any {
	payload := map[string]any{
		"subagent_id":   t.SubagentID,
		"task_id":       t.TaskID,
		"seq":           t.Seq,
		"prompt":        t.Prompt,
		"answer":        stringPtrValue(t.Answer),
		"closed_reason": stringPtrValue(t.ClosedReason),
		"created_at_ms": t.CreatedAtMs,
	}
	if t.OutputFile != nil {
		payload["output_file"] = *t.OutputFile
	}
	return payload
}

// SubagentTurnFromDict 从持久化字典还原轮次。
// Python: SubagentTurn.from_dict() (models.py:263)
func SubagentTurnFromDict(raw map[string]any) SubagentTurn {
	return SubagentTurn{
		SubagentID:   asString(raw["subagent_id"]),
		TaskID:       asString(raw["task_id"]),
		Seq:          asInt(raw["seq"]),
		Prompt:       asString(raw["prompt"]),
		Answer:       optionalStr(raw["answer"]),
		ClosedReason: optionalStr(raw["closed_reason"]),
		CreatedAtMs:  asFloat(raw["created_at_ms"]),
		OutputFile:   optionalStr(raw["output_file"]),
	}
}

// ToDict 转换为持久化字典。
// Python: SubagentActivity.to_dict() (models.py:292)
func (a SubagentActivity) ToDict() map[string]any {
	payload := map[string]any{
		"subagent_id": a.SubagentID,
		"task_id":     a.TaskID,
		"seq":         a.Seq,
		"kind":        a.Kind,
		"summary":     a.Summary,
		"at_ms":       a.AtMs,
		"phase_id":    a.PhaseID,
	}
	if a.ToolName != nil {
		payload["tool_name"] = *a.ToolName
	}
	if a.ToolCallID != nil {
		payload["tool_call_id"] = *a.ToolCallID
	}
	if a.OK != nil {
		payload["ok"] = *a.OK
	}
	if a.Dropped != nil {
		payload["dropped"] = *a.Dropped
	}
	return payload
}

// SubagentActivityFromDict 从持久化字典还原活动。
// Python: SubagentActivity.from_dict() (models.py:315)
func SubagentActivityFromDict(raw map[string]any) SubagentActivity {
	var ok *bool
	if b, isBool := raw["ok"].(bool); isBool {
		ok = &b
	}
	var dropped *int
	if raw["dropped"] != nil {
		d := asInt(raw["dropped"])
		dropped = &d
	}
	return SubagentActivity{
		SubagentID: asString(raw["subagent_id"]),
		TaskID:     asString(raw["task_id"]),
		Seq:        asInt(raw["seq"]),
		Kind:       asString(raw["kind"]),
		Summary:    asString(raw["summary"]),
		ToolName:   optionalStr(raw["tool_name"]),
		ToolCallID: optionalStr(raw["tool_call_id"]),
		OK:         ok,
		AtMs:       asFloat(raw["at_ms"]),
		Dropped:    dropped,
		PhaseID:    asInt(raw["phase_id"]),
	}
}

// IsPersistable 活动是否应持久化。
// Python: SubagentActivity.is_persistable (models.py:318)
func (a SubagentActivity) IsPersistable() bool {
	switch a.Kind {
	case "tool_call", "tool_result", "error":
		return true
	default:
		return false
	}
}

// ToDict 转换为持久化字典。
// Python: SubagentMessage.to_dict() (models.py:358)
func (m SubagentMessage) ToDict() map[string]any {
	payload := map[string]any{
		"subagent_id":       m.SubagentID,
		"parent_session_id": m.ParentSessionID,
		"task_id":           m.TaskID,
		"seq":               m.Seq,
		"role":              m.Role,
		"event_type":        m.EventType,
		"content":           m.Content,
		"at_ms":             m.AtMs,
		"phase_id":          m.PhaseID,
	}
	if m.ReasoningContent != nil && *m.ReasoningContent != "" {
		payload["reasoning_content"] = *m.ReasoningContent
	}
	if m.ToolName != nil {
		payload["tool_name"] = *m.ToolName
	}
	if m.ToolCallID != nil {
		payload["tool_call_id"] = *m.ToolCallID
	}
	if m.Success != nil {
		payload["success"] = *m.Success
	}
	if len(m.Extra) > 0 {
		payload["extra"] = m.Extra
	}
	return payload
}

// SubagentMessageFromDict 从持久化字典还原消息。
// Python: SubagentMessage.from_dict() (models.py:383)
func SubagentMessageFromDict(raw map[string]any) SubagentMessage {
	var success *bool
	if b, isBool := raw["success"].(bool); isBool {
		success = &b
	}
	var extra map[string]any
	if m, isMap := raw["extra"].(map[string]any); isMap {
		extra = m
	}
	role := asString(raw["role"])
	if role == "" {
		role = "assistant"
	}
	return SubagentMessage{
		SubagentID:       asString(raw["subagent_id"]),
		ParentSessionID:  asString(raw["parent_session_id"]),
		TaskID:           asString(raw["task_id"]),
		Seq:              asInt(raw["seq"]),
		Role:             role,
		EventType:        asString(raw["event_type"]),
		Content:          asString(raw["content"]),
		ReasoningContent: optionalStr(raw["reasoning_content"]),
		ToolName:         optionalStr(raw["tool_name"]),
		ToolCallID:       optionalStr(raw["tool_call_id"]),
		Success:          success,
		Extra:            extra,
		AtMs:             asFloat(raw["at_ms"]),
		PhaseID:          asInt(raw["phase_id"]),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// monotonicNow 返回进程启动以来的单调秒数。
func monotonicNow() float64 {
	return time.Since(processStart).Seconds()
}

// stringPtr 返回字符串指针副本。
func stringPtr(s string) *string {
	v := s
	return &v
}

// stringPtrValue 指针转字符串，nil 返回 nil 以便写入 map。
func stringPtrValue(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// floatPtrValue 指针转浮点，nil 返回 nil。
func floatPtrValue(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// derefString 指针解引用，nil 返回空串。
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// optionalStr 对应 Python _optional_str（None → nil，空白 → nil）。
// Python: models.py:404
func optionalStr(value any) *string {
	if value == nil {
		return nil
	}
	text := strings.TrimSpace(asString(value))
	if text == "" {
		return nil
	}
	return &text
}

// optionalFloat 对应 Python _optional_float。
// Python: models.py:411
func optionalFloat(value any) *float64 {
	if value == nil {
		return nil
	}
	f, ok := toFloat(value)
	if !ok {
		return nil
	}
	return &f
}

// asString 对应 Python str(x or "") 语义。
func asString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
		return "true"
	default:
		return stringifyValue(value)
	}
}

// asFloat 对应 Python float(raw.get(...) or 0.0)。
func asFloat(value any) float64 {
	f, ok := toFloat(value)
	if !ok {
		return 0
	}
	return f
}

// asInt 对应 Python int(raw.get(...) or 0)。
func asInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	case float32:
		return int(v)
	case bool:
		if v {
			return 1
		}
		return 0
	}
	return 0
}

// toFloat 宽松浮点转换。
func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// stringifyValue 将任意值转为字符串（fmt.Sprint 等价 Python str）。
func stringifyValue(value any) string {
	if s, ok := value.(interface{ String() string }); ok {
		return s.String()
	}
	return fmt.Sprint(value)
}

// cardStringField 通过反射读取卡片的 name/description 字段（对应 Python getattr）。
func cardStringField(card any, name string) string {
	v := reflect.ValueOf(card)
	for v.IsValid() && (v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return ""
	}
	for _, fieldName := range []string{strings.ToUpper(name[:1]) + name[1:], name} {
		f := v.FieldByName(fieldName)
		if f.IsValid() && f.Kind() == reflect.String {
			return f.String()
		}
	}
	if strings.EqualFold(name, "id") {
		if f := v.FieldByName("ID"); f.IsValid() && f.Kind() == reflect.String {
			return f.String()
		}
	}
	return ""
}
