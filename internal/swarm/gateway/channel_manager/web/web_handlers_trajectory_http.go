// 轨迹 HTTP 读面（22.7）。
// Python: gateway/channel_manager/web/trajectory_http.py 全量——8 条 GET 路由
// （/api/trajectory 前缀）、error boundary 中间件、origin 门、会话归属校验、
// chunked blob 重组与 zip 导出。RPC 业务面在 AgentServer TrajectoryHost，
// 本文件只做 HTTP 语义（Python 同款分层：TrajectoryHttpService 盖在 fetch 上）。
package web

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	commonpkg "github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/wsorigin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// TrajectoryHTTPAPIPrefix 轨迹 HTTP 路由前缀。Python :44 TRAJECTORY_API_PREFIX。
	TrajectoryHTTPAPIPrefix = "/api/trajectory"
	// trajectoryMaxBlobChunks 单次 blob 拉取块数上限（防对端卡死/无限流）。
	// Python :88 _MAX_BLOB_CHUNKS。
	trajectoryMaxBlobChunks = 4096
	// trajectoryMaxSequenceRequest 单次 sequences 请求 hash 数上限。Python :87。
	trajectoryMaxSequenceRequest = 200
	// trajectoryMaxSQLiteInteger 整数 query 上界（SQLite 整数域）。
	// Python _MAX_SQLITE_INTEGER。
	trajectoryMaxSQLiteInteger = int64(math.MaxInt64)
	// trajectoryMaxIntegerQueryChars 整数 query 允许的最大字符数。Python :89。
	trajectoryMaxIntegerQueryChars = 19
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// trajectoryTraceIDPattern 32 位十六进制 trace_id。Python :84 _TRACE_ID_PATTERN。
	trajectoryTraceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// trajectorySpanIDPattern 16 位十六进制 span_id。Python :85 _SPAN_ID_PATTERN。
	trajectorySpanIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	// trajectorySeqHashPattern 64 位十六进制序列哈希。Python :86 _SEQUENCE_HASH_PATTERN。
	trajectorySeqHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// trajectoryUnavailableCodes 传输层不可用错误码 → 503。Python :70-79。
	trajectoryUnavailableCodes = map[string]bool{
		"SERVICE_UNAVAILABLE": true,
		"RUNTIME_WARMING":     true,
		"RUNTIME_DRAINING":    true,
		"RUNTIME_FAILED":      true,
		"RUNTIME_QUEUE_FULL":  true,
		"REQUEST_CANCELLED":   true,
	}
	// trajectoryTimeoutCode 传输层超时错误码 → 504。Python :82。
	trajectoryTimeoutCode = "AGENT_SERVER_TIMEOUT"
)

// trajectoryQueryFailed blob 拉取中已带 HTTP 响应的失败。
// Python :513 _QueryFailed。
type trajectoryQueryFailed struct {
	status  int
	headers map[string]string
	body    map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterTrajectoryHTTPRoutes 挂载 /api/trajectory 八条 GET 读路由。
// Python :580-805 attach_trajectory_routes。
func RegisterTrajectoryHTTPRoutes(r chi.Router, wc *WebChannel) {
	checker := wsorigin.NewOriginChecker()
	r.Route(TrajectoryHTTPAPIPrefix, func(rt chi.Router) {
		rt.Use(trajectoryErrorBoundary)
		rt.NotFound(trajectoryNotFound)
		rt.MethodNotAllowed(trajectoryMethodNotAllowed)

		rt.Get("/sessions/{session_id}/subjects", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			after, okResp := trajectoryParseIntegerQuery(req.URL.Query().Get("after_revision"), "after_revision")
			if okResp != nil {
				okResp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.subjects.list", map[string]any{
				"session_id":     sid,
				"after_revision": after,
			})
		})

		rt.Get("/sessions/{session_id}/stream-frames", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			q := req.URL.Query()
			since, okResp := trajectoryParseIntegerQuery(q.Get("since_frame_seq"), "since_frame_seq")
			if okResp != nil {
				okResp.write(w)
				return
			}
			limit, okResp := trajectoryParseIntegerQuery(q.Get("limit"), "limit")
			if okResp != nil {
				okResp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.stream_frames.get", map[string]any{
				"session_id":      sid,
				"since_frame_seq": since,
				"limit":           limit,
			})
		})

		rt.Get("/sessions/{session_id}/sequences", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			q := req.URL.Query()
			since, okResp := trajectoryParseIntegerQuery(q.Get("since_revision"), "since_revision")
			if okResp != nil {
				okResp.write(w)
				return
			}
			// Python :710 requested = [v for v in hashes.split(",") if v]。
			var hashes []string
			for _, value := range strings.Split(q.Get("hashes"), ",") {
				if value != "" {
					hashes = append(hashes, value)
				}
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.sequences.get", map[string]any{
				"session_id":     sid,
				"hashes":         hashes,
				"since_revision": since,
			})
		})

		rt.Get("/sessions/{session_id}/archive", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryExportArchive(w, req, wc, sid)
		})

		rt.Get("/sessions/{session_id}/checkpoints", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.checkpoints.get", map[string]any{
				"session_id": sid,
			})
		})

		rt.Get("/sessions/{session_id}/usage", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.usage.get", map[string]any{
				"session_id": sid,
			})
		})

		rt.Get("/sessions/{session_id}/subjects/{subject_id}/records", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			q := req.URL.Query()
			since, okResp := trajectoryParseIntegerQuery(q.Get("since_revision"), "since_revision")
			if okResp != nil {
				okResp.write(w)
				return
			}
			limit, okResp := trajectoryParseIntegerQuery(q.Get("limit"), "limit")
			if okResp != nil {
				okResp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryJSONQuery(w, req, wc, "trajectory.subject.get", map[string]any{
				"session_id":     sid,
				"subject_id":     chi.URLParam(req, "subject_id"),
				"since_revision": since,
				"limit":          limit,
			})
		})

		rt.Get("/sessions/{session_id}/traces/{trace_id}/spans/{span_id}/raw", func(w http.ResponseWriter, req *http.Request) {
			if resp := trajectoryValidateOrigin(req, checker); resp != nil {
				resp.write(w)
				return
			}
			sid := chi.URLParam(req, "session_id")
			if resp := trajectoryValidateAccess(req, wc, sid); resp != nil {
				resp.write(w)
				return
			}
			trajectoryGetRawRecord(w, req, wc, sid,
				chi.URLParam(req, "trace_id"), chi.URLParam(req, "span_id"))
		})

		// ─── 诊断 HTTP 代理面（22.9，diagnosis_http.py 同位挂载；同 boundary 同 origin 门）───
		RegisterDiagnosisHTTPRoutes(rt, wc)
	})
}

// TrajectoryErrorStatus 返回 AgentServer 错误载荷承载的 HTTP status。
// Python :90-103 error_status。
func TrajectoryErrorStatus(code string, reportedStatus any) int {
	if status, isNum := reportedStatus.(float64); isNum && status >= 100 && status <= 599 {
		return int(status)
	}
	if trajectoryUnavailableCodes[code] {
		return 503
	}
	if code == trajectoryTimeoutCode {
		return 504
	}
	logger.Warn(logComponent).Str("code", code).
		Msg("[trajectory] error payload has no usable status, using 500")
	return 500
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trajectoryHTTPResponse 组装好的 HTTP 响应（error boundary 语义下的私有形状）。
type trajectoryHTTPResponse struct {
	status  int
	headers map[string]string
	body    []byte
}

// write 落写响应（no-store 恒置，Python error boundary :616）。
func (resp *trajectoryHTTPResponse) write(w http.ResponseWriter) {
	for key, value := range resp.headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.status)
	if len(resp.body) > 0 {
		_, _ = w.Write(resp.body)
	}
}

// trajectoryErrorResponse 错误响应。Python _error_response。
func trajectoryErrorResponse(message, code string, status int) *trajectoryHTTPResponse {
	body, _ := json.Marshal(map[string]any{"error": message, "code": code})
	return &trajectoryHTTPResponse{status: status, body: body}
}

// trajectoryNotFound 404 兜底。Python error boundary :619-621。
func trajectoryNotFound(w http.ResponseWriter, _ *http.Request) {
	trajectoryErrorResponse("trajectory route not found", "NOT_FOUND", 404).write(w)
}

// trajectoryMethodNotAllowed 405 兜底。Python error boundary :622-631。
func trajectoryMethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	trajectoryErrorResponse("trajectory method not allowed", "METHOD_NOT_ALLOWED", 405).write(w)
}

// trajectoryErrorBoundary 捕获框架级异常。Python :608-618 error boundary。
func trajectoryErrorBoundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("[trajectory] unhandled HTTP request failure",
					"path", req.URL.Path, "panic", rec)
				trajectoryErrorResponse("trajectory request failed", "TRAJECTORY_REQUEST_FAILED", 500).write(w)
			}
		}()
		next.ServeHTTP(w, req)
	})
}

// trajectoryValidateOrigin 浏览器 origin 门。Python :906-943 _validate_http_origin。
// 开关关闭直接放行；cross-site 拒绝；origin/referer/host 组合判定对齐。
func trajectoryValidateOrigin(req *http.Request, checker *wsorigin.OriginChecker) *trajectoryHTTPResponse {
	if !checker.IsEnabled() {
		return nil
	}
	fetchSite := strings.ToLower(strings.TrimSpace(req.Header.Get("Sec-Fetch-Site")))
	if fetchSite == "cross-site" {
		slog.Warn("[trajectory] HTTP cross-site request rejected",
			"path", req.URL.Path, "host", req.Host)
		return trajectoryErrorResponse("origin not allowed", "FORBIDDEN_ORIGIN", 403)
	}
	origin := req.Header.Get("Origin")
	if origin != "" && checker.IsAllowed(origin) {
		return nil
	}
	if origin == "" && trajectoryIsAllowedRequestHost(req, checker) {
		fetchMetadataAllows := fetchSite == "same-origin" || fetchSite == "none"
		referer := req.Header.Get("Referer")
		refererAllows := fetchSite == "" && referer != "" && checker.IsAllowed(referer)
		nonBrowserAllows := fetchSite == "" && referer == "" && checker.IsAllowed("")
		if fetchMetadataAllows || refererAllows || nonBrowserAllows {
			return nil
		}
	}
	slog.Warn("[trajectory] HTTP request rejected",
		"path", req.URL.Path, "host", req.Host,
		"origin", origin, "fetch_site", fetchSite)
	return trajectoryErrorResponse("origin not allowed", "FORBIDDEN_ORIGIN", 403)
}

// trajectoryIsAllowedRequestHost 请求 Host 是否在白名单。Python _is_allowed_request_host。
func trajectoryIsAllowedRequestHost(req *http.Request, checker *wsorigin.OriginChecker) bool {
	allowed := checker.GetAllowedHosts()
	if len(allowed) == 0 {
		return false
	}
	host := strings.ToLower(req.Host)
	if idx := strings.LastIndex(host, ":"); idx > 0 {
		host = host[:idx]
	}
	return allowed[host]
}

// trajectoryParseIntegerQuery 解析非负整数 query。Python _parse_integer_query。
// 非法 → 400 BAD_REQUEST；越界 → 400 BAD_REQUEST。
func trajectoryParseIntegerQuery(raw, name string) (int64, *trajectoryHTTPResponse) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	if len(value) > trajectoryMaxIntegerQueryChars {
		return 0, trajectoryErrorResponse(name+" must be an integer", "BAD_REQUEST", 400)
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 || parsed > trajectoryMaxSQLiteInteger {
		return 0, trajectoryErrorResponse(name+" must be an integer", "BAD_REQUEST", 400)
	}
	return parsed, nil
}

// trajectoryValidateAccess 会话归属与形态校验。Python :370-408 _validate_access。
// 经 session.get_metadata RPC（metadata_loader 的 Go 等价面）。
func trajectoryValidateAccess(req *http.Request, wc *WebChannel, sessionID string) *trajectoryHTTPResponse {
	normalized := strings.TrimSpace(sessionID)
	if normalized != sessionID || !commonpkg.IsValidSessionID(normalized) {
		return trajectoryErrorResponse("invalid session_id", "BAD_REQUEST", 400)
	}
	// 嵌套 unary 必须用独立 request-id：继承原 X-Request-Id 时，外层 trajectory
	// RPC 与本校验 RPC 在 agentClient.messageQueues 里同 key 冲突——先到者超时
	// 后 drainAndRemoveQueue 把 rid 标进 cancelledRequests（只增不减），同一
	// HTTP 请求的外层 RPC 响应会被 cancelled 分支静默吞，读面恒 60s 超时
	// （D-22.11-2 实证）。Python 对照：_validate_access 用注入的本地
	// metadata_loader（trajectory_http.py），本就不发 RPC；Go 的嵌套 RPC 至少
	// 需 rid 隔离。
	nestedReq := req.Clone(req.Context())
	nestedReq.Header.Del("X-Request-Id")
	metadataResult := runUnaryInternal(nestedReq, wc, "session.get_metadata",
		map[string]any{"session_id": normalized}, false, false)
	if metadataResult.status >= 500 {
		return trajectoryErrorResponse("session lookup failed", "SESSION_LOOKUP_FAILED", 500)
	}
	if metadataResult.status >= 400 {
		return trajectoryErrorResponse("session not found", "NOT_FOUND", 404)
	}
	data, _ := metadataResult.body["data"].(map[string]any)
	if len(data) == 0 {
		return trajectoryErrorResponse("session not found", "NOT_FOUND", 404)
	}
	rawMode, _ := data["mode"].(string)
	if strings.TrimSpace(rawMode) == "" {
		return trajectoryErrorResponse(
			"trajectory UI supports known Agent sessions only", "UNSUPPORTED_SESSION_MODE", 403)
	}
	// Python metadata.mode 存创建入口已 deprecate 的 canonical；Go 存原串
	// （偏差 D-22.7-3），故此处套 CanonicalizeMode（含 deprecation map）归一，
	// 最终判定与 Python _validate_access 一致（"agent"→agent.work.normal）。
	normalizedMode := schema.CanonicalizeMode(rawMode)
	teamName, _ := data["team_name"].(string)
	teamName = strings.TrimSpace(teamName)
	singleAgentSession := schema.IsSingleAgentMode(normalizedMode) && teamName == ""
	teamSession := schema.IsTeamMode(normalizedMode) && teamName != ""
	if !singleAgentSession && !teamSession {
		return trajectoryErrorResponse(
			"trajectory UI supports Agent and Team sessions only", "UNSUPPORTED_SESSION_MODE", 403)
	}
	return nil
}

// trajectoryFailure AgentServer 失败载荷 → HTTP 响应。Python _failure + error_status。
func trajectoryFailure(payload map[string]any) *trajectoryHTTPResponse {
	errMsg, _ := payload["error"].(string)
	code, _ := payload["code"].(string)
	if code == "" {
		code = "TRAJECTORY_QUERY_FAILED"
	}
	return trajectoryErrorResponse(errMsg, code, TrajectoryErrorStatus(code, payload["status"]))
}

// trajectoryJSONQuery JSON 查询语义。Python :408-435 _json_query。
// chunked → 重组后回 JSON；否则剥 result 包装；失败按 error_status 映射。
func trajectoryJSONQuery(w http.ResponseWriter, req *http.Request, wc *WebChannel, method string, params map[string]any) {
	result, resp := trajectoryJSONQueryInternal(req, wc, method, params)
	if resp != nil {
		resp.write(w)
		return
	}
	body, _ := json.Marshal(result)
	(&trajectoryHTTPResponse{
		status:  200,
		headers: map[string]string{"Content-Type": "application/json; charset=utf-8"},
		body:    body,
	}).write(w)
}

// trajectoryJSONQueryInternal JSON 查询内部：返回剥包结果或失败响应。
func trajectoryJSONQueryInternal(req *http.Request, wc *WebChannel, method string, params map[string]any) (map[string]any, *trajectoryHTTPResponse) {
	result := runUnaryInternal(req, wc, method, params, false, false)
	if result.status >= 400 {
		code, message := trajectoryErrFromEnvelope(result.body)
		return nil, trajectoryErrorResponse(message, code, result.status)
	}
	data, _ := result.body["data"].(map[string]any)
	if data == nil {
		return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
	}
	if chunked, _ := data["chunked"].(bool); chunked {
		raw, resp := trajectoryPayloadBytes(req, wc, data)
		if resp != nil {
			return nil, resp
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil || body == nil {
			logger.Error(logComponent).Str("method", method).
				Msg("[trajectory] chunked JSON body was not an object")
			return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
		}
		return body, nil
	}
	resultBody, _ := data["result"].(map[string]any)
	if resultBody == nil {
		return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
	}
	return resultBody, nil
}

// trajectoryErrFromEnvelope 从 REST envelope 抽错误码与消息。
func trajectoryErrFromEnvelope(body map[string]any) (string, string) {
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		return "TRAJECTORY_QUERY_FAILED", "request failed"
	}
	code, _ := errObj["code"].(string)
	message, _ := errObj["message"].(string)
	if code == "" {
		code = "TRAJECTORY_QUERY_FAILED"
	}
	if message == "" {
		message = "request failed"
	}
	return code, message
}

// trajectoryExportArchive 导出会话轨迹 zip。Python :143-199 export_archive。
func trajectoryExportArchive(w http.ResponseWriter, req *http.Request, wc *WebChannel, sessionID string) {
	result := runUnaryInternal(req, wc, "trajectory.archive.open",
		map[string]any{"session_id": sessionID}, false, false)
	if result.status >= 400 {
		code, message := trajectoryErrFromEnvelope(result.body)
		trajectoryErrorResponse(message, code, result.status).write(w)
		return
	}
	data, _ := result.body["data"].(map[string]any)
	if data == nil {
		trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500).write(w)
		return
	}
	// Python :174 AgentServer 先建 zip；非 chunked 形状即对端实现漂移，判 500。
	raw, resp := trajectoryPayloadBytes(req, wc, data)
	if resp != nil {
		resp.write(w)
		return
	}
	(&trajectoryHTTPResponse{
		status: 200,
		headers: map[string]string{
			"Content-Type":        "application/zip",
			"Content-Disposition": `attachment; filename="trajectory-` + sessionID + `.trajectory.zip"`,
		},
		body: raw,
	}).write(w)
}

// trajectoryGetRawRecord 无损原始 OTLP 记录。Python :329-368 get_raw_record。
func trajectoryGetRawRecord(w http.ResponseWriter, req *http.Request, wc *WebChannel, sessionID, traceID, spanID string) {
	normalizedTrace := strings.ToLower(strings.TrimSpace(traceID))
	normalizedSpan := strings.ToLower(strings.TrimSpace(spanID))
	if !trajectoryTraceIDPattern.MatchString(normalizedTrace) {
		trajectoryErrorResponse("invalid trace_id", "BAD_REQUEST", 400).write(w)
		return
	}
	if !trajectorySpanIDPattern.MatchString(normalizedSpan) {
		trajectoryErrorResponse("invalid span_id", "BAD_REQUEST", 400).write(w)
		return
	}
	// raw_get 的 payload 即 blob 信封（chunked），重组后以 JSON 原字节回，
	// 不经 result 剥包。Python :349-368。
	frame := runUnaryInternal(req, wc, "trajectory.raw.get", map[string]any{
		"session_id": sessionID,
		"trace_id":   normalizedTrace,
		"span_id":    normalizedSpan,
	}, false, false)
	if frame.status >= 400 {
		code, message := trajectoryErrFromEnvelope(frame.body)
		trajectoryErrorResponse(message, code, frame.status).write(w)
		return
	}
	data, _ := frame.body["data"].(map[string]any)
	raw, resp := trajectoryPayloadBytes(req, wc, data)
	if resp != nil {
		resp.write(w)
		return
	}
	(&trajectoryHTTPResponse{
		status:  200,
		headers: map[string]string{"Content-Type": "application/json; charset=utf-8"},
		body:    raw,
	}).write(w)
}

// trajectoryPayloadBytes 分块拉取 blob 并重组。Python :465-512 _copy_blob。
// no-progress 判 500；超块数上限判 TRAJECTORY_EXPORT_TOO_LARGE；finally 关 blob。
func trajectoryPayloadBytes(req *http.Request, wc *WebChannel, payload map[string]any) ([]byte, *trajectoryHTTPResponse) {
	exportID, _ := payload["export_id"].(string)
	var assembled []byte
	offset := int64(0)
	chunks := 0
	defer func() {
		frame := runUnaryInternal(req, wc, "trajectory.blob.close",
			map[string]any{"export_id": exportID}, false, false)
		_ = frame
	}()
	for {
		frame := runUnaryInternal(req, wc, "trajectory.blob.read",
			map[string]any{"export_id": exportID, "offset": offset}, false, false)
		if frame.status >= 400 {
			code, message := trajectoryErrFromEnvelope(frame.body)
			return nil, trajectoryErrorResponse(message, code, frame.status)
		}
		data, _ := frame.body["data"].(map[string]any)
		if data == nil {
			return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
		}
		encoded, _ := data["data"].(string)
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
		}
		assembled = append(assembled, decoded...)
		chunks++
		done, _ := data["done"].(bool)
		if done {
			return assembled, nil
		}
		nextOffset, ok := trajectoryBlobNextOffset(data["next_offset"])
		if !ok || nextOffset <= offset {
			// 对端反复报同一窗口会永久自旋；fail closed。Python :489-501。
			slog.Warn("[trajectory] blob read made no progress",
				"export_id", exportID, "offset", offset)
			return nil, trajectoryErrorResponse("trajectory query failed", "TRAJECTORY_QUERY_FAILED", 500)
		}
		if chunks >= trajectoryMaxBlobChunks {
			return nil, trajectoryErrorResponse(
				"trajectory export exceeds the chunk limit", "TRAJECTORY_EXPORT_TOO_LARGE", 500)
		}
		offset = nextOffset
	}
}

// trajectoryBlobNextOffset 解析对端 next_offset。Python :527-533 _blob_next_offset。
func trajectoryBlobNextOffset(value any) (int64, bool) {
	number, isNum := value.(float64)
	if !isNum {
		return 0, false
	}
	return int64(number), true
}
