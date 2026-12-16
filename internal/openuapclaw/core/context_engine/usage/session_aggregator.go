package usage

import (
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CacheAggregationKey 聚合作用域键（13 键）。
// Python: usage/session_aggregator.py CacheAggregationKey (L14)
type CacheAggregationKey struct {
	// SessionID 会话标识
	SessionID string
	// Provider 模型提供方
	Provider string
	// Model 模型名
	Model string
	// Deployment 部署端点
	Deployment string
	// CacheMode 缓存模式，缺省 "provider"
	CacheMode string
	// CacheScope 缓存作用域，缺省 "session"
	CacheScope string
	// ProductSessionID 产品侧会话标识
	ProductSessionID string
	// ExecutionSessionID 执行侧会话标识
	ExecutionSessionID string
	// CacheIdentity provider 侧缓存身份
	CacheIdentity string
	// ParentCacheIdentity 父级缓存身份
	ParentCacheIdentity string
	// TeamID 团队标识
	TeamID string
	// AgentID agent 标识
	AgentID string
	// MemberName 团队成员名
	MemberName string
}

// ScopeKey 归一缺省值并返回 map 形态（作 SessionKVCacheUsage.AggregationKey）。
// Python: asdict(scope_key)（L125）
func (k CacheAggregationKey) ScopeKey() map[string]any {
	mode := k.CacheMode
	if mode == "" {
		mode = "provider"
	}
	scope := k.CacheScope
	if scope == "" {
		scope = "session"
	}
	return map[string]any{
		"session_id":            k.SessionID,
		"provider":              k.Provider,
		"model":                 k.Model,
		"deployment":            k.Deployment,
		"cache_mode":            mode,
		"cache_scope":           scope,
		"product_session_id":    k.ProductSessionID,
		"execution_session_id":  k.ExecutionSessionID,
		"cache_identity":        k.CacheIdentity,
		"parent_cache_identity": k.ParentCacheIdentity,
		"team_id":               k.TeamID,
		"agent_id":              k.AgentID,
		"member_name":           k.MemberName,
	}
}

// accumulator 单作用域累计器。
// Python: session_aggregator.py _Accumulator (L31)
type accumulator struct {
	callsTotal            int
	callsObserved         int
	callsPartial          int
	callsNotReported      int
	inputTokensTotal      int
	cacheReadTokensTotal  int
	cacheMissTokensTotal  int
	cacheWriteTokensTotal *int
	requestIDs            map[string]bool
	dataQuality           string // 缺省 "not_reported"
	cacheWriteCalls       int
}

// SessionKVCacheAggregator 会话级 KV cache 聚合器（request_id 幂等 + 加权均值）。
// 实例挂 ReActAgent（Python react_agent.py L592 self._context_usage_aggregator）。
// Python: SessionKVCacheAggregator (L45)
type SessionKVCacheAggregator struct {
	// mu 并发保护（Python 单线程；Go 侧 engine 调用点跨 goroutine，偏差 D-9）
	mu     sync.Mutex
	values map[CacheAggregationKey]*accumulator
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RequestCacheFromUsage 把 provider 上报的用量转成请求级 KV cache 用量。
// provider 归一字段（CacheReadTokens/CacheMissTokens，C-B3 批次接线）优先直接采用；
// 归一字段缺失（如只带 legacy CacheTokens 的旧 provider）时回落旧算法：
// miss = 输入 − 命中，负数钳制为 0。
// Python: provider_usage.request_kv_cache_usage()
func RequestCacheFromUsage(meta *schema.UsageMetadata) RequestKVCacheUsage {
	const notReported = "not_reported"
	out := RequestKVCacheUsage{Status: notReported, Source: notReported}
	if meta == nil {
		return out
	}
	if input := providerInputTokens(meta); input != nil {
		out.InputTokens = input
		out.Source = "provider_usage"
		out.Status = "reported"
	}
	// 归一字段优先：provider 明确区分读/miss 时直接采用
	if meta.CacheReadTokens != nil {
		read := *meta.CacheReadTokens
		out.CacheReadTokens = &read
		if meta.CacheMissTokens != nil {
			miss := *meta.CacheMissTokens
			out.CacheMissTokens = &miss
		} else if out.InputTokens != nil && *out.InputTokens > read {
			miss := *out.InputTokens - read
			out.CacheMissTokens = &miss
		}
		if out.Status == notReported {
			out.Status = "reported"
		}
		if meta.CacheSource != "" {
			out.Source = meta.CacheSource
		}
		return out
	}
	if meta.CacheTokens > 0 {
		read := meta.CacheTokens
		out.CacheReadTokens = &read
		if out.InputTokens != nil && *out.InputTokens > 0 {
			hit := float64(read) / float64(*out.InputTokens)
			if hit > 1 {
				hit = 1
			}
			out.HitRate = &hit
		}
		if out.InputTokens != nil {
			miss := *out.InputTokens - read
			if miss < 0 {
				miss = 0
			}
			out.CacheMissTokens = &miss
		}
	}
	return out
}

// NewSessionKVCacheAggregator 构造。
// Python: SessionKVCacheAggregator() (L48)
func NewSessionKVCacheAggregator() *SessionKVCacheAggregator {
	return &SessionKVCacheAggregator{values: map[CacheAggregationKey]*accumulator{}}
}

// Record 记一次请求并返回聚合后快照（幂等：同 request_id 只记一次）。
// Python: record (session_aggregator.py L51-113) 逐分支：
// invalid_reason → partial/invalid；缺 input/read 按 has_reported_usage 分
// partial/not_reported；_isValidObservedUsage 校验失败 → partial/invalid；
// miss 派生与越界校验；write 校验；通过则累计 observed 并按派生/权威合并质量。
func (a *SessionKVCacheAggregator) Record(requestID string, scopeKey CacheAggregationKey, usage RequestKVCacheUsage) SessionKVCacheUsage {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.values[scopeKey]
	if !ok {
		acc = &accumulator{requestIDs: map[string]bool{}, dataQuality: "not_reported"}
		a.values[scopeKey] = acc
	}
	if acc.requestIDs == nil {
		acc.requestIDs = map[string]bool{}
	}
	// 幂等：同 request_id 已记录过，直接回快照
	if acc.requestIDs[requestID] {
		return a.snapshotLocked(scopeKey, acc)
	}
	acc.requestIDs[requestID] = true
	acc.callsTotal++

	// invalid_reason：显式无效标记（L64-67）
	if usage.InvalidReason != "" {
		acc.callsPartial++
		mergeQuality(acc, "invalid")
		return a.snapshotLocked(scopeKey, acc)
	}

	// 缺 input/read：有任何字段上报算 partial，否则 not_reported（L69-83）
	if usage.InputTokens == nil || usage.CacheReadTokens == nil {
		hasReportedUsage := usage.InputTokens != nil ||
			usage.CacheReadTokens != nil ||
			usage.CacheMissTokens != nil ||
			usage.CacheWriteTokens != nil
		if hasReportedUsage {
			acc.callsPartial++
			mergeQuality(acc, "partial")
		} else {
			acc.callsNotReported++
		}
		return a.snapshotLocked(scopeKey, acc)
	}

	// 合法性校验（L85-88）
	if !isValidObservedUsage(usage) {
		acc.callsPartial++
		mergeQuality(acc, "invalid")
		return a.snapshotLocked(scopeKey, acc)
	}

	// miss 派生与越界校验（L90-97）
	missTokens := usage.CacheMissTokens
	missIsDerived := missTokens == nil || usage.MissTokensDerived
	missValue := 0
	if missTokens != nil {
		missValue = *missTokens
	} else {
		missValue = *usage.InputTokens - *usage.CacheReadTokens
	}
	if missValue < 0 || missValue > *usage.InputTokens-*usage.CacheReadTokens {
		acc.callsPartial++
		mergeQuality(acc, "invalid")
		return a.snapshotLocked(scopeKey, acc)
	}

	// write 校验（L99-103）
	var writeValue *int
	if usage.CacheWriteTokens != nil {
		if *usage.CacheWriteTokens < 0 || *usage.CacheWriteTokens > missValue {
			acc.callsPartial++
			mergeQuality(acc, "invalid")
			return a.snapshotLocked(scopeKey, acc)
		}
		writeValue = usage.CacheWriteTokens
	}

	// 通过：累计 observed（L105-113）
	acc.callsObserved++
	acc.inputTokensTotal += *usage.InputTokens
	acc.cacheReadTokensTotal += *usage.CacheReadTokens
	acc.cacheMissTokensTotal += missValue
	if missIsDerived {
		mergeQuality(acc, "derived")
	} else {
		mergeQuality(acc, "authoritative")
	}
	if writeValue != nil {
		acc.cacheWriteCalls++
		total := *writeValue
		if acc.cacheWriteTokensTotal != nil {
			total += *acc.cacheWriteTokensTotal
		}
		acc.cacheWriteTokensTotal = &total
	}
	return a.snapshotLocked(scopeKey, acc)
}

// Snapshot 只读快照（pre_call/post_compact 观察"至今累计"）。
// Python: snapshot (session_aggregator.py L115-141)——write 合计仅当
// cache_write_calls == calls_observed 才输出；weighted_hit_rate = read/input。
func (a *SessionKVCacheAggregator) Snapshot(scopeKey CacheAggregationKey) SessionKVCacheUsage {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.values[scopeKey]
	if !ok {
		acc = &accumulator{dataQuality: "not_reported"}
	}
	return a.snapshotLocked(scopeKey, acc)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// snapshotLocked 持锁快照组装（调用方须已持 a.mu）。
func (a *SessionKVCacheAggregator) snapshotLocked(scopeKey CacheAggregationKey, acc *accumulator) SessionKVCacheUsage {
	observed := acc.callsObserved
	inputTotal := acc.inputTokensTotal
	// write 合计仅在全部 observed 调用都带 write 时输出（L119-123）
	var writeTotal *int
	if acc.cacheWriteCalls == observed && observed > 0 {
		writeTotal = acc.cacheWriteTokensTotal
	}
	out := SessionKVCacheUsage{
		Scope:                 "session",
		AggregationMethod:     "token_weighted",
		AggregationKey:        scopeKey.ScopeKey(),
		CallsTotal:            acc.callsTotal,
		CallsObserved:         observed,
		CallsPartial:          acc.callsPartial,
		CallsNotReported:      acc.callsNotReported,
		InputTokensTotal:      inputTotal,
		CacheReadTokensTotal:  acc.cacheReadTokensTotal,
		CacheMissTokensTotal:  acc.cacheMissTokensTotal,
		CacheWriteTokensTotal: writeTotal,
		CacheWriteCoverage:    writeCoverage(acc),
		Status:                status(acc, inputTotal),
		DataQuality:           acc.dataQuality,
	}
	if observed > 0 {
		avgInput := float64(inputTotal) / float64(observed)
		out.AverageInputPerCall = &avgInput
		avgRead := float64(acc.cacheReadTokensTotal) / float64(observed)
		out.AverageCacheReadPerCall = &avgRead
		avgMiss := float64(acc.cacheMissTokensTotal) / float64(observed)
		out.AverageCacheMissPerCall = &avgMiss
	}
	if inputTotal != 0 {
		hit := float64(acc.cacheReadTokensTotal) / float64(inputTotal)
		out.WeightedHitRate = &hit
	}
	return out
}

// mergeQuality 数据质量合并：首值保持，异质记 mixed。
// Python: _merge_quality (session_aggregator.py L143-148)
func mergeQuality(acc *accumulator, quality string) {
	if acc.dataQuality == "not_reported" {
		acc.dataQuality = quality
	} else if acc.dataQuality != quality {
		acc.dataQuality = "mixed"
	}
}

// isValidObservedUsage 校验 input/read 合法（非负、read ≤ input）。
// Python: _is_valid_observed_usage (session_aggregator.py L150-160)
func isValidObservedUsage(usage RequestKVCacheUsage) bool {
	inputTokens := usage.InputTokens
	readTokens := usage.CacheReadTokens
	if inputTokens == nil || readTokens == nil {
		return false
	}
	return *inputTokens >= 0 && *readTokens >= 0 && *readTokens <= *inputTokens
}

// writeCoverage 写覆盖度。Python: _write_coverage (session_aggregator.py L163-168)
func writeCoverage(acc *accumulator) string {
	if acc.cacheWriteCalls == 0 {
		return "none"
	}
	if acc.cacheWriteCalls == acc.callsObserved {
		return "complete"
	}
	return "partial"
}

// status 聚合状态。Python: _status (session_aggregator.py L171-181)
func status(acc *accumulator, inputTotal int) string {
	if acc.callsObserved == 0 {
		if acc.dataQuality == "invalid" {
			return "invalid"
		}
		return "not_reported"
	}
	if inputTotal <= 0 {
		return "not_reported"
	}
	if acc.cacheReadTokensTotal <= 0 {
		return "miss"
	}
	if acc.cacheMissTokensTotal <= 0 {
		return "full_hit"
	}
	return "partial_hit"
}
