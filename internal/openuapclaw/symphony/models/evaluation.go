package models

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ──────────────────────────── 枚举 ────────────────────────────

// EvidenceRef 指向可复现证据的引用，不内嵌敏感源数据。
// 对齐 evaluation.py:57；validation_alias 三选一（evidence_type|type|kind、reference|ref|uri）。
type EvidenceRef struct {
	// EvidenceType 证据类型（NonEmptyString；别名 type/kind）
	EvidenceType string `json:"evidence_type"`
	// Reference 引用（NonEmptyString；别名 ref/uri）
	Reference string `json:"reference"`
	// Description 描述（公共文本脱敏字段）
	Description string `json:"description,omitempty"`
	// Metadata 扩展元数据
	Metadata map[string]any `json:"metadata,omitempty"`
}

// FailureReason 质量或执行失败的结构化解释。对齐 evaluation.py:70。
type FailureReason struct {
	// Code 失败码（NonEmptyString）
	Code string `json:"code"`
	// Message 失败消息（NonEmptyString）
	Message string `json:"message"`
	// Severity 严重级（默认 error）
	Severity FailureSeverity `json:"severity,omitempty"`
	// Evidence 关联证据列表
	Evidence []EvidenceRef `json:"evidence,omitempty"`
	// Details 扩展明细
	Details map[string]any `json:"details,omitempty"`
}

// ImprovementSuggestion 关联一个或多个失败码的可执行改进建议。对齐 evaluation.py:80。
type ImprovementSuggestion struct {
	// Code 建议码（NonEmptyString）
	Code string `json:"code"`
	// Message 建议消息（NonEmptyString）
	Message string `json:"message"`
	// Priority 优先级（默认 medium）
	Priority SuggestionPriority `json:"priority,omitempty"`
	// RelatedFailures 关联失败码列表（NonEmptyString）
	RelatedFailures []string `json:"related_failures,omitempty"`
	// Metadata 扩展元数据
	Metadata map[string]any `json:"metadata,omitempty"`
}

// CapabilityCall 评估 trace 中观察到的一次能力调用。对齐 evaluation.py:90。
type CapabilityCall struct {
	// CallID 调用标识（默认 uuid4 hex）
	CallID string `json:"call_id"`
	// CapabilityID 能力标识（NonEmptyString）
	CapabilityID string `json:"capability_id"`
	// CapabilityType 能力类型（NonEmptyString）
	CapabilityType string `json:"capability_type"`
	// Inputs 调用输入（JsonValue→any）
	Inputs any `json:"inputs,omitempty"`
	// Output 调用输出（JsonValue→any）
	Output any `json:"output,omitempty"`
	// Success 是否成功（None→nil）
	Success *bool `json:"success,omitempty"`
	// Error 错误消息（None→nil；公共文本脱敏字段）
	Error *string `json:"error,omitempty"`
	// StartedAt 开始时间（None→nil；可为 naive 或 aware）
	StartedAt *string `json:"started_at,omitempty"`
	// EndedAt 结束时间（None→nil）
	EndedAt *string `json:"ended_at,omitempty"`
	// LatencyMs 时延毫秒（ge=0）
	LatencyMs *float64 `json:"latency_ms,omitempty"`
	// Failures 关联失败列表
	Failures []FailureReason `json:"failures,omitempty"`
	// Metadata 扩展元数据
	Metadata map[string]any `json:"metadata,omitempty"`
}

// Latency 观测到的响应时延毫秒。对齐 evaluation.py:118。
type Latency struct {
	// TTFT 首 token 时延（ge=0）
	TTFT *float64 `json:"ttft,omitempty"`
	// E2E 端到端时延（ge=0）
	E2E *float64 `json:"e2e,omitempty"`
}

// EvaluationCase 调用方提供的单能力静态或运行时证据。对齐 evaluation.py:125。
type EvaluationCase struct {
	// CaseID 用例标识（默认 uuid4 hex）
	CaseID string `json:"case_id"`
	// CapabilityID 能力标识（NonEmptyString）
	CapabilityID string `json:"capability_id"`
	// CapabilityType 能力类型（NonEmptyString）
	CapabilityType string `json:"capability_type"`
	// Query 查询文本
	Query string `json:"query,omitempty"`
	// Inputs 输入（JsonValue→any）
	Inputs any `json:"inputs,omitempty"`
	// ExpectedOutput 期望输出
	ExpectedOutput any `json:"expected_output,omitempty"`
	// Message OpenAI 消息元组（逐条校验，见 validateMessage）
	Message []map[string]any `json:"message,omitempty"`
	// Output 实际输出
	Output any `json:"output,omitempty"`
	// Success 是否成功
	Success *bool `json:"success,omitempty"`
	// Latency 时延
	Latency *Latency `json:"latency,omitempty"`
	// EventTime 事件时间（None→nil）
	EventTime *string `json:"event_time,omitempty"`
}

// MetricResult 单个可独立解读的质量指标结果。对齐 evaluation.py:223。
type MetricResult struct {
	// MetricID 指标标识（NonEmptyString；别名 metric）
	MetricID string `json:"metric_id"`
	// CapabilityID 能力标识（NonEmptyString）
	CapabilityID string `json:"capability_id"`
	// CapabilityType 能力类型（NonEmptyString）
	CapabilityType string `json:"capability_type"`
	// Score 分数（ge=0 le=1，None→nil）
	Score *float64 `json:"score,omitempty"`
	// Status 状态（默认 not_applicable）
	Status MetricStatus `json:"status,omitempty"`
	// Reason 原因（公共文本脱敏字段）
	Reason string `json:"reason,omitempty"`
	// Details 扩展明细
	Details map[string]any `json:"details,omitempty"`
	// Evidence 证据列表
	Evidence []EvidenceRef `json:"evidence,omitempty"`
	// Failures 失败列表
	Failures []FailureReason `json:"failures,omitempty"`
	// Suggestions 建议列表
	Suggestions []ImprovementSuggestion `json:"suggestions,omitempty"`
	// EvaluatedAt 评估时间（默认 now UTC）
	EvaluatedAt string `json:"evaluated_at,omitempty"`
}

// Metric 兼容访问器（对齐 evaluation.py:246 metric property）
func (r MetricResult) Metric() string { return r.MetricID }

// QualityResult 单能力单证据窗口的聚合质量结果。对齐 evaluation.py:256。
type QualityResult struct {
	// CapabilityID 能力标识（NonEmptyString）
	CapabilityID string `json:"capability_id"`
	// CapabilityType 能力类型（NonEmptyString）
	CapabilityType string `json:"capability_type"`
	// Score 分数（ge=0 le=1，None→nil）
	Score *float64 `json:"score,omitempty"`
	// Metrics 指标结果列表
	Metrics []MetricResult `json:"metrics,omitempty"`
	// Confidence 置信度（默认 none）
	Confidence QualityConfidence `json:"confidence,omitempty"`
	// SampleCount 样本数（ge=0）
	SampleCount int `json:"sample_count,omitempty"`
	// EvaluatedAt 评估时间（默认 now UTC）
	EvaluatedAt string `json:"evaluated_at,omitempty"`
	// Details 扩展明细
	Details map[string]any `json:"details,omitempty"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// MetricStatus 指标评估结果状态（对齐 evaluation.py:22）
type MetricStatus string

// QualityConfidence 聚合质量结果的置信度（对齐 evaluation.py:32）
type QualityConfidence string

// FailureSeverity 评估失败的操作影响级（对齐 evaluation.py:41）
type FailureSeverity string

// SuggestionPriority 改进建议的相对优先级（对齐 evaluation.py:49）
type SuggestionPriority string

// ──────────────────────────── 常量 ────────────────────────────
// MetricStatus 成员全集（完整映射，不得裁剪）
const (
	MetricStatusPass          MetricStatus = "pass"
	MetricStatusFail          MetricStatus = "fail"
	MetricStatusNotApplicable MetricStatus = "not_applicable"
	MetricStatusError         MetricStatus = "error"
	MetricStatusObserved      MetricStatus = "observed"
)

// IsValid 校验成员合法性
func (s MetricStatus) IsValid() bool {
	switch s {
	case MetricStatusPass, MetricStatusFail, MetricStatusNotApplicable, MetricStatusError, MetricStatusObserved:
		return true
	}
	return false
}

// QualityConfidence 成员全集
const (
	QualityConfidenceNone   QualityConfidence = "none"
	QualityConfidenceLow    QualityConfidence = "low"
	QualityConfidenceNormal QualityConfidence = "normal"
	QualityConfidenceHigh   QualityConfidence = "high"
)

// IsValid 校验成员合法性
func (c QualityConfidence) IsValid() bool {
	switch c {
	case QualityConfidenceNone, QualityConfidenceLow, QualityConfidenceNormal, QualityConfidenceHigh:
		return true
	}
	return false
}

// FailureSeverity 成员全集
const (
	FailureSeverityInfo    FailureSeverity = "info"
	FailureSeverityWarning FailureSeverity = "warning"
	FailureSeverityError   FailureSeverity = "error"
)

// IsValid 校验成员合法性
func (s FailureSeverity) IsValid() bool {
	switch s {
	case FailureSeverityInfo, FailureSeverityWarning, FailureSeverityError:
		return true
	}
	return false
}

// SuggestionPriority 成员全集
const (
	SuggestionPriorityLow    SuggestionPriority = "low"
	SuggestionPriorityMedium SuggestionPriority = "medium"
	SuggestionPriorityHigh   SuggestionPriority = "high"
)

// IsValid 校验成员合法性
func (p SuggestionPriority) IsValid() bool {
	switch p {
	case SuggestionPriorityLow, SuggestionPriorityMedium, SuggestionPriorityHigh:
		return true
	}
	return false
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewEvidenceRef 构造入口（对齐 pydantic 默认 + 公共字段脱敏）
func NewEvidenceRef(evidenceType, reference, description string, metadata map[string]any) (*EvidenceRef, error) {
	e := &EvidenceRef{EvidenceType: evidenceType, Reference: reference, Description: description, Metadata: metadata}
	return e, e.validate()
}

// NewFailureReason 构造入口（severity 默认 error）
func NewFailureReason(code, message string, severity FailureSeverity, evidence []EvidenceRef, details map[string]any) (*FailureReason, error) {
	f := &FailureReason{Code: code, Message: message, Severity: severity, Evidence: evidence, Details: details}
	return f, f.validate()
}

// NewImprovementSuggestion 构造入口（priority 默认 medium）
func NewImprovementSuggestion(code, message string, priority SuggestionPriority, relatedFailures []string, metadata map[string]any) (*ImprovementSuggestion, error) {
	s := &ImprovementSuggestion{Code: code, Message: message, Priority: priority, RelatedFailures: relatedFailures, Metadata: metadata}
	return s, s.validate()
}

// NewCapabilityCall 构造入口（call_id 默认 uuid4 hex + timing 校验）
func NewCapabilityCall(callID, capabilityID, capabilityType string, inputs, output any, success *bool, err *string,
	startedAt, endedAt *string, latencyMs *float64, failures []FailureReason, metadata map[string]any) (*CapabilityCall, error) {
	c := &CapabilityCall{CallID: callID, CapabilityID: capabilityID, CapabilityType: capabilityType, Inputs: inputs,
		Output: output, Success: success, Error: err, StartedAt: startedAt, EndedAt: endedAt,
		LatencyMs: latencyMs, Failures: failures, Metadata: metadata}
	return c, c.validate()
}

// NewLatency 构造入口（ge=0 校验）
func NewLatency(ttft, e2e *float64) (*Latency, error) {
	l := &Latency{TTFT: ttft, E2E: e2e}
	return l, l.validate()
}

// NewEvaluationCase 构造入口（case_id 默认 uuid4 hex + legacy 字段拒绝 + message 校验）
func NewEvaluationCase(caseID, capabilityID, capabilityType, query string, inputs, expectedOutput any,
	message []map[string]any, output any, success *bool, latency *Latency, eventTime *string) (*EvaluationCase, error) {
	c := &EvaluationCase{CaseID: caseID, CapabilityID: capabilityID, CapabilityType: capabilityType, Query: query,
		Inputs: inputs, ExpectedOutput: expectedOutput, Message: message, Output: output,
		Success: success, Latency: latency, EventTime: eventTime}
	return c, c.validate()
}

// NewMetricResult 构造入口（scoreless 状态校验 + evaluated_at 默认 now UTC）
func NewMetricResult(metricID, capabilityID, capabilityType string, score *float64, status MetricStatus,
	reason string, details map[string]any, evidence []EvidenceRef, failures []FailureReason, suggestions []ImprovementSuggestion, evaluatedAt string) (*MetricResult, error) {
	r := &MetricResult{MetricID: metricID, CapabilityID: capabilityID, CapabilityType: capabilityType, Score: score,
		Status: status, Reason: reason, Details: details, Evidence: evidence, Failures: failures,
		Suggestions: suggestions, EvaluatedAt: evaluatedAt}
	return r, r.validate()
}

// NewQualityResult 构造入口（metric identity 校验 + evaluated_at 默认 now UTC）
func NewQualityResult(capabilityID, capabilityType string, score *float64, metrics []MetricResult,
	confidence QualityConfidence, sampleCount int, evaluatedAt string, details map[string]any) (*QualityResult, error) {
	q := &QualityResult{CapabilityID: capabilityID, CapabilityType: capabilityType, Score: score, Metrics: metrics,
		Confidence: confidence, SampleCount: sampleCount, EvaluatedAt: evaluatedAt, Details: details}
	return q, q.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore + 别名解析 + 同一 validate
func (e *EvidenceRef) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// 别名三选一：evidence_type|type|kind
	if err := unmarshalAlias(raw, []string{"evidence_type", "type", "kind"}, &e.EvidenceType); err != nil {
		return err
	}
	// 别名三选一：reference|ref|uri
	if err := unmarshalAlias(raw, []string{"reference", "ref", "uri"}, &e.Reference); err != nil {
		return err
	}
	if v, ok := raw["description"]; ok {
		if err := json.Unmarshal(v, &e.Description); err != nil {
			return err
		}
	}
	if v, ok := raw["metadata"]; ok {
		if err := json.Unmarshal(v, &e.Metadata); err != nil {
			return err
		}
	}
	return e.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (f *FailureReason) UnmarshalJSON(data []byte) error {
	type alias FailureReason
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*f = FailureReason(a)
	return f.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (s *ImprovementSuggestion) UnmarshalJSON(data []byte) error {
	type alias ImprovementSuggestion
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*s = ImprovementSuggestion(a)
	return s.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (c *CapabilityCall) UnmarshalJSON(data []byte) error {
	type alias CapabilityCall
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*c = CapabilityCall(a)
	return c.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (l *Latency) UnmarshalJSON(data []byte) error {
	type alias Latency
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*l = Latency(a)
	return l.validate()
}

// UnmarshalJSON 反序列化入口（legacy 字段拒绝 + message 校验）
func (c *EvaluationCase) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// 对齐 _reject_legacy_trace_fields：actual_output/calls/metadata 出现即拒绝
	legacy := []string{}
	for _, field := range []string{"actual_output", "calls", "metadata"} {
		if _, ok := raw[field]; ok {
			legacy = append(legacy, field)
		}
	}
	if len(legacy) > 0 {
		return fmt.Errorf("legacy EvaluationCase fields are not supported: %s", strings.Join(legacy, ", "))
	}
	type alias EvaluationCase
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*c = EvaluationCase(a)
	return c.validate()
}

// UnmarshalJSON 反序列化入口（别名 metric → metric_id）
func (r *MetricResult) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// 别名二选一：metric_id|metric（metric_id 优先）
	if _, ok := raw["metric_id"]; ok {
		if err := json.Unmarshal(raw["metric_id"], &r.MetricID); err != nil {
			return err
		}
	} else if _, ok := raw["metric"]; ok {
		if err := json.Unmarshal(raw["metric"], &r.MetricID); err != nil {
			return err
		}
	}
	var rest struct {
		CapabilityID   *string                 `json:"capability_id"`
		CapabilityType *string                 `json:"capability_type"`
		Score          *float64                `json:"score"`
		Status         *MetricStatus           `json:"status"`
		Reason         *string                 `json:"reason"`
		Details        map[string]any          `json:"details"`
		Evidence       []EvidenceRef           `json:"evidence"`
		Failures       []FailureReason         `json:"failures"`
		Suggestions    []ImprovementSuggestion `json:"suggestions"`
		EvaluatedAt    *string                 `json:"evaluated_at"`
	}
	if err := json.Unmarshal(data, &rest); err != nil {
		return err
	}
	if rest.CapabilityID != nil {
		r.CapabilityID = *rest.CapabilityID
	}
	if rest.CapabilityType != nil {
		r.CapabilityType = *rest.CapabilityType
	}
	r.Score = rest.Score
	if rest.Status != nil {
		r.Status = *rest.Status
	}
	if rest.Reason != nil {
		r.Reason = *rest.Reason
	}
	r.Details = rest.Details
	r.Evidence = rest.Evidence
	r.Failures = rest.Failures
	r.Suggestions = rest.Suggestions
	r.EvaluatedAt = derefString(rest.EvaluatedAt)
	return r.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (q *QualityResult) UnmarshalJSON(data []byte) error {
	type alias QualityResult
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*q = QualityResult(a)
	return q.validate()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validate EvidenceRef 校验：NonEmptyString + description 脱敏 + metadata 脱敏
func (e *EvidenceRef) validate() error {
	var err error
	if e.EvidenceType, err = ValidateNonEmptyString("evidence_type", e.EvidenceType); err != nil {
		return err
	}
	if e.Reference, err = ValidateNonEmptyString("reference", e.Reference); err != nil {
		return err
	}
	e.Description = ValidatePublicText("description", e.Description).(string)
	e.Metadata = asMap(ValidatePublicExtension("metadata", e.Metadata))
	return nil
}

// validate FailureReason 校验：NonEmptyString + severity 默认 error + details 脱敏
func (f *FailureReason) validate() error {
	var err error
	if f.Code, err = ValidateNonEmptyString("code", f.Code); err != nil {
		return err
	}
	if f.Message, err = ValidateNonEmptyString("message", f.Message); err != nil {
		return err
	}
	if f.Severity == "" {
		f.Severity = FailureSeverityError
	}
	if !f.Severity.IsValid() {
		return fmt.Errorf("severity: 非法枚举值 %q", f.Severity)
	}
	for i := range f.Evidence {
		if err := f.Evidence[i].validate(); err != nil {
			return fmt.Errorf("evidence[%d]: %w", i, err)
		}
	}
	f.Details = asMap(ValidatePublicExtension("details", f.Details))
	return nil
}

// validate ImprovementSuggestion 校验：NonEmptyString + priority 默认 medium + metadata 脱敏
func (s *ImprovementSuggestion) validate() error {
	var err error
	if s.Code, err = ValidateNonEmptyString("code", s.Code); err != nil {
		return err
	}
	if s.Message, err = ValidateNonEmptyString("message", s.Message); err != nil {
		return err
	}
	if s.Priority == "" {
		s.Priority = SuggestionPriorityMedium
	}
	if !s.Priority.IsValid() {
		return fmt.Errorf("priority: 非法枚举值 %q", s.Priority)
	}
	for i, code := range s.RelatedFailures {
		if s.RelatedFailures[i], err = ValidateNonEmptyString(fmt.Sprintf("related_failures[%d]", i), code); err != nil {
			return err
		}
	}
	s.Metadata = asMap(ValidatePublicExtension("metadata", s.Metadata))
	return nil
}

// validate CapabilityCall 校验：NonEmptyString + call_id 默认 uuid4 + error 脱敏 + timing 校验
func (c *CapabilityCall) validate() error {
	var err error
	if c.CallID == "" {
		c.CallID = uuid4Hex()
	}
	if c.CapabilityID, err = ValidateNonEmptyString("capability_id", c.CapabilityID); err != nil {
		return err
	}
	if c.CapabilityType, err = ValidateNonEmptyString("capability_type", c.CapabilityType); err != nil {
		return err
	}
	if c.Error != nil {
		redacted := RedactSensitiveText(*c.Error)
		c.Error = &redacted
	}
	// timing 校验（对齐 _validate_timing）：时区感知一致 + ended 不早于 started
	if c.StartedAt != nil && c.EndedAt != nil {
		startedAware, errStart := isAwareDatetime(*c.StartedAt)
		if errStart != nil {
			return fmt.Errorf("started_at: %w", errStart)
		}
		endedAware, errEnd := isAwareDatetime(*c.EndedAt)
		if errEnd != nil {
			return fmt.Errorf("ended_at: %w", errEnd)
		}
		if startedAware != endedAware {
			return fmt.Errorf("started_at and ended_at timezone awareness must match")
		}
		started, _ := parseDatetime(*c.StartedAt)
		ended, _ := parseDatetime(*c.EndedAt)
		if ended.Before(started) {
			return fmt.Errorf("ended_at must not be earlier than started_at")
		}
	}
	if c.LatencyMs != nil && *c.LatencyMs < 0 {
		return fmt.Errorf("latency_ms: 必须大于等于 0（ge=0）")
	}
	for i := range c.Failures {
		if err := c.Failures[i].validate(); err != nil {
			return fmt.Errorf("failures[%d]: %w", i, err)
		}
	}
	c.Metadata = asMap(ValidatePublicExtension("metadata", c.Metadata))
	return nil
}

// validate Latency 校验：ge=0
func (l *Latency) validate() error {
	if l.TTFT != nil && *l.TTFT < 0 {
		return fmt.Errorf("ttft: 必须大于等于 0（ge=0）")
	}
	if l.E2E != nil && *l.E2E < 0 {
		return fmt.Errorf("e2e: 必须大于等于 0（ge=0）")
	}
	return nil
}

// validate EvaluationCase 校验：NonEmptyString + case_id 默认 + message 逐条校验
func (c *EvaluationCase) validate() error {
	var err error
	if c.CaseID == "" {
		c.CaseID = uuid4Hex()
	}
	if c.CapabilityID, err = ValidateNonEmptyString("capability_id", c.CapabilityID); err != nil {
		return err
	}
	if c.CapabilityType, err = ValidateNonEmptyString("capability_type", c.CapabilityType); err != nil {
		return err
	}
	if err := validateMessage(c.Message); err != nil {
		return err
	}
	if c.Latency != nil {
		if err := c.Latency.validate(); err != nil {
			return err
		}
	}
	return nil
}

// validate MetricResult 校验：NonEmptyString + score 范围 + scoreless 状态 + evaluated_at 默认
func (r *MetricResult) validate() error {
	var err error
	if r.MetricID, err = ValidateNonEmptyString("metric_id", r.MetricID); err != nil {
		return err
	}
	if r.CapabilityID, err = ValidateNonEmptyString("capability_id", r.CapabilityID); err != nil {
		return err
	}
	if r.CapabilityType, err = ValidateNonEmptyString("capability_type", r.CapabilityType); err != nil {
		return err
	}
	if r.Score != nil && (*r.Score < 0 || *r.Score > 1) {
		return fmt.Errorf("score: 必须在 [0,1] 区间，得 %v", *r.Score)
	}
	if r.Status == "" {
		r.Status = MetricStatusNotApplicable
	}
	if !r.Status.IsValid() {
		return fmt.Errorf("status: 非法枚举值 %q", r.Status)
	}
	// 对齐 _validate_score_state：三状态不得携带 score
	switch r.Status {
	case MetricStatusNotApplicable, MetricStatusError, MetricStatusObserved:
		if r.Score != nil {
			return fmt.Errorf("not_applicable, error, and observed metric results must not include a score")
		}
	}
	r.Reason = ValidatePublicText("reason", r.Reason).(string)
	for i := range r.Evidence {
		if err := r.Evidence[i].validate(); err != nil {
			return fmt.Errorf("evidence[%d]: %w", i, err)
		}
	}
	for i := range r.Failures {
		if err := r.Failures[i].validate(); err != nil {
			return fmt.Errorf("failures[%d]: %w", i, err)
		}
	}
	for i := range r.Suggestions {
		if err := r.Suggestions[i].validate(); err != nil {
			return fmt.Errorf("suggestions[%d]: %w", i, err)
		}
	}
	if r.EvaluatedAt == "" {
		r.EvaluatedAt = nowUTCString()
	}
	r.Details = asMap(ValidatePublicExtension("details", r.Details))
	return nil
}

// validate QualityResult 校验：NonEmptyString + score 范围 + metric identity 一致性
func (q *QualityResult) validate() error {
	var err error
	if q.CapabilityID, err = ValidateNonEmptyString("capability_id", q.CapabilityID); err != nil {
		return err
	}
	if q.CapabilityType, err = ValidateNonEmptyString("capability_type", q.CapabilityType); err != nil {
		return err
	}
	if q.Score != nil && (*q.Score < 0 || *q.Score > 1) {
		return fmt.Errorf("score: 必须在 [0,1] 区间，得 %v", *q.Score)
	}
	if q.Confidence == "" {
		q.Confidence = QualityConfidenceNone
	}
	if !q.Confidence.IsValid() {
		return fmt.Errorf("confidence: 非法枚举值 %q", q.Confidence)
	}
	if q.SampleCount < 0 {
		return fmt.Errorf("sample_count: 必须大于等于 0（ge=0）")
	}
	// 对齐 _validate_metric_identity：指标身份必须与聚合结果一致
	mismatched := []string{}
	for i := range q.Metrics {
		if err := q.Metrics[i].validate(); err != nil {
			return fmt.Errorf("metrics[%d]: %w", i, err)
		}
		if q.Metrics[i].CapabilityID != q.CapabilityID || q.Metrics[i].CapabilityType != q.CapabilityType {
			mismatched = append(mismatched, q.Metrics[i].MetricID)
		}
	}
	if len(mismatched) > 0 {
		return fmt.Errorf("metric identity does not match quality result: %s", strings.Join(mismatched, ", "))
	}
	if q.EvaluatedAt == "" {
		q.EvaluatedAt = nowUTCString()
	}
	q.Details = asMap(ValidatePublicExtension("details", q.Details))
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// validateMessage OpenAI 消息元组逐条校验。
// 对齐 evaluation.py:152 _validate_openai_message：合法角色集 / content 形态 /
// assistant content-or-tool_calls / tool_call 结构与去重 / tool 应答引用前序。
func validateMessage(value []map[string]any) error {
	validRoles := map[string]bool{"system": true, "developer": true, "user": true, "assistant": true, "tool": true}
	knownToolCallIDs := map[string]bool{}
	resolvedToolCallIDs := map[string]bool{}
	for index, item := range value {
		role, _ := item["role"].(string)
		if role == "" || !validRoles[role] {
			return fmt.Errorf("message[%d].role must be a standard OpenAI role", index)
		}
		content := item["content"]
		switch role {
		case "system", "developer", "user":
			if !isOpenAIContent(content) {
				return fmt.Errorf("message[%d].content for role %s must be a string or a non-empty list of content-part objects", index, role)
			}
		case "assistant":
			if content != nil && !isOpenAIContent(content) {
				return fmt.Errorf("message[%d].content for role assistant must be null, a string, or a non-empty list of content-part objects", index)
			}
			rawToolCalls := item["tool_calls"]
			hasContent := content != nil
			if rawToolCalls == nil {
				if !hasContent {
					return fmt.Errorf("message[%d] assistant must include content or tool_calls", index)
				}
				continue
			}
			toolCalls, ok := rawToolCalls.([]any)
			if !ok {
				return fmt.Errorf("message[%d].tool_calls must be a list", index)
			}
			if len(toolCalls) == 0 {
				if !hasContent {
					return fmt.Errorf("message[%d] assistant must include content or tool_calls", index)
				}
				continue
			}
			for callIndex, rawCall := range toolCalls {
				path := fmt.Sprintf("message[%d].tool_calls[%d]", index, callIndex)
				call, ok := rawCall.(map[string]any)
				if !ok {
					return fmt.Errorf("%s must be an object", path)
				}
				toolCallID, _ := call["id"].(string)
				if strings.TrimSpace(toolCallID) == "" {
					return fmt.Errorf("%s.id must be a non-empty string", path)
				}
				if knownToolCallIDs[toolCallID] {
					return fmt.Errorf("duplicate tool call id: %s", toolCallID)
				}
				if call["type"] != "function" {
					return fmt.Errorf("%s.type must be 'function'", path)
				}
				function, ok := call["function"].(map[string]any)
				if !ok {
					return fmt.Errorf("%s.function must be an object", path)
				}
				name, _ := function["name"].(string)
				if strings.TrimSpace(name) == "" {
					return fmt.Errorf("%s.function.name must be a non-empty string", path)
				}
				if _, ok := function["arguments"].(string); !ok {
					return fmt.Errorf("%s.function.arguments must be a string", path)
				}
				knownToolCallIDs[toolCallID] = true
			}
			continue
		case "tool":
			// tool 角色：content 形态校验 + tool_call_id 引用校验
			if !isOpenAIContent(content) {
				return fmt.Errorf("message[%d].content for role %s must be a string or a non-empty list of content-part objects", index, role)
			}
			toolCallID, _ := item["tool_call_id"].(string)
			if strings.TrimSpace(toolCallID) == "" {
				return fmt.Errorf("message[%d].tool_call_id must be a non-empty string", index)
			}
			if !knownToolCallIDs[toolCallID] {
				return fmt.Errorf("message[%d].tool_call_id must reference a preceding assistant tool call", index)
			}
			if resolvedToolCallIDs[toolCallID] {
				return fmt.Errorf("duplicate tool response for tool call id: %s", toolCallID)
			}
			resolvedToolCallIDs[toolCallID] = true
		}
	}
	return nil
}

// isOpenAIContent 判断 OpenAI content 形态（对齐 _is_openai_content）：
// 字符串或非空的、全为对象的内容分片列表。
func isOpenAIContent(value any) bool {
	if _, ok := value.(string); ok {
		return true
	}
	parts, ok := value.([]any)
	if !ok || len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if _, ok := part.(map[string]any); !ok {
			return false
		}
	}
	return true
}

// unmarshalAlias 从别名列表取首个存在键并解码到 target
func unmarshalAlias(raw map[string]json.RawMessage, aliases []string, target any) error {
	for _, alias := range aliases {
		if v, ok := raw[alias]; ok {
			return json.Unmarshal(v, target)
		}
	}
	return nil
}

// derefString nil 安全解引用
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// uuid4Hex 生成 uuid4 形态的 32 位 hex（对齐 uuid4().hex）
func uuid4Hex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	// 对齐 uuid4 版本位与变体位
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

// nowUTCString 当前 UTC 时间 ISO 字符串（对齐 datetime.now(UTC)）
func nowUTCString() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// isAwareDatetime 判断 ISO 时间字符串是否带时区偏移（aware）
func isAwareDatetime(value string) (bool, error) {
	if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return true, nil
	}
	if _, err := time.Parse("2006-01-02T15:04:05.999999999", value); err == nil {
		return false, nil
	}
	return false, fmt.Errorf("无法解析 ISO 时间: %q", value)
}

// parseDatetime 解析 ISO 时间字符串（aware/naive 两形态）
func parseDatetime(value string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02T15:04:05.999999999", value)
}
