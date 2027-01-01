package context

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionModelContext 上下文引擎的核心运行时实现，管理对话消息和上下文窗口。
// Python: openjiuwen/core/context_engine/context/context.py (SessionModelContext)
type SessionModelContext struct {
	// contextID 上下文唯一标识
	contextID string
	// sessionID 会话唯一标识
	sessionID string
	// messageBuffer 消息缓冲区
	messageBuffer *ContextMessageBuffer
	// defaultWindowSize 默认窗口大小
	defaultWindowSize int
	// enableReload 是否启用 offload 重载功能
	enableReload bool
	// contextWindowTokens 上下文窗口 token 数（由 global 与 override 推导，见 effectiveGlobalWindow）
	contextWindowTokens int
	// windowAccessAt 上次窗口访问时间戳（forked offloader TTL 判定，D-24.15-a6）
	windowAccessAt float64
	// windowAccessAtSet 是否已记录过访问时间
	windowAccessAtSet bool
	// windowAccessMu 访问时间锁
	windowAccessMu sync.Mutex
	// globalContextWindowTokens 全局上下文窗口覆盖值（最高优先，0 表示未设置）
	globalContextWindowTokens int
	// modelWindowOverride 当前选中模型配置声明的窗口（低优先于 global）
	modelWindowOverride int
	// modelName 模型名称
	modelName string
	// modelContextWindowTokens 各模型上下文窗口 token 映射
	modelContextWindowTokens map[string]int
	// workspace 工作空间
	workspace *hworkspace.Workspace
	// sysOperation 系统操作接口
	sysOperation sysop.SysOperation
	// sessionRef 会话引用
	sessionRef sessioninterfaces.SessionFacade
	// defaultDialogueRound 默认对话轮数
	defaultDialogueRound int
	// tokenCounter Token 计数器
	tokenCounter token.TokenCounter
	// processors 处理器列表
	processors []iface.ContextProcessor
	// stateRecorder 压缩状态记录器
	stateRecorder *ProcessorStateRecorder
	// processorLock 处理器互斥锁，对齐 Python asyncio.Lock
	processorLock sync.Mutex
	// activeCompressionInProgress 主动压缩进行中标志
	// Python 依赖 asyncio 单线程安全，Go 使用 atomic.Bool 保证多 goroutine 可见性
	activeCompressionInProgress atomic.Bool
	// kvCacheManager KV 缓存管理器
	kvCacheManager *KVCacheManager
	// offloadMessageBuffer 卸载消息缓冲区
	offloadMessageBuffer *OffloadMessageBuffer
	// windowMutators 持久窗口投影链（跨轮存活，替换式安装）
	// Python: context._window_mutators（context.py:82）
	windowMutators []iface.WindowMutator
	// windowMutatorsMu 保护 windowMutators 的并发读写
	// （Python 依赖 asyncio 单线程安全，Go 需显式锁——asyncio→Go 惯例偏差）
	windowMutatorsMu sync.Mutex
	// compressionRecall 压缩召回全局配置快照（热重载时整体替换）
	// Python: SessionModelContext 读 config.compression_recall_config
	compressionRecall *ceschema.CompressionRecallConfig
	// messageRevision 保留消息的单调修订号
	// Python: self._message_revision (context.py L99)
	messageRevision int
	// lastMessageMutation 最近一次消息变更类型（initial/append/remove/replace/clear/compress/load）
	// Python: self._last_message_mutation (context.py L100)
	lastMessageMutation string
	// usageMeasurementCache 计量缓存（512 上限、超限裁最旧 128）
	// Python: self._usage_measurement_cache (context.py L101)
	usageMeasurementCache map[string]token.TokenMeasurement
	// usageReportCache 报表缓存（32 条 LRU）
	// Python: self._usage_report_cache (context.py L102)
	usageReportCache     map[string]*usage.ContextWindowTokenReport
	usageReportCacheKeys []string
	// lastUsageReport 最近一次报表（context_changes diff 基线）
	// Python: self._last_usage_report (context.py L103)
	lastUsageReport *usage.ContextWindowTokenReport
	// usageComponentRevisions 组件修订计数
	// Python: self._usage_component_revisions (context.py L104-109)
	usageComponentRevisions map[string]int
	// usageOwnerID 用量缓存命名空间缺省值
	// Python: self._usage_owner_id (context.py L110)
	usageOwnerID string
	// usageMu 用量缓存互斥（Python 单线程；Go 并发安全，偏差 D-9）
	usageMu sync.Mutex
}

// WindowMutators 返回持久投影链快照。
// Python: context._window_mutators 读取。
func (mc *SessionModelContext) WindowMutators() []iface.WindowMutator {
	mc.windowMutatorsMu.Lock()
	defer mc.windowMutatorsMu.Unlock()
	out := make([]iface.WindowMutator, len(mc.windowMutators))
	copy(out, mc.windowMutators)
	return out
}

// SetWindowMutators 整表替换持久投影链。
// Python: context._window_mutators 赋值（ensure_multimodal_image_window_mutator
// 的替换式安装直接写该列表，user_prompt_builder.py:288-292）。
func (mc *SessionModelContext) SetWindowMutators(mutators []iface.WindowMutator) {
	mc.windowMutatorsMu.Lock()
	defer mc.windowMutatorsMu.Unlock()
	mc.windowMutators = mutators
}

// reloaderToolInput 重载工具输入参数结构体。
type reloaderToolInput struct {
	// OffloadHandle 卸载内容的唯一标识
	OffloadHandle string `json:"offload_handle" jsonschema:"description=A unique identifier or file path pointing to the offloaded content. Accepts either a UUID string (e.g. abc123-def456) for memory-based storage, or a file path for filesystem-based storage."`
	// OffloadType 卸载内容的存储类型
	OffloadType string `json:"offload_type" jsonschema:"description=The storage backend used when the content was offloaded. Must be one of: in_memory (session cache, handle is UUID), filesystem (disk file, handle is file path)."`
}

// ──────────────────────────── 常量 ────────────────────────────

// reloaderSystemPrompt reload 工具的系统提示词，告知 LLM 如何使用 reloader_tool。
// Python: openjiuwen/core/context_engine/context/context.py (_RELOADER_SYSTEM_PROMPT)
const reloaderSystemPrompt = `You may see offloaded content markers in your context: [[OFFLOAD: handle=<id>, type=<type>]].

When you see an offloaded-content marker and believe retrieving it will help your answer, 
feel free to call reload_original_context_messages:
- Call reload_original_context_messages(offload_handle="<id>", offload_type="<type>") with the exact values from the marker
- Do not guess or make up the missing content

Storage types: "in_memory" (session cache), "filesystem" (disk file).`

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSessionModelContext 创建 SessionModelContext 实例。
// 流程：
//  1. 校验历史消息 + 确保 ID
//  2. 创建消息缓冲区
//  3. 从配置读取窗口参数
//  4. 创建状态记录器
//  5. 条件创建 KVCacheManager
//  6. 创建卸载缓冲区
//
// Python: SessionModelContext.__init__
func NewSessionModelContext(
	contextID string,
	sessionID string,
	config ceschema.ContextEngineConfig,
	historyMessages []llm_schema.BaseMessage,
	processors []iface.ContextProcessor,
	tokenCounter token.TokenCounter,
	sessionRef sessioninterfaces.SessionFacade,
	workspace *hworkspace.Workspace,
	sysOperation sysop.SysOperation,
) *SessionModelContext {
	// 1. 校验历史消息
	if err := ValidateMessages(historyMessages); err != nil {
		logger.Warn(logComponent).
			Str("event_type", "CONTEXT_HISTORY_VALIDATE_ERROR").
			Str("context_id", contextID).
			Str("session_id", sessionID).
			Err(err).
			Msg("history messages validation failed")
	}
	// 2. 确保消息 ID
	EnsureContextMessageIDs(historyMessages)

	// 3. 创建消息缓冲区
	messageBuffer := NewContextMessageBuffer(historyMessages, config.MaxContextMessageNum)

	// 4. 从配置读取窗口参数
	mc := &SessionModelContext{
		contextID:                 contextID,
		sessionID:                 sessionID,
		messageBuffer:             messageBuffer,
		defaultWindowSize:         config.DefaultWindowMessageNum,
		defaultDialogueRound:      config.DefaultWindowRoundNum,
		enableReload:              config.EnableReload,
		globalContextWindowTokens: config.ContextWindowTokens,
		modelWindowOverride:       config.ModelContextWindowTokensOverride,
		modelName:                 config.ModelName,
		modelContextWindowTokens:  config.ModelContextWindowTokens,
		workspace:                 workspace,
		sysOperation:              sysOperation,
		sessionRef:                sessionRef,
		tokenCounter:              tokenCounter,
		processors:                processors,
		compressionRecall:         config.CompressionRecall,
	}
	mc.contextWindowTokens = mc.effectiveGlobalWindow()
	// 用量报表缓存初始化（Python context.py L99-110）
	mc.messageRevision = 0
	mc.lastMessageMutation = "initial"
	mc.usageMeasurementCache = map[string]token.TokenMeasurement{}
	mc.usageReportCache = map[string]*usage.ContextWindowTokenReport{}
	mc.usageComponentRevisions = map[string]int{
		"system_prompt": 0,
		"skills":        0,
		"attachments":   0,
		"tools":         0,
	}
	mc.usageOwnerID = mc.sessionID + "|" + mc.contextID

	// 5. 创建状态记录器
	mc.stateRecorder = NewProcessorStateRecorder(
		sessionID,
		contextID,
		func() sessioninterfaces.SessionFacade { return mc.sessionRef },
		tokenCounter,
		100, // 历史限制
	)

	// 6. 条件创建 KVCacheManager
	if config.EnableKVCacheRelease {
		mc.kvCacheManager = NewKVCacheManager(sessionID)
	}

	// 7. 创建卸载消息缓冲区
	mc.offloadMessageBuffer = NewOffloadMessageBuffer(nil)
	mc.offloadMessageBuffer.SetSysOperation(sysOperation)
	workspaceDir := mc.WorkspaceDir()
	if workspaceDir != "" {
		mc.offloadMessageBuffer.SetWorkspaceInfo(workspaceDir, sessionID)
	}

	// 8. reloaderToolCard 不再预构造，由 ReloaderTool() 调用 NewTool 时从
	//    reloaderToolInput 反射自动生成 schema + ToolCard

	logger.Info(logComponent).
		Str("event_type", "SESSION_MODEL_CONTEXT_CREATED").
		Str("context_id", contextID).
		Str("session_id", sessionID).
		Int("history_message_count", len(historyMessages)).
		Int("processor_count", len(processors)).
		Bool("enable_reload", mc.enableReload).
		Bool("enable_kv_cache_release", mc.kvCacheManager != nil).
		Msg("SessionModelContext created")

	return mc
}

// ApplyRuntimeConfig 用热重载后的引擎配置刷新上下文级原料，并替换处理器实例。
// 唯一写入口：只在 ContextEngine 应用待生效配置时调用。消息、卸载句柄、
// compress_level 等会话产物一律不动，只更新「由引擎配置派生」的字段，
// 使 ContextMaxTokens() 与压缩处理器阈值保持同一口径。
// 处理器实例由调用方（ContextEngine）按新 specs 构造后传入，本方法不负责创建。
func (mc *SessionModelContext) ApplyRuntimeConfig(config ceschema.ContextEngineConfig, processors []iface.ContextProcessor) {
	mc.modelName = config.ModelName
	mc.globalContextWindowTokens = config.ContextWindowTokens
	mc.modelWindowOverride = config.ModelContextWindowTokensOverride
	mc.contextWindowTokens = mc.effectiveGlobalWindow()
	// 用量报表缓存初始化（Python context.py L99-110）
	mc.messageRevision = 0
	mc.lastMessageMutation = "initial"
	mc.usageMeasurementCache = map[string]token.TokenMeasurement{}
	mc.usageReportCache = map[string]*usage.ContextWindowTokenReport{}
	mc.usageComponentRevisions = map[string]int{
		"system_prompt": 0,
		"skills":        0,
		"attachments":   0,
		"tools":         0,
	}
	mc.usageOwnerID = mc.sessionID + "|" + mc.contextID
	mc.modelContextWindowTokens = config.ModelContextWindowTokens
	mc.enableReload = config.EnableReload
	mc.defaultWindowSize = config.DefaultWindowMessageNum
	mc.defaultDialogueRound = config.DefaultWindowRoundNum
	mc.messageBuffer.SetMaxSize(config.MaxContextMessageNum)
	mc.processors = processors
	mc.compressionRecall = config.CompressionRecall

	logger.Info(logComponent).
		Str("event_type", "SESSION_MODEL_CONTEXT_REFRESHED").
		Str("session_id", mc.sessionID).
		Str("context_id", mc.contextID).
		Str("model_name", mc.modelName).
		Int("processor_count", len(processors)).
		Int("context_max", mc.resolveContextMax()).
		Msg("SessionModelContext runtime config refreshed")
}

// Processors 返回当前处理器实例切片（只读，供诊断与测试断言）。
func (mc *SessionModelContext) Processors() []iface.ContextProcessor {
	return mc.processors
}

// CompressionRecallConfig 返回压缩召回全局配置（未配置时返回 nil）。
// 实现 iface.CompressionRecallConfigProvider 可选能力面。
// Python: getattr(context, "compression_recall_config", None) 可选协议
func (mc *SessionModelContext) CompressionRecallConfig() *ceschema.CompressionRecallConfig {
	return mc.compressionRecall
}

// ModelName 当前模型名（forked compressor support 的 ContextWindowProvider 能力面）。
// Python: getattr(context, "_model_name", None)
func (mc *SessionModelContext) ModelName() string {
	return mc.modelName
}

// ContextWindowTokens 生效的全局上下文窗口 token 数（0=未设置）。
// Python: getattr(context, "_context_window_tokens", None)
func (mc *SessionModelContext) ContextWindowTokens() int {
	return mc.contextWindowTokens
}

// ModelContextWindowTokens 模型名到窗口 token 的映射表。
// Python: getattr(context, "_model_context_window_tokens", None)
func (mc *SessionModelContext) ModelContextWindowTokens() map[string]int {
	return mc.modelContextWindowTokens
}

// ContextMaxTokens 返回当前生效的上下文窗口上限（诊断与测试用）。
// 取值为 modelName / contextWindowTokens / modelContextWindowTokens 三者现算结果，
// 热重载刷新上述原料后本方法立即反映新窗口。
func (mc *SessionModelContext) ContextMaxTokens() int {
	return mc.resolveContextMax()
}

// UpdateModelContext 刷新选中模型的上下文元数据（全局窗口仍最高优先）。
// 对齐 Python SessionModelContext.update_model_context()：全局 context_window_tokens
// 不被改动，因此继续保持最高优先；模型侧值 <=0 时清除 override，使模型名解析恢复。
func (mc *SessionModelContext) UpdateModelContext(modelName string, contextWindowTokens int) {
	mc.modelName = modelName
	mc.modelWindowOverride = 0
	if contextWindowTokens > 0 {
		mc.modelWindowOverride = contextWindowTokens
	}
	mc.contextWindowTokens = mc.effectiveGlobalWindow()
	// 用量报表缓存初始化（Python context.py L99-110）
	mc.messageRevision = 0
	mc.lastMessageMutation = "initial"
	mc.usageMeasurementCache = map[string]token.TokenMeasurement{}
	mc.usageReportCache = map[string]*usage.ContextWindowTokenReport{}
	mc.usageComponentRevisions = map[string]int{
		"system_prompt": 0,
		"skills":        0,
		"attachments":   0,
		"tools":         0,
	}
	mc.usageOwnerID = mc.sessionID + "|" + mc.contextID
	// 换模型后所有历史用量都是在旧绑定下测的（对齐 context.py:260）
	iface.InvalidateUsageMetadata(mc.messageBuffer.GetBack(0, true))
	logger.Info(logComponent).
		Str("event_type", "CONTEXT_MODEL_UPDATED").
		Str("context_id", mc.contextID).
		Str("session_id", mc.sessionID).
		Str("model_name", mc.modelName).
		Int("context_max", mc.resolveContextMax()).
		Msg("context model metadata updated")
}

// effectiveGlobalWindow 返回 resolve_context_max 的 fallback 原料：全局值优先，其次模型 override。
func (mc *SessionModelContext) effectiveGlobalWindow() int {
	if mc.globalContextWindowTokens > 0 {
		return mc.globalContextWindowTokens
	}
	return mc.modelWindowOverride
}

// Len 返回上下文消息数量。
// Python: SessionModelContext.len()
func (mc *SessionModelContext) Len() int {
	return mc.messageBuffer.Size()
}

// GetMessages 获取消息列表。
// size ≤ 0 表示不限制；size < 0 返回错误；withHistory 控制是否包含历史消息。
// Python: SessionModelContext.get_messages()
func (mc *SessionModelContext) GetMessages(size int, withHistory bool) ([]llm_schema.BaseMessage, error) {
	if size < 0 {
		return nil, fmt.Errorf("get messages size 应大于等于 0，当前值: %d", size)
	}
	return mc.messageBuffer.GetBack(size, withHistory), nil
}

// SetMessages 替换消息列表。
// Python: SessionModelContext.set_messages()
func (mc *SessionModelContext) SetMessages(messages []llm_schema.BaseMessage, withHistory bool) {
	if err := ValidateMessages(messages); err != nil {
		logger.Error(logComponent).
			Str("event_type", "CONTEXT_SET_MESSAGES_VALIDATE_ERROR").
			Str("context_id", mc.contextID).
			Err(err).
			Msg("set messages validation failed")
		return
	}
	EnsureContextMessageIDs(messages)
	mc.messageBuffer.SetMessages(messages, withHistory)
	// 改写后旧 usage 基线不再描述当前前缀（对齐 context.py:540 set_messages）
	iface.InvalidateUsageMetadata(mc.messageBuffer.GetBack(0, true))
	mc.markMessageChanged("replace")
}

// PopMessages 从尾部弹出消息。
// size < 0 返回错误；withHistory 控制是否从历史消息中弹出。
// Python: SessionModelContext.pop_messages()
func (mc *SessionModelContext) PopMessages(size int, withHistory bool) []llm_schema.BaseMessage {
	if size < 0 {
		logger.Warn(logComponent).
			Str("event_type", "CONTEXT_POP_MESSAGES_INVALID_SIZE").
			Str("context_id", mc.contextID).
			Int("size", size).
			Msg("PopMessages size cannot be negative")
		return nil
	}
	popped := mc.messageBuffer.PopBack(size, withHistory)
	if len(popped) > 0 {
		// 弹出后前缀变短，旧 usage 基线作废（对齐 context.py:524 pop_messages）
		iface.InvalidateUsageMetadata(mc.messageBuffer.GetBack(0, true))
		mc.markMessageChanged("remove")
	}
	return popped
}

// ClearMessages 清空消息，重置卸载缓冲区，触发 ContextCleared 事件。
// Python: SessionModelContext.clear_messages()
func (mc *SessionModelContext) ClearMessages(ctx context.Context, withHistory bool, opts ...iface.Option) error {
	// 弹出消息：withHistory=false 时 PopBack 只弹「历史之后的本轮部分」
	// （对齐 Python context.py:297-300 → pop_messages(len(self), with_history=False)，
	//  其内部 pop_back→get_back(size, with_history=False) 同样会把 size 夹到本轮长度）。
	totalSize := mc.messageBuffer.Size()
	clearedCount := 0
	if totalSize > 0 {
		clearedCount = len(mc.messageBuffer.PopBack(totalSize, withHistory))
	}
	mc.markMessageChanged("clear")
	mc.ClearUsageCaches()

	// 重置卸载缓冲区
	mc.offloadMessageBuffer = NewOffloadMessageBuffer(nil)
	mc.offloadMessageBuffer.SetSysOperation(mc.sysOperation)
	workspaceDir := mc.WorkspaceDir()
	if workspaceDir != "" {
		mc.offloadMessageBuffer.SetWorkspaceInfo(workspaceDir, mc.sessionID)
	}

	// 触发 ContextCleared 事件
	callback.GetCallbackFramework().TriggerContext(ctx, &callback.ContextCallEventData{
		Event:     callback.ContextCleared,
		SessionID: mc.sessionID,
		ContextID: mc.contextID,
		Context:   mc,
	})

	// cleared_count 记「实际弹出了多少条」，不是清理前的 buffer 总长：
	// 记总长会让 "历史 20 + 本轮 8" 的取消场景打印 28，误判成"把历史也清了"。
	logger.Info(logComponent).
		Str("event_type", "CONTEXT_CLEARED").
		Str("context_id", mc.contextID).
		Str("session_id", mc.sessionID).
		Int("cleared_count", clearedCount).
		Msg("context messages cleared")

	return nil
}

// AddMessages 添加消息，执行处理器管线，触发 ContextUpdated 事件。
// 核心方法：
//   - 快速路径：activeCompressionInProgress && !processorLock.TryLock() → 仅入队
//   - 正常路径：processorLock.Lock() → runAddProcessors → 入队 → Unlock
//
// Python: SessionModelContext.add_messages()
func (mc *SessionModelContext) AddMessages(ctx context.Context, messages []llm_schema.BaseMessage, opts ...iface.Option) ([]llm_schema.BaseMessage, error) {
	EnsureContextMessageIDs(messages)

	locked := false
	// 快速路径：主动压缩进行中，尝试非阻塞获取锁
	if mc.activeCompressionInProgress.Load() {
		if !mc.processorLock.TryLock() {
			// 无法获取锁，仅入队不执行处理器
			retained := mc.messageBuffer.GetBack(0, true)
			mc.messageBuffer.AddBack(messages)
			if len(messages) > 0 {
				mc.markMessageChanged("append")
			}
			mc.invalidateUsageIfAppendChangedPrefix(retained)
			logger.Info(logComponent).
				Str("event_type", "CONTEXT_ADD_MESSAGES_FAST_PATH").
				Str("context_id", mc.contextID).
				Int("message_count", len(messages)).
				Msg("active compression in progress, messages enqueued only")
		} else {
			locked = true
		}
	} else {
		mc.processorLock.Lock()
		locked = true
	}

	if locked {
		// 对齐 Python: kwargs.setdefault("sys_operation", self._sys_operation)
		if mc.sysOperation != nil {
			existing := iface.NewProcessorOption(opts...)
			if existing.SysOperation == nil {
				opts = append(opts, iface.WithSysOperation(mc.sysOperation))
			}
		}
		// 执行处理器，对齐 Python: trigger="passive"
		retained := mc.messageBuffer.GetBack(0, true)
		// 被动 add_messages：不选类别，挂载的全部处理器均参与 trigger 判断
		_, messages, _ = mc.runAddProcessors(ctx, messages, false, mc.selectProcessors(nil, false, false), ceschema.PhaseAddMessages, "passive", opts...)
		// 入队
		mc.messageBuffer.AddBack(messages)
		if len(messages) > 0 {
			mc.markMessageChanged("append")
		}
		mc.invalidateUsageIfAppendChangedPrefix(retained)
		mc.processorLock.Unlock()
	}

	// 触发 ContextUpdated 事件
	callback.GetCallbackFramework().TriggerContext(ctx, &callback.ContextCallEventData{
		Event:     callback.ContextUpdated,
		SessionID: mc.sessionID,
		ContextID: mc.contextID,
		Context:   mc,
	})

	return messages, nil
}

// GetContextWindow 构建上下文窗口供模型推理使用。
// 核心方法：
//  1. 参数校验
//  2. 获取锁
//  3. enableReload → 追加 reloaderSystemPrompt
//  4. 获取窗口消息
//  5. 遍历处理器：触发 + 执行上下文窗口处理
//  6. 校验并修复上下文窗口
//  7. kvCacheManager.Release（条件）
//  8. 统计上下文窗口
//  9. 触发 ContextRetrieved 事件
//
// Python: SessionModelContext.get_context_window()
func (mc *SessionModelContext) GetContextWindow(
	ctx context.Context,
	systemMessages []llm_schema.BaseMessage,
	tools []schema.ToolInfoInterface,
	windowSize int,
	dialogueRound int,
	opts ...iface.Option,
) (*iface.ContextWindow, error) {
	// 1. 参数校验
	effectiveWindowSize := mc.defaultWindowSize
	if windowSize > 0 {
		effectiveWindowSize = windowSize
	} else if windowSize < 0 {
		return nil, exception.NewBaseError(exception.StatusContextMessageInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("windowSize 不能为负数，当前值: %d", windowSize)),
		)
	}

	effectiveDialogueRound := mc.defaultDialogueRound
	if dialogueRound > 0 {
		effectiveDialogueRound = dialogueRound
	} else if dialogueRound < 0 {
		return nil, exception.NewBaseError(exception.StatusContextMessageInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("dialogueRound 不能为负数，当前值: %d", dialogueRound)),
		)
	}

	// 2. 获取锁
	mc.processorLock.Lock()
	defer mc.processorLock.Unlock()

	// 3. enableReload → 追加 reloaderSystemPrompt
	if mc.enableReload {
		reloaderMsg := llm_schema.NewSystemMessage(reloaderSystemPrompt)
		systemMessages = append(systemMessages, reloaderMsg)
	}

	// 4. getWindowMessages — 双截断逻辑
	systemMessages, contextMessages := mc.getWindowMessages(systemMessages, effectiveWindowSize, effectiveDialogueRound)

	// 构建 ContextWindow
	window := iface.NewContextWindow()
	window.SystemMessages = systemMessages
	window.ContextMessages = contextMessages
	window.Tools = tools

	// 5. 遍历处理器：trigger + on_get_context_window
	// Python: get_context_window 中处理器循环的状态事件发射
	// 对齐 Python: kwargs.update({"window_size": window_size}) — 无条件覆盖
	// 对齐 Python: kwargs.setdefault("sys_operation", self._sys_operation) — setdefault 模式
	opts = append(opts, iface.WithWindowSize(effectiveWindowSize))
	if mc.sysOperation != nil {
		existing := iface.NewProcessorOption(opts...)
		if existing.SysOperation == nil {
			opts = append(opts, iface.WithSysOperation(mc.sysOperation))
		}
	}
	for _, proc := range mc.processors {
		triggered, err := proc.TriggerGetContextWindow(ctx, mc, *window, opts...)
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "CONTEXT_PROCESSOR_TRIGGER_ERROR").
				Str("processor", proc.ProcessorType()).
				Str("context_id", mc.contextID).
				Err(err).
				Msg("processor trigger check failed")
			continue
		}
		if !triggered {
			continue
		}

		// 记录处理前状态
		operationID := uuid.New().String()
		startTime := time.Now()
		beforeMessages := window.ContextMessages
		contextMax := mc.resolveContextMax(opts...)

		// ① 发射 started 状态
		// Python: status="started", phase="get_context_window", trigger="passive"
		mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
			OperationID:    operationID,
			Status:         ceschema.CompressionStarted,
			Phase:          ceschema.PhaseGetContextWindow,
			Trigger:        "passive",
			Processor:      proc,
			Reason:         "processor_triggered",
			BeforeMessages: beforeMessages,
			StartedAt:      startTime,
			Force:          false,
			ContextMax:     contextMax,
		}))

		event, newWindow, err := proc.OnGetContextWindow(ctx, mc, *window, opts...)
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "CONTEXT_PROCESSOR_ERROR").
				Str("processor", proc.ProcessorType()).
				Str("context_id", mc.contextID).
				Err(err).
				Msg("processor execution failed")

			// ② 发射 failed 状态
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:    operationID,
				Status:         ceschema.CompressionFailed,
				Phase:          ceschema.PhaseGetContextWindow,
				Trigger:        "passive",
				Processor:      proc,
				Reason:         "processor_error",
				BeforeMessages: beforeMessages,
				AfterMessages:  window.ContextMessages,
				StartedAt:      startTime,
				EndedAt:        time.Now(),
				Error:          err.Error(),
				ContextMax:     contextMax,
			}))
			continue
		}

		window = &newWindow

		// ③ 发射 completed 或 noop 状态
		// Python: status = "completed" if event is not None else "noop"
		if event != nil {
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:      operationID,
				Status:           ceschema.CompressionCompleted,
				Phase:            ceschema.PhaseGetContextWindow,
				Trigger:          "passive",
				Processor:        proc,
				Reason:           "processor_completed",
				BeforeMessages:   beforeMessages,
				AfterMessages:    window.ContextMessages,
				StartedAt:        startTime,
				EndedAt:          time.Now(),
				MessagesToModify: event.MessagesToModify,
				CompactSummary:   event.CompactSummary,
				Force:            false,
				ContextMax:       contextMax,
			}))
		} else {
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:    operationID,
				Status:         ceschema.CompressionNoop,
				Phase:          ceschema.PhaseGetContextWindow,
				Trigger:        "passive",
				Processor:      proc,
				Reason:         "processor_noop",
				BeforeMessages: beforeMessages,
				AfterMessages:  window.ContextMessages,
				StartedAt:      startTime,
				EndedAt:        time.Now(),
				Force:          false,
				ContextMax:     contextMax,
			}))
		}
	}

	// 6. 校验并修复上下文窗口
	ValidateAndFixContextWindow(window)

	// 7. kvCacheManager.Release（条件），Option 透传 model
	if mc.kvCacheManager != nil {
		if err := mc.kvCacheManager.Release(ctx, window, opts...); err != nil {
			logger.Error(logComponent).
				Str("event_type", "KV_CACHE_RELEASE_ERROR").
				Str("context_id", mc.contextID).
				Err(err).
				Msg("failed to release KV cache")
		}
	}

	// 7.5 应用窗口投影链（本次请求有效，不改历史）
	// Python: window_mutators = [*self._window_mutators, *call_window_mutators]
	// （context.py:737）——持久链在前、call 级在后。
	windowMutators := mc.WindowMutators()
	windowMutators = append(windowMutators, iface.WindowMutatorsFromOption(opts...)...)
	for _, mutate := range windowMutators {
		if mutate == nil {
			continue
		}
		if projected := mutate.MutateWindow(window); projected != nil {
			window = projected
		}
	}

	// 8. 统计上下文窗口
	mc.statContextWindow(window)

	// 9. 触发 ContextRetrieved 事件
	callback.GetCallbackFramework().TriggerContext(ctx, &callback.ContextCallEventData{
		Event:     callback.ContextRetrieved,
		SessionID: mc.sessionID,
		ContextID: mc.contextID,
		Context:   mc,
	})

	return window, nil
}

// Statistic 计算上下文统计信息。
// Python: SessionModelContext.statistic()
func (mc *SessionModelContext) Statistic() *iface.ContextStats {
	messages := mc.messageBuffer.GetBack(0, true)
	stat := &iface.ContextStats{}
	mc.statMessages(stat, messages)
	return stat
}

// SessionID 返回会话 ID。
func (mc *SessionModelContext) SessionID() string {
	return mc.sessionID
}

// ContextID 返回上下文 ID。
func (mc *SessionModelContext) ContextID() string {
	return mc.contextID
}

// TokenCounter 返回 Token 计数器。
func (mc *SessionModelContext) TokenCounter() token.TokenCounter {
	return mc.tokenCounter
}

// ReloaderTool 返回重载卸载消息的工具。
// NewTool 从 reloaderToolInput 的 jsonschema tag 反射提取 input schema，
// 内部自动生成 ToolCard，无需手动构造。
// Python: SessionModelContext.reloader_tool()
func (mc *SessionModelContext) ReloaderTool() tool.Tool {
	// 闭包捕获 offloadMessageBuffer 引用，对齐 Python @tool 装饰器
	reloadFn := func(ctx context.Context, input reloaderToolInput, _ ...tool.ToolOption) (string, error) {
		reloadedMessages := mc.offloadMessageBuffer.Reload(input.OffloadHandle, input.OffloadType)
		if len(reloadedMessages) == 0 {
			return fmt.Sprintf("重新加载消息失败，offload_handle=%s, offload_type=%s", input.OffloadHandle, input.OffloadType), nil
		}
		return FormatReloadedMessages(input.OffloadHandle, reloadedMessages), nil
	}

	t, err := tool.NewTool(reloadFn,
		tool.WithToolName("reload_original_context_messages"),
		tool.WithToolDescription("Retrieve messages that were previously offloaded from the context window. Provide the exact handle and storage type returned when the content was offloaded; the tool will fetch the complete original message list and inject it back into the conversation, allowing the model to see the full text as if it had never been removed."),
	)
	if err != nil {
		logger.Error(logComponent).
			Str("event_type", "RELOADER_TOOL_CREATE_ERROR").
			Err(err).
			Msg("failed to create reloader tool")
		return nil
	}

	// 设置自定义 ID，对齐 Python: f"reload_{session_id}_{context_id}"
	t.Card().ID = fmt.Sprintf("reload_%s_%s", mc.sessionID, mc.contextID)

	return t
}

// WorkspaceDir 返回工作目录路径。
// Python: SessionModelContext.workspace_dir()
func (mc *SessionModelContext) WorkspaceDir() string {
	if mc.workspace == nil {
		return ""
	}
	return mc.workspace.RootPath
}

// SetSessionRef 设置会话引用。
// Python: SessionModelContext.set_session_ref()
func (mc *SessionModelContext) SetSessionRef(sess sessioninterfaces.SessionFacade) {
	mc.sessionRef = sess
}

// GetSessionRef 获取会话引用。
// Python: SessionModelContext.get_session_ref()
func (mc *SessionModelContext) GetSessionRef() sessioninterfaces.SessionFacade {
	return mc.sessionRef
}

// OffloadMessages 将消息卸载到内存缓冲区。
// Python: SessionModelContext.offload_messages()
func (mc *SessionModelContext) OffloadMessages(handle string, messages []llm_schema.BaseMessage) {
	mc.offloadMessageBuffer.Offload(handle, offloadTypeInMemory, messages)
}

// SaveState 保存上下文状态为 map。
// Python: SessionModelContext.save_state() 返回扁平字典
// 格式: {"messages": ..., "offload_messages": ..., "processor_states": ..., "compression_history": ...}
func (mc *SessionModelContext) SaveState() map[string]any {
	allMessages := mc.messageBuffer.GetBack(0, true)
	offloadMessages := mc.offloadMessageBuffer.GetAll()
	processorStates := make(map[string]any)
	for _, proc := range mc.processors {
		processorStates[proc.ProcessorType()] = proc.SaveState()
	}

	return map[string]any{
		"messages":            allMessages,
		"offload_messages":    offloadMessages,
		"processor_states":    processorStates,
		"compression_history": mc.stateRecorder.History(),
	}
}

// LoadState 从 map 恢复上下文状态。
// Python: SessionModelContext.load_state()，接收扁平字典
func (mc *SessionModelContext) LoadState(state map[string]any) {
	// 兼容旧格式：如果 state 仍含 contextID 嵌套键，先解嵌套
	stateMap := state
	if contextState, ok := state[mc.contextID]; ok {
		if inner, ok := contextState.(map[string]any); ok {
			stateMap = inner
		}
	}

	// 恢复消息
	// 状态可能来自同进程直传（具体类型）或 checkpointer 落盘后的 JSON 反序列化形态，
	// 两种形态都要还原，否则进程重启后上下文会静默消失。
	if messagesVal, exists := stateMap["messages"]; exists {
		if messages := messagesFromState(messagesVal); messages != nil {
			if err := ValidateMessages(messages); err != nil {
				logger.Error(logComponent).
					Str("event_type", "CONTEXT_LOAD_STATE_VALIDATE_ERROR").
					Str("context_id", mc.contextID).
					Err(err).
					Msg("restore messages validation failed")
				return
			}
			EnsureContextMessageIDs(messages)
			mc.messageBuffer.Rebuild(messages)
			mc.markMessageChanged("load")
			mc.ClearUsageCaches()
			// 恢复的上下文开启新的统计生命周期：旧 usage 基线来自另一段会话状态
			// （对齐 context.py:1571 load_state）
			iface.InvalidateUsageMetadata(mc.messageBuffer.GetBack(0, true))
		} else if messagesVal != nil {
			// 形态无法识别时显式告警，避免"恢复成功但上下文为空"的静默丢数据
			logger.Warn(logComponent).
				Str("event_type", "CONTEXT_LOAD_STATE_UNRECOGNIZED_MESSAGES").
				Str("context_id", mc.contextID).
				Str("source_type", fmt.Sprintf("%T", messagesVal)).
				Msg("state messages could not be restored")
		}
	}

	// 恢复卸载消息缓冲区
	if offloadVal, exists := stateMap["offload_messages"]; exists {
		if offloadMessages := offloadMessagesFromState(offloadVal); offloadMessages != nil {
			mc.offloadMessageBuffer = NewOffloadMessageBuffer(offloadMessages)
			mc.offloadMessageBuffer.SetSysOperation(mc.sysOperation)
			workspaceDir := mc.WorkspaceDir()
			if workspaceDir != "" {
				mc.offloadMessageBuffer.SetWorkspaceInfo(workspaceDir, mc.sessionID)
			}
		}
	}

	// 恢复处理器状态
	if procStatesVal, exists := stateMap["processor_states"]; exists {
		if procStates, ok := procStatesVal.(map[string]any); ok {
			for _, proc := range mc.processors {
				if procState, exists := procStates[proc.ProcessorType()]; exists {
					if ps, ok := procState.(map[string]any); ok {
						proc.LoadState(ps)
					}
				}
			}
		}
	}

	// 恢复压缩历史
	if historyVal, exists := stateMap["compression_history"]; exists {
		if history := compressionHistoryFromState(historyVal); history != nil {
			mc.stateRecorder.LoadHistory(history)
		}
	}

	logger.Info(logComponent).
		Str("event_type", "CONTEXT_LOAD_STATE").
		Str("context_id", mc.contextID).
		Msg("context state restored")
}

// CompressContext 主动压缩上下文。
// 返回 "busy"/"compressed"/"noop"。
// Python: SessionModelContext.compress_context()
func (mc *SessionModelContext) CompressContext(ctx context.Context, opts ...iface.CompressContextOption) (*iface.CompressContextResult, error) {
	// 记录压缩前的历史起点，用于 _build_active_compression_result 截取本次压缩产生的状态
	// Python: history_start = len(self._processor_state_recorder.history())
	historyStart := len(mc.stateRecorder.History())
	compOpts := iface.NewCompressContextOptions(opts...)
	compressionTrigger := compOpts.CompressionTrigger
	if compressionTrigger == "" {
		compressionTrigger = "manual"
	}

	// 尝试非阻塞获取锁
	if !mc.processorLock.TryLock() {
		logger.Warn(logComponent).
			Str("event_type", "CONTEXT_COMPRESS_BUSY").
			Str("context_id", mc.contextID).
			Msg("context compression busy, skipped")

		// 发射 skipped 状态，对齐 Python: status="skipped", reason="busy"
		mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
			OperationID:    uuid.New().String(),
			Status:         ceschema.CompressionSkipped,
			Phase:          ceschema.PhaseActiveCompress,
			Trigger:        compressionTrigger,
			Processor:      nil,
			Reason:         "busy",
			BeforeMessages: mc.messageBuffer.GetBack(0, true),
			AfterMessages:  nil,
			StartedAt:      time.Now(),
			EndedAt:        time.Now(),
			Force:          true,
			ContextMax:     mc.resolveContextMax(),
		}))

		return mc.buildActiveCompressionResult("busy", historyStart, opts...), nil
	}

	mc.activeCompressionInProgress.Store(true)

	// 两趟选择：offload_only + compression_only 合并，offload 先执行。
	// 对齐 Python context.py:449-458 / 1530-1545。
	offloadProcessors := mc.selectProcessors(compOpts.ProcessorTypes, false, true)
	compressionProcessors := mc.selectProcessors(compOpts.ProcessorTypes, true, false)
	selectedProcessors := append(offloadProcessors, compressionProcessors...)
	if len(selectedProcessors) == 0 {
		// 发射 skipped 状态，对齐 Python: status="skipped", reason="no_matching_processor"
		mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
			OperationID:    uuid.New().String(),
			Status:         ceschema.CompressionSkipped,
			Phase:          ceschema.PhaseActiveCompress,
			Trigger:        compressionTrigger,
			Processor:      nil,
			Reason:         "no_matching_processor",
			BeforeMessages: mc.messageBuffer.GetBack(0, true),
			AfterMessages:  nil,
			StartedAt:      time.Now(),
			EndedAt:        time.Now(),
			Force:          true,
			ContextMax:     mc.resolveContextMax(),
		}))

		mc.activeCompressionInProgress.Store(false)
		mc.processorLock.Unlock()
		logger.Info(logComponent).
			Str("event_type", "CONTEXT_COMPRESS_NOOP").
			Str("context_id", mc.contextID).
			Msg("no compression processors, skipping active compression")
		return mc.buildActiveCompressionResult("noop", historyStart, opts...), nil
	}

	// 构建处理器选项，注入 sysOperation、trigger 与 tools
	processorOpts := []iface.Option{
		iface.WithSysOperation(compOpts.SysOperation),
		iface.WithProcessorCompressionTrigger(compressionTrigger),
	}
	if compOpts.ModelName != "" {
		processorOpts = append(processorOpts, iface.WithProcessorModelName(compOpts.ModelName))
	}
	if compOpts.Tools != nil {
		processorOpts = append(processorOpts, iface.WithProcessorTools(compOpts.Tools))
	}

	// 执行处理器（force=true, phase=active_compress, trigger=compressionTrigger）
	changed, _, err := mc.runAddProcessors(ctx, nil, true, selectedProcessors, ceschema.PhaseActiveCompress, compressionTrigger, processorOpts...)
	if err != nil {
		mc.activeCompressionInProgress.Store(false)
		mc.processorLock.Unlock()
		logger.Error(logComponent).
			Err(err).
			Str("event_type", "CONTEXT_COMPRESS_ERROR").
			Str("context_id", mc.contextID).
			Msg("active compression failed to run processors")
		return &iface.CompressContextResult{Result: "error"}, err
	}

	// 根据 changed 决定结果状态，对齐 Python: changed ? "compressed" : "noop"
	resultStatus := "compressed"
	if !changed {
		resultStatus = "noop"
	}
	if changed {
		// 压缩改写了上下文消息（Python context.py L500-501）
		mc.markMessageChanged("compress")
		mc.ClearUsageCaches()
	}

	mc.activeCompressionInProgress.Store(false)
	mc.processorLock.Unlock()

	logger.Info(logComponent).
		Str("event_type", "CONTEXT_COMPRESS_DONE").
		Str("context_id", mc.contextID).
		Str("result", resultStatus).
		Msg("active compression completed")

	return mc.buildActiveCompressionResult(resultStatus, historyStart, opts...), nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// runAddProcessors 遍历处理器执行 trigger + on_add_messages。
// 参数：
//   - messages: 待添加的消息列表
//   - force: 是否强制执行（主动压缩时为 true）
//   - processorTypes: 处理器类型过滤列表
//   - compressionOnly: 是否仅执行压缩类型处理器
//   - phase: 压缩阶段（PhaseAddMessages 或 PhaseActiveCompress）
//   - trigger: 触发方式（"manual" 或 "passive"），对齐 Python: compression_trigger
//   - opts: 处理器选项
//
// 返回 (changed, messages)：changed 表示是否有处理器实际修改了消息，对齐 Python 返回 bool。
// runAddProcessors 按已选处理器列表依次执行 force/trigger 判断与 OnAddMessages。
// 对齐 Python _run_active_compression_processors(processors, ...)：接收已选列表，不做二次类别过滤。
func (mc *SessionModelContext) runAddProcessors(
	ctx context.Context,
	messages []llm_schema.BaseMessage,
	force bool,
	processors []iface.ContextProcessor,
	phase ceschema.CompressionPhase,
	trigger string,
	opts ...iface.Option,
) (bool, []llm_schema.BaseMessage, error) {
	changed := false

	for _, proc := range processors {
		// 触发判断
		triggered := true
		if !force {
			var err error
			triggered, err = proc.TriggerAddMessages(ctx, mc, messages, opts...)
			if err != nil {
				logger.Error(logComponent).
					Str("event_type", "CONTEXT_PROCESSOR_TRIGGER_ERROR").
					Str("processor", proc.ProcessorType()).
					Str("context_id", mc.contextID).
					Err(err).
					Msg("processor trigger check failed")
				continue
			}
		}

		if !triggered {
			continue
		}

		// 记录处理前状态
		beforeMessages := mc.messageBuffer.GetBack(0, true)
		operationID := uuid.New().String()
		startTime := time.Now()

		// ① 发射 started 状态
		// Python: status="started", 在处理器执行前发射
		mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
			OperationID:    operationID,
			Status:         ceschema.CompressionStarted,
			Phase:          phase,
			Trigger:        trigger,
			Processor:      proc,
			Reason:         "processor_triggered",
			BeforeMessages: beforeMessages,
			StartedAt:      startTime,
			Force:          force,
			ContextMax:     mc.resolveContextMax(),
		}))

		// 执行处理器：对齐 Python context.py:1317-1380 _run_active_compression_processors，
		// 覆写 OnGetContextWindow 的 forked 处理器在主动压缩（force）中走 GET 钩子，
		// 仅 offload / DialogueCompressor 先做 TriggerGetContextWindow 判定。
		var event *iface.ContextEvent
		hook, useWindowHook := proc.(iface.ContextWindowHookProcessor)
		if force && useWindowHook && hook.UsesContextWindowHook() {
			window := iface.ContextWindow{ContextMessages: beforeMessages}
			if IsOffloadProcessor(proc) || proc.ProcessorType() == "DialogueCompressor" {
				windowTriggered, trigErr := proc.TriggerGetContextWindow(ctx, mc, window, opts...)
				if trigErr != nil {
					logger.Error(logComponent).
						Str("event_type", "CONTEXT_PROCESSOR_TRIGGER_ERROR").
						Str("processor", proc.ProcessorType()).
						Str("context_id", mc.contextID).
						Err(trigErr).
						Msg("processor get-context-window trigger check failed")
					continue
				}
				if !windowTriggered {
					continue
				}
			}
			var newWindow iface.ContextWindow
			var winErr error
			event, newWindow, winErr = proc.OnGetContextWindow(ctx, mc, window, opts...)
			if winErr != nil {
				logger.Error(logComponent).
					Str("event_type", "CONTEXT_PROCESSOR_ERROR").
					Str("processor", proc.ProcessorType()).
					Str("context_id", mc.contextID).
					Err(winErr).
					Msg("processor execution failed")
				mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
					OperationID:    operationID,
					Status:         ceschema.CompressionFailed,
					Phase:          phase,
					Trigger:        trigger,
					Processor:      proc,
					Reason:         "processor_error",
					BeforeMessages: beforeMessages,
					AfterMessages:  mc.messageBuffer.GetBack(0, true),
					Force:          force,
					StartedAt:      startTime,
					EndedAt:        time.Now(),
					Error:          winErr.Error(),
					ContextMax:     mc.resolveContextMax(),
				}))
				continue
			}
			afterMessages := beforeMessages
			if event != nil {
				changed = true
				mc.SetMessages(newWindow.ContextMessages, true)
				afterMessages = newWindow.ContextMessages
			}
			stateInput := ProcessorStateInput{
				OperationID:    operationID,
				Status:         ceschema.CompressionNoop,
				Phase:          phase,
				Trigger:        trigger,
				Processor:      proc,
				Reason:         "processor_noop",
				BeforeMessages: beforeMessages,
				AfterMessages:  afterMessages,
				Force:          force,
				StartedAt:      startTime,
				EndedAt:        time.Now(),
				ContextMax:     mc.resolveContextMax(opts...),
			}
			if event != nil {
				stateInput.Status = ceschema.CompressionCompleted
				stateInput.Reason = "processor_completed"
				stateInput.MessagesToModify = event.MessagesToModify
				stateInput.CompactSummary = event.CompactSummary
			}
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(stateInput))
			continue
		}

		var newMessages []llm_schema.BaseMessage
		var err error
		event, newMessages, err = proc.OnAddMessages(ctx, mc, messages, opts...)
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "CONTEXT_PROCESSOR_ERROR").
				Str("processor", proc.ProcessorType()).
				Str("context_id", mc.contextID).
				Err(err).
				Msg("processor execution failed")

			// 构建失败状态
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:    operationID,
				Status:         ceschema.CompressionFailed,
				Phase:          phase,
				Trigger:        trigger,
				Processor:      proc,
				Reason:         "processor_error",
				BeforeMessages: beforeMessages,
				AfterMessages:  mc.messageBuffer.GetBack(0, true),
				Force:          force,
				StartedAt:      startTime,
				EndedAt:        time.Now(),
				Error:          err.Error(),
				ContextMax:     mc.resolveContextMax(),
			}))
			continue
		}

		// 处理器返回了新消息
		if newMessages != nil {
			messages = newMessages
		}

		// 记录处理器事件和状态
		afterMessages := mc.messageBuffer.GetBack(0, true)
		if len(messages) > 0 {
			afterMessages = append(afterMessages, messages...)
		}
		if event != nil {
			// ② 发射 completed 状态
			changed = true
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:      operationID,
				Status:           ceschema.CompressionCompleted,
				Phase:            phase,
				Trigger:          trigger,
				Processor:        proc,
				Reason:           "processor_completed",
				BeforeMessages:   beforeMessages,
				AfterMessages:    afterMessages,
				Force:            force,
				StartedAt:        startTime,
				EndedAt:          time.Now(),
				MessagesToModify: event.MessagesToModify,
				CompactSummary:   event.CompactSummary,
				ContextMax:       mc.resolveContextMax(opts...),
			}))
		} else {
			// ③ 发射 noop 状态（处理器触发但未返回事件）
			mc.stateRecorder.Emit(ctx, mc, mc.stateRecorder.BuildState(ProcessorStateInput{
				OperationID:    operationID,
				Status:         ceschema.CompressionNoop,
				Phase:          phase,
				Trigger:        trigger,
				Processor:      proc,
				Reason:         "processor_noop",
				BeforeMessages: beforeMessages,
				AfterMessages:  afterMessages,
				Force:          force,
				StartedAt:      startTime,
				EndedAt:        time.Now(),
				ContextMax:     mc.resolveContextMax(),
			}))
		}
	}

	return changed, messages, nil
}

// selectProcessors 按 processorTypes 白名单、compressionOnly、offloadOnly 过滤处理器列表。
// 对齐 Python Context._select_processors(*, processor_types, compression_only, offload_only)。
// 白名单判定为 processorTypes != nil（对齐 Python is not None）：nil 不筛，显式空列表返回空集合。
func (mc *SessionModelContext) selectProcessors(processorTypes []string, compressionOnly, offloadOnly bool) []iface.ContextProcessor {
	if len(mc.processors) == 0 {
		return nil
	}

	var result []iface.ContextProcessor
	for _, proc := range mc.processors {
		// processorTypes 白名单过滤（nil 表示不筛，对齐 Python is not None）
		if processorTypes != nil {
			matched := false
			for _, pt := range processorTypes {
				if proc.ProcessorType() == pt {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}

		if compressionOnly && !IsCompressionProcessor(proc) {
			continue
		}
		if offloadOnly && !IsOffloadProcessor(proc) {
			continue
		}

		result = append(result, proc)
	}
	return result
}

// getWindowMessages 先按 dialogueRound 截取 contextMessages，再按 windowSize 同时截断 systemMessages 和 contextMessages。
// Python: _get_window_messages(self, system_messages, window_size, dialogue_round) -> (system_messages, context_messages)
// 双截断逻辑：systemSize = min(len(system), windowSize)，contextSize = windowSize - systemSize
func (mc *SessionModelContext) getWindowMessages(systemMessages []llm_schema.BaseMessage, windowSize, dialogueRound int) ([]llm_schema.BaseMessage, []llm_schema.BaseMessage) {
	// 获取全部消息（含历史）
	messages := mc.messageBuffer.GetBack(0, true)

	// 先按 dialogueRound 截取
	if dialogueRound > 0 {
		roundStartIdx := FindLastNDialogueRound(messages, dialogueRound)
		if roundStartIdx >= 0 && roundStartIdx < len(messages) {
			messages = messages[roundStartIdx:]
		}
	}

	// 按 windowSize 同时截断 systemMessages 和 contextMessages
	// Python: system_messages_size = min(len(system_messages), window_size)
	if windowSize > 0 {
		systemSize := len(systemMessages)
		if systemSize > windowSize {
			systemSize = windowSize
		}
		systemMessages = systemMessages[len(systemMessages)-systemSize:]

		contextSize := windowSize - systemSize
		if contextSize > 0 && len(messages) > contextSize {
			messages = messages[len(messages)-contextSize:]
		} else if contextSize <= 0 {
			messages = nil
		}
	}

	return systemMessages, messages
}

// statContextWindow 调用 statMessages + statTools 填充 ContextWindow 的 Statistic。
// statMessages 已包含 TotalDialogues 计算，无需重复。
func (mc *SessionModelContext) statContextWindow(window *iface.ContextWindow) {
	allMessages := window.GetMessages()
	stat := &window.Statistic

	// 按角色统计消息 + token 计算 + 对话轮次
	mc.statMessages(stat, allMessages)

	// 工具 token 统计
	mc.statTools(stat, window.Tools)
}

// statMessages 按角色统计消息数量和 token 数。
// Python: _stat_messages(stat, messages)
func (mc *SessionModelContext) statMessages(stat *iface.ContextStats, messages []llm_schema.BaseMessage) {
	stat.TotalMessages = len(messages)
	// Python: stat.total_dialogues = len(ContextUtils.find_all_dialogue_round(messages))
	stat.TotalDialogues = len(processor.FindAllDialogueRound(messages))

	// 按角色计数消息数量
	mc.countMessagesByRole(stat, messages)

	// 优先使用最后一条 AssistantMessage 的 usage_metadata.total_tokens。
	// 口径取 total_tokens（输入 + 输出）：本轮输出会在下一轮作为历史重新发给模型，
	// 「下一轮真实上下文占用」应把输出也算进去（2026-11-03 决策，对齐 Python
	// _stat_messages 的 total_tokens）。该口径只服务 context.usage 展示，不参与
	// 压缩判定——processor 通过 mc.TokenCounter() 自行计数。
	// 口径与 interface.ContextStats.StatMessages 保持一致（两处必须同改，
	// 否则 context.usage 与 ContextStats 会对同一条 usage 给出不同数字）。
	// Python: usage_tokens = self._get_last_assistant_usage_tokens(messages)
	// Python: 如果usage_tokens不为空则直接设置总Token数
	for i := len(messages) - 1; i >= 0; i-- {
		if !iface.HasValidUsageMetadata(messages[i]) {
			continue
		}
		if am, ok := messages[i].(*llm_schema.AssistantMessage); ok {
			stat.TotalTokens = am.UsageMetadata.TotalTokens
			return
		}
	}

	// 无 usage_metadata，逐条计算 token 并按角色累加
	mc.countMessagesTokensByRole(stat, messages)
}

// invalidateUsageIfAppendChangedPrefix 仅当追加同时改写了旧上下文时才作废用量基线。
// 纯追加是安全的：provider 基线描述的是那条 assistant 之前的累计输入，
// 其后的消息由 tokenizer 作为"尾部增量"另外计入。但上下文处理器可能重写已有缓冲区、
// 或 max_context_message_num 会把窗口整体前移，这两种情况下旧基线失效，必须打过期标记。
// Python: SessionModelContext._invalidate_usage_if_append_changed_retained_prefix()
func (mc *SessionModelContext) invalidateUsageIfAppendChangedPrefix(retained []llm_schema.BaseMessage) {
	current := mc.messageBuffer.GetBack(0, true)
	if retainedMessagePrefixPreserved(retained, current) {
		return
	}
	iface.InvalidateUsageMetadata(current)
}

// retainedMessagePrefixPreserved 判断旧消息是否仍是新列表的未改动前缀。
// 按 context_message_id 序列比较（Go 的接口值不保证可比，不能用指针同一性）。
func retainedMessagePrefixPreserved(previous, current []llm_schema.BaseMessage) bool {
	if len(current) < len(previous) {
		return false
	}
	for index := range previous {
		if GetContextMessageID(current[index]) != GetContextMessageID(previous[index]) {
			return false
		}
	}
	return true
}

// countMessagesByRole 按角色计数消息数量。
func (mc *SessionModelContext) countMessagesByRole(stat *iface.ContextStats, messages []llm_schema.BaseMessage) {
	for _, msg := range messages {
		switch msg.GetRole() {
		case llm_schema.RoleTypeSystem:
			stat.SystemMessages++
		case llm_schema.RoleTypeUser:
			stat.UserMessages++
		case llm_schema.RoleTypeAssistant:
			stat.AssistantMessages++
		case llm_schema.RoleTypeTool:
			stat.ToolMessages++
		}
	}
}

// countMessagesTokensByRole 逐条计算消息 token 并按角色累加。
func (mc *SessionModelContext) countMessagesTokensByRole(stat *iface.ContextStats, messages []llm_schema.BaseMessage) {
	var totalTokens int
	for _, msg := range messages {
		tokens := mc.countSingleMessageTokens(msg)
		totalTokens += tokens

		switch msg.GetRole() {
		case llm_schema.RoleTypeSystem:
			stat.SystemMessageTokens += tokens
		case llm_schema.RoleTypeUser:
			stat.UserMessageTokens += tokens
		case llm_schema.RoleTypeAssistant:
			stat.AssistantMessageTokens += tokens
		case llm_schema.RoleTypeTool:
			stat.ToolMessageTokens += tokens
		}
	}
	stat.TotalTokens = totalTokens
}

// statTools 统计工具 token 数。
func (mc *SessionModelContext) statTools(stat *iface.ContextStats, tools []schema.ToolInfoInterface) {
	if len(tools) == 0 {
		return
	}
	stat.Tools = len(tools)

	var toolTokens int
	for _, t := range tools {
		toolTokens += mc.countToolTokens(t)
	}
	stat.ToolTokens = toolTokens
	stat.TotalTokens += toolTokens
}

// countSingleMessageTokens 计算单条消息的 token 数。
// Python: SessionModelContext._count_single_message_tokens()
// 优先使用 CountMessages 计算单条消息 token，对齐 Python token_counter.count_messages。
// fallback 使用 len/3 向下取整，对齐 Python len//3。
func (mc *SessionModelContext) countSingleMessageTokens(msg llm_schema.BaseMessage) int {
	if mc.tokenCounter != nil {
		count, err := mc.tokenCounter.CountMessages([]llm_schema.BaseMessage{msg}, mc.resolveContextModelName())
		if err == nil {
			return count
		}
	}

	// 降级：字符数/3 向下取整，对齐 Python len//3
	content := msg.GetContent().Text()
	return len(content) / 3
}

// countToolTokens 计算单工具的 token 数。
// Python: SessionModelContext._count_tool_tokens()
// fallback 使用 json.Marshal 序列化整个 parameters dict + len/3 向下取整，对齐 Python json.dumps + len//3。
func (mc *SessionModelContext) countToolTokens(toolInfo schema.ToolInfoInterface) int {
	if mc.tokenCounter != nil {
		count, err := mc.tokenCounter.CountTools([]schema.ToolInfoInterface{toolInfo}, mc.resolveContextModelName())
		if err == nil {
			return count
		}
	}

	// 降级：拼接 name + description + json.dumps(parameters)，对齐 Python
	textContent := toolInfo.GetName()
	if toolInfo.GetDescription() != "" {
		textContent += toolInfo.GetDescription()
	}
	if toolInfo.GetParameters() != nil {
		if data, err := json.Marshal(toolInfo.GetParameters()); err == nil {
			textContent += string(data)
		}
	}
	return len(textContent) / 3
}

// countDialogueRounds 统计对话轮次数。
func (mc *SessionModelContext) countDialogueRounds(messages []llm_schema.BaseMessage) int {
	rounds := processor.FindAllDialogueRound(messages)
	return len(rounds)
}

// resolveContextModelName 从实例或选项解析模型名称。
// Python: _resolve_context_model_name(self, kwargs) -> kwargs.get("model_name") or self._model_name
// 优先使用 opts 中的 ModelName，回退到实例字段 mc.modelName
func (mc *SessionModelContext) resolveContextModelName(opts ...iface.Option) string {
	o := iface.NewProcessorOption(opts...)
	if o.ModelName != "" {
		return o.ModelName
	}
	if mc.modelName != "" {
		return mc.modelName
	}
	return ""
}

// resolveContextMax 解析最大上下文 token 数。
func (mc *SessionModelContext) resolveContextMax(opts ...iface.Option) int {
	return ResolveContextMax(mc.modelName, mc.contextWindowTokens, mc.modelContextWindowTokens)
}

// getModelFromSession 尝试从 sessionRef 获取 llm.Model 实例。
func (mc *SessionModelContext) getModelFromSession() *llm.Model {
	if mc.sessionRef == nil {
		return nil
	}
	// Session 不直接持有 Model，返回 nil
	// 实际 Model 通过 Processor 的 option 传入
	return nil
}

// buildActiveCompressionResult 构建主动压缩结果，对齐 Python _build_active_compression_result。
// 当 ReturnState=true 时，从 stateRecorder 历史记录中选取最终的压缩状态，
// 提取 state 和 compact_summary；否则只返回 result 字符串。
// historyStart 用于截取本次压缩产生的状态，对齐 Python: history[history_start:]
func (mc *SessionModelContext) buildActiveCompressionResult(result string, historyStart int, opts ...iface.CompressContextOption) *iface.CompressContextResult {
	compOpts := iface.NewCompressContextOptions(opts...)
	r := &iface.CompressContextResult{Result: result}

	if compOpts.ReturnState {
		// Python: _select_active_compression_result_state
		// 从本次压缩产生的历史记录中选取最后一个 status=completed 且有 compact_summary 的状态
		history := mc.stateRecorder.History()
		// 对齐 Python: active_history = history[history_start:] if history_start > 0 else history
		activeHistory := history
		if historyStart > 0 && historyStart < len(history) {
			activeHistory = history[historyStart:]
		}
		for i := len(activeHistory) - 1; i >= 0; i-- {
			state := activeHistory[i]
			if status, _ := state["status"].(string); status == "completed" {
				if cs, _ := state["compact_summary"].(string); cs != "" {
					r.State = state
					r.CompactSummary = cs
					return r
				}
			}
		}
		// 没有找到 completed+compact_summary，取最后一条
		if len(activeHistory) > 0 {
			r.State = activeHistory[len(activeHistory)-1]
			if cs, _ := r.State["compact_summary"].(string); cs != "" {
				r.CompactSummary = cs
			}
		}
	}

	return r
}

// recordFromEvent 从 ContextEvent 记录简要信息到日志。
func (r *ProcessorStateRecorder) recordFromEvent(event *iface.ContextEvent) {
	if event == nil {
		return
	}
	logger.Info(logComponent).
		Str("event_type", event.EventType).
		Int("messages_to_modify_count", len(event.MessagesToModify)).
		Str("compact_summary", event.CompactSummary).
		Msg("processor event")
}

// LastWindowAccessAt 返回上次窗口访问时间戳与是否已记录。
// Python: SessionModelContext.last_context_window_access_at()（forked offloader TTL 消费）
func (c *SessionModelContext) LastWindowAccessAt() (float64, bool) {
	c.windowAccessMu.Lock()
	defer c.windowAccessMu.Unlock()
	return c.windowAccessAt, c.windowAccessAtSet
}

// SetWindowAccessAt 写入本次窗口访问时间戳。
// Python: SessionModelContext.set_last_context_window_access_at()
func (c *SessionModelContext) SetWindowAccessAt(ts float64) {
	c.windowAccessMu.Lock()
	defer c.windowAccessMu.Unlock()
	c.windowAccessAt = ts
	c.windowAccessAtSet = true
}
