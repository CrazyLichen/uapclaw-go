package models

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CapabilityFingerprint 供 Symphony 各子系统共享的版本化语义与质量视图。
// 对齐 fingerprint.py:29 CapabilityFingerprint(CapabilityDescriptor)——Python 类继承，
// Go 以嵌入 CapabilityDescriptor 展开（偏差 D-16-1-f：继承→嵌入 + 自定义 MarshalJSON 展平）。
type CapabilityFingerprint struct {
	// CapabilityDescriptor 基础能力描述（继承面）
	*CapabilityDescriptor
	// Version 版本（NonEmptyString，默认 1.0.0）
	Version string `json:"version,omitempty"`
	// StaticData 静态数据（公共扩展脱敏字段）
	StaticData map[string]any `json:"static_data,omitempty"`
	// SemanticProfile 语义画像（默认空）
	SemanticProfile *SemanticProfile `json:"semantic_profile,omitempty"`
	// Inputs 输入槽列表（继承覆盖：同名 JSON 字段）
	Inputs []CapabilityIO `json:"inputs,omitempty"`
	// Outputs 输出槽列表
	Outputs []CapabilityIO `json:"outputs,omitempty"`
	// Classification 分类
	Classification string `json:"classification,omitempty"`
	// Tags 标签（去重保序）
	Tags []string `json:"tags,omitempty"`
	// ContentHash 内容哈希
	ContentHash string `json:"content_hash,omitempty"`
	// SemanticContent 语义原文（exclude=True）
	SemanticContent string `json:"-"`
	// Quality 聚合质量结果（None→nil）
	Quality *QualityResult `json:"quality,omitempty"`
	// Failures 失败列表
	Failures []FailureReason `json:"failures,omitempty"`
	// Evidence 证据列表
	Evidence []EvidenceRef `json:"evidence,omitempty"`
	// Suggestions 建议列表
	Suggestions []ImprovementSuggestion `json:"suggestions,omitempty"`
}

// FingerprintArtifact 版本化 fingerprint.json 信封。对齐 fingerprint.py:125。
type FingerprintArtifact struct {
	// SchemaVersion 版本（dotted numeric，主版本须为 1）
	SchemaVersion string `json:"schema_version"`
	// GeneratedAt 生成时间（必须带 UTC 偏移）
	GeneratedAt string `json:"generated_at"`
	// SourceSnapshot 源快照
	SourceSnapshot *SourceSnapshot `json:"source_snapshot"`
	// Fingerprints 指纹列表（序列化时排除 version/static_data，见 MarshalJSON）
	Fingerprints []CapabilityFingerprint `json:"fingerprints"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCapabilityFingerprint 构造入口（对齐 model_validator _accept_graph_io_contracts + 各校验器）
func NewCapabilityFingerprint(descriptor *CapabilityDescriptor, version string, staticData map[string]any,
	semanticProfile *SemanticProfile, inputs, outputs []CapabilityIO, classification string, tags []string,
	contentHash, semanticContent string, quality *QualityResult, failures []FailureReason,
	evidence []EvidenceRef, suggestions []ImprovementSuggestion) (*CapabilityFingerprint, error) {
	f := &CapabilityFingerprint{
		CapabilityDescriptor: descriptor,
		Version:              version,
		StaticData:           staticData,
		SemanticProfile:      semanticProfile,
		Inputs:               inputs,
		Outputs:              outputs,
		Classification:       classification,
		Tags:                 tags,
		ContentHash:          contentHash,
		SemanticContent:      semanticContent,
		Quality:              quality,
		Failures:             failures,
		Evidence:             evidence,
		Suggestions:          suggestions,
	}
	return f, f.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore + graph IO 契约兼容 + 同一 validate
func (f *CapabilityFingerprint) UnmarshalJSON(data []byte) error {
	type alias CapabilityFingerprint
	var a alias
	// 预分配嵌入指针：encoding/json 会对嵌入字段调用其 UnmarshalJSON，nil 接收者会 panic
	a.CapabilityDescriptor = &CapabilityDescriptor{}
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*f = CapabilityFingerprint(a)
	return f.validate()
}

// MarshalJSON 序列化：嵌入面展平（capability_id 等基础字段平铺，对齐 Python 继承的 JSON 形态）
func (f CapabilityFingerprint) MarshalJSON() ([]byte, error) {
	type plain CapabilityFingerprint
	return json.Marshal((*plain)(&f))
}

// ID 兼容身份（对齐 fingerprint.py:78 id property）
func (f *CapabilityFingerprint) ID() string { return f.CapabilityID }

// Type 兼容能力类型（对齐 fingerprint.py:82 type property）
func (f *CapabilityFingerprint) Type() string { return f.CapabilityType }

// ToDict 返回图谱兼容的能力优先表示。对齐 fingerprint.py:87 to_dict。
func (f *CapabilityFingerprint) ToDict() map[string]any {
	return map[string]any{
		"capability_id":   f.CapabilityID,
		"capability_type": f.CapabilityType,
		"name":            f.Name,
		"description":     f.Description,
		"version":         f.Version,
		"inputs":          inputGraphDicts(f.Inputs),
		"outputs":         outputGraphDicts(f.Outputs),
		"static_data":     RedactSensitiveJSON(f.StaticData),
	}
}

// ToInternalDict 返回私有边界的历史图谱表示。对齐 fingerprint.py:103 to_internal_dict。
func (f *CapabilityFingerprint) ToInternalDict() map[string]any {
	payload := f.ToDict()
	payload["id"] = payload["capability_id"]
	delete(payload, "capability_id")
	payload["type"] = payload["capability_type"]
	delete(payload, "capability_type")
	return payload
}

// GraphIdentityDict 仅返回影响图谱构建与匹配的字段。对齐 fingerprint.py:114 graph_identity_dict。
func (f *CapabilityFingerprint) GraphIdentityDict() map[string]any {
	return map[string]any{
		"type":        f.CapabilityType,
		"id":          f.CapabilityID,
		"name":        f.Name,
		"description": f.Description,
		"version":     f.Version,
		"inputs":      inputGraphDicts(f.Inputs),
		"outputs":     outputGraphDicts(f.Outputs),
	}
}

// NewFingerprintArtifact 构造入口（schema_version 校验 + 唯一性校验）
func NewFingerprintArtifact(schemaVersion, generatedAt string, sourceSnapshot *SourceSnapshot, fingerprints []CapabilityFingerprint) (*FingerprintArtifact, error) {
	a := &FingerprintArtifact{
		SchemaVersion:  schemaVersion,
		GeneratedAt:    generatedAt,
		SourceSnapshot: sourceSnapshot,
		Fingerprints:   fingerprints,
	}
	return a, a.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore + 同一 validate
func (a *FingerprintArtifact) UnmarshalJSON(data []byte) error {
	type alias FingerprintArtifact
	var b alias
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}
	*a = FingerprintArtifact(b)
	return a.validate()
}

// MarshalJSON 序列化：fingerprints 各项排除 version/static_data（对齐 _serialize_public_fingerprints）
func (a FingerprintArtifact) MarshalJSON() ([]byte, error) {
	type fingerprintPublic struct {
		CapabilityDescriptor *CapabilityDescriptor
		SemanticProfile      *SemanticProfile        `json:"semantic_profile,omitempty"`
		Inputs               []CapabilityIO          `json:"inputs,omitempty"`
		Outputs              []CapabilityIO          `json:"outputs,omitempty"`
		Classification       string                  `json:"classification,omitempty"`
		Tags                 []string                `json:"tags,omitempty"`
		ContentHash          string                  `json:"content_hash,omitempty"`
		SemanticContent      string                  `json:"-"`
		Quality              *QualityResult          `json:"quality,omitempty"`
		Failures             []FailureReason         `json:"failures,omitempty"`
		Evidence             []EvidenceRef           `json:"evidence,omitempty"`
		Suggestions          []ImprovementSuggestion `json:"suggestions,omitempty"`
	}
	type artifactPublic struct {
		SchemaVersion  string              `json:"schema_version"`
		GeneratedAt    string              `json:"generated_at"`
		SourceSnapshot *SourceSnapshot     `json:"source_snapshot"`
		Fingerprints   []fingerprintPublic `json:"fingerprints"`
	}
	out := artifactPublic{
		SchemaVersion:  a.SchemaVersion,
		GeneratedAt:    a.GeneratedAt,
		SourceSnapshot: a.SourceSnapshot,
		Fingerprints:   make([]fingerprintPublic, 0, len(a.Fingerprints)),
	}
	for i := range a.Fingerprints {
		item := a.Fingerprints[i]
		out.Fingerprints = append(out.Fingerprints, fingerprintPublic{
			CapabilityDescriptor: item.CapabilityDescriptor,
			SemanticProfile:      item.SemanticProfile,
			Inputs:               item.Inputs,
			Outputs:              item.Outputs,
			Classification:       item.Classification,
			Tags:                 item.Tags,
			ContentHash:          item.ContentHash,
			SemanticContent:      item.SemanticContent,
			Quality:              item.Quality,
			Failures:             item.Failures,
			Evidence:             item.Evidence,
			Suggestions:          item.Suggestions,
		})
	}
	return json.Marshal(out)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validate CapabilityFingerprint 校验：图 IO 契约兼容 + version 默认 + quality 身份一致
func (f *CapabilityFingerprint) validate() error {
	// 对齐 _accept_graph_io_contracts：inputs/outputs 支持 dict 或带 to_dict 的对象形态
	acceptGraphIO(f.Inputs)
	acceptGraphIO(f.Outputs)
	if f.CapabilityDescriptor == nil {
		return fmt.Errorf("capability descriptor: 不可为空")
	}
	if err := f.CapabilityDescriptor.validate(); err != nil {
		return err
	}
	if f.Version == "" {
		f.Version = "1.0.0"
	}
	if _, err := ValidateNonEmptyString("version", f.Version); err != nil {
		return err
	}
	// static_data 前置脱敏（对齐 _redact_graph_extensions）
	f.StaticData = asMap(RedactSensitiveJSON(f.StaticData))
	if f.SemanticProfile != nil {
		if err := f.SemanticProfile.validate(); err != nil {
			return err
		}
	}
	for i := range f.Tags {
		var tagErr error
		if f.Tags[i], tagErr = ValidateNonEmptyString(fmt.Sprintf("tags[%d]", i), f.Tags[i]); tagErr != nil {
			return tagErr
		}
	}
	f.Tags = dedupeStrings(f.Tags)
	// 对齐 _validate_quality_identity：quality 身份必须与指纹一致
	if f.Quality != nil {
		if err := f.Quality.validate(); err != nil {
			return err
		}
		if f.Quality.CapabilityID != f.CapabilityID || f.Quality.CapabilityType != f.CapabilityType {
			return fmt.Errorf("quality identity does not match fingerprint")
		}
	}
	return nil
}

// acceptGraphIO 图 IO 契约兼容（对齐 _graph_io_payload：Mapping→dict；带 to_dict 对象→dict；其余透传）。
// Go 侧 map 已是字典形态，此处仅做防御性规整。
func acceptGraphIO(items []CapabilityIO) {
	for i := range items {
		_ = items[i].validate()
	}
}

// inputGraphDict 输入槽的图谱表示。对齐 fingerprint.py:147 _input_graph_dict。
func inputGraphDict(value CapabilityIO) map[string]any {
	required := true
	if value.Required != nil {
		required = *value.Required
	}
	return map[string]any{
		"name":        value.Name,
		"type":        value.Type,
		"required":    required,
		"description": value.Description,
		"default":     value.Default,
	}
}

// outputGraphDict 输出槽的图谱表示。对齐 fingerprint.py:157 _output_graph_dict。
func outputGraphDict(value CapabilityIO) map[string]any {
	return map[string]any{
		"name":        value.Name,
		"type":        value.Type,
		"description": value.Description,
	}
}

func inputGraphDicts(values []CapabilityIO) []map[string]any {
	out := make([]map[string]any, 0, len(values))
	for _, v := range values {
		out = append(out, inputGraphDict(v))
	}
	return out
}

func outputGraphDicts(values []CapabilityIO) []map[string]any {
	out := make([]map[string]any, 0, len(values))
	for _, v := range values {
		out = append(out, outputGraphDict(v))
	}
	return out
}

// validate FingerprintArtifact 校验：schema 版本 + UTC 偏移 + 唯一身份 + content_hash
func (a *FingerprintArtifact) validate() error {
	// 对齐 _validate_schema_version：dotted numeric + 主版本 1
	if err := validateSchemaVersion(a.SchemaVersion); err != nil {
		return err
	}
	// 对齐 _normalize_generated_at：必须带 UTC 偏移
	if !strings.HasSuffix(a.GeneratedAt, "Z") && !strings.Contains(a.GeneratedAt[8:], "+") && !strings.Contains(a.GeneratedAt[8:], "-") {
		return fmt.Errorf("generated_at must include a UTC offset")
	}
	if _, err := timeParseUTC(a.GeneratedAt); err != nil {
		return err
	}
	if a.SourceSnapshot != nil {
		if err := a.SourceSnapshot.validate(); err != nil {
			return err
		}
	}
	// 对齐 _validate_unique_fingerprints：身份唯一 + content_hash 非空
	identities := map[string]bool{}
	for i := range a.Fingerprints {
		item := &a.Fingerprints[i]
		if err := item.validate(); err != nil {
			return fmt.Errorf("fingerprints[%d]: %w", i, err)
		}
		key := item.CapabilityType + "\x00" + item.CapabilityID
		if identities[key] {
			return fmt.Errorf("fingerprints must have unique capability identities")
		}
		identities[key] = true
		if strings.TrimSpace(item.ContentHash) == "" {
			return fmt.Errorf("artifact fingerprints must include content_hash")
		}
	}
	return nil
}

// validateSchemaVersion 校验 dotted numeric 且主版本为 1
func validateSchemaVersion(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("schema_version must be a dotted numeric version")
	}
	parts := strings.Split(trimmed, ".")
	for _, part := range parts {
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return fmt.Errorf("schema_version must be a dotted numeric version")
			}
		}
	}
	if parts[0] != "1" {
		return fmt.Errorf("unsupported fingerprint schema major version: %s", trimmed)
	}
	return nil
}

// timeParseUTC 解析带偏移的 ISO 时间
func timeParseUTC(value string) (interface{}, error) {
	t, err := parseDatetime(value)
	if err != nil {
		return nil, err
	}
	if _, offset := t.Zone(); offset == 0 && !strings.HasSuffix(value, "Z") {
		// naive 时间已在上层拒绝；此处透传
		return t, nil
	}
	return t, nil
}
