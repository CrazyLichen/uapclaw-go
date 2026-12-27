package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRole_JSON序列化为字符串(t *testing.T) {
	for _, role := range []Role{RoleSystem, RoleUser, RoleAssistant, RoleTool} {
		raw, err := json.Marshal(role)
		if err != nil {
			t.Fatalf("marshal role %q: %v", role, err)
		}
		if got := string(raw); got != `"`+string(role)+`"` {
			t.Errorf("role JSON = %s, want %q", got, string(role))
		}
	}
}

func TestMessage_JSON与ToDict往返(t *testing.T) {
	original := NewMessage(RoleUser, "hello", map[string]any{"k": "v"})
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	var restored Message
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	if restored.Role != RoleUser || restored.Content != "hello" || restored.Metadata["k"] != "v" {
		t.Fatalf("restored = %+v", restored)
	}

	dict := original.ToDict()
	if dict["role"] != "user" || dict["content"] != "hello" {
		t.Fatalf("ToDict = %#v", dict)
	}
	fromDict := MessageFromDict(map[string]any{"role": "assistant", "content": "ok"})
	if fromDict.Role != RoleAssistant || fromDict.Content != "ok" || fromDict.Metadata == nil {
		t.Fatalf("MessageFromDict = %+v", fromDict)
	}
}

func TestMessage_String截断与角色(t *testing.T) {
	long := strings.Repeat("a", 60)
	msg := NewMessage(RoleSystem, long, nil)
	got := msg.String()
	if !strings.Contains(got, "role=system") {
		t.Errorf("String 缺少 role: %q", got)
	}
	if !strings.Contains(got, "a"+strings.Repeat("a", 49)+"...") {
		t.Errorf("String 未按 50 字符截断: %q", got)
	}
	short := NewMessage(RoleTool, "ok", nil)
	if got := short.String(); !strings.Contains(got, "content='ok'") {
		t.Errorf("String short = %q", got)
	}
}

func TestRole_NormalizeAndValidate(t *testing.T) {
	if NormalizeRole(" SYSTEM ") != RoleSystem {
		t.Fatalf("NormalizeRole(SYSTEM) = %q", NormalizeRole(" SYSTEM "))
	}
	if NormalizeRole("unknown") != "" {
		t.Errorf("NormalizeRole(unknown) 应为空")
	}
	if !IsValidRole(RoleAssistant) || IsValidRole("bad") {
		t.Errorf("IsValidRole 边界错误")
	}
}
