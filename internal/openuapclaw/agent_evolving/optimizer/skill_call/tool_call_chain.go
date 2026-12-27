package skill_call

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ToolChainArgsMaxChars 工具调用参数截断字符数。
	// Python: tool_call_chain.py _TOOL_CHAIN_ARGS_MAX_CHARS
	ToolChainArgsMaxChars = 120
	// ToolChainResultMaxChars 工具结果截断字符数。
	// Python: tool_call_chain.py _TOOL_CHAIN_RESULT_MAX_CHARS
	ToolChainResultMaxChars = 100
)

// ──────────────────────────── 全局变量 ────────────────────────────

// toolChainFailureRe 工具结果失败关键词正则。
// Python: tool_call_chain.py _TOOL_CHAIN_FAILURE_RE
var toolChainFailureRe = regexp.MustCompile(
	`(?i)error|exception|traceback|failed|failure|timeout|timed out` +
		`|errno|connectionerror|oserror|valueerror|typeerror` +
		`|错误|异常|失败|超时`,
)

// toolChainCorrectionRe 用户纠正文本正则。
// Python: tool_call_chain.py _TOOL_CHAIN_CORRECTION_RE
var toolChainCorrectionRe = regexp.MustCompile(
	`(?i)不对|错了|应该|你搞错|纠正|我的意思是|that's wrong|should be|actually`,
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildToolCallChain 构建结构化工具调用链文本。
// maxEvents 缺省 40（对齐 Python max_events=40）。
// Python: optimizer/skill_call/tool_call_chain.py build_tool_call_chain
func BuildToolCallChain(messages []map[string]any, language string, maxEvents ...int) string {
	limit := 40
	if len(maxEvents) > 0 && maxEvents[0] > 0 {
		limit = maxEvents[0]
	}
	if len(messages) == 0 {
		if language == "cn" {
			return "(无执行轨迹)"
		}
		return "(No execution trace)"
	}
	var lines []string
	turn := 0
	for _, message := range messages {
		role := getStrFromMap(message, "role", "")
		if role == "assistant" {
			toolCalls := toolCallsOf(message)
			for _, toolCall := range toolCalls {
				turn++
				if turn > limit {
					break
				}
				name := fmt.Sprint(trajectory.ToolCallName(toolCall))
				if name == "<nil>" || name == "" {
					name = "unknown"
				}
				args := trajectory.ToolCallArguments(toolCall)
				argsStr := formatToolChainArgs(args)
				if runeLen(argsStr) > ToolChainArgsMaxChars {
					argsStr = truncateRunes(argsStr, ToolChainArgsMaxChars) + "..."
				}
				lines = append(lines, fmt.Sprintf("[Turn %d] assistant → %s(%s)", turn, name, argsStr))
			}
		} else if role == "tool" || role == "function" {
			turn++
			if turn > limit {
				break
			}
			toolName := getStrFromMap(message, "name", "")
			if toolName == "" {
				toolName = getStrFromMap(message, "tool_name", "")
			}
			if toolName == "" {
				toolName = "tool"
			}
			status, summary := summarizeToolResult(extractTextFromMessage(message), language)
			lines = append(lines, fmt.Sprintf("[Turn %d] %s → %s: %s", turn, toolName, status, summary))
		} else if role == "user" {
			text := strings.TrimSpace(extractTextFromMessage(message))
			if text != "" && toolChainCorrectionRe.MatchString(text) {
				turn++
				if turn > limit {
					break
				}
				preview := text
				if runeLen(preview) > 150 {
					preview = truncateRunes(preview, 150) + "..."
				}
				tag := "user_correction"
				if language == "cn" {
					tag = "用户纠正"
				}
				lines = append(lines, fmt.Sprintf("[Turn %d] user (%s): %s", turn, tag, preview))
			}
		}
		if turn >= limit {
			break
		}
	}
	if len(lines) == 0 {
		if language == "cn" {
			return "(无工具调用轨迹；参见对话历史)"
		}
		return "(No tool calls; see conversation history)"
	}
	return strings.Join(lines, "\n")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// formatToolChainArgs 把工具调用参数格式化为字符串。
// Python: tool_call_chain.py build_tool_call_chain 内 args 分支
func formatToolChainArgs(args any) string {
	if args == nil {
		return "None"
	}
	switch value := args.(type) {
	case string:
		return value
	case map[string]any, []any:
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Sprint(value)
		}
		return string(encoded)
	default:
		return fmt.Sprint(value)
	}
}

// summarizeToolResult 归一工具结果为 (状态标签, 摘要)。
// Python: tool_call_chain.py _summarize_tool_result
func summarizeToolResult(content, language string) (string, string) {
	text := strings.TrimSpace(content)
	if text == "" {
		if language == "cn" {
			return "空", "(空)"
		}
		return "EMPTY", "(empty)"
	}
	status := "OK"
	if toolChainFailureRe.MatchString(text) {
		if language == "en" {
			status = "FAIL"
		} else {
			status = "失败"
		}
	}
	oneLine := strings.Join(strings.Fields(text), " ")
	if runeLen(oneLine) > ToolChainResultMaxChars {
		oneLine = truncateRunes(oneLine, ToolChainResultMaxChars) + "..."
	}
	return status, oneLine
}
