package agents

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/google/uuid"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	contextPkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/context"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	tokenpkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// cbc 上挂起的用量请求身份 extra 键（Python 的 ctx 动态属性）。
const (
	// extraKeyContextUsageRequestID 挂起的用量请求标识
	// Python: ctx.context_usage_request_id（react_agent.py L1438）
	extraKeyContextUsageRequestID = "_context_usage_request_id"
	// extraKeyContextUsageSequence 挂起的会话内序号
	// Python: ctx.context_usage_sequence（react_agent.py L1439）
	extraKeyContextUsageSequence = "_context_usage_sequence"
	// extraKeyContextUsageReport 请求级报表
	// Python: ctx.context_usage_report（react_agent.py L1487）
	extraKeyContextUsageReport = "_context_usage_report"
	// extraKeyContextUsageEventEmitted core 已发完整 context.usage 帧
	// Python: ctx.extra["_context_usage_event_emitted"]（react_agent.py L1613）
	extraKeyContextUsageEventEmitted = "_context_usage_event_emitted"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EmitParams emit 参数面（Python 关键字参数 → 结构体）。
type EmitParams struct {
	// Phase 采集时点
	Phase string
	// UsageMetadata provider 上报的本轮用量，nil 表示未上报
	UsageMetadata *schema.UsageMetadata
	// SkipStream 是否跳过写流；Python emit_stream 缺省 true，
	// Go 以反向字段承载缺省（手动快照路径传 true）
	SkipStream bool
	// NoSessionRecord 跳过会话聚合记录；Python record_session_usage 缺省 true，
	// Go 以反向字段承载缺省（手动快照路径传 true）
	NoSessionRecord bool
}

// contextUsageReportBuilder ModelContext 的可选报表能力（窄接口类型断言）。
// Python 探测形态：getattr(ctx.context, "build_context_usage_report", None)；
// ModelContext 接口本体不扩（偏差 D-10）。
type contextUsageReportBuilder interface {
	BuildContextUsageReport(window *ceiface.ContextWindow, params contextPkg.BuildReportParams) (*usage.ContextWindowTokenReport, error)
}

// contextWindowTokensProvider ModelContext 的可选窗口上限能力。
// Python: ctx.context.context_window_tokens()（base.py L265）
type contextWindowTokensProvider interface {
	ContextWindowTokens() int
}

// tokenCounterProvider ModelContext 的可选计数器能力。
// Python: ctx.context.token_counter()（base.py）
type tokenCounterProvider interface {
	TokenCounter() tokenpkg.TokenCounter
}

// ──────────────────────────── 导出函数 ────────────────────────────

// beginContextUsageRequest 分配本次 provider 请求的身份（uuid + session 级 sequence）。
// request_id 必须在调用前分配，让 debug 记录、重试与 post_call 事件指向同一请求；
// 在 railedModelCall 开头调用使恢复重试成为新请求而非复用失败尝试的序号。
// Python: react_agent.py:1419-1440
func (a *ReActAgent) beginContextUsageRequest(cbc *interfaces.AgentCallbackContext) (string, int) {
	session := cbc.Session()
	if session == nil {
		return "", 0
	}
	requestID := uuid.New().String()
	sessionID := a.usageSessionID(cbc)
	a.contextUsageSequencesMu.Lock()
	sequence := a.contextUsageSequences[sessionID]
	a.contextUsageSequences[sessionID] = sequence + 1
	a.contextUsageSequencesMu.Unlock()
	cbc.SetExtra(extraKeyContextUsageRequestID, requestID)
	cbc.SetExtra(extraKeyContextUsageSequence, sequence)
	if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
		inputs.ContextUsageRequestID = requestID
		inputs.ContextUsageSequence = sequence
	}
	return requestID, sequence
}

// emitContextUsage 发送 context.usage 快照，不影响模型执行。
// Python: react_agent.py:1442-1617 六步（顺序不可调整）：
// ①emitStream 且 session 无 write_stream → 返回；
// ②request_id/sequence 三分支（pre_call 新建 / 挂起值 / compat 新建）；
// ③attribution 盒子 clear/update + ModelCallInputs 四字段写回；
// ④report 三级回退（cbc → inputs → 能力探测构建，失败 Debug）；
// ⑤aggregator：post_call 且 RecordSessionUsage → Record；否则 Snapshot；
// ⑥analyzer 出快照（report 有 → AnalyzeFromReport；无 → Analyze + StringLengthCounter
//
//	fallback）+ kv_cache 四段 + write_stream(index=sequence) + 打标；
//	整体 recover 只 Warn（telemetry 永不炸 LLM 调用）。
func (a *ReActAgent) emitContextUsage(ctx context.Context, cbc *interfaces.AgentCallbackContext,
	session sessioninterfaces.SessionFacade, window *ceiface.ContextWindow, params EmitParams) {

	defer func() {
		// telemetry 必不炸模型调用（Python :1614-1617 try/except → warning）
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("recover", r).
				Msg("Failed to emit context usage snapshot")
		}
	}()

	// ① emitStream（缺省 true）且无 session → 返回（Python :1448-1450）
	if !params.SkipStream && session == nil {
		return
	}

	// ② request_id/sequence 三分支（Python :1464-1476）
	var requestID string
	var sequence int
	if params.Phase == usage.PhasePreCall {
		requestID, sequence = a.beginContextUsageRequest(cbc)
	} else if raw, ok := cbc.GetExtra(extraKeyContextUsageRequestID); ok {
		requestID, _ = raw.(string)
		if rawSeq, ok := cbc.GetExtra(extraKeyContextUsageSequence); ok {
			sequence, _ = rawSeq.(int)
		}
	} else {
		// 兼容未走显式 begin 步骤的 post 调用方（Python :1473-1476 注释语义）
		requestID, sequence = a.beginContextUsageRequest(cbc)
	}

	// ③ attribution 盒子 clear/update + ModelCallInputs 写回（Python :1477-1483）
	attribution := a.resolveContextUsageAttribution(cbc)
	if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
		inputs.ContextUsageRequestID = requestID
		inputs.ContextUsageSequence = sequence
		inputs.ContextUsageAttribution = attribution
	}

	// ④ report 三级回退（Python :1485-1503）
	var report *usage.ContextWindowTokenReport
	if raw, ok := cbc.GetExtra(extraKeyContextUsageReport); ok {
		report, _ = raw.(*usage.ContextWindowTokenReport)
	}
	if report == nil {
		if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
			report = inputs.ContextUsageReport
		}
	}
	if report == nil {
		if builder, ok := a.reportBuilder(cbc).(contextUsageReportBuilder); ok && builder != nil {
			built, err := builder.BuildContextUsageReport(window, contextPkg.BuildReportParams{
				SystemPromptSections: a.contextUsagePromptSections(),
				Model:                a.usageModelName(),
				Provider:             a.usageModelProvider(),
				Deployment:           a.deployment(),
				Attribution:          attribution,
			})
			if err != nil {
				logger.Debug(logComponent).Err(err).
					Msg("Failed to build request-local context usage report")
			} else {
				report = built
				cbc.SetExtra(extraKeyContextUsageReport, report)
				if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
					inputs.ContextUsageReport = report
				}
			}
		}
	}

	// ⑤ aggregator（Python :1505-1541）
	requestUsage := usage.RequestCacheFromUsage(params.UsageMetadata)
	sessionID := a.usageSessionID(cbc)
	scopeKey := a.usageScopeKey(cbc, attribution)
	var sessionUsage *usage.SessionKVCacheUsage
	if params.Phase == usage.PhasePostCall && !params.NoSessionRecord {
		su := a.contextUsageAggregator.Record(requestID, scopeKey, requestUsage)
		sessionUsage = &su
	} else {
		// pre_call / post_compact 观察聚合但不添加合成调用：
		// 值在所有发射点都表示"本作用域至今累计"（Python :1527-1531 注释语义）
		su := a.contextUsageAggregator.Snapshot(scopeKey)
		sessionUsage = &su
	}

	// ⑥ analyzer 出快照 + kv_cache 四段（Python :1543-1612）
	kvCache := a.assembleKVCache(params, requestUsage, sessionUsage, report)
	modelName := a.usageModelName()
	var limitPtr *int
	if mc := cbc.ModelContext(); mc != nil {
		if p, ok := mc.(contextWindowTokensProvider); ok {
			if limit := p.ContextWindowTokens(); limit > 0 {
				limitPtr = &limit
			}
		}
	}
	var counter tokenpkg.TokenCounter
	if mc := cbc.ModelContext(); mc != nil {
		if p, ok := mc.(tokenCounterProvider); ok {
			counter = p.TokenCounter()
		}
	}
	if counter == nil {
		// 计数器缺失时遥测必须可用：StringLengthCounter fallback（Python :1571-1580）
		counter = tokenpkg.NewStringLengthCounter(modelName, "counter_unavailable")
	}
	analyzer := usage.NewContextUsageAnalyzer(counter, modelName, limitPtr)
	eventSessionID := attributionString(attribution, "product_session_id")
	if eventSessionID == "" {
		eventSessionID = sessionID
	}
	agentID := attributionString(attribution, "agent_id")
	if agentID == "" && a.card != nil {
		agentID = a.card.ID
	}
	inputTokens := providerInputFromRequestUsage(params, requestUsage)
	var snapshotPayload map[string]any
	if report != nil {
		snapshot := analyzer.AnalyzeFromReport(report, usage.AnalyzeParams{
			RequestID: requestID, SessionID: eventSessionID, Phase: params.Phase,
			Provider: a.usageModelProvider(), AgentID: agentID, Sequence: sequence,
			ProviderInputTokens: inputTokens, KVCache: kvCache,
			Deployment: a.deployment(), Attribution: attribution,
		})
		snapshotPayload = snapshot.ToMap()
	} else {
		if window == nil {
			window = &ceiface.ContextWindow{}
		}
		snapshot := analyzer.Analyze(window, usage.AnalyzeParams{
			RequestID: requestID, SessionID: eventSessionID, Phase: params.Phase,
			Provider: a.usageModelProvider(), AgentID: agentID, Sequence: sequence,
			ProviderInputTokens: inputTokens, KVCache: kvCache,
			SystemPromptSections: a.contextUsagePromptSections(),
			Deployment:           a.deployment(), Attribution: attribution,
		})
		snapshotPayload = snapshot.ToMap()
	}

	// 写流 + 打标（Python :1601-1613）：打标只在完整 core 事件被 session
	// writer 接受之后，compat rail 才不会补发第二条事件
	if !params.SkipStream {
		if err := session.WriteStream(ctx, &stream.OutputSchema{
			Type:    usage.EventTypeContextUsage,
			Index:   sequence,
			Payload: snapshotPayload,
		}); err != nil {
			logger.Debug(logComponent).Err(err).Msg("context_usage emit failed")
			return
		}
		cbc.SetExtra(extraKeyContextUsageEventEmitted, true)
	}
}

// buildContextUsageSnapshot 手动快照入口（不写流、不记会话聚合）。
// Python: build_context_usage_snapshot (react_agent.py:1619-1714)
func (a *ReActAgent) buildContextUsageSnapshot(ctx context.Context, cbc *interfaces.AgentCallbackContext,
	session sessioninterfaces.SessionFacade, window *ceiface.ContextWindow, phase string,
	requestID string, attribution map[string]any) (map[string]any, error) {

	// request_id 分配（Python :1672-1678）：走正常请求路径分配单调序号，
	// 再以命令的 request id 覆盖标识。
	a.beginContextUsageRequest(cbc)
	if trimmed := strings.TrimSpace(requestID); trimmed != "" {
		cbc.SetExtra(extraKeyContextUsageRequestID, trimmed)
		if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
			inputs.ContextUsageRequestID = trimmed
		}
	}
	// report 三级回退后冻结（Python :1619-1714 主体与 emit 同构，emitStream=false）
	if attribution != nil {
		existing := a.resolveContextUsageAttribution(cbc)
		for k, v := range attribution {
			existing[k] = v
		}
		attribution = existing
	} else {
		attribution = a.resolveContextUsageAttribution(cbc)
	}
	params := EmitParams{Phase: phase, SkipStream: true, NoSessionRecord: true}
	// 手动路径直接走 emit 的快照组装：通过闭包复用逻辑而非复制六步
	report := a.frozenReport(cbc)
	if report == nil {
		if builder, ok := a.reportBuilder(cbc).(contextUsageReportBuilder); ok && builder != nil {
			if built, err := builder.BuildContextUsageReport(window, contextPkg.BuildReportParams{
				SystemPromptSections: a.contextUsagePromptSections(),
				Model:                a.usageModelName(),
				Provider:             a.usageModelProvider(),
				Deployment:           a.deployment(),
				Attribution:          attribution,
			}); err == nil {
				report = built
			}
		}
	}
	requestUsage := usage.RequestCacheFromUsage(nil)
	sessionID := a.usageSessionID(cbc)
	scopeKey := a.usageScopeKey(cbc, attribution)
	su := a.contextUsageAggregator.Snapshot(scopeKey)
	kvCache := a.assembleKVCache(params, requestUsage, &su, report)
	modelName := a.usageModelName()
	var limitPtr *int
	if mc := cbc.ModelContext(); mc != nil {
		if p, ok := mc.(contextWindowTokensProvider); ok {
			if limit := p.ContextWindowTokens(); limit > 0 {
				limitPtr = &limit
			}
		}
	}
	counter := tokenpkg.TokenCounter(nil)
	if mc := cbc.ModelContext(); mc != nil {
		if p, ok := mc.(tokenCounterProvider); ok {
			counter = p.TokenCounter()
		}
	}
	if counter == nil {
		counter = tokenpkg.NewStringLengthCounter(modelName, "counter_unavailable")
	}
	analyzer := usage.NewContextUsageAnalyzer(counter, modelName, limitPtr)
	eventSessionID := attributionString(attribution, "product_session_id")
	if eventSessionID == "" {
		eventSessionID = sessionID
	}
	agentID := attributionString(attribution, "agent_id")
	if agentID == "" && a.card != nil {
		agentID = a.card.ID
	}
	var snapshot usage.ContextUsageSnapshot
	if report != nil {
		snapshot = analyzer.AnalyzeFromReport(report, usage.AnalyzeParams{
			RequestID: cbcExtraString(cbc, extraKeyContextUsageRequestID), SessionID: eventSessionID,
			Phase: phase, Provider: a.usageModelProvider(), AgentID: agentID,
			KVCache: kvCache, Deployment: a.deployment(), Attribution: attribution,
		})
	} else {
		if window == nil {
			window = &ceiface.ContextWindow{}
		}
		snapshot = analyzer.Analyze(window, usage.AnalyzeParams{
			RequestID: cbcExtraString(cbc, extraKeyContextUsageRequestID), SessionID: eventSessionID,
			Phase: phase, Provider: a.usageModelProvider(), AgentID: agentID,
			KVCache: kvCache, SystemPromptSections: a.contextUsagePromptSections(),
			Deployment: a.deployment(), Attribution: attribution,
		})
	}
	return snapshot.ToMap(), nil
}

// BuildPostCompactUsageSnapshot 手动压缩后的累计用量快照（带完整归属）。
// Python: build_context_usage_snapshot (react_agent.py:1619-1714)——手动上下文
// 操作（独立 /compact）跑在正常模型调用回调链之外，没有 provider
// usage_metadata；返回的 post_compact 事件基于本地测量/估算，不是权威
// provider token 数。调用方决定传输与持久化方式。
// D-8 回收（25.1e spec）：adapter 层压缩路径改走本方法，归属与 post_call
// 形态逐字段一致。
func (a *ReActAgent) BuildPostCompactUsageSnapshot(ctx context.Context,
	session sessioninterfaces.SessionFacade, modelCtx ceiface.ModelContext,
	requestID string, attribution map[string]any) (map[string]any, error) {

	if modelCtx == nil {
		return nil, nil
	}
	// 工具清单（Python :1638-1648）：_last_model_tools 优先；Go 无该缓存字段，
	// 直接走 ability_manager.list_tool_info 回退分支，失败 tools=[]。
	var tools []cschema.ToolInfoInterface
	if a.abilityManager != nil {
		if listed, err := a.abilityManager.ListToolInfo(ctx, nil); err != nil {
			logger.Debug(logComponent).Err(err).
				Msg("Failed to collect tools for context usage snapshot")
		} else {
			tools = listed
		}
	}
	// 合成回调上下文（Python :1650-1660）：空 messages + 工具 + 模型上下文
	inputs := &interfaces.ModelCallInputs{
		Messages:     nil,
		Tools:        tools,
		ModelContext: modelCtx,
	}
	cbc := interfaces.NewAgentCallbackContext(a, inputs, session)
	cbc.SetModelContext(modelCtx)
	// 归属注入（Python :1661-1663）
	if len(attribution) > 0 {
		cbc.SetContextUsageAttribution(attribution)
	}
	// 上下文窗口（Python :1665-1670 _build_model_context_window）：手动路径无
	// rail 重排，直接取全量消息（压缩路径拿不到本轮工具清单，类别按空清单计量）。
	messages, _ := modelCtx.GetMessages(0, true)
	window := &ceiface.ContextWindow{ContextMessages: messages}
	return a.buildContextUsageSnapshot(ctx, cbc, session, window, usage.PhasePostCompact, requestID, nil)
}

// contextUsagePromptSections 系统提示词分节（D-6 定稿形态）。
// Python: _context_usage_prompt_sections (react_agent.py:1270-1296)——
// Go PromptSection 无 category/carrier 属性，走 getattr 缺省分支：
// category = "skill"∈name → skills 否则 system_prompt；carrier 恒 system_message。
func (a *ReActAgent) contextUsagePromptSections() []usage.SystemPromptSection {
	if a.promptBuilder == nil {
		return nil
	}
	sections := a.promptBuilder.GetAllSections()
	names := make([]string, 0, len(sections))
	for name := range sections {
		names = append(names, name)
	}
	// 稳定序：按名称排序，保证签名与量测缓存键稳定
	sort.Strings(names)
	language := a.promptBuilder.Language()
	out := make([]usage.SystemPromptSection, 0, len(sections))
	for _, name := range names {
		section := sections[name]
		content := section.Content[language]
		if content == "" {
			continue
		}
		category := usage.CategorySystemPrompt
		if strings.Contains(strings.ToLower(name), "skill") {
			category = usage.CategorySkills
		}
		out = append(out, usage.SystemPromptSection{
			Category: category,
			Text:     content,
			Carrier:  "system_message",
		})
	}
	return out
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// usageSessionID 解析会话标识：session → context → "default"。
// Python: _usage_session_id (react_agent.py:1310-1324)
func (a *ReActAgent) usageSessionID(cbc *interfaces.AgentCallbackContext) string {
	if cbc != nil {
		if session := cbc.Session(); session != nil {
			if id := session.GetSessionID(); id != "" {
				return id
			}
		}
		if mc := cbc.ModelContext(); mc != nil {
			if id := mc.SessionID(); id != "" {
				return id
			}
		}
	}
	return "default"
}

// usageModelName 模型名：context_engine_config.model_name → config.model_name。
// Python: getattr(context_config, "model_name", None) or self._config.model_name（:1456-1457）
func (a *ReActAgent) usageModelName() string {
	if a.config != nil {
		if a.config.ContextEngineConfig.ModelName != "" {
			return a.config.ContextEngineConfig.ModelName
		}
		return a.config.ModelNameVal
	}
	return ""
}

// usageModelProvider 模型提供方。
// Python: getattr(context_config, "model_provider", None) or
//
//	self._resolve_context_engine_model_provider(self._config)（:1458-1461）
//
// Go ContextEngineConfig 无 model_provider 字段，直接读 config.ModelProvider
// （client_provider 回退分支不移植——Go 配置面无对应形态，偏差 D-12）。
func (a *ReActAgent) usageModelProvider() string {
	if a.config != nil {
		return a.config.ModelProvider
	}
	return ""
}

// deployment 部署端点。Python: str(self._config.api_base or "")（:1501）
func (a *ReActAgent) deployment() string {
	if a.config != nil {
		return a.config.APIBase
	}
	return ""
}

// reportBuilder 取 cbc 挂的 ModelContext 作报表能力探测对象。
// Python: getattr(ctx.context, "build_context_usage_report", None)
func (a *ReActAgent) reportBuilder(cbc *interfaces.AgentCallbackContext) any {
	if mc := cbc.ModelContext(); mc != nil {
		return mc
	}
	return nil
}

// frozenReport 读 cbc 挂起的报表。
func (a *ReActAgent) frozenReport(cbc *interfaces.AgentCallbackContext) *usage.ContextWindowTokenReport {
	if raw, ok := cbc.GetExtra(extraKeyContextUsageReport); ok {
		report, _ := raw.(*usage.ContextWindowTokenReport)
		return report
	}
	return nil
}

// usageScopeKey 聚合作用域键（13 键）。
// Python: CacheAggregationKey(...)（react_agent.py:1507-1523）
func (a *ReActAgent) usageScopeKey(cbc *interfaces.AgentCallbackContext, attribution map[string]any) usage.CacheAggregationKey {
	mode := attributionString(attribution, "cache_mode")
	if mode == "" {
		mode = "provider"
	}
	scope := attributionString(attribution, "cache_scope")
	if scope == "" {
		scope = "session"
	}
	return usage.CacheAggregationKey{
		SessionID:           a.usageSessionID(cbc),
		Provider:            a.usageModelProvider(),
		Model:               a.usageModelName(),
		Deployment:          a.deployment(),
		ProductSessionID:    attributionString(attribution, "product_session_id"),
		ExecutionSessionID:  attributionString(attribution, "execution_session_id"),
		CacheIdentity:       attributionString(attribution, "cache_identity"),
		ParentCacheIdentity: attributionString(attribution, "parent_cache_identity"),
		TeamID:              attributionString(attribution, "team_id"),
		AgentID:             attributionString(attribution, "agent_id"),
		MemberName:          attributionString(attribution, "member_name"),
		CacheMode:           mode,
		CacheScope:          scope,
	}
}

// assembleKVCache 组装 kv_cache 四段（request/session/measurement_cache/context_changes）。
// Python: react_agent.py:1560-1578 + management/diagnostics 恒定段
func (a *ReActAgent) assembleKVCache(params EmitParams, requestUsage usage.RequestKVCacheUsage,
	sessionUsage *usage.SessionKVCacheUsage, report *usage.ContextWindowTokenReport) map[string]any {

	// request 段按 phase 分形态（Python :1560-1569）
	var requestSegment map[string]any
	if params.Phase == usage.PhasePostCall {
		raw, _ := json.Marshal(requestUsage)
		requestSegment = map[string]any{}
		_ = json.Unmarshal(raw, &requestSegment)
	} else {
		source := "awaiting_provider_response"
		if params.Phase == usage.PhasePostCompact {
			source = "manual_context_operation"
		}
		requestSegment = map[string]any{"status": "not_reported", "source": source}
	}
	// session 段（Python :1570）
	var sessionSegment map[string]any
	if sessionUsage != nil {
		raw, _ := json.Marshal(sessionUsage)
		sessionSegment = map[string]any{}
		_ = json.Unmarshal(raw, &sessionSegment)
	} else {
		sessionSegment = map[string]any{}
	}
	// measurement_cache / context_changes 段来自冻结报表（Python :1571-1572）
	var measurementCacheSegment, contextChangesSegment map[string]any
	if report != nil {
		measurementCacheSegment = report.MeasurementCache
		contextChangesSegment = report.ContextChanges
	}
	if measurementCacheSegment == nil {
		measurementCacheSegment = map[string]any{}
	}
	if contextChangesSegment == nil {
		contextChangesSegment = map[string]any{}
	}
	return map[string]any{
		"request":           requestSegment,
		"session":           sessionSegment,
		"measurement_cache": measurementCacheSegment,
		"context_changes":   contextChangesSegment,
		"management":        map[string]any{},
		"diagnostics":       map[string]any{"status": "not_collected"},
	}
}

// providerInputFromRequestUsage post_call 时取 provider 输入量。
// Python: request_usage.input_tokens if phase == "post_call" else None（:1596/:1620）
func providerInputFromRequestUsage(params EmitParams, requestUsage usage.RequestKVCacheUsage) *int {
	if params.Phase != usage.PhasePostCall {
		return nil
	}
	return requestUsage.InputTokens
}

// cbcExtraString 读 extra 字符串值。
func cbcExtraString(cbc *interfaces.AgentCallbackContext, key string) string {
	raw, _ := cbc.GetExtra(key)
	s, _ := raw.(string)
	return s
}

// freezeContextUsageReport 冻结最终窗口报表：同一请求级对象供 post_call 使用，
// post_call 不得在并发请求推进后回查共享 SessionModelContext（Python :1751-1754 注释语义）。
// Python: react_agent.py:1774-1781（build_report 探测 + 写回 cbc/inputs）
func (a *ReActAgent) freezeContextUsageReport(ctx context.Context, cbc *interfaces.AgentCallbackContext,
	window *ceiface.ContextWindow, attribution map[string]any) {
	if builder, ok := a.reportBuilder(cbc).(contextUsageReportBuilder); ok && builder != nil {
		report, err := builder.BuildContextUsageReport(window, contextPkg.BuildReportParams{
			SystemPromptSections: a.contextUsagePromptSections(),
			Model:                a.usageModelName(),
			Provider:             a.usageModelProvider(),
			Deployment:           a.deployment(),
			Attribution:          attribution,
		})
		if err == nil {
			cbc.SetExtra(extraKeyContextUsageReport, report)
			if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
				inputs.ContextUsageReport = report
			}
			return
		}
		// 不支持报表能力（Python NotImplementedError → debug）或其他失败 → warn
		logger.Debug(logComponent).Err(err).
			Msg("ModelContext does not provide a context usage report")
	}
}
