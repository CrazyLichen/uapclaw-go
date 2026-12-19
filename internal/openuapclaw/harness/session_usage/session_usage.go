// Package session_usage 提供会话 token 用量记账面（record 函数 + 子代理 rail）。
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/session_token_usage_rail.py（200 行）。
// 记账落库面（SessionTokenUsageLedger）在 internal/swarm/server/runtime/session/session_token_usage.go。
// 偏差 D-14：Python 单文件位于 harness/common/rails；Go 落独立叶包以破
// commrails↔harness 包环（commrails/tools 反向依赖 harness），record 函数与
// rail 同包保持归属一致。
//
// 文件目录：
//
//	session_usage/
//	├── session_usage.go       # 本文件：记账函数 + 子代理 rail
//	└── session_usage_test.go # 单测
package session_usage

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"strings"

	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 常量 ────────────────────────────

// usageRailLogComponent 记账面日志组件
const usageRailLogComponent = logger.ComponentAgentServer

// recordedCallMarkerKey 已记账标记（request_id 级幂等）。
// Python: _RECORDED_CALL_MARKER = "_jiuwenswarm_session_token_usage_recorded_v1"
const recordedCallMarkerKey = "_jiuwenswarm_session_token_usage_recorded_v1"

// usageRequestIDExtraKey 挂起的用量请求标识（engine 写入 cbc extra 的键，
// 与 agents 包 extraKeyContextUsageRequestID 同字面量；跨包不导出故本地常量）。
const usageRequestIDExtraKey = "_context_usage_request_id"

// SessionTokenUsageRailPriority 子代理记账 rail 优先级。
// Python: SessionTokenUsageRail.priority = 81
const SessionTokenUsageRailPriority = 81

// ──────────────────────────── 全局变量 ────────────────────────────

// recordSessionTokenUsageFn 台账入口（变量形态仅为单测注入；生产恒为
// sessionpkg.RecordSessionTokenUsage。Python 直接闭包引用 + await asyncio.to_thread）。
var recordSessionTokenUsageFn = func(sessionID, requestID string, attribution map[string]any,
	inputTokens, outputTokens *int, fallbackRole string) error {
	return sessionpkg.RecordSessionTokenUsage(sessionID, requestID, attribution,
		inputTokens, outputTokens, fallbackRole)
}

// ──────────────────────────── 结构体 ────────────────────────────

// RecordTokenUsageOptions 记账参数面（Python record_model_token_usage 关键字参数）。
type RecordTokenUsageOptions struct {
	// FallbackRole 归属 role 兜底
	FallbackRole string
	// IsSubagent 是否子代理调用（强制 role=teammate）
	IsSubagent bool
	// ProductSessionID 产品会话标识（优先于归属链回退）
	ProductSessionID string
}

// usageProductRef 子代理调用归属二元组。
// Python: invocation_products 的 (product_id, session_id) 元组
type usageProductRef struct {
	// ProductID 产品会话标识
	ProductID string
	// SessionID 执行会话标识
	SessionID string
}

// SessionTokenUsageRail 记录经 Core harness 创建的子 Agent 累计用量。
// Python: session_token_usage_rail.py:101 SessionTokenUsageRail
type SessionTokenUsageRail struct {
	sainterfaces.BaseRail
	// SessionProducts 执行会话 → 产品会话映射。Python: self.session_products
	SessionProducts map[string]string
	// InvocationProducts invocation → 归属映射。Python: self.invocation_products
	InvocationProducts map[string]usageProductRef
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSessionTokenUsageRail 构造。
func NewSessionTokenUsageRail() *SessionTokenUsageRail {
	return &SessionTokenUsageRail{
		SessionProducts:    map[string]string{},
		InvocationProducts: map[string]usageProductRef{},
	}
}

// Priority rail 优先级。
func (r *SessionTokenUsageRail) Priority() int { return SessionTokenUsageRailPriority }

// AfterModelCall 记一笔子代理模型调用到父产品会话。
// Python: SessionTokenUsageRail.after_model_call (session_token_usage_rail.py:109-125)
func (r *SessionTokenUsageRail) AfterModelCall(_ context.Context, cbc *sainterfaces.AgentCallbackContext) error {
	attribution := map[string]any{}
	if inputs, ok := cbc.Inputs().(*sainterfaces.ModelCallInputs); ok && inputs.ContextUsageAttribution != nil {
		attribution = inputs.ContextUsageAttribution
	}
	// session_id：attribution.execution_session_id → session.get_session_id
	sessionID := attrMapString(attribution, "execution_session_id")
	if sessionID == "" {
		if sess := cbc.Session(); sess != nil {
			sessionID = sess.GetSessionID()
		}
	}
	// product_id：sessionProducts[session_id] → attribution.product_session_id
	productID := r.SessionProducts[sessionID]
	if productID == "" {
		productID = attrMapString(attribution, "product_session_id")
	}
	invocationID := attrMapString(attribution, "invocation_id")
	if productID != "" && invocationID != "" {
		r.InvocationProducts[invocationID] = usageProductRef{ProductID: productID, SessionID: sessionID}
	}
	RecordModelTokenUsage(cbc, RecordTokenUsageOptions{IsSubagent: true, ProductSessionID: productID})
	return nil
}

// AfterInvoke invoke 完成后清理已结束执行会话的 invocation 映射。
// Python: SessionTokenUsageRail.after_invoke (session_token_usage_rail.py:127-138)
func (r *SessionTokenUsageRail) AfterInvoke(_ context.Context, cbc *sainterfaces.AgentCallbackContext) error {
	sessionID := ""
	if inputs, ok := cbc.Inputs().(*sainterfaces.InvokeInputs); ok {
		sessionID = inputs.ConversationID
	}
	if sessionID == "" {
		return nil
	}
	for invocationID, ref := range r.InvocationProducts {
		if ref.SessionID == sessionID {
			delete(r.InvocationProducts, invocationID)
		}
	}
	return nil
}

// RecordModelTokenUsage 为现有 chat.usage_summary 流记录一次 provider 结果。
// Python: session_token_usage_rail.py:44 record_model_token_usage——步骤顺序不可调整：
// ①response nil 早退 → ②request_id 两级回退（inputs → cbc extra 挂起值）→
// ③记账标记幂等 → ④attribution 两级回退（inputs → cbc）→ ⑤is_subagent 强制 teammate →
// ⑥session_id 五腿回退链 → ⑦校验失败静默早退 → ⑧同步落库（await asyncio.to_thread 等价）
// + 成功打标，失败只 warn。
// 会话标识链后两腿（2026-12-30 补齐，D-13 销账）：build_context.session_id 走
// UsageBuildSessionID 能力探测（基类 BuildContext 无 session_id，Python 同为
// getattr 鸭子探测，平台子类 SwarmBuildContext 携带）；inputs.conversation_id
// 由 react_invoke 装配（ModelCallInputs.ConversationID）。
func RecordModelTokenUsage(cbc *sainterfaces.AgentCallbackContext, opts RecordTokenUsageOptions) {
	// ① response nil 早退
	inputs, _ := cbc.Inputs().(*sainterfaces.ModelCallInputs)
	var response *llmschema.AssistantMessage
	if inputs != nil {
		response = inputs.Response
	}
	if response == nil {
		return
	}
	// 用量提取：usage_metadata nil → 双 nil（provider 未上报，落 NULL）；
	// 存在时直接取值（0 也记 0，对齐 Python usage dict 键恒在的语义）。
	usage := response.UsageMetadata
	var inputTokens, outputTokens *int
	if usage != nil {
		inputTokens = &usage.InputTokens
		outputTokens = &usage.OutputTokens
	}

	// ② request_id 两级回退
	requestID := ""
	if inputs != nil {
		requestID = inputs.ContextUsageRequestID
	}
	if requestID == "" {
		if raw, ok := cbc.GetExtra(usageRequestIDExtraKey); ok {
			requestID, _ = raw.(string)
		}
	}

	// ③ 记账标记幂等
	if raw, ok := cbc.GetExtra(recordedCallMarkerKey); ok {
		if marker, _ := raw.(string); marker == requestID && requestID != "" {
			return
		}
	}

	// ④ attribution 两级回退：inputs → cbc
	attribution := map[string]any{}
	if inputs != nil && inputs.ContextUsageAttribution != nil {
		attribution = inputs.ContextUsageAttribution
	} else if cbcAttribution := cbc.ContextUsageAttribution(); cbcAttribution != nil {
		attribution = cbcAttribution
	}

	// ⑤ is_subagent 强制 teammate
	if opts.IsSubagent {
		merged := make(map[string]any, len(attribution)+1)
		for key, value := range attribution {
			merged[key] = value
		}
		merged["role"] = "teammate"
		attribution = merged
	}

	// ⑥ session_id 回退链（Python rail.py:80-88 五腿，顺序不可调整）：
	//    ProductSessionID → attribution.product_session_id →
	//    attribution.parent_session_id → build_context.session_id（鸭子探测，
	//    基类 BuildContext 无 session_id，平台子类 SwarmBuildContext 携带）→
	//    inputs.conversation_id（ModelCallInputs 无此属性，Python getattr 恒空，Go 同构）
	sessionID := strings.TrimSpace(opts.ProductSessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(attrMapString(attribution, "product_session_id"))
	}
	if sessionID == "" {
		sessionID = strings.TrimSpace(attrMapString(attribution, "parent_session_id"))
	}
	if sessionID == "" {
		if agent := cbc.Agent(); agent != nil {
			if bc, ok := agent.(usageBuildSessionIDProvider); ok {
				sessionID = strings.TrimSpace(bc.UsageBuildSessionID())
			}
		}
	}
	// 第⑤腿 inputs.conversation_id：Python 对 inputs 走 getattr 鸭子探测
	// （rail.py:87），而 ModelCallInputs 并无该属性（rail/base.py:306-316），
	// 此腿对模型调用记录恒空——Go 同构：ModelCallInputs 不加字段，本腿恒空，
	// 保留步骤为了与上游逐行可对照（其余 inputs 形态可有 conversation_id）。
	_ = inputs

	// ⑦ 校验失败静默早退
	if requestID == "" || sessionID == "" {
		return
	}

	// ⑧ 同步落库 + 成功打标，失败只 warn（记账不得影响模型调用与最终回答）
	if err := recordSessionTokenUsageFn(sessionID, requestID, attribution,
		inputTokens, outputTokens, opts.FallbackRole); err != nil {
		logger.Warn(usageRailLogComponent).Err(err).
			Str("event_type", "session_token_usage_record_failed").
			Msg("[SessionTokenUsage] failed to record session usage")
		return
	}
	cbc.SetExtra(recordedCallMarkerKey, requestID)
}

// AttachSessionTokenUsageRail 在惰性创建的子代理首次运行前挂记账 rail（幂等：
// 已挂则复用现有实例，只更新 subsession 映射）。
// Python: session_token_usage_rail.py:141 attach_session_token_usage_rail
func AttachSessionTokenUsageRail(subagent hinterfaces.DeepAgentInterface, subsessionID, productSessionID string) {
	if subagent == nil {
		return
	}
	var rail *SessionTokenUsageRail
	for _, configured := range subagent.PendingRails() {
		if existing, ok := configured.(*SessionTokenUsageRail); ok {
			rail = existing
			break
		}
	}
	if rail == nil {
		rail = NewSessionTokenUsageRail()
		subagent.AddRail(rail)
	}
	if subsessionID != "" && productSessionID != "" {
		rail.SessionProducts[subsessionID] = productSessionID
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// attrMapString 归属字典字符串值读取。
func attrMapString(values map[string]any, key string) string {
	v, _ := values[key].(string)
	return v
}

// usageBuildSessionIDProvider 能力探测：agent 构建上下文携带的会话 id。
// Python: getattr(build_context, "session_id", None)（session_token_usage_rail.py:73-78
// 的鸭子探测）——基类 BuildContext 无 session_id 属性，探测默认落空；
// 平台子类（SwarmBuildContext / CodeBuildContext）携带真实值。
type usageBuildSessionIDProvider interface {
	// UsageBuildSessionID 返回构建上下文的会话 id，无则空串
	UsageBuildSessionID() string
}
