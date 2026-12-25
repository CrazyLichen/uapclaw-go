package evaluation

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"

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
