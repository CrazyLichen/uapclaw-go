package models

import (
	"encoding/json"
	"testing"
)

// fingerprintTestDescriptor 构造测试用基础描述
func fingerprintTestDescriptor(t *testing.T) *CapabilityDescriptor {
	t.Helper()
	d, err := NewCapabilityDescriptor("c1", "tool", "Tool A", "", "", true, nil, nil, "", []string{"t"}, "hash-1", "secret", nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	return d
}

// TestCapabilityFingerprint_继承展平与双入口 对齐 Python 类继承的 JSON 平铺形态
func TestCapabilityFingerprint_继承展平与双入口(t *testing.T) {
	f, err := NewCapabilityFingerprint(fingerprintTestDescriptor(t), "", nil, nil, nil, nil, "", nil, "hash-1", "", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if f.Version != "1.0.0" {
		t.Fatalf("默认 version=%q", f.Version)
	}
	// JSON 平铺：capability_id 直接出现在顶层
	data := mustJSON(t, f)
	var flat map[string]any
	if err := json.Unmarshal(data, &flat); err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, ok := flat["capability_id"]; !ok {
		t.Fatal("capability_id 应平铺在顶层")
	}
	if _, ok := flat["semantic_content"]; ok {
		t.Fatal("semantic_content 不应序列化")
	}
	// 反序列化入口等价
	back := &CapabilityFingerprint{}
	if err := json.Unmarshal(data, back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.CapabilityID != "c1" || back.Version != "1.0.0" {
		t.Fatalf("往返=%+v", back)
	}
}

// TestCapabilityFingerprint_quality身份一致性 对齐 _validate_quality_identity
func TestCapabilityFingerprint_quality身份一致性(t *testing.T) {
	quality, err := NewQualityResult("other", "tool", nil, nil, "", 0, "", nil)
	if err != nil {
		t.Fatalf("quality: %v", err)
	}
	if _, err := NewCapabilityFingerprint(fingerprintTestDescriptor(t), "", nil, nil, nil, nil, "", nil, "hash-1", "", quality, nil, nil, nil); err == nil {
		t.Fatal("quality 身份不一致应报错")
	}
	// static_data 脱敏
	f, err := NewCapabilityFingerprint(fingerprintTestDescriptor(t), "", map[string]any{"api_key": "x"}, nil, nil, nil, "", nil, "hash-1", "", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if f.StaticData["api_key"] != "<redacted>" {
		t.Fatalf("static_data 脱敏=%v", f.StaticData)
	}
	// ID/Type 兼容访问器
	if f.ID() != "c1" || f.Type() != "tool" {
		t.Fatal("ID/Type 访问器")
	}
	// ToDict / ToInternalDict / GraphIdentityDict
	d := f.ToDict()
	if _, ok := d["capability_id"]; !ok {
		t.Fatal("ToDict 应含 capability_id")
	}
	internal := f.ToInternalDict()
	if internal["id"] != "c1" || internal["type"] != "tool" {
		t.Fatalf("ToInternalDict=%v", internal)
	}
	if _, ok := internal["capability_id"]; ok {
		t.Fatal("ToInternalDict 不应含 capability_id 键")
	}
	identity := f.GraphIdentityDict()
	if identity["id"] != "c1" || identity["type"] != "tool" {
		t.Fatalf("GraphIdentityDict=%v", identity)
	}
	if _, ok := identity["static_data"]; ok {
		t.Fatal("GraphIdentityDict 不应含 static_data")
	}
}

// TestCapabilityFingerprint_图IO契约 对齐 _graph_io_payload 的输入/输出图谱表示
func TestCapabilityFingerprint_图IO契约(t *testing.T) {
	required := false
	ioIn, err := NewCapabilityIO("in", "str", "", &required, "default = password=1", nil)
	if err != nil {
		t.Fatalf("io: %v", err)
	}
	ioOut, err := NewCapabilityIO("out", "str", "", nil, nil, nil)
	if err != nil {
		t.Fatalf("io: %v", err)
	}
	f, err := NewCapabilityFingerprint(fingerprintTestDescriptor(t), "", nil, nil, []CapabilityIO{*ioIn}, []CapabilityIO{*ioOut}, "", nil, "hash-1", "", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	inputs := f.ToDict()["inputs"].([]map[string]any)
	if inputs[0]["required"] != false {
		t.Fatalf("required 显式 false 应保留=%v", inputs[0]["required"])
	}
	// input default 值脱敏：Python 真值——非敏感外层键整段消费，内层不二次脱敏
	if inputs[0]["default"] != "default = password=1" {
		t.Fatalf("default 形态=%v", inputs[0]["default"])
	}
	outputs := f.ToDict()["outputs"].([]map[string]any)
	// output 表示不含 required/default
	if _, ok := outputs[0]["required"]; ok {
		t.Fatal("output 表示不应含 required")
	}
}

// TestFingerprintArtifact_唯一性与序列化排除 对齐 _validate_unique_fingerprints + _serialize_public_fingerprints
func TestFingerprintArtifact_唯一性与序列化排除(t *testing.T) {
	snap, err := NewSourceSnapshot("s1", "", "", nil, nil, nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	f1, err := NewCapabilityFingerprint(fingerprintTestDescriptor(t), "", nil, nil, nil, nil, "", nil, "hash-1", "", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("f1: %v", err)
	}
	// 生成时间必须带 UTC 偏移
	if _, err := NewFingerprintArtifact("1.0", "2026-01-01T00:00:00", snap, []CapabilityFingerprint{*f1}); err == nil {
		t.Fatal("naive generated_at 应报错")
	}
	a, err := NewFingerprintArtifact("1.0", "2026-01-01T00:00:00Z", snap, []CapabilityFingerprint{*f1})
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	_ = a
	// schema 版本校验
	if _, err := NewFingerprintArtifact("abc", "2026-01-01T00:00:00Z", snap, nil); err == nil {
		t.Fatal("非数字版本应报错")
	}
	if _, err := NewFingerprintArtifact("2.0", "2026-01-01T00:00:00Z", snap, nil); err == nil {
		t.Fatal("主版本 2 应报错")
	}
	// 序列化：version/static_data 排除在 fingerprints 项之外
	f2 := *f1
	f2.StaticData = map[string]any{"k": "v"}
	f2.Version = "9.9.9"
	artifact, err := NewFingerprintArtifact("1.0", "2026-01-01T00:00:00Z", snap, []CapabilityFingerprint{f2})
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}
	data := mustJSON(t, artifact)
	var parsed struct {
		Fingerprints []map[string]any `json:"fingerprints"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(parsed.Fingerprints) != 1 {
		t.Fatalf("fingerprints 数=%d", len(parsed.Fingerprints))
	}
	if _, ok := parsed.Fingerprints[0]["version"]; ok {
		t.Fatal("version 不应出现在 fingerprint.json")
	}
	if _, ok := parsed.Fingerprints[0]["static_data"]; ok {
		t.Fatal("static_data 不应出现在 fingerprint.json")
	}
	// 唯一性：同身份两条拒绝
	dup, err := NewFingerprintArtifact("1.0", "2026-01-01T00:00:00Z", snap, []CapabilityFingerprint{*f1, *f1})
	if err == nil {
		_ = dup
		t.Fatal("重复身份应报错")
	}
}
