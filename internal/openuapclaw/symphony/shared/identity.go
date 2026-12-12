package shared

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// sensitiveParts 敏感键片段（对齐 _SENSITIVE_PARTS）
var sensitiveParts = map[string]bool{"authorization": true, "credential": true, "password": true, "secret": true, "token": true}

// sensitiveFragments 子串级敏感片段（对齐 _is_sensitive_key 的 in 判定）
var sensitiveFragments = []string{"authorization", "credential", "password", "secret", "token"}

// safeKeyFields 安全键字段白名单（对齐 _SAFE_KEY_FIELDS）
var safeKeyFields = map[string]bool{"cache_key": true, "key_type": true, "partition_key": true, "public_key": true, "routing_key": true}

// credentialKeyPrefixes 凭据键前缀（对齐 _CREDENTIAL_KEY_PREFIXES）
var credentialKeyPrefixes = map[string]bool{
	"access": true, "api": true, "consumer": true, "encryption": true,
	"private": true, "secret": true, "signing": true, "subscription": true,
}

// credentialTokenPrefixes 凭据 token 前缀（对齐 _CREDENTIAL_TOKEN_PREFIXES）
var credentialTokenPrefixes = map[string]bool{
	"access": true, "api": true, "auth": true, "bearer": true, "id": true, "refresh": true, "session": true,
}

// safeTokenFields 安全 token 字段（对齐 _SAFE_TOKEN_FIELDS）
var safeTokenFields = map[string]bool{
	"max_tokens": true, "min_tokens": true, "reasoning_token_budget": true,
	"return_token_ids": true, "token_count": true, "tokenizer_name": true,
}

// tokenQuantityParts token 数量语义片段（对齐 _TOKEN_QUANTITY_PARTS）
var tokenQuantityParts = map[string]bool{
	"accepted": true, "cached": true, "completion": true, "generated": true,
	"input": true, "max": true, "min": true, "output": true, "prompt": true,
	"reasoning": true, "rejected": true, "total": true,
}

// endpointFields 端点字段（对齐 _ENDPOINT_FIELDS）
var endpointFields = map[string]bool{"api_base": true, "api_url": true, "base_url": true, "endpoint": true, "endpoint_url": true}

// ──────────────────────────── 全局变量 ────────────────────────────

// camelBoundaryRe camelCase 边界（RE2 无环视：捕获组等价改写）
var camelBoundaryRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// nonAlnumKeyRe 键归一化的非字母数字序列
var nonAlnumKeyRe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

// ──────────────────────────── 导出函数 ────────────────────────────

// SanitizeMetadata 递归移除凭据并以归一化哈希替换端点值。
// 对齐 identity.py:39 sanitize_metadata：token 字段 → 删/白名单/哈希三分支；
// 敏感键 → 删除；key 字段 → 白名单/删除/哈希；端点字段 → endpoint_sha256；其余递归清洗。
func SanitizeMetadata(metadata map[string]any) map[string]any {
	sanitized := map[string]any{}
	for key, value := range metadata {
		textKey := toString(key)
		normalizedKey := NormalizeMetadataKey(textKey)
		if isTokenField(normalizedKey) {
			if normalizedKey == "token" || isCredentialToken(normalizedKey) {
				continue
			}
			if isSafeTokenField(normalizedKey) {
				sanitized[textKey] = sanitizeValue(value)
			} else {
				sanitized[textKey+"_sha256"] = StableMetadataSHA256(value)
			}
			continue
		}
		if isSensitiveKey(normalizedKey) {
			continue
		}
		if isKeyField(normalizedKey) {
			if safeKeyFields[normalizedKey] {
				sanitized[textKey] = sanitizeValue(value)
			} else if isCredentialKey(normalizedKey) {
				continue
			} else {
				sanitized[textKey+"_sha256"] = StableMetadataSHA256(value)
			}
			continue
		}
		if endpointFields[normalizedKey] {
			if value != nil {
				sanitized[textKey+"_sha256"] = EndpointSHA256(toString(value))
			}
			continue
		}
		sanitized[textKey] = sanitizeValue(value)
	}
	return sanitized
}

// StableMetadataSHA256 任意值的确定性 SHA256（对齐 identity.py:63 stable_metadata_sha256：
// ensure_ascii=False + sort_keys + 紧凑分隔符，不可序列化值 str() 兜底）
func StableMetadataSHA256(value any) string {
	serialized := canonicalJSON(value)
	sum := sha256.Sum256([]byte(serialized))
	return hex.EncodeToString(sum[:])
}

// EndpointSHA256 端点值的归一化哈希（对齐 identity.py:67 endpoint_sha256）
func EndpointSHA256(value string) string {
	sum := sha256.Sum256([]byte(NormalizeEndpoint(value)))
	return hex.EncodeToString(sum[:])
}

// NormalizeMetadataKey 键归一化：strip → camel 边界插 _ → 非 [A-Za-z0-9] 序列 → _ → 去首尾 → lower。
// 对齐 identity.py:71 normalize_metadata_key（环视以捕获组等价改写）。
func NormalizeMetadataKey(key string) string {
	withBoundaries := camelBoundaryRe.ReplaceAllString(strings.TrimSpace(key), "${1}_${2}")
	return strings.ToLower(strings.Trim(nonAlnumKeyRe.ReplaceAllString(withBoundaries, "_"), "_"))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sanitizeValue 递归清洗值（对齐 _sanitize_value）
func sanitizeValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return SanitizeMetadata(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeValue(item)
		}
		return out
	default:
		return value
	}
}

// isSensitiveKey 敏感键判定（对齐 _is_sensitive_key：单数化片段命中 + 子串包含）
func isSensitiveKey(normalizedKey string) bool {
	for _, part := range strings.Split(normalizedKey, "_") {
		if part == "" {
			continue
		}
		singular := part
		if strings.HasSuffix(part, "s") {
			singular = part[:len(part)-1]
		}
		if sensitiveParts[singular] {
			return true
		}
		for _, fragment := range sensitiveFragments {
			if strings.Contains(part, fragment) {
				return true
			}
		}
	}
	return false
}

// isKeyField 键字段判定（对齐 _is_key_field）
func isKeyField(normalizedKey string) bool {
	if normalizedKey == "key" || strings.HasSuffix(normalizedKey, "_key") {
		return true
	}
	compact := strings.ReplaceAll(normalizedKey, "_", "")
	for prefix := range credentialKeyPrefixes {
		if compact == prefix+"key" {
			return true
		}
	}
	return false
}

// isCredentialKey 凭据键判定（对齐 _is_credential_key）
func isCredentialKey(normalizedKey string) bool {
	compact := strings.ReplaceAll(normalizedKey, "_", "")
	for prefix := range credentialKeyPrefixes {
		if compact == prefix+"key" {
			return true
		}
	}
	return false
}

// isTokenField token 字段判定（对齐 _is_token_field）
func isTokenField(normalizedKey string) bool {
	for _, part := range strings.Split(normalizedKey, "_") {
		if part != "" && strings.Contains(part, "token") {
			return true
		}
	}
	return false
}

// isCredentialToken 凭据 token 判定（对齐 _is_credential_token）
func isCredentialToken(normalizedKey string) bool {
	compact := strings.ReplaceAll(normalizedKey, "_", "")
	for prefix := range credentialTokenPrefixes {
		if compact == prefix+"token" {
			return true
		}
	}
	parts := strings.Split(normalizedKey, "_")
	for i := 0; i+1 < len(parts); i++ {
		if credentialTokenPrefixes[parts[i]] && (parts[i+1] == "token" || parts[i+1] == "tokens") {
			return true
		}
	}
	return false
}

// isSafeTokenField 安全 token 字段判定（对齐 _is_safe_token_field）
func isSafeTokenField(normalizedKey string) bool {
	if safeTokenFields[normalizedKey] {
		return true
	}
	parts := strings.Split(normalizedKey, "_")
	for _, part := range parts {
		if strings.HasPrefix(part, "tokenizer") {
			return true
		}
	}
	suffixes := []string{
		"_token_budget", "_token_budgets", "_token_count", "_token_counts",
		"_token_ids", "_token_length", "_token_limit",
	}
	for _, suffix := range suffixes {
		if strings.HasSuffix(normalizedKey, suffix) {
			return true
		}
	}
	prefixes := []string{"disable_token_", "enable_token_", "include_token_", "return_token_"}
	for _, prefix := range prefixes {
		if strings.HasPrefix(normalizedKey, prefix) {
			return true
		}
	}
	hasTokens := false
	for _, part := range parts {
		if part == "tokens" {
			hasTokens = true
		}
	}
	if !hasTokens {
		return false
	}
	for _, part := range parts {
		if tokenQuantityParts[part] {
			return true
		}
	}
	return false
}

// NormalizeEndpoint 端点 URL 归一化（对齐 _normalize_endpoint：
// scheme/hostname 小写、默认端口省略、path 去尾斜杠、query 键序排序、保留 blank 值）
func NormalizeEndpoint(value string) string {
	text := strings.TrimSpace(value)
	parsed, err := url.Parse(text)
	if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
		return strings.TrimRight(text, "/")
	}
	scheme := strings.ToLower(parsed.Scheme)
	hostname := strings.ToLower(parsed.Hostname())
	if strings.Contains(hostname, ":") && !strings.HasPrefix(hostname, "[") {
		hostname = "[" + hostname + "]"
	}
	port := parsed.Port()
	if port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		hostname = hostname + ":" + port
	}
	query := ""
	if parsed.RawQuery != "" {
		values, err := url.ParseQuery(parsed.RawQuery)
		if err == nil {
			pairs := make([]string, 0, len(values))
			for k, vs := range values {
				for _, v := range vs {
					pairs = append(pairs, url.QueryEscape(k)+"="+url.QueryEscape(v))
				}
			}
			sort.Strings(pairs)
			query = strings.Join(pairs, "&")
		}
	}
	out := scheme + "://" + hostname
	path := strings.TrimRight(parsed.Path, "/")
	if path != "" {
		out += path
	}
	if query != "" {
		out += "?" + query
	}
	return out
}

// canonicalJSON 键序排序的紧凑 JSON（等价 json.dumps(sort_keys=True, separators=(",",":"), ensure_ascii=False)）
func canonicalJSON(value any) string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			keyJSON, _ := json.Marshal(k)
			b.Write(keyJSON)
			b.WriteByte(':')
			b.WriteString(canonicalJSON(v[k]))
		}
		b.WriteByte('}')
		return b.String()
	case []any:
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(canonicalJSON(item))
		}
		b.WriteByte(']')
		return b.String()
	case string:
		out, _ := json.Marshal(v)
		return string(out)
	case float64:
		// 对齐 Python json.dumps 的浮点表示（repr，非 %f 截断）
		return pythonsem.PyFloatRepr(v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	case int:
		out, _ := json.Marshal(v)
		return string(out)
	default:
		// 对齐 default=str：不可序列化值取字符串表示
		out, _ := json.Marshal(toString(v))
		return string(out)
	}
}

// toString 任意值字符串化（对齐 str()）
func toString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case float64:
		return pythonsem.PyFloatRepr(v)
	case int:
		return strconv.FormatInt(int64(v), 10)
	default:
		out, _ := json.Marshal(v)
		return string(out)
	}
}
