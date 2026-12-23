// diagnosis.* 请求的 Gateway HTTP 代理（22.9）。
// Python: gateway/channel_manager/web/diagnosis_http.py 一比一。
// 诊断服务跑在 AgentServer Worker；这些路由保持浏览器契约（路径、body、错误
// 形态），只做 origin 门、绑定 body、以 diagnosis.* E2A 请求转发并把应答映射
// 回 HTTP。路由挂在轨迹前缀下共享其 origin 门与 error boundary。
package web

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/wsorigin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// 诊断代理常量（Python diagnosis_http.py:33-41）
const (
	// DiagnosisChannelIdWeb 诊断代理渠道（Python DIAGNOSIS_CHANNEL_ID）
	DiagnosisChannelIdWeb = "web"
	// maxDiagnosisBodyBytes 请求 body 上限（Python _MAX_BODY_BYTES）
	maxDiagnosisBodyBytes = 64 * 1024
	// diagnosisTimeoutCode 传输超时错误码（Python _TIMEOUT_CODE）
	diagnosisTimeoutCode = "AGENT_SERVER_TIMEOUT"
)

// diagnosisUnavailableCodes 未经诊断服务即失败的传输错误码闭集（Python _UNAVAILABLE_CODES）
var diagnosisUnavailableCodes = map[string]bool{
	"SERVICE_UNAVAILABLE": true,
	"RUNTIME_WARMING":     true,
	"RUNTIME_DRAINING":    true,
	"RUNTIME_FAILED":      true,
	"RUNTIME_QUEUE_FULL":  true,
	"REQUEST_CANCELLED":   true,
}

// DiagnosisErrorStatus 返回 AgentServer 错误载荷携带的 HTTP 状态（Python diagnosis_http.py:65 error_status）。
// 诊断错误带 status；未到达诊断服务的传输失败按 code 映射；其余 500。
func DiagnosisErrorStatus(code string, reportedStatus any) int {
	// JSON 线上为 float64；进程内调用方为 int。bool 不是合法状态码。
	switch status := reportedStatus.(type) {
	case float64:
		if status >= 100 && status <= 599 {
			return int(status)
		}
	case int:
		if !isBoolAny(reportedStatus) && status >= 100 && status <= 599 {
			return status
		}
	}
	if diagnosisUnavailableCodes[code] {
		return 503
	}
	if code == diagnosisTimeoutCode {
		return 504
	}
	logger.Warn(logComponent).Str("code", code).
		Msg("[diagnosis] error payload has no usable status, using 500")
	return 500
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterDiagnosisHTTPRoutes 挂载 diagnosis.* 六条代理路由（Python attach_diagnosis_routes diagnosis_http.py:113）。
// 并入轨迹路由的 /api/trajectory 子路由组（同 boundary 同 origin 门；chi 不允许
// 重复 Mount 同一路径，Python FastAPI 同 app 挂载等价于此）。
func RegisterDiagnosisHTTPRoutes(rt chi.Router, wc *WebChannel) {
	checker := wsorigin.NewOriginChecker()
	{
		base := "/sessions/{session_id}/diagnoses"

		rt.Post(base, func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisRun), 202, true)
		})
		rt.Get(base, func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisList), 200, false)
		})
		rt.Get(base+"/{diagnosis_id}", func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisGet), 200, false)
		})
		rt.Post(base+"/{diagnosis_id}/cancel", func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisCancel), 200, false)
		})
		rt.Delete(base+"/{diagnosis_id}", func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisDelete), 204, false)
		})
		rt.Post(base+"/{diagnosis_id}/ttse", func(w http.ResponseWriter, req *http.Request) {
			diagnosisProxy(w, req, wc, checker, string(schema.ReqMethodDiagnosisTtseTrigger), 200, true)
		})
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// diagnosisProxy 通用转发：origin 门 → 绑定 body → diagnosis.* E2A → 映射回 HTTP
// （Python proxy diagnosis_http.py:126-168）。
func diagnosisProxy(w http.ResponseWriter, req *http.Request, wc *WebChannel,
	checker *wsorigin.OriginChecker, method string, successStatus int, withBody bool) {
	if resp := trajectoryValidateOrigin(req, checker); resp != nil {
		resp.write(w)
		return
	}
	sid := chi.URLParam(req, "session_id")
	params := map[string]any{"session_id": sid}
	if diagnosisID := chi.URLParam(req, "diagnosis_id"); diagnosisID != "" {
		params["diagnosis_id"] = diagnosisID
	}
	if withBody {
		body, badResp := diagnosisReadJSONObject(req)
		if badResp != nil {
			badResp.write(w)
			return
		}
		params["request"] = body
	}
	ok, payload := diagnosisFetchFn(req, wc, method, params)
	if !ok {
		code, message, status := diagnosisErrFromPayload(payload)
		diagnosisJSONError(w, message, code, DiagnosisErrorStatus(code, status))
		return
	}
	if successStatus == 204 {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(204)
		return
	}
	diagnosisJSON(w, payload, successStatus)
}

// diagnosisReadJSONObject 读并绑定 JSON 对象 body（Python _read_json_object diagnosis_http.py:81-91）
func diagnosisReadJSONObject(req *http.Request) (map[string]any, *trajectoryHTTPResponse) {
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxDiagnosisBodyBytes+1))
	if err != nil {
		return nil, trajectoryErrorResponse("request body read failed", "BAD_REQUEST", 400)
	}
	if len(raw) > maxDiagnosisBodyBytes {
		return nil, trajectoryErrorResponse("request body is too large", "BAD_REQUEST", 400)
	}
	var body map[string]any
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, trajectoryErrorResponse("request body must be JSON", "BAD_REQUEST", 400)
	}
	if body == nil {
		return nil, trajectoryErrorResponse("request body must be a JSON object", "BAD_REQUEST", 400)
	}
	return body, nil
}

// diagnosisFetchFn 派发函数挂点（Python fetch 可注入参数 diagnosis_http.py:96/113 的等价缝；测试替换）
var diagnosisFetchFn = diagnosisFetch

// diagnosisFetch 发送一条 diagnosis.* 请求到 AgentServer
// （Python build_diagnosis_fetch diagnosis_http.py:94-111）。
// Python 经 fetch_agent_unary(e2a_proxy)；Go 复用 web 渠道 unary 派发缝。
func diagnosisFetch(req *http.Request, wc *WebChannel, method string, params map[string]any) (bool, map[string]any) {
	rid := req.Header.Get("x-request-id")
	if rid == "" {
		rid = hexUUID()
	}
	outbound := newHTTPJSONOutbound(nil, "")
	_, reqID, _ := dispatchHTTPRequest(wc, &outbound.httpOutboundBase, method, params, req.Header, rid,
		false, false, true, requestClientHost(req))
	frame := outbound.waitResponse(reqID, time.Duration(resolveWebHTTPUnaryTimeout()*float64(time.Second)))
	body, _ := envelopeFromRes(frame, reqID, method)
	ok, _ := body["ok"].(bool)
	data, _ := body["data"].(map[string]any)
	if ok && data != nil {
		// Worker 载荷直接透传（Python proxy 成功分支原样返回 payload）：
		// run/get/cancel 回 record、list 回 {"items":[...]}、ttse 回 {"results":...}，
		// 均无 result 包裹；仅 trajectory.* RPC 有 result 包裹形态，二者兼容。
		if result, isMap := data["result"].(map[string]any); isMap {
			return true, result
		}
		return true, data
	}
	return false, body
}

// diagnosisErrFromPayload 从失败应答抽错误码、消息与上报状态（Python proxy 失败分支 diagnosis_http.py:152-161）
func diagnosisErrFromPayload(payload map[string]any) (string, string, any) {
	// Worker 失败应答形态：{"error", "code", "status"}；envelope 包装时在 error 对象内。
	errObj, _ := payload["error"].(map[string]any)
	if errObj != nil {
		code, _ := errObj["code"].(string)
		message, _ := errObj["message"].(string)
		if code == "" {
			code = "INTERNAL_ERROR"
		}
		if message == "" {
			message = "diagnosis request failed"
		}
		return code, message, errObj["status"]
	}
	code, _ := payload["code"].(string)
	if code == "" {
		code = "INTERNAL_ERROR"
	}
	message, _ := payload["error"].(string)
	if message == "" {
		message = "diagnosis request failed"
	}
	return code, message, payload["status"]
}

// diagnosisJSON 成功 JSON 响应（no-store 恒置；Python _json diagnosis_http.py:57-59）
func diagnosisJSON(w http.ResponseWriter, content any, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	data, _ := json.Marshal(content)
	_, _ = w.Write(data)
}

// diagnosisJSONError 错误 JSON 响应（Python _error diagnosis_http.py:61-63）
func diagnosisJSONError(w http.ResponseWriter, message string, code string, status int) {
	diagnosisJSON(w, map[string]any{"error": message, "code": code}, status)
}

// isBoolAny bool 不是合法状态码（Python isinstance(reported_status, bool) 排除）
func isBoolAny(value any) bool {
	_, ok := value.(bool)
	return ok
}
