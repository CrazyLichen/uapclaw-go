package ttse

import (
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent TTSE 日志组件常量。
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

// tipPattern 匹配 TIP 形态：When <condition>: use <capability> to <action>。
// Python: tip_parse.py _TIP_RE（re.IGNORECASE | re.DOTALL）
var tipPattern = regexp.MustCompile(`(?is)^\s*when\s+(.+?)\s*:\s*use\s+(.+?)\s+to\s+(.+?)\s*$`)

// capabilitySkipTokens use-span 前导填充词。
// Python: tip_parse.py _CAPABILITY_SKIP_TOKENS
var capabilitySkipTokens = map[string]bool{
	"the": true, "a": true, "an": true, "skill": true, "tool": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ParseTip 解析 TIP 文本为 (condition, capability, action)。
// Python: tip_parse.py:59-79 parse_tip
func ParseTip(text string) (string, string, string, bool) {
	condition, span, action, ok := splitTip(text)
	if !ok {
		return "", "", "", false
	}
	capability := firstCapabilityToken(span)
	logger.Info(logComponent).
		Str("condition", condition).
		Str("capability", capability).
		Str("span", span).
		Str("action", action).
		Msg("[TTSERail] parse_tip")
	if capability == "" {
		return "", "", "", false
	}
	return condition, capability, action, true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizeTipPunctuation 将全角冒号归一为 ASCII 冒号。
// Python: tip_parse.py:22-24 _normalize_tip_punctuation
func normalizeTipPunctuation(text string) string {
	return strings.ReplaceAll(text, "：", ":")
}

// capabilitySpan 归一 use…to 中间段（去反引号/引号，折叠空白）。
// Python: tip_parse.py:27-30 _capability_span
func capabilitySpan(raw string) string {
	s := strings.NewReplacer("`", "", `"`, "", "'", "").Replace(raw)
	return strings.Join(strings.Fields(s), " ")
}

// firstCapabilityToken 取 use-span 中首个非填充词的能力名。
// Python: tip_parse.py:33-42 _first_capability_token
func firstCapabilityToken(span string) string {
	for _, token := range strings.Fields(span) {
		cleaned := strings.Trim(token, ".,;:()[]{}")
		if cleaned == "" {
			continue
		}
		if capabilitySkipTokens[strings.ToLower(cleaned)] {
			continue
		}
		return cleaned
	}
	return ""
}

// splitTip 切分 TIP 为 condition/span/action。
// Python: tip_parse.py:45-56 _split_tip
func splitTip(text string) (string, string, string, bool) {
	body := normalizeTipPunctuation(strings.TrimSpace(text))
	match := tipPattern.FindStringSubmatch(body)
	if match == nil {
		return "", "", "", false
	}
	condition := strings.Join(strings.Fields(match[1]), " ")
	span := capabilitySpan(match[2])
	action := strings.Join(strings.Fields(match[3]), " ")
	if condition == "" || span == "" || action == "" {
		return "", "", "", false
	}
	return condition, span, action, true
}
