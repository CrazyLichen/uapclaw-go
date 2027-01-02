package subagent_runtime

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/checkpointer"
	subagentlifecycle "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_lifecycle"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SpawnOptions spawn 的可选参数（对应 Python 关键字参数 subagent_id/display_name/role/browser_capabilities）。
// Python: SubagentControl.spawn (control.py:152)
type SpawnOptions struct {
	// SubagentID 指定子代理标识（nil 时自动生成）
	SubagentID *string
	// DisplayName 展示名称
	DisplayName *string
	// Role 角色描述
	Role *string
	// BrowserCapabilities 浏览器能力列表（⤵️25.8b）
	BrowserCapabilities []string
}

// activityGateKey 活动发射门禁键（subagent_id, task_id）。
// Python: tuple[str, str] (control.py:131-132)
type activityGateKey struct {
	// SubagentID 子代理标识
	SubagentID string
	// TaskID 任务标识
	TaskID string
}

// snapshotItem 快照合并条目：轮次或活动。
// Python: tuple[str, SubagentTurn | SubagentActivity] (control.py:806)
type snapshotItem struct {
	// kind 条目类型（"turn"/"activity"）
	kind string
	// subagentID 子代理标识
	subagentID string
	// seq 序号
	seq int
	// atMs 时间（Unix 毫秒）
	atMs float64
	// turn 轮次（kind=="turn"）
	turn *SubagentTurn
	// activity 活动（kind=="activity"）
	activity *SubagentActivity
}

// SubagentControl 父会话级子代理编排入口（spawn/wait/list/send_input/close/resume/持久化）。
// Python: SubagentControl (control.py:110)
type SubagentControl struct {
	// mu 保护可变状态（Go 并发偏差 D-25.8a-7）
	mu sync.Mutex
	// parentAgent 父代理执行体
	parentAgent any
	// parentSessionID 父会话标识
	parentSessionID string
	// parentSession 父会话对象
	parentSession any
	// config 运行时配置
	config SubagentRuntimeConfig
	// registry 实例配额与元数据注册表
	registry *SubagentRegistry
	// semaphore 共享并发槽位信号量
	semaphore chan struct{}
	// closedRecords 已关闭子代理记录表
	closedRecords map[string]SubagentRecord
	// closedOrder 关闭记录插入顺序（对齐 Python dict 顺序）
	closedOrder []string
	// turns 每子代理轮次历史
	turns map[string][]SubagentTurn
	// turnSeq 每子代理轮次序号计数
	turnSeq map[string]int
	// activities 每子代理持久化活动（上限 MaxActivitiesPerInstance）
	activities map[string][]SubagentActivity
	// activitySeq 每子代理活动序号计数
	activitySeq map[string]int
	// activityReady 已就绪的活动门禁
	activityReady map[activityGateKey]struct{}
	// pendingActivities 未就绪门禁前暂存的活动
	pendingActivities map[activityGateKey][]SubagentActivity
	// hydrated 是否已从父会话状态加载
	hydrated bool
	// mergedRecordsValid 持久化记录合并标记是否有效
	mergedRecordsValid bool
	// mergedRecordsRevision 上次合并时的桶版本
	mergedRecordsRevision int
	// activityEmitter 活动事件发射器
	activityEmitter *ActivityEmitter
	// transcriptEmitter 转写事件发射器
	transcriptEmitter *TranscriptEmitter
	// manager 子代理实例管理器
	manager *SubagentSessionManager
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// taskDescriptionMaxLen 任务描述最大长度
	// Python: _TASK_DESCRIPTION_MAX_LEN (control.py:66)
	taskDescriptionMaxLen = 2000
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentControl 创建父会话级子代理控制表。
// Python: SubagentControl.__init__ (control.py:113)
func NewSubagentControl(
	parentAgent any,
	parentSessionID string,
	config SubagentRuntimeConfig,
	parentSession any,
) *SubagentControl {
	semaphore := make(chan struct{}, config.MaxConcurrentRunning)
	control := &SubagentControl{
		parentAgent:           parentAgent,
		parentSessionID:       parentSessionID,
		parentSession:         parentSession,
		config:                config,
		registry:              NewSubagentRegistry(config),
		semaphore:             semaphore,
		closedRecords:         map[string]SubagentRecord{},
		turns:                 map[string][]SubagentTurn{},
		turnSeq:               map[string]int{},
		activities:            map[string][]SubagentActivity{},
		activitySeq:           map[string]int{},
		activityReady:         map[activityGateKey]struct{}{},
		pendingActivities:     map[activityGateKey][]SubagentActivity{},
		mergedRecordsValid:    false,
		mergedRecordsRevision: 0,
	}
	if config.EnableActivityStream && !isNilLike(parentSession) {
		if writer, ok := parentSession.(StreamWriter); ok {
			control.activityEmitter = NewActivityEmitter(writer, config)
			control.activityEmitter.Start()
		}
	}
	if config.EnableTranscriptStream && !isNilLike(parentSession) {
		if writer, ok := parentSession.(StreamWriter); ok {
			control.transcriptEmitter = NewTranscriptEmitter(writer, config)
		}
	}
	var activityHandler func(activity SubagentActivity)
	if config.EnableActivityStream {
		activityHandler = control.handleActivity
	}
	var transcriptHandler func(ctx context.Context, message SubagentMessage) error
	if config.EnableTranscriptStream {
		transcriptHandler = control.handleTranscriptMessage
	}
	control.manager = NewSubagentSessionManager(
		parentAgent,
		config,
		semaphore,
		SubagentSessionManagerOptions{
			ParentSession:       parentSession,
			StatusChangeHandler: control.handleInstanceStatusChanged,
			ActivityHandler:     activityHandler,
			TranscriptHandler:   transcriptHandler,
		},
	)
	return control
}

// Spawn 派生持久化子代理并入队首轮任务（不阻塞）。
// Python: SubagentControl.spawn (control.py:152)
func (c *SubagentControl) Spawn(
	ctx context.Context,
	subagentType string,
	query string,
	options SpawnOptions,
) (SpawnResult, error) {
	sticky := subagentlifecycle.IsStickySubagentType(subagentType)
	sid := derefString(options.SubagentID)
	if sid == "" {
		sid = BuildSubagentID(c.parentSessionID, subagentType, sticky)
	}
	existing := c.manager.Find(sid)
	if existing != nil && !existing.IsClosed() {
		return SpawnResult{}, BuildSubagentRuntimeError(
			fmt.Sprintf("subagent already live: %s; use subagent_wait to collect its result", sid),
			nil,
		)
	}

	taskID := NewTaskID()
	resolvedName, resolvedRole := c.resolveSpawnPresentation(subagentType, options.DisplayName, options.Role)
	taskDescription := truncateTaskDescription(query)
	reservation, err := c.acquireSlot(ctx)
	if err != nil {
		return SpawnResult{}, err
	}

	instance, err := c.manager.Create(ctx, SubagentCreateParams{
		SubagentType:        subagentType,
		SubagentID:          sid,
		ParentSessionID:     c.parentSessionID,
		DisplayName:         resolvedName,
		Role:                resolvedRole,
		BrowserCapabilities: options.BrowserCapabilities,
	})
	if err != nil {
		reservation.Rollback()
		return SpawnResult{}, err
	}
	reservation.Commit(SubagentMetadataBuildParams{
		SubagentID:      sid,
		SubagentType:    subagentType,
		TaskID:          taskID,
		DisplayName:     resolvedName,
		Role:            resolvedRole,
		TaskDescription: taskDescription,
	}.ToMetadata(c.parentSessionID))

	instance.Enqueue(UserInputOp{Query: query, TaskID: taskID})

	c.registry.Touch(sid)
	c.prepareTurnActivityGate(sid, taskID)
	c.emitRunningForTurn(ctx, sid, taskID)
	return SpawnResult{
		SubagentID: sid,
		TaskID:     taskID,
		Status:     instance.AgentStatus(),
	}, nil
}

// Wait 等待指定子代理达到终态或超时（严格 1:1，不等待期间新派生实例）。
// Python: SubagentControl.wait (control.py:222)
func (c *SubagentControl) Wait(ctx context.Context, subagentIDs []string, timeoutMs int) WaitResult {
	timeoutS := float64(clampTimeoutMs(timeoutMs)) / 1000.0
	deadline := time.Now().Add(time.Duration(timeoutS * float64(time.Second)))

	targets := dedupStrings(subagentIDs)
	statuses := map[string]SubagentStatus{}
	type waiter struct {
		sid      string
		receiver *StatusReceiver
	}
	var waiters []waiter

	for _, sid := range targets {
		instance := c.manager.Find(sid)
		if instance == nil {
			statuses[sid] = NotFoundStatus()
			continue
		}
		c.registry.Touch(sid)
		receiver := instance.SubscribeStatus()
		current := receiver.Current()
		if current.IsFinal() && !instance.HasPendingWork() {
			statuses[sid] = current
			continue
		}
		waiters = append(waiters, waiter{sid: sid, receiver: receiver})
	}

	if len(waiters) > 0 {
		waitCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		type waitOutcome struct {
			sid    string
			status SubagentStatus
		}
		resultCh := make(chan waitOutcome, len(waiters))
		for _, w := range waiters {
			w := w
			go func() {
				status := w.receiver.WaitForFinal(waitCtx)
				resultCh <- waitOutcome{sid: w.sid, status: status}
			}()
		}
		pending := len(waiters)
		for pending > 0 {
			select {
			case outcome := <-resultCh:
				pending--
				statuses[outcome.sid] = c.resolveFinal(outcome.sid, outcome.status)
			case <-waitCtx.Done():
				pending = 0
			}
		}
	}

	for _, sid := range targets {
		if _, ok := statuses[sid]; !ok {
			statuses[sid] = c.GetStatus(sid)
		}
	}

	timedOut := false
	for _, status := range statuses {
		if !status.IsFinal() {
			timedOut = true
			break
		}
	}

	results := map[string]string{}
	for _, sid := range targets {
		if statuses[sid].Kind != SubagentStatusCompleted {
			continue
		}
		instance := c.manager.Find(sid)
		if instance == nil {
			continue
		}
		if output := instance.LastOutput(); output != "" {
			results[sid] = output
		}
	}

	outputFiles := map[string]string{}
	for _, sid := range targets {
		if statuses[sid].Kind != SubagentStatusCompleted {
			continue
		}
		turn := c.latestAnsweredTurn(sid)
		if turn == nil || turn.OutputFile == nil || *turn.OutputFile == "" {
			continue
		}
		outputFiles[sid] = *turn.OutputFile
	}

	return WaitResult{
		Statuses:    statuses,
		Results:     results,
		OutputFiles: outputFiles,
		TimedOut:    timedOut,
	}
}

// GetStatus 返回实例当前状态快照（未找到返回 not_found）。
// Python: SubagentControl.get_status (control.py:297)
func (c *SubagentControl) GetStatus(subagentID string) SubagentStatus {
	instance := c.manager.Find(subagentID)
	if instance == nil {
		return NotFoundStatus()
	}
	return instance.AgentStatus()
}

// SubscribeStatus 返回实例状态订阅端（不存在返回 123029 错误）。
// Python: SubagentControl.subscribe_status (control.py:303)
func (c *SubagentControl) SubscribeStatus(subagentID string) (*StatusReceiver, error) {
	instance, err := c.manager.Get(subagentID)
	if err != nil {
		return nil, err
	}
	return instance.SubscribeStatus(), nil
}

// ListLive 返回活跃子代理元数据列表。
// Python: SubagentControl.list_live (control.py:306)
func (c *SubagentControl) ListLive() []SubagentMetadata {
	return c.registry.ListLive()
}

// Capacity 返回当前槽位使用情况。
// Python: SubagentControl.capacity (control.py:309)
func (c *SubagentControl) Capacity() map[string]int {
	return map[string]int{
		"used": c.registry.Count(),
		"max":  c.config.MaxSubagents,
	}
}

// DescribeOne 返回单个子代理外部状态载荷（从未注册返回 nil）。
// Python: SubagentControl.describe_one (control.py:316)
func (c *SubagentControl) DescribeOne(subagentID string) map[string]any {
	metadata := c.registry.FindMetadata(subagentID)
	instance := c.manager.Find(subagentID)
	if metadata == nil && instance == nil {
		c.mu.Lock()
		record, ok := c.closedRecords[subagentID]
		c.mu.Unlock()
		if !ok {
			return nil
		}
		return closedRecordToPayload(record, c.parentSessionID)
	}

	if metadata == nil {
		status := NotFoundStatus()
		subagentType := ""
		displayName := subagentID
		role := ""
		revision := 0
		if instance != nil {
			status = instance.AgentStatus()
			subagentType = instance.SubagentType
			displayName = instance.DisplayName
			role = instance.Role
			revision = instance.Revision()
		}
		return BuildSubagentUpdatedPayload(SubagentUpdatedPayloadParams{
			SubagentID:      subagentID,
			SubagentType:    subagentType,
			DisplayName:     displayName,
			Role:            role,
			ParentSessionID: c.parentSessionID,
			TaskDescription: "",
			CreatedAtMs:     0.0,
			UpdatedAtMs:     0.0,
			ClosedAtMs:      nil,
			Status:          status,
			Revision:        revision,
		})
	}

	status := NotFoundStatus()
	revision := 0
	if instance != nil {
		status = instance.AgentStatus()
		revision = instance.Revision()
	}
	return metadataToPayload(*metadata, status, revision, c.parentSessionID)
}

// DescribeLive 返回全部活跃子代理外部状态载荷。
// Python: SubagentControl.describe_live (control.py:351)
func (c *SubagentControl) DescribeLive() []map[string]any {
	rows := make([]map[string]any, 0)
	for _, metadata := range c.registry.ListLive() {
		instance := c.manager.Find(metadata.SubagentID)
		if instance == nil {
			continue
		}
		rows = append(rows, metadataToPayload(
			metadata,
			instance.AgentStatus(),
			instance.Revision(),
			c.parentSessionID,
		))
	}
	return rows
}

// DescribeClosed 返回全部已关闭可恢复子代理外部状态载荷。
// Python: SubagentControl.describe_closed (control.py:368)
func (c *SubagentControl) DescribeClosed() []map[string]any {
	records := c.closedRecordsInOrder()
	rows := make([]map[string]any, 0, len(records))
	for _, record := range records {
		rows = append(rows, closedRecordToPayload(record, c.parentSessionID))
	}
	return rows
}

// DescribeList 返回活跃与已关闭子代理的统一列表视图。
// Python: SubagentControl.describe_list (control.py:375)
func (c *SubagentControl) DescribeList() map[string]any {
	c.MergePersistedRecords()
	live := c.DescribeLive()
	closed := c.DescribeClosed()
	return map[string]any{
		"capacity":         c.Capacity(),
		"subagents":        live,
		"live_subagents":   live,
		"closed_subagents": closed,
		"summary": map[string]any{
			"live_count":   len(live),
			"closed_count": len(closed),
		},
	}
}

// EmitStatusUpdate 向父会话流推送一条子代理状态更新。
// Python: SubagentControl.emit_status_update (control.py:393)
func (c *SubagentControl) EmitStatusUpdate(ctx context.Context, subagentID string, session any) {
	target := session
	if isNilLike(target) {
		c.mu.Lock()
		target = c.parentSession
		c.mu.Unlock()
	}
	if isNilLike(target) {
		return
	}
	writer, ok := target.(StreamWriter)
	if !ok {
		return
	}
	projection := c.DescribeOne(subagentID)
	if projection == nil {
		return
	}
	EmitSubagentUpdated(ctx, writer, projection)
}

// SendInput 入队后续输入并返回新任务标识（不阻塞）。
// Python: SubagentControl.send_input (control.py:408)
func (c *SubagentControl) SendInput(
	ctx context.Context,
	subagentID string,
	query string,
	interrupt bool,
) (string, error) {
	instance := c.manager.Find(subagentID)
	if instance == nil || instance.IsClosed() {
		return "", BuildSubagentRuntimeError(
			fmt.Sprintf("subagent closed or not found: %s; call subagent_resume first", subagentID),
			nil,
		)
	}
	if interrupt {
		instance.Interrupt()
	}
	taskID := NewTaskID()
	// Go worker 会立即并发消费队列；先置 pending_init 再入队，保持 Python
	//（单事件循环下 worker 不会在入队与 pending_init 之间调度）的可观测顺序。
	instance.Status.Set(PendingInitStatus())
	instance.Enqueue(UserInputOp{Query: query, TaskID: taskID})
	c.registry.Touch(subagentID)
	metadata := c.registry.FindMetadata(subagentID)
	if metadata != nil {
		updated := *metadata
		tid := taskID
		updated.CurrentTaskID = &tid
		updated.TaskDescription = truncateTaskDescription(query)
		updated.UpdatedAtMs = nowMsFloat()
		c.registry.UpdateMetadata(subagentID, func(m *SubagentMetadata) { *m = updated })
	}
	c.prepareTurnActivityGate(subagentID, taskID)
	c.emitRunningForTurn(ctx, subagentID, taskID)
	return taskID, nil
}

// Resume 从检查点恢复已关闭/驱逐的子代理（不入队任务）。
// Python: SubagentControl.resume (control.py:436)
func (c *SubagentControl) Resume(ctx context.Context, subagentID string) (ResumeResult, error) {
	existing := c.manager.Find(subagentID)
	if existing != nil && !existing.IsClosed() {
		status := c.finalizeResumeIdle(ctx, subagentID, existing)
		message := "Instance is already live; use subagent_send_input directly."
		return ResumeResult{
			Status:   status,
			Restored: false,
			Message:  &message,
		}, nil
	}

	c.mu.Lock()
	record, ok := c.closedRecords[subagentID]
	c.mu.Unlock()
	if !ok {
		c.MergePersistedRecords()
		c.mu.Lock()
		record, ok = c.closedRecords[subagentID]
		c.mu.Unlock()
	}
	if !ok {
		return ResumeResult{}, RaiseSubagentNotFound(subagentID)
	}

	cp := checkpointer.GetCheckpointer()
	exists, err := cp.SessionExists(ctx, subagentID)
	if err != nil {
		return ResumeResult{}, err
	}
	if !exists {
		return ResumeResult{}, RaiseSubagentNotFound(subagentID)
	}

	reservation, err := c.acquireSlot(ctx)
	if err != nil {
		return ResumeResult{}, err
	}
	_, err = c.manager.Restore(ctx, SubagentCreateParams{
		SubagentType:    record.SubagentType,
		SubagentID:      subagentID,
		ParentSessionID: c.parentSessionID,
		DisplayName:     record.DisplayName,
		Role:            record.Role,
	})
	if err != nil {
		reservation.Rollback()
		return ResumeResult{}, err
	}
	reservation.Commit(c.buildMetadataFromRecord(record, nil))

	c.mu.Lock()
	c.deleteClosedRecordLocked(subagentID)
	c.mu.Unlock()

	restored := c.manager.Find(subagentID)
	if restored == nil {
		return ResumeResult{Status: PendingInitStatus(), Restored: true}, nil
	}
	status := c.finalizeResumeIdle(ctx, subagentID, restored)
	return ResumeResult{Status: status, Restored: true}, nil
}

// Close 关闭非运行中的子代理。
// Python: SubagentControl.close (control.py:481)
func (c *SubagentControl) Close(ctx context.Context, subagentID string, reason string) (SubagentStatus, error) {
	instance, err := c.manager.Get(subagentID)
	if err != nil {
		return SubagentStatus{}, err
	}
	previous := instance.AgentStatus()
	if previous.Kind == SubagentStatusRunning {
		return SubagentStatus{}, BuildSubagentRuntimeError(
			fmt.Sprintf("cannot close running subagent: %s", subagentID),
			nil,
		)
	}
	_ = c.evictFromMemory(ctx, subagentID, reason, true)
	return previous, nil
}

// CancelAll 强制关闭全部活跃子代理（无论是否运行中）。
// Python: SubagentControl.cancel_all (control.py:491)
func (c *SubagentControl) CancelAll(ctx context.Context, reason string) []string {
	closed := make([]string, 0)
	for _, sid := range c.manager.ListIDs() {
		if err := c.evictFromMemory(ctx, sid, reason, false); err != nil {
			logger.Warn(logComponent).Err(err).
				Str("subagent_id", sid).
				Msg("[SubagentControl] cancel_all failed")
			c.registry.Release(sid)
		}
		closed = append(closed, sid)
	}
	c.Persist(ctx)
	return closed
}

// SetParentSession 重新绑定到同会话 ID 的活跃父会话。
// Python: SubagentControl.set_parent_session (control.py:523)
func (c *SubagentControl) SetParentSession(session any) {
	c.mu.Lock()
	if !sameSessionRef(session, c.parentSession) {
		c.mergedRecordsValid = false
	}
	c.parentSession = session
	c.mu.Unlock()
}

// MergePersistedRecords 把父会话桶中的子代理记录合并入已关闭视图。
// Python: SubagentControl.merge_persisted_records (control.py:544)
func (c *SubagentControl) MergePersistedRecords() {
	c.mu.Lock()
	session := c.parentSession
	c.mu.Unlock()
	if isNilLike(session) {
		return
	}
	store, _ := session.(SessionStateStore)
	bucket := ReadSubagentBucket(store)
	c.mergePersistedRecordBucket(bucket)
}

// Hydrate 从父会话状态加载持久化记录、轮次与活动。
// Python: SubagentControl.hydrate (control.py:551)
func (c *SubagentControl) Hydrate() {
	c.mu.Lock()
	if c.hydrated || isNilLike(c.parentSession) {
		c.mu.Unlock()
		return
	}
	session := c.parentSession
	c.mu.Unlock()

	store, _ := session.(SessionStateStore)
	bucket := ReadSubagentBucket(store)
	c.mergePersistedRecordBucket(bucket)

	if turns, ok := bucket["turns"].(map[string]any); ok {
		for sid, rawTurns := range turns {
			rawList, ok := rawTurns.([]any)
			if !ok {
				continue
			}
			items := make([]SubagentTurn, 0, len(rawList))
			for _, item := range rawList {
				if rawMap, ok := item.(map[string]any); ok {
					items = append(items, SubagentTurnFromDict(rawMap))
				}
			}
			if len(items) == 0 {
				continue
			}
			sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
			maxSeq := items[0].Seq
			for _, item := range items {
				if item.Seq > maxSeq {
					maxSeq = item.Seq
				}
			}
			c.mu.Lock()
			c.turns[sid] = items
			c.turnSeq[sid] = maxSeq
			c.mu.Unlock()
		}
	}

	if activities, ok := bucket["activities"].(map[string]any); ok {
		for sid, rawItems := range activities {
			rawList, ok := rawItems.([]any)
			if !ok {
				continue
			}
			items := make([]SubagentActivity, 0, len(rawList))
			for _, item := range rawList {
				if rawMap, ok := item.(map[string]any); ok {
					items = append(items, SubagentActivityFromDict(rawMap))
				}
			}
			if len(items) == 0 {
				continue
			}
			sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
			maxSeq := items[0].Seq
			for _, item := range items {
				if item.Seq > maxSeq {
					maxSeq = item.Seq
				}
			}
			if len(items) > MaxActivitiesPerInstance {
				items = items[len(items)-MaxActivitiesPerInstance:]
			}
			c.mu.Lock()
			c.activities[sid] = items
			c.activitySeq[sid] = maxSeq
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	c.hydrated = true
	c.mu.Unlock()
}

// Flush 把已关闭记录、轮次与活动写入父会话状态（不提交检查点）。
// Python: SubagentControl.flush (control.py:583)
func (c *SubagentControl) Flush() {
	c.mu.Lock()
	session := c.parentSession
	c.mu.Unlock()
	if isNilLike(session) {
		return
	}
	store, _ := session.(SessionStateStore)
	bucket := ReadSubagentBucket(store)
	records := asAnyMap(bucket["records"])
	turns := asAnyMap(bucket["turns"])
	activities := asAnyMap(bucket["activities"])

	c.mu.Lock()
	for _, sid := range c.closedOrder {
		if record, ok := c.closedRecords[sid]; ok {
			records[sid] = record.ToDict()
		}
	}
	c.mu.Unlock()

	for _, metadata := range c.registry.ListLive() {
		records[metadata.SubagentID] = metadataToRecord(metadata).ToDict()
	}

	c.mu.Lock()
	turnsCopy := make(map[string][]SubagentTurn, len(c.turns))
	for sid, items := range c.turns {
		turnsCopy[sid] = append([]SubagentTurn(nil), items...)
	}
	activitiesCopy := make(map[string][]SubagentActivity, len(c.activities))
	for sid, items := range c.activities {
		activitiesCopy[sid] = append([]SubagentActivity(nil), items...)
	}
	c.mu.Unlock()

	for sid, items := range turnsCopy {
		existing := make([]SubagentTurn, 0)
		for _, rawMap := range dictItems(turns[sid]) {
			existing = append(existing, SubagentTurnFromDict(rawMap))
		}
		merged := mergeTurns(existing, items)
		out := make([]any, len(merged))
		for i, item := range merged {
			out[i] = item.ToDict()
		}
		turns[sid] = out
	}

	for sid, items := range activitiesCopy {
		existing := make([]SubagentActivity, 0)
		for _, rawMap := range dictItems(activities[sid]) {
			existing = append(existing, SubagentActivityFromDict(rawMap))
		}
		merged := mergeActivities(existing, items)
		out := make([]any, len(merged))
		for i, item := range merged {
			out[i] = item.ToDict()
		}
		activities[sid] = out
	}

	records, turns, activities = TrimPersistedBucket(
		records,
		turns,
		MaxPersistedRecords(c.config.MaxSubagents),
		MaxTurnsPerInstance,
		activities,
		MaxActivitiesPerInstance,
	)
	revision := asInt(bucket["revision"]) + 1
	MergeSubagentBucket(store, map[string]any{
		"records":    records,
		"turns":      turns,
		"activities": activities,
		"revision":   revision,
	})
}

// Persist 写入父会话状态并提交检查点。
// Python: SubagentControl.persist (control.py:630)
func (c *SubagentControl) Persist(ctx context.Context) {
	c.Flush()
	c.mu.Lock()
	session := c.parentSession
	c.mu.Unlock()
	if isNilLike(session) {
		return
	}
	committer, ok := session.(interface {
		Commit(ctx context.Context) error
	})
	if !ok {
		return
	}
	if err := committer.Commit(ctx); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[SubagentControl] persist failed")
	}
}

// Snapshot 返回父会话子代理与问答历史的只读分页视图。
// Python: SubagentControl.snapshot (control.py:646)
func (c *SubagentControl) Snapshot(cursor *string, pageSize int) SubagentSnapshot {
	if pageSize <= 0 {
		pageSize = DefaultSnapshotPageSize
	}
	subagents := make([]map[string]any, 0)
	seen := map[string]struct{}{}
	for _, row := range c.DescribeLive() {
		sid := asString(row["subagent_id"])
		if sid != "" {
			seen[sid] = struct{}{}
		}
		subagents = append(subagents, row)
	}
	for _, record := range c.closedRecordsInOrder() {
		if _, exists := seen[record.SubagentID]; exists {
			continue
		}
		subagents = append(subagents, closedRecordToPayload(record, c.parentSessionID))
	}

	allTurns := c.allTurnsFlat()
	allActivities := c.allActivitiesFlat()
	mergedItems := mergeSnapshotItems(allTurns, allActivities)
	startIndex := cursorStartIndexMerged(mergedItems, cursor)
	endIndex := startIndex + pageSize
	if startIndex > len(mergedItems) {
		startIndex = len(mergedItems)
	}
	if endIndex > len(mergedItems) {
		endIndex = len(mergedItems)
	}
	if endIndex < startIndex {
		endIndex = startIndex
	}
	pageItems := mergedItems[startIndex:endIndex]
	pageTurns := make([]SubagentTurn, 0)
	pageActivities := make([]SubagentActivity, 0)
	for _, item := range pageItems {
		if item.kind == "turn" && item.turn != nil {
			pageTurns = append(pageTurns, *item.turn)
		}
		if item.kind == "activity" && item.activity != nil {
			pageActivities = append(pageActivities, *item.activity)
		}
	}
	var nextCursor *string
	if startIndex+pageSize < len(mergedItems) && len(pageItems) > 0 {
		last := pageItems[len(pageItems)-1]
		value := fmt.Sprintf("%s:%d:%s", last.subagentID, last.seq, last.kind)
		nextCursor = &value
	}
	return SubagentSnapshot{
		Subagents:  subagents,
		Turns:      pageTurns,
		Activities: pageActivities,
		Cursor:     nextCursor,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// clampTimeoutMs 把等待超时限制在 [WaitTimeoutMsMin, WaitTimeoutMsMax]。
// Python: min(max(timeout_ms, WAIT_TIMEOUT_MS_MIN), WAIT_TIMEOUT_MS_MAX) (control.py:227)
func clampTimeoutMs(timeoutMs int) int {
	if timeoutMs < WaitTimeoutMsMin {
		return WaitTimeoutMsMin
	}
	if timeoutMs > WaitTimeoutMsMax {
		return WaitTimeoutMsMax
	}
	return timeoutMs
}

// dedupStrings 保持首次出现顺序去重（对齐 Python dict.fromkeys）。
func dedupStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// sameSessionRef 判断两个会话引用是否同一对象（对齐 Python `is`）。
func sameSessionRef(a, b any) bool {
	aNil := isNilLike(a)
	bNil := isNilLike(b)
	if aNil || bNil {
		return aNil && bNil
	}
	va := reflect.ValueOf(a)
	vb := reflect.ValueOf(b)
	if va.Type() != vb.Type() {
		return false
	}
	if !va.Type().Comparable() {
		return false
	}
	return va.Interface() == vb.Interface()
}

// dictItems 把取值规整为 map 列表（缺少类型时返回 nil）。
func dictItems(value any) []map[string]any {
	switch v := value.(type) {
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if rawMap, ok := item.(map[string]any); ok {
				out = append(out, rawMap)
			}
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(v))
		copy(out, v)
		return out
	default:
		return nil
	}
}

// anySlice 把任意切片/数组值转为 []any（用于反射读取 Python 列表属性）。
func anySlice(value any) []any {
	if isNilLike(value) {
		return nil
	}
	v := reflect.ValueOf(value)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return nil
	}
	if v.Kind() == reflect.Slice && v.IsNil() {
		return nil
	}
	out := make([]any, v.Len())
	for i := 0; i < v.Len(); i++ {
		out[i] = v.Index(i).Interface()
	}
	return out
}

// cursorStartIndexMerged 根据游标查找合并快照项的起始下标。
// Python: _cursor_start_index_merged (control.py:85)
func cursorStartIndexMerged(items []snapshotItem, cursor *string) int {
	if cursor == nil || *cursor == "" {
		return 0
	}
	parts := strings.Split(*cursor, ":")
	if len(parts) < 2 {
		return 0
	}
	subagentID := parts[0]
	seq, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0
	}
	kind := ""
	hasKind := false
	if len(parts) > 2 {
		kind = parts[2]
		hasKind = true
	}
	for index, item := range items {
		if item.subagentID != subagentID {
			continue
		}
		if item.seq > seq {
			return index
		}
		if item.seq == seq && hasKind && item.kind > kind {
			return index
		}
	}
	return len(items)
}

// mergeTurns 按 seq 合并轮次（pending 覆盖 existing），按 seq 升序返回。
// Python: SubagentControl._merge_turns (control.py:774)
func mergeTurns(existing []SubagentTurn, pending []SubagentTurn) []SubagentTurn {
	merged := make(map[int]SubagentTurn, len(existing)+len(pending))
	for _, turn := range existing {
		merged[turn.Seq] = turn
	}
	for _, turn := range pending {
		merged[turn.Seq] = turn
	}
	keys := make([]int, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	out := make([]SubagentTurn, 0, len(keys))
	for _, key := range keys {
		out = append(out, merged[key])
	}
	return out
}

// mergeActivities 按 seq 合并活动（pending 覆盖 existing），按 seq 升序返回。
// Python: SubagentControl._merge_activities (control.py:781)
func mergeActivities(existing []SubagentActivity, pending []SubagentActivity) []SubagentActivity {
	merged := make(map[int]SubagentActivity, len(existing)+len(pending))
	for _, activity := range existing {
		merged[activity.Seq] = activity
	}
	for _, activity := range pending {
		merged[activity.Seq] = activity
	}
	keys := make([]int, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	out := make([]SubagentActivity, 0, len(keys))
	for _, key := range keys {
		out = append(out, merged[key])
	}
	return out
}

// mergeSnapshotItems 合并轮次与活动为统一排序项。
// Python: SubagentControl._merge_snapshot_items (control.py:805)
func mergeSnapshotItems(turns []SubagentTurn, activities []SubagentActivity) []snapshotItem {
	items := make([]snapshotItem, 0, len(turns)+len(activities))
	for i := range turns {
		turn := turns[i]
		items = append(items, snapshotItem{
			kind:       "turn",
			subagentID: turn.SubagentID,
			seq:        turn.Seq,
			atMs:       turn.CreatedAtMs,
			turn:       &turn,
		})
	}
	for i := range activities {
		activity := activities[i]
		items = append(items, snapshotItem{
			kind:       "activity",
			subagentID: activity.SubagentID,
			seq:        activity.Seq,
			atMs:       activity.AtMs,
			activity:   &activity,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.subagentID != b.subagentID {
			return a.subagentID < b.subagentID
		}
		if a.seq != b.seq {
			return a.seq < b.seq
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.atMs < b.atMs
	})
	return items
}

// truncateTaskDescription 截断任务描述到 2000 字符（按 Python 字符计）。
// Python: SubagentControl._truncate_task_description (control.py:1025)
func truncateTaskDescription(query string) string {
	text := strings.TrimSpace(query)
	runes := []rune(text)
	if len(runes) <= taskDescriptionMaxLen {
		return text
	}
	return string(runes[:taskDescriptionMaxLen])
}

// touchMetadataTimestamps 按状态更新元数据时间戳与关闭时间。
// Python: SubagentControl._touch_metadata_timestamps (control.py:1032)
func touchMetadataTimestamps(metadata *SubagentMetadata, status SubagentStatus) {
	metadata.UpdatedAtMs = nowMsFloat()
	view := MapStatusToView(status)
	if view["status"] == "idle" {
		metadata.ClosedAtMs = nil
	} else if IsInstanceClosed(status) && metadata.ClosedAtMs == nil {
		v := metadata.UpdatedAtMs
		metadata.ClosedAtMs = &v
	}
}

// closedRecordToPayload 把关闭记录转为外部状态载荷。
// Python: SubagentControl._closed_record_to_payload (control.py:955)
func closedRecordToPayload(record SubagentRecord, parentSessionID string) map[string]any {
	closeReason := "parent_ended"
	if record.ClosedReason != nil && *record.ClosedReason != "" {
		closeReason = *record.ClosedReason
	}
	return BuildSubagentUpdatedPayload(SubagentUpdatedPayloadParams{
		SubagentID:      record.SubagentID,
		SubagentType:    record.SubagentType,
		DisplayName:     record.DisplayName,
		Role:            record.Role,
		ParentSessionID: parentSessionID,
		TaskDescription: record.TaskDescription,
		CreatedAtMs:     record.CreatedAtMs,
		UpdatedAtMs:     record.UpdatedAtMs,
		ClosedAtMs:      record.ClosedAtMs,
		Status:          ClosedStatus(closeReason),
		Revision:        0,
	})
}

// metadataToPayload 把活跃元数据转为外部状态载荷。
// Python: SubagentControl._metadata_to_payload (control.py:975)
func metadataToPayload(
	metadata SubagentMetadata,
	status SubagentStatus,
	revision int,
	parentSessionID string,
) map[string]any {
	return BuildSubagentUpdatedPayload(SubagentUpdatedPayloadParams{
		SubagentID:      metadata.SubagentID,
		SubagentType:    metadata.SubagentType,
		DisplayName:     metadata.DisplayName,
		Role:            metadata.Role,
		ParentSessionID: parentSessionID,
		TaskDescription: metadata.TaskDescription,
		CreatedAtMs:     metadata.CreatedAtMs,
		UpdatedAtMs:     metadata.UpdatedAtMs,
		ClosedAtMs:      metadata.ClosedAtMs,
		Status:          status,
		Revision:        revision,
	})
}

// metadataToRecord 把活跃元数据转为持久化记录（closed_reason 为空）。
// Python: SubagentControl._metadata_to_record (control.py:760)
func metadataToRecord(metadata SubagentMetadata) SubagentRecord {
	return SubagentRecord{
		SubagentID:      metadata.SubagentID,
		SubagentType:    metadata.SubagentType,
		DisplayName:     metadata.DisplayName,
		Role:            metadata.Role,
		TaskDescription: metadata.TaskDescription,
		CreatedAtMs:     metadata.CreatedAtMs,
		UpdatedAtMs:     metadata.UpdatedAtMs,
		ClosedAtMs:      metadata.ClosedAtMs,
		ClosedReason:    nil,
	}
}

// setClosedRecordLocked 写入关闭记录并维护插入顺序（调用方持锁）。
func (c *SubagentControl) setClosedRecordLocked(sid string, record SubagentRecord) {
	if _, exists := c.closedRecords[sid]; !exists {
		c.closedOrder = append(c.closedOrder, sid)
	}
	c.closedRecords[sid] = record
}

// deleteClosedRecordLocked 删除关闭记录并维护插入顺序（调用方持锁）。
func (c *SubagentControl) deleteClosedRecordLocked(sid string) {
	if _, exists := c.closedRecords[sid]; !exists {
		return
	}
	delete(c.closedRecords, sid)
	for i, id := range c.closedOrder {
		if id == sid {
			c.closedOrder = append(c.closedOrder[:i], c.closedOrder[i+1:]...)
			break
		}
	}
}

// closedRecordsInOrder 返回按插入顺序排列的关闭记录副本。
func (c *SubagentControl) closedRecordsInOrder() []SubagentRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]SubagentRecord, 0, len(c.closedOrder))
	for _, sid := range c.closedOrder {
		if record, ok := c.closedRecords[sid]; ok {
			out = append(out, record)
		}
	}
	return out
}

// resolveFinal 解析等待任务结果（非终态或异常时回退当前状态）。
// Python: SubagentControl._resolve_final (control.py:1094)
func (c *SubagentControl) resolveFinal(sid string, status SubagentStatus) SubagentStatus {
	if status.IsFinal() {
		return status
	}
	return c.GetStatus(sid)
}

// evictFromMemory 从内存移除实例、落关闭记录并释放槽位（可选持久化）。
// Python: SubagentControl._evict_from_memory (control.py:686)
func (c *SubagentControl) evictFromMemory(
	ctx context.Context,
	subagentID string,
	reason string,
	persist bool,
) error {
	metadata := c.registry.FindMetadata(subagentID)
	if metadata != nil && metadata.ClosedAtMs == nil {
		closedAt := nowMsFloat()
		c.registry.UpdateMetadata(subagentID, func(m *SubagentMetadata) {
			if m.ClosedAtMs == nil {
				m.ClosedAtMs = &closedAt
			}
		})
	}
	c.manager.Remove(subagentID, reason)
	if metadata != nil {
		if latest := c.registry.FindMetadata(subagentID); latest != nil {
			metadata = latest
		}
		c.storeClosedRecord(*metadata, reason)
	}
	c.registry.Release(subagentID)
	if persist {
		c.Persist(ctx)
	} else {
		c.Flush()
	}
	return nil
}

// acquireSlot 预留槽位；容量满且启用 LRU 时驱逐可驱逐实例后重试。
// Python: SubagentControl._acquire_slot (control.py:705)
func (c *SubagentControl) acquireSlot(ctx context.Context) (*SpawnReservation, error) {
	reservation, err := c.registry.ReserveSlot()
	if err == nil {
		return reservation, nil
	}
	if !c.config.EnableLRUEviction {
		return nil, err
	}
	for _, sid := range c.registry.LRUCandidates() {
		instance := c.manager.Find(sid)
		if instance != nil && instance.IsEvictable() {
			if _, closeErr := c.Close(ctx, sid, "evicted"); closeErr != nil {
				return nil, closeErr
			}
			return c.registry.ReserveSlot()
		}
	}
	return nil, err
}

// buildMetadataFromRecord 由关闭记录重建活跃元数据。
// Python: SubagentControl._build_metadata_from_record (control.py:718)
func (c *SubagentControl) buildMetadataFromRecord(record SubagentRecord, taskID *string) SubagentMetadata {
	nowMono := monotonicNow()
	nowMs := nowMsFloat()
	return SubagentMetadata{
		SubagentID:      record.SubagentID,
		SubagentType:    record.SubagentType,
		DisplayName:     record.DisplayName,
		Role:            record.Role,
		ParentSessionID: c.parentSessionID,
		CreatedAt:       nowMono,
		LastUsedAt:      nowMono,
		CurrentTaskID:   taskID,
		TaskDescription: record.TaskDescription,
		CreatedAtMs:     record.CreatedAtMs,
		UpdatedAtMs:     nowMs,
	}
}

// storeClosedRecord 写入关闭记录并裁剪超限记录。
// Python: SubagentControl._store_closed_record (control.py:740)
func (c *SubagentControl) storeClosedRecord(metadata SubagentMetadata, closeReason string) {
	closedAtMs := nowMsFloat()
	if metadata.ClosedAtMs != nil && *metadata.ClosedAtMs != 0 {
		closedAtMs = *metadata.ClosedAtMs
	}
	reason := closeReason
	record := SubagentRecord{
		SubagentID:      metadata.SubagentID,
		SubagentType:    metadata.SubagentType,
		DisplayName:     metadata.DisplayName,
		Role:            metadata.Role,
		TaskDescription: metadata.TaskDescription,
		CreatedAtMs:     metadata.CreatedAtMs,
		UpdatedAtMs:     closedAtMs,
		ClosedAtMs:      &closedAtMs,
		ClosedReason:    &reason,
	}
	c.mu.Lock()
	c.setClosedRecordLocked(metadata.SubagentID, record)
	c.mu.Unlock()
	c.trimClosedRecords()
}

// allTurnsFlat 返回按 (subagent_id, seq) 排序的全部轮次副本。
// Python: SubagentControl._all_turns_flat (control.py:791)
func (c *SubagentControl) allTurnsFlat() []SubagentTurn {
	c.mu.Lock()
	sids := make([]string, 0, len(c.turns))
	for sid := range c.turns {
		sids = append(sids, sid)
	}
	turns := make([]SubagentTurn, 0)
	for _, sid := range sids {
		turns = append(turns, c.turns[sid]...)
	}
	c.mu.Unlock()
	sort.SliceStable(turns, func(i, j int) bool {
		if turns[i].SubagentID != turns[j].SubagentID {
			return turns[i].SubagentID < turns[j].SubagentID
		}
		return turns[i].Seq < turns[j].Seq
	})
	return turns
}

// allActivitiesFlat 返回按 (subagent_id, seq) 排序的全部活动副本。
// Python: SubagentControl._all_activities_flat (control.py:798)
func (c *SubagentControl) allActivitiesFlat() []SubagentActivity {
	c.mu.Lock()
	sids := make([]string, 0, len(c.activities))
	for sid := range c.activities {
		sids = append(sids, sid)
	}
	activities := make([]SubagentActivity, 0)
	for _, sid := range sids {
		activities = append(activities, c.activities[sid]...)
	}
	c.mu.Unlock()
	sort.SliceStable(activities, func(i, j int) bool {
		if activities[i].SubagentID != activities[j].SubagentID {
			return activities[i].SubagentID < activities[j].SubagentID
		}
		return activities[i].Seq < activities[j].Seq
	})
	return activities
}

// resolveTaskID 解析子代理当前任务标识。
// Python: SubagentControl._resolve_task_id (control.py:818)
func (c *SubagentControl) resolveTaskID(subagentID string) string {
	instance := c.manager.Find(subagentID)
	if instance != nil {
		if current := instance.CurrentTaskID(); current != "" {
			return current
		}
	}
	metadata := c.registry.FindMetadata(subagentID)
	if metadata != nil && metadata.CurrentTaskID != nil && *metadata.CurrentTaskID != "" {
		return *metadata.CurrentTaskID
	}
	return ""
}

// prepareTurnActivityGate 清理该子代理旧门禁与暂存活动。
// Python: SubagentControl._prepare_turn_activity_gate (control.py:827)
func (c *SubagentControl) prepareTurnActivityGate(subagentID string, taskID string) {
	c.mu.Lock()
	for key := range c.activityReady {
		if key.SubagentID == subagentID {
			delete(c.activityReady, key)
		}
	}
	for key := range c.pendingActivities {
		if key.SubagentID == subagentID {
			delete(c.pendingActivities, key)
		}
	}
	c.mu.Unlock()
}

// emitRunningForTurn 推送 running 状态并在确认后放行该轮活动。
// Python: SubagentControl._emit_running_for_turn (control.py:833)
func (c *SubagentControl) emitRunningForTurn(ctx context.Context, subagentID string, taskID string) {
	resolvedTaskID := taskID
	if resolvedTaskID == "" {
		resolvedTaskID = c.resolveTaskID(subagentID)
	}
	if resolvedTaskID == "" {
		return
	}
	gateKey := activityGateKey{SubagentID: subagentID, TaskID: resolvedTaskID}
	c.mu.Lock()
	_, ready := c.activityReady[gateKey]
	c.mu.Unlock()
	if ready {
		return
	}
	c.EmitStatusUpdate(ctx, subagentID, nil)
	projection := c.DescribeOne(subagentID)
	if projection == nil {
		return
	}
	if statusValue, _ := projection["status"].(string); statusValue != "running" {
		return
	}
	c.markActivityReady(subagentID, resolvedTaskID)
}

// markActivityReady 标记门禁就绪并补发暂存活动。
// Python: SubagentControl._mark_activity_ready (control.py:850)
func (c *SubagentControl) markActivityReady(subagentID string, taskID string) {
	gateKey := activityGateKey{SubagentID: subagentID, TaskID: taskID}
	c.mu.Lock()
	c.activityReady[gateKey] = struct{}{}
	pending := c.pendingActivities[gateKey]
	delete(c.pendingActivities, gateKey)
	c.mu.Unlock()
	for _, activity := range pending {
		c.dispatchActivity(activity)
	}
}

// handleActivity 处理活动：未就绪门禁先暂存，否则派发。
// Python: SubagentControl._handle_activity (control.py:857)
func (c *SubagentControl) handleActivity(activity SubagentActivity) {
	taskID := activity.TaskID
	if taskID == "" {
		taskID = c.resolveTaskID(activity.SubagentID)
	}
	if taskID != "" {
		gateKey := activityGateKey{SubagentID: activity.SubagentID, TaskID: taskID}
		c.mu.Lock()
		_, ready := c.activityReady[gateKey]
		if !ready {
			c.pendingActivities[gateKey] = append(c.pendingActivities[gateKey], activity)
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
	c.dispatchActivity(activity)
}

// dispatchActivity 发射活动并按需持久化到内存活动表。
// Python: SubagentControl._dispatch_activity (control.py:866)
func (c *SubagentControl) dispatchActivity(activity SubagentActivity) {
	if c.activityEmitter != nil {
		c.activityEmitter.Offer(activity)
	}
	if !activity.IsPersistable() {
		return
	}
	sid := activity.SubagentID
	c.mu.Lock()
	bucket := append(c.activities[sid], activity)
	if len(bucket) > MaxActivitiesPerInstance {
		bucket = bucket[len(bucket)-MaxActivitiesPerInstance:]
	}
	c.activities[sid] = bucket
	seq := c.activitySeq[sid]
	if activity.Seq > seq {
		seq = activity.Seq
	}
	c.activitySeq[sid] = seq
	c.mu.Unlock()
}

// handleTranscriptMessage 转发转写消息到发射器。
// Python: SubagentControl._handle_transcript_message (control.py:879)
func (c *SubagentControl) handleTranscriptMessage(ctx context.Context, message SubagentMessage) error {
	if c.transcriptEmitter != nil {
		c.transcriptEmitter.Emit(ctx, message)
	}
	return nil
}

// latestAnsweredTurn 返回最近一条有回答的轮次。
// Python: SubagentControl._latest_answered_turn (control.py:883)
func (c *SubagentControl) latestAnsweredTurn(subagentID string) *SubagentTurn {
	c.mu.Lock()
	turns := append([]SubagentTurn(nil), c.turns[subagentID]...)
	c.mu.Unlock()
	for i := len(turns) - 1; i >= 0; i-- {
		turn := turns[i]
		if turn.Answer != nil && *turn.Answer != "" {
			return &turn
		}
	}
	return nil
}

// appendTurn 在轮次终态时归档一条轮次记录并写输出文件。
// Python: SubagentControl._append_turn (control.py:890)
func (c *SubagentControl) appendTurn(
	subagentID string,
	metadata SubagentMetadata,
	instance *SubagentInstance,
	status SubagentStatus,
) {
	taskID := ""
	if instance != nil {
		taskID = instance.LastTaskID()
	}
	if taskID == "" && metadata.CurrentTaskID != nil {
		taskID = *metadata.CurrentTaskID
	}

	c.mu.Lock()
	existing := c.turns[subagentID]
	if taskID != "" {
		for _, turn := range existing {
			if turn.TaskID == taskID {
				c.mu.Unlock()
				return
			}
		}
	}
	c.mu.Unlock()

	var answer *string
	if status.Kind == SubagentStatusCompleted && instance != nil {
		output := instance.LastOutput()
		answer = &output
	}

	var outputFile *string
	if answer != nil && *answer != "" && taskID != "" {
		workspaceRoot := ResolveParentWorkspaceRoot(c.parentAgent)
		path, err := WriteTurnOutput(workspaceRoot, subagentID, taskID, *answer)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Str("subagent_id", subagentID).
				Str("task_id", taskID).
				Msg("Failed to write subagent turn output")
		} else {
			outputFile = &path
		}
	}

	c.mu.Lock()
	seq := c.turnSeq[subagentID] + 1
	c.turnSeq[subagentID] = seq
	turn := SubagentTurn{
		SubagentID:   subagentID,
		TaskID:       taskID,
		Seq:          seq,
		Prompt:       metadata.TaskDescription,
		Answer:       answer,
		ClosedReason: ResolveTurnOutcome(status),
		CreatedAtMs:  nowMsFloat(),
		OutputFile:   outputFile,
	}
	c.turns[subagentID] = append(c.turns[subagentID], turn)
	c.mu.Unlock()
}

// trimClosedRecords 裁剪超过 max_subagents*2 的最旧关闭记录。
// Python: SubagentControl._trim_closed_records (control.py:943)
func (c *SubagentControl) trimClosedRecords() {
	c.mu.Lock()
	defer c.mu.Unlock()
	limit := c.config.MaxSubagents * 2
	if limit < 1 {
		limit = 1
	}
	if len(c.closedRecords) <= limit {
		return
	}
	excess := len(c.closedRecords) - limit
	type entry struct {
		sid string
		key float64
	}
	entries := make([]entry, 0, len(c.closedOrder))
	for _, sid := range c.closedOrder {
		record, ok := c.closedRecords[sid]
		if !ok {
			continue
		}
		key := record.UpdatedAtMs
		if record.ClosedAtMs != nil && *record.ClosedAtMs != 0 {
			key = *record.ClosedAtMs
		}
		entries = append(entries, entry{sid: sid, key: key})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	for i := 0; i < excess && i < len(entries); i++ {
		c.deleteClosedRecordLocked(entries[i].sid)
	}
}

// resolveSpawnPresentation 合并 spawn 参数与子代理配置解析展示名/角色。
// Python: SubagentControl._resolve_spawn_presentation (control.py:997)
func (c *SubagentControl) resolveSpawnPresentation(
	subagentType string,
	displayName *string,
	role *string,
) (string, string) {
	spec := c.lookupSubagentConfig(subagentType)
	var agentCard any
	resolvedDisplay := derefString(displayName)
	resolvedRole := derefString(role)
	if spec != nil {
		agentCard = attrValue(spec, "agent_card")
		if resolvedDisplay == "" {
			resolvedDisplay = attrString(spec, "display_name")
		}
		if resolvedRole == "" {
			resolvedRole = attrString(spec, "role")
		}
	}
	var displayPtr, rolePtr *string
	if resolvedDisplay != "" {
		displayPtr = &resolvedDisplay
	}
	if resolvedRole != "" {
		rolePtr = &resolvedRole
	}
	return ResolvePresentation(subagentType, displayPtr, rolePtr, agentCard)
}

// lookupSubagentConfig 在父代理配置中按类型/名称查找子代理规格。
// Python: SubagentControl._lookup_subagent_config (control.py:1014)
func (c *SubagentControl) lookupSubagentConfig(subagentType string) any {
	deepConfig := attrValue(c.parentAgent, "deep_config")
	subagents := attrValue(deepConfig, "subagents")
	for _, spec := range anySlice(subagents) {
		card := attrValue(spec, "agent_card")
		if isNilLike(card) {
			continue
		}
		if cardStringField(card, "id") == subagentType || cardStringField(card, "name") == subagentType {
			return spec
		}
	}
	return nil
}

// finalizeResumeIdle 把静默恢复的实例规范化为 idle（completed）状态。
// Python: SubagentControl._finalize_resume_idle (control.py:1045)
func (c *SubagentControl) finalizeResumeIdle(
	ctx context.Context,
	subagentID string,
	instance *SubagentInstance,
) SubagentStatus {
	status := instance.AgentStatus()
	if instance.HasActiveTurn() {
		return status
	}
	if status.Kind != SubagentStatusPendingInit && status.Kind != SubagentStatusRunning {
		return status
	}
	idleStatus := CompletedStatus(nil)
	instance.Status.Set(idleStatus)
	metadata := c.registry.FindMetadata(subagentID)
	if metadata != nil {
		touchMetadataTimestamps(metadata, idleStatus)
		updated := *metadata
		c.registry.UpdateMetadata(subagentID, func(m *SubagentMetadata) { *m = updated })
	}
	c.EmitStatusUpdate(ctx, subagentID, nil)
	c.Flush()
	return idleStatus
}

// handleInstanceStatusChanged 响应实例状态变更（实例状态回调）。
// Python: SubagentControl._handle_instance_status_changed (control.py:1073)
func (c *SubagentControl) handleInstanceStatusChanged(
	ctx context.Context,
	subagentID string,
	status SubagentStatus,
) error {
	if status.Kind == SubagentStatusPendingInit || status.Kind == SubagentStatusRunning {
		c.emitRunningForTurn(ctx, subagentID, "")
		return nil
	}
	if !IsTurnFinished(status) {
		return nil
	}
	metadata := c.registry.FindMetadata(subagentID)
	instance := c.manager.Find(subagentID)
	if metadata != nil {
		touchMetadataTimestamps(metadata, status)
		updated := *metadata
		c.registry.UpdateMetadata(subagentID, func(m *SubagentMetadata) { *m = updated })
		c.appendTurn(subagentID, updated, instance, status)
	}
	c.EmitStatusUpdate(ctx, subagentID, nil)
	c.Flush()
	return nil
}

// ingestPersistedRecord 把一条持久化记录合并入已关闭视图。
// Python: SubagentControl._ingest_persisted_record (control.py:504)
func (c *SubagentControl) ingestPersistedRecord(sid string, raw map[string]any) {
	if c.manager.Find(sid) != nil {
		return
	}
	record := SubagentRecordFromDict(raw)
	if record.ClosedAtMs == nil {
		fallbackMs := record.UpdatedAtMs
		if fallbackMs == 0 {
			fallbackMs = record.CreatedAtMs
		}
		updatedAt := record.UpdatedAtMs
		if updatedAt == 0 {
			updatedAt = fallbackMs
		}
		closedReason := "parent_ended"
		record = SubagentRecord{
			SubagentID:      record.SubagentID,
			SubagentType:    record.SubagentType,
			DisplayName:     record.DisplayName,
			Role:            record.Role,
			TaskDescription: record.TaskDescription,
			CreatedAtMs:     record.CreatedAtMs,
			UpdatedAtMs:     updatedAt,
			ClosedAtMs:      &fallbackMs,
			ClosedReason:    &closedReason,
		}
	}
	c.mu.Lock()
	c.setClosedRecordLocked(sid, record)
	c.mu.Unlock()
}

// mergePersistedRecordBucket 合并父会话桶中的持久化记录（按版本幂等）。
// Python: SubagentControl._merge_persisted_record_bucket (control.py:529)
func (c *SubagentControl) mergePersistedRecordBucket(bucket map[string]any) {
	c.mu.Lock()
	session := c.parentSession
	c.mu.Unlock()
	if isNilLike(session) {
		return
	}
	revision := asInt(bucket["revision"])
	c.mu.Lock()
	if c.mergedRecordsValid && c.mergedRecordsRevision == revision {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	recordsVal := bucket["records"]
	records, ok := recordsVal.(map[string]any)
	if !ok {
		if recordsVal != nil {
			return
		}
		records = map[string]any{}
	}
	for sid, raw := range records {
		if rawMap, ok := raw.(map[string]any); ok {
			c.ingestPersistedRecord(sid, rawMap)
		}
	}
	c.mu.Lock()
	c.mergedRecordsValid = true
	c.mergedRecordsRevision = revision
	c.mu.Unlock()
}
