package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	commmem "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/memory"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
)

// 本文件承载会话级 adapter 分身。
//
// Python 的 JiuWenSwarmDeepAdapter 是双形态单类：根持有
//
//	self._session_adapters: dict[str, JiuWenSwarmDeepAdapter]
//
// 每个会话由 type(self)() 造一个 child 独享 DeepAgent（含自己的 rail 树、
// tool 表、reactAgent.context_engine）。根只做路由与模板持有；chat 与
// 会话态 RPC 在入口分流到 child，非会话态 RPC 在根上执行。
//
// 对应 Python: server/runtime/agent_adapter/interface_deep.py 的会话分身段，
// 见 _new_session_scoped_adapter（:2678）起。

// ──────────────────────────── 结构体 ────────────────────────────

// sessionAdapterGuard 会话级建/清理互斥锁，并记录等待者数量。
// Python: _session_adapter_locks[sid]（asyncio.Lock）
//
// 需要 waiters 是因为 Python 用 lock.locked() + lock._waiters 判断
// "是否有请求正在建/重载该 child"，Go 的 sync.Mutex 无内省能力。
// 语义一致：waiters > 0 即"有人在等"（spec §8 D-3）。
type sessionAdapterGuard struct {
	// mu 互斥锁本体
	mu sync.Mutex
	// waiters 等待者数量
	waiters int32
}

// sessionAdapterOptions getOrCreateSessionAdapter 的可选参数。
// Python 对应 _get_or_create_session_adapter 的关键字参数；本节只落
// reserve_activity，其余（model_name / pending_mcp_scan_names /
// history_before_request_id / external_harness_binding 等）随 7 组重建判据回填。
type sessionAdapterOptions struct {
	// ReserveActivity 是否把本次请求登记为该会话的在飞任务
	ReserveActivity bool
	// RequestID 在飞任务标识（ReserveActivity 为真时必填）
	RequestID string
	// ExternalHarnessBinding 外部 harness 绑定（非 nil 时走 external_harness 分支）
	// Python: :3829-3837 external_harness_binding
	ExternalHarnessBinding *ResolvedExternalHarnessBinding
	// HostExternalInput 宿主外部输入（安全边界发布路径）
	// Python: :3878 host_external_input=True
	HostExternalInput bool
	// PendingMcpScanNames + HasPendingMcpScanNames：chat.send reconcile 传入的
	// needed 集合（Python :3946 pending_mcp_scan_names；nil=字段缺省，非 nil 空
	// 集合=明确清空）。Has 标志区分两者——Python 用 set|None 单值表达。
	PendingMcpScanNames    map[string]bool
	HasPendingMcpScanNames bool
	// ModelName 请求模型名（Python reconcile_kwargs["model_name"]，:6352）。
	ModelName string
}

// sessionAdapterCache 会话级子适配器缓存。
// Python: interface_deep.py _session_adapters（:2126）+ _session_adapter_locks
// + _session_adapter_last_used
type sessionAdapterCache struct {
	// mu 保护以下全部字段
	mu sync.RWMutex
	// entries 会话标识 → 子适配器
	//
	// 元素类型是 AgentAdapter 而非 DeepAdapter：CodeAdapter 的 child 必须是
	// 完整的 *CodeAdapter（对齐 Python type(self)()），否则 code 专属的
	// 20+ 方法覆写会丢失、rails 静默降级成 deep 模式。
	entries map[string]AgentAdapter
	// guards 会话标识 → 建/清理互斥锁
	guards map[string]*sessionAdapterGuard
	// lastUsed 会话标识 → 最后使用时刻
	lastUsed map[string]time.Time
	// reload 标脏懒重载状态（Python :2129-2135 的五个实例字段收拢于此）
	reload sessionReloadState
}

// sessionAdapterReloadFailure 单会话懒重载失败台账条目。
// Python: _session_adapter_reload_failures[sid] = (version, monotonic, permission_delta)。
type sessionAdapterReloadFailure struct {
	// version 失败时对应的配置版本
	version int
	// failedAt 失败时刻（monotonic 语义）
	failedAt time.Time
	// permissionDelta 失败时是否伴随权限配置增量（A5 回填前恒 false）
	permissionDelta bool
}

// configFileStamp 磁盘配置文件身份戳。
// Python: _current_config_file_stamp（:11806-11814）→ (st_mtime_ns, st_size)。
type configFileStamp struct {
	// mtimeNs 文件修改时间（纳秒）
	mtimeNs int64
	// size 文件字节数
	size int64
}

// sessionReloadState 标脏懒重载状态。仅根 adapter 语义有意义；
// child 的 sessionAdapters 恒空，相关方法自然空转（Python 同构）。
type sessionReloadState struct {
	// mu 保护以下全部字段（Python 为 asyncio 单线程，Go 需显式互斥）
	mu sync.Mutex
	// configVersion 全局配置版本计数（每次标脏 +1）
	// Python: _session_adapter_config_version
	configVersion int
	// versions 各会话已应用的配置版本
	// Python: _session_adapter_versions
	versions map[string]int
	// reloadFailures 各会话懒重载失败台账（重试抑制用）
	// Python: _session_adapter_reload_failures
	reloadFailures map[string]sessionAdapterReloadFailure
	// pendingConfigBase 待重载配置快照（nil=无待重载）
	// Python: _pending_session_reload_config_base
	pendingConfigBase map[string]any
	// pendingConfigStamp 待重载对应的磁盘配置文件身份戳
	// Python: _pending_session_reload_config_stamp
	pendingConfigStamp *configFileStamp
	// pendingEnvOverrides 待重载环境变量增量
	// Python: _pending_session_reload_env_overrides
	pendingEnvOverrides map[string]any
	// pendingScopes 待重载作用域（nil=全量）
	// Python: _pending_session_reload_scopes
	pendingScopes map[string]struct{}
}

// sessionAdapterReloadEntry iterSessionAdaptersForReload 的返回条目。
type sessionAdapterReloadEntry struct {
	sid     string
	adapter AgentAdapter
}

// fanOutReloadToSessionAdapters 把配置重载级联到 live 子适配器。
// Python: _fan_out_reload_to_session_adapters（:13461-13536）
//
// child 上调用为 no-op（它不持有子适配器）。
//
// 语义（1:1 对齐上游）：
//   - 无 target_sid：search 域立即刷新小工具面（含在跑会话），模型/agent 全量
//     重载保持懒（标脏，请求边界再执行）；其余场景全部标脏。
//   - 有 target_sid：仅对该会话做守卫锁内串行单点重载。
func (d *DeepAdapter) fanOutReloadToSessionAdapters(
	ctx context.Context,
	configBase map[string]any,
	envOverrides map[string]any,
	targetSessionID string,
	reloadScopes []string,
) {
	if d.isSessionScoped {
		return
	}
	// Python: :13480-13485 无 target 且（空 scopes 或含 search）→ 立即刷新
	// 小工具面（refresh_paid_search_tool_for_runtime）；全量 agent/model 重载
	// 仍留给请求边界懒执行。
	targetSid := strings.TrimSpace(targetSessionID)
	if targetSid == "" {
		if len(reloadScopes) == 0 || containsScope(reloadScopes, "search") {
			for _, entry := range d.iterSessionAdaptersForReload("") {
				if ps, ok := entry.adapter.(interface{ syncPaidSearchToolForRuntime() }); ok {
					ps.syncPaidSearchToolForRuntime()
				}
			}
		}
		// Python: :13490-13491 smart_targets = self._coordinates_smart_permission_lifecycle(...)
		//         :13492-13494 target 为空时恒 mark_all_stale
		// ⤴️ A5：_coordinates_smart_permission_lifecycle 依赖权限隔离状态机，
		//    Go 侧未实施；target 为空时 Python 分支 mark_all_stale 恒真，跳过。
		d.markSessionAdaptersStaleForReload(configBase, envOverrides, reloadScopes)
		return
	}
	// Python: :13492-13494 有 target 时：
	//   mark_all_stale = smart_targets and (permission_delta or scopes=={"permissions"})
	// ⤴️ A5：smart_targets / permission_delta 均依赖权限隔离状态机，Go 侧未实施
	//    ⇒ smart_targets 恒 False ⇒ mark_all_stale 恒 False，直接走单点重载。
	d.reloadTargetSessionAdapter(ctx, configBase, envOverrides, targetSid, reloadScopes)
}

// iterSessionAdaptersForReload 枚举参与重载的 live 子适配器。
// Python: _iter_session_adapters_for_reload（:3304-3314）。
// target 为空 → 全部；非空 → 仅该会话（缺失返回空）。
func (d *DeepAdapter) iterSessionAdaptersForReload(targetSessionID string) []sessionAdapterReloadEntry {
	targetSid := strings.TrimSpace(targetSessionID)
	if targetSid == "" {
		entries := d.sessionAdapters.snapshotEntries()
		out := make([]sessionAdapterReloadEntry, 0, len(entries))
		for sid, adapter := range entries {
			out = append(out, sessionAdapterReloadEntry{sid: sid, adapter: adapter})
		}
		return out
	}
	sid := sessionAdapterKey(&targetSid)
	if adapter := d.sessionAdapters.get(sid); adapter != nil {
		return []sessionAdapterReloadEntry{{sid: sid, adapter: adapter}}
	}
	return nil
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// sessionAdapterIdleTTLSec 子适配器空闲淘汰阈值（秒）
	// Python: SESSION_ADAPTER_IDLE_TTL_SEC（:1882）
	sessionAdapterIdleTTLSec = 2 * 60 * 60
	// sessionAdapterEvictBatchSize 单次淘汰批次上限
	// Python: SESSION_ADAPTER_EVICT_BATCH_SIZE（:1883）
	sessionAdapterEvictBatchSize = 3
	// sessionAdapterReloadRetryInterval 懒重载失败后的重试抑制窗口
	// Python: SESSION_ADAPTER_RELOAD_RETRY_INTERVAL_SEC = 30.0（:1884）
	sessionAdapterReloadRetryInterval = 30 * time.Second
)

// ──────────────────────────── 非导出函数 ────────────────────────────
// newSessionAdapterCache 创建会话级缓存。
func newSessionAdapterCache() *sessionAdapterCache {
	return &sessionAdapterCache{
		entries:  map[string]AgentAdapter{},
		guards:   map[string]*sessionAdapterGuard{},
		lastUsed: map[string]time.Time{},
		reload: sessionReloadState{
			versions:       map[string]int{},
			reloadFailures: map[string]sessionAdapterReloadFailure{},
		},
	}
}

// sessionAdapterKey 归一化会话标识，空值回退 "default"。
// Python: interface_deep.py _session_adapter_key（:2469-2471）
func sessionAdapterKey(sessionID *string) string {
	sid := ""
	if sessionID != nil {
		sid = strings.TrimSpace(*sessionID)
	}
	if sid == "" {
		return "default"
	}
	return sid
}

// newSessionScopedAdapter 为一个会话造专属子适配器。
// Python: interface_deep.py _new_session_scoped_adapter（:2678-2698）
//
// 步骤：
//  1. 用工厂造同类新实例（type(self)()）
//  2. 标记为会话级子适配器
//  3. 继承父的共享依赖
func (d *DeepAdapter) newSessionScopedAdapter(sessionID string) (AgentAdapter, error) {
	// 步骤 1: type(self)() → CreateAdapter("harness", d.childMode)
	// Python: :2680 adapter = type(self)()
	if d.sessionChildFactory == nil {
		return nil, fmt.Errorf("sessionChildFactory 未注入，mode=%q", d.childMode)
	}
	child, err := d.sessionChildFactory()
	if err != nil {
		return nil, fmt.Errorf("创建会话子适配器失败: %w", err)
	}

	// 步骤 2: mark_as_session_scoped
	// Python: :2681 adapter.mark_as_session_scoped(session_id)
	child.MarkAsSessionScoped(sessionID)

	// 步骤 3: 继承父的共享依赖
	// Python: :2684-2697 七项（channel_id / cron / personal_context /
	// skill_manager / heartbeat / model_selection_can_access / 权限 notifier）。
	// Go 侧目前只有 skillManager 有等价字段与注入方法，其余六项见 spec §8 D-4。
	if d.skillManager != nil {
		if setter, ok := child.(interface{ SetSkillManager(*skill.SkillManager) }); ok {
			setter.SetSkillManager(d.skillManager)
		}
	}
	// 25.6 会话消息工具依赖：子适配器独占会话级请求执行，必须继承父的
	// mailbox 服务 provider，否则 ensureSessionMessageToolsRegistered 判不可用。
	if d.sessionMessageServiceProvider != nil {
		if setter, ok := child.(interface{ SetSessionMessageServiceProvider(func() any) }); ok {
			setter.SetSessionMessageServiceProvider(d.sessionMessageServiceProvider)
		}
	}
	// 25.8a：Go 侧 AgentConfigService 经 configLister 依赖注入（Python 在
	// _load_custom_subagents 内按 workspace_dir 直接构造），子适配器必须继承，
	// 否则会话级实例构建配置时读不到自定义子代理。
	if d.configLister != nil {
		if setter, ok := child.(interface{ SetConfigLister(AgentConfigLister) }); ok {
			setter.SetConfigLister(d.configLister)
		}
	}

	logger.Info(logComponent).
		Str("session_id", sessionID).
		Str("child_mode", d.childMode).
		Msg("session scoped adapter created")

	return child, nil
}

// getOrCreateSessionAdapter 取会话的子适配器，缺失则创建。
// Python: interface_deep.py _get_or_create_session_adapter（:3921-4434）
//
// 本节实现骨架：锁、命中复用、未命中创建、touch、登记在飞任务。
// 7 组重建判据留位后回填，见 spec §4.6。
func (d *DeepAdapter) getOrCreateSessionAdapter(
	ctx context.Context,
	sessionID string,
	opts sessionAdapterOptions,
) (AgentAdapter, error) {
	// 步骤 1: child 上直接返回自身
	// Python: :3941-3943
	if d.isSessionScoped {
		d.touchSessionAdapter(sessionID)
		return d, nil
	}

	// 步骤 2: 归一化
	// Python: :3945
	sid := sessionAdapterKey(&sessionID)

	// 步骤 3-4: 取该会话的锁并加锁
	// Python: :3949 lock = self._session_adapter_locks.setdefault(sid, asyncio.Lock())
	guard := d.sessionAdapters.guardFor(sid)
	atomic.AddInt32(&guard.waiters, 1)
	guard.mu.Lock()
	atomic.AddInt32(&guard.waiters, -1)
	defer guard.mu.Unlock()

	// 步骤 5: 已有 child
	// Python: :3951 existing = self._session_adapters.get(sid)
	existing := d.getCachedSessionAdapter(sid)

	// ⤴️ R-2 回填（15.18）：external harness binding 判据。
	// Python: :3969-4016。步骤对齐：双缺失时读持久化绑定；已有 child 与请求绑定
	// 一致性裁决（一致 pass / 深空切换 pass / 空闲重绑 cleanup+drop / 其余冲突）。
	externalBinding := opts.ExternalHarnessBinding
	if externalBinding == nil && existing == nil {
		if persisted, loadErr := LoadPersistedExternalHarnessBinding(sid); loadErr == nil &&
			persisted != nil && persisted.Kind == externalHarnessKind {
			externalBinding = persisted
			opts.ExternalHarnessBinding = persisted
		}
	}
	if existing != nil && externalBinding != nil {
		current := externalBindingOfChild(existing)
		requestedKind := externalBinding.Kind
		if requestedKind == deepAgentKind && current == nil {
			// Python: :3993-3994 pass
		} else if requestedKind == externalHarnessKind &&
			current != nil &&
			current.AgentTemplateName == externalBinding.AgentTemplateName &&
			current.ProviderName == externalBinding.ProviderName {
			// Python: :3995-3996 binding_unchanged pass
		} else if requestedKind == externalHarnessKind && current == nil &&
			!d.isSessionActive(sid) {
			// Python: :3997-4005 can_rebind_idle_child → cleanup + drop cache。
			// 偏差（登记 D-18-11）：Go 子适配器无 cleanup() 对应物（Python 清理
			// instance/rails；Go 侧实例生命周期由 evict 承担），此处仅摘缓存条目。
			d.dropSessionAdapterCacheEntry(sid, false, false)
			existing = nil
		} else {
			return nil, &ExternalHarnessBindingError{
				Message: "当前 session child 的运行时与请求不一致；请新建会话后切换专家或运行时",
			}
		}
	}

	// 步骤 6: ★ 7 组重建判据（本节全部留位，回填时按上游原序插入本处）
	//   ⤵️ R-1 cron 执行配方变化            Python :3953-3970
	//   ⤵️ R-2 external harness binding 变化 Python :3974-4003
	//   ⤵️ R-3 MoA 快照指纹变化              Python :4183-4195
	//   ⤵️ R-4 权限隔离未完成                Python :4199-4212
	//   R-5 tool_retrieval 开关翻转（✅ 9.11b 回填）
	//   Python: :4143-4164——优化开关与本会话冻结的披露画像不一致（开↔关任一
	//   方向）时中途状态手术无法在两套披露系统间保证干净交接，重建会话
	//   adapter（重建后重读 config 并从磁盘恢复会话上下文）。非 external
	//   harness 绑定的 child 才走本判据。
	if existing != nil && externalBinding == nil && d.toolRetrievalFlipPendingOfChild(existing) {
		logger.Info(logComponent).
			Str("event_type", "tool_retrieval_flip_rebuild").
			Str("session_id", sid).
			Msg("[JiuWenSwarmDeepAdapter] rebuilding session adapter for tool retrieval enable")
		d.dropSessionAdapterCacheEntry(sid, false, false)
		existing = nil
	}
	//   ⤵️ R-6 首次 MCP reconcile 需替换     Python :4124-4158
	//   ⤵️ R-7 模型选择变更                  Python :4046-4182

	//   R-6 首次 MCP reconcile 需替换（✅ 本批回填）
	//   Python: :4155-4215——已有 child 且本次是首次 reconcile（requested 非 nil
	//   且 child 未标记 reconcile started）且技能检索会话启用时：冻结 MCP 扫描集
	//   与请求不一致、或模型画像不匹配 → 重建未使用的 session child（重建后以
	//   正确集合装配）。仅非 external harness 绑定的 child 走本判据；stub/fake
	//   等价物不实现 mcpChildProfile 能力面则跳过（同 reconcileTarget 语义）。
	if existing != nil && externalBinding == nil {
		if child, ok := existing.(mcpChildProfile); ok &&
			opts.HasPendingMcpScanNames && !child.ReconcileStarted() && child.SkillRetrievalEnabled() {
			frozen := nameSetOf(child.FrozenMcpScanNames())
			if !nameSetsEqual(frozen, opts.PendingMcpScanNames) ||
				!child.SkillRetrievalProfileMatches(opts.ModelName) {
				logger.Info(logComponent).
					Str("event_type", "mcp_reconcile_rebuild").
					Str("session_id", sid).
					Msg("[JiuWenSwarmDeepAdapter] replacing unused session adapter before first MCP reconcile")
				// D-18-11 同款：Go 子适配器无 cleanup() 对应物（实例生命周期由
				// evict 承担），仅摘缓存条目。
				d.dropSessionAdapterCacheEntry(sid, false, false)
				existing = nil
			}
		}
	}

	// 步骤 7: 命中则复用
	// Python: :4234-4250（MCP 快照声明 + 懒重载 + touch + 登记在飞任务）
	// ⤵️ R-6 的 _reload_session_adapter_if_stale 依赖热重载链路（R-5 段既有）。
	if existing != nil {
		// Python: :4235-4240 —— requested 非 nil 时首个 reconcile 调用方在会话
		// 锁内认领 immutable first-chat 快照；并发后续 reconcile 只做 live 增删，
		// 不能把 child 从首调用方脚下拆掉。
		if opts.HasPendingMcpScanNames {
			// Python: :4235-4240 —— requested 非 nil 时首个 reconcile 调用方在会话
			// 锁内认领 immutable first-chat 快照；并发后续 reconcile 只做 live 增删，
			// 不能把 child 从首调用方脚下拆掉。
			if child, ok := existing.(mcpChildProfile); ok {
				child.MarkReconcileStarted()
			}
		}
		// Python: :4241-4246 命中复用前先做请求边界懒重载（落后全局配置版本才执行）
		d.reloadSessionAdapterIfStale(ctx, sid, existing, opts.HostExternalInput, false)
		d.touchSessionAdapter(sid)
		if opts.ReserveActivity {
			d.registerSessionAgentTask(sid, opts.RequestID)
		}
		return existing, nil
	}

	// 步骤 8: 造新 child
	// Python: :4253 adapter = self._new_session_scoped_adapter(sid)
	child, err := d.newSessionScopedAdapter(sid)
	if err != nil {
		return nil, err
	}

	// 步骤 9: 让 child 建自己的 DeepAgent（含自己的 rail 树与 context engine）
	// Python: :4310 await adapter.create_instance(config, mode=..., sub_mode=...)
	// R-2 回填（15.18）：external_harness 分支（Python :4254-4282）——只装 binding
	// 不建 instance，随后持久化不可变绑定；与普通 CreateInstance 互斥。
	if opts.ExternalHarnessBinding != nil && opts.ExternalHarnessBinding.Kind == externalHarnessKind {
		typedChild, ok := child.(*DeepAdapter)
		if !ok {
			return nil, fmt.Errorf("external harness 会话子适配器类型不符: %T", child)
		}
		typed := opts.ExternalHarnessBinding
		typedChild.externalHarnessBinding = typed
		typedChild.externalHarnessState = &ExternalHarnessSessionState{
			Binding:         typed,
			ParentSessionID: sid,
		}
		if err := PersistExternalHarnessBinding(sid, typed); err != nil {
			return nil, err
		}
	} else if err := func() error {
		cfg := d.instanceOverridesSnapshot()
		// Python: :4310 await adapter.create_instance(config, mode=..., sub_mode=...)
		// child 不接收 agent_definition：声明式定义固化在根上，child 继承根的装配结果
		if err := child.CreateInstance(ctx, cfg, d.mode, d.subMode, nil); err != nil {
			return fmt.Errorf("会话子适配器 CreateInstance 失败: %w", err)
		}
		return nil
	}(); err != nil {
		return nil, err
	}

	// 步骤 10-11: 入缓存并 touch
	// Python: :4260 self._session_adapters[sid] = adapter / :4419 touch
	d.sessionAdapters.remember(sid, child)
	// Python: :4356-4361 新建 child 也用模板配置，接受输入前先应用待重载的
	// 全局配置（freshly_built=True）。restoring_permission 分支（Python :4404）
	// ⤴️ A5：依赖权限隔离恢复链，Go 侧未实施，留位回填。
	d.reloadSessionAdapterIfStale(ctx, sid, child, opts.HostExternalInput, true)
	d.touchSessionAdapter(sid)

	// 步骤 12: 登记在飞任务
	// Python: :4431 adapter._register_session_agent_task(sid)
	if opts.ReserveActivity {
		d.registerSessionAgentTask(sid, opts.RequestID)
	}
	return child, nil
}

// touchSessionAdapter 刷新最后使用时刻。
// Python: interface_deep.py _touch_session_adapter（:3316-3317）
func (d *DeepAdapter) touchSessionAdapter(sessionID string) {
	d.sessionAdapters.touch(sessionAdapterKey(&sessionID))
}

// getCachedSessionAdapter 取缓存的子适配器（不存在返回 nil）。
// Python: interface_deep.py _get_cached_session_adapter（:3254-3256）
func (d *DeepAdapter) getCachedSessionAdapter(sessionID string) AgentAdapter {
	return d.sessionAdapters.get(sessionAdapterKey(&sessionID))
}

// CachedSessionAdapter 取该会话当前的子适配器（不存在返回 nil）。
// Python: interface_deep.py _get_cached_session_adapter（:3254）
//
// 导出仅为诊断与集成测试：会话分身后，模型缓存、rail 表等运行时状态
// 挂在 child 的 DeepAdapter 上（不在它的 DeepAgent 上，Python 同理——
// agent-core 的 DeepAgent 没有 _model_cache），验证"热重载是否推到 live
// 会话"只能从这一层取。
func (d *DeepAdapter) CachedSessionAdapter(sessionID string) AgentAdapter {
	return d.getCachedSessionAdapter(sessionID)
}

// dropSessionAdapterCacheEntry 从缓存移除并可选删除运行时文件。
// Python: interface_deep.py _drop_session_adapter_cache_entry（:3340-3361）
func (d *DeepAdapter) dropSessionAdapterCacheEntry(
	sessionID string,
	removeLock bool,
	removeRuntimeState bool,
) {
	d.sessionAdapters.drop(sessionID, removeLock, removeRuntimeState)
}

// CleanupSessionAdapter 释放某会话的子适配器，返回是否真的释放了。
// Python: interface_deep.py cleanup_session_adapter（:3642-3755）
//
// 守卫链对齐上游：心跳保留 → child 自身分支 → 锁忙 → 活跃/执行中 →
// 真释放 → 修剪空锁。
func (d *DeepAdapter) CleanupSessionAdapter(sessionID string) bool {
	sid := sessionAdapterKey(&sessionID)

	// 步骤 1: 心跳保留
	// Python: :3650-3656 if heartbeat_service.should_retain_session(sid): return False
	// ⤵️ heartbeatService 在 Go 侧尚未落地，见 spec §8 D-9。

	// 步骤 2: child 自身
	// Python: :3658-3667
	if d.isSessionScoped {
		if d.parentSessionID != sid {
			return false
		}
		if d.isSessionActive(sid) {
			return false
		}
		_ = d.Cleanup()
		clearSubagentProgressBatch(sid)
		return true
	}

	// 步骤 3: 锁被持有或有等待者 → 不清（等请求方自己收尾）
	// Python: :3668-3690
	if guard, ok := d.sessionAdapters.guardOf(sid); ok {
		if atomic.LoadInt32(&guard.waiters) > 0 || guard.isLocked() {
			return false
		}
	}

	// 步骤 4: 加锁后判定（用闭包限定解锁范围，避免多返回点漏解锁）
	guard := d.sessionAdapters.guardFor(sid)
	cleaned := func() bool {
		guard.mu.Lock()
		defer guard.mu.Unlock()

		child := d.sessionAdapters.get(sid)
		if child == nil {
			d.sessionAdapters.drop(sid, true, false)
			return false
		}

		// 步骤 5: 三条守卫（活跃 / 执行中 / 权限 owner）
		// Python: :3700-3730
		if deepChild, ok := child.(*DeepAdapter); ok {
			if deepChild.isSessionActive(sid) {
				return false
			}
		}

		// 步骤 6: 真释放
		// Python: :3728 await adapter.cleanup()
		if err := child.Cleanup(); err != nil {
			logger.Warn(logComponent).Err(err).Str("session_id", sid).
				Msg("session adapter cleanup failed")
			return false
		}
		d.sessionAdapters.drop(sid, false, false)
		return true
	}()

	// 步骤 7: 锁空闲则修剪
	// Python: :3742-3755
	d.sessionAdapters.pruneGuardIfIdle(sid, guard)

	if !cleaned {
		return false
	}

	clearSubagentProgressBatch(sid)
	logger.Info(logComponent).Str("session_id", sid).
		Msg("session scoped DeepAgent removed")
	return true
}

// evictIdleSessionAdapters 淘汰空闲超时的子适配器。
// Python: interface_deep.py _evict_idle_session_adapters（:3591-3618）
func (d *DeepAdapter) evictIdleSessionAdapters(_ context.Context) {
	// 步骤 1: child 上不淘汰
	// Python: :3592
	if d.isSessionScoped {
		return
	}

	now := time.Now()
	evicted := 0
	for _, sid := range d.sessionAdapters.sessionIDs() {
		// 步骤 2a: 批次上限
		// Python: :3598
		if evicted >= sessionAdapterEvictBatchSize {
			break
		}
		// 步骤 2b: TTL 未到
		// Python: :3600
		lastUsed, _ := d.sessionAdapters.lastUsedOf(sid)
		if now.Sub(lastUsed) < sessionAdapterIdleTTLSec*time.Second {
			continue
		}
		// 步骤 2c: 会话子适配器仍占用子代理槽位 → 跳过
		// Python: :3602-3603 adapter = self._session_adapters.get(sid)
		adapter := d.sessionAdapters.get(sid)
		if adapter != nil && sessionHasLiveSubagentRuntime(adapter, sid) {
			continue
		}
		// 步骤 2d: 锁被持有或有等待者 → 跳过
		// Python: :3604-3608
		if guard, ok := d.sessionAdapters.guardOf(sid); ok {
			if atomic.LoadInt32(&guard.waiters) > 0 || guard.isLocked() {
				continue
			}
		}
		// 步骤 2e: 常驻子代理尚在的会话不做 idle 回收（issue #3625：
		// TTL 淘汰会连带 cancel_all 杀掉 idle/running 子代理）
		// Python: :3614-3616
		if d.sessionHasLiveSubagents(sid) {
			continue
		}
		// 步骤 2f: 真淘汰
		// Python: :3618 if await self.cleanup_session_adapter(sid): evicted += 1
		if d.CleanupSessionAdapter(sid) {
			evicted++
		}
	}
}

// sessionHasLiveSubagentRuntime 该会话是否仍占用子代理槽位。
// Python: interface_deep.py _session_has_live_subagent_runtime（:3320-3338）
func sessionHasLiveSubagentRuntime(adapter AgentAdapter, sessionID string) bool {
	if adapter == nil {
		return false
	}
	deepAgent := adapter.GetLiveSessionInstance(sessionID)
	if deepAgent == nil {
		return false
	}
	control := deepAgent.GetSubagentControl(sessionID)
	if control == nil {
		return false
	}
	return control.Capacity()["used"] > 0
}

// sessionHasLiveSubagents 该会话是否仍有常驻子代理。
// Python: interface_deep.py _session_has_live_subagents（:3621-3640）
func (d *DeepAdapter) sessionHasLiveSubagents(sessionID string) bool {
	adapter := d.sessionAdapters.get(sessionID)
	if adapter == nil {
		return false
	}
	deepAgent := adapter.GetLiveSessionInstance(sessionID)
	if deepAgent == nil {
		return false
	}
	control := deepAgent.GetSubagentControl(sessionID)
	if control == nil {
		return false
	}
	return len(control.ListLive()) > 0
}

// registerSessionAgentTask 登记该会话的一个在飞请求。
// Python: interface_deep.py _register_session_agent_task（:4869-4876）
//
// Python 记录 asyncio.current_task()；Go 无 task 对象，改记请求标识，
// 语义等价："有未完成请求" ⇔ "有未 done 的 task"（spec §8 D-5）。
func (d *DeepAdapter) registerSessionAgentTask(sessionID, requestID string) {
	if requestID == "" {
		return
	}
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	if d.sessionAgentTasks == nil {
		d.sessionAgentTasks = map[string]map[string]struct{}{}
	}
	if d.sessionAgentTasks[sessionID] == nil {
		d.sessionAgentTasks[sessionID] = map[string]struct{}{}
	}
	d.sessionAgentTasks[sessionID][requestID] = struct{}{}
}

// unregisterSessionAgentTask 注销在飞请求。
// Python: interface_deep.py _unregister_session_agent_task（:4878-4890）
func (d *DeepAdapter) unregisterSessionAgentTask(sessionID, requestID string) {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	if bucket := d.sessionAgentTasks[sessionID]; bucket != nil {
		delete(bucket, requestID)
		if len(bucket) == 0 {
			delete(d.sessionAgentTasks, sessionID)
		}
	}
}

// hasRegisteredSessionTasks 该会话是否有在飞请求。
// Python: interface_deep.py _session_has_registered_tasks（:4601-4603）
func (d *DeepAdapter) hasRegisteredSessionTasks(sessionID string) bool {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	return len(d.sessionAgentTasks[sessionID]) > 0
}

// instanceOverridesSnapshot 取 instanceOverrides 的安全拷贝（克隆用）。
// Python: create_instance 的 config 入参（dict(self._instance_overrides)）
func (d *DeepAdapter) instanceOverridesSnapshot() map[string]any {
	out := make(map[string]any, len(d.instanceOverrides))
	for k, v := range d.instanceOverrides {
		out[k] = v
	}
	return out
}

// ──────────────────────────── 缓存自身方法 ────────────────────────────

// guardFor 取或创建该会话的互斥锁。
func (c *sessionAdapterCache) guardFor(sid string) *sessionAdapterGuard {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.guards[sid]; ok {
		return g
	}
	g := &sessionAdapterGuard{}
	c.guards[sid] = g
	return g
}

// guardOf 取该会话的互斥锁（不存在返回 false）。
func (c *sessionAdapterCache) guardOf(sid string) (*sessionAdapterGuard, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	g, ok := c.guards[sid]
	return g, ok
}

// isLocked 该锁是否正被持有（TryLock 探测）。
func (g *sessionAdapterGuard) isLocked() bool {
	if g.mu.TryLock() {
		g.mu.Unlock()
		return false
	}
	return true
}

// pruneGuardIfIdle 锁空闲且无人等待时移除。
// Python: :3750-3755 _is_session_lock_idle + pop
//
// 注意锁顺序：isLocked() 用 TryLock 探测，必须在持有 c.mu 之外做，
// 否则与 getOrCreateSessionAdapter（先拿 guard 再拿 c.mu）构成反向顺序。
func (c *sessionAdapterCache) pruneGuardIfIdle(sid string, guard *sessionAdapterGuard) {
	if atomic.LoadInt32(&guard.waiters) > 0 || guard.isLocked() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.guards[sid] != guard {
		return
	}
	delete(c.guards, sid)
}

// remember 记住某会话的子适配器。
func (c *sessionAdapterCache) remember(sid string, adapter AgentAdapter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[sid] = adapter
	c.lastUsed[sid] = time.Now()
}

// get 取某会话的子适配器（不存在返回 nil）。
func (c *sessionAdapterCache) get(sid string) AgentAdapter {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.entries[sid]
}

// has 判断某会话是否有子适配器。
func (c *sessionAdapterCache) has(sid string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.entries[sid]
	return ok
}

// hasGuard 判断某会话是否有锁（锁也算运行时占用）。
// Python: has_session_runtime 的 _session_adapter_locks 分支（:4572）
func (c *sessionAdapterCache) hasGuard(sid string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.guards[sid]
	return ok
}

// touch 刷新最后使用时刻（不创建条目）。
func (c *sessionAdapterCache) touch(sid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[sid]; ok {
		c.lastUsed[sid] = time.Now()
	}
}

// forget 移除某会话的子适配器（保留锁与文件）。
func (c *sessionAdapterCache) forget(sid string) {
	c.drop(sid, false, false)
}

// drop 移除条目，按参数决定是否一并删锁与运行时文件。
// Python: :3340-3361 _drop_session_adapter_cache_entry
func (c *sessionAdapterCache) drop(sid string, removeLock bool, removeRuntimeState bool) {
	c.mu.Lock()
	delete(c.entries, sid)
	if removeLock {
		delete(c.guards, sid)
	}
	delete(c.lastUsed, sid)
	c.mu.Unlock()

	// Python: :3351-3352 懒重载状态同步清理（版本 + 失败台账）
	c.reload.mu.Lock()
	delete(c.reload.versions, sid)
	delete(c.reload.reloadFailures, sid)
	c.reload.mu.Unlock()

	if !removeRuntimeState {
		return
	}
	// ⤵️ D-8：Python 同时删 get_runtime_state_path(sid) 与
	// _skill_retrieval_profile_path(sid)。前者是
	// <config_dir>/runtime_state/<sid>.yaml（jiuwenswarm/common/utils.py:1758-1765），
	// per-session 一文件。
	//
	// Go 现状与之不同：runtime_prompt_rail.WriteRuntimeStateYAML 写的是
	// <configDir>/runtime_state.yaml（runtime_prompt_rail.go:348），**全进程共用一个
	// 单文件、不分 session**。因此这里无对应文件可删，删了也不是同一个东西。
	// 本批只清内存缓存，不做文件删除。回填条件：Go 侧改为 per-session 路径
	// （<configDir>/runtime_state/<sid>.yaml）后一并实现删除与迁移。
}

// cleanup 移除并报告是否清到了东西（历史入口，等价于 drop 且不删锁）。
func (c *sessionAdapterCache) cleanup(sid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.entries[sid]
	delete(c.entries, sid)
	delete(c.lastUsed, sid)
	return ok
}

// sessionIDs 当前缓存的会话标识快照。
func (c *sessionAdapterCache) sessionIDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.entries))
	for sid := range c.entries {
		out = append(out, sid)
	}
	return out
}

// snapshotEntries 当前缓存的（会话标识 → 子适配器）快照。
// Python: list(self._session_adapters.items())。
func (c *sessionAdapterCache) snapshotEntries() map[string]AgentAdapter {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]AgentAdapter, len(c.entries))
	for sid, adapter := range c.entries {
		out[sid] = adapter
	}
	return out
}

// lastUsedOf 取该会话最后使用时刻。
func (c *sessionAdapterCache) lastUsedOf(sid string) (time.Time, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.lastUsed[sid]
	return t, ok
}

// count 当前缓存的会话数。
func (c *sessionAdapterCache) count() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// markIdleForTest 把 lastUsed 拨回指定秒数前（仅测试用）。
func (c *sessionAdapterCache) markIdleForTest(sid string, secondsAgo int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastUsed[sid] = time.Now().Add(-time.Duration(secondsAgo) * time.Second)
}

// isAttachOnlySubscription 请求是否为团队会话的被动订阅。
// Python: interface_deep.py _is_attach_only_subscription（:355-367）
//
// 被动订阅不提交输入、不跑模型，因此不占活跃计数、不登记在飞任务；
// 否则长生命周期的订阅会让会话永远显示"执行中"，挡住模型切换。
//
// 入参用 json.RawMessage 而非 map：req.Params 就是这个类型（schema/agent.go:35）。
// 键名来源 runtime/request.go:79 TeamAttachOnlyParam（不 import runtime 以避免
// adapter→runtime 的额外依赖）。
func isAttachOnlySubscription(raw json.RawMessage) bool {
	params := parseParams(raw)
	attachOnly, ok := params["team_attach_only"].(bool)
	return ok && attachOnly
}

// streamThroughChild 把 child 的流转接出来，并在流结束后淘汰空闲 child。
// Python: process_message_stream_impl 的 finally（:18978-18983）
//
// Go 无法在返回 channel 后用 defer（函数已返回），故用转接 goroutine：
// 源流读完 → 关闭外层 → 淘汰空闲 → 注销在飞任务。
func (d *DeepAdapter) streamThroughChild(
	ctx context.Context,
	sid string,
	requestID string,
	start func() (<-chan *schema.AgentResponseChunk, error),
) (<-chan *schema.AgentResponseChunk, error) {
	src, err := start()
	if err != nil {
		return nil, err
	}
	out := make(chan *schema.AgentResponseChunk, 64)
	go func() {
		defer close(out)
		defer d.unregisterSessionAgentTask(sid, requestID)
		defer d.evictIdleSessionAdapters(context.Background())
		for chunk := range src {
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// DispatchGoalControl goal 控制面。
// Python: interface_deep.py dispatch_goal_control（:17744，分流头 :17775）
//
// 方法体归 10.3.27；10.3.28f 只保证分流结构完整（spec DEC-10）。
func (d *DeepAdapter) DispatchGoalControl(
	ctx context.Context,
	sessionID, action, objective string,
	overwriteConfirmed bool,
	tokenBudget, maxAttempts int,
) (map[string]any, error) {
	// 分流头
	// Python: :17775-17786
	if !d.isSessionScoped {
		sid := sessionAdapterKey(&sessionID)
		child, err := d.getOrCreateSessionAdapter(ctx, sid, sessionAdapterOptions{})
		if err != nil {
			return nil, err
		}
		defer d.evictIdleSessionAdapters(ctx)
		if g, ok := child.(interface {
			DispatchGoalControl(context.Context, string, string, string, bool, int, int) (map[string]any, error)
		}); ok {
			return g.DispatchGoalControl(ctx, sessionID, action, objective, overwriteConfirmed, tokenBudget, maxAttempts)
		}
		return nil, errors.New("session child does not expose DispatchGoalControl")
	}
	return d.dispatchGoalControl(ctx, sessionID, action, objective, overwriteConfirmed, tokenBudget, maxAttempts)
}

// GetContextUsageEvent 取上下文用量事件。
// Python: interface_deep.py get_context_usage_event（:22060，分流头 :22067）
//
// 方法体归后续章节；本批只保证分流结构完整。
func (d *DeepAdapter) GetContextUsageEvent(sessionID, requestID string) (map[string]any, error) {
	// 分流头
	// Python: :22067-22075
	if !d.isSessionScoped {
		sid := sessionAdapterKey(&sessionID)
		child, err := d.getOrCreateSessionAdapter(context.Background(), sid, sessionAdapterOptions{})
		if err != nil {
			return nil, err
		}
		defer d.evictIdleSessionAdapters(context.Background())
		if g, ok := child.(interface {
			GetContextUsageEvent(string, string) (map[string]any, error)
		}); ok {
			return g.GetContextUsageEvent(sessionID, requestID)
		}
		return nil, nil
	}
	return nil, nil
}

// GenerateBtwAnswer 单轮旁路问答。
// Python: interface_deep.py generate_btw_answer（:22433，分流头 :22451）
//
// 方法体归后续章节；本批只保证分流结构完整。
func (d *DeepAdapter) GenerateBtwAnswer(ctx context.Context, sessionID, question string) (map[string]any, error) {
	// 分流头
	// Python: :22451-22459
	if !d.isSessionScoped {
		sid := sessionAdapterKey(&sessionID)
		child, err := d.getOrCreateSessionAdapter(ctx, sid, sessionAdapterOptions{})
		if err != nil {
			return nil, err
		}
		defer d.evictIdleSessionAdapters(ctx)
		if g, ok := child.(interface {
			GenerateBtwAnswer(context.Context, string, string) (map[string]any, error)
		}); ok {
			return g.GenerateBtwAnswer(ctx, sessionID, question)
		}
		return map[string]any{"status": "failed"}, errors.New("btw answer not implemented")
	}
	return map[string]any{"status": "failed"}, errors.New("btw answer not implemented")
}

// ──────────────────────────── 根 instance 惰建 ────────────────────────────

// skipOwnInstanceBuild 本次 create_instance 是否应跳过建立 DeepAgent。
// Python: interface_deep.py _skip_own_instance_build（:12727-12742）
//
// 根只做 router 与 template holder：chat 每轮都跑在 child 上，
// 给根也建一份会双倍工具注册、双倍 rail 装配、双倍 ensure_initialized、
// 双倍 MCP 注册，全都挂在关键路径上。根的 DeepAgent 改由 EnsureInstance 惰建。
func (d *DeepAdapter) skipOwnInstanceBuild() bool {
	return !d.isSessionScoped && !d.rootInstanceRequested
}

// EnsureInstance 返回根的 DeepAgent，首次调用时惰建。
// Python: interface_deep.py ensure_instance（:12809-12845）
//
// child 一定已有 instance；根在需要句柄的非 chat RPC 上才建。
//
// # 当前调用方（10.3.28f 收口时点）
//
// 生产：`DeepAdapter.SwitchMode`（plan 状态机 → planStateStore.SwitchPlanMode
// → 本方法）。分身后它在 **child** 上调，child 已有 instance，走步骤 1 快速返回，
// 不会触发重建。
//
// 上游保留本方法的另外三类用途在 Go 侧尚无调用方，待相应能力落地后接入：
// ① harness 打包（`subagent_harness` 之类需要 DeepAgent 句柄的入口）；
// ② rail 热开关（ACL / evolution 等按需装卸 rail 的 RPC）；
// ③ 会话 fork（fork 前需取父 agent 句柄）。
// 这些路径落地时直接从本方法取句柄即可，无需再改接口（已在 AgentAdapter 上）。
func (d *DeepAdapter) EnsureInstance(ctx context.Context) (*harness.DeepAgent, error) {
	// 步骤 1: 已有则直接返回（持锁读，避免与 CreateInstance 的写并发）
	// Python: :12823-12824 的快速路径
	//
	// Python 的 asyncio 单线程让这处无锁读是安全的；Go 里 d.instance 由
	// CreateInstance 写入，必须先取锁（race detector 已实证）。
	d.rootInstanceMu.Lock()
	if d.instance != nil {
		inst := d.instance
		d.rootInstanceMu.Unlock()
		return inst, nil
	}

	// 步骤 2: 惰建（锁已持有）
	// Python: :12826-12828 if self._root_instance_lock is None: ... async with
	defer d.rootInstanceMu.Unlock()

	// 步骤 3: 标记已请求（让 create_instance 不再早退）
	// Python: :12833 self._root_instance_requested = True
	d.rootInstanceRequested = true

	mode := d.sessionInstanceMode
	if mode == "" {
		mode = d.mode
	}
	if mode == "" {
		mode = "agent"
	}
	logger.Info(logComponent).
		Str("mode", mode).
		Str("sub_mode", d.sessionInstanceSubMode).
		Msg("building root DeepAgent on demand")

	// 步骤 4: 复用 create_instance
	// Python: :12838-12843
	if err := d.CreateInstance(ctx, d.sessionInstanceConfig, mode, d.sessionInstanceSubMode,
		d.sessionInstanceAgentDefinition); err != nil {
		// 建失败要撤销标记，否则下次 create_instance 会跳过且 instance 永远为空
		d.rootInstanceRequested = false
		return nil, err
	}
	return d.instance, nil
}

// applyReloadConfigSnapshot 推进本适配器缓存的 config 快照。
// Python: _apply_reload_config_snapshot（:13372）
//
// 只做快照推进，不重建模型、不动 instance：根没有 DeepAgent 时
// 也需要这一步，否则之后为 child 建 instance 时用的还是旧配置。
func (d *DeepAdapter) applyReloadConfigSnapshot(configBase map[string]any, envOverrides map[string]any) error {
	// 步骤 1: configBase 为空则从磁盘读
	// Python: config_base is None → get_config()
	if configBase == nil {
		cfg, err := config.New("", config.WithNormalize(config.NormalizeConfig))
		if err != nil {
			return fmt.Errorf("创建配置管理器失败: %w", err)
		}
		loaded, err := cfg.Load()
		if err != nil {
			return fmt.Errorf("加载配置失败: %w", err)
		}
		configBase = loaded
	} else {
		// Python: resolve_env_vars(config_base)
		// 与 ReloadAgentConfig 主体一致：第二参是 DecryptFunc 而非 env 覆盖。
		configBase = config.ResolveEnvVars(configBase, nil).(map[string]any)
	}

	// 步骤 2: 清进程级缓存
	// Python: clear_config_cache()
	commmem.ClearConfigCache()
	commmem.ClearMemoryManagerCache()

	// 步骤 3: 取 react 段并发布快照
	// Python: config = self._config_cache.copy() 前的一步
	newCache := make(map[string]any)
	if reactRaw, ok := configBase["react"]; ok {
		if reactMap, ok := reactRaw.(map[string]any); ok {
			for k, v := range reactMap {
				newCache[k] = v
			}
		}
	}
	d.setConfigSnapshots(newCache, configBase)
	d.refreshMultimodalConfigs(configBase)
	return nil
}

// currentConfigFileStamp 读取磁盘配置文件身份戳（mtime 纳秒 + 字节数）。
// Python: _current_config_file_stamp（:11806-11814）——OSError → None。
func currentConfigFileStamp() *configFileStamp {
	info, err := os.Stat(pathutil.ConfigFile())
	if err != nil {
		return nil
	}
	return &configFileStamp{mtimeNs: info.ModTime().UnixNano(), size: info.Size()}
}

// markSessionAdaptersStaleForReload 把所有 live 子适配器标记为待懒重载。
// Python: _mark_session_adapters_stale_for_reload（:3365-3413）。
func (d *DeepAdapter) markSessionAdaptersStaleForReload(
	configBase map[string]any,
	envOverrides map[string]any,
	reloadScopes []string,
) {
	st := &d.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	// Python: :3369-3389 permission_notification 分支——遍历 child 判定
	// _uses_smart_permission_lifecycle / _is_permission_only_reload，把已跟上
	// 版本的纯权限会话直接对齐新版本，避免旧权限更新被"误认为已应用"。
	// ⤴️ A5：两个判定助手依赖权限隔离状态机，Go 侧未实施 ⇒ permission_only_children
	//    恒空，此分支整体留位回填（Python :3370-3389）。
	// Python: :3395 版本 +1
	st.configVersion++
	// Python: :3396-3403 快照待重载载荷（deepcopy 语义）
	st.pendingConfigBase = copyAnyMap(configBase)
	st.pendingConfigStamp = currentConfigFileStamp()
	st.pendingEnvOverrides = copyAnyMap(envOverrides)
	if len(reloadScopes) > 0 {
		scopes := make(map[string]struct{}, len(reloadScopes))
		for _, s := range reloadScopes {
			scopes[s] = struct{}{}
		}
		st.pendingScopes = scopes
	} else {
		st.pendingScopes = nil
	}
	// Python: :3404-3405 for sid in permission_only_children: versions[sid]=configVersion
	// ⤴️ A5：permission_only_children 恒空（见上），留位回填。
	// Python: :3406-3412 日志
	if len(d.sessionAdapters.snapshotEntries()) > 0 {
		logger.Info(logComponent).
			Int("count", len(d.sessionAdapters.snapshotEntries())).
			Int("version", st.configVersion).
			Msg("[JiuWenSwarmDeepAdapter] marked N session adapters stale for lazy reload")
	}
}

// reloadSessionAdapterIfStale 请求边界检查：该 child 落后于全局配置版本才重载。
// Python: _reload_session_adapter_if_stale（:3414-3507）。
// freshlyBuilt：新建 child 场景（Python :4357/:4404 传 True）。
func (d *DeepAdapter) reloadSessionAdapterIfStale(
	ctx context.Context,
	sessionID string,
	adapter AgentAdapter,
	hostExternalInput bool,
	freshlyBuilt bool,
) {
	st := &d.sessionAdapters.reload
	// Python: :3422 current_version = self._session_adapter_config_version
	st.mu.Lock()
	currentVersion := st.configVersion
	// Python: :3423-3426 external harness binding → 版本对齐 + 清台账 + return
	if externalBindingOfChild(adapter) != nil {
		st.versions[sessionID] = currentVersion
		delete(st.reloadFailures, sessionID)
		st.mu.Unlock()
		return
	}
	// Python: :3427-3428 版本未落后 → return
	if st.versions[sessionID] >= currentVersion {
		st.mu.Unlock()
		return
	}
	// Python: :3429-3436 取待重载快照；freshly_built 时经 _permissions_from_newer_disk
	// 保留磁盘上的较新 permissions 段（⤴️ A5 留位，Go 侧恒用原快照）。
	configBase := st.pendingConfigBase
	pendingEnv := st.pendingEnvOverrides
	pendingScopes := st.pendingScopes
	st.mu.Unlock()
	if configBase != nil && freshlyBuilt {
		// ⤴️ A5：_permissions_from_newer_disk（Python :11816-11840）依赖磁盘
		//    permissions 段比对，Go 侧未实施，留位回填；当前恒用原快照。
		_ = configBase
	}
	if configBase == nil {
		// Python: :3431-3434 非法快照 → 版本对齐 + 清台账 + return
		st.mu.Lock()
		st.versions[sessionID] = currentVersion
		delete(st.reloadFailures, sessionID)
		st.mu.Unlock()
		return
	}
	// Python: :3437-3445 权限增量探测 + smart lifecycle 判定
	// permission_delta = adapter._has_permission_config_delta(config_base)
	// smart_lifecycle = adapter._uses_smart_permission_lifecycle(config_base)
	// ⤴️ A5：两助手未实施 ⇒ permission_delta 恒 false、smart_lifecycle 恒 false。
	// Python: :3446-3450 smart_lifecycle 且非宿主外部输入 → return（⤴️ A5 恒不触发）
	// Python: :3451-3469 失败台账重试抑制
	st.mu.Lock()
	failed, hasFailed := st.reloadFailures[sessionID]
	st.mu.Unlock()
	if hasFailed && failed.version == currentVersion &&
		time.Since(failed.failedAt) < sessionAdapterReloadRetryInterval {
		logger.Debug(logComponent).
			Str("session_id", sessionID).
			Int("version", currentVersion).
			Msg("[JiuWenSwarmDeepAdapter] lazy session adapter reload retry suppressed")
		// Python: :3462-3466 smart_lifecycle → raise（⤴️ A5 恒不触发）；否则 return
		return
	}
	// Python: :3470-3480 _should_defer_permission_reload 推迟判定
	// ⤴️ A5：助手未实施 ⇒ 恒不推迟；Python 的 defer 日志与
	//    permission_session_busy:retry_after_settlement 分支一并留位回填。
	// Python: :3481-3486 执行懒重载
	err := adapter.ReloadAgentConfig(ctx, configBase, pendingEnv, sessionID, scopesSetToSlice(pendingScopes))
	if err != nil {
		// Python: :3487-3489 asyncio.CancelledError → smart 生命周期驱逐后原样上抛。
		// Go 语义：ctx 取消视同取消（⤴️ A5 驱逐分支留位），不记失败台账。
		if ctx.Err() != nil {
			return
		}
		// Python: :3490-3501 非取消异常 → smart 生命周期驱逐+上抛（⤴️ A5 留位）；
		// 普通会话记失败台账后 return（下轮请求重试）。
		logger.Warn(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("[JiuWenSwarmDeepAdapter] lazy session adapter reload failed")
		st.mu.Lock()
		st.reloadFailures[sessionID] = sessionAdapterReloadFailure{
			version:  currentVersion,
			failedAt: time.Now(),
		}
		st.mu.Unlock()
		return
	}
	// Python: :3502-3503 成功 → 版本对齐 + 清台账
	st.mu.Lock()
	st.versions[sessionID] = currentVersion
	delete(st.reloadFailures, sessionID)
	st.mu.Unlock()
}

// reloadTargetSessionAdapter 守卫锁内串行重载单个缓存的 child。
// Python: _reload_target_session_adapter（:3533-3585）。
func (d *DeepAdapter) reloadTargetSessionAdapter(
	ctx context.Context,
	configBase map[string]any,
	envOverrides map[string]any,
	targetSessionID string,
	reloadScopes []string,
) {
	// Python: :3539 session_id = self._session_adapter_key(target_session_id)
	sessionID := sessionAdapterKey(&targetSessionID)
	// Python: :3540-3541 取该会话的锁并加锁（与请求准入串行）
	guard := d.sessionAdapters.guardFor(sessionID)
	guard.mu.Lock()
	defer guard.mu.Unlock()
	// Python: :3542-3545 缓存未命中 → return
	adapter := d.sessionAdapters.get(sessionID)
	if adapter == nil {
		return
	}
	// Python: :3546-3554 external harness binding → 版本对齐 + 清台账 + return
	if externalBindingOfChild(adapter) != nil {
		st := &d.sessionAdapters.reload
		st.mu.Lock()
		st.versions[sessionID] = st.configVersion
		delete(st.reloadFailures, sessionID)
		st.mu.Unlock()
		return
	}
	// Python: :3555-3560 _should_defer_permission_reload → raise
	// ⤴️ A5：助手未实施，恒不推迟，留位回填。
	// Python: :3561-3567 执行重载
	err := adapter.ReloadAgentConfig(ctx, configBase, envOverrides, targetSessionID, reloadScopes)
	if err != nil {
		// Python: :3568-3582 异常分类——smart lifecycle / 权限隔离 → 驱逐+上抛
		//（⤴️ A5 留位）；permission_reload_deferred_manual_pending → 原样上抛
		//（⤴️ A5 留位）；其余 warn 后吞掉（对齐 :3583-3585 的 logger.warning）。
		// Go 侧普通会话按 Python 非权限分支语义仅告警不传播。
		logger.Warn(logComponent).
			Err(err).
			Str("session_id", sessionID).
			Msg("session adapter reload failed; continue with others")
	}
}

// scopesSetToSlice 把作用域集合转回切片（nil → nil）。
func scopesSetToSlice(scopes map[string]struct{}) []string {
	if scopes == nil {
		return nil
	}
	out := make([]string, 0, len(scopes))
	for s := range scopes {
		out = append(out, s)
	}
	return out
}

// containsScope 判断切片中是否含某作用域。
func containsScope(scopes []string, scope string) bool {
	for _, s := range scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// copyAnyMap map[string]any 深拷贝（对齐 Python copy.deepcopy 的载荷快照语义）。
func copyAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		switch tv := v.(type) {
		case map[string]any:
			dst[k] = copyAnyMap(tv)
		case []any:
			dst[k] = copyAnySlice(tv)
		default:
			dst[k] = v
		}
	}
	return dst
}

// copyAnySlice []any 深拷贝（copyAnyMap 的切片分支）。
func copyAnySlice(src []any) []any {
	dst := make([]any, len(src))
	for i, v := range src {
		switch tv := v.(type) {
		case map[string]any:
			dst[i] = copyAnyMap(tv)
		case []any:
			dst[i] = copyAnySlice(tv)
		default:
			dst[i] = v
		}
	}
	return dst
}

// EnsureLiveSessionInstance 确保该会话的子适配器已启动，返回其 DeepAgent。
// Python: interface_deep.py ensure_live_session_instance（:12798-12807）
//
// 与 EnsureInstance 的区别（上游是两个不同方法，不可混用）：
//   - EnsureInstance：建**本适配器自己的** DeepAgent，供 harness 打包、
//     rail 开关、会话 fork 等"需要 DeepAgent 句柄"的路径用。
//   - EnsureLiveSessionInstance：建**会话 child**，供 plan 状态同步等
//     "要写到即将承接 chat.send 的那个 Session"的路径用。
//
// 上游注释（:12801-12804）点明后果：plan-mode 同步必须写进 start_interaction
// 绑定的那个 Session；写一个临时 Session 只会更新 checkpointer，并发的首个
// chat.send / command.goal 可能已经绑定了 normal 模式快照，正在跑的轮次
// 会继续用旧快照。
//
// 因此本方法先取 live，取不到就造会话 child（走 chat 同一条路径），
// **不**去重建根的 DeepAgent——那样做代价高且与后台 dreaming 等
// goroutine 争用字段（-race 实测）。
func (d *DeepAdapter) EnsureLiveSessionInstance(ctx context.Context, sessionID string) (*harness.DeepAgent, error) {
	// 步骤 1: 已有 live 则直接返回
	// Python: :12806-12807 等价（get_live_session_instance 查缓存）
	if live := d.GetLiveSessionInstance(sessionID); live != nil {
		return live, nil
	}

	// 步骤 2: 建会话 child 再取其 instance
	// Python: _get_or_create_session_adapter(session_id)
	child, err := d.getOrCreateSessionAdapter(ctx, sessionAdapterKey(&sessionID), sessionAdapterOptions{})
	if err != nil {
		return nil, err
	}
	return child.GetLiveSessionInstance(sessionID), nil
}

// toolRetrievalFlipPendingOfChild 判定 child 的披露层开关翻转（R-5）。
// Python: existing._tool_retrieval_enable_flip_pending()（:7498-7517）——
// 构建期冻结的 tool_retrieval_session_enabled 与 live 开关任一方向不一致
// 即重建；frozen 未冻结（旧会话）恒 False。live 开关取父 adapter 当前
// configBase（Python 侧 get_config() 的对应物）。
func (d *DeepAdapter) toolRetrievalFlipPendingOfChild(child AgentAdapter) bool {
	childAdapter, ok := child.(*DeepAdapter)
	if !ok || childAdapter.toolRetrievalSessionEnabled == nil {
		return false
	}
	frozen := *childAdapter.toolRetrievalSessionEnabled
	live := config.ToolRetrievalEnabled(d.configBase)
	return frozen != live
}

// ──────────────────────────── 16.4b：技能检索 sidecar ────────────────────────────

// skillRetrievalProfilePath 会话技能检索 profile sidecar 路径。
// Python: _skill_retrieval_profile_path（interface_deep.py:2474-2483）：
// runtime_path = get_runtime_state_path(sid)；digest = sha256(sid)[:16]；
// return runtime_path.with_name(f"{runtime_path.stem}.{digest}.skill-retrieval.json")。
// ✅ D-16-4-8 已回收：workspace.RuntimeStatePath 对齐 get_runtime_state_path
// （utils.py:1758-1765 per-session 派生），此处按 Python 逐字派生。
func (d *DeepAdapter) skillRetrievalProfilePath(sessionID string) string {
	sid := sessionAdapterKey(&sessionID)
	runtimePath := workspace.RuntimeStatePath(sid)
	digest := sha256Sum16([]byte(sid))
	stem := strings.TrimSuffix(filepath.Base(runtimePath), filepath.Ext(runtimePath))
	return filepath.Join(filepath.Dir(runtimePath),
		fmt.Sprintf("%s.%s.skill-retrieval.json", stem, digest))
}

// skillRetrievalProfileChecksum sidecar 校验和（去 checksum 键后 canonical JSON）。
// Python: _skill_retrieval_profile_checksum（interface_deep.py:2485-2495）。
func skillRetrievalProfileChecksum(profile map[string]any) string {
	unsigned := map[string]any{}
	for k, v := range profile {
		if k == "profile_checksum" {
			continue
		}
		unsigned[k] = v
	}
	// Python json.dumps(sort_keys=True, separators=(",", ":"), ensure_ascii=True)
	data, err := json.Marshal(unsigned)
	if err != nil {
		return ""
	}
	// Go json.Marshal 键序稳定且无空格，等价 sort_keys+紧凑分隔
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// loadSkillRetrievalSessionProfile 读 sidecar（五重校验，任一不过降级）。
// Python: _load_skill_retrieval_session_profile（interface_deep.py:2497-2541）。
// 返回 (payload, found)：payload==nil 且 found=false → 无文件（不降级）；
// found=true 且 payload 含 profile_recovery_error → 降级 dict。
func (d *DeepAdapter) loadSkillRetrievalSessionProfile(sessionID string) (map[string]any, bool) {
	path := d.skillRetrievalProfilePath(sessionID)
	sid := sessionAdapterKey(&sessionID)
	unrecoverable := func(reason string) (map[string]any, bool) {
		logger.Warn(logComponent).
			Str("session_id", sid).
			Str("reason", reason).
			Msg("Skill retrieval profile is not recoverable")
		return map[string]any{
			"schema_version":         1,
			"session_id":             sid,
			"enabled":                false,
			"profile_recovery_error": reason,
		}, true
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	if info.Size() > 16*1024*1024 {
		return unrecoverable("profile_too_large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return unrecoverable("unreadable_profile")
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return unrecoverable("unreadable_profile")
	}
	if sv, _ := payload["schema_version"].(float64); int(sv) != 1 {
		return unrecoverable("invalid_profile_schema")
	}
	checksum, _ := payload["profile_checksum"].(string)
	if len(checksum) != 64 || checksum != skillRetrievalProfileChecksum(payload) {
		return unrecoverable("profile_checksum_mismatch")
	}
	fileSID, _ := payload["session_id"].(string)
	if fileSID != sid {
		return unrecoverable("session_id_mismatch")
	}
	if !swarmtools.IsValidSkillRetrievalSessionProfile(payload) {
		return unrecoverable("invalid_profile_payload")
	}
	return payload, true
}

// persistSkillRetrievalSessionProfile sidecar 原子写。
// Python: _persist_skill_retrieval_session_profile（interface_deep.py:2543-2600）：
// 会话级才写；toolkit 缺席时全局关闭会话冻结 legacy 选择（已恢复 profile 不覆盖）。
func (d *DeepAdapter) persistSkillRetrievalSessionProfile() {
	if !d.isSessionScoped {
		return
	}
	var profile map[string]any
	if d.skillRetrievalToolkit == nil {
		if d.restoredSkillRetrievalProfile != nil {
			// 已恢复 profile 不被新推导覆盖（Python :2549-2553）
			return
		}
		profile = map[string]any{"schema_version": 1}
	} else {
		profile = d.skillRetrievalToolkit.SessionProfile()
	}
	enabled := true
	if d.skillRetrievalSessionEnabled != nil {
		enabled = *d.skillRetrievalSessionEnabled
	}
	profile["session_id"] = sessionAdapterKey(&d.parentSessionID)
	profile["enabled"] = enabled
	profile["requested_model_name"] = d.initialSkillRetrievalModelName
	profile["model_name"] = d.skillRetrievalContextModelName
	if d.skillRetrievalContextWindowTokens > 0 {
		profile["context_window_tokens"] = d.skillRetrievalContextWindowTokens
	} else {
		profile["context_window_tokens"] = nil
	}
	profile["initial_mcp_names"] = sortedCopy(d.initialSkillScanMCPNames)
	profile["profile_checksum"] = skillRetrievalProfileChecksum(profile)

	path := d.skillRetrievalProfilePath(d.parentSessionID)
	temporary := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	data, err := json.Marshal(profile)
	if err != nil {
		logger.Warn(logComponent).
			Str("session_id", d.parentSessionID).
			Msg("Unable to persist Skill retrieval profile")
		return
	}
	defer func() { _ = os.Remove(temporary) }()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		logger.Warn(logComponent).
			Str("session_id", d.parentSessionID).
			Msg("Unable to persist Skill retrieval profile")
		return
	}
	// O_EXCL 原子临时写 + os.replace 语义（Python :2577-2589；0o600）
	if err := os.WriteFile(temporary, data, 0o600); err == nil {
		if err := os.Rename(temporary, path); err != nil {
			logger.Warn(logComponent).
				Str("session_id", d.parentSessionID).
				Msg("Unable to persist Skill retrieval profile")
		} else {
			_ = os.Chmod(path, 0o600)
		}
	} else {
		logger.Warn(logComponent).
			Str("session_id", d.parentSessionID).
			Msg("Unable to persist Skill retrieval profile")
	}
}

// discardSkillRetrievalSessionProfile 删除 sidecar。
// Python: _discard_skill_retrieval_session_profile（interface_deep.py:2602-2609）。
func (d *DeepAdapter) discardSkillRetrievalSessionProfile() {
	if err := os.Remove(d.skillRetrievalProfilePath(d.parentSessionID)); err != nil && !os.IsNotExist(err) {
		logger.Warn(logComponent).
			Str("session_id", d.parentSessionID).
			Msg("Unable to discard Skill retrieval profile")
	}
}

// PersistSkillRetrievalSessionProfile 导出包装（Python persist_skill_retrieval_session_profile :2658-2661）。
func (d *DeepAdapter) PersistSkillRetrievalSessionProfile() {
	d.persistSkillRetrievalSessionProfile()
}

// DiscardTransientSkillRetrievalSessionProfile 乐观 sidecar 丢弃
// （非恢复来源才删；Python discard_transient_... :2673-2677）。
func (d *DeepAdapter) DiscardTransientSkillRetrievalSessionProfile() {
	if d.restoredSkillRetrievalProfile == nil {
		d.discardSkillRetrievalSessionProfile()
	}
}

// SkillScanDirsForTest 导出扫描根（integration 缝；Python 集成直接调
// adapter._skill_scan_dirs()，Go 跨包需出口）。
func (d *DeepAdapter) SkillScanDirsForTest() []string {
	return d.skillScanDirs()
}

// LiveSkillRetrievalDisabledSkillsForTest 导出 live 禁用现查（integration 缝）。
func (d *DeepAdapter) LiveSkillRetrievalDisabledSkillsForTest() []string {
	return d.liveSkillRetrievalDisabledSkills()
}

// SetSessionSelectedMcp 登记 chat.send mcp 字段选中的 MCP 名集合
// （Python _session_selected_mcp 的写入侧：reconcile_session_mcp :6318 起；
// reconcile 本体 ⤵️ MCP 注册章节，本入口供其调用与集成缝）。
func (d *DeepAdapter) SetSessionSelectedMcp(names []string) {
	set := map[string]bool{}
	for _, name := range names {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			set[trimmed] = true
		}
	}
	d.sessionSelectedMcp = set
}

// RestoreSkillRetrievalSession 子构造前恢复不可变技能/MCP 输入。
// Python: restore_skill_retrieval_session（interface_deep.py:2631-2652）。
func (d *DeepAdapter) RestoreSkillRetrievalSession(profile map[string]any, initialMCPNames []string, requestedModelName string) {
	d.pendingSkillScanMCPNames = append([]string{}, initialMCPNames...)
	d.initialSkillScanMCPNames = append([]string{}, initialMCPNames...)
	d.restoredSkillRetrievalProfile = profile
	if profile != nil {
		d.skillRetrievalContextModelName, _ = profile["model_name"].(string)
		restoredWindow := intOfAny(profile["context_window_tokens"])
		if restoredWindow > 0 {
			d.skillRetrievalContextWindowTokens = restoredWindow
		} else {
			d.skillRetrievalContextWindowTokens = 0
		}
		req, _ := profile["requested_model_name"].(string)
		d.setInitialSkillRetrievalModel(req)
	} else {
		d.setInitialSkillRetrievalModel(requestedModelName)
	}
}

// ──────────────────────────── 16.4b sidecar 辅助 ────────────────────────────

// setInitialSkillRetrievalModel 冻结新会话 1% 预算的请求模型名
// （Python _set_initial_skill_retrieval_model :7061-7066：非空即锁）。
func (d *DeepAdapter) setInitialSkillRetrievalModel(modelName string) {
	if d.initialSkillRetrievalModelName != "" {
		return
	}
	d.initialSkillRetrievalModelName = strings.TrimSpace(modelName)
}

// sha256Sum16 sha256 前 16 hex 字符（Python hexdigest()[:16] 逐字）。
func sha256Sum16(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// intOfAny 宽松整数化（Python int(...) 容错，失败回 0）。
func intOfAny(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// sortedCopy 字符串副本排序。
func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

// ──────────────────────────── 16.4b 集成测试缝 ────────────────────────────

// Python 侧集成测试直接戳实例属性（adapter._skill_retrieval_toolkit 等）；
// Go 跨包不可见，以下三条纯属性注入缝承接集成套件的等价触达
// （偏差 D-16-4-9；生产路径不走——懒创建/RestoreSkillRetrievalSession 是正规入口）。

// SetSkillRetrievalToolkitForTest 注入工具包缓存（integration 缝）。
func (d *DeepAdapter) SetSkillRetrievalToolkitForTest(tk *swarmtools.SkillRetrievalToolkit) {
	d.skillRetrievalToolkit = tk
}

// SetSessionScopedForTest 标记会话级身份（integration 缝）。
func (d *DeepAdapter) SetSessionScopedForTest(parentSessionID string) {
	d.isSessionScoped = true
	d.parentSessionID = parentSessionID
}

// SetSkillRetrievalSessionEnabledForTest 冻结开关（integration 缝）。
func (d *DeepAdapter) SetSkillRetrievalSessionEnabledForTest(enabled bool) {
	v := enabled
	d.skillRetrievalSessionEnabled = &v
}

// LoadSkillRetrievalSessionProfile 导出读 sidecar。
// Python: get_skill_retrieval_status_profile 的 load 消费面（:3270-3303）
// + _load_skill_retrieval_session_profile 校验链的跨包出口。
func (d *DeepAdapter) LoadSkillRetrievalSessionProfile(sessionID string) (map[string]any, bool) {
	return d.loadSkillRetrievalSessionProfile(sessionID)
}

// SkillRetrievalProfilePath 导出 sidecar 路径派生。
// Python: _skill_retrieval_profile_path（:2474-2483）。
func (d *DeepAdapter) SkillRetrievalProfilePath(sessionID string) string {
	return d.skillRetrievalProfilePath(sessionID)
}
