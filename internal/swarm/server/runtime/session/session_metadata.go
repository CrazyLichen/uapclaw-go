package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionMetadataUpdate 会话元数据增量更新参数。
// Python: jiuwenswarm/server/runtime/session/session_metadata.py update_session_metadata()
type SessionMetadataUpdate struct {
	// SessionID 会话标识（必填）
	SessionID string
	// ChannelID 渠道标识
	ChannelID *string
	// UserID 用户标识
	UserID *string
	// Title 标题（nil=不修改，非空=设置，空串=忽略防御意外覆盖）
	Title *string
	// ClearTitle 显式清除标题
	ClearTitle bool
	// IncrementMessageCount 递增消息计数
	IncrementMessageCount bool
	// SetMessageCount 直接设置消息计数
	SetMessageCount *int
	// UserContent 用户消息内容，用于自动生成标题
	UserContent *string
	// ChannelMetadata 渠道元数据（首次补充写入，不覆盖）
	ChannelMetadata map[string]any
	// Mode 模式
	Mode *string
	// TeamName 团队名称
	TeamName *string
	// AgentGroupName AgentGroup 会话绑定名；nil=不修改，空串=写入空值。
	// Python: update_session_metadata(agent_group_name=...)
	AgentGroupName *string
	// TouchLastMessageAt 是否刷新 last_message_at；nil 视为 true（保持默认语义）。
	// Python: update_session_metadata(touch_last_message_at=False)
	TouchLastMessageAt *bool
	// SessionEquipment 会话装备快照（agent_template_name/plugin_names/mcp）。
	// Python: update_session_metadata(session_equipment=...)；nil=不修改。
	SessionEquipment map[string]any
}

// MetadataWriteOptions 会话元数据写入的并发字段保留策略。
// Python: session_metadata.py _MetadataWriteOptions。
// 写边界（WriteSessionMetadata）在落盘前重读磁盘当前值：未被写方"拥有"的
// 受保护字段一律保留磁盘最新值，防止入队较早的陈旧快照把并发更新的字段
// 回滚到读取时刻的旧值（如响应轮次快照回滚用户刚切换的 model_selection）。
type MetadataWriteOptions struct {
	// MergeFields 部分字段写回集合：非空时仅将这些字段合并到磁盘当前值，
	// 其余字段以磁盘为准（Python merge_fields）。会话文件不存在时仍写完整 meta。
	MergeFields []string
	// PreservePinFields 保留磁盘 pinned/pin_order（写方不拥有置顶字段时置 true）
	PreservePinFields bool
	// PreserveEquipment 整份回写未携带 session_equipment 时保留磁盘装备
	PreserveEquipment bool
	// OwnsMoaEnabled 本次写入拥有 moa_enabled（否则保留磁盘值）
	OwnsMoaEnabled bool
	// ReplaceHarnessCheckpoint 允许覆盖磁盘 session_harness_checkpoint
	ReplaceHarnessCheckpoint bool
	// RebindGenAtEnqueue 入队时的 project 重绑版本号（nil=不参与陈旧检查）。
	// worker 处理时若小于当前版本，说明该快照早于一次 rebind，需从磁盘保留
	// project_id/project_dir/work_mode/channel_metadata。
	// Python: _MetadataWriteOptions.rebind_gen_at_enqueue
	RebindGenAtEnqueue *int
}

// metadataWriteItem 异步写入队列条目
type metadataWriteItem struct {
	// sessionID 会话标识
	sessionID string
	// metadata 元数据映射
	metadata map[string]any
	// options 写边界并发字段保留策略
	options MetadataWriteOptions
	// flushDone 刷盘确认通道（非 nil 时，worker 处理完此条目后发送信号）
	flushDone chan struct{}
	// processed worker 处理完此条目（无论是否写盘）后关闭，供重置流程等待旧 worker 退出
	processed chan struct{}
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// metadataFileName 元数据文件名
	metadataFileName = "metadata.json"
	// deliveryContextKind 推送类型，对齐 Python _DELIVERY_KIND_SERVER_PUSH
	deliveryContextKind = "server_push"
	// metadataQueueSize 异步写入队列大小，对齐 Python _METADATA_QUEUE maxsize=5000
	metadataQueueSize = 5000
	// resetDrainTimeout 重置 worker 前等待已入队条目处理完的上限
	resetDrainTimeout = time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// deliveryContextCache 内存缓存，解决异步写入时读取到陈旧数据的竞态
	// Python: _METADATA_CACHE
	deliveryContextCache = make(map[string]map[string]any)
	// deliveryContextMu 保护缓存的读写锁
	// Python: _CACHE_LOCK
	deliveryContextMu sync.RWMutex
	// metadataFileMu 元数据文件读写锁：写端边界内"重读磁盘→合并→写回"必须
	// 原子完成（Lock），读端持读锁（RLock，对齐 Python _FILE_LOCK=RLock 的
	// 读持锁语义 session_metadata.py:578）——防止读者撞上写方截断窗口读到
	// 半截 JSON。进程内串行；跨进程/散点读路径由落盘原子写（tmp+rename）兜底。
	metadataFileMu sync.RWMutex
	// metadataQueue 异步写入队列，对齐 Python _METADATA_QUEUE
	metadataQueue chan *metadataWriteItem
	// metadataQueueOnce 确保 worker 只启动一次
	metadataQueueOnce sync.Once
	// metadataWorkerMu 保护队列指针与 Once 的读写；
	// worker goroutine 也持锁读取队列指针，重置（ResetMetadataWorker）不会与它竞争
	metadataWorkerMu sync.RWMutex
	// sessionRebindGenMu 保护 sessionRebindGen
	sessionRebindGenMu sync.Mutex
	// sessionRebindGen 会话级 project 重绑版本号。
	// 每次 rebind_session_project 自增；异步写入入队时捕获当前值，
	// worker 处理时若发现入队值 < 当前值，则从磁盘保留 rebind 写入的 project 字段。
	// Python: _SESSION_REBIND_GEN
	sessionRebindGen = make(map[string]int)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SetSessionDeliveryContext 刷新 session 级 delivery context，
// 供异步 server_push 恢复路由上下文。
// Python: set_session_delivery_context()
func SetSessionDeliveryContext(
	sessionID string,
	channelID *string,
	sourceRequestID *string,
	routeMetadata map[string]any,
	deliveryKind ...string,
) map[string]any {
	meta := ReadSessionMetadataWithCache(sessionID)
	currentContextRaw := meta["delivery_context"]
	currentContext := map[string]any{}
	if raw, ok := currentContextRaw.(map[string]any); ok {
		currentContext = DeepCopyMap(raw)
	}

	// 归一化 channel_id
	normalizedChannelID := ""
	if channelID != nil && strings.TrimSpace(*channelID) != "" {
		normalizedChannelID = strings.TrimSpace(*channelID)
	} else if cid, ok := currentContext["channel_id"].(string); ok && strings.TrimSpace(cid) != "" {
		normalizedChannelID = strings.TrimSpace(cid)
	} else if cid, ok := meta["channel_id"].(string); ok && strings.TrimSpace(cid) != "" {
		normalizedChannelID = strings.TrimSpace(cid)
	}

	// 归一化 source_request_id
	normalizedRequestID := ""
	if sourceRequestID != nil && strings.TrimSpace(*sourceRequestID) != "" {
		normalizedRequestID = strings.TrimSpace(*sourceRequestID)
	} else if rid, ok := currentContext["source_request_id"].(string); ok {
		normalizedRequestID = strings.TrimSpace(rid)
	}

	// 归一化 route_metadata
	previousRouteMetadata, _ := currentContext["route_metadata"].(map[string]any)
	var normalizedRouteMetadata map[string]any
	if len(routeMetadata) > 0 {
		normalizedRouteMetadata = DeepCopyMap(routeMetadata)
	} else if previousRouteMetadata != nil {
		normalizedRouteMetadata = DeepCopyMap(previousRouteMetadata)
	}

	// Python: channel_metadata 仅在首次为空时补充写入（不覆盖）
	channelMetadata, _ := routeMetadata["channel_metadata"].(map[string]any)
	if channelMetadata != nil && meta["channel_metadata"] == nil {
		meta["channel_metadata"] = DeepCopyMap(channelMetadata)
	}

	if len(meta) == 0 {
		meta = map[string]any{
			"session_id":      sessionID,
			"channel_id":      normalizedChannelID,
			"user_id":         "",
			"created_at":      CurrentTimestamp(),
			"last_message_at": CurrentTimestamp(),
			"title":           "",
			"message_count":   0,
			"mode":            "unknown",
			"team_name":       "",
			"round_id":        0,
		}
	} else {
		if normalizedChannelID != "" {
			meta["channel_id"] = normalizedChannelID
		}
		meta["last_message_at"] = CurrentTimestamp()
	}

	// 确定 delivery_kind
	kind := deliveryContextKind
	if len(deliveryKind) > 0 && strings.TrimSpace(deliveryKind[0]) != "" {
		kind = strings.TrimSpace(deliveryKind[0])
	}

	deliveryContext := map[string]any{
		"delivery_kind":     kind,
		"session_id":        sessionID,
		"channel_id":        normalizedChannelID,
		"source_request_id": normalizedRequestID,
		"updated_at":        CurrentTimestamp(),
	}
	if normalizedRouteMetadata != nil {
		deliveryContext["route_metadata"] = normalizedRouteMetadata
	}

	meta["delivery_context"] = deliveryContext

	// 更新缓存并写入文件
	deliveryContextMu.Lock()
	deliveryContextCache[sessionID] = DeepCopyMap(meta)
	deliveryContextMu.Unlock()

	// Python: _enqueue_write(metadata) — 异步写入队列（写方不拥有置顶字段，
	// 保留磁盘最新置顶状态，对齐 Python preserve_pin_fields=True）
	EnqueueMetadataWrite(sessionID, meta, MetadataWriteOptions{PreservePinFields: true})

	return DeepCopyMap(deliveryContext)
}

// GetSessionDeliveryContext 读取 session 级 delivery context。
// Python: get_session_delivery_context()
func GetSessionDeliveryContext(sessionID string) map[string]any {
	// 优先从内存缓存读取
	deliveryContextMu.RLock()
	if cached, ok := deliveryContextCache[sessionID]; ok {
		deliveryContextMu.RUnlock()
		if dc, ok := cached["delivery_context"].(map[string]any); ok {
			return DeepCopyMap(dc)
		}
		return nil
	}
	deliveryContextMu.RUnlock()

	// 从 metadata.json 读取
	meta := ReadSessionMetadata(GetSessionsDir(), sessionID)
	context, ok := meta["delivery_context"]
	if !ok {
		return nil
	}
	dc, ok := context.(map[string]any)
	if !ok {
		return nil
	}
	return DeepCopyMap(dc)
}

// BuildServerPushMessage 基于 session delivery context 构造 server_push 消息。
// Python: build_server_push_message()
// 被 evolution_helpers 和其他推送场景调用。
func BuildServerPushMessage(
	sessionID, requestID string,
	payload map[string]any,
	fallbackChannelID ...string,
) map[string]any {
	deliveryCtx := GetSessionDeliveryContext(sessionID)
	channelID := "default"
	if deliveryCtx != nil {
		if cid, ok := deliveryCtx["channel_id"].(string); ok && strings.TrimSpace(cid) != "" {
			channelID = strings.TrimSpace(cid)
		}
	}
	if len(fallbackChannelID) > 0 && fallbackChannelID[0] != "" && (channelID == "default" || channelID == "") {
		channelID = fallbackChannelID[0]
	}

	message := map[string]any{
		"request_id": requestID,
		"channel_id": channelID,
		"session_id": sessionID,
		"payload":    payload,
	}
	if deliveryCtx != nil {
		if rm, ok := deliveryCtx["route_metadata"].(map[string]any); ok && len(rm) > 0 {
			message["metadata"] = DeepCopyMap(rm)
		}
	}
	return message
}

// GetSessionsDir 返回全局会话目录路径。
func GetSessionsDir() string {
	return workspace.AgentSessionsDir()
}

// InitSessionMetadata 初始化会话元数据（同步写，确保创建后立即可读）。
// Python: init_session_metadata(session_id, channel_id, user_id, title, mode, team_name)
func InitSessionMetadata(sessionID, channelID, userID, title, mode, teamName string) {
	metadata := map[string]any{
		"session_id":      sessionID,
		"channel_id":      channelID,
		"user_id":         userID,
		"created_at":      CurrentTimestamp(),
		"last_message_at": CurrentTimestamp(),
		"title":           title,
		"message_count":   0,
		"mode":            mode,
		"team_name":       teamName,
		"round_id":        0,
	}
	_ = WriteSessionMetadata(GetSessionsDir(), sessionID, metadata)
}

// GetSessionMetadata 获取会话元数据（优先缓存）。
// Python: get_session_metadata(session_id)
func GetSessionMetadata(sessionID string) map[string]any {
	return ReadSessionMetadataWithCache(sessionID)
}

// UpdateSessionMetadata 更新会话元数据（异步写入，不阻塞调用方）。
// Python: update_session_metadata()
// title 语义（保持历史防御契约）：
//   - title=nil  → 不修改（默认）
//   - title="x"  → 设置为 "x"
//   - title=""   → 忽略（防御意外空值覆盖已有标题）
//   - 若需显式清除标题，请设置 ClearTitle=true
func UpdateSessionMetadata(update SessionMetadataUpdate) {
	metadata := ReadSessionMetadataWithCache(update.SessionID)

	if metadata == nil {
		// 元数据不存在，创建新的（外部渠道隐式创建 session 的兜底）
		// 自动生成标题：当 title 为空且提供了用户消息内容时，对齐 Python _auto_title
		autoTitle := ""
		userContentStr := DerefStr(update.UserContent, "")
		if update.Title == nil && userContentStr != "" {
			autoTitle = AutoTitle(userContentStr)
		}
		metadata = map[string]any{
			"session_id":       update.SessionID,
			"channel_id":       DerefStr(update.ChannelID, ""),
			"user_id":          DerefStr(update.UserID, ""),
			"created_at":       CurrentTimestamp(),
			"last_message_at":  CurrentTimestamp(),
			"title":            DerefStr(update.Title, autoTitle),
			"message_count":    0,
			"mode":             DerefStr(update.Mode, "unknown"),
			"team_name":        DerefStr(update.TeamName, ""),
			"agent_group_name": DerefStr(update.AgentGroupName, ""),
			"round_id":         0,
		}
		if update.IncrementMessageCount {
			metadata["message_count"] = 1
		}
		if update.ChannelMetadata != nil {
			metadata["channel_metadata"] = update.ChannelMetadata
		}
		if update.SessionEquipment != nil {
			metadata["session_equipment"] = update.SessionEquipment
		}
	} else {
		// 更新现有元数据
		if update.ChannelID != nil {
			metadata["channel_id"] = *update.ChannelID
		}
		if update.UserID != nil {
			metadata["user_id"] = *update.UserID
		}
		if update.Mode != nil {
			metadata["mode"] = *update.Mode
		}
		if update.TeamName != nil {
			metadata["team_name"] = *update.TeamName
		}
		// AgentGroup 会话绑定名（对齐 Python update_session_metadata：
		// agent_group_name is not None 即写入，不区分空串）。
		if update.AgentGroupName != nil {
			metadata["agent_group_name"] = *update.AgentGroupName
		}
		// 显式清除优先级高于 title 入参
		if update.ClearTitle {
			metadata["title"] = ""
		} else if update.Title != nil && *update.Title != "" {
			metadata["title"] = *update.Title
		}
		if update.IncrementMessageCount {
			count := 0
			if v, ok := metadata["message_count"]; ok {
				switch n := v.(type) {
				case int:
					count = n
				case float64:
					count = int(n)
				}
			}
			metadata["message_count"] = count + 1
		}
		if update.SetMessageCount != nil {
			metadata["message_count"] = *update.SetMessageCount
		}

		// 自动生成标题：当 title 为空且提供了用户消息内容时，对齐 Python _auto_title
		currentTitle, _ := metadata["title"].(string)
		if currentTitle == "" && update.UserContent != nil && *update.UserContent != "" {
			metadata["title"] = AutoTitle(*update.UserContent)
		}

		// session_equipment 会话装备快照直写（对齐 Python session_equipment= 入参）
		if update.SessionEquipment != nil {
			metadata["session_equipment"] = update.SessionEquipment
		}

		// channel_metadata 仅在首次为空时补充写入（不覆盖）
		if update.ChannelMetadata != nil {
			if _, ok := metadata["channel_metadata"]; !ok {
				metadata["channel_metadata"] = update.ChannelMetadata
			}
		}

		// 总是更新最后消息时间（可由 touch_last_message_at=False 关闭，对齐
		// Python update_session_metadata 的非消息操作复用语义）
		if update.TouchLastMessageAt == nil || *update.TouchLastMessageAt {
			metadata["last_message_at"] = CurrentTimestamp()
		}
	}

	// Python: :1396 —— 更新方不拥有置顶字段；装备字段仅在本次显式提供时拥有
	EnqueueMetadataWrite(update.SessionID, metadata, MetadataWriteOptions{
		PreservePinFields: true,
		PreserveEquipment: update.SessionEquipment == nil,
	})
}

// IncrementSessionRoundCount 递增并持久化 session 的 round_id，返回递增后的值。
// Python: increment_session_round_count()
func IncrementSessionRoundCount(sessionID string) (int, error) {
	return IncrementSessionRoundCountWithDir(GetSessionsDir(), sessionID)
}

// RebindSessionProject 强制重绑 session 的 project_id / project_dir / work_mode。
// 打破 sync_session_request_metadata / update_session_metadata 的"首次锁定不可改"
// 约束，专供 TUI /workspace set 切换工作目录时同步迁移当前会话的 project 归属。
// 语义：
//   - 三字段全部覆盖式写入；
//   - pinned/pin_order 通过 PreservePinFields 保留；
//   - last_message_at 不刷新（重绑不是消息）；
//   - 同步写盘并在写前自增 rebind 版本号，使已入队的陈旧异步快照失效。
//
// 返回会话是否存在（metadata 缺失返回 false）。
// Python: session_metadata.py:1949-2019 rebind_session_project。
func RebindSessionProject(sessionID, projectID, projectDir, workMode string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	sessionsDir := GetSessionsDir()
	metadata := ReadSessionMetadata(sessionsDir, sessionID)
	if len(metadata) == 0 {
		return false
	}
	cleanDir := strings.TrimSpace(projectDir)
	metadata["project_id"] = strings.TrimSpace(projectID)
	metadata["project_dir"] = cleanDir
	metadata["work_mode"] = NormalizeWorkMode(workMode, "")
	// 同步 channel_metadata.project_dir / cwd：/resume 的 current-dir 过滤
	// 优先读 channel_metadata，只改顶层 project_dir 会导致会话仍被归到旧目录。
	if cleanDir != "" {
		chMeta, ok := metadata["channel_metadata"].(map[string]any)
		if !ok {
			chMeta = map[string]any{}
		}
		chMeta["project_dir"] = cleanDir
		chMeta["cwd"] = cleanDir
		// Python: try: resolve_git_branch(clean_dir) except: debug（Go 侧
		// ResolveGitBranch 自身不返回 error，异常路径已内部回退 "HEAD"）
		chMeta["git_branch"] = utils.ResolveGitBranch(cleanDir)
		metadata["channel_metadata"] = chMeta
	}
	// 自增 rebind 版本号，使此前已入队但尚未处理的陈旧异步快照失效；
	// 必须在写入之前 bump，否则写入窗口内被 worker 处理的陈旧快照无法识别。
	bumpSessionRebindGen(sessionID)
	// Python: _enqueue_write(sync_write=True, preserve_pin_fields=True,
	//   merge_fields=frozenset({"project_id","project_dir","work_mode","channel_metadata"}))
	EnqueueMetadataWrite(sessionID, metadata, MetadataWriteOptions{
		PreservePinFields: true,
		MergeFields:       []string{"project_id", "project_dir", "work_mode", "channel_metadata"},
	})
	// sync_write=True 语义：返回前必须落盘
	FlushMetadataQueue(10)
	return true
}

// PatchSessionMetadata 仅更新指定字段（merge_fields），返回写盘后的完整 metadata。
// Python: session_metadata.py:132-141 patch_session_metadata。
// 会话不存在时返回 FileNotFound 语义错误 "session not found: <id>"。
func PatchSessionMetadata(sessionID string, fields map[string]any) (map[string]any, error) {
	sessionsDir := GetSessionsDir()
	metadata := ReadSessionMetadata(sessionsDir, sessionID)
	if len(metadata) == 0 {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	for k, v := range utils.DeepCopyMap(fields) {
		metadata[k] = v
	}
	mergeFields := make([]string, 0, len(fields))
	for k := range fields {
		mergeFields = append(mergeFields, k)
	}
	if err := WriteSessionMetadata(sessionsDir, sessionID, metadata, MetadataWriteOptions{
		MergeFields: mergeFields,
	}); err != nil {
		return nil, err
	}
	written := ReadSessionMetadata(sessionsDir, sessionID)
	if written == nil {
		written = metadata
	}
	// Python: _refresh_written_cache —— 写盘后刷新内存缓存
	deliveryContextMu.Lock()
	deliveryContextCache[sessionID] = DeepCopyMap(written)
	deliveryContextMu.Unlock()
	return written, nil
}

// RemoveSessionMetadataCache 清除指定会话的内存缓存。
// Python: remove_session_metadata_cache(session_id)
func RemoveSessionMetadataCache(sessionID string) {
	deliveryContextMu.Lock()
	delete(deliveryContextCache, sessionID)
	deliveryContextMu.Unlock()
	sessionRebindGenMu.Lock()
	delete(sessionRebindGen, sessionID)
	sessionRebindGenMu.Unlock()
}

// ClearAllSessionMetadataCache 清除所有会话的内存缓存（供测试使用）。
func ClearAllSessionMetadataCache() {
	deliveryContextMu.Lock()
	deliveryContextCache = make(map[string]map[string]any)
	deliveryContextMu.Unlock()
}

// ResetMetadataWorker 关闭并重置 metadata worker（供测试使用）。
//
// 重置前先把已入队的条目处理完（不足 1 秒），避免它们被丢掉——用例之间
// 共享包级 worker 时，上一个用例的写入若被丢弃，下一个用例可能读到旧目录。
// 随后关闭队列并等旧 worker 真正退出，保证同一时刻只有一个 worker 消费。
// 重置后下一次 metadata 写入会重新启动 worker。
func ResetMetadataWorker() {
	metadataWorkerMu.Lock()
	queue := metadataQueue
	// 先清指针，防止重置期间又有新条目入队后又随旧队列一起被关闭
	metadataQueue = nil
	metadataQueueOnce = sync.Once{}
	metadataWorkerMu.Unlock()
	if queue == nil {
		return
	}

	// 排空已入队条目：哨兵排在队尾，处理到它就说明前面的都写完了
	drained := make(chan struct{}, 1)
	select {
	case queue <- &metadataWriteItem{flushDone: drained, processed: make(chan struct{})}:
		timer := time.NewTimer(resetDrainTimeout)
		select {
		case <-drained:
		case <-timer.C:
		}
		timer.Stop()
	default:
		// 队列已满（极端情况）：直接关，不排空
	}

	// 关闭队列，worker 处理完剩余条目后退出 range 循环
	close(queue)
}

// FlushMetadataQueue 等待 metadata 异步写入队列刷盘。
// timeoutSeconds 为等待上限；返回是否在超时前全部写完。
// Python: session_metadata.py:945 flush_pending_writes(timeout: float = 10) -> bool
func FlushMetadataQueue(timeoutSeconds float64) bool {
	// 取队列快照：重置（测试用）可能把队列指针置空，不能直接用全局变量发送
	queue := metadataWorkerQueue()
	// 发送哨兵项，worker 处理后会向 flushDone 发送确认。
	// 容量 1：worker 用非阻塞投递确认，无缓冲时若确认先于等待方进入 select 就会丢
	flushDone := make(chan struct{}, 1)
	queue <- &metadataWriteItem{flushDone: flushDone, processed: make(chan struct{})}
	// 等待 worker 确认，确保所有之前的写入已完成
	timer := time.NewTimer(time.Duration(timeoutSeconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-flushDone:
		return true
	case <-timer.C:
		logger.Warn(logComponent).Float64("timeout_seconds", timeoutSeconds).
			Msg("FlushMetadataQueue timed out")
		return false
	}
}

// ReadSessionMetadata 读取会话元数据文件。
// 不产生副作用：session 目录不存在时返回 nil 而非创建目录，
// Python: _read_metadata 的"读路径不应产生副作用"原则。
func ReadSessionMetadata(sessionsDir, sessionID string) map[string]any {
	// Python: _read_metadata 持 _FILE_LOCK 读（session_metadata.py:578-579）
	metadataFileMu.RLock()
	defer metadataFileMu.RUnlock()
	return readSessionMetadataNoLock(sessionsDir, sessionID)
}

// readSessionMetadataNoLock 无锁读内核：仅供已持 metadataFileMu 写锁的写边界
// （WriteSessionMetadata）复用，避免 Lock 内再 RLock 自锁。
func readSessionMetadataNoLock(sessionsDir, sessionID string) map[string]any {
	metaPath := filepath.Join(sessionsDir, sessionID, metadataFileName)
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil
	}
	var meta map[string]any
	if err := json.Unmarshal(data, &meta); err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("failed to read metadata.json")
		return nil
	}
	return meta
}

// ReadSessionMetadataFileRaw 持读锁读 metadata.json 原始字节。
// Python: _read_metadata 的持锁 read_text 同位；供 session 包外的散点读方
// （model_catalog / model_migration 的会话扫描）复用，保证这些读点同样
// 不撞写方截断窗口。
func ReadSessionMetadataFileRaw(sessionsDir, sessionID string) ([]byte, error) {
	metadataFileMu.RLock()
	defer metadataFileMu.RUnlock()
	metaPath := filepath.Join(sessionsDir, sessionID, metadataFileName)
	return readTextRideOutSharing(metaPath)
}

// ReadSessionMetadataFileRawFrom 持读锁按完整路径读 metadata.json 原始字节。
// 供读方已自行解析出路径（含 symlink 归一/逃逸校验）的散点读方
// （model_selection_store）复用，锁语义与 ReadSessionMetadataFileRaw 一致。
// Python: model_selection_store.py:31-40 _read_text_ride_out_sharing 的
// permission 重试语义在此保留（退避 min(0.001*attempt, 0.01) 秒）。
func ReadSessionMetadataFileRawFrom(path string) ([]byte, error) {
	metadataFileMu.RLock()
	defer metadataFileMu.RUnlock()
	return readTextRideOutSharing(path)
}

// sharingRetryAttempts permission 错误重试上限。
// Python: model_selection_store.py:31 _read_text_ride_out_sharing。
const sharingRetryAttempts = 5

// readTextRideOutSharing 读文件并在 permission 错误上重试。
// Python: model_selection_store.py:31-40 _read_text_ride_out_sharing。
// 退避 min(0.001*attempt, 0.01) 秒，与 Python 逐字一致。
func readTextRideOutSharing(path string) ([]byte, error) {
	attempt := 0
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			return data, nil
		}
		// Python: except PermissionError（Errno 13）
		if !os.IsPermission(err) {
			return nil, err
		}
		attempt++
		if attempt >= sharingRetryAttempts {
			return nil, err
		}
		sleep := time.Duration(float64(attempt)) * time.Millisecond
		if sleep > 10*time.Millisecond {
			sleep = 10 * time.Millisecond
		}
		time.Sleep(sleep)
	}
}

// UpdateSessionModelSelection 只更新 model_selection 字段（合并式，其余字段不动）。
// Python: session_metadata.py:801-810 update_session_model_selection —— 经共享的
// 生命周期/原子写边界 _write_metadata_sync（merge_fields={"model_selection"}），
// 写后清除该会话的元数据缓存。selection 为 nil 表示清除选择。
// MergeFields 声明本写方唯一拥有 model_selection；其他受保护字段仍以磁盘为准。
func UpdateSessionModelSelection(sessionID string, selection map[string]any) error {
	sessionsDir := GetSessionsDir()
	current := ReadSessionMetadata(sessionsDir, sessionID)
	if current == nil {
		current = map[string]any{"session_id": sessionID}
	}
	current["model_selection"] = selection
	if err := WriteSessionMetadata(sessionsDir, sessionID, current, MetadataWriteOptions{
		MergeFields: []string{"model_selection"},
	}); err != nil {
		return err
	}
	RemoveSessionMetadataCache(sessionID)
	return nil
}

// WriteSessionMetadata 写入会话元数据文件。
// Python: _write_metadata_unfenced —— 写边界内重读磁盘当前值并应用并发字段
// 保留策略（model_selection/moa_enabled/置顶/装备/运行时绑定/检查点/身份字段），
// 防止陈旧快照整文件覆盖回滚并发更新；可通过 options 声明写方拥有的字段。
func WriteSessionMetadata(sessionsDir, sessionID string, meta map[string]any, options ...MetadataWriteOptions) error {
	opt := defaultMetadataWriteOptions()
	if len(options) > 0 {
		opt = options[0]
	}
	// Python: _write_metadata_unfenced —— 持 _FILE_LOCK 重读磁盘当前值；
	// Go 用 metadataFileMu 保证"重读→合并→写回"原子完成
	metadataFileMu.Lock()
	defer metadataFileMu.Unlock()
	toWrite := meta
	if current := readSessionMetadataNoLock(sessionsDir, sessionID); current != nil {
		toWrite = mergeProtectedMetadataFields(meta, current, opt, sessionID)
	}
	sessionDir := filepath.Join(sessionsDir, sessionID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return err
	}
	metaPath := filepath.Join(sessionDir, metadataFileName)
	data, err := json.MarshalIndent(toWrite, "", "  ")
	if err != nil {
		return err
	}
	// 原子写（tmp+rename）：os.WriteFile 先截断后写，不持 metadataFileMu 的
	// 读方（如 GetSessionModelSelection 的请求级模型解析）会读到半截 JSON——
	// 实测触发 "unexpected end of JSON input"，模型选择解析失败回退默认模型。
	// Python 读端持 _FILE_LOCK 且事件循环内同步读写不交错，无此窗口；
	// Go 读链分散且不持锁，落盘必须对读端原子可见。
	tmpPath := metaPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, metaPath)
}

// defaultMetadataWriteOptions 默认保留策略，对齐 Python _MetadataWriteOptions 缺省值：
// 装备字段保留（preserve_equipment=True），其余由显式 options 声明。
func defaultMetadataWriteOptions() MetadataWriteOptions {
	return MetadataWriteOptions{PreserveEquipment: true}
}

// mergeProtectedMetadataFields 在写边界合并磁盘当前值与待写快照。
// Python: _write_metadata_unfenced 的并发字段保留段，字段语义逐条对齐：
//   - merge_fields 非空 → 仅合并这些字段到磁盘当前值（其余以磁盘为准）
//   - 身份恢复：payload 缺 session_id 而磁盘有时，恢复磁盘字段防身份抹除
//   - session_runtime_binding 磁盘权威（首次绑定字段，写方不可覆盖）
//   - session_harness_checkpoint 磁盘权威（除非 ReplaceHarnessCheckpoint）
//   - model_selection / moa_enabled 磁盘权威（除非写方拥有）
//   - pinned/pin_order 磁盘权威（PreservePinFields 时）
//   - session_equipment 磁盘补齐（payload 未携带时）
func mergeProtectedMetadataFields(meta, current map[string]any, opt MetadataWriteOptions, sessionID string) map[string]any {
	toWrite := meta
	if len(opt.MergeFields) > 0 {
		// Python: to_write = current.copy(); 仅合并 merge_fields 中的字段
		merged := DeepCopyMap(current)
		for _, field := range opt.MergeFields {
			if value, ok := meta[field]; ok {
				merged[field] = value
			}
		}
		toWrite = merged
	} else if currentID, _ := current["session_id"].(string); currentID != "" {
		if payloadID, _ := meta["session_id"].(string); payloadID == "" {
			// Python: needs_identity_recovery —— payload 无身份字段时从磁盘恢复，
			// 防止空/残缺 payload 整文件覆盖抹除 session_id/title/created_at 等
			merged := DeepCopyMap(current)
			for key, value := range meta {
				merged[key] = value
			}
			logger.Warn(logComponent).
				Str("session_id", currentID).
				Msg("blocked overwrite of session identity, restored fields from disk")
			toWrite = merged
		}
	}
	// 后续合并要修改 toWrite，避免污染调用方传入的 map
	toWrite = DeepCopyMap(toWrite)

	// Python: session_runtime_binding 磁盘权威保留
	if binding, ok := current["session_runtime_binding"].(map[string]any); ok {
		toWrite["session_runtime_binding"] = DeepCopyMap(binding)
	}
	// Python: session_harness_checkpoint 磁盘权威保留（除非显式替换）
	if checkpoint, ok := current["session_harness_checkpoint"].(map[string]any); ok && !opt.ReplaceHarnessCheckpoint {
		toWrite["session_harness_checkpoint"] = DeepCopyMap(checkpoint)
	}
	// Python: owns_selection —— 陈旧快照不得回滚较新的选择（含显式清除）
	if !containsString(opt.MergeFields, "model_selection") {
		if value, ok := current["model_selection"]; ok {
			toWrite["model_selection"] = value
		} else {
			delete(toWrite, "model_selection")
		}
	}
	// Python: owns_moa —— moa_enabled 同理
	if !opt.OwnsMoaEnabled && !containsString(opt.MergeFields, "moa_enabled") {
		if value, ok := current["moa_enabled"]; ok {
			toWrite["moa_enabled"] = value
		} else {
			delete(toWrite, "moa_enabled")
		}
	}
	// Python: _merge_pin_fields —— 保留磁盘最新置顶状态
	if opt.PreservePinFields {
		if pinned, ok := current["pinned"]; ok {
			toWrite["pinned"] = pinned
		}
		if order, ok := current["pin_order"]; ok {
			toWrite["pin_order"] = order
		}
	}
	// Python: _merge_session_equipment —— 整份回写没带装备时保留磁盘专家
	if opt.PreserveEquipment {
		if _, ok := toWrite["session_equipment"]; !ok {
			if equipment, ok := current["session_equipment"].(map[string]any); ok {
				toWrite["session_equipment"] = DeepCopyMap(equipment)
			}
		}
	}
	// Python: 权威 rebind 版本检查 —— 持锁后重比 gen，判定入队快照是否已陈旧；
	// 若早于一次 rebind，则以磁盘当前值为准保留 project 字段，其余字段仍用快照值。
	if opt.RebindGenAtEnqueue != nil && *opt.RebindGenAtEnqueue < getSessionRebindGen(sessionID) {
		for _, field := range []string{"project_id", "project_dir", "work_mode", "channel_metadata"} {
			if value, ok := current[field]; ok {
				toWrite[field] = value
			}
		}
	}
	return toWrite
}

// containsString 判断列表是否含指定元素。
func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// ReadSessionMetadataWithCache 优先从内存缓存读取 metadata，否则从磁盘读取。
// Python: _read_metadata 的缓存优先策略。
func ReadSessionMetadataWithCache(sessionID string) map[string]any {
	deliveryContextMu.RLock()
	if cached, ok := deliveryContextCache[sessionID]; ok {
		deliveryContextMu.RUnlock()
		return lazyMigrateSessionMode(sessionID, DeepCopyMap(cached))
	}
	deliveryContextMu.RUnlock()

	return lazyMigrateSessionMode(sessionID, ReadSessionMetadata(GetSessionsDir(), sessionID))
}

// lazyMigrateSessionMode 会话 mode 惰性迁移（读路径兜底）。
// Python: session_metadata.py:380-398 —— 非 New Canonical 的 mode 静默映射到
// 新三段 canonical（agent.work.normal 等），映射后写盘避免读路径重复迁移；
// DEPRECATION_MAP 未命中的未识别值原样保留（Warning 防静默丢字段）。
// Python 在三处读取入口共用的 _apply_metadata_defaults_with_inference 内执行；
// Go 侧缓存/直读两路在此统一收口（22.9 诊断 host 读元数据时首次暴露缺口）。
func lazyMigrateSessionMode(sessionID string, metadata map[string]any) map[string]any {
	if metadata == nil {
		return nil
	}
	existingMode, _ := metadata["mode"].(string)
	if existingMode == "" || schema.IsNewCanonicalMode(existingMode) {
		return metadata
	}
	newMode := schema.DeprecateMode(existingMode)
	if newMode != existingMode {
		logger.Info(logComponent).
			Str("session_id", sessionID).
			Str("old", existingMode).
			Str("new", newMode).
			Msg("session_metadata 惰性迁移: mode 迁移")
		metadata["mode"] = newMode
	} else {
		logger.Warn(logComponent).
			Str("session_id", sessionID).
			Str("mode", existingMode).
			Msg("session_metadata mode 迁移未命中: 非 New Canonical 且未在 DEPRECATION_MAP，原样保留")
	}
	return metadata
}

// IncrementSessionRoundCountWithDir 递增并持久化 session 的 round_id，返回递增后的值（指定 sessionsDir）。
func IncrementSessionRoundCountWithDir(sessionsDir, sessionID string) (int, error) {
	meta := ReadSessionMetadataWithCache(sessionID)
	if meta == nil {
		meta = make(map[string]any)
	}
	currentRound := 0
	if v, ok := meta["round_id"]; ok {
		switch n := v.(type) {
		case int:
			currentRound = n
		case float64:
			currentRound = int(n)
		case json.Number:
			if i, err := n.Int64(); err == nil {
				currentRound = int(i)
			}
		}
	}
	newRound := currentRound + 1
	meta["round_id"] = newRound
	meta["last_message_at"] = CurrentTimestamp()

	// 更新缓存
	deliveryContextMu.Lock()
	deliveryContextCache[sessionID] = DeepCopyMap(meta)
	deliveryContextMu.Unlock()

	// Python: :1945 merge_fields={"round_id","last_message_at"}，preserve_pin_fields=True
	if err := WriteSessionMetadata(sessionsDir, sessionID, meta, MetadataWriteOptions{
		MergeFields:       []string{"round_id", "last_message_at"},
		PreservePinFields: true,
	}); err != nil {
		return 0, err
	}
	return newRound, nil
}

// EnqueueMetadataWrite 将写入操作放入异步队列，队列满时退化为同步写。
// Python: _enqueue_write() —— options 随队列项传递到 worker 的写边界。
func EnqueueMetadataWrite(sessionID string, metadata map[string]any, options ...MetadataWriteOptions) {
	opt := defaultMetadataWriteOptions()
	if len(options) > 0 {
		opt = options[0]
	}
	// Python: 入队前捕获 rebind 版本号，供 worker 判断快照是否早于一次重绑
	if opt.RebindGenAtEnqueue == nil {
		gen := getSessionRebindGen(sessionID)
		opt.RebindGenAtEnqueue = &gen
	}
	// 先更新缓存，确保后续读取能看到最新状态
	deliveryContextMu.Lock()
	deliveryContextCache[sessionID] = DeepCopyMap(metadata)
	deliveryContextMu.Unlock()

	queue := metadataWorkerQueue()
	item := &metadataWriteItem{sessionID: sessionID, metadata: metadata, options: opt, processed: make(chan struct{})}
	select {
	case queue <- item:
	default:
		// 队列满，退化为同步写入
		logger.Warn(logComponent).
			Str("session_id", sessionID).
			Msg("metadata write queue full, degrading to synchronous write")
		_ = WriteSessionMetadata(GetSessionsDir(), sessionID, metadata, opt)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getSessionRebindGen 读取会话当前的重绑版本号（无重绑时为 0）。
// Python: _get_rebind_gen
func getSessionRebindGen(sessionID string) int {
	sessionRebindGenMu.Lock()
	defer sessionRebindGenMu.Unlock()
	return sessionRebindGen[sessionID]
}

// bumpSessionRebindGen 自增会话的重绑版本号，使此前已入队的陈旧快照失效。
// Python: _bump_rebind_gen
func bumpSessionRebindGen(sessionID string) {
	sessionRebindGenMu.Lock()
	defer sessionRebindGenMu.Unlock()
	sessionRebindGen[sessionID]++
}

// metadataWorkerQueue 启动（如尚未启动）并返回当前写入队列。
func metadataWorkerQueue() chan *metadataWriteItem {
	ensureMetadataWorker()
	metadataWorkerMu.RLock()
	defer metadataWorkerMu.RUnlock()
	return metadataQueue
}

// ensureMetadataWorker 确保 metadata 异步写入 worker 已启动。
// Python: _ensure_worker_started()，懒启动后台 goroutine
func ensureMetadataWorker() {
	metadataWorkerMu.Lock()
	defer metadataWorkerMu.Unlock()
	metadataQueueOnce.Do(func() {
		metadataQueue = make(chan *metadataWriteItem, metadataQueueSize)
		// 队列以参数传入，worker 不再读全局变量，重置后不会与新队列混淆
		go metadataWriteWorker(metadataQueue)
	})
}

// metadataWriteWorker 异步写入 worker，消费队列并写入磁盘。
// Python: _worker() 后台线程
func metadataWriteWorker(queue chan *metadataWriteItem) {
	for item := range queue {
		// 无论走哪条分支，处理完都要通知"本条目已处理"（重置流程据此等待 worker 收尾）
		func() {
			defer close(item.processed)
			metadataWorkerHandle(item)
		}()
	}
}

// metadataWorkerHandle 处理队列中的一条：哨兵只回执刷盘确认，普通条目写盘。
func metadataWorkerHandle(item *metadataWriteItem) {
	// 哨兵项：FlushMetadataQueue 发送的空项，跳过写入但消费了队列位置。
	// 判据只看 flushDone 字段：普通写入即使 metadata 为 nil（如会话元数据被清空）也必须落盘。
	if item.flushDone != nil {
		// flushDone 由 FlushMetadataQueue 创建：无缓冲，且等待方有超时。
		// 等待方超时后无人接收，直接发送会让整个 worker 永久阻塞、
		// 后续所有 metadata 写入与 flush 全部失效，故用非阻塞投递（语义等价：
		// 有等待方则收到，无等待方则丢弃确认）。
		select {
		case item.flushDone <- struct{}{}:
		default:
		}
		return
	}
	if err := WriteSessionMetadata(GetSessionsDir(), item.sessionID, item.metadata, item.options); err != nil {
		logger.Warn(logComponent).
			Str("session_id", item.sessionID).
			Err(err).
			Msg("metadata async write failed")
	}
}
