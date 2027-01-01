// Package diagnosis 提供诊断服务的 Worker 侧装配（host）。
//
// host 把 DiagnosisService 钉进 AgentServer 运行时：会话元数据装载、轨迹读器、
// busy 探针、推送通道；并应答 diagnosis.* 六方法请求。
//
// 文件目录：
//
//	diagnosis/
//	├── doc.go    # 包文档
//	└── host.go  # DiagnosisHost：惰性装配 + diagnosis.* 分发
//
// 对应 Python 代码：jiuwenswarm/server/diagnosis/host.py
package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	diag "github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// DiagnosisChannelId 诊断推送所属渠道（Python host.py DIAGNOSIS_CHANNEL_ID）
const DiagnosisChannelId = "web"

// logComponent 诊断宿主日志组件
const logComponent = logger.ComponentAgentServer

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisHost 首次使用时创建诊断服务并应答 diagnosis.* 请求（Python host.py:118 DiagnosisHost）
type DiagnosisHost struct {
	getAgentManager func() *runtime.AgentManager
	sendPush        func(ctx context.Context, msg map[string]any) error
	service         *diag.DiagnosisService
}

// NewDiagnosisHost 把宿主钉到 Worker（Python __init__ host.py:121-138）。
// getAgentManager 每次调用读——Runtime 重启会替换 AgentManager。
func NewDiagnosisHost(
	getAgentManager func() *runtime.AgentManager,
	sendPush func(ctx context.Context, msg map[string]any) error,
	service *diag.DiagnosisService,
) *DiagnosisHost {
	return &DiagnosisHost{getAgentManager: getAgentManager, sendPush: sendPush, service: service}
}

// Service 返回诊断服务；惰性构建生产实例（Python service property host.py:140-145）
func (h *DiagnosisHost) Service() *diag.DiagnosisService {
	if h.service == nil {
		h.service = h.buildService()
	}
	return h.service
}

// buildService 生产装配（Python _build_service host.py:147-183）。
// 24.5b：TTSE 触发器接真实 AgentManager/驻留 rail（22.10 D-22.10-1/D-22.10-17 销账）。
func (h *DiagnosisHost) buildService() *diag.DiagnosisService {
	push := func(ctx context.Context, sessionID string, event string, payload map[string]any) error {
		diagnosisID, _ := payload["diagnosis_id"].(string)
		seq := 0
		if v, ok := payload["seq"].(float64); ok {
			seq = int(v)
		}
		merged := map[string]any{}
		for k, v := range payload {
			merged[k] = v
		}
		merged["event_type"] = event
		msg := map[string]any{
			"request_id":  fmt.Sprintf("diagnosis:%s:%s:%s:%d", sessionID, diagnosisID, event, seq),
			"channel_id":  DiagnosisChannelId,
			"session_id":  sessionID,
			"payload":     merged,
			"is_complete": false,
		}
		// Python delivered is False 时 debug 记录"无 Gateway 连接被丢弃"；
		// Go SendPush 无连接路径统一 warn 后返回 nil，无独立 delivered 面。
		if err := h.sendPush(ctx, msg); err != nil {
			logger.Debug(logComponent).
				Err(err).
				Str("event", event).
				Msg("[diagnosis] push dropped without a Gateway connection")
		}
		return nil
	}
	readerProvider := func() diag.SubjectReader {
		return newTrajectoryReaderProvider()()
	}
	return diag.NewDiagnosisService(
		diag.NewDiagnosisStore(nil),
		readerProvider,
		push,
		func(sessionID string) bool {
			return h.getAgentManager().IsSessionBusy(sessionID)
		},
		loadSessionMetadata,
		diag.NewAttributionCoreEngine(buildTaskParseModel, defaultWorkspaceResolver, buildRunnerFactory(), buildRewardEngine(), buildRewardAgentFactory()),
		resolveDiagnosisModel,
		func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error) {
			var agentManager *runtime.AgentManager
			if h.getAgentManager != nil {
				agentManager = h.getAgentManager()
			}
			response := TriggerTtseInduction(
				ctx,
				agentManager,
				DiagnosisChannelId,
				sessionID,
				payloads,
				isTTSESupportedSession,
				func(ctx context.Context, agent *runtime.UapClawSwarm, sessionID string) TTSERailHandle {
					if agent == nil {
						return nil
					}
					return agent.ResolveTTSERail(ctx, sessionID)
				},
			)
			ok, _ := response["ok"].(bool)
			if ok {
				// Python host.py: trigger_ttse 在 ok 时返回 dict(result.get("payload") or {})，
				// 服务层期望顶层携带 results（非嵌套在 payload 下）。
				payload, _ := response["payload"].(map[string]any)
				if payload == nil {
					payload = map[string]any{}
				}
				return true, payload, nil
			}
			return false, response, nil
		},
		nil,
	)
}

// resolveDiagnosisModelStub 模型选型桩（Python host.py:36 build_diagnosis_engine +
// model_resolver.resolve_diagnosis_model；D-22.9-3：正式选型与引擎 22.10 落位）。
// resolveDiagnosisModel 正式选型（model_resolver.resolve_diagnosis_model；
// D-22.9-3 销账）。
func resolveDiagnosisModel(ctx context.Context, sessionID string, teamName string) (*diag.ResolvedDiagnosisModel, error) {
	_ = teamName // 团队绑定 store 未移植（D-22.10-13）：回落会话选择
	return diag.ResolveDiagnosisModel(sessionID, nil)
}

// Handle 应答一条 diagnosis.* 请求（Python host.py:185 handle）。
// 成功响应载荷镜像 HTTP body；错误响应载荷为 {"error","code","status"}。
func (h *DiagnosisHost) Handle(ctx context.Context, request *schema.AgentRequest) *schema.AgentResponse {
	params := map[string]any{}
	if len(request.Params) > 0 {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			params = nil
		}
	}
	if params == nil {
		params = map[string]any{}
	}
	sessionID := stringOrAny(params["session_id"])
	if sessionID == "" && request.SessionID != nil {
		sessionID = *request.SessionID
	}
	payload, err := h.dispatch(ctx, request.ReqMethod, sessionID, params)
	if err != nil {
		return h.errorResponse(request, err)
	}
	return &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        true,
		Payload:   payload,
	}
}

// errorResponse 错误响应（Python _error host.py:212-219）
func (h *DiagnosisHost) errorResponse(request *schema.AgentRequest, err error) *schema.AgentResponse {
	if hostErr, ok := err.(*diag.DiagnosisHostError); ok {
		return &schema.AgentResponse{
			RequestID: request.RequestID,
			ChannelID: request.ChannelID,
			OK:        false,
			Payload:   map[string]any{"error": hostErr.Message, "code": hostErr.Code, "status": hostErr.Status},
		}
	}
	logger.Error(logComponent).
		Err(err).
		Str("method", string(request.ReqMethod)).
		Str("err_text", err.Error()).
		Str("err_type", fmt.Sprintf("%T", err)).
		Msg("[diagnosis] request failed")
	message := err.Error()
	if message == "" {
		message = "diagnosis request failed"
	}
	return &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        false,
		Payload:   map[string]any{"error": message, "code": "INTERNAL_ERROR", "status": 500},
	}
}

// dispatch 六方法分发（Python _dispatch host.py:221-253）
func (h *DiagnosisHost) dispatch(ctx context.Context, method schema.ReqMethod, sessionID string, params map[string]any) (map[string]any, error) {
	service := h.Service()
	diagnosisID := stringOrAny(params["diagnosis_id"])
	body, _ := params["request"].(map[string]any)
	switch method {
	case schema.ReqMethodDiagnosisRun:
		// 访问错误（开关、会话）先于 body 错误。
		if _, err := service.CheckAccess(sessionID); err != nil {
			return nil, err
		}
		runRequest, err := validateRunRequest(fillDefaultLocale(body))
		if err != nil {
			return nil, err
		}
		// run 为后台任务（Python asyncio.create_task 语义）：与请求生命周期解耦，
		// 请求应答（202）返回后任务继续跑；取消走 state.cancel（cancel RPC/shutdown）。
		record, err := service.Start(context.Background(), sessionID, *runRequest)
		if err != nil {
			return nil, err
		}
		return recordPayload(record), nil
	case schema.ReqMethodDiagnosisList:
		items, err := service.ListSummaries(sessionID)
		if err != nil {
			return nil, err
		}
		list := make([]map[string]any, 0, len(items))
		for i := range items {
			list = append(list, payloadMapOf(items[i]))
		}
		return map[string]any{"items": list}, nil
	case schema.ReqMethodDiagnosisGet:
		record, err := service.GetRecord(sessionID, diagnosisID)
		if err != nil {
			return nil, err
		}
		return recordPayload(record), nil
	case schema.ReqMethodDiagnosisCancel:
		record, err := service.Cancel(sessionID, diagnosisID)
		if err != nil {
			return nil, err
		}
		return recordPayload(record), nil
	case schema.ReqMethodDiagnosisDelete:
		if err := service.Delete(sessionID, diagnosisID); err != nil {
			return nil, err
		}
		return map[string]any{}, nil
	case schema.ReqMethodDiagnosisTtseTrigger:
		if _, err := service.CheckAccess(sessionID); err != nil {
			return nil, err
		}
		triggerRequest, err := validateTtseTriggerRequest(body)
		if err != nil {
			return nil, err
		}
		results, err := service.TriggerTtse(ctx, sessionID, diagnosisID, triggerRequest.EvolutionJudgeID)
		if err != nil {
			return nil, err
		}
		resultMaps := map[string]any{}
		for key, value := range results {
			resultMaps[key] = payloadMapOf(value)
		}
		return map[string]any{"results": resultMaps}, nil
	default:
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST",
			fmt.Sprintf("unsupported diagnosis method: %s", method), 400)
	}
}

// Shutdown 取消运行中的诊断；从未使用的宿主无事可停（Python shutdown host.py:255-258）
func (h *DiagnosisHost) Shutdown() {
	if h.service != nil {
		h.service.Shutdown()
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsSessionBusy 返回任一缓存 agent 是否正为该会话执行工作（Python host.py:56 is_session_busy）。
// 探测失败记告警并按空闲处理——坏探针不得阻塞诊断。
// Python 鸭子类型逐 agent 检查；Go 经 AgentManager.IsSessionBusy 类型化等价（D-22.9-7）。
func IsSessionBusy(agentManager *runtime.AgentManager, sessionID string) bool {
	if agentManager == nil {
		return false
	}
	return agentManager.IsSessionBusy(sessionID)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newTrajectoryReaderProvider 持有跟随配置 store 的只读轨迹读者（Python _TrajectoryReaderProvider host.py:94-109）。
// db_path 变化时重建，否则复用。
func newTrajectoryReaderProvider() func() diag.SubjectReader {
	var current *store.AsyncTrajectoryReader
	var currentPath string
	return func() diag.SubjectReader {
		databasePath := config.LoadTrajectoryStoreSettings(globalCfg()).DatabasePath
		if current == nil || currentPath != databasePath {
			current = store.NewAsyncTrajectoryReader(databasePath, true)
			currentPath = databasePath
		}
		return current
	}
}

// globalCfg 读全局配置快照
func globalCfg() map[string]any {
	cfgData := map[string]any{}
	if global := hooks.GetGlobalConfigForScope(); global != nil {
		if data, err := global.Load(); err == nil {
			cfgData = data
		}
	}
	return cfgData
}

// loadSessionMetadata 会话元数据装载（Python _load_session_metadata host.py:112-115）。
// Python cache_bust=True + enable_writeback=False：绕缓存直读；Go 侧
// GetSessionMetadata 即带缓存回源语义，无独立 bust 面（D-22.9-7 一并登记）。
func loadSessionMetadata(sessionID string) (map[string]any, error) {
	meta := session.GetSessionMetadata(sessionID)
	return meta, nil
}

// isTTSESupportedSession 判断会话是否支持诊断触发的 TTSE 归纳。
// Python: diagnosis/ttse_trigger.py:30-47 _is_agent_work_session
// 语义：metadata 缺失（未知）不拒绝（Python 返回 None，只有 False 才拒）；
// 有 metadata 时要求单 agent 模式、非 code profile、无 team_name。
func isTTSESupportedSession(sessionID string) bool {
	metadata, err := loadSessionMetadata(sessionID)
	if err != nil || len(metadata) == 0 {
		return true
	}
	mode := stringOrAny(metadata["mode"])
	canonical := schema.CanonicalizeModeText(mode)
	teamName := strings.TrimSpace(stringOrAny(metadata["team_name"]))
	return schema.IsSingleAgentMode(canonical) && !schema.IsCodeProfileMode(canonical) && teamName == ""
}

// fillDefaultLocale body 缺省 locale 时从已存 UI 语言回填（Python _fill_default_locale host.py:261-271）
func fillDefaultLocale(body map[string]any) map[string]any {
	if body == nil {
		return nil
	}
	payload := map[string]any{}
	for k, v := range body {
		payload[k] = v
	}
	if strings.TrimSpace(stringOrAny(payload["locale"])) == "" {
		lang := strings.ToLower(strings.TrimSpace(stringOrAny(globalCfg()["preferred_language"])))
		if lang != "zh" && lang != "en" {
			lang = "zh"
		}
		payload["locale"] = lang
	}
	return payload
}

// validateRunRequest 校验 run 请求体（Python _validate + DiagnosisRunRequest 校验器 host.py:274-280）
func validateRunRequest(body map[string]any) (*diag.DiagnosisRunRequest, error) {
	if body == nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", "request body must be a JSON object", 400)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", err.Error(), 400)
	}
	request := &diag.DiagnosisRunRequest{}
	if err := json.Unmarshal(raw, request); err != nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", firstValidationError(err), 400)
	}
	if err := request.Validate(); err != nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", err.Error(), 400)
	}
	return request, nil
}

// validateTtseTriggerRequest 校验 TTSE 触发请求体
func validateTtseTriggerRequest(body map[string]any) (*diag.TtseTriggerRequest, error) {
	if body == nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", "request body must be a JSON object", 400)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", err.Error(), 400)
	}
	request := &diag.TtseTriggerRequest{}
	if err := json.Unmarshal(raw, request); err != nil {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", firstValidationError(err), 400)
	}
	if strings.TrimSpace(request.EvolutionJudgeID) == "" {
		return nil, diag.NewDiagnosisHostError("BAD_REQUEST", "evolution_judge_id must not be empty", 400)
	}
	return request, nil
}

// firstValidationError 取首个校验错误消息（Python _first_validation_error host.py:47-54）
func firstValidationError(err error) string {
	return err.Error()
}

// stringOrAny 取 params 字符串值（Python str(params.get(k) or "")）
func stringOrAny(raw any) string {
	if raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", raw)
}

// payloadMapOf 任意契约对象转 map（Python model_dump(mode="json", exclude_none=True)；omitempty tag 承担 exclude_none）
func payloadMapOf(event any) map[string]any {
	data, err := json.Marshal(event)
	if err != nil {
		return map[string]any{}
	}
	payload := map[string]any{}
	_ = json.Unmarshal(data, &payload)
	return payload
}

// recordPayload 记录转载荷
func recordPayload(record *diag.DiagnosisRecord) map[string]any {
	return payloadMapOf(record)
}
