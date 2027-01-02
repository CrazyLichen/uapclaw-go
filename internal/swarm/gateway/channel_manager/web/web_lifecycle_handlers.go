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
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 常量 ────────────────────────────

// lifecycleHandlerRegistry lifecycle 面的运行时状态（watcher 登记表）。
type lifecycleHandlerRegistry struct {
	// wc 目标 channel
	wc *WebChannel
	// resolveClient 惰性取 AgentClient（Python resolve_client）
	resolveClient func() *routing.AgentClient
	// onSessionDeleted 会话删除成功后的跟进回调（注册处未传 → nil no-op）
	onSessionDeleted func(projectID, sessionID string)
	// markSessionsIdle 收尾完成后的 busy 清理钩子。
	// Python lifecycle_handlers.py:130-148 mark_sessions_idle（dict.fromkeys 去重后
	// 逐个 channel.clear_session_busy）。
	markSessionsIdle func(sessionIDs []string)
	// clearExpertProcessing 事件派生时的专家处理清理钩子。
	// Python lifecycle_handlers.py:225-228 channel.clear_expert_processing。
	clearExpertProcessing func(sessionID string)

	// watchMu 保护 watchers
	watchMu sync.Mutex
	// watchers scope → watch 退出通道。
	// 偏差登记：Go WebChannel 无 user_id/_web_routing（单用户个人版）→
	// scope 恒为单值，watcher 单实例。
	watchers map[struct{}]chan struct{}
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// logComponentLifecycle 日志组件（web 包已有 logComponent 则复用；此处独立命名防冲突）
	logComponentLifecycle = logger.ComponentChannel
	// lifecycleForwardTimeout lifecycle 转发超时。
	// Python: lifecycle_handlers.py:28 timeout_seconds=120
	lifecycleForwardTimeout = 120 * time.Second
	// lifecycleWatchInterval watch 轮询间隔。
	// Python: lifecycle_handlers.py watch 循环 2s
	lifecycleWatchInterval = 2 * time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────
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
	"_lifecycle_stage":       true,
	"operation_id":           true,
	"generation":             true,
	"stopped_cron_jobs":      true,
	"deleted_cron_jobs":      true,
	"completed_cron_job_ids": true,
}

// lifecycleFinalizingMethods 成功后需 mark_sessions_idle 的方法。
// Python: lifecycle_handlers.py:190-198。
var lifecycleFinalizingMethods = map[string]bool{
	"session.archive":                  true,
	"session.delete":                   true,
	"project.sessions.archive":         true,
	"project.sessions.delete_archived": true,
}

// lifecycleDeletedCallbacks 成功后触发 on_session_deleted 回调的方法。
// Python: lifecycle_handlers.py:169-181（注册处未传回调 → no-op）。
var lifecycleDeletedCallbacks = map[string]bool{
	"session.delete":                   true,
	"project.sessions.delete_archived": true,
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
		wc:               wc,
		resolveClient:    resolveClient,
		onSessionDeleted: onSessionDeleted,
		markSessionsIdle: func(sessionIDs []string) {
			// Python: for sid in dict.fromkeys(session_ids): clear(sid)
			seen := make(map[string]struct{}, len(sessionIDs))
			for _, sid := range sessionIDs {
				if _, dup := seen[sid]; dup {
					continue
				}
				seen[sid] = struct{}{}
				wc.clearSessionBusy(sid)
			}
		},
		clearExpertProcessing: wc.clearExpertProcessing,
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
	ctx, cancel := context.WithTimeout(context.Background(), lifecycleForwardTimeout)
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
				// Python item.get("ok", True)：ok 字段缺失视为成功
				// （Go 单会话删除 payload 无 ok 键，按缺失即 false 会吞掉事件）
				if okItem, exists := item["ok"]; exists {
					if b, isBool := okItem.(bool); isBool && !b {
						continue
					}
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
		// mark_sessions_idle（Python :190-198）
		if lifecycleFinalizingMethods[method] {
			r.markSessionsIdle(completedSessionIDs(payload))
		}
		// unarchive 成功 → project.restored 同 scope 广播（Python :199-211；
		// Go scope 退化=全 clients broadcastEvent）
		if method == "session.unarchive" {
			projectIDs := map[string]bool{}
			for _, item := range lifecycleResultItems(payload) {
				// Python item.get("ok", True)：ok 字段缺失视为成功
				// （Go 单会话删除 payload 无 ok 键，按缺失即 false 会吞掉事件）
				if okItem, exists := item["ok"]; exists {
					if b, isBool := okItem.(bool); isBool && !b {
						continue
					}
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
		// 非 .list 成功 → 事件派生（Python :212-238 逐分支）
		if method == "session.archived.list" || len(method) >= 5 && method[len(method)-5:] == ".list" {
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
		// Python :222-234：session.*/project.sessions.* 逐条定向发送——
		// 即使 accepted/finalizing（payload 带 operation_id）也要发，
		// 否则前端拿不到 session.deleted、列表条目不会消失（0.5.1 删除不刷新根因之一）
		if strings.HasPrefix(method, "session.") || strings.HasPrefix(method, "project.sessions.") {
			hasOperationID := false
			if _, exists := payload["operation_id"]; exists {
				hasOperationID = true
			}
			for _, item := range lifecycleResultItems(payload) {
				// Python item.get("ok", True)：ok 字段缺失视为成功
				// （Go 单会话删除 payload 无 ok 键，按缺失即 false 会吞掉事件）
				if okItem, exists := item["ok"]; exists {
					if b, isBool := okItem.(bool); isBool && !b {
						continue
					}
				}
				sid, _ := item["session_id"].(string)
				if sid == "" {
					continue
				}
				sessionClosed := (event == "session.archived" || event == "session.deleted") && !hasOperationID
				if sessionClosed && r.clearExpertProcessing != nil {
					r.clearExpertProcessing(sid)
				}
				// 定向发送：只发发起请求的这条连接（Python :232-234）
				r.wc.sendEventTo(ws, event, item)
			}
			return
		}
		// Python :235-238：其余方法仅受理已同步完成时回事件
		if _, exists := payload["operation_id"]; exists {
			return
		}
		if method == "project.delete" {
			if deleted, _ := payload["deleted"].(bool); !deleted {
				return
			}
		}
		r.wc.sendEventTo(ws, event, payload)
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
	ticker := time.NewTicker(lifecycleWatchInterval)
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
		// Python: fetch_agent_unary 内部 _new_fetch_request_id() 每次换号
		// （e2a_proxy.py:52-66）——request_id 是响应路由唯一键，同一连接上
		// 复用同一 id 会被 AgentClient 的 cancelled 残留标记静默丢弃，
		// 轮询会整体停摆（0.5.1 删除不刷新根因之二）。
		ok, payload := r.call("project.lifecycle", "fetch-watch-"+hexUUID(), map[string]any{"events": true}, "")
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
			// Python :59：resource_id/revision/project_id 都在 entry.payload 内
			payloadIn, _ := entry["payload"].(map[string]any)
			if payloadIn == nil {
				continue
			}
			kind, _ := entry["kind"].(string)
			completed, _ := entry["completed"].(bool)
			resourceID, _ := payloadIn["resource_id"].(string)
			key := revisionKey{event: eventName, resourceID: resourceID}
			// Python :60-63：previous 初值 -1，revision <= previous 跳过
			previous := -1
			if stored, exists := revisions[key]; exists {
				previous = stored
			}
			revision := 0
			if rev, isFloat := payloadIn["revision"].(float64); isFloat {
				revision = int(rev)
			} else if i, isInt := payloadIn["revision"].(int); isInt {
				revision = i
			}
			if revision <= previous {
				continue
			}
			revisions[key] = revision
			if completed && (kind == "archive" || kind == "delete") &&
				strings.HasPrefix(eventName, "session.") {
				r.markSessionsIdle([]string{resourceID})
			}
			if first {
				continue
			}
			// 补发本体事件（payload 为投影载荷，Python :69-70）
			r.wc.broadcastEvent(eventName, payloadIn)
			if !completed || kind != "archive" && kind != "unarchive" && kind != "delete" {
				continue
			}
			// Python :71-75：delete 且 project 级未删成功除外
			entryResult, _ := entry["result"].(map[string]any)
			if entryResult == nil {
				entryResult = map[string]any{}
			}
			if kind == "delete" && strings.HasPrefix(eventName, "project.") {
				if deleted, _ := entryResult["deleted"].(bool); !deleted {
					continue
				}
			}
			var suffix string
			switch kind {
			case "archive":
				suffix = "archived"
			case "unarchive":
				suffix = "unarchived"
			case "delete":
				suffix = "deleted"
			}
			// Python :83：派生事件名取 event 首段（session → session.deleted），
			// 不是截尾（截尾会产出前端不认识的 session.lifecycle.deleted）
			base := eventName
			if idx := strings.IndexByte(base, '.'); idx >= 0 {
				base = base[:idx]
			}
			// Python :84-88：{**result, project_id: payload.project_id}
			payloadOut := map[string]any{}
			for k, v := range entryResult {
				payloadOut[k] = v
			}
			payloadOut["project_id"] = payloadIn["project_id"]
			r.wc.broadcastEvent(base+"."+suffix, payloadOut)
		}
		first = false
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// completedSessionIDs 从 payload 中挑"真正收尾完成"的 session_id。
// Python: lifecycle_handlers.py _completed_session_ids（:114-128）。
func completedSessionIDs(payload map[string]any) []string {
	ids := make([]string, 0)
	for _, item := range lifecycleResultItems(payload) {
		// Python :119 not item.get("ok", True)：ok 缺失视为成功
		if okItem, exists := item["ok"]; exists {
			if b, isBool := okItem.(bool); isBool && !b {
				continue
			}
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
		if hasAccepted && accepted && (!hasFinalizing || finalizing) {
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
