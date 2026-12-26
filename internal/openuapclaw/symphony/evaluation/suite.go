package evaluation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EvaluationWindow 可选的调用方定义事件时间窗口，用于轨迹聚合（对齐 suite.py:67）。
type EvaluationWindow struct {
	// Start 窗口起点（含；nil 表示不限）
	Start *time.Time
	// End 窗口终点（不含；nil 表示不限）
	End *time.Time
	// Label 窗口标签
	Label *string
	// startAware 起点时区感知标记（nil 表示按时间对象自身时区，视作 aware）
	startAware *bool
	// endAware 终点时区感知标记
	endAware *bool
}

// EvaluationSuite 在指纹与调用方轨迹上运行注册指标（对齐 suite.py:83）。
// 套件不执行被评能力、不计算综合分、不做准入裁决；重模型指标为显式 opt-in。
type EvaluationSuite struct {
	// llm 判分用 LLM 载体
	llm interfaces.SymphonyLLM
	// enableLLM 是否启用 LLM 判分
	enableLLM bool
	// evidenceTextLimit 证据文本截断上限
	evidenceTextLimit int
	// evaluators 已注册评估器（有序，对齐 Python dict 插入序）
	evaluators map[string]Evaluator
	// evaluatorOrder 注册插入序
	evaluatorOrder []string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// evaluationCacheProtocol 缓存签名协议版本（对齐 suite.py:42，对外缓存键按原值保留）
	evaluationCacheProtocol = "symphony-evaluation-suite-v5"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// Payload 窗口载荷（对齐 suite.py:75 payload 方法）。
func (w *EvaluationWindow) Payload() map[string]any {
	payload := map[string]any{"start": nil, "end": nil, "label": nil}
	if w.Start != nil {
		payload["start"] = formatISOFormat(*w.Start)
	}
	if w.End != nil {
		payload["end"] = formatISOFormat(*w.End)
	}
	if w.Label != nil {
		payload["label"] = *w.Label
	}
	return payload
}

// NewEvaluationSuite 构造套件（对齐 suite.py:90 __init__，步骤逐条）。
// evaluators 为 nil 时使用 9 个内置评估器（对齐 evaluators is None 分支）。
func NewEvaluationSuite(evaluators []Evaluator, llm interfaces.SymphonyLLM, enableLLM bool,
	evidenceTextLimit int) (*EvaluationSuite, error) {
	if evidenceTextLimit <= 0 {
		return nil, suiteConfigError("evidence_text_limit must be a positive integer")
	}
	suite := &EvaluationSuite{
		llm:               llm,
		enableLLM:         enableLLM,
		evidenceTextLimit: evidenceTextLimit,
		evaluators:        map[string]Evaluator{},
	}
	selected := evaluators
	if evaluators == nil {
		selected = BuiltinEvaluators()
	}
	for _, evaluator := range selected {
		if err := suite.Register(evaluator, false); err != nil {
			return nil, err
		}
	}
	return suite, nil
}

// DefaultEvaluationSuite 创建标准静态与轨迹指标套件（对齐 suite.py:116 default）。
func DefaultEvaluationSuite(llm interfaces.SymphonyLLM, enableLLM bool, evidenceTextLimit int) (*EvaluationSuite, error) {
	return NewEvaluationSuite(nil, llm, enableLLM, evidenceTextLimit)
}

// Evaluators 按注册序返回评估器（对齐 suite.py:132 evaluators property）。
func (s *EvaluationSuite) Evaluators() []Evaluator {
	out := make([]Evaluator, 0, len(s.evaluatorOrder))
	for _, metricID := range s.evaluatorOrder {
		out = append(out, s.evaluators[metricID])
	}
	return out
}

// MetricIDs 按注册序返回指标标识（对齐 suite.py:136 metric_ids property）。
func (s *EvaluationSuite) MetricIDs() []string {
	return append([]string{}, s.evaluatorOrder...)
}

// cacheSignatureProvider 扩展缓存签名可选接口（对齐 suite.py:690 getattr cache_signature）。
type cacheSignatureProvider interface {
	// CacheSignature 扩展稳定缓存签名
	CacheSignature() string
}

// CacheSignature 返回安全缓存键；不透明扩展禁用质量复用（对齐 suite.py:139）。
func (s *EvaluationSuite) CacheSignature() *string {
	evaluatorSignatures := make([]string, 0, len(s.Evaluators()))
	for _, evaluator := range s.Evaluators() {
		var signature *string
		if provider, ok := evaluator.(cacheSignatureProvider); ok {
			signature = extensionCacheSignature(provider)
		}
		if signature == nil {
			evaluatorType := reflect.TypeOf(evaluator)
			for evaluatorType != nil && evaluatorType.Kind() == reflect.Pointer {
				evaluatorType = evaluatorType.Elem()
			}
			// 偏差 D-16-9-8：Python 按模块前缀判定内建（_BUILTIN_EVALUATOR_MODULE），
			// Go 同包测试类型无法靠 PkgPath 区分，改为精确内建类型集合判定。
			if evaluatorType == nil || !builtinEvaluatorTypeSet()[evaluatorType] {
				return nil
			}
			signatureValue := fmt.Sprintf("%s:%s", evaluatorType.PkgPath(), evaluatorType.Name())
			signature = &signatureValue
		}
		evaluatorSignatures = append(evaluatorSignatures,
			fmt.Sprintf("%s:%s:%s", evaluator.MetricID(), evaluator.Scope(), *signature))
	}
	llmSignature := "disabled"
	if s.enableLLM {
		if s.llm == nil {
			return nil
		}
		provider, ok := s.llm.(cacheSignatureProvider)
		if !ok {
			return nil
		}
		extensionSignature := extensionCacheSignature(provider)
		if extensionSignature == nil {
			return nil
		}
		llmSignature = *extensionSignature
		if llmSignature == "" {
			return nil
		}
	}
	canonicalBytes, err := json.Marshal(map[string]any{
		"protocol":            evaluationCacheProtocol,
		"evaluators":          evaluatorSignatures,
		"llm":                 llmSignature,
		"evidence_text_limit": s.evidenceTextLimit,
	})
	if err != nil {
		return nil
	}
	digest := sha256.Sum256(canonicalBytes)
	value := hex.EncodeToString(digest[:])
	return &value
}

// Register 按稳定指标标识注册结构评估器（对齐 suite.py:179 register）。
// 偏差说明：Python 返回 self 以链式调用，Go 返回 error（注册链以构造期为主）。
func (s *EvaluationSuite) Register(evaluator Evaluator, replace bool) error {
	metricID, ok := validatedEvaluatorMetricID(evaluator)
	if !ok {
		return suiteConfigError("an evaluator requires metric_id, scope, and an evaluate method")
	}
	if _, exists := s.evaluators[metricID]; exists && !replace {
		return suiteConfigError(fmt.Sprintf("evaluator metric is already registered: %s", metricID))
	}
	if _, exists := s.evaluators[metricID]; !exists {
		s.evaluatorOrder = append(s.evaluatorOrder, metricID)
	}
	s.evaluators[metricID] = evaluator
	return nil
}

// Unregister 移除并返回已注册评估器；不在时返回 nil（对齐 suite.py:196）。
func (s *EvaluationSuite) Unregister(metricID string) Evaluator {
	evaluator, exists := s.evaluators[metricID]
	if !exists {
		return nil
	}
	delete(s.evaluators, metricID)
	for index, existing := range s.evaluatorOrder {
		if existing == metricID {
			s.evaluatorOrder = append(s.evaluatorOrder[:index], s.evaluatorOrder[index+1:]...)
			break
		}
	}
	return evaluator
}

// Evaluate 评估一个指纹并聚合所选轨迹窗口（对齐 suite.py:201 evaluate，步骤逐条）。
func (s *EvaluationSuite) Evaluate(ctx context.Context, fingerprint *models.CapabilityFingerprint,
	cases []models.EvaluationCase, window *EvaluationWindow, metricIDs []string) (*models.QualityResult, error) {
	validatedFingerprint, err := suiteValidateFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	validatedCases, err := suiteValidateCases(cases)
	if err != nil {
		return nil, err
	}
	selectedWindow, err := s.coerceWindow(window)
	if err != nil {
		return nil, err
	}
	selectedEvaluators, err := s.selectEvaluators(metricIDs)
	if err != nil {
		return nil, err
	}
	selectedCases, err := s.selectCases(validatedFingerprint, validatedCases, selectedWindow)
	if err != nil {
		return nil, err
	}
	results := make([]models.MetricResult, 0)
	for _, evaluator := range selectedEvaluators {
		if evaluator.Scope() == EvaluationScopeStatic {
			results = append(results, *s.run(ctx, evaluator, &EvaluationContext{
				Fingerprint:       validatedFingerprint,
				LLM:               s.llm,
				LLMEnabled:        s.enableLLM,
				EvidenceTextLimit: s.evidenceTextLimit,
			}))
			continue
		}
		if len(selectedCases) == 0 {
			results = append(results, *s.run(ctx, evaluator, &EvaluationContext{
				Fingerprint:       validatedFingerprint,
				LLM:               s.llm,
				LLMEnabled:        s.enableLLM,
				EvidenceTextLimit: s.evidenceTextLimit,
			}))
			continue
		}
		for index := range selectedCases {
			traceCase := selectedCases[index]
			result := s.run(ctx, evaluator, &EvaluationContext{
				Fingerprint:       validatedFingerprint,
				Case:              &traceCase,
				LLM:               s.llm,
				LLMEnabled:        s.enableLLM,
				EvidenceTextLimit: s.evidenceTextLimit,
			})
			details := copyDetails(result.Details)
			if _, exists := details["case_reference"]; !exists {
				details["case_reference"] = RedactedEvidenceReference("case", traceCase.CaseID)
			}
			updated := *result
			updated.Details = details
			results = append(results, updated)
		}
	}
	sampleCount := len(selectedCases)
	capabilityID := validatedFingerprint.CapabilityID
	capabilityType := validatedFingerprint.CapabilityType
	return s.Aggregate(results, selectedWindow, &sampleCount, &capabilityID, &capabilityType)
}

// EvaluateStatic 仅运行已注册静态指标（对齐 suite.py:266 evaluate_static）。
func (s *EvaluationSuite) EvaluateStatic(ctx context.Context, fingerprint *models.CapabilityFingerprint,
	metricIDs []string) ([]models.MetricResult, error) {
	validatedFingerprint, err := suiteValidateFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	selectedEvaluators, err := s.selectEvaluators(metricIDs)
	if err != nil {
		return nil, err
	}
	results := make([]models.MetricResult, 0)
	for _, evaluator := range selectedEvaluators {
		if evaluator.Scope() != EvaluationScopeStatic {
			continue
		}
		results = append(results, *s.run(ctx, evaluator, &EvaluationContext{
			Fingerprint:       validatedFingerprint,
			LLM:               s.llm,
			LLMEnabled:        s.enableLLM,
			EvidenceTextLimit: s.evidenceTextLimit,
		}))
	}
	return results, nil
}

// EvaluateCase 仅运行已注册轨迹指标评估单条用例（对齐 suite.py:292 evaluate_case）。
func (s *EvaluationSuite) EvaluateCase(ctx context.Context, fingerprint *models.CapabilityFingerprint,
	traceCase models.EvaluationCase, metricIDs []string) ([]models.MetricResult, error) {
	validatedFingerprint, err := suiteValidateFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	validatedCases, err := suiteValidateCases([]models.EvaluationCase{traceCase})
	if err != nil {
		return nil, err
	}
	validatedCase := validatedCases[0]
	if err := validateCaseIdentity(validatedFingerprint, validatedCase); err != nil {
		return nil, err
	}
	selectedEvaluators, err := s.selectEvaluators(metricIDs)
	if err != nil {
		return nil, err
	}
	results := make([]models.MetricResult, 0)
	for _, evaluator := range selectedEvaluators {
		if evaluator.Scope() != EvaluationScopeTrace {
			continue
		}
		results = append(results, *s.run(ctx, evaluator, &EvaluationContext{
			Fingerprint:       validatedFingerprint,
			Case:              &validatedCase,
			LLM:               s.llm,
			LLMEnabled:        s.enableLLM,
			EvidenceTextLimit: s.evidenceTextLimit,
		}))
	}
	return results, nil
}

// Aggregate 聚合指标事实，不产出综合分或门禁（对齐 suite.py:322 aggregate，步骤逐条）。
func (s *EvaluationSuite) Aggregate(results []models.MetricResult, window *EvaluationWindow,
	sampleCount *int, capabilityID *string, capabilityType *string) (*models.QualityResult, error) {
	validatedResults := make([]models.MetricResult, 0, len(results))
	for _, result := range results {
		validated, err := validateMetricResult(result)
		if err != nil {
			return nil, suiteSchemaError("metric results are invalid", err)
		}
		validatedResults = append(validatedResults, SanitizeMetricResult(validated, s.evidenceTextLimit))
	}
	selectedWindow, err := s.coerceWindow(window)
	if err != nil {
		return nil, err
	}
	if err := validateWindow(selectedWindow); err != nil {
		return nil, err
	}
	identities := map[[2]string]bool{}
	for _, result := range validatedResults {
		identities[[2]string{result.CapabilityID, result.CapabilityType}] = true
	}
	if capabilityID != nil && capabilityType != nil {
		identities[[2]string{*capabilityID, *capabilityType}] = true
	}
	if len(identities) != 1 {
		return nil, suiteSchemaError("metric results must share exactly one capability identity", nil)
	}
	var identity [2]string
	for key := range identities {
		identity = key
	}
	grouped := map[string][]models.MetricResult{}
	order := make([]string, 0)
	for _, result := range validatedResults {
		if _, exists := grouped[result.MetricID]; !exists {
			order = append(order, result.MetricID)
		}
		grouped[result.MetricID] = append(grouped[result.MetricID], result)
	}
	aggregated := make([]models.MetricResult, 0, len(order))
	for _, metricID := range order {
		aggregated = append(aggregated, *s.aggregateMetric(metricID, grouped[metricID]))
	}
	inferredCount := 0
	for _, items := range grouped {
		if len(items) > inferredCount {
			inferredCount = len(items)
		}
	}
	count := inferredCount
	if sampleCount != nil {
		count = *sampleCount
	}
	if count < 0 {
		return nil, suiteSchemaError("sample_count must be non-negative", nil)
	}
	details := map[string]any{
		"aggregation":     "per_metric",
		"composite_score": "not_computed",
	}
	if selectedWindow != nil {
		details["window"] = selectedWindow.Payload()
	}
	return &models.QualityResult{
		CapabilityID:   identity[0],
		CapabilityType: identity[1],
		Score:          nil,
		Metrics:        aggregated,
		Confidence:     qualityConfidence(count),
		SampleCount:    count,
		EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
		Details:        details,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// run 执行单个评估器并施加 fail-soft 与结果身份校验（对齐 suite.py:382 _run）。
func (s *EvaluationSuite) run(ctx context.Context, evaluator Evaluator, ev *EvaluationContext) (result *models.MetricResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			errorType := "RuntimeError"
			if err, ok := recovered.(error); ok {
				errorType = errorTypeName(err)
			}
			result = suiteErrorResult(evaluator.MetricID(), ev, errorType)
		}
	}()
	raw := evaluator.Evaluate(ctx, ev)
	if raw == nil {
		return suiteErrorResult(evaluator.MetricID(), ev, "TypeError")
	}
	validated, err := validateMetricResult(*raw)
	if err != nil {
		return suiteErrorResult(evaluator.MetricID(), ev, "ValidationError")
	}
	sanitized := SanitizeMetricResult(validated, s.evidenceTextLimit)
	if sanitized.MetricID != evaluator.MetricID() {
		return suiteErrorResult(evaluator.MetricID(), ev, "ValueError")
	}
	if sanitized.CapabilityID != ev.CapabilityID() || sanitized.CapabilityType != ev.CapabilityType() {
		return suiteErrorResult(evaluator.MetricID(), ev, "ValueError")
	}
	return &sanitized
}

// suiteErrorResult 评估器失败降级结果（对齐 suite.py:402 _error_result）。
func suiteErrorResult(metricID string, ev *EvaluationContext, errorType string) *models.MetricResult {
	reason := fmt.Sprintf("Evaluator failed (%s).", errorType)
	evidence := models.EvidenceRef{
		EvidenceType: "evaluation_error",
		Reference:    fmt.Sprintf("evaluator:%s", metricID),
		Description:  "The evaluator failed; input and exception text were not retained.",
	}
	return &models.MetricResult{
		MetricID:       metricID,
		CapabilityID:   ev.CapabilityID(),
		CapabilityType: ev.CapabilityType(),
		Score:          nil,
		Status:         models.MetricStatusError,
		Reason:         reason,
		Evidence:       []models.EvidenceRef{evidence},
		Failures: []models.FailureReason{{
			Code:     "evaluator_failed",
			Message:  reason,
			Severity: models.FailureSeverityError,
			Evidence: []models.EvidenceRef{evidence},
			Details:  map[string]any{"error_type": errorType},
		}},
		Suggestions: []models.ImprovementSuggestion{{
			Code:            "inspect_evaluator",
			Message:         "Inspect the registered evaluator and retry this metric.",
			Priority:        models.SuggestionPriorityMedium,
			RelatedFailures: []string{"evaluator_failed"},
		}},
		EvaluatedAt: time.Now().UTC().Format(metricEvaluatedAtLayout),
	}
}

// selectEvaluators 按 metric_ids 选评估器（对齐 suite.py:437 _select_evaluators）。
func (s *EvaluationSuite) selectEvaluators(metricIDs []string) ([]Evaluator, error) {
	if metricIDs == nil {
		return s.Evaluators(), nil
	}
	unknown := make([]string, 0)
	for _, metricID := range metricIDs {
		if _, exists := s.evaluators[metricID]; !exists {
			unknown = append(unknown, metricID)
		}
	}
	if len(unknown) > 0 {
		return nil, suiteConfigError(fmt.Sprintf("unknown evaluation metrics: %s", strings.Join(unknown, ", ")))
	}
	selected := make([]Evaluator, 0, len(metricIDs))
	for _, metricID := range metricIDs {
		selected = append(selected, s.evaluators[metricID])
	}
	return selected, nil
}

// selectCases 校验身份并按窗口过滤用例（对齐 suite.py:448 _select_cases）。
func (s *EvaluationSuite) selectCases(fingerprint *models.CapabilityFingerprint, cases []models.EvaluationCase,
	window *EvaluationWindow) ([]models.EvaluationCase, error) {
	selected := make([]models.EvaluationCase, 0)
	if err := validateWindow(window); err != nil {
		return nil, err
	}
	for _, traceCase := range cases {
		if err := validateCaseIdentity(fingerprint, traceCase); err != nil {
			return nil, err
		}
		if window != nil && (window.Start != nil || window.End != nil) {
			if traceCase.EventTime == nil {
				continue
			}
			eventTime, eventAware, err := parseEvalDateTime(*traceCase.EventTime)
			if err != nil {
				return nil, suiteSchemaError("invalid event_time", err)
			}
			if window.Start != nil {
				startAware := true
				if window.startAware != nil {
					startAware = *window.startAware
				}
				if startAware != eventAware {
					return nil, suiteSchemaError("window and event_time timezone awareness must match", nil)
				}
				if eventTime.Before(*window.Start) {
					continue
				}
			}
			if window.End != nil {
				endAware := true
				if window.endAware != nil {
					endAware = *window.endAware
				}
				if endAware != eventAware {
					return nil, suiteSchemaError("window and event_time timezone awareness must match", nil)
				}
				if !eventTime.Before(*window.End) {
					continue
				}
			}
		}
		selected = append(selected, traceCase)
	}
	return selected, nil
}

// validateCaseIdentity 校验用例身份与指纹匹配（对齐 suite.py:476 _validate_case_identity）。
func validateCaseIdentity(fingerprint *models.CapabilityFingerprint, traceCase models.EvaluationCase) error {
	directMatch := traceCase.CapabilityID == fingerprint.CapabilityID &&
		traceCase.CapabilityType == fingerprint.CapabilityType
	if !directMatch && !models.MessageReferencesFingerprint(traceCase.Message, models.FingerprintIdentity{
		CapabilityID: fingerprint.CapabilityID,
		Name:         fingerprint.Name,
	}) {
		return suiteSchemaError("evaluation case identity does not match fingerprint", nil)
	}
	return nil
}

// suiteValidateFingerprint 校验指纹（对齐 suite.py:488 _validate_fingerprint）。
func suiteValidateFingerprint(fingerprint *models.CapabilityFingerprint) (*models.CapabilityFingerprint, error) {
	if fingerprint == nil {
		return nil, suiteSchemaError("capability fingerprint is invalid", nil)
	}
	validated, err := revalidateFingerprint(fingerprint)
	if err != nil {
		return nil, suiteSchemaError("capability fingerprint is invalid", err)
	}
	return validated, nil
}

// revalidateFingerprint JSON 往返校验（对齐 pydantic model_validate）
func revalidateFingerprint(fingerprint *models.CapabilityFingerprint) (*models.CapabilityFingerprint, error) {
	data, err := json.Marshal(fingerprint)
	if err != nil {
		return nil, err
	}
	var validated models.CapabilityFingerprint
	if err := json.Unmarshal(data, &validated); err != nil {
		return nil, err
	}
	return &validated, nil
}

// suiteValidateCases 校验用例列表（对齐 suite.py:499 _validate_cases）。
func suiteValidateCases(cases []models.EvaluationCase) ([]models.EvaluationCase, error) {
	validated := make([]models.EvaluationCase, 0, len(cases))
	for _, traceCase := range cases {
		data, err := json.Marshal(traceCase)
		if err != nil {
			return nil, suiteSchemaError("evaluation cases are invalid", err)
		}
		var item models.EvaluationCase
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, suiteSchemaError("evaluation cases are invalid", err)
		}
		validated = append(validated, item)
	}
	return validated, nil
}

// validateMetricResult 直接校验指标结果（对齐 MetricResult.model_validate）。
// 经 models.NewMetricResult 走字段校验与脱敏，保留 Details 内数字原始类型（不经 JSON 往返）。
func validateMetricResult(result models.MetricResult) (models.MetricResult, error) {
	validated, err := models.NewMetricResult(result.MetricID, result.CapabilityID, result.CapabilityType,
		result.Score, result.Status, result.Reason, result.Details, result.Evidence, result.Failures,
		result.Suggestions, result.EvaluatedAt)
	if err != nil {
		return result, err
	}
	return *validated, nil
}

// coerceWindow 窗口形态归一（对齐 suite.py:510 _coerce_window）。
// D-16-9-13：Go 公开签名收窄为 *EvaluationWindow；Python Mapping 窗口形态由
// coerceWindowMap(map[string]any) 显式承载（不再以 any 泛化入口）。
func (s *EvaluationSuite) coerceWindow(window *EvaluationWindow) (*EvaluationWindow, error) {
	if window == nil {
		return nil, nil
	}
	copied := *window
	return &copied, nil
}

// coerceWindowMap 映射形态窗口归一（对齐 suite.py:510 Mapping 分支）。
// 入参为具体 map[string]any，仅按 Python Mapping 值动态类型逐键收窄。
func (s *EvaluationSuite) coerceWindowMap(raw map[string]any) (*EvaluationWindow, error) {
	startTime, startAware, err := coerceWindowDatetime(raw["start"])
	if err != nil {
		return nil, suiteSchemaError("invalid evaluation window", err)
	}
	endTime, endAware, err := coerceWindowDatetime(raw["end"])
	if err != nil {
		return nil, suiteSchemaError("invalid evaluation window", err)
	}
	coerced := &EvaluationWindow{Start: startTime, End: endTime, startAware: startAware, endAware: endAware}
	if rawLabel, exists := raw["label"]; exists && rawLabel != nil {
		label, ok := rawLabel.(string)
		if !ok {
			return nil, suiteSchemaError("window label must be text", nil)
		}
		coerced.Label = &label
	}
	return coerced, nil
}

// coerceWindowDatetime 窗口边界 datetime/ISO 字符串归一（对齐 suite.py:529）。
// 值为映射元素动态类型边界（nil/time/string）。
func coerceWindowDatetime(value any) (*time.Time, *bool, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil, nil
	case *time.Time:
		return v, nil, nil
	case time.Time:
		copied := v
		return &copied, nil, nil
	case string:
		parsed, aware, err := parseEvalDateTime(v)
		if err != nil {
			return nil, nil, err
		}
		return &parsed, &aware, nil
	default:
		return nil, nil, fmt.Errorf("window boundary must be a datetime or ISO-8601 string")
	}
}

// parseEvalDateTime 解析 ISO-8601 字符串并返回时区感知标记
func parseEvalDateTime(value string) (time.Time, bool, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, true, nil
	}
	parsed, err := time.Parse("2006-01-02T15:04:05.999999999", value)
	if err != nil {
		return time.Time{}, false, err
	}
	return parsed, false, nil
}

// validateWindow 校验窗口边界（对齐 suite.py:537 _validate_window）。
func validateWindow(window *EvaluationWindow) error {
	if window == nil {
		return nil
	}
	// Label 为 *string 静态约束；映射输入的 label 类型校验在 coerceWindowMap 完成
	if window.Start != nil && window.End != nil {
		startAware := true
		if window.startAware != nil {
			startAware = *window.startAware
		}
		endAware := true
		if window.endAware != nil {
			endAware = *window.endAware
		}
		if startAware != endAware {
			return suiteSchemaError("window start and end timezone awareness must match", nil)
		}
		if window.End.Before(*window.Start) {
			return suiteSchemaError("window end precedes start", nil)
		}
	}
	return nil
}

// qualityConfidence 样本数到置信度阶梯（对齐 suite.py:561 _confidence）。
func qualityConfidence(sampleCount int) models.QualityConfidence {
	switch {
	case sampleCount == 0:
		return models.QualityConfidenceNone
	case sampleCount == 1:
		return models.QualityConfidenceLow
	case sampleCount < 10:
		return models.QualityConfidenceNormal
	default:
		return models.QualityConfidenceHigh
	}
}

// aggregateMetric 聚合单指标窗口结果（对齐 suite.py:570 _aggregate_metric，分支逐条）。
func (s *EvaluationSuite) aggregateMetric(metricID string, results []models.MetricResult) *models.MetricResult {
	template := results[0]
	counts := map[string]any{
		"window_result_count":  len(results),
		"pass_count":           countStatuses(results, models.MetricStatusPass),
		"fail_count":           countStatuses(results, models.MetricStatusFail),
		"not_applicable_count": countStatuses(results, models.MetricStatusNotApplicable),
		"error_count":          countStatuses(results, models.MetricStatusError),
		"observed_count":       countStatuses(results, models.MetricStatusObserved),
	}
	if len(results) == 1 {
		details := copyDetails(template.Details)
		for key, value := range counts {
			details[key] = value
		}
		copied := template
		copied.Details = details
		return &copied
	}
	details := counts
	caseReferences := sortedStringDetailValues(results, "case_reference")
	notApplicableCodes := sortedStringDetailValues(results, "not_applicable_code")
	if len(caseReferences) > 0 {
		details["case_references"] = caseReferences
	}
	if len(notApplicableCodes) > 0 {
		details["not_applicable_codes"] = notApplicableCodes
	}
	if metricID == "latency" {
		for _, latencyType := range []string{"ttft", "e2e"} {
			samples := make([]float64, 0)
			for _, result := range results {
				latencyValue, exists := result.Details[latencyType+"_ms"]
				if !exists {
					continue
				}
				number, ok := numericDetailValue(latencyValue)
				if !ok {
					continue
				}
				samples = append(samples, number)
			}
			if len(samples) > 0 {
				stats := LatencyStatistics(samples)
				delete(stats, "samples_ms")
				details[latencyType] = stats
			}
		}
	}
	scored := make([]models.MetricResult, 0)
	for _, result := range results {
		if result.Score != nil {
			scored = append(scored, result)
		}
	}
	evidence := deduplicateEvidence(collectEvidence(results))
	failures := deduplicateFailures(collectFailures(results))
	suggestions := deduplicateSuggestions(collectSuggestions(results))
	if len(scored) > 0 {
		total := 0.0
		allPass := true
		for _, result := range scored {
			total += *result.Score
			if result.Status != models.MetricStatusPass {
				allPass = false
			}
		}
		score := total / float64(len(scored))
		status := models.MetricStatusFail
		if allPass {
			status = models.MetricStatusPass
		}
		reason := "Metric results were aggregated across the supplied window."
		if errorCount, _ := counts["error_count"].(int); errorCount > 0 {
			reason = "Available scored metric results were aggregated; failed evaluations without scores were excluded."
		}
		return &models.MetricResult{
			MetricID:       metricID,
			CapabilityID:   template.CapabilityID,
			CapabilityType: template.CapabilityType,
			Score:          &score,
			Status:         status,
			Reason:         reason,
			Details:        details,
			Evidence:       evidence,
			Failures:       failures,
			Suggestions:    suggestions,
			EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
		}
	}
	if errorCount, _ := counts["error_count"].(int); errorCount > 0 {
		return &models.MetricResult{
			MetricID:       metricID,
			CapabilityID:   template.CapabilityID,
			CapabilityType: template.CapabilityType,
			Score:          nil,
			Status:         models.MetricStatusError,
			Reason:         "At least one metric evaluation failed in the aggregation window.",
			Details:        details,
			Evidence:       evidence,
			Failures:       failures,
			Suggestions:    suggestions,
			EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
		}
	}
	for _, result := range results {
		if result.Status == models.MetricStatusObserved {
			return &models.MetricResult{
				MetricID:       metricID,
				CapabilityID:   template.CapabilityID,
				CapabilityType: template.CapabilityType,
				Score:          nil,
				Status:         models.MetricStatusObserved,
				Reason:         "Raw observations were aggregated without a target or admission threshold.",
				Details:        details,
				Evidence:       evidence,
				Failures:       failures,
				Suggestions:    suggestions,
				EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
			}
		}
	}
	return &models.MetricResult{
		MetricID:       metricID,
		CapabilityID:   template.CapabilityID,
		CapabilityType: template.CapabilityType,
		Score:          nil,
		Status:         models.MetricStatusNotApplicable,
		Reason:         "No applicable metric result was available in the aggregation window.",
		Details:        details,
		Evidence:       evidence,
		Failures:       failures,
		Suggestions:    suggestions,
		EvaluatedAt:    time.Now().UTC().Format(metricEvaluatedAtLayout),
	}
}

// validationError 评估器校验元信息（对齐 suite.py:54 _validated_evaluator_metric_id）。
func validatedEvaluatorMetricID(evaluator Evaluator) (string, bool) {
	if evaluator == nil {
		return "", false
	}
	value := reflect.ValueOf(evaluator)
	if value.Kind() == reflect.Pointer && value.IsNil() {
		return "", false
	}
	metricID := evaluator.MetricID()
	if metricID == "" || strings.TrimSpace(metricID) != metricID {
		return "", false
	}
	scope := evaluator.Scope()
	if scope != EvaluationScopeStatic && scope != EvaluationScopeTrace {
		return "", false
	}
	return metricID, true
}

// extensionCacheSignature 扩展签名读取（对齐 suite.py:690 _extension_cache_signature）。
// D-16-9-12：Go 侧以 cacheSignatureProvider 接口承载（Python 属性/零参方法两形态统一为方法）；
// 是否实现可选接口由调用点以接口断言探测（不再传 any）。
func extensionCacheSignature(provider cacheSignatureProvider) (signature *string) {
	defer func() {
		if recover() != nil {
			signature = nil
		}
	}()
	value := provider.CacheSignature()
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// builtinEvaluatorTypeSet 内建评估器具体类型集合（对齐 _BUILTIN_EVALUATOR_MODULE 判定语义）
func builtinEvaluatorTypeSet() map[reflect.Type]bool {
	set := map[reflect.Type]bool{}
	for _, evaluator := range BuiltinEvaluators() {
		evaluatorType := reflect.TypeOf(evaluator)
		for evaluatorType.Kind() == reflect.Pointer {
			evaluatorType = evaluatorType.Elem()
		}
		set[evaluatorType] = true
	}
	return set
}

// copyDetails 复制明细映射（对齐 dict(details)）
func copyDetails(source map[string]any) map[string]any {
	copied := make(map[string]any, len(source))
	for key, value := range source {
		copied[key] = value
	}
	return copied
}

// countStatuses 统计指定状态数量
func countStatuses(results []models.MetricResult, status models.MetricStatus) int {
	count := 0
	for _, result := range results {
		if result.Status == status {
			count++
		}
	}
	return count
}

// sortedStringDetailValues 收集排序的字符串 details 值（对齐 sorted({str(...)})）。
func sortedStringDetailValues(results []models.MetricResult, key string) []string {
	seen := map[string]bool{}
	values := make([]string, 0)
	for _, result := range results {
		raw, exists := result.Details[key]
		if !exists {
			continue
		}
		if text, ok := raw.(string); ok {
			if !seen[text] {
				seen[text] = true
				values = append(values, text)
			}
			continue
		}
		text := pyStr(raw)
		if !seen[text] {
			seen[text] = true
			values = append(values, text)
		}
	}
	sort.Strings(values)
	return values
}

// numericDetailValue details 数值取值（排除 bool；对齐 isinstance(int, float) 判定）
func numericDetailValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// collectEvidence 汇总证据
func collectEvidence(results []models.MetricResult) []models.EvidenceRef {
	out := make([]models.EvidenceRef, 0)
	for _, result := range results {
		out = append(out, result.Evidence...)
	}
	return out
}

// collectFailures 汇总失败原因
func collectFailures(results []models.MetricResult) []models.FailureReason {
	out := make([]models.FailureReason, 0)
	for _, result := range results {
		out = append(out, result.Failures...)
	}
	return out
}

// collectSuggestions 汇总改进建议
func collectSuggestions(results []models.MetricResult) []models.ImprovementSuggestion {
	out := make([]models.ImprovementSuggestion, 0)
	for _, result := range results {
		out = append(out, result.Suggestions...)
	}
	return out
}

// deduplicateEvidence 证据去重（对齐 suite.py:682 _deduplicate：序列化键保首现序）
func deduplicateEvidence(items []models.EvidenceRef) []models.EvidenceRef {
	seen := map[string]bool{}
	out := make([]models.EvidenceRef, 0, len(items))
	for _, item := range items {
		data, err := json.Marshal(item)
		key := string(data)
		if err != nil {
			key = fmt.Sprintf("%v", item)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	return out
}

// deduplicateFailures 失败原因去重
func deduplicateFailures(items []models.FailureReason) []models.FailureReason {
	seen := map[string]bool{}
	out := make([]models.FailureReason, 0, len(items))
	for _, item := range items {
		data, err := json.Marshal(item)
		key := string(data)
		if err != nil {
			key = fmt.Sprintf("%v", item)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	return out
}

// deduplicateSuggestions 改进建议去重
func deduplicateSuggestions(items []models.ImprovementSuggestion) []models.ImprovementSuggestion {
	seen := map[string]bool{}
	out := make([]models.ImprovementSuggestion, 0, len(items))
	for _, item := range items {
		data, err := json.Marshal(item)
		key := string(data)
		if err != nil {
			key = fmt.Sprintf("%v", item)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	return out
}

// formatISOFormat Python datetime.isoformat 近似（带偏移；UTC 输出 +00:00）
func formatISOFormat(value time.Time) string {
	return value.Format("2006-01-02T15:04:05.999999-07:00")
}

// suiteConfigError 配置错误（对齐 COMPONENT_SYMPHONY_CONFIG_ERROR）
func suiteConfigError(reason string) error {
	return exception.BuildError(exception.StatusComponentSymphonyConfigError,
		exception.WithParam("reason", reason))
}

// suiteSchemaError schema 错误（对齐 COMPONENT_SYMPHONY_SCHEMA_INVALID）
func suiteSchemaError(reason string, cause error) error {
	options := []exception.ErrorOption{exception.WithParam("reason", reason)}
	if cause != nil {
		options = append(options, exception.WithCause(cause))
	}
	return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid, options...)
}
