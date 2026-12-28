package fingerprint

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ParameterSpec 图谱兼容参数规格（对齐 graph_compat.py:13，frozen dataclass）
type ParameterSpec struct {
	// Name 参数名
	Name string
	// Type 参数类型
	Type string
	// Required 是否必填（默认 true）
	Required bool
	// Description 描述
	Description string
	// Default 默认值
	Default any
}

// ArtifactSpec 图谱兼容产物规格（对齐 graph_compat.py:30）
type ArtifactSpec struct {
	// Name 产物名
	Name string
	// Type 产物类型
	Type string
	// Description 描述
	Description string
}

// Fingerprint 归一化能力元数据；接受历史指纹形态。
// 对齐 graph_compat.py:41 Fingerprint（FingerprintLike 别名即本类型）。
type Fingerprint struct {
	// Type 能力类型
	Type string
	// ID 能力标识
	ID string
	// Name 展示名
	Name string
	// Description 描述
	Description string
	// Version 版本
	Version string
	// Inputs 参数规格列表
	Inputs []ParameterSpec
	// Outputs 产物规格列表
	Outputs []ArtifactSpec
	// StaticData 静态数据
	StaticData map[string]any
	// ContentHash 内容哈希
	ContentHash string
}

// FingerprintLike 图谱内部只操作归一化历史形态（对齐 graph_compat.py:126 别名）
type FingerprintLike = Fingerprint

// ──────────────────────────── 导出函数 ────────────────────────────

// ToDict ParameterSpec 的图谱表示（对齐 graph_compat.py:19）
func (p ParameterSpec) ToDict() map[string]any {
	return map[string]any{
		"name":        p.Name,
		"type":        p.Type,
		"required":    p.Required,
		"description": p.Description,
		"default":     p.Default,
	}
}

// ToDict ArtifactSpec 的图谱表示（对齐 graph_compat.py:35）
func (a ArtifactSpec) ToDict() map[string]any {
	return map[string]any{
		"name":        a.Name,
		"type":        a.Type,
		"description": a.Description,
	}
}

// CapabilityID 兼容身份（对齐 graph_compat.py:66 property）
func (f *Fingerprint) CapabilityID() string { return f.ID }

// CapabilityType 兼容类型（对齐 graph_compat.py:69 property）
func (f *Fingerprint) CapabilityType() string { return f.Type }

// ToDict 图谱表示（对齐 graph_compat.py:72 to_dict）
func (f *Fingerprint) ToDict() map[string]any {
	inputs := make([]map[string]any, 0, len(f.Inputs))
	for i := range f.Inputs {
		inputs = append(inputs, f.Inputs[i].ToDict())
	}
	outputs := make([]map[string]any, 0, len(f.Outputs))
	for i := range f.Outputs {
		outputs = append(outputs, f.Outputs[i].ToDict())
	}
	staticData := f.StaticData
	if staticData == nil {
		staticData = map[string]any{}
	}
	return map[string]any{
		"capability_type": f.Type,
		"capability_id":   f.ID,
		"name":            f.Name,
		"description":     f.Description,
		"version":         f.Version,
		"inputs":          inputs,
		"outputs":         outputs,
		"static_data":     staticData,
		"content_hash":    f.ContentHash,
	}
}

// ToInternalDict 私有边界的历史表示（对齐 graph_compat.py:88）
func (f *Fingerprint) ToInternalDict() map[string]any {
	payload := f.ToDict()
	payload["id"] = payload["capability_id"]
	delete(payload, "capability_id")
	payload["type"] = payload["capability_type"]
	delete(payload, "capability_type")
	return payload
}

// GraphIdentityDict 仅返回影响图谱构建与匹配的字段（对齐 graph_compat.py:96）
func (f *Fingerprint) GraphIdentityDict() map[string]any {
	return graphIdentity(f)
}

// FingerprintFromDict 从历史形态字典构造（对齐 graph_compat.py:104 from_dict）
func FingerprintFromDict(payload map[string]any) (*Fingerprint, error) {
	capabilityID := strings.TrimSpace(dictString(payload, "capability_id", "id"))
	capabilityType := strings.TrimSpace(dictStringOr(payload, []string{"capability_type", "type"}, "skill"))
	if capabilityID == "" {
		return nil, fmt.Errorf("Capability fingerprint requires capability_id.")
	}
	inputs := make([]ParameterSpec, 0)
	for _, rawItem := range dictSlice(payload, "inputs") {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		inputs = append(inputs, ParameterSpec{
			Name:        dictStringOr(item, []string{"name"}, "input"),
			Type:        dictStringOr(item, []string{"type"}, "unknown"),
			Required:    dictBoolOr(item, "required", true),
			Description: dictStringOr(item, []string{"description"}, ""),
			Default:     item["default"],
		})
	}
	outputs := make([]ArtifactSpec, 0)
	for _, rawItem := range dictSlice(payload, "outputs") {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		outputs = append(outputs, ArtifactSpec{
			Name:        dictStringOr(item, []string{"name"}, "result"),
			Type:        dictStringOr(item, []string{"type"}, "unknown"),
			Description: dictStringOr(item, []string{"description"}, ""),
		})
	}
	staticData := map[string]any{}
	if sd, ok := payload["static_data"].(map[string]any); ok {
		staticData = sd
	}
	return &Fingerprint{
		Type:        capabilityType,
		ID:          capabilityID,
		Name:        dictStringOr(payload, []string{"name"}, capabilityID),
		Description: dictStringOr(payload, []string{"description"}, ""),
		Version:     dictStringOr(payload, []string{"version"}, "1.0.0"),
		Inputs:      inputs,
		Outputs:     outputs,
		StaticData:  staticData,
		ContentHash: dictStringOr(payload, []string{"content_hash"}, ""),
	}, nil
}

// CoerceFingerprint 任意来源归一化为 Fingerprint。
// 对齐 graph_compat.py:133 coerce_fingerprint：Fingerprint 直通；models.CapabilityFingerprint
// 经 ToDict 转换；dict 直取；带 to_dict/dump 形态转换；其余报 TypeError。
func CoerceFingerprint(value any) (*Fingerprint, error) {
	switch v := value.(type) {
	case *Fingerprint:
		return v, nil
	case Fingerprint:
		return &v, nil
	case *models.CapabilityFingerprint:
		validated := &models.CapabilityFingerprint{}
		data, err := jsonMarshal(v)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, validated); err != nil {
			return nil, err
		}
		payload := validated.ToDict()
		payload["content_hash"] = validated.ContentHash
		return FingerprintFromDict(payload)
	case map[string]any:
		return FingerprintFromDict(v)
	default:
		// 带 to_dict 形态（鸭子类型收口）：Go 侧无 to_dict 协议，map 已覆盖；
		// 其余类型报错（对齐 TypeError 分支）
		return nil, fmt.Errorf("Unsupported capability fingerprint: %T", value)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// graphIdentity 仅影响图谱构建与匹配的字段（对齐 graph_compat.py:129 _graph_identity）
func graphIdentity(value *Fingerprint) map[string]any {
	inputs := make([]map[string]any, 0, len(value.Inputs))
	for i := range value.Inputs {
		inputs = append(inputs, value.Inputs[i].ToDict())
	}
	outputs := make([]map[string]any, 0, len(value.Outputs))
	for i := range value.Outputs {
		outputs = append(outputs, value.Outputs[i].ToDict())
	}
	return map[string]any{
		"type":        value.Type,
		"id":          value.ID,
		"name":        value.Name,
		"description": value.Description,
		"version":     value.Version,
		"inputs":      inputs,
		"outputs":     outputs,
	}
}

// dictString 多候选键取首个非空字符串
func dictString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// dictStringOr 多候选键取字符串，缺省回退
func dictStringOr(payload map[string]any, keys []string, fallback string) string {
	for _, key := range keys {
		if v, ok := payload[key].(string); ok && v != "" {
			return v
		}
	}
	return fallback
}

// dictBoolOr 取布尔值，缺省回退
func dictBoolOr(payload map[string]any, key string, fallback bool) bool {
	if v, ok := payload[key].(bool); ok {
		return v
	}
	return fallback
}

// dictSlice 取列表值
func dictSlice(payload map[string]any, key string) []any {
	switch v := payload[key].(type) {
	case []any:
		return v
	case []map[string]any:
		out := make([]any, 0, len(v))
		for i := range v {
			out = append(out, v[i])
		}
		return out
	default:
		return nil
	}
}
