package models

import (
	"encoding/json"
	"fmt"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CapabilityIO 一个能力暴露的单个语义输入/输出槽。
// 对齐 capability.py:15 CapabilityIO；default 校验器实现敏感默认值脱敏。
type CapabilityIO struct {
	// Name 槽名（NonEmptyString）
	Name string `json:"name"`
	// Type 槽类型（NonEmptyString）
	Type string `json:"type"`
	// Description 描述（公共文本脱敏字段）
	Description string `json:"description,omitempty"`
	// Required 是否必填（None→nil）
	Required *bool `json:"required,omitempty"`
	// Default 默认值（敏感名/敏感值脱敏）
	Default any `json:"default,omitempty"`
	// Metadata 扩展元数据（公共扩展脱敏字段）
	Metadata map[string]any `json:"metadata,omitempty"`
}

// SemanticProfile 能力的面向检索语义描述。
// 对齐 capability.py:46；四元组自动去重保序。
type SemanticProfile struct {
	// Summary 摘要（公共文本脱敏字段）
	Summary string `json:"summary,omitempty"`
	// Capabilities 能力关键词列表
	Capabilities []string `json:"capabilities,omitempty"`
	// UseCases 适用场景列表
	UseCases []string `json:"use_cases,omitempty"`
	// Limitations 限制说明列表
	Limitations []string `json:"limitations,omitempty"`
	// Keywords 检索关键词列表
	Keywords []string `json:"keywords,omitempty"`
}

// CapabilityDescriptor 一个可发现能力的 provider 侧元数据。
// 对齐 capability.py:61；semantic_content exclude=True（不序列化）。
type CapabilityDescriptor struct {
	// CapabilityID 能力唯一标识（NonEmptyString）
	CapabilityID string `json:"capability_id"`
	// CapabilityType 能力类型（NonEmptyString）
	CapabilityType string `json:"capability_type"`
	// Name 展示名（NonEmptyString）
	Name string `json:"name"`
	// Description 描述（公共文本脱敏字段）
	Description string `json:"description,omitempty"`
	// Source 能力来源
	Source string `json:"source,omitempty"`
	// Available 当前是否可用
	Available bool `json:"available"`
	// Inputs 输入槽列表
	Inputs []CapabilityIO `json:"inputs,omitempty"`
	// Outputs 输出槽列表
	Outputs []CapabilityIO `json:"outputs,omitempty"`
	// Classification 分类
	Classification string `json:"classification,omitempty"`
	// Tags 标签（自动去重保序）
	Tags []string `json:"tags,omitempty"`
	// ContentHash 内容哈希（增量判定）
	ContentHash string `json:"content_hash,omitempty"`
	// SemanticContent 参与检索的语义原文（exclude=True：不序列化不打印）
	SemanticContent string `json:"-"`
	// Metadata 扩展元数据（公共扩展脱敏字段）
	Metadata map[string]any `json:"metadata,omitempty"`
}

// SourceSnapshot 一次 provider 清单快照的稳定身份与可选诊断信息。
// 对齐 capability.py:84。
type SourceSnapshot struct {
	// SnapshotID 快照唯一标识（NonEmptyString）
	SnapshotID string `json:"snapshot_id"`
	// Source 快照来源
	Source string `json:"source,omitempty"`
	// ContentHash 快照内容哈希
	ContentHash string `json:"content_hash,omitempty"`
	// CapturedAt 采集时间（None→nil）
	CapturedAt *string `json:"captured_at,omitempty"`
	// CapabilityCount 快照内能力数（ge=0）
	CapabilityCount *int `json:"capability_count,omitempty"`
	// Metadata 扩展元数据（公共扩展脱敏字段）
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCapabilityIO 构造入口：敏感默认值脱敏 + NonEmptyString 校验（对齐 model_validator _redact_sensitive_default）
func NewCapabilityIO(name, typ string, description string, required *bool, defaultValue any, metadata map[string]any) (*CapabilityIO, error) {
	io := &CapabilityIO{
		Name:        name,
		Type:        typ,
		Description: description,
		Required:    required,
		Default:     defaultValue,
		Metadata:    metadata,
	}
	return io, io.validate()
}

// NewSemanticProfile 构造入口：四元组去重保序 + 文本脱敏
func NewSemanticProfile(summary string, capabilities, useCases, limitations, keywords []string) (*SemanticProfile, error) {
	p := &SemanticProfile{
		Summary:      summary,
		Capabilities: capabilities,
		UseCases:     useCases,
		Limitations:  limitations,
		Keywords:     keywords,
	}
	return p, p.validate()
}

// NewCapabilityDescriptor 构造入口：脱敏 + 去重 + NonEmptyString 校验
func NewCapabilityDescriptor(capabilityID, capabilityType, name string, description, source string, available bool,
	inputs, outputs []CapabilityIO, classification string, tags []string, contentHash, semanticContent string, metadata map[string]any) (*CapabilityDescriptor, error) {
	d := &CapabilityDescriptor{
		CapabilityID:    capabilityID,
		CapabilityType:  capabilityType,
		Name:            name,
		Description:     description,
		Source:          source,
		Available:       available,
		Inputs:          inputs,
		Outputs:         outputs,
		Classification:  classification,
		Tags:            tags,
		ContentHash:     contentHash,
		SemanticContent: semanticContent,
		Metadata:        metadata,
	}
	return d, d.validate()
}

// NewSourceSnapshot 构造入口：NonEmptyString + capability_count ge=0 校验
func NewSourceSnapshot(snapshotID, source, contentHash string, capturedAt *string, capabilityCount *int, metadata map[string]any) (*SourceSnapshot, error) {
	s := &SourceSnapshot{
		SnapshotID:      snapshotID,
		Source:          source,
		ContentHash:     contentHash,
		CapturedAt:      capturedAt,
		CapabilityCount: capabilityCount,
		Metadata:        metadata,
	}
	return s, s.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore（未知键丢弃）+ 同一 validate（对齐 pydantic 任意入口校验）
func (io *CapabilityIO) UnmarshalJSON(data []byte) error {
	type alias CapabilityIO
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*io = CapabilityIO(a)
	return io.validate()
}

// UnmarshalJSON 反序列化入口（同上，extra=ignore + validate）
func (p *SemanticProfile) UnmarshalJSON(data []byte) error {
	type alias SemanticProfile
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*p = SemanticProfile(a)
	return p.validate()
}

// UnmarshalJSON 反序列化入口（同上，extra=ignore + validate）
func (d *CapabilityDescriptor) UnmarshalJSON(data []byte) error {
	type alias CapabilityDescriptor
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*d = CapabilityDescriptor(a)
	return d.validate()
}

// UnmarshalJSON 反序列化入口（同上，extra=ignore + validate）
func (s *SourceSnapshot) UnmarshalJSON(data []byte) error {
	type alias SourceSnapshot
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*s = SourceSnapshot(a)
	return s.validate()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validate CapabilityIO 校验：NonEmptyString + 敏感默认值脱敏 + 公共字段脱敏。
// 对齐 capability.py:26 _redact_sensitive_default model_validator(mode="before")：
// default 值先过 redact；名字命中敏感规则时 default 置 nil 并打 default_redacted 标记。
func (io *CapabilityIO) validate() error {
	var err error
	if io.Name, err = ValidateNonEmptyString("name", io.Name); err != nil {
		return err
	}
	if io.Type, err = ValidateNonEmptyString("type", io.Type); err != nil {
		return err
	}
	// description 公共文本脱敏
	io.Description = ValidatePublicText("description", io.Description).(string)
	// default 脱敏步骤 1：值先过递归脱敏
	if io.Default != nil {
		io.Default = RedactSensitiveJSON(io.Default)
	}
	// default 脱敏步骤 2：名字敏感 → default 置 nil + metadata 标记
	if IsSensitiveName(io.Name) {
		if io.Metadata == nil {
			io.Metadata = map[string]any{}
		}
		io.Metadata["default_redacted"] = true
		io.Default = nil
	}
	// metadata 公共扩展脱敏（对齐基座 field_validator：model_validator 之后仍执行）
	io.Metadata = asMap(ValidatePublicExtension("metadata", io.Metadata))
	return nil
}

// validate SemanticProfile 校验：四元组去重保序 + summary 文本脱敏
func (p *SemanticProfile) validate() error {
	p.Summary = ValidatePublicText("summary", p.Summary).(string)
	p.Capabilities = dedupeStrings(p.Capabilities)
	p.UseCases = dedupeStrings(p.UseCases)
	p.Limitations = dedupeStrings(p.Limitations)
	p.Keywords = dedupeStrings(p.Keywords)
	return nil
}

// validate CapabilityDescriptor 校验：NonEmptyString + tags 去重 + 公共字段脱敏
func (d *CapabilityDescriptor) validate() error {
	var err error
	if d.CapabilityID, err = ValidateNonEmptyString("capability_id", d.CapabilityID); err != nil {
		return err
	}
	if d.CapabilityType, err = ValidateNonEmptyString("capability_type", d.CapabilityType); err != nil {
		return err
	}
	if d.Name, err = ValidateNonEmptyString("name", d.Name); err != nil {
		return err
	}
	d.Description = ValidatePublicText("description", d.Description).(string)
	d.Source = ValidatePublicText("source", d.Source).(string)
	for i := range d.Inputs {
		if err := d.Inputs[i].validate(); err != nil {
			return fmt.Errorf("inputs[%d]: %w", i, err)
		}
	}
	for i := range d.Outputs {
		if err := d.Outputs[i].validate(); err != nil {
			return fmt.Errorf("outputs[%d]: %w", i, err)
		}
	}
	d.Tags = dedupeStrings(d.Tags)
	d.Metadata = asMap(ValidatePublicExtension("metadata", d.Metadata))
	return nil
}

// validate SourceSnapshot 校验：NonEmptyString + capability_count ge=0 + 公共字段脱敏
func (s *SourceSnapshot) validate() error {
	var err error
	if s.SnapshotID, err = ValidateNonEmptyString("snapshot_id", s.SnapshotID); err != nil {
		return err
	}
	s.Source = ValidatePublicText("source", s.Source).(string)
	if s.CapabilityCount != nil && *s.CapabilityCount < 0 {
		return fmt.Errorf("capability_count: 必须大于等于 0（ge=0），得 %d", *s.CapabilityCount)
	}
	s.Metadata = asMap(ValidatePublicExtension("metadata", s.Metadata))
	return nil
}

// dedupeStrings 去重保序（对齐 tuple(dict.fromkeys(value))）
func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return values
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
