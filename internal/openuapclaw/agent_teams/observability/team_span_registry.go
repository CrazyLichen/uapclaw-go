package observability

// team_span_registry.go team span 包级注册表（22.3 W4）。
// Python: agent_teams/observability/span_context.py 的 _team_span_ctx ContextVar +
// team span 注册表（get_team_span/set_team_span/clear）。
// Go 偏差（spec 登记扩展）：仅保留按 teamName 键控的注册表；Python 的 ctx 级
// _team_span_ctx（当前 team 绑定）无消费方（rail 均按 teamName 解析），按规则 8
// 不移植。monitor_handler 的 open/close 双写本注册表。

import (
	"sync"

	"go.opentelemetry.io/otel/trace"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// teamSpanRegMu 注册表锁（Python asyncio 单线程无锁，Go 并发需要）。
	teamSpanRegMu sync.RWMutex
	// teamSpanRegistry 活跃 team span（key=teamName）。
	teamSpanRegistry = map[string]trace.Span{}
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SetTeamSpan 注册 team root span。
// Python: set_team_span（span_context.py:78）。
func SetTeamSpan(teamName string, span trace.Span) {
	if teamName == "" || span == nil {
		return
	}
	teamSpanRegMu.Lock()
	teamSpanRegistry[teamName] = span
	teamSpanRegMu.Unlock()
}

// GetTeamSpan 返回 team 的活根（recording），无或已结束返回 nil。
// Python: get_team_span（span_context.py:54）。
func GetTeamSpan(teamName string) trace.Span {
	if teamName == "" {
		return nil
	}
	teamSpanRegMu.RLock()
	span := teamSpanRegistry[teamName]
	teamSpanRegMu.RUnlock()
	if span != nil && span.IsRecording() {
		return span
	}
	return nil
}

// RemoveTeamSpan 注销 team span。
// Python: remove_team_span（span_context.py:137）。
func RemoveTeamSpan(teamName string) {
	teamSpanRegMu.Lock()
	delete(teamSpanRegistry, teamName)
	teamSpanRegMu.Unlock()
}

// ResetTeamSpanRegistry 清空注册表（shutdown 与测试隔离用）。
func ResetTeamSpanRegistry() {
	teamSpanRegMu.Lock()
	teamSpanRegistry = map[string]trace.Span{}
	teamSpanRegMu.Unlock()
}
