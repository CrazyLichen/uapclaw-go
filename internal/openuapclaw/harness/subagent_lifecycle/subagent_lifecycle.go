package subagentlifecycle

import (
	"context"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentLifecycle KVC 子代理生命周期后端接缝。
// 25.8a 未注入时全部函数为安全 no-op；25.8c 注入 KVC 真实现（⤵️25.8c / 10.3.31f）。
// Python: openjiuwen/harness/kv_cache/kv_cache_subagent_lifecycle.py
type SubagentLifecycle interface {
	// AffinityEnabled 判断父 agent 是否启用 KV cache 亲和
	// Python: affinity_enabled (kv_cache_subagent_lifecycle.py:14)
	AffinityEnabled(parentAgent any) bool
	// CreateSubagentSession 创建共享父 KVC 运行时的子会话
	// Python: create_subagent_session (kv_cache_subagent_lifecycle.py:70)
	CreateSubagentSession(parentSession any, subSessionID, parentCacheID string, card any) any
	// PrepareSubagent 准备子代理 KVC 会话
	// Python: prepare_subagent (kv_cache_subagent_lifecycle.py:86)
	PrepareSubagent(ctx context.Context, session any, subagentType string) error
	// FinishSubagentSession 收尾子代理 KVC 会话（成功停顿/否则释放）
	// Python: finish_subagent (kv_cache_subagent_lifecycle.py:91)
	FinishSubagentSession(ctx context.Context, session any, subagentType string, succeeded bool) error
	// EvictSubagent 驱逐子代理 KVC 会话
	// Python: evict_subagent (kv_cache_subagent_lifecycle.py:104)
	EvictSubagent(ctx context.Context, session any) error
}

// taskResourcePreparer 可选任务资源准备方法（Python getattr 鸭子类型）。
type taskResourcePreparer interface {
	PrepareTaskResources(ctx context.Context) error
}

// taskResourceCleaner 可选任务资源清理方法（Python getattr 鸭子类型）。
type taskResourceCleaner interface {
	CleanupTaskResources(ctx context.Context) error
}

// ──────────────────────────── 全局变量 ────────────────────────────

const logComponent = logger.ComponentAgentCore

var (
	// lifecycleMu 保护 lifecycleBackend 注入/读取
	lifecycleMu sync.RWMutex
	// lifecycleBackend 当前注入的 KVC 生命周期实现；nil 时 no-op（⤵️25.8c）
	lifecycleBackend SubagentLifecycle
)

// ──────────────────────────── 导出函数 ────────────────────────────

// PrepareSubagentTaskResources 调用子代理可选的 prepare_task_resources 钩子。
// Python: prepare_subagent_task_resources (subagent_lifecycle.py:13)
func PrepareSubagentTaskResources(ctx context.Context, subagent any) error {
	if subagent == nil {
		return nil
	}
	preparer, ok := subagent.(taskResourcePreparer)
	if !ok {
		return nil
	}
	return preparer.PrepareTaskResources(ctx)
}

// CleanupSubagentTaskResources 调用子代理可选的 cleanup_task_resources 钩子，
// 清理失败仅记录错误日志、不覆盖子代理结果。
// Python: cleanup_subagent_task_resources (subagent_lifecycle.py:23)
func CleanupSubagentTaskResources(ctx context.Context, subagent any) {
	if subagent == nil {
		return
	}
	cleaner, ok := subagent.(taskResourceCleaner)
	if !ok {
		return
	}
	if err := cleaner.CleanupTaskResources(ctx); err != nil {
		logger.Error(logComponent).Err(err).Msg("[SubagentLifecycle] task resource cleanup failed")
	}
}

// IsStickySubagentType 判断子代理类型是否为 sticky（verification_agent）。
// Python: is_sticky_subagent_type (kv_cache_subagent_lifecycle.py:21)
func IsStickySubagentType(subagentType string) bool {
	return strings.TrimSpace(subagentType) == "verification_agent"
}

// SetSubagentLifecycle 注入 KVC 生命周期实现；传 nil 清空为 no-op 接缝。
// ⤵️25.8c 注入真实现。
func SetSubagentLifecycle(backend SubagentLifecycle) {
	lifecycleMu.Lock()
	lifecycleBackend = backend
	lifecycleMu.Unlock()
}

// AffinityEnabled 判断父 agent 是否启用 KVC 亲和；未注入实现时恒 false。
// Python: affinity_enabled (kv_cache_subagent_lifecycle.py:14)
func AffinityEnabled(parentAgent any) bool {
	lifecycleMu.RLock()
	backend := lifecycleBackend
	lifecycleMu.RUnlock()
	if backend == nil {
		return false
	}
	return backend.AffinityEnabled(parentAgent)
}

// CreateSubagentSession 创建子代理 KVC 会话；未注入实现时返回 nil（空安全）。
// Python: create_subagent_session (kv_cache_subagent_lifecycle.py:70)
func CreateSubagentSession(parentSession any, subSessionID, parentCacheID string, card any) any {
	lifecycleMu.RLock()
	backend := lifecycleBackend
	lifecycleMu.RUnlock()
	if backend == nil {
		return nil
	}
	return backend.CreateSubagentSession(parentSession, subSessionID, parentCacheID, card)
}

// PrepareSubagent 准备子代理 KVC 会话；未注入实现时无操作。
// Python: prepare_subagent (kv_cache_subagent_lifecycle.py:86)
func PrepareSubagent(ctx context.Context, session any, subagentType string) error {
	lifecycleMu.RLock()
	backend := lifecycleBackend
	lifecycleMu.RUnlock()
	if backend == nil {
		return nil
	}
	return backend.PrepareSubagent(ctx, session, subagentType)
}

// FinishSubagentSession 收尾子代理 KVC 会话；未注入实现时无操作。
// Python: finish_subagent (kv_cache_subagent_lifecycle.py:91)
func FinishSubagentSession(ctx context.Context, session any, subagentType string, succeeded bool) error {
	lifecycleMu.RLock()
	backend := lifecycleBackend
	lifecycleMu.RUnlock()
	if backend == nil {
		return nil
	}
	return backend.FinishSubagentSession(ctx, session, subagentType, succeeded)
}

// EvictSubagent 驱逐子代理 KVC 会话；未注入实现时无操作。
// Python: evict_subagent (kv_cache_subagent_lifecycle.py:104)
func EvictSubagent(ctx context.Context, session any) error {
	lifecycleMu.RLock()
	backend := lifecycleBackend
	lifecycleMu.RUnlock()
	if backend == nil {
		return nil
	}
	return backend.EvictSubagent(ctx, session)
}
