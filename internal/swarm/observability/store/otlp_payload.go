// OTLP 载荷的读取方式与投影门槛。
// Python: jiuwenswarm/observability/otlp_payload.py 全量。
// 读者只在载荷可解析为严格、有界嵌套的 JSON 且含 resourceSpans 数组时才把
// 解析结果交给 viewer；其余一律按原始字节直达，绝不投影。retention 用同一
// 规则决定分组与分页，因此在此只定义一次，两边共用。
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"regexp"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// MaxJSONNestingDepth 投影允许的最大 JSON 嵌套深度。Python: MAX_JSON_NESTING_DEPTH
const MaxJSONNestingDepth = 256

// MaxSafeInteger JS Number.MAX_SAFE_INTEGER。Python: MAX_SAFE_INTEGER
const MaxSafeInteger = int64(1<<53 - 1)

// decimalBigint 语义：带符号十进制串。Python: _DECIMAL_BIGINT
var decimalBigint = regexp.MustCompile(`^[+-]?[0-9]+$`)

// prefixedBigint 语义：0x/0o/0b 前缀进制串。Python: _PREFIXED_BIGINT
var prefixedBigint = regexp.MustCompile(`^0([xXoObB])([0-9a-zA-Z]+)$`)

// bigintRadix 前缀 → 进制。Python: _BIGINT_RADIX
var bigintRadix = map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}

// ──────────────────────────── 导出函数 ────────────────────────────

// StrictOtlpPayload 解析严格有限 JSON 并校验 OTLP 信封最小形状。
// Python: strict_otlp_payload :29-50。解析失败（含 UTF-8 非法、嵌套超限、
// resourceSpans 缺失或非数组）返回 error。
func StrictOtlpPayload(rawJSON []byte) (map[string]any, error) {
	if err := ValidateJSONNesting(rawJSON); err != nil {
		return nil, err
	}
	var payload map[string]any
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		logPayloadError(err)
		return nil, err
	}
	if payload == nil {
		return nil, errors.New("OTLP record must be a JSON object")
	}
	spans, ok := payload["resourceSpans"]
	if !ok {
		return nil, errors.New("OTLP record resourceSpans must be an array")
	}
	if _, isArray := spans.([]any); !isArray {
		return nil, errors.New("OTLP record resourceSpans must be an array")
	}
	return payload, nil
}

// ParseOtlpPayload 按 StrictOtlpPayload 解析；读者拒收的载荷返回 nil。
// Python: parse_otlp_payload :52-58。
func ParseOtlpPayload(rawJSON []byte) map[string]any {
	payload, err := StrictOtlpPayload(rawJSON)
	if err != nil {
		return nil
	}
	return payload
}

// JsBigint 以 viewer 的 BigInt(value) 方式读一个已解析的 JSON 值。
// Python: js_bigint :60-93。bool 计 0/1；数字必须可积分；字符串去首尾空白、
// 空即 0、十进制可带符号或带 0x/0o/0b 前缀。超出 2^53 的 JSON 数字在 viewer
// 解析器里已丢精度，这里同样经 double 转换。失败返回 0 与 ok=false。
func JsBigint(value any) (int64, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case json.Number:
		// JSON 数字：先按 double 走（Python 先转 float 再积分），保持精度语义一致。
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return 0, false
		}
		if math.Abs(f) <= float64(MaxSafeInteger) && f == math.Trunc(f) {
			return int64(f), true
		}
		return 0, false
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return 0, false
		}
		if math.Abs(v) <= float64(MaxSafeInteger) && v == math.Trunc(v) {
			return int64(v), true
		}
		return 0, false
	case string:
		text := trimSpaceASCII(v)
		if text == "" {
			return 0, true
		}
		if decimalBigint.MatchString(text) {
			n, ok := parseIntExact(text)
			return n, ok
		}
		m := prefixedBigint.FindStringSubmatch(text)
		if m == nil {
			return 0, false
		}
		radix, ok := bigintRadix[m[1][0]]
		if !ok {
			return 0, false
		}
		n, ok := parseIntWithBase(m[2], radix)
		if !ok {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

// Int64AttributeValue 以 viewer 的 readInt64Attribute 方式读 OTLP AnyValue 的
// intValue 分支。Python: int64_attribute_value :95-99。
func Int64AttributeValue(value any) (int64, bool) {
	m, ok := value.(map[string]any)
	if !ok {
		return 0, false
	}
	raw, present := m["intValue"]
	if !present {
		return 0, false
	}
	return JsBigint(raw)
}

// ValidateJSONNesting 不解码、不递归地拒绝过深 JSON 嵌套。
// Python: validate_json_nesting :101-130。开括号计数不超限即通过（C 级计数）；
// 只有可能超限的载荷才做逐字节扫描。
func ValidateJSONNesting(rawJSON []byte) error {
	opens := 0
	for _, b := range rawJSON {
		if b == '[' || b == '{' {
			opens++
		}
	}
	if opens <= MaxJSONNestingDepth {
		return nil
	}
	depth := 0
	inString := false
	escaped := false
	for _, character := range rawJSON {
		if inString {
			if escaped {
				escaped = false
			} else if character == '\\' {
				escaped = true
			} else if character == '"' {
				inString = false
			}
			continue
		}
		switch character {
		case '"':
			inString = true
		case '[', '{':
			depth++
			if depth > MaxJSONNestingDepth {
				return errors.New("JSON nesting depth exceeds projection limit")
			}
		case ']', '}':
			depth--
		}
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trimSpaceASCII 去首尾 ASCII 空白。
func trimSpaceASCII(s string) string {
	start, end := 0, len(s)
	for start < end && isSpaceByte(s[start]) {
		start++
	}
	for end > start && isSpaceByte(s[end-1]) {
		end--
	}
	return s[start:end]
}

// isSpaceByte 空白字节判定。
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// parseIntExact 十进制精确解析（含符号；超 int64 报错）。
func parseIntExact(text string) (int64, bool) {
	neg := false
	body := text
	if len(body) > 0 && (body[0] == '+' || body[0] == '-') {
		neg = body[0] == '-'
		body = body[1:]
	}
	if body == "" {
		return 0, false
	}
	var n int64
	for i := 0; i < len(body); i++ {
		d := body[i]
		if d < '0' || d > '9' {
			return 0, false
		}
		digit := int64(d - '0')
		if n > (int64(1)<<62)/10 {
			return 0, false
		}
		n = n*10 + digit
	}
	if neg {
		n = -n
	}
	return n, true
}

// parseIntWithBase 按进制解析无符号体；超 int64 报错（对齐 Python int() 语义：
// 结果可带符号，但前缀体不携带符号）。
func parseIntWithBase(body string, base int) (int64, bool) {
	if body == "" {
		return 0, false
	}
	var n int64
	for i := 0; i < len(body); i++ {
		d := digitValue(body[i])
		if d < 0 || d >= int64(base) {
			return 0, false
		}
		if n > (int64(1)<<62)/int64(base) {
			return 0, false
		}
		n = n*int64(base) + int64(d)
	}
	return n, true
}

// digitValue 字符 → 数位值。
func digitValue(b byte) int64 {
	switch {
	case b >= '0' && b <= '9':
		return int64(b - '0')
	case b >= 'a' && b <= 'z':
		return int64(b-'a') + 10
	case b >= 'A' && b <= 'Z':
		return int64(b-'A') + 10
	default:
		return -1
	}
}

// logPayloadError 载荷解析失败的错误日志。
func logPayloadError(err error) {
	logger.Error(logComponent).Err(err).Msg("[trajectory] payload decode failed")
}
