// Package web session lifecycle WS 注册面。
// Python: gateway/channel_manager/web/lifecycle_handlers.py（250 行）一比一——
// 6 个 lifecycle method 的转发、成功副作用（事件派生、idle 清理钩子）与
// watch 轮询补投递。
package web

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponentLifecycle 日志组件（web 包已有 logComponent 则复用；此处独立命名防冲突）
	logComponentLifecycle = logger.ComponentChannel
	// lifecycleForwardTimeoutSeconds lifecycle 转发超时。
	// Python: lifecycle_handlers.py:28 timeout_seconds=120
	lifecycleForwardTimeoutSeconds = 120 * time.Second
	// lifecycleWatchIntervalSeconds watch 轮询间隔。
	// Python: lifecycle_handlers.py watch 循环 2s
	lifecycleWatchIntervalSeconds = 2 * time.Second
)

// lifecycleMethods WS 注册的 lifecycle 方法集合。
// Python: lifecycle_handlers.py:242-250。
var lifecycleMethods = []string{
	"session.archive",
	"session.unarchive",
	"session.archived.list",
	"session.delete",
	"project.sessions.archive",
	"project.sessions.delete_archived",
}

// lifecycleParamBlacklist 浏览器不可注入的内部字段（转发前剥除）。
// Python: lifecycle_handlers.py:156-167。
var lifecycleParamBlacklist = map[string]bool{
	"_lifecycle_stage":          true,
	"operation_id":              true,
	"generation":                true,
	"stopped_cron_jobs":         true,
	"deleted_cron_jobs":         true,
	"completed_cron_job_ids":    true,
}

// lifecycleFinalizingMethods 成功后需 mark_sessions_idle 的方法。
// Python: lifecycle_handlers.py:190-198。
var lifecycleFinalizingMethods = map[string]bool{
	"session.archive":                     true,
	"session.delete":                      true,
	"project.sessions.archive":            true,
	"project.sessions.delete_archived":    true,
}

// lifecycleDeletedCallbacks 成功后触发 on_session_deleted 回调的方法。
// Python: lifecycle_handlers.py:169-181（注册处未传回调 → no-op）。
var lifecycleDeletedCallbacks = map[string]bool{
	"session.delete":                      true,
	"project.sessions.delete_archived":    true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// lifecycleHandlerRegistry lifecycle 面的运行时状态（watcher 登记表）。
type lifecycleHandlerRegistry struct {
	// wc 目标 channel
	wc *WebChannel
	// resolveClient 惰性取 AgentClient（Python resolve_client）
	resolveClient func() *routing.AgentClient
	// onSessionDeleted 会话删除成功后的跟进回调（注册处未传 → nil no-op）
	onSessionDeleted func(projectID, sessionID string)
	// markSessionsIdle 收尾完成后的 busy 清理钩子。
	// 偏差登记：Go WebChannel 无 _session_busy 等价物 → 默认 no-op，
	// 结构保留（Python lifecycle_handlers.py:130 mark_sessions_idle）。
	markSessionsIdle func(sessionIDs []string)
	// clearExpertProcessing 事件派生时的专家处理清理钩子（同上偏差）。
	clearExpertProcessing func(sessionID string)

	// watchMu 保护 watchers
	watchMu sync.Mutex
	// watchers scope → watch 退出通道。
	// 偏差登记：Go WebChannel 无 user_id/_web_routing（单用户个人版）→
	// scope 恒为单值，watcher 单实例。
	watchers map[struct{}]chan struct{}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterLifecycleHandlers 注册 6 个 lifecycle WS 方法。
// Python: lifecycle_handlers.py register_lifecycle_handlers（:15）+
// app_web_handlers.py:5713 注册点（on_session_deleted 未传 → nil）。
func RegisterLifecycleHandlers(
	wc *WebChannel,
	resolveClient func() *routing.AgentClient,
	onSessionDeleted func(projectID, sessionID string),
) {
	reg := &lifecycleHandlerRegistry{
		wc:                    wc,
		resolveClient:         resolveClient,
		onSessionDeleted:      onSessionDeleted,
		markSessionsIdle:      func([]string) {},
		clearExpertProcessing: func(string) {},
		watchers:              map[struct{}]chan struct{}{},
	}
	for _, method := range lifecycleMethods {
		wc.registerMethod(method, reg.handler(method), false)
	}
	// 挂到 channel，供 project.list 触发 ensureWatch（Python app_web_handlers.py:3164
	// _project_list 开头调 ensure_lifecycle_watch 的同位语义）。
	wc.lifecycleRegistry = reg
}

// EnsureLifecycleWatch 确保生命周期 watch 轮询在跑（project.list 触发点）。
// Python: lifecycle_handlers.py ensure_watch 经 channel.ensure_lifecycle_watch。
func (wc *WebChannel) EnsureLifecycleWatch() {
	if wc.lifecycleRegistry != nil {
		wc.lifecycleRegistry.ensureWatch()
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// call 经 E2A 转发到 AgentServer（Python lifecycle_handlers.py call :18-30，
// fetch_agent_unary timeout=120s）。
func (r *lifecycleHandlerRegistry) call(
	method, reqID string, params map[string]any, sessionID string,
) (bool, map[string]any) {
	ac := r.resolveClient()
	if ac == nil || !ac.ServerReady() {
		return false, map[string]any{"code": "INTERNAL_ERROR", "error": "AgentServer not ready"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifecycleForwardTimeoutSeconds)
	defer cancel()
	env := e2a.E2AFromAgentFields(reqID,
		e2a.WithFieldSessionID(sessionID),
		e2a.WithFieldReqMethod(method),
		e2a.WithFieldParams(params),
	)
	resp, err := ac.SendRequest(ctx, env)
	if err != nil {
		logger.Warn(logComponentLifecycle).Err(err).Str("method", method).
			Msg("lifecycle forward failed")
		return false, map[string]any{"code": "INTERNAL_ERROR", "error": err.Error()}
	}
	if resp != nil && resp.OK {
		return true, resp.Payload
	}
	payload := map[string]any{}
	if resp != nil && resp.Payload != nil {
		payload = resp.Payload
	}
	return false, payload
}

// handler(method) 闭包：转发 + 成功副作用（Python :144-240 逐步骤）。
func (r *lifecycleHandlerRegistry) handler(method string) methodHandler {
	return func(ws wsSender, reqID string, params map[string]any, sessionID string) {
		r.ensureWatch()
		// Python: params 非 dict 校验（:150-155）
		if params == nil {
			params = map[string]any{}
		}
		// 黑名单过滤：浏览器不可注入内部字段（:156-167）
		public := make(map[string]any, len(params))
		for k, v := range params {
			if !lifecycleParamBlacklist[k] {
				public[k] = v
			}
		}
		ok, payload := r.call(method, reqID, public, sessionID)
		if ok && r.onSessionDeleted != nil && lifecycleDeletedCallbacks[method] {
			// Python :169-181：results（单条退化为 [payload]）逐项回调。
			for _, item := range lifecycleResultItems(payload) {
				if okItem, _ := item["ok"].(bool); !okItem {
					continue
				}
				sid, _ := item["session_id"].(string)
				if sid == "" {
					continue
				}
				projectID, _ := item["project_id"].(string)
				r.onSessionDeleted(projectID, sid)
			}
		}
		// 先回调用方（Python :182-189）
		if ok {
			r.wc.sendResponse(ws, reqID, true, payload, "", "")
		} else {
			errMsg, _ := payload["error"].(string)
			code, _ := payload["code"].(string)
			r.wc.sendResponse(ws, reqID, false, nil, errMsg, code)
		}
		if !ok {
			return
		}
		// mark_sessions_idle（Python :190-198；Go 钩子默认 no-op）
		if lifecycleFinalizingMethods[method] {
			r.markSessionsIdle(completedSessionIDs(payload))
		}
		// unarchive 成功 → project.restored 同 scope 广播（Python :199-211；
		// Go scope 退化=全 clients broadcastEvent）
		if method == "session.unarchive" {
			projectIDs := map[string]bool{}
			for _, item := range lifecycleResultItems(payload) {
				if okItem, _ := item["ok"].(bool); !okItem {
					continue
				}
				restored, _ := item["restored"].(bool)
				if !restored {
					continue
				}
				if pid, _ := item["project_id"].(string); pid != "" {
					projectIDs[pid] = true
				}
			}
			for pid := range projectIDs {
				r.wc.broadcastEvent("project.restored", map[string]any{"project_id": pid})
			}
		}
		// 非 .list 成功 → 事件派生（Python :212-238）
		if method == "session.archived.list" || len(method) >= 5 && method[len(method)-5:] == ".list" {
			return
		}
		if _, hasOperationID := payload["operation_id"]; hasOperationID {
			// 受理未完成（后台收尾中）：事件由 watch 补发
			return
		}
		event := strings.ReplaceAll(method, ".archive", ".archived")
		event = strings.ReplaceAll(event, ".unarchive", ".unarchived")
		event = strings.ReplaceAll(event, ".delete", ".deleted")
		// project.sessions 批量特判（Python :220-221）
		if len(method) >= 16 && method[:16] == "project.sessions." {
			if method == "project.sessions.archive" {
				event = "session.archived"
			} else {
				event = "session.deleted"
			}
		}
		for _, item := range lifecycleResultItems(payload) {
			if okItem, _ := item["ok"].(bool); !okItem {
				continue
			}
			sid, _ := item["session_id"].(string)
			if sid == "" {
				continue
			}
			if (event == "session.archived" || event == "session.deleted") &&
				r.clearExpertProcessing != nil {
				r.clearExpertProcessing(sid)
			}
			// 定向发送：只发发起请求的这条连接（Python :232-234）
			r.wc.sendEventTo(ws, event, item)
		}
	}
}

// ensureWatch 确保 watch 轮询任务在跑（Python :105-112）。
func (r *lifecycleHandlerRegistry) ensureWatch() {
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	key := struct{}{}
	if done, exists := r.watchers[key]; exists {
		select {
		case <-done:
			// 已结束，重建
		default:
			return
		}
	}
	done := make(chan struct{})
	r.watchers[key] = done
	go r.watch(done)
}

// watch 每 2s 轮询 project.lifecycle events，按 revision 去重后补发事件。
// Python: lifecycle_handlers.py watch（:41-103）。
// 偏差登记：Python 同 scope 全部 ws 逐条 send_event；Go scope 单值化 →
// broadcastEvent 等价（个人版单用户）。
func (r *lifecycleHandlerRegistry) watch(done chan struct{}) {
	type revisionKey struct {
		event      string
		resourceID string
	}
	revisions := map[revisionKey]int{}
	first := true
	ticker := time.NewTicker(lifecycleWatchIntervalSeconds)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		r.wc.clientsMu.RLock()
		hasClients := len(r.wc.clients) > 0
		r.wc.clientsMu.RUnlock()
		if !hasClients {
			// 无连接：退出（Python watchers dict 语义等价——下轮 ensureWatch 重建）
			return
		}
		ok, payload := r.call("project.lifecycle", "lifecycle-watch", map[string]any{"events": true}, "")
		if !ok {
			// Python: DuplicateRequestIdError=warning，其余=debug
			logger.Debug(logComponentLifecycle).Msg("lifecycle watch poll failed")
			continue
		}
		events, _ := payload["events"].([]any)
		for _, rawEvent := range events {
			entry, entryOK := rawEvent.(map[string]any)
			if !entryOK {
				continue
			}
			eventName, _ := entry["event"].(string)
			kind, _ := entry["kind"].(string)
			completed, _ := entry["completed"].(bool)
			resourceID, _ := entry["resource_id"].(string)
			key := revisionKey{event: eventName, resourceID: resourceID}
			revision := 0
			if rev, exists := entry["revision"]; exists {
				if f, isFloat := rev.(float64); isFloat {
					revision = int(f)
				} else if i, isInt := rev.(int); isInt {
					revision = i
				}
			}
			if revisions[key] >= revision && revision > 0 {
				continue
			}
			revisions[key] = revision
			if first {
				continue
			}
			if completed && (kind == "archive" || kind == "delete") &&
				strings.HasPrefix(eventName, "session.") {
				r.markSessionsIdle([]string{resourceID})
			}
			// 补发本体事件 + completed 后缀事件（Python :71-88）
			entryResult, _ := entry["result"].(map[string]any)
			payloadOut := map[string]any{}
			for k, v := range entryResult {
				payloadOut[k] = v
			}
			if projectID, hasProject := entry["project_id"]; hasProject {
				if _, existsAlready := payloadOut["project_id"]; !existsAlready {
					payloadOut["project_id"] = projectID
				}
			}
			r.wc.broadcastEvent(eventName, payloadOut)
			if completed && (kind == "archive" || kind == "unarchive" || kind == "delete") {
				var suffix string
				switch kind {
				case "archive":
					suffix = "archived"
				case "unarchive":
					suffix = "unarchived"
				case "delete":
					suffix = "deleted"
				}
				base := eventName
				if idx := strings.LastIndexByte(base, '.'); idx >= 0 {
					base = base[:idx]
				}
				derived := base + "." + suffix
				// Python：delete 且 project 级未删成功除外（:84-88 简化为同源判断）
				r.wc.broadcastEvent(derived, payloadOut)
			}
		}
		first = false
	}
}

// completedSessionIDs 从 payload 中挑"真正收尾完成"的 session_id。
// Python: lifecycle_handlers.py _completed_session_ids（:114-128）。
func completedSessionIDs(payload map[string]any) []string {
	ids := make([]string, 0)
	for _, item := range lifecycleResultItems(payload) {
		if ok, _ := item["ok"].(bool); !ok {
			continue
		}
		if v, exists := item["finalizing"]; exists {
			if f, isBool := v.(bool); isBool && f {
				continue
			}
		}
		if v, exists := item["stop_pending"]; exists {
			if s, isBool := v.(bool); isBool && s {
				continue
			}
		}
		accepted, hasAccepted := item["accepted"].(bool)
		finalizing, hasFinalizing := item["finalizing"].(bool)
		if hasAccepted && accepted && (!hasFinalizing || finalizing != false) {
			// Python: accepted 且 finalizing is not False → 尚未真正收尾
			continue
		}
		if sid, _ := item["session_id"].(string); sid != "" {
			ids = append(ids, sid)
		}
	}
	return ids
}

// lifecycleResultItems results 列表（单条 payload 退化为 [payload]）。
// Python: lifecycle_handlers.py `payload.get("results", [payload])`。
func lifecycleResultItems(payload map[string]any) []map[string]any {
	if raw, exists := payload["results"]; exists {
		if list, isList := raw.([]any); isList {
			items := make([]map[string]any, 0, len(list))
			for _, entry := range list {
				if m, isMap := entry.(map[string]any); isMap {
					items = append(items, m)
				}
			}
			return items
		}
		if list, isList := raw.([]map[string]any); isList {
			return list
		}
	}
	if payload == nil {
		return nil
	}
	return []map[string]any{payload}
}

