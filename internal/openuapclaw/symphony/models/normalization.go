package models

import (
	"encoding/json"
	"fmt"
)

// ──────────────────────────── 结构体 ────────────────────────────

// NormalizationDecision 一条确定性的字段级归一化决策。
// 对齐 normalization.py:10；raw_value/token 各有前置脱敏校验器。
type NormalizationDecision struct {
	// Direction 归一化方向（NonEmptyString）
	Direction string `json:"direction"`
	// Index 字段在输入中的序号（ge=0，None→nil）
	Index *int `json:"index,omitempty"`
	// Field 字段名（NonEmptyString）
	Field string `json:"field"`
	// RawValue 原始值（前置脱敏：redact_sensitive_text）
	RawValue string `json:"raw_value,omitempty"`
	// Token 归一化前 token（名字敏感时替换 <redacted>）
	Token string `json:"token,omitempty"`
	// NormalizedValue 归一化结果
	NormalizedValue string `json:"normalized_value,omitempty"`
	// Method 归一化方法（NonEmptyString）
	Method string `json:"method"`
	// Vocabulary 词汇表（NonEmptyString）
	Vocabulary string `json:"vocabulary"`
	// VocabularyVersion 词汇表版本（NonEmptyString）
	VocabularyVersion string `json:"vocabulary_version"`
	// Details 扩展明细（公共扩展脱敏字段）
	Details map[string]any `json:"details,omitempty"`
}

// NormalizationIssue 一条归一化过程中观察到的非致命清理或回退。
// 对齐 normalization.py:44。
type NormalizationIssue struct {
	// Code 问题码（NonEmptyString）
	Code string `json:"code"`
	// Message 问题消息（NonEmptyString）
	Message string `json:"message"`
	// Direction 归一化方向
	Direction string `json:"direction,omitempty"`
	// Index 字段序号（ge=0，None→nil）
	Index *int `json:"index,omitempty"`
	// Details 扩展明细（公共扩展脱敏字段）
	Details map[string]any `json:"details,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewNormalizationDecision 构造入口（对齐 pydantic 声明式默认 + 前置校验器）
func NewNormalizationDecision(direction string, index *int, field, rawValue, token, normalizedValue, method, vocabulary, vocabularyVersion string, details map[string]any) (*NormalizationDecision, error) {
	d := &NormalizationDecision{
		Direction:         direction,
		Index:             index,
		Field:             field,
		RawValue:          rawValue,
		Token:             token,
		NormalizedValue:   normalizedValue,
		Method:            method,
		Vocabulary:        vocabulary,
		VocabularyVersion: vocabularyVersion,
		Details:           details,
	}
	return d, d.validate()
}

// NewNormalizationIssue 构造入口
func NewNormalizationIssue(code, message, direction string, index *int, details map[string]any) (*NormalizationIssue, error) {
	i := &NormalizationIssue{Code: code, Message: message, Direction: direction, Index: index, Details: details}
	return i, i.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore + 同一 validate
func (d *NormalizationDecision) UnmarshalJSON(data []byte) error {
	type alias NormalizationDecision
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*d = NormalizationDecision(a)
	return d.validate()
}

// UnmarshalJSON 反序列化入口（同上）
func (i *NormalizationIssue) UnmarshalJSON(data []byte) error {
	type alias NormalizationIssue
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*i = NormalizationIssue(a)
	return i.validate()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validate NormalizationDecision 校验：NonEmptyString 组 + raw_value/token 前置脱敏 + details 脱敏。
// 对齐 normalization.py:26 _redact_raw_value 与 :30 _redact_sensitive_token。
func (d *NormalizationDecision) validate() error {
	var err error
	if d.Direction, err = ValidateNonEmptyString("direction", d.Direction); err != nil {
		return err
	}
	if d.Field, err = ValidateNonEmptyString("field", d.Field); err != nil {
		return err
	}
	if d.Method, err = ValidateNonEmptyString("method", d.Method); err != nil {
		return err
	}
	if d.Vocabulary, err = ValidateNonEmptyString("vocabulary", d.Vocabulary); err != nil {
		return err
	}
	if d.VocabularyVersion, err = ValidateNonEmptyString("vocabulary_version", d.VocabularyVersion); err != nil {
		return err
	}
	// raw_value：字符串值脱敏（isinstance(value, str) 判定）
	d.RawValue = RedactSensitiveText(d.RawValue)
	// token：名字敏感时整值替换 <redacted>
	if IsSensitiveName(d.Token) {
		d.Token = "<redacted>"
	}
	if d.Index != nil && *d.Index < 0 {
		return fmt.Errorf("index: 必须大于等于 0（ge=0），得 %d", *d.Index)
	}
	d.Details = asMap(ValidatePublicExtension("details", d.Details))
	return nil
}

// validate NormalizationIssue 校验：NonEmptyString + index ge=0 + details 脱敏
func (i *NormalizationIssue) validate() error {
	var err error
	if i.Code, err = ValidateNonEmptyString("code", i.Code); err != nil {
		return err
	}
	if i.Message, err = ValidateNonEmptyString("message", i.Message); err != nil {
		return err
	}
	if i.Index != nil && *i.Index < 0 {
		return fmt.Errorf("index: 必须大于等于 0（ge=0），得 %d", *i.Index)
	}
	i.Details = asMap(ValidatePublicExtension("details", i.Details))
	return nil
}
