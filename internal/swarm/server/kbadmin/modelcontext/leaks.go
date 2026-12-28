// leaks.go 报告在编码后仍存活的持久标识符。registry 会压缩它已知的全部
// 标识符，但裸 UUID 仍可能经由未注册的文本抵达模型：错误字符串、slug、
// 形态未知的工具结果。每一处这类出现，都是"文本编解码器在做本应由生产方
// 完成的工作"的地方。在模型调用边界上报告它们，正是发现并修复这些生产方
// 的手段，也是最终退役文本级压缩的前提。

package modelcontext

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var uuidShapeRE = regexp.MustCompile(
	`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`,
)

// IdentifierLeak 是 EncodeMessages 之后仍携带 UUID 形态值的一条消息字段。
type IdentifierLeak struct {
	MessageIndex int
	Role         string
	// ToolName 是产出工具消息的工具、或 assistant 调用指向的工具；
	// 纯内容时为空。
	ToolName string
	// Field 指明消息部位：content、reasoning、multi_content 或
	// tool_call_arguments。
	Field string
	// Registered 保存 registry 已知句柄的泄漏值：编解码器漏掉了一处改写点。
	// Unregistered 保存从未进入 registry 的值：生产方直接输出了裸标识符。
	Registered   []string
	Unregistered []string
}

// LeakedIdentifiers 扫描编码后的消息列表中的 UUID 形态值。
// 用户撰写的消息跳过：用户粘贴 ID 是合法行为。
// 其余文本都由应用拼装，其中的任何 UUID 都是泄漏。
func (r *Registry) LeakedIdentifiers(messages []Message) []IdentifierLeak {
	if r == nil {
		return nil
	}
	var leaks []IdentifierLeak
	for i := range messages {
		msg := &messages[i]
		if msg.Role == "user" {
			continue
		}
		leaks = r.appendLeak(leaks, i, msg.Role, msg.Name, "content", msg.Content)
		leaks = r.appendLeak(leaks, i, msg.Role, msg.Name, "reasoning", msg.ReasoningContent)
		for _, part := range msg.MultiContent {
			if part.Type == "text" {
				leaks = r.appendLeak(leaks, i, msg.Role, msg.Name, "multi_content", part.Text)
			}
		}
		for _, call := range msg.ToolCalls {
			leaks = r.appendLeak(
				leaks, i, msg.Role, call.Function.Name, "tool_call_arguments", call.Function.Arguments,
			)
		}
	}
	return leaks
}

// appendLeak 提取文本中的标识符并追加到泄漏列表（已注册/未注册分类）。
func (r *Registry) appendLeak(
	leaks []IdentifierLeak, index int, role, toolName, field, text string,
) []IdentifierLeak {
	if text == "" {
		return leaks
	}
	matches := uuidShapeRE.FindAllString(text, -1)
	if len(matches) == 0 {
		return leaks
	}
	seen := make(map[string]struct{}, len(matches))
	leak := IdentifierLeak{MessageIndex: index, Role: role, ToolName: toolName, Field: field}
	for _, match := range matches {
		key := strings.ToLower(match)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if r.knowsDurable(match) {
			leak.Registered = append(leak.Registered, match)
		} else {
			leak.Unregistered = append(leak.Unregistered, match)
		}
	}
	sort.Strings(leak.Registered)
	sort.Strings(leak.Unregistered)
	return append(leaks, leak)
}

// knowsDurable 报告任一句柄空间是否已注册该值。
func (r *Registry) knowsDurable(value string) bool {
	if r.sources != nil && r.sources.handleForDurable(value) != "" {
		return true
	}
	// 适配偏差 D-KB-T-7：issues/mcpServers/mcpTools 句柄空间不移植
	return false
}

// maxLeakSamples 限制一条摘要行最多引用多少个标识符。
const maxLeakSamples = 3

// SummarizeLeaks 把泄漏渲染成每个消息字段一行的日志，便于定位产出的
// 工具或角色，而无需倾倒整个上下文。
func SummarizeLeaks(leaks []IdentifierLeak) string {
	if len(leaks) == 0 {
		return ""
	}
	lines := make([]string, 0, len(leaks))
	for _, leak := range leaks {
		origin := leak.Role
		if leak.ToolName != "" {
			origin += "/" + leak.ToolName
		}
		lines = append(lines, fmt.Sprintf(
			"message[%d] %s %s: %d registered %s, %d unregistered %s",
			leak.MessageIndex, origin, leak.Field,
			len(leak.Registered), sampleIDs(leak.Registered),
			len(leak.Unregistered), sampleIDs(leak.Unregistered),
		))
	}
	return strings.Join(lines, "; ")
}

// sampleIDs 将标识符列表格式化为最多 maxLeakSamples 个的采样串。
func sampleIDs(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	if len(ids) > maxLeakSamples {
		return "[" + strings.Join(ids[:maxLeakSamples], " ") + " ...]"
	}
	return "[" + strings.Join(ids, " ") + "]"
}
