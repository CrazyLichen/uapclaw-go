package evaluation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Evaluator 评估器结构协议（对齐 base.py:139 Evaluator Protocol）。
// Go 以静态接口替代 Python runtime_checkable duck-typing。
type Evaluator interface {
	// MetricID 稳定指标标识（注册与结果校验用）
	MetricID() string
	// Scope 指标作用域（static 仅需指纹；trace 需调用方提供的轨迹用例）
	Scope() EvaluationScope
	// RequiresLLM 是否依赖显式启用的 LLM 判分
	RequiresLLM() bool
	// Evaluate 评估一个上下文（不执行被评能力）
	Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult
}

// EvaluationContext 单次评估器调用的输入（对齐 base.py:55 EvaluationContext）。
type EvaluationContext struct {
	// Fingerprint 被评估的能力指纹
	Fingerprint *models.CapabilityFingerprint
	// Case 可选轨迹用例（trace 指标消费）
	Case *models.EvaluationCase
	// LLM 评估用 LLM 载体（nil 表示未配置）
	LLM interfaces.SymphonyLLM
	// LLMEnabled 是否显式启用 LLM 判分
	LLMEnabled bool
	// EvidenceTextLimit 证据文本截断上限
	EvidenceTextLimit int
}

// BaseEvaluator 确定性与语义指标的共享结果助手（对齐 base.py:158 BaseEvaluator）。
type BaseEvaluator struct {
	// MetricIDValue 指标标识（对齐类属性 metric_id）
	MetricIDValue string
	// ScopeValue 作用域（对齐类属性 scope）
	ScopeValue EvaluationScope
	// RequiresLLMValue 是否依赖 LLM（对齐类属性 requires_llm）
	RequiresLLMValue bool
}

// ──────────────────────────── 枚举 ────────────────────────────

// EvaluationScope 评估作用域（对齐 base.py:30 Literal["static","trace"]）
type EvaluationScope string

// 作用域成员全集
const (
	// EvaluationScopeStatic 静态指纹度量
	EvaluationScopeStatic EvaluationScope = "static"
	// EvaluationScopeTrace 轨迹证据度量
	EvaluationScopeTrace EvaluationScope = "trace"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultTextLimit 证据文本默认截断上限（对齐 _DEFAULT_TEXT_LIMIT）
	defaultTextLimit = 512
	// llmResponsePreviewLimit LLM 上轮输出预览上限（对齐 _LLM_RESPONSE_PREVIEW_LIMIT）
	llmResponsePreviewLimit = 2000
	// metricEvaluatedAtLayout 对齐 models.nowUTCString 的时间格式
	metricEvaluatedAtLayout = "2006-01-02T15:04:05.000000Z07:00"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// referenceIDKeys 引用 ID 键集（对齐 _REFERENCE_ID_KEYS = {"call_id","case_id"}）
	referenceIDKeys = map[string]bool{"call_id": true, "case_id": true}
	// completeMarkdownFence 整串 markdown 代码围栏（对齐 _COMPLETE_MARKDOWN_FENCE，
	// Python re.DOTALL 等价 (?s)，fullmatch 等价 ^...$ 锚定）
	completeMarkdownFence = regexp.MustCompile("(?s)^```[^\\r\\n`]*\\r?\\n(.*?)\\r?\\n```[ \\t]*$")
)

// ──────────────────────────── 导出函数 ────────────────────────────

// EvaluationLLM 评估用 LLM 类型别名（对齐 base.py:41 EvaluationLLM: TypeAlias = SymphonyLLM）
type EvaluationLLM = interfaces.SymphonyLLM

// NewEvaluationContext 构造上下文（evidence_text_limit 默认 512）。
func NewEvaluationContext(fingerprint *models.CapabilityFingerprint) *EvaluationContext {
	return &EvaluationContext{Fingerprint: fingerprint, EvidenceTextLimit: defaultTextLimit}
}

// MetricID 实现 Evaluator（对齐类属性 metric_id）
func (b *BaseEvaluator) MetricID() string { return b.MetricIDValue }

// Scope 实现 Evaluator（对齐类属性 scope）
func (b *BaseEvaluator) Scope() EvaluationScope { return b.ScopeValue }

// RequiresLLM 实现 Evaluator（对齐类属性 requires_llm）
func (b *BaseEvaluator) RequiresLLM() bool { return b.RequiresLLMValue }

// CapabilityID 能力标识（对齐 capability_id property）
func (ev *EvaluationContext) CapabilityID() string {
	if ev.Fingerprint == nil {
		return ""
	}
	return ev.Fingerprint.CapabilityID
}

// CapabilityType 能力类型（对齐 capability_type property）
func (ev *EvaluationContext) CapabilityType() string {
	if ev.Fingerprint == nil {
		return ""
	}
	return ev.Fingerprint.CapabilityType
}

// MatchingCalls 引用被评估指纹的消息工具调用（对齐 matching_calls property）。
func (ev *EvaluationContext) MatchingCalls() []models.MessageTraceCall {
	if ev.Case == nil || ev.Fingerprint == nil {
		return nil
	}
	return models.MatchingMessageCalls(ev.Case.Message, models.FingerprintIdentity{
		CapabilityID: ev.Fingerprint.CapabilityID,
		Name:         ev.Fingerprint.Name,
	})
}

// Payload 面向语义评估的脱敏 JSON 载荷（对齐 payload 方法）。
func (ev *EvaluationContext) Payload() map[string]any {
	payload := map[string]any{"fingerprint": objectPayload(ev.Fingerprint)}
	if ev.Case != nil {
		payload["case"] = objectPayload(ev.Case)
	}
	sanitized, _ := sanitizePayload(payload, ev.EvidenceTextLimit).(map[string]any)
	return sanitized
}

// RedactedEvidenceReference 生成稳定证据引用（不回传调用方自有 ID；对齐 base.py:89）。
func RedactedEvidenceReference(namespace, identifier string) string {
	digest := sha256.Sum256([]byte(identifier))
	return fmt.Sprintf("%s:sha256:%s", namespace, hex.EncodeToString(digest[:])[:24])
}

// SanitizeMetricResult 对内置或扩展评估器结果施加公开证据边界（对齐 base.py:96）。
func SanitizeMetricResult(result models.MetricResult, maxLength int) models.MetricResult {
	sanitizeEvidence := func(item models.EvidenceRef) models.EvidenceRef {
		item.Reference = sanitizeText(item.Reference, maxLength)
		item.Description = sanitizeText(item.Description, maxLength)
		if item.Metadata != nil {
			item.Metadata, _ = sanitizePayload(item.Metadata, maxLength).(map[string]any)
		}
		return item
	}
	failures := make([]models.FailureReason, 0, len(result.Failures))
	for _, item := range result.Failures {
		sanitizedEvidence := make([]models.EvidenceRef, 0, len(item.Evidence))
		for _, evidence := range item.Evidence {
			sanitizedEvidence = append(sanitizedEvidence, sanitizeEvidence(evidence))
		}
		item.Message = sanitizeText(item.Message, maxLength)
		if item.Details != nil {
			item.Details, _ = sanitizePayload(item.Details, maxLength).(map[string]any)
		}
		item.Evidence = sanitizedEvidence
		failures = append(failures, item)
	}
	suggestions := make([]models.ImprovementSuggestion, 0, len(result.Suggestions))
	for _, item := range result.Suggestions {
		item.Message = sanitizeText(item.Message, maxLength)
		if item.Metadata != nil {
			item.Metadata, _ = sanitizePayload(item.Metadata, maxLength).(map[string]any)
		}
		suggestions = append(suggestions, item)
	}
	evidence := make([]models.EvidenceRef, 0, len(result.Evidence))
	for _, item := range result.Evidence {
		evidence = append(evidence, sanitizeEvidence(item))
	}
	result.Reason = sanitizeText(result.Reason, maxLength)
	if result.Details != nil {
		result.Details, _ = sanitizePayload(result.Details, maxLength).(map[string]any)
	}
	result.Evidence = evidence
	result.Failures = failures
	result.Suggestions = suggestions
	return result
}

// Result 构造指标结果（对齐 base.py:169 result 方法）。
// score 传 nil 对齐 Python score=None。
func (b *BaseEvaluator) Result(ev *EvaluationContext, score *float64, status models.MetricStatus, reason string,
	details map[string]any, evidence []models.EvidenceRef, failures []models.FailureReason,
	suggestions []models.ImprovementSuggestion) *models.MetricResult {
	if details == nil {
		details = map[string]any{}
	}
	sanitizedDetails, _ := sanitizePayload(details, ev.EvidenceTextLimit).(map[string]any)
	return &models.MetricResult{
		MetricID:       b.MetricID(),
		CapabilityID:   ev.CapabilityID(),
		CapabilityType: ev.CapabilityType(),
		Score:          score,
		Status:         status,
		Reason:         sanitizeText(reason, ev.EvidenceTextLimit),
		Details:        sanitizedDetails,
		Evidence:       evidence,
		Failures:       failures,
		Suggestions:    suggestions,
		EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
	}
}

// NotApplicable 构造 not_applicable 结果（对齐 base.py:194 not_applicable 方法）。
// code 传空串时取 Python 默认 "missing_evaluation_input"。
func (b *BaseEvaluator) NotApplicable(ev *EvaluationContext, reason, code string) *models.MetricResult {
	if code == "" {
		code = "missing_evaluation_input"
	}
	sanitizedReason := sanitizeText(reason, ev.EvidenceTextLimit)
	return b.Result(ev, nil, models.MetricStatusNotApplicable, sanitizedReason,
		map[string]any{"not_applicable_code": code}, nil, nil, nil)
}

// Error 构造 error 结果（对齐 base.py:210 error 方法）。
// code 传空串取默认 "evaluation_failed"；evidenceReference 传空串取默认 "evaluator"。
func (b *BaseEvaluator) Error(ev *EvaluationContext, reason, code, evidenceReference string) *models.MetricResult {
	if code == "" {
		code = "evaluation_failed"
	}
	if evidenceReference == "" {
		evidenceReference = "evaluator"
	}
	sanitizedReason := sanitizeText(reason, ev.EvidenceTextLimit)
	evidence := models.EvidenceRef{
		EvidenceType: "evaluation_error",
		Reference:    sanitizeText(evidenceReference, ev.EvidenceTextLimit),
		Description:  "The evaluator failed without exposing its input payload.",
	}
	return b.Result(ev, nil, models.MetricStatusError, sanitizedReason, nil,
		[]models.EvidenceRef{evidence},
		[]models.FailureReason{{
			Code:     code,
			Message:  sanitizedReason,
			Severity: models.FailureSeverityError,
			Evidence: []models.EvidenceRef{evidence},
		}},
		[]models.ImprovementSuggestion{{
			Code:            "retry_evaluation",
			Message:         "Verify the evaluator dependency and retry this metric.",
			Priority:        models.SuggestionPriorityMedium,
			RelatedFailures: []string{code},
		}})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// objectPayload 将对象投影为 JSON 载荷（对齐 base.py:342 _object_payload）。
// Python 分支：dataclass asdict / model_dump(mode="json") / to_dict / 原值；
// Go 结构体经 JSON 往返（D-16-9-5：omitempty 零值省略 vs Python 含 null 键）。
func objectPayload(value any) any {
	switch value.(type) {
	case nil:
		return nil
	case *models.CapabilityFingerprint, models.CapabilityFingerprint,
		*models.EvaluationCase, models.EvaluationCase:
		data, err := json.Marshal(value)
		if err != nil {
			return pyStr(value)
		}
		var out any
		if err := json.Unmarshal(data, &out); err != nil {
			return pyStr(value)
		}
		return out
	default:
		return value
	}
}

// sanitizeText 脱敏并按码点截断文本（对齐 base.py:354 _sanitize_text）。
func sanitizeText(value any, maxLength int) string {
	text := models.RedactSensitiveText(pyStr(value))
	runes := []rune(text)
	if len(runes) > maxLength {
		return string(runes[:maxLength]) + "..."
	}
	return text
}

// sanitizePayload 递归脱敏载荷（对齐 base.py:361 _sanitize_payload）。
func sanitizePayload(value any, maxLength int) any {
	switch v := value.(type) {
	case map[string]any:
		sanitized := make(map[string]any, len(v))
		for key, item := range v {
			textKey := key
			if models.IsSensitiveName(textKey) {
				sanitized[textKey] = "<redacted>"
			} else if referenceIDKeys[textKey] {
				if s, ok := item.(string); ok {
					sanitized[textKey] = RedactedEvidenceReference(strings.TrimSuffix(textKey, "_id"), s)
				} else {
					sanitized[textKey] = sanitizePayload(item, maxLength)
				}
			} else {
				sanitized[textKey] = sanitizePayload(item, maxLength)
			}
		}
		return sanitized
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, sanitizePayload(item, maxLength))
		}
		return out
	case []string:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, sanitizePayload(item, maxLength))
		}
		return out
	case string:
		return sanitizeText(v, maxLength)
	case nil, bool, int, int64, float64, float32, json.Number:
		return v
	default:
		return sanitizeText(v, maxLength)
	}
}

// pyStr Python str() 近似（用于公共文本与日志形态）。
func pyStr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", v)
	}
}
