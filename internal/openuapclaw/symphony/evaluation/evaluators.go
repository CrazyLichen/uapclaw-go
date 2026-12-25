package evaluation

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StructureConformanceEvaluator 检查归一化指纹公开结构契约（对齐 evaluators.py:144）。
type StructureConformanceEvaluator struct {
	BaseEvaluator
}

// TraceEvaluator 需要调用方提供轨迹用例的指标基类（对齐 evaluators.py:288）。
type TraceEvaluator struct {
	BaseEvaluator
}

// SuccessRateEvaluator 汇报提供的执行用例是否成功（对齐 evaluators.py:308）。
type SuccessRateEvaluator struct {
	TraceEvaluator
}

// LatencyEvaluator 观测调用方提供的 TTFT 与端到端延迟，不打分（对齐 evaluators.py:392）。
type LatencyEvaluator struct {
	TraceEvaluator
}

// DescriptionQualityEvaluator 判定描述是否足够具体可发现、可使用（对齐 evaluators.py:209）。
type DescriptionQualityEvaluator struct {
	LLMJudgeEvaluator
}

// ClassificationConsistencyEvaluator 判定描述/画像/分类/标签语义一致（对齐 evaluators.py:248）。
type ClassificationConsistencyEvaluator struct {
	LLMJudgeEvaluator
}

// LLMTraceEvaluator 语义轨迹指标基类（对齐 evaluators.py:299）。
// 语言层限制：Python 为 (LLMJudgeEvaluator, TraceEvaluator) 双继承，
// Go 无多继承且菱形嵌入 BaseEvaluator 会歧义，改为嵌入 LLMJudgeEvaluator
// 并自带 require_case 语义（D-16-9-7）。
type LLMTraceEvaluator struct {
	LLMJudgeEvaluator
}

// AccuracyEvaluator 判定提供结果的事实/期望输出正确性（对齐 evaluators.py:438）。
type AccuracyEvaluator struct {
	LLMTraceEvaluator
}

// CompletenessEvaluator 判定结果是否完成请求工作的全部实质部分（对齐 evaluators.py:560）。
type CompletenessEvaluator struct {
	LLMTraceEvaluator
}

// CapabilitySelectionEvaluator 判定轨迹选中的能力是否相关且充分（对齐 evaluators.py:621）。
type CapabilitySelectionEvaluator struct {
	LLMTraceEvaluator
}

// CompositionEffectivenessEvaluator 判定多能力组合的顺序/交接是否有效（对齐 evaluators.py:646）。
type CompositionEffectivenessEvaluator struct {
	LLMTraceEvaluator
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// descriptionQualityRubric DescriptionQualityEvaluator.rubric（逐字复制 evaluators.py）
	descriptionQualityRubric = `Judge whether the capability description clearly states what the capability does, when it should be used, and material limits without unsupported claims.`
	// classificationConsistencyRubric ClassificationConsistencyEvaluator.rubric（逐字复制 evaluators.py）
	classificationConsistencyRubric = `Judge whether classification and tags are semantically consistent with the capability description, profile, inputs, and outputs.`
	// accuracyResponseInstruction AccuracyEvaluator.response_instruction（逐字复制）
	accuracyResponseInstruction = `Return only JSON with score 0, 1, or null and a concise reason.
When score is null, reason must state which not-applicable condition applies.`
	// accuracyRubric AccuracyEvaluator.rubric（逐字复制 evaluators.py）
	accuracyRubric = `准确性三值评分标准：
请先判断本次准确性评估是否适用。仅在满足下列“不适用”条件之一时，返回 score=null；否则必须继续按照准确或不准确规则返回 score=1 或 score=0。
不适用（score=null）：
1. 用户 query 与 Evaluation data 中 fingerprint.description 描述的 Skill 能力范围明确无关，且 query 中不存在任何属于该 Skill 的实质子意图。
2. 完整 message 和可选 output 中没有任何可供用户使用、可进行事实准确性 判断的实质回答，只包含内部规划、路由标记、工具调用参数、空工具结果、状态信息、NO_REPLY 或无实质内容的拒答。
3. 工具结果中如果包含明确、完整、实际可作为会话结果的自然语言回答，应视为存在实质回答；仅有工具调用或原始结构化数据不自动等于实质回答。
不得返回 score=null 的情况：
- 已存在面向用户的实质回答，但回答不完整、质量较差或包含事实错误；此时必须返回 score=0 或 score=1。
- 事实证据不足、缺少后续确认或评估模型不了解新知识；这些情况必须继续遵循本 rubric 的证据规则，不能以此返回 null。
- query 同时包含多个意图，只要其中存在属于当前 Skill 的实质子意图，就必须评估相关回答并返回 0 或 1。
优秀（score=1，满足以下所有条件）：
- 无事实性错误，核心信息准确。
- 完全符合客观事实，无任何事实性错误。
- 逻辑严密，推理严谨，无逻辑谬误。
- 符合行业规范/专业规范，表述专业。
- 新知识/新产品场景：当回答涉及新知识、新产品、新功能等内容时，即使评估模型的历史训练数据中未包含这些信息，只要回答逻辑合理、符合用户需求、表述清晰，也应判断为准确回答。
不及格（score=0，满足以下条件之一）：
- 存在事实性错误，与客观事实不符。
- 存在逻辑谬误，推理过程断裂。
- 存在专业偏差，违背行业标准/专业规范。
- 输出内容不可用，可能误导用户。
补充规则：
1. 事实核查：以有无事实错误为首要判断标准，检查执行结果中是否存在事实性错误。
2. 逻辑验证：检查推理过程是否严密，是否存在逻辑谬误。
3. 专业规范：评估是否符合行业规范/专业规范。
4. 新知识处理：对于涉及新知识、新产品、新功能的内容，评估其逻辑合理性和表述清晰度。
5. 时间基准：Evaluation data 中的 reference_time 是本次评估的权威当前时间，即使它晚于模型训练截止时间，也必须将其视为真实时间基准。不得仅因电影、产品、功能或事件晚于模型训练时间，就认定其尚未发生或存在事实错误。对于训练截止时间之后的信息，优先依据工具结果、对话上下文和回答的内部一致性判断；没有相反证据时，不得仅以模型不知道该信息为由判定 score=0；但如果工具结果或上下文与回答矛盾，仍应判定为事实错误。
6. 时间证据判断：将今年、今天、当前等相对时间统一按 reference_time 解析。工具内容的发布时间与其描述的事件日期是两个不同时间，不得混淆。如果较早发布的工具结果说明事件计划于某个日期发生，且事件日期不晚于 reference_time，则回答称该事件已经发生不与该工具结果矛盾。只有存在延期、取消、尚未发生等相反证据时，才能据此判定事实错误。缺少事件发生后的二次确认属于证据不足；证据不足不等于事实错误，也不等于证据矛盾。
7. 错误判定的证据要求：判定 score=0 时，必须指出回答中的具体事实，以及与其直接冲突的工具结果、上下文证据或确定的客观事实。新闻发布时间早于事件日期本身不构成冲突。如果没有明确相反证据，不得把不确定或缺少后续确认解释为事实错误。
注意事项：如果数据不完整但不存在明确错误或相反证据，应判定 score=1，并在 reason 中简要说明证据边界。核心评估重点是有无事实错误，只要存在事实性错误即判定为不及格。`
	// completenessRubric CompletenessEvaluator.rubric（逐字复制 evaluators.py）
	completenessRubric = `Judge whether the complete message trace and optional output complete every material part of the caller-supplied query. Treat assistant requests to tools and the corresponding tool responses as execution evidence.`
	// capabilitySelectionRubric CapabilitySelectionEvaluator.rubric（逐字复制 evaluators.py）
	capabilitySelectionRubric = `Judge whether the capabilities selected in the trace are relevant and sufficient for the query, without relying on capability execution outside the supplied trace.`
	// compositionEffectivenessRubric CompositionEffectivenessEvaluator.rubric（逐字复制 evaluators.py）
	compositionEffectivenessRubric = `Judge whether the order, inputs, outputs, and hand-offs among the selected capabilities form an effective composition for the query.`
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewStructureConformanceEvaluator 构造结构合规评估器
func NewStructureConformanceEvaluator() *StructureConformanceEvaluator {
	return &StructureConformanceEvaluator{BaseEvaluator: BaseEvaluator{
		MetricIDValue: "structure_conformance",
		ScopeValue:    EvaluationScopeStatic,
	}}
}

// NewSuccessRateEvaluator 构造成功率评估器
func NewSuccessRateEvaluator() *SuccessRateEvaluator {
	return &SuccessRateEvaluator{TraceEvaluator: TraceEvaluator{BaseEvaluator: BaseEvaluator{
		MetricIDValue: "success_rate",
		ScopeValue:    EvaluationScopeTrace,
	}}}
}

// NewLatencyEvaluator 构造延迟观测评估器
func NewLatencyEvaluator() *LatencyEvaluator {
	return &LatencyEvaluator{TraceEvaluator: TraceEvaluator{BaseEvaluator: BaseEvaluator{
		MetricIDValue: "latency",
		ScopeValue:    EvaluationScopeTrace,
	}}}
}

// LatencyStatistics 返回原始延迟分布统计，不套用业务阈值（对齐 evaluators.py:376）。
func LatencyStatistics(values []float64) map[string]any {
	samples := make([]float64, 0, len(values))
	for _, value := range values {
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			samples = append(samples, value)
		}
	}
	if len(samples) == 0 {
		return map[string]any{}
	}
	total := 0.0
	for _, sample := range samples {
		total += sample
	}
	maxValue := samples[0]
	for _, sample := range samples[1:] {
		if sample > maxValue {
			maxValue = sample
		}
	}
	return map[string]any{
		"avg_ms":     total / float64(len(samples)),
		"p50_ms":     percentile(samples, 0.50),
		"p95_ms":     percentile(samples, 0.95),
		"max_ms":     maxValue,
		"count":      len(samples),
		"samples_ms": append([]float64{}, samples...),
	}
}

// Evaluate 检查归一化指纹字段（对齐 evaluators.py:150 StructureConformanceEvaluator.evaluate）。
func (e *StructureConformanceEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	fingerprint := ev.Fingerprint
	invalid := make([][2]string, 0)
	descriptor := fingerprint.CapabilityDescriptor
	if descriptor == nil {
		descriptor = &models.CapabilityDescriptor{}
	}
	// 字段 1-4：NonEmptyString 四字段
	capabilityID := descriptor.CapabilityID
	capabilityType := descriptor.CapabilityType
	name := descriptor.Name
	contentHash := descriptor.ContentHash
	for _, field := range []struct {
		name  string
		value string
	}{
		{"capability_id", capabilityID},
		{"capability_type", capabilityType},
		{"name", name},
		{"content_hash", contentHash},
	} {
		if strings.TrimSpace(field.value) == "" {
			invalid = append(invalid, [2]string{field.name, fmt.Sprintf("%s must be a non-empty string", field.name)})
		}
	}
	// 字段 5-7：序列三字段（Go 强类型切片恒为序列，保留判定语义）
	// 逐方向检查名称非空且唯一
	for _, direction := range []struct {
		name  string
		items []models.CapabilityIO
	}{
		{"inputs", descriptor.Inputs},
		{"outputs", descriptor.Outputs},
	} {
		names := make([]string, 0, len(direction.items))
		for _, item := range direction.items {
			names = append(names, item.Name)
		}
		hasEmpty := false
		for _, itemName := range names {
			if strings.TrimSpace(itemName) == "" {
				hasEmpty = true
				break
			}
		}
		if hasEmpty {
			invalid = append(invalid, [2]string{direction.name,
				fmt.Sprintf("%s entries must have non-empty names", direction.name)})
			continue
		}
		seen := map[string]bool{}
		duplicated := false
		for _, itemName := range names {
			if seen[itemName] {
				duplicated = true
				break
			}
			seen[itemName] = true
		}
		if duplicated {
			invalid = append(invalid, [2]string{direction.name,
				fmt.Sprintf("%s names must be unique", direction.name)})
		}
	}
	evidence := fingerprintEvidence(ev, "Normalized fingerprint structure was inspected.")
	if len(invalid) == 0 {
		score := 1.0
		return e.Result(ev, &score, models.MetricStatusPass,
			"The fingerprint conforms to the public structure contract.",
			map[string]any{"checked_fields": 7},
			[]models.EvidenceRef{*evidence}, nil, nil)
	}
	failures := make([]models.FailureReason, 0, len(invalid))
	suggestions := make([]models.ImprovementSuggestion, 0, len(invalid))
	invalidFields := make([]string, 0, len(invalid))
	for _, item := range invalid {
		fieldName, message := item[0], item[1]
		invalidFields = append(invalidFields, fieldName)
		failures = append(failures, models.FailureReason{
			Code:     fmt.Sprintf("invalid_%s", fieldName),
			Message:  message,
			Severity: models.FailureSeverityWarning,
			Evidence: []models.EvidenceRef{*evidence},
		})
		suggestions = append(suggestions, models.ImprovementSuggestion{
			Code:            fmt.Sprintf("fix_%s", fieldName),
			Message:         fmt.Sprintf("Normalize the fingerprint %s field before evaluation.", fieldName),
			Priority:        models.SuggestionPriorityHigh,
			RelatedFailures: []string{fmt.Sprintf("invalid_%s", fieldName)},
		})
	}
	score := 0.0
	return e.Result(ev, &score, models.MetricStatusFail,
		fmt.Sprintf("The fingerprint has %d structural issue(s).", len(invalid)),
		map[string]any{"invalid_fields": invalidFields},
		[]models.EvidenceRef{*evidence}, failures, suggestions)
}

// RequireCase 无轨迹用例时返回 not_applicable（对齐 evaluators.py:293）。
func (t *TraceEvaluator) RequireCase(ev *EvaluationContext) *models.MetricResult {
	if ev.Case != nil {
		return nil
	}
	return t.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
}

// Evaluate 汇报提供的执行用例是否成功（对齐 evaluators.py:313 SuccessRateEvaluator.evaluate）。
func (e *SuccessRateEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	directlyEvaluated := traceCase.CapabilityID == ev.CapabilityID() &&
		traceCase.CapabilityType == ev.CapabilityType()
	var success *bool
	if directlyEvaluated {
		success = traceCase.Success
	}
	if success == nil {
		return e.NotApplicable(ev, "The trace does not contain an execution outcome.",
			"missing_success_outcome")
	}
	evidence := traceEvidence(ev, "The caller-supplied execution outcome was evaluated.")
	if *success {
		score := 1.0
		return e.Result(ev, &score, models.MetricStatusPass, "The execution succeeded.",
			nil, []models.EvidenceRef{*evidence}, nil, nil)
	}
	score := 0.0
	return e.Result(ev, &score, models.MetricStatusFail, "The execution did not succeed.",
		nil, []models.EvidenceRef{*evidence},
		[]models.FailureReason{{
			Code:     "execution_unsuccessful",
			Message:  "The caller-supplied trace reports an unsuccessful execution.",
			Severity: models.FailureSeverityWarning,
			Evidence: []models.EvidenceRef{*evidence},
		}},
		[]models.ImprovementSuggestion{{
			Code:            "inspect_execution_failure",
			Message:         "Inspect the referenced trace and address its reported failure.",
			Priority:        models.SuggestionPriorityHigh,
			RelatedFailures: []string{"execution_unsuccessful"},
		}})
}

// Evaluate 观测延迟不打分（对齐 evaluators.py:397 LatencyEvaluator.evaluate）。
func (e *LatencyEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	directlyEvaluated := traceCase.CapabilityID == ev.CapabilityID() &&
		traceCase.CapabilityType == ev.CapabilityType()
	if !directlyEvaluated {
		return e.NotApplicable(ev,
			"The trace does not contain latency for the evaluated child capability.",
			"missing_latency_observation")
	}
	if traceCase.Latency == nil {
		return e.NotApplicable(ev, "The trace has no latency value.", "missing_latency_observation")
	}
	details := map[string]any{}
	if traceCase.Latency.TTFT != nil {
		details["ttft_ms"] = *traceCase.Latency.TTFT
	}
	if traceCase.Latency.E2E != nil {
		details["e2e_ms"] = *traceCase.Latency.E2E
	}
	if len(details) == 0 {
		return e.NotApplicable(ev, "The trace has no latency observations.",
			"missing_latency_observation")
	}
	evidence := traceEvidence(ev, "Caller-supplied latency observations were recorded.")
	return e.Result(ev, nil, models.MetricStatusObserved,
		"Latency was observed without applying a target or admission threshold.",
		details, []models.EvidenceRef{*evidence}, nil, nil)
}

// NewDescriptionQualityEvaluator 构造描述质量评估器
func NewDescriptionQualityEvaluator() *DescriptionQualityEvaluator {
	e := &DescriptionQualityEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "description_quality", ScopeValue: EvaluationScopeStatic,
			RequiresLLMValue: true},
		Rubric: descriptionQualityRubric,
	}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	return e
}

// ValidateContext 空描述确定性失败（对齐 evaluators.py:219）
func (e *DescriptionQualityEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	description := ""
	if ev.Fingerprint != nil && ev.Fingerprint.CapabilityDescriptor != nil {
		description = ev.Fingerprint.Description
	}
	if strings.TrimSpace(description) != "" {
		return nil
	}
	evidence := fingerprintEvidence(ev, "The normalized description field is empty.")
	score := 0.0
	return e.Result(ev, &score, models.MetricStatusFail, "The capability description is empty.",
		nil, []models.EvidenceRef{*evidence},
		[]models.FailureReason{{
			Code:     "missing_description",
			Message:  "The capability description is empty.",
			Severity: models.FailureSeverityWarning,
			Evidence: []models.EvidenceRef{*evidence},
		}},
		[]models.ImprovementSuggestion{{
			Code:            "add_capability_description",
			Message:         "Describe the capability purpose, intended use, and important limits.",
			Priority:        models.SuggestionPriorityHigh,
			RelatedFailures: []string{"missing_description"},
		}})
}

// NewClassificationConsistencyEvaluator 构造分类一致性评估器
func NewClassificationConsistencyEvaluator() *ClassificationConsistencyEvaluator {
	e := &ClassificationConsistencyEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "classification_consistency", ScopeValue: EvaluationScopeStatic,
			RequiresLLMValue: true},
		Rubric: classificationConsistencyRubric,
	}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	return e
}

// ValidateContext 分类与标签全空确定性失败（对齐 evaluators.py:258）
func (e *ClassificationConsistencyEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	classification := ""
	var tags []string
	if ev.Fingerprint != nil && ev.Fingerprint.CapabilityDescriptor != nil {
		classification = ev.Fingerprint.Classification
		tags = ev.Fingerprint.Tags
	}
	if strings.TrimSpace(classification) != "" || len(tags) > 0 {
		return nil
	}
	evidence := fingerprintEvidence(ev, "Classification and tag fields are both empty.")
	score := 0.0
	return e.Result(ev, &score, models.MetricStatusFail,
		"The fingerprint has neither a classification nor tags.",
		nil, []models.EvidenceRef{*evidence},
		[]models.FailureReason{{
			Code:     "missing_classification",
			Message:  "The fingerprint has neither a classification nor tags.",
			Severity: models.FailureSeverityWarning,
			Evidence: []models.EvidenceRef{*evidence},
		}},
		[]models.ImprovementSuggestion{{
			Code:            "add_classification",
			Message:         "Add a classification or tags derived from the capability semantics.",
			Priority:        models.SuggestionPriorityMedium,
			RelatedFailures: []string{"missing_classification"},
		}})
}

// RequireCase 无轨迹用例时返回 not_applicable（对齐 evaluators.py:293 语义）
func (t *LLMTraceEvaluator) RequireCase(ev *EvaluationContext) *models.MetricResult {
	if ev.Case != nil {
		return nil
	}
	return t.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
}

// NewAccuracyEvaluator 构造准确性评估器
func NewAccuracyEvaluator() *AccuracyEvaluator {
	e := &AccuracyEvaluator{LLMTraceEvaluator: LLMTraceEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "accuracy", ScopeValue: EvaluationScopeTrace,
			RequiresLLMValue: true},
		AllowsNullScore:     true,
		ResponseInstruction: accuracyResponseInstruction,
		Rubric:              accuracyRubric,
	}}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	e.LLMJudgeEvaluator.evaluationPayloadHook = e.EvaluationPayload
	return e
}

// ValidateContext 准确性前置判定（对齐 evaluators.py:509）
func (e *AccuracyEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	directlyEvaluated := traceCase.CapabilityID == ev.CapabilityID() &&
		traceCase.CapabilityType == ev.CapabilityType()
	outputsMatch := traceCase.Output != nil && traceCase.ExpectedOutput != nil &&
		deepEqualJSON(traceCase.Output, traceCase.ExpectedOutput)
	if directlyEvaluated && outputsMatch {
		evidence := traceEvidence(ev, "Output exactly matches the supplied expected output.")
		score := 1.0
		return e.Result(ev, &score, models.MetricStatusPass,
			"Output exactly matches the supplied expected output.",
			map[string]any{"evaluation_method": "exact_match"},
			[]models.EvidenceRef{*evidence}, nil, nil)
	}
	var hasInput, hasEvidence bool
	if directlyEvaluated {
		hasInput = strings.TrimSpace(traceCase.Query) != "" || models.MessageHasUserInput(traceCase.Message)
		hasEvidence = hasOutputEvidence(traceCase.Output) ||
			models.MessageHasAssistantOrToolEvidence(traceCase.Message)
	} else {
		hasInput = childHasInputContext(ev)
		for _, call := range ev.MatchingCalls() {
			if call.ToolMessageIndex >= 0 && hasOutputEvidence(call.Output) {
				hasEvidence = true
				break
			}
		}
	}
	if !hasInput || !hasEvidence {
		return e.NotApplicable(ev, "The trace has no usable message or output.", "missing_output")
	}
	return nil
}

// EvaluationPayload 准确性判分载荷（对齐 evaluators.py:546）
func (e *AccuracyEvaluator) EvaluationPayload(ev *EvaluationContext) map[string]any {
	payload := compactAccuracyPayload(outputEvaluationPayload(ev))
	referenceTime := ""
	referenceTimeSource := ""
	if ev.Case == nil || ev.Case.EventTime == nil {
		referenceTime = time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
		referenceTimeSource = "evaluation_time"
	} else {
		referenceTime = *ev.Case.EventTime
		referenceTimeSource = "event_time"
	}
	payload["reference_time"] = referenceTime
	payload["reference_time_source"] = referenceTimeSource
	return payload
}

// NewCompletenessEvaluator 构造完整性评估器
func NewCompletenessEvaluator() *CompletenessEvaluator {
	e := &CompletenessEvaluator{LLMTraceEvaluator: LLMTraceEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "completeness", ScopeValue: EvaluationScopeTrace,
			RequiresLLMValue: true},
		Rubric: completenessRubric,
	}}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	e.LLMJudgeEvaluator.evaluationPayloadHook = e.EvaluationPayload
	return e
}

// ValidateContext 完整性前置判定（对齐 evaluators.py:570）
func (e *CompletenessEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	directlyEvaluated := traceCase.CapabilityID == ev.CapabilityID() &&
		traceCase.CapabilityType == ev.CapabilityType()
	var hasInput, hasEvidence bool
	if directlyEvaluated {
		hasInput = strings.TrimSpace(traceCase.Query) != "" || models.MessageHasUserInput(traceCase.Message)
		hasEvidence = hasOutputEvidence(traceCase.Output) ||
			models.MessageHasAssistantOrToolEvidence(traceCase.Message)
	} else {
		hasInput = childHasInputContext(ev)
		for _, call := range ev.MatchingCalls() {
			if call.ToolMessageIndex >= 0 && hasOutputEvidence(call.Output) {
				hasEvidence = true
				break
			}
		}
	}
	if hasInput && hasEvidence {
		return nil
	}
	evidence := traceEvidence(ev, "The trace contains no usable message or output.")
	score := 0.0
	return e.Result(ev, &score, models.MetricStatusFail,
		"The trace contains no usable message or output.",
		nil, []models.EvidenceRef{*evidence},
		[]models.FailureReason{{
			Code:     "missing_output",
			Message:  "The trace contains no usable message or output.",
			Severity: models.FailureSeverityWarning,
			Evidence: []models.EvidenceRef{*evidence},
		}},
		[]models.ImprovementSuggestion{{
			Code:            "produce_complete_output",
			Message:         "Return an output that addresses the requested task.",
			Priority:        models.SuggestionPriorityHigh,
			RelatedFailures: []string{"missing_output"},
		}})
}

// EvaluationPayload 完整性判分载荷（对齐 evaluators.py:617）
func (e *CompletenessEvaluator) EvaluationPayload(ev *EvaluationContext) map[string]any {
	return outputEvaluationPayload(ev)
}

// NewCapabilitySelectionEvaluator 构造能力选择评估器
func NewCapabilitySelectionEvaluator() *CapabilitySelectionEvaluator {
	e := &CapabilitySelectionEvaluator{LLMTraceEvaluator: LLMTraceEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "capability_selection", ScopeValue: EvaluationScopeTrace,
			RequiresLLMValue: true},
		Rubric: capabilitySelectionRubric,
	}}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	return e
}

// ValidateContext 无工具调用即不适用（对齐 evaluators.py:630）
func (e *CapabilitySelectionEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	if len(models.ProjectMessageCalls(traceCase.Message)) == 0 {
		return e.NotApplicable(ev, "The trace contains no capability selections.",
			"missing_capability_calls")
	}
	return nil
}

// NewCompositionEffectivenessEvaluator 构造组合有效性评估器
func NewCompositionEffectivenessEvaluator() *CompositionEffectivenessEvaluator {
	e := &CompositionEffectivenessEvaluator{LLMTraceEvaluator: LLMTraceEvaluator{LLMJudgeEvaluator: LLMJudgeEvaluator{
		BaseEvaluator: BaseEvaluator{MetricIDValue: "composition_effectiveness", ScopeValue: EvaluationScopeTrace,
			RequiresLLMValue: true},
		Rubric: compositionEffectivenessRubric,
	}}}
	e.LLMJudgeEvaluator.validateContextHook = e.ValidateContext
	return e
}

// ValidateContext 需要至少两次能力调用（对齐 evaluators.py:655）
func (e *CompositionEffectivenessEvaluator) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	if missing := e.RequireCase(ev); missing != nil {
		return missing
	}
	traceCase := ev.Case
	if traceCase == nil {
		return e.NotApplicable(ev, "No evaluation trace case was supplied.", "missing_trace_case")
	}
	if len(models.ProjectMessageCalls(traceCase.Message)) < 2 {
		return e.NotApplicable(ev,
			"Composition evaluation requires at least two observed capability calls.",
			"insufficient_composition_calls")
	}
	return nil
}

// BuiltinEvaluators 按固定顺序返回 9 个内置评估器（对齐 evaluators.py:671 BUILTIN_EVALUATORS）。
func BuiltinEvaluators() []Evaluator {
	return []Evaluator{
		NewStructureConformanceEvaluator(),
		NewDescriptionQualityEvaluator(),
		NewClassificationConsistencyEvaluator(),
		NewSuccessRateEvaluator(),
		NewLatencyEvaluator(),
		NewAccuracyEvaluator(),
		NewCompletenessEvaluator(),
		NewCapabilitySelectionEvaluator(),
		NewCompositionEffectivenessEvaluator(),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// fingerprintEvidence 指纹证据引用（对齐 evaluators.py:32 _fingerprint_evidence）
func fingerprintEvidence(ev *EvaluationContext, description string) *models.EvidenceRef {
	return &models.EvidenceRef{
		EvidenceType: "capability_fingerprint",
		Reference:    fmt.Sprintf("capability:%s", ev.CapabilityID()),
		Description:  description,
	}
}

// traceEvidence 轨迹证据引用（对齐 evaluators.py:40 _trace_evidence）
func traceEvidence(ev *EvaluationContext, description string) *models.EvidenceRef {
	reference := fmt.Sprintf("capability:%s", ev.CapabilityID())
	if ev.Case != nil {
		reference = RedactedEvidenceReference("case", ev.Case.CaseID)
	}
	return &models.EvidenceRef{
		EvidenceType: "evaluation_case",
		Reference:    reference,
		Description:  description,
	}
}

// hasOutputEvidence 判断输出是否承载可用证据（对齐 evaluators.py:48 _has_output_evidence）
func hasOutputEvidence(value any) bool {
	if value == nil {
		return false
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	}
	reflectValue := reflect.ValueOf(value)
	switch reflectValue.Kind() {
	case reflect.Map, reflect.Slice, reflect.Array:
		return reflectValue.Len() > 0
	case reflect.String:
		return strings.TrimSpace(reflectValue.String()) != ""
	}
	return true
}

// childHasInputContext 间接评估子能力时的输入上下文判定（对齐 evaluators.py:58）
func childHasInputContext(ev *EvaluationContext) bool {
	traceCase := ev.Case
	if traceCase == nil {
		return false
	}
	if strings.TrimSpace(traceCase.Query) != "" {
		return true
	}
	for _, call := range ev.MatchingCalls() {
		end := call.AssistantMessageIndex
		if end < 0 {
			end = 0
		}
		if end > len(traceCase.Message) {
			end = len(traceCase.Message)
		}
		if models.MessageHasUserInput(traceCase.Message[:end]) {
			return true
		}
	}
	return false
}

// percentile 线性插值分位（对齐 evaluators.py:365 _percentile）
func percentile(values []float64, fraction float64) float64 {
	ordered := append([]float64{}, values...)
	sort.Float64s(ordered)
	if len(ordered) == 1 {
		return ordered[0]
	}
	position := float64(len(ordered)-1) * fraction
	lower := int(position)
	upper := lower + 1
	if upper > len(ordered)-1 {
		upper = len(ordered) - 1
	}
	weight := position - float64(lower)
	return ordered[lower] + (ordered[upper]-ordered[lower])*weight
}

// outputEvaluationPayload 仅保留匹配工具调用片段的间接子能力载荷
// （对齐 evaluators.py:67 _output_evaluation_payload，步骤逐条）。
func outputEvaluationPayload(ev *EvaluationContext) map[string]any {
	payload := ev.Payload()
	traceCase := ev.Case
	if traceCase == nil || (traceCase.CapabilityID == ev.CapabilityID() &&
		traceCase.CapabilityType == ev.CapabilityType()) {
		return payload
	}
	rawCase, ok := payload["case"].(map[string]any)
	if !ok {
		return payload
	}
	casePayload := make(map[string]any, len(rawCase))
	for key, value := range rawCase {
		casePayload[key] = value
	}
	casePayload["expected_output"] = nil
	casePayload["output"] = nil
	casePayload["success"] = nil
	matchingCalls := ev.MatchingCalls()
	matchingIDs := map[string]bool{}
	matchingAssistantIndexes := map[int]bool{}
	matchingToolIndexes := map[int]bool{}
	for _, call := range matchingCalls {
		matchingIDs[call.ToolCallID] = true
		matchingAssistantIndexes[call.AssistantMessageIndex] = true
		if call.ToolMessageIndex >= 0 {
			matchingToolIndexes[call.ToolMessageIndex] = true
		}
	}
	filteredMessage := []any{}
	rawMessage, isList := casePayload["message"].([]any)
	if isList {
		relevantUserIndexes := map[int]bool{}
		latestUserIndex := -1
		for index, item := range rawMessage {
			mapping, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := mapping["role"].(string); role == "user" {
				latestUserIndex = index
			} else if matchingAssistantIndexes[index] && latestUserIndex >= 0 {
				relevantUserIndexes[latestUserIndex] = true
			}
		}
		for index, item := range rawMessage {
			mapping, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mapping["role"].(string)
			if relevantUserIndexes[index] && role == "user" {
				filteredMessage = append(filteredMessage, mapping)
				continue
			}
			if matchingAssistantIndexes[index] && role == "assistant" {
				rawToolCalls, ok := mapping["tool_calls"].([]any)
				if !ok {
					continue
				}
				filteredToolCalls := []any{}
				for _, toolCall := range rawToolCalls {
					toolCallMapping, ok := toolCall.(map[string]any)
					if !ok {
						continue
					}
					id, _ := toolCallMapping["id"].(string)
					if matchingIDs[id] {
						filteredToolCalls = append(filteredToolCalls, toolCallMapping)
					}
				}
				if len(filteredToolCalls) > 0 {
					filteredMessage = append(filteredMessage, map[string]any{
						"role":       "assistant",
						"content":    nil,
						"tool_calls": filteredToolCalls,
					})
				}
				continue
			}
			if matchingToolIndexes[index] && role == "tool" {
				filteredMessage = append(filteredMessage, mapping)
			}
		}
	}
	casePayload["message"] = filteredMessage
	payload["case"] = casePayload
	return payload
}

// compactAccuracyPayload 仅准确性判分载荷裁剪空 case 字段（对齐 evaluators.py:129）
func compactAccuracyPayload(payload map[string]any) map[string]any {
	rawCase, ok := payload["case"].(map[string]any)
	if !ok {
		return payload
	}
	casePayload := make(map[string]any, len(rawCase))
	for key, value := range rawCase {
		if value != nil {
			casePayload[key] = value
		}
	}
	if query, exists := casePayload["query"]; exists {
		if s, ok := query.(string); ok && s == "" {
			delete(casePayload, "query")
		}
	}
	if message, exists := casePayload["message"]; exists {
		switch v := message.(type) {
		case []any:
			if len(v) == 0 {
				delete(casePayload, "message")
			}
		case []map[string]any:
			if len(v) == 0 {
				delete(casePayload, "message")
			}
		}
	}
	payload["case"] = casePayload
	return payload
}

// deepEqualJSON JSON 值深比较（对齐 Python == 对 JSON 结构相等）
func deepEqualJSON(left, right any) bool {
	return reflect.DeepEqual(left, right)
}
