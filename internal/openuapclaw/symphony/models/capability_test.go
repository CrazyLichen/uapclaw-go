package models

import (
	"encoding/json"
	"testing"
)

// mustJSON 序列化助手（失败即 Fatal）
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

// TestCapabilityIO_双入口等价 构造函数与 UnmarshalJSON 走同一 validate
func TestCapabilityIO_双入口等价(t *testing.T) {
	payload := `{"name":"password","type":"string","default":"secret-value","metadata":{"note":"api_key=sk-9"}}`
	want, err := NewCapabilityIO("password", "string", "", nil, "secret-value", map[string]any{"note": "api_key=sk-9"})
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	got := &CapabilityIO{}
	if err := json.Unmarshal([]byte(payload), got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !equalJSON(t, want, got) {
		t.Fatalf("双入口不等价: want=%s got=%s", mustJSON(t, want), mustJSON(t, got))
	}
	// 名字敏感 → default 置 nil + metadata 标记
	if want.Default != nil {
		t.Fatalf("敏感名 default 应置 nil，得 %v", want.Default)
	}
	if want.Metadata["default_redacted"] != true {
		t.Fatalf("metadata.default_redacted 应为 true，得 %v", want.Metadata)
	}
	// metadata 值内赋值模式脱敏（Python 真值：'api_key=<redacted>'）
	if want.Metadata["note"] != "api_key=<redacted>" {
		t.Fatalf("metadata 值脱敏形态异常: %v", want.Metadata["note"])
	}
}

// TestCapabilityIO_非敏感名default脱敏保留 名字不敏感但值含敏感赋值时只脱敏值
func TestCapabilityIO_非敏感名default脱敏保留(t *testing.T) {
	io, err := NewCapabilityIO("count", "int", "", nil, map[string]any{"password": "x"}, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if io.Metadata["default_redacted"] == true {
		t.Fatal("非敏感名不应打标记")
	}
	m := io.Default.(map[string]any)
	if m["password"] != "<redacted>" {
		t.Fatalf("值内敏感键应脱敏: %v", m)
	}
}

// TestCapabilityIO_NonEmptyString校验 空名/空类型拒绝
func TestCapabilityIO_NonEmptyString校验(t *testing.T) {
	if _, err := NewCapabilityIO("  ", "t", "", nil, nil, nil); err == nil {
		t.Fatal("空 name 应报错")
	}
	if _, err := NewCapabilityIO("n", "", "", nil, nil, nil); err == nil {
		t.Fatal("空 type 应报错")
	}
	if _, err := NewCapabilityIO("n", "t", "", nil, nil, nil); err != nil {
		t.Fatalf("合法构造不应报错: %v", err)
	}
}

// TestSemanticProfile_四元组去重保序 对齐 dict.fromkeys 语义
func TestSemanticProfile_四元组去重保序(t *testing.T) {
	p, err := NewSemanticProfile("s = password=1",
		[]string{"a", "b", "a"}, []string{"b", "a", "b"}, []string{"c"}, []string{"d", "d", "e"})
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if len(p.Capabilities) != 2 || p.Capabilities[0] != "a" || p.Capabilities[1] != "b" {
		t.Fatalf("capabilities 去重保序异常: %v", p.Capabilities)
	}
	if len(p.UseCases) != 2 || p.UseCases[0] != "b" {
		t.Fatalf("use_cases 去重保序异常: %v", p.UseCases)
	}
	if p.Summary != "s = password=<redacted>" {
		t.Fatalf("summary 公共文本脱敏（Python 真值）=%q", p.Summary)
	}
}

// TestCapabilityDescriptor_双入口与脱敏 tags 去重、semantic_content 不序列化、description 脱敏
func TestCapabilityDescriptor_双入口与脱敏(t *testing.T) {
	payload := `{"capability_id":"c1","capability_type":"tool","name":"n","description":"api_key = abc","tags":["x","y","x"],"semantic_content":"hidden"}`
	d := &CapabilityDescriptor{}
	if err := json.Unmarshal([]byte(payload), d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if d.Description != "api_key=<redacted>" {
		t.Fatalf("description 脱敏=%q", d.Description)
	}
	if len(d.Tags) != 2 {
		t.Fatalf("tags 去重=%v", d.Tags)
	}
	data := mustJSON(t, d)
	if string(data) == "" || containsStr(data, "hidden") {
		t.Fatalf("semantic_content 不应序列化: %s", data)
	}
	if _, err := NewCapabilityDescriptor("", "tool", "n", "", "", true, nil, nil, "", nil, "", "", nil); err == nil {
		t.Fatal("空 capability_id 应报错")
	}
	if _, err := NewCapabilityDescriptor("c1", "tool", "n", "", "", true, nil, nil, "", nil, "", "", nil); err != nil {
		t.Fatalf("合法构造不应报错: %v", err)
	}
}

// TestSourceSnapshot_计数负数拒绝 对齐 ge=0
func TestSourceSnapshot_计数负数拒绝(t *testing.T) {
	neg := -1
	if _, err := NewSourceSnapshot("s1", "", "", nil, &neg, nil); err == nil {
		t.Fatal("capability_count=-1 应报错")
	}
	zero := 0
	s, err := NewSourceSnapshot("s1", "src = token=1", "", nil, &zero, nil)
	if err != nil {
		t.Fatalf("合法构造: %v", err)
	}
	if s.Source != "src = token=1" {
		t.Fatalf("source 非敏感应原样: %q", s.Source)
	}
}

// TestNormalizationDecision_前置脱敏校验器 对齐 raw_value/token 两个 mode=before 校验器
func TestNormalizationDecision_前置脱敏校验器(t *testing.T) {
	one := 1
	d, err := NewNormalizationDecision("in", &one, "field", "password = abc", "password", "norm", "method", "vocab", "1", nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if d.RawValue != "password=<redacted>" {
		t.Fatalf("raw_value 脱敏=%q", d.RawValue)
	}
	if d.Token != "<redacted>" {
		t.Fatalf("敏感 token 应替换=%q", d.Token)
	}
	neg := -1
	if _, err := NewNormalizationDecision("in", &neg, "f", "", "", "", "m", "v", "1", nil); err == nil {
		t.Fatal("index 负数应报错")
	}
	if _, err := NewNormalizationDecision("", nil, "f", "", "", "", "m", "v", "1", nil); err == nil {
		t.Fatal("空 direction 应报错")
	}
}

// TestNormalizationIssue_双入口
func TestNormalizationIssue_双入口(t *testing.T) {
	payload := `{"code":"C1","message":"msg","direction":"in","index":2,"details":{"token":"zzz"},"unknown_key":1}`
	i := &NormalizationIssue{}
	if err := json.Unmarshal([]byte(payload), i); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if i.Index == nil || *i.Index != 2 {
		t.Fatalf("index=%v", i.Index)
	}
	// extra=ignore：unknown_key 被丢弃（不报错）
	if _, err := NewNormalizationIssue("", "m", "", nil, nil); err == nil {
		t.Fatal("空 code 应报错")
	}
}

// TestProjectMessageCalls_投影配对 对齐 assistant tool_calls 与后续 tool 应答的 trace 序投影
func TestProjectMessageCalls_投影配对(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "q"},
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "call1", "function": map[string]any{"name": "skill_a", "arguments": `{"x":1}`}},
		}},
		{"role": "tool", "tool_call_id": "call1", "content": "out"},
	}
	calls := ProjectMessageCalls(messages)
	if len(calls) != 1 {
		t.Fatalf("投影数=%d", len(calls))
	}
	c := calls[0]
	if c.ToolCallID != "call1" || c.FunctionName != "skill_a" || c.AssistantMessageIndex != 1 || c.ToolMessageIndex != 2 || c.Output != "out" {
		t.Fatalf("投影=%+v", c)
	}
	if c.ToolMessageIndex != 2 {
		t.Fatal("tool 消息序号未回填")
	}
	// Inputs：JSON 参数解码
	if in := c.Inputs(); in == nil {
		t.Fatal("inputs 应解码成功")
	}
	// 畸形参数保留原字符串
	bad := MessageTraceCall{Arguments: "{not-json"}
	if in := bad.Inputs(); in != "{not-json" {
		t.Fatalf("畸形参数应保留原串=%v", in)
	}
}

// TestProjectMessageCalls_畸形项跳过 对齐 isinstance 逐层判定跳过
func TestProjectMessageCalls_畸形项跳过(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "tool_calls": []any{
			"not-a-dict",
			map[string]any{"id": "c2", "function": "not-a-dict"},
			map[string]any{"id": 3, "function": map[string]any{"name": "n", "arguments": "a"}},
		}},
	}
	if calls := ProjectMessageCalls(messages); len(calls) != 0 {
		t.Fatalf("畸形项应全跳过，得 %d", len(calls))
	}
}

// TestMessageHasUserInput_有效内容判定 对齐 _has_content 四分支
func TestMessageHasUserInput_有效内容判定(t *testing.T) {
	if MessageHasUserInput([]map[string]any{{"role": "user", "content": "  "}}) {
		t.Fatal("纯空白内容不算有效")
	}
	if MessageHasUserInput([]map[string]any{{"role": "user", "content": nil}}) {
		t.Fatal("nil 内容不算有效")
	}
	if !MessageHasUserInput([]map[string]any{{"role": "user", "content": "q"}}) {
		t.Fatal("非空字符串应有效")
	}
	if !MessageHasUserInput([]map[string]any{{"role": "user", "content": map[string]any{"k": 1}}}) {
		t.Fatal("非空 map 应有效")
	}
	if MessageHasUserInput([]map[string]any{{"role": "user", "content": map[string]any{}}}) {
		t.Fatal("空 map 不应有效")
	}
	if !MessageHasUserInput([]map[string]any{{"role": "user", "content": 42}}) {
		t.Fatal("标量应有效（default 恒真）")
	}
}

// TestMessageHasAssistantOrToolEvidence_分支 对齐 assistant 内容/tool_calls/tool 三分支
func TestMessageHasAssistantOrToolEvidence_分支(t *testing.T) {
	if MessageHasAssistantOrToolEvidence([]map[string]any{{"role": "assistant", "content": "a"}}) != true {
		t.Fatal("assistant 内容应命中")
	}
	if MessageHasAssistantOrToolEvidence([]map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{}}}}) != true {
		t.Fatal("非空 tool_calls 应命中")
	}
	if MessageHasAssistantOrToolEvidence([]map[string]any{{"role": "tool", "content": "r"}}) != true {
		t.Fatal("tool 内容应命中")
	}
	if MessageHasAssistantOrToolEvidence([]map[string]any{{"role": "user", "content": "x"}}) {
		t.Fatal("仅 user 不应命中")
	}
}

// TestCallMatchesFingerprint_身份匹配 对齐 strip+casefold 双身份比对
func TestCallMatchesFingerprint_身份匹配(t *testing.T) {
	fp := FingerprintIdentity{CapabilityID: "cap.1", Name: "Skill A"}
	if !CallMatchesFingerprint(MessageTraceCall{FunctionName: " cap.1 "}, fp) {
		t.Fatal("按 capability_id 匹配应命中")
	}
	if !CallMatchesFingerprint(MessageTraceCall{FunctionName: "skill a"}, fp) {
		t.Fatal("按 name 匹配应命中")
	}
	if CallMatchesFingerprint(MessageTraceCall{FunctionName: "other"}, fp) {
		t.Fatal("不相关函数名不应命中")
	}
	if len(MatchingMessageCalls([]map[string]any{{"role": "assistant", "tool_calls": []any{
		map[string]any{"id": "1", "function": map[string]any{"name": "skill a", "arguments": "{}"}}}}},
		fp)) != 1 {
		t.Fatal("MatchingMessageCalls 应命中一条")
	}
	if !MessageReferencesFingerprint([]map[string]any{{"role": "assistant", "tool_calls": []any{
		map[string]any{"id": "1", "function": map[string]any{"name": "cap.1", "arguments": "{}"}}}}},
		fp) {
		t.Fatal("MessageReferencesFingerprint 应为 true")
	}
}

// ──────────────────────────── 非导出函数（测试助手） ────────────────────────────

// equalJSON 判断两个值 JSON 序列化后等价
func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	return string(mustJSON(t, a)) == string(mustJSON(t, b))
}

// containsStr 判断字节串是否含子串
func containsStr(data []byte, sub string) bool {
	return stringContains(string(data), sub)
}

func stringContains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
