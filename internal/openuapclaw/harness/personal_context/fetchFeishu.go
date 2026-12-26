// Feishu lark-cli 抓取 provider（基建半边：CLI 执行/安装/授权/分页/候选项助手）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/feishu.py:1-1128
// （一比一移植；服务类见 fetchFeishuService.go）。
package personal_context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// feishuCLITimeoutSeconds CLI 单次调用超时。Python: feishu.py:52
const feishuCLITimeoutSeconds = 30.0

// feishuCLIOutputBytes CLI 输出上限（4MiB）。Python: feishu.py:53
const feishuCLIOutputBytes = 4 * 1024 * 1024

// feishuMaxPages 分页上限。Python: feishu.py:51
const feishuMaxPages = 100

// feishuConfigInitURLTimeoutSeconds config init URL 读取超时。Python: feishu.py:54
const feishuConfigInitURLTimeoutSeconds = 60.0

// feishuConfigInitURLHosts 允许的 config init 校验域名。Python: feishu.py:56
var feishuConfigInitURLHosts = []string{"feishu.cn", "larksuite.com"}

// feishuNotConfiguredSubtype 未配置错误子类型。Python: feishu.py:57
const feishuNotConfiguredSubtype = "not_configured"

// feishuLarkCLIInstallSpec npm 钉版安装规格。Python: feishu.py:58
const feishuLarkCLIInstallSpec = "@larksuite/cli@1.0.94"

// feishuLarkCLIInstallTimeout 安装超时（300s）。Python: feishu.py:59
const feishuLarkCLIInstallTimeout = 300.0

// feishuLarkCLIInstallCooldown 安装冷却（300s）。Python: feishu.py:60
const feishuLarkCLIInstallCooldown = 300.0

// feishuMaxContentChars / feishuMaxRawBytes / feishuMaxWikiPathParts / feishuEpoch
// Python: feishu.py:61-64
const (
	feishuMaxContentChars  = 2_000_000
	feishuMaxRawBytes      = 2 * 1024 * 1024
	feishuMaxWikiPathParts = 100
	feishuEpoch            = "1970-01-01T00:00:00Z"
)

// feishuScopeByResource 资源 → 只读 scope。Python: feishu.py:65-73
var feishuScopeByResource = map[string]string{
	"docs":       "docs:document.content:read",
	"search":     "search:docs:read",
	"tasks":      "task:task:read",
	"calendar":   "calendar:calendar.event:read",
	"wiki":       "wiki:node:retrieve",
	"wiki_docs":  "docs:document.content:read",
	"wiki_files": "drive:file:download",
}

// feishuSupportedReadScopes 全量 PCS 只读 scope 集。Python: feishu.py:74 _SUPPORTED_FEISHU_READ_SCOPES
func feishuSupportedReadScopes() []string {
	seen := map[string]bool{}
	scopes := make([]string, 0, len(feishuScopeByResource))
	for _, scope := range feishuScopeByResource {
		if !seen[scope] {
			seen[scope] = true
			scopes = append(scopes, scope)
		}
	}
	// Python: sorted(set(values))
	for i := 1; i < len(scopes); i++ {
		for j := i; j > 0 && scopes[j] < scopes[j-1]; j-- {
			scopes[j], scopes[j-1] = scopes[j-1], scopes[j]
		}
	}
	return scopes
}

// ──────────────────────────── 全局变量 ────────────────────────────

// feishuConfigInitURLPattern 自由文本中的 https URL。Python: feishu.py:55
var feishuConfigInitURLPattern = regexp.MustCompile(`https://[^\s"'<>]+`)

// feishuSensitiveKVPattern 敏感键值对掩码。Python: feishu.py:70-73
var feishuSensitiveKVPattern = regexp.MustCompile(
	`(?i)(access[_-]?token|refresh[_-]?token|authorization|cookie|secret|password|device[_-]?code)\s*[:=]\s*[^,;\s]+`)

// feishuHTMLTagPattern 标题中的 HTML 标签剥离。Python: feishu.py:798
var feishuHTMLTagPattern = regexp.MustCompile(`</?[A-Za-z][^>]*>`)

// feishuInstallGuard / feishuInstallAttempted / feishuInstallLastError / feishuInstallLastAttempt
// 进程级安装状态。Python: feishu.py:296-299
var (
	feishuInstallGuard       sync.Mutex
	feishuInstallAttempted   bool
	feishuInstallLastError   string
	feishuInstallLastAttempt float64
)

// feishuExitError CLI 非零退出（subprocess.CalledProcessError 等价物，终态不 Unwrap）。
type feishuExitError struct {
	// ExitCode 退出码
	ExitCode int
	// Stdout 原始标准输出
	Stdout []byte
	// Stderr 原始标准错误
	Stderr []byte
}

// Error 错误文案。
func (e *feishuExitError) Error() string {
	return fmt.Sprintf("lark-cli command failed with exit code %d", e.ExitCode)
}

// feishuTimeoutError CLI 超时（asyncio.TimeoutError 等价物）。
type feishuTimeoutError struct{}

// Error 错误文案。
func (feishuTimeoutError) Error() string { return "lark-cli command timed out" }

// feishuNotInstalledError CLI 未安装（FileNotFoundError 等价物）。
type feishuNotInstalledError struct{}

// Error 错误文案。
func (feishuNotInstalledError) Error() string {
	return "lark-cli is not installed in the deployment environment"
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// feishuFetchError 抓取执行错误。Python: feishu.py:77-79 _fetch_error
func feishuFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// feishuSafeDetail 错误详情脱敏（URL + 敏感键值 + 换行折叠）。
// Python: feishu.py:81-91 _safe_detail
func feishuSafeDetail(err error) string {
	detail := strings.ReplaceAll(err.Error(), "\r", " ")
	detail = strings.ReplaceAll(detail, "\n", " ")
	detail = githubURLRedactPattern.ReplaceAllString(detail, "<redacted-url>")
	detail = feishuSensitiveKVPattern.ReplaceAllString(detail, "$1=<redacted>")
	if detail == "" {
		return fmt.Sprintf("%T", err)
	}
	if len(detail) > 512 {
		return detail[:512]
	}
	return detail
}

// feishuPayloadData CLI 载荷 data 剥离。Python: feishu.py:93-96 _payload_data
func feishuPayloadData(payload map[string]any) any {
	if data, ok := payload["data"]; ok && data != nil {
		return data
	}
	return payload
}

// feishuContentFromPayload 文档正文提取（content/raw_content/markdown 回退链）。
// Python: feishu.py:98-112 _content_from_payload
func feishuContentFromPayload(payload map[string]any) (map[string]any, any) {
	data := feishuPayloadData(payload)
	if dataMap, ok := data.(map[string]any); ok {
		if document, ok := dataMap["document"].(map[string]any); ok {
			for _, key := range []string{"content", "raw_content", "markdown"} {
				if value, exists := document[key]; exists {
					return document, value
				}
			}
			return document, document
		}
		for _, key := range []string{"content", "raw_content", "markdown"} {
			if value, exists := dataMap[key]; exists {
				return dataMap, value
			}
		}
		return dataMap, dataMap
	}
	return payload, data
}

// feishuAsObject 响应必须是对象。Python: feishu.py:114-118 _as_object
func feishuAsObject(value any, name string) (map[string]any, error) {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil, feishuFetchError(fmt.Sprintf("Feishu %s response is not an object", name), nil)
	}
	return typed, nil
}

// feishuAsItems 列表响应提取（items/docs/documents/tasks/events/nodes/results 键回退）。
// Python: feishu.py:120-141 _as_items
func feishuAsItems(payload any, name string) ([]map[string]any, error) {
	var values []any
	switch typed := payload.(type) {
	case []any:
		values = typed
	case map[string]any:
		data := feishuPayloadData(typed)
		switch nested := data.(type) {
		case []any:
			values = nested
		case map[string]any:
			for _, key := range []string{"items", "docs", "documents", "tasks", "events", "nodes", "results"} {
				if candidate, ok := nested[key].([]any); ok {
					values = candidate
					break
				}
			}
			if values == nil {
				return []map[string]any{}, nil
			}
		default:
			return []map[string]any{}, nil
		}
	default:
		return nil, feishuFetchError(fmt.Sprintf("Feishu %s response has invalid items", name), nil)
	}
	result := make([]map[string]any, 0, len(values))
	for _, item := range values {
		if object, ok := item.(map[string]any); ok {
			result = append(result, object)
		}
	}
	return result, nil
}

// feishuPageToken 分页令牌提取。Python: feishu.py:143-149 _page_token
func feishuPageToken(payload map[string]any) string {
	data := feishuPayloadData(payload)
	dataMap, ok := data.(map[string]any)
	if !ok {
		return ""
	}
	token := firstNonEmptyString(dataMap["page_token"], dataMap["next_page_token"], dataMap["nextPageToken"])
	return strings.TrimSpace(token)
}

// feishuParseCLIIJSON CLI 输出 JSON 解析（嵌入 JSON 容错扫描）。
// Python: feishu.py:151-169 _parse_cli_json
func feishuParseCLIJSON(stdout string) (any, error) {
	text := strings.TrimSpace(stdout)
	var value any
	if err := json.Unmarshal([]byte(text), &value); err == nil {
		return value, nil
	}
	// 找首个 { 或 [ 起始的完整 JSON 子串
	for index, char := range text {
		if char != '[' && char != '{' {
			continue
		}
		if candidate := feishuRawDecode(text[index:]); candidate != nil {
			return candidate, nil
		}
	}
	return nil, feishuFetchError("lark-cli did not return JSON", nil)
}

// feishuRawDecode 从 s 起点解码一个完整 JSON 值（JSONDecoder.raw_decode 等价）。
func feishuRawDecode(s string) any {
	decoder := json.NewDecoder(strings.NewReader(s))
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	return value
}

// feishuSafeCLIOutput CLI 输出脱敏。Python: feishu.py:171-181 _safe_cli_output
func feishuSafeCLIOutput(value string) string {
	compact := strings.Join(strings.Fields(value), " ")
	compact = githubURLRedactPattern.ReplaceAllString(compact, "<redacted-url>")
	compact = feishuSensitiveKVPattern.ReplaceAllString(compact, "$1=<redacted>")
	if len(compact) > 512 {
		return compact[:512]
	}
	return compact
}

// feishuCLIErrorMessage 错误文案提取。Python: feishu.py:183-198 _cli_error_message
func feishuCLIErrorMessage(stdout string, stderr string) string {
	raw := stdout
	if raw == "" {
		raw = stderr
	}
	value, err := feishuParseCLIJSON(raw)
	if err != nil {
		if raw == "" {
			raw = "lark-cli command failed"
		}
		return feishuSafeCLIOutput(raw)
	}
	if object, ok := value.(map[string]any); ok {
		if errorObj, ok := object["error"].(map[string]any); ok {
			message := firstNonEmptyString(errorObj["message"], errorObj["hint"])
			if strings.TrimSpace(message) != "" {
				return feishuSafeCLIOutput(message)
			}
		}
		message := firstNonEmptyString(object["message"], object["msg"])
		if strings.TrimSpace(message) != "" {
			return feishuSafeCLIOutput(message)
		}
	}
	if raw == "" {
		raw = "lark-cli command failed"
	}
	return feishuSafeCLIOutput(raw)
}

// feishuCLIErrorSubtype 结构化错误子类型。Python: feishu.py:200-208 _cli_error_subtype
func feishuCLIErrorSubtype(payload any) string {
	if object, ok := payload.(map[string]any); ok {
		if errorObj, ok := object["error"].(map[string]any); ok {
			if subtype, ok := errorObj["subtype"].(string); ok && strings.TrimSpace(subtype) != "" {
				return strings.TrimSpace(subtype)
			}
		}
	}
	return ""
}

// feishuDecodedProcessOutput 子进程输出解码。Python: feishu.py:210-214
func feishuDecodedProcessOutput(value []byte) string {
	if value == nil {
		return ""
	}
	return string(value)
}

// feishuStructuredCLIRetryReason 结构化输出中的瞬态分类。
// Python: feishu.py:216-248 _structured_cli_retry_reason
func feishuStructuredCLIRetryReason(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if key == "status" || key == "status_code" || key == "code" {
				if number, ok := nested.(float64); ok && number == float64(int(number)) {
					if reason := RetryReasonFromHTTPStatus(int(number)); reason != "" {
						return reason
					}
				}
				if text, ok := nested.(string); ok {
					normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(text)), "-", "_")
					normalized = strings.ReplaceAll(normalized, " ", "_")
					if isAllDigits(normalized) {
						if reason := RetryReasonFromHTTPStatus(atoiSafe(normalized)); reason != "" {
							return reason
						}
					}
					switch normalized {
					case "rate_limited", "server_error", "service_unavailable",
						"temporarily_unavailable", "upstream_timeout", "upstream_unavailable":
						return "cli_transient"
					}
				}
			}
			if reason := feishuStructuredCLIRetryReason(nested); reason != "" {
				return reason
			}
		}
	case []any:
		for _, nested := range typed {
			if reason := feishuStructuredCLIRetryReason(nested); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// atoiSafe 全数字转 int。
func atoiSafe(value string) int {
	result := 0
	for _, c := range value {
		result = result*10 + int(c-'0')
	}
	return result
}

// feishuCLIRetryReason CLI 错误重试分类。Python: feishu.py:250-278 _lark_cli_retry_reason
func feishuCLIRetryReason(err error) string {
	if reason := ClassifyTransportError(err); reason != "" {
		return reason
	}
	if reason := ClassifyPayloadError(err); reason != "" {
		return reason
	}
	// OSError 瞬态 errno（EAGAIN/EBUSY/ECONNABORTED/ECONNREFUSED/ECONNRESET/ETIMEDOUT）
	if root := RootProviderError(err); root != nil {
		if os.IsPermission(root) || root == io.EOF || root == io.ErrUnexpectedEOF {
			if root == io.EOF || root == io.ErrUnexpectedEOF {
				return ""
			}
		}
		var errno syscall.Errno
		if errorsAs(root, &errno) {
			switch errno {
			case syscall.EAGAIN, syscall.EBUSY, syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ETIMEDOUT:
				return "cli_transient"
			}
		}
	}
	var exitErr *feishuExitError
	if errorsAs(err, &exitErr) {
		for _, raw := range [][]byte{exitErr.Stdout, exitErr.Stderr} {
			text := strings.TrimSpace(feishuDecodedProcessOutput(raw))
			if text == "" {
				continue
			}
			var payload any
			if jsonErr := json.Unmarshal([]byte(text), &payload); jsonErr != nil {
				continue
			}
			if reason := feishuStructuredCLIRetryReason(payload); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// errorsAs errors.As 薄包装（可读性）。
func errorsAs(err error, target any) bool {
	if err == nil {
		return false
	}
	return errors.As(err, target)
}

// feishuCoerceError 异常收敛为 BaseError。Python: feishu.py:280-294 _coerce_lark_cli_error
func feishuCoerceError(err error) error {
	if baseErr, ok := err.(*exception.BaseError); ok {
		return baseErr
	}
	if _, ok := err.(feishuTimeoutError); ok {
		return feishuFetchError("lark-cli command timed out", err)
	}
	if _, ok := err.(feishuNotInstalledError); ok {
		return feishuFetchError("lark-cli is not installed in the deployment environment", err)
	}
	var exitErr *feishuExitError
	if errorsAs(err, &exitErr) {
		return feishuFetchError(
			feishuCLIErrorMessage(feishuDecodedProcessOutput(exitErr.Stdout), feishuDecodedProcessOutput(exitErr.Stderr)), err)
	}
	if _, ok := err.(*exec.Error); ok {
		return feishuFetchError("lark-cli could not be started", err)
	}
	if os.IsPermission(err) || isOSError(err) {
		return feishuFetchError("lark-cli could not be started", err)
	}
	return feishuFetchError("lark-cli read failed", err)
}

// isOSError 底层 syscall 错误判定（OSError 等价）。
func isOSError(err error) bool {
	if _, ok := err.(*os.PathError); ok {
		return true
	}
	var errno syscall.Errno
	return errorsAs(err, &errno)
}

// ensureLarkCliInstalled 缺失时经 npm 钉版自动安装（进程一次 + 冷却）。
// Python: feishu.py:302-360 _ensure_lark_cli_installed
func ensureLarkCliInstalled() error {
	feishuInstallGuard.Lock()
	if feishuInstallAttempted {
		if time.Now().UnixNano()/int64(time.Millisecond)-int64(feishuInstallLastAttempt*1000) >= int64(feishuLarkCLIInstallCooldown*1000) {
			feishuInstallAttempted = false
		} else {
			lastError := feishuInstallLastError
			feishuInstallGuard.Unlock()
			if lastError != "" {
				return feishuFetchError(fmt.Sprintf("lark-cli is not installed; automatic install failed: %s", lastError), nil)
			}
			return nil
		}
	}
	feishuInstallAttempted = true
	feishuInstallLastAttempt = float64(time.Now().UnixNano()) / 1e9
	feishuInstallLastError = ""
	feishuInstallGuard.Unlock()

	if _, err := exec.LookPath("lark-cli"); err == nil {
		return nil
	}
	npmBinary, err := exec.LookPath("npm")
	if err != nil {
		if npmBinaryCmd, cmdErr := exec.LookPath("npm.cmd"); cmdErr == nil {
			npmBinary = npmBinaryCmd
		} else {
			feishuInstallGuard.Lock()
			feishuInstallLastError = "npm is not installed in the deployment environment"
			feishuInstallGuard.Unlock()
			return feishuFetchError("npm is not installed; cannot auto-install lark-cli", nil)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), feishuLarkCLIInstallTimeout*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, npmBinary, "install", "-g", feishuLarkCLIInstallSpec)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if runErr := command.Run(); runErr != nil {
		detail := feishuSafeCLIOutput(stderr.String())
		if detail == "" {
			detail = feishuSafeCLIOutput(stdout.String())
		}
		if detail == "" {
			detail = "npm install failed"
		}
		if ctx.Err() == context.DeadlineExceeded {
			feishuInstallGuard.Lock()
			feishuInstallLastError = "npm install timed out"
			feishuInstallGuard.Unlock()
			return feishuFetchError("lark-cli auto-install timed out", runErr)
		}
		feishuInstallGuard.Lock()
		feishuInstallLastError = detail
		feishuInstallGuard.Unlock()
		return feishuFetchError(fmt.Sprintf("lark-cli auto-install failed: %s", detail), runErr)
	}
	return nil
}

// feishuRunCLIOnce 单次 CLI 调用。Python: feishu.py:362-405 _run_lark_cli_once
func feishuRunCLIOnce(ctx context.Context, argv []string, timeoutSeconds float64, cwd string) (string, string, error) {
	binary, err := exec.LookPath("lark-cli")
	if err != nil {
		if installErr := ensureLarkCliInstalled(); installErr != nil {
			return "", "", installErr
		}
		binary, err = exec.LookPath("lark-cli")
		if err != nil {
			return "", "", feishuNotInstalledError{}
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds*float64(time.Second)))
	defer cancel()
	command := exec.CommandContext(runCtx, binary, argv...)
	if cwd != "" {
		command.Dir = cwd
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	runErr := command.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		_ = command.Process.Kill()
		return "", "", feishuTimeoutError{}
	}
	stdoutText := stdout.String()
	stderrText := stderr.String()
	if len(stdoutText) > feishuCLIOutputBytes || len(stderrText) > feishuCLIOutputBytes {
		return "", "", feishuFetchError("lark-cli output exceeds the size limit", nil)
	}
	if runErr != nil {
		exitCode := 1
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		}
		return "", "", &feishuExitError{ExitCode: exitCode, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	}
	return stdoutText, stderrText, nil
}

// feishuRunCLI CLI 调用（异常收敛）。Python: feishu.py:407-413 _run_lark_cli
func feishuRunCLI(ctx context.Context, argv []string, timeoutSeconds float64, cwd string) (string, string, error) {
	stdout, stderr, err := feishuRunCLIOnce(ctx, argv, timeoutSeconds, cwd)
	if err != nil {
		return "", "", feishuCoerceError(err)
	}
	return stdout, stderr, nil
}

// feishuRunCLIRead CLI 读调用（带重试预算）。Python: feishu.py:416-428 _run_lark_cli_read
func feishuRunCLIRead(ctx context.Context, argv []string, timeoutSeconds float64, cwd string) (string, string, error) {
	result, err := RetryProviderRead(func() (any, error) {
		stdout, stderr, runErr := feishuRunCLIOnce(ctx, argv, timeoutSeconds, cwd)
		if runErr != nil {
			return nil, runErr
		}
		return []string{stdout, stderr}, nil
	}, RetryReadOptions{
		Provider:      "feishu",
		OperationName: "cli_read",
		Classify:      feishuCLIRetryReason,
	})
	if err != nil {
		return "", "", feishuCoerceError(err)
	}
	pair := result.([]string)
	return pair[0], pair[1], nil
}

// feishuRunCLIReadJSON CLI 读 + JSON 解析（带重试）。Python: feishu.py:430-444
func feishuRunCLIReadJSON(ctx context.Context, argv []string, timeoutSeconds float64) (any, error) {
	result, err := RetryProviderRead(func() (any, error) {
		stdout, _, runErr := feishuRunCLIOnce(ctx, argv, timeoutSeconds, "")
		if runErr != nil {
			return nil, runErr
		}
		parsed, parseErr := feishuParseCLIJSON(stdout)
		if parseErr != nil {
			return nil, parseErr
		}
		return parsed, nil
	}, RetryReadOptions{
		Provider:      "feishu",
		OperationName: "cli_json_read",
		Classify:      feishuCLIRetryReason,
	})
	if err != nil {
		return nil, feishuCoerceError(err)
	}
	return result, nil
}

// feishuRunCLIJSON 无重试 JSON 读。Python: feishu.py:446-448 _run_lark_cli_json_without_retry
func feishuRunCLIJSONWithoutRetry(ctx context.Context, argv []string, timeoutSeconds float64) (any, error) {
	stdout, _, err := feishuRunCLI(ctx, argv, timeoutSeconds, "")
	if err != nil {
		return nil, err
	}
	return feishuParseCLIJSON(stdout)
}

// feishuCLIArgs CLI 参数尾部追加（--as user --format json）。Python: feishu.py:455-457
func feishuCLIArgs(parts ...string) []string {
	return append(append([]string{}, parts...), "--as", "user", "--format", "json")
}

// feishuUserAuthStatus CLI 身份状态解析。Python: feishu.py:459-476 _user_auth_status
func feishuUserAuthStatus(payload any) (bool, map[string]bool) {
	object, ok := payload.(map[string]any)
	if !ok {
		return false, map[string]bool{}
	}
	user := object
	if identities, ok := object["identities"].(map[string]any); ok {
		if nested, ok := identities["user"].(map[string]any); ok {
			user = nested
		}
	}
	tokenStatus, _ := user["tokenStatus"].(string)
	ready := user["available"] == true && (tokenStatus == "valid" || tokenStatus == "needs_refresh")
	granted := map[string]bool{}
	if rawScope, ok := user["scope"].(string); ok {
		for _, item := range strings.Fields(rawScope) {
			granted[item] = true
		}
	} else if rawScopes, ok := user["scope"].([]any); ok {
		for _, item := range rawScopes {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				granted[text] = true
			}
		}
	}
	return ready, granted
}

// feishuRequiredScopesForService 服务配置 → 所需 scope 集。
// Python: feishu.py:478-497 _required_scopes_for_service
func feishuRequiredScopesForService(config *PersonalContextFetchServiceConfig) []string {
	mode := strings.ToLower(candidateString(config.Source, "mode"))
	if mode == "wiki_space" {
		return sortedStringSet(map[string]struct{}{
			feishuScopeByResource["wiki"]:      {},
			feishuScopeByResource["wiki_docs"]: {},
		})
	}
	resources, ok := config.Source["resources"].([]any)
	if !ok {
		return nil
	}
	resultSet := map[string]struct{}{}
	for _, resource := range resources {
		normalized := strings.ToLower(fmt.Sprintf("%v", resource))
		if scope, known := feishuScopeByResource[normalized]; known {
			resultSet[scope] = struct{}{}
		}
	}
	// docs 资源且未配置 document_ids → 追加 search scope
	for _, resource := range resources {
		if strings.ToLower(fmt.Sprintf("%v", resource)) == "docs" {
			if _, hasDocIDs := config.Source["document_ids"]; !hasDocIDs {
				resultSet[feishuScopeByResource["search"]] = struct{}{}
			}
			break
		}
	}
	return sortedStringSet(resultSet)
}

// FeishuRequiredScopesForConfig 完整配置 → 跨 feishu 服务 scope 并集。
// Python: feishu.py:499-507 required_scopes_for_config（Core 授权面 Task 7 消费）
func FeishuRequiredScopesForConfig(config *PersonalContextConfig) []string {
	resultSet := map[string]struct{}{}
	for index := range config.FetchServices {
		service := &config.FetchServices[index]
		if service.Provider == "feishu" {
			for _, scope := range feishuRequiredScopesForService(service) {
				resultSet[scope] = struct{}{}
			}
		}
	}
	return sortedStringSet(resultSet)
}

// feishuAuthStatus 探测 CLI 身份。返回 (ready, granted, configured)。
// Python: feishu.py:515-536 _lark_cli_auth_status
func feishuAuthStatus(ctx context.Context, requiredScopes []string) (bool, map[string]bool, bool, error) {
	payload, err := feishuRunCLIReadJSON(ctx, []string{"auth", "status", "--json", "--verify"}, feishuCLITimeoutSeconds)
	if err != nil {
		// 非零退出时从 cause（feishuExitError）恢复 subtype 做 not_configured 识别
		var exitErr *feishuExitError
		if errorsAs(err, &exitErr) {
			raw := feishuDecodedProcessOutput(exitErr.Stdout)
			if raw == "" {
				raw = feishuDecodedProcessOutput(exitErr.Stderr)
			}
			if parsed, parseErr := feishuParseCLIJSON(raw); parseErr == nil {
				if feishuCLIErrorSubtype(parsed) == feishuNotConfiguredSubtype {
					return false, map[string]bool{}, false, nil
				}
			}
		}
		return false, nil, false, err
	}
	if object, ok := payload.(map[string]any); ok && object["ok"] == false {
		if feishuCLIErrorSubtype(payload) == feishuNotConfiguredSubtype {
			return false, map[string]bool{}, false, nil
		}
		return false, nil, false, feishuFetchError(
			fmt.Sprintf("lark-cli auth status failed: %s", feishuCLIErrorMessage(jsonEncodeCompact(payload), "")), nil)
	}
	ready, granted := feishuUserAuthStatus(payload)
	allRequired := true
	for _, scope := range requiredScopes {
		if !granted[scope] {
			allRequired = false
			break
		}
	}
	return ready && allRequired, granted, true, nil
}

// jsonEncodeCompact 紧凑 JSON 编码（错误文案场景）。
func jsonEncodeCompact(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%#v", value)
	}
	return string(encoded)
}

// feishuBeginAuthorization 启动设备码授权。
// Python: feishu.py:538-562 _lark_cli_begin_authorization
func feishuBeginAuthorization(ctx context.Context, requiredScopes []string) (string, string, string, error) {
	if len(requiredScopes) == 0 {
		return "", "", "", feishuFetchError("no Feishu read scope is required by the current configuration", nil)
	}
	payload, err := feishuRunCLIJSONWithoutRetry(ctx,
		[]string{"auth", "login", "--scope", strings.Join(requiredScopes, " "), "--no-wait", "--json"},
		feishuCLITimeoutSeconds)
	if err != nil {
		return "", "", "", err
	}
	if _, ok := payload.(map[string]any); !ok {
		return "", "", "", feishuFetchError("lark-cli authorization response is invalid", nil)
	}
	deviceCode := feishuFindNestedText(payload, "device_code")
	verificationURL := feishuFindNestedText(payload, "verification_url")
	if deviceCode == "" || verificationURL == "" {
		return "", "", "", feishuFetchError("lark-cli authorization response is missing a valid verification URL", nil)
	}
	parsed, parseErr := url.Parse(verificationURL)
	if parseErr != nil || parsed.Scheme != "https" {
		return "", "", "", feishuFetchError("lark-cli authorization response is missing a valid verification URL", nil)
	}
	now := time.Now().UTC()
	if expiresRaw := feishuFindNestedText(payload, "expires_at"); expiresRaw != "" {
		if expiresAt, err := time.Parse(time.RFC3339, strings.Replace(expiresRaw, "Z", "+00:00", 1)); err == nil {
			return deviceCode, verificationURL, githubFormatCandidateTime(expiresAt), nil
		}
		return deviceCode, verificationURL, githubFormatCandidateTime(now.Add(10 * time.Minute)), nil
	}
	expiresIn := feishuFindNestedNumber(payload, "expires_in")
	if expiresIn <= 0 {
		expiresIn = 600
	}
	seconds := time.Duration(expiresIn) * time.Second
	if seconds < time.Second {
		seconds = time.Second
	}
	return deviceCode, verificationURL, githubFormatCandidateTime(now.Add(seconds)), nil
}

// feishuFinishAuthorization 完成设备码授权。Python: feishu.py:564-566
func feishuFinishAuthorization(ctx context.Context, deviceCode string, timeoutSeconds float64) error {
	_, _, err := feishuRunCLI(ctx, []string{"auth", "login", "--device-code", deviceCode}, timeoutSeconds, "")
	return err
}

// feishuExtractConfigInitURL 从自由文本挑 feishu/lark 校验 URL。
// Python: feishu.py:568-577 _extract_config_init_url
func feishuExtractConfigInitURL(text string) string {
	for _, match := range feishuConfigInitURLPattern.FindAllString(text, -1) {
		urlText := strings.TrimRight(match, ".,);]")
		host := ""
		parsed, err := url.Parse(urlText)
		if err == nil && parsed.Hostname() != "" {
			host = strings.ToLower(parsed.Hostname())
		}
		for _, allowed := range feishuConfigInitURLHosts {
			if host == allowed || strings.HasSuffix(host, "."+allowed) {
				return urlText
			}
		}
	}
	return ""
}

// feishuReadConfigInitURL 从合并输出流读取校验 URL。
// Python: feishu.py:579-600 _read_config_init_url
func feishuReadConfigInitURL(stdout io.ReadCloser) (string, error) {
	if stdout == nil {
		return "", feishuFetchError("lark-cli config init output is unavailable", nil)
	}
	var buffer strings.Builder
	buf := make([]byte, 4096)
	for {
		deadline := time.After(feishuConfigInitURLTimeoutSeconds * time.Second)
		readCh := make(chan struct {
			n   int
			err error
		}, 1)
		go func() {
			n, err := stdout.Read(buf)
			readCh <- struct {
				n   int
				err error
			}{n, err}
		}()
		var n int
		var readErr error
		select {
		case result := <-readCh:
			n, readErr = result.n, result.err
		case <-deadline:
			return "", feishuFetchError("lark-cli config init did not provide a verification URL in time", nil)
		}
		if readErr != nil {
			text := buffer.String()
			detail := ""
			if strings.TrimSpace(text) != "" {
				detail = feishuCLIErrorMessage(text, "")
			}
			if detail == "" {
				detail = "lark-cli config init exited without a verification URL"
			}
			return "", feishuFetchError(detail, nil)
		}
		buffer.Write(buf[:n])
		text := buffer.String()
		if len(text) > feishuCLIOutputBytes {
			tailBytes := feishuCLIOutputBytes / 2
			text = text[len(text)-tailBytes:]
			buffer.Reset()
			buffer.WriteString(text)
		}
		if url := feishuExtractConfigInitURL(text); url != "" {
			return url, nil
		}
	}
}

// feishuBeginConfigInit 启动 config init 进程并捕获校验 URL。
// Python: feishu.py:602-631 _lark_cli_begin_config_init
func feishuBeginConfigInit(ctx context.Context) (*exec.Cmd, io.ReadCloser, string, error) {
	binary, err := exec.LookPath("lark-cli")
	if err != nil {
		if installErr := ensureLarkCliInstalled(); installErr != nil {
			return nil, nil, "", installErr
		}
		binary, err = exec.LookPath("lark-cli")
		if err != nil {
			return nil, nil, "", feishuNotInstalledError{}
		}
	}
	command := exec.CommandContext(ctx, binary, "config", "init", "--new")
	// Python stderr=STDOUT 合并成单流读取 → Go 用 os.Pipe 同款合并
	pipeReader, pipeWriter, pipeErr := os.Pipe()
	if pipeErr != nil {
		return nil, nil, "", feishuFetchError("lark-cli config init output is unavailable", pipeErr)
	}
	command.Stdout = pipeWriter
	command.Stderr = pipeWriter
	if startErr := command.Start(); startErr != nil {
		_ = pipeReader.Close()
		_ = pipeWriter.Close()
		return nil, nil, "", feishuCoerceError(startErr)
	}
	url, readErr := feishuReadConfigInitURL(pipeReader)
	if readErr != nil {
		_ = command.Process.Kill()
		_ = pipeReader.Close()
		_ = pipeWriter.Close()
		return nil, nil, "", readErr
	}
	return command, pipeReader, url, nil
}

// feishuFinishConfigInit 等待用户驱动的 config init 收尾。
// Python: feishu.py:633-649 _lark_cli_finish_config_init
func feishuFinishConfigInit(command *exec.Cmd, stdout io.ReadCloser, timeoutSeconds float64) error {
	done := make(chan error, 1)
	go func() {
		_, _ = io.Copy(io.Discard, stdout)
		done <- command.Wait()
	}()
	select {
	case waitErr := <-done:
		if waitErr == nil {
			return nil
		}
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			detail := feishuCLIErrorMessage(fmt.Sprintf("{\"error\": {\"message\": \"exit %d\"}}", exitErr.ExitCode()), "")
			return feishuFetchError(fmt.Sprintf("lark-cli config init failed: %s", detail), waitErr)
		}
		return feishuFetchError("lark-cli config init failed", waitErr)
	case <-time.After(time.Duration(timeoutSeconds * float64(time.Second))):
		_ = command.Process.Kill()
		return feishuFetchError("lark-cli config init timed out", nil)
	}
}

// feishuFindNestedText 递归查找文本字段。Python: feishu.py:651-666
func feishuFindNestedText(value any, key string) string {
	switch typed := value.(type) {
	case map[string]any:
		if current, ok := typed[key].(string); ok && strings.TrimSpace(current) != "" {
			return strings.TrimSpace(current)
		}
		for _, nested := range typed {
			if found := feishuFindNestedText(nested, key); found != "" {
				return found
			}
		}
	case []any:
		for _, nested := range typed {
			if found := feishuFindNestedText(nested, key); found != "" {
				return found
			}
		}
	}
	return ""
}

// feishuFindNestedNumber 递归查找数字字段。Python: feishu.py:668-683
func feishuFindNestedNumber(value any, key string) float64 {
	switch typed := value.(type) {
	case map[string]any:
		if current, ok := typed[key].(float64); ok {
			return current
		}
		for _, nested := range typed {
			if found := feishuFindNestedNumber(nested, key); found != 0 {
				return found
			}
		}
	case []any:
		for _, nested := range typed {
			if found := feishuFindNestedNumber(nested, key); found != 0 {
				return found
			}
		}
	}
	return 0
}

// feishuEnsureAuthorized 授权守卫（未授权/缺 scope → 明确报错）。
// Python: feishu.py:685-693 _ensure_lark_cli_authorized
func feishuEnsureAuthorized(ctx context.Context, config *PersonalContextFetchServiceConfig) error {
	required := feishuRequiredScopesForService(config)
	ready, granted, _, err := feishuAuthStatus(ctx, required)
	if err != nil {
		return err
	}
	if !ready {
		if len(granted) == 0 {
			return feishuFetchError("Feishu lark-cli user authorization is required; call authorize_provider", nil)
		}
		missing := map[string]struct{}{}
		for _, scope := range required {
			if !granted[scope] {
				missing[scope] = struct{}{}
			}
		}
		return feishuFetchError(fmt.Sprintf("Feishu lark-cli authorization lacks required scopes: %s",
			strings.Join(sortedStringSet(missing), ", ")), nil)
	}
	return nil
}

// feishuPagedCLI 分页 CLI 读（token 去重 + 页数预算）。
// Python: feishu.py:695-720 _paged_lark_cli
func feishuPagedCLI(ctx context.Context, argv []string, pageTokenFlag string, name string) ([]map[string]any, error) {
	result := make([]map[string]any, 0)
	nextArgs := append([]string{}, argv...)
	seenTokens := map[string]bool{}
	for page := 0; page < feishuMaxPages; page++ {
		payload, err := feishuRunCLIReadJSON(ctx, nextArgs, feishuCLITimeoutSeconds)
		if err != nil {
			return nil, err
		}
		object, ok := payload.(map[string]any)
		if !ok {
			return nil, feishuFetchError(fmt.Sprintf("Feishu %s response is not an object", name), nil)
		}
		pageItems, err := feishuAsItems(object, name)
		if err != nil {
			return nil, err
		}
		if len(pageItems) == 0 {
			return result, nil
		}
		result = append(result, pageItems...)
		token := feishuPageToken(object)
		if token == "" {
			return result, nil
		}
		if seenTokens[token] {
			return nil, feishuFetchError(fmt.Sprintf("Feishu %s pagination token did not advance", name), nil)
		}
		seenTokens[token] = true
		nextArgs = append(append([]string{}, argv...), pageTokenFlag, token)
	}
	return nil, feishuFetchError(fmt.Sprintf("Feishu %s pagination exceeds the page limit", name), nil)
}

// feishuString 多键字符串读取。Python: feishu.py:722-733 _string
func feishuString(value any, keys ...string) string {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range keys {
			item, ok := typed[key]
			if !ok {
				continue
			}
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
			if number, ok := item.(float64); ok {
				return fmt.Sprintf("%v", number)
			}
		}
	case string:
		if strings.TrimSpace(typed) != "" {
			return strings.TrimSpace(typed)
		}
	}
	return ""
}

// feishuStableIdentifier 稳定标识（键缺失回退哈希）。Python: feishu.py:735-741
func feishuStableIdentifier(item map[string]any, fallback string, keys ...string) string {
	if identifier := feishuString(item, keys...); identifier != "" {
		return identifier
	}
	sum := sha256.Sum256([]byte(feishuCanonicalJSON(item)))
	return fmt.Sprintf("%s:%s", fallback, hex.EncodeToString(sum[:])[:16])
}

// feishuCanonicalJSON 紧凑规范 JSON。Python: feishu.py:743-748
func feishuCanonicalJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%#v", value)
	}
	return string(encoded)
}

// feishuRevision 修订提取（键链 → 内容哈希）。Python: feishu.py:750-767
func feishuRevision(item map[string]any, content string) string {
	for _, key := range []string{
		"revision_id", "revision", "version", "version_token", "update_time",
		"updated_at", "updated_time", "modify_time", "modified_time", "last_update_time",
	} {
		if value := feishuString(item, key); value != "" {
			return value
		}
	}
	source := content
	if source == "" {
		source = feishuCanonicalJSON(item)
	}
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

// feishuTitle 标题多键读取。Python: feishu.py:769-771
func feishuTitle(item map[string]any, fallback string) string {
	if title := feishuString(item, "title", "name", "summary", "subject", "title_highlighted"); title != "" {
		return title
	}
	return fallback
}

// feishuSearchHitTitle 搜索命中标题（HTML 标签剥离）。
// Python: feishu.py:773-785 _search_hit_title
func feishuSearchHitTitle(value map[string]any) string {
	title := feishuString(value, "title_highlighted", "title", "name")
	if title == "" {
		return ""
	}
	stripped := strings.TrimSpace(feishuHTMLTagPattern.ReplaceAllString(title, ""))
	return stripped
}

// feishuOriginalRef 原始引用多键读取。Python: feishu.py:787-789
func feishuOriginalRef(item map[string]any, fallback string) string {
	if ref := feishuString(item, "url", "link", "html_url", "web_url", "html_link"); ref != "" {
		return ref
	}
	return fallback
}

// feishuMarkdown 递归 markdown 归一。Python: feishu.py:791-808 _markdown
func feishuMarkdown(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.ReplaceAll(strings.ReplaceAll(typed, "\r\n", "\n"), "\r", "\n")
	case float64:
		return fmt.Sprintf("%v", typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			part := feishuMarkdown(item)
			if part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if text := feishuString(typed, "text", "content", "plain_text", "markdown", "description", "notes"); text != "" {
			return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		}
		for _, key := range []string{"elements", "children", "blocks", "paragraphs", "items", "content"} {
			if nested, ok := typed[key]; ok {
				switch nested.(type) {
				case []any, map[string]any:
					return feishuMarkdown(nested)
				}
			}
		}
		return ""
	default:
		return ""
	}
}

// feishuJSONSnapshot 载荷快照（≤2MiB）。Python: feishu.py:810-816
func feishuJSONSnapshot(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > feishuMaxRawBytes {
		return nil
	}
	return encoded
}

// feishuMakeUpssert 变更项构造（markdown 归一 + 截断 + 空态回退标题）。
// Python: feishu.py:818-849 _make_upsert
func feishuMakeUpsert(logicalID string, resource string, payload map[string]any, title string, content any, originalRef string, revisionID string, metadata map[string]any) *RawChangeItem {
	fullMarkdown := feishuMarkdown(content)
	markdown := fullMarkdown
	truncated := len(fullMarkdown) > feishuMaxContentChars
	if truncated {
		markdown = fullMarkdown[:feishuMaxContentChars]
	}
	if strings.TrimSpace(markdown) == "" {
		markdown = title
	}
	snapshot := feishuJSONSnapshot(payload)
	finalMetadata := map[string]any{
		"resource":             resource,
		"content_truncated":    truncated,
		"raw_snapshot_omitted": snapshot == nil,
	}
	for key, value := range metadata {
		finalMetadata[key] = value
	}
	return &RawChangeItem{
		LogicalID:   logicalID,
		RevisionID:  revisionID,
		Operation:   "upsert",
		Title:       &title,
		Content:     &markdown,
		OriginalRef: originalRef,
		Metadata:    finalMetadata,
		RawSnapshot: snapshot,
	}
}

// feishuParseTime 时间值归一（嵌套/时间戳/ISO）。Python: feishu.py:851-885 _parse_time
func feishuParseTime(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"date_time", "timestamp", "time", "start_time", "value"} {
			if nested, ok := typed[key]; ok {
				if parsed := feishuParseTime(nested); parsed != "" {
					return parsed
				}
			}
		}
		return ""
	case bool, nil:
		return ""
	case float64:
		timestamp := typed
		for timestamp >= 100_000_000_000 || timestamp <= -100_000_000_000 {
			timestamp /= 1000
		}
		seconds := int64(timestamp)
		nanos := int64((timestamp - float64(seconds)) * 1e9)
		return time.Unix(seconds, nanos).UTC().Format("2006-01-02T15:04:05Z")
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return ""
		}
		if number, err := parseFloat(text); err == nil {
			return feishuParseTime(number)
		}
		if parsed, err := time.Parse(time.RFC3339, strings.Replace(text, "Z", "+00:00", 1)); err == nil {
			return githubFormatCandidateTime(parsed)
		}
		return ""
	default:
		return ""
	}
}

// parseFloat 字符串转浮点。
func parseFloat(value string) (float64, error) {
	var result float64
	_, err := fmt.Sscanf(strings.TrimSpace(value), "%g", &result)
	return result, err
}

// feishuFirstTime 首个可用时间键。Python: feishu.py:887-894 _first_time
func feishuFirstTime(payload map[string]any, keys []string) string {
	for _, key := range keys {
		if value, exists := payload[key]; exists {
			if parsed := feishuParseTime(value); parsed != "" {
				return parsed
			}
		}
	}
	return ""
}

// feishuResourceTime 资源时间键约定。Python: feishu.py:896-922 _resource_time
func feishuResourceTime(payload map[string]any, resource string) string {
	switch resource {
	case "docs":
		return feishuFirstTime(payload, []string{"update_time", "updated_at", "updated_time", "modify_time", "modified_time", "last_update_time", "create_time", "created_at", "created_time"})
	case "tasks":
		return feishuFirstTime(payload, []string{"update_time", "updated_at", "updated_time", "create_time", "created_at", "created_time"})
	case "calendar":
		return feishuFirstTime(payload, []string{"start", "start_time", "event_time"})
	case "wiki":
		return feishuFirstTime(payload, []string{"update_time", "updated_at", "updated_time", "obj_edit_time"})
	default:
		return ""
	}
}

// feishuCandidate 候选构造（时间缺失：非 all 模式跳过单条）。
// Python: feishu.py:924-959 _candidate
func feishuCandidate(resource string, stableID string, revisionID string, locator string, metadata map[string]any, timeRange map[string]any, runStartedAt time.Time, extra map[string]any) (map[string]any, error) {
	candidateTime := feishuResourceTime(metadata, resource)
	if candidateTime == "" {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			logger.Warn(logger.ComponentAgentCore).
				Str("resource", resource).Str("stable_id", stableID).
				Msg("Feishu candidate has no usable time; skipping it")
			return nil, nil
		}
		candidateTime = feishuEpoch
	}
	inRange, err := CandidateInTimeRange(candidateTime, timeRange, runStartedAt)
	if err != nil {
		return nil, err
	}
	if !inRange {
		return nil, nil
	}
	candidate := map[string]any{
		"resource_lane":  resource,
		"stable_id":      stableID,
		"revision_id":    revisionID,
		"candidate_time": candidateTime,
		"locator":        locator,
	}
	for key, value := range extra {
		candidate[key] = value
	}
	return candidate, nil
}

// feishuWikiNode wiki 节点归一。Python: feishu.py:961-974 _wiki_node
func feishuWikiNode(raw map[string]any, parent string, path []string) map[string]any {
	token := feishuStableIdentifier(raw, "node", "node_token", "token", "id")
	title := feishuTitle(raw, token)
	hasChild := raw["has_child"] == true || raw["has_children"] == true
	wikiPath := append(append([]string{}, path...), title)
	if len(wikiPath) > feishuMaxWikiPathParts {
		wikiPath = wikiPath[:feishuMaxWikiPathParts]
	}
	return map[string]any{
		"node_token":        token,
		"obj_token":         firstNonEmptyString(raw["obj_token"], raw["object_token"], raw["token"]),
		"obj_type":          firstNonEmptyString(raw["obj_type"], raw["object_type"], raw["type"]),
		"title":             title,
		"parent_node_token": parent,
		"has_child":         hasChild,
		"update_time":       feishuString(raw, "update_time", "updated_at", "obj_edit_time", "revision"),
		"path":              wikiPath,
	}
}

// feishuScanWiki wiki 树递归扫描。Python: feishu.py:976-1010 _scan_wiki
func feishuScanWiki(ctx context.Context, spaceID string, parent string, path []string, depth int, maxDepth int, maxNodes int) ([]map[string]any, error) {
	if len(path) > maxDepth+1 || depth > maxDepth || maxNodes <= 0 {
		return []map[string]any{}, nil
	}
	pageSize := maxNodes
	if pageSize > 50 {
		pageSize = 50
	}
	args := feishuCLIArgs("wiki", "+node-list", "--space-id", spaceID, "--page-size", fmt.Sprintf("%d", pageSize))
	if parent != "" {
		args = append(args, "--parent-node-token", parent)
	}
	rawNodes, err := feishuPagedCLI(ctx, args, "--page-token", "wiki nodes")
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0)
	for _, raw := range rawNodes {
		node := feishuWikiNode(raw, parent, path)
		result = append(result, node)
		if len(result) >= maxNodes {
			break
		}
		if node["has_child"] == true && depth < maxDepth {
			nodePath, _ := node["path"].([]string)
			children, err := feishuScanWiki(ctx, spaceID, candidateString(node, "node_token"), nodePath, depth+1, maxDepth, maxNodes-len(result))
			if err != nil {
				return nil, err
			}
			result = append(result, children...)
			if len(result) >= maxNodes {
				break
			}
		}
	}
	return result, nil
}

// feishuFetchWikiContent wiki 节点内容读取（docx/文件/其他）。
// Python: feishu.py:1012-1043 _fetch_wiki_content
func feishuFetchWikiContent(ctx context.Context, node map[string]any, home string) (map[string]any, string, error) {
	objToken := firstNonEmptyString(node["obj_token"], node["node_token"])
	if objToken == "" {
		objToken = candidateString(node, "node_token")
	}
	objType := firstNonEmptyString(node["obj_type"], node["object_type"], node["type"])
	if objType == "" {
		objType = "docx"
	}
	if objType == "docx" {
		payloadValue, err := feishuRunCLIReadJSON(ctx,
			feishuCLIArgs("docs", "+fetch", "--doc", objToken, "--doc-format", "markdown"),
			feishuCLITimeoutSeconds)
		if err != nil {
			return nil, "", err
		}
		payload, err := feishuAsObject(payloadValue, "wiki document")
		if err != nil {
			return nil, "", err
		}
		_, content := feishuContentFromPayload(payload)
		return payload, feishuMarkdown(content), nil
	}
	if objType == "file" {
		sandboxRoot := filepath.Join(home, "workspace", "sandboxes")
		if err := os.MkdirAll(sandboxRoot, 0o755); err != nil {
			return nil, "", feishuFetchError("Feishu Wiki file download did not produce a readable file", err)
		}
		stdout, raw, err := feishuDownloadWikiFile(ctx,
			feishuCLIArgs("drive", "+download", "--file-token", objToken, "--output", "./download", "--overwrite"),
			sandboxRoot)
		if err != nil {
			return nil, "", err
		}
		result := map[string]any{"node": node, "cli_result": feishuSafeCLIOutput(stdout)}
		return result, string(raw), nil
	}
	return map[string]any{"node": node}, feishuMarkdown(node["title"]), nil
}

// feishuDownloadWikiFile wiki 文件下载（临时目录 + 重试）。
// Python: feishu.py:1045-1068 _download_wiki_file
func feishuDownloadWikiFile(ctx context.Context, argv []string, sandboxRoot string) (string, []byte, error) {
	result, err := RetryProviderRead(func() (any, error) {
		attemptRoot, mkErr := os.MkdirTemp(sandboxRoot, "feishu-")
		if mkErr != nil {
			return nil, mkErr
		}
		defer func() { _ = os.RemoveAll(attemptRoot) }()
		outputPath := filepath.Join(attemptRoot, "download")
		stdout, _, runErr := feishuRunCLIOnce(ctx, argv, feishuCLITimeoutSeconds, attemptRoot)
		if runErr != nil {
			return nil, runErr
		}
		raw, readErr := os.ReadFile(outputPath)
		if readErr != nil {
			return nil, feishuFetchError("Feishu Wiki file download did not produce a readable file", readErr)
		}
		if len(raw) == 0 {
			return nil, io.EOF // Python: EOFError("Feishu Wiki file download is empty")
		}
		return []any{stdout, raw}, nil
	}, RetryReadOptions{
		Provider:      "feishu",
		OperationName: "cli_file_download",
		Classify:      feishuCLIRetryReason,
	})
	if err != nil {
		return "", nil, feishuCoerceError(err)
	}
	pair := result.([]any)
	return pair[0].(string), pair[1].([]byte), nil
}

// feishuValidatedCandidateItemRef 候选引用校验。Python: feishu.py:1070-1091
func feishuValidatedCandidateItemRef(candidate map[string]any) (string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"} {
		value, ok := candidate[fieldName].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return "", feishuFetchError("Feishu candidate is invalid", nil)
		}
	}
	itemRef := candidateString(candidate, "stable_id")
	if len(itemRef) > 256 {
		return "", feishuFetchError("Feishu candidate stable ID is too long", nil)
	}
	kind := candidateString(candidate, "kind")
	switch kind {
	case "doc":
		if _, ok := candidate["document_id"].(string); !ok {
			return "", feishuFetchError("Feishu document candidate is invalid", nil)
		}
		if _, ok := candidate["metadata"].(map[string]any); !ok {
			return "", feishuFetchError("Feishu document candidate is invalid", nil)
		}
	case "task", "calendar":
		if _, ok := candidate["identifier"].(string); !ok {
			return "", feishuFetchError("Feishu list candidate is invalid", nil)
		}
		if _, ok := candidate["payload"].(map[string]any); !ok {
			return "", feishuFetchError("Feishu list candidate is invalid", nil)
		}
	case "wiki":
		if _, ok := candidate["node"].(map[string]any); !ok {
			return "", feishuFetchError("Feishu Wiki candidate is invalid", nil)
		}
	default:
		return "", feishuFetchError("Feishu candidate kind is invalid", nil)
	}
	return itemRef, nil
}

// feishuCLIStatusCodes 结构化输出中的状态码集合。Python: feishu.py:1093-1107
func feishuCLIStatusCodes(value any) map[int]bool {
	statuses := map[int]bool{}
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if key == "status" || key == "status_code" {
				if number, ok := nested.(float64); ok && number == float64(int(number)) {
					statuses[int(number)] = true
				} else if text, ok := nested.(string); ok && isAllDigits(strings.TrimSpace(text)) {
					statuses[atoiSafe(strings.TrimSpace(text))] = true
				}
			}
			for code := range feishuCLIStatusCodes(nested) {
				statuses[code] = true
			}
		}
	case []any:
		for _, nested := range typed {
			for code := range feishuCLIStatusCodes(nested) {
				statuses[code] = true
			}
		}
	}
	return statuses
}

// feishuIsCandidateReadError 候选读错误判定（含 CLI 结构化状态码）。
// Python: feishu.py:1109-1127 _is_feishu_candidate_read_error
func feishuIsCandidateReadError(err error) bool {
	if IsCandidateReadError(err) {
		return true
	}
	root := RootProviderError(err)
	var exitErr *feishuExitError
	if !errorsAs(root, &exitErr) {
		return false
	}
	statuses := map[int]bool{}
	for _, raw := range [][]byte{exitErr.Stdout, exitErr.Stderr} {
		text := strings.TrimSpace(feishuDecodedProcessOutput(raw))
		if text == "" {
			continue
		}
		var payload any
		if jsonErr := json.Unmarshal([]byte(text), &payload); jsonErr != nil {
			continue
		}
		for code := range feishuCLIStatusCodes(payload) {
			statuses[code] = true
		}
	}
	if statuses[401] || statuses[403] {
		return false
	}
	if statuses[404] || statuses[408] || statuses[410] || statuses[429] {
		return true
	}
	for code := range statuses {
		if code >= 500 && code <= 599 {
			return true
		}
	}
	return false
}
