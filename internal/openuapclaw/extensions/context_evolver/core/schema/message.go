package schema

import (
	"fmt"
	"strings"
)

// ──────────────────────────── 枚举 ────────────────────────────

// Role 消息角色枚举。
// 对齐 Python: Role(str, Enum)，JSON 序列化为字符串值（system/user/assistant/tool）。
type Role string

const (
	// RoleSystem 系统消息
	RoleSystem Role = "system"
	// RoleUser 用户消息
	RoleUser Role = "user"
	// RoleAssistant 助手消息
	RoleAssistant Role = "assistant"
	// RoleTool 工具消息
	RoleTool Role = "tool"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Message 聊天消息模式。
// 对齐 Python Message(BaseModel)：role/content/metadata + to_dict/from_dict/repr。
type Message struct {
	// Role 消息角色
	Role Role `json:"role"`
	// Content 消息内容
	Content string `json:"content"`
	// Metadata 附加元数据
	Metadata map[string]any `json:"metadata"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMessage 创建 Message 实例；metadata 为 nil 时初始化为空 map。
// 对齐 Python metadata: Dict[str, Any] = Field(default_factory=dict)。
func NewMessage(role Role, content string, metadata map[string]any) *Message {
	if metadata == nil {
		metadata = make(map[string]any)
	}
	return &Message{Role: role, Content: content, Metadata: metadata}
}

// MessageFromDict 从字典创建 Message。
// 对齐 Python Message.from_dict(data)。
func MessageFromDict(data map[string]any) *Message {
	role, _ := data["role"].(string)
	content, _ := data["content"].(string)
	metadata, _ := data["metadata"].(map[string]any)
	if metadata == nil {
		metadata = make(map[string]any)
	}
	return &Message{
		Role:     Role(role),
		Content:  content,
		Metadata: metadata,
	}
}

// ToDict 转换为字典。
// 对齐 Python Message.to_dict()（model_dump()）。
func (m *Message) ToDict() map[string]any {
	metadata := m.Metadata
	if metadata == nil {
		metadata = make(map[string]any)
	}
	return map[string]any{
		"role":     string(m.Role),
		"content":  m.Content,
		"metadata": metadata,
	}
}

// String 实现 Stringer 接口，content 超过 50 字符时截断并追加 ...。
// 对齐 Python Message.__repr__()。
func (m *Message) String() string {
	preview := m.Content
	if runes := []rune(preview); len(runes) > 50 {
		preview = string(runes[:50]) + "..."
	}
	return fmt.Sprintf("Message(role=%s, content='%s')", m.Role, preview)
}

// IsValidRole 判断 Role 是否为合法枚举值。
func IsValidRole(role Role) bool {
	switch role {
	case RoleSystem, RoleUser, RoleAssistant, RoleTool:
		return true
	default:
		return false
	}
}

// NormalizeRole 去除空白并转小写后解析合法 Role；非法返回空串。
func NormalizeRole(s string) Role {
	role := Role(strings.ToLower(strings.TrimSpace(s)))
	if IsValidRole(role) {
		return role
	}
	return ""
}
