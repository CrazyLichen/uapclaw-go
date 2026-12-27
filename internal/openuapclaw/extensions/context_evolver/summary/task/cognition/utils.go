package cognition

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

var jsonObjectFallbackRe = regexp.MustCompile(`(?s)\{.*\}`)

// ──────────────────────────── 导出函数 ────────────────────────────

// SafeJSONLoads 安全提取并加载 LLM 响应中的 JSON 对象。
// Python: utils.py:12 safe_json_loads
func SafeJSONLoads(response string) map[string]any {
	text := strings.TrimSpace(response)
	if strings.HasPrefix(text, "```json") {
		text = text[7:]
	} else if strings.HasPrefix(text, "```") {
		text = text[3:]
	}
	if strings.HasSuffix(text, "```") {
		text = text[:len(text)-3]
	}
	text = strings.TrimSpace(text)
	var result map[string]any
	if err := json.Unmarshal([]byte(text), &result); err == nil {
		if result == nil {
			return map[string]any{}
		}
		return result
	}
	logger.Warn(logComponent).Str("raw", text).Msg("Failed to parse JSON response. Attempting regex fallback")
	if match := jsonObjectFallbackRe.FindString(text); match != "" {
		if err := json.Unmarshal([]byte(match), &result); err == nil && result != nil {
			return result
		}
	}
	logger.Error(logComponent).Msg("Could not parse valid JSON from response")
	return map[string]any{}
}
