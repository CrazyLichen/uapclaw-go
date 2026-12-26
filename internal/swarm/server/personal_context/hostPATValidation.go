// 仓库类 provider PAT 网络验证（挂账①回收）。
// 对应 Python 代码：jiuwenswarm/server/personal_context/host_api.py:654-760
// _validate_repository_pat / _validate_repository_pat_for_write。
package personalcontext

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ──────────────────────────── 常量 ────────────────────────────

// maxPATResponseBytes PAT 响应体上限（1MiB）。Python: host_api.py:41
const maxPATResponseBytes = 1024 * 1024

// ──────────────────────────── 全局变量 ────────────────────────────

// repositoryUserURLs provider → user 端点（Python: host_api.py:44-47）。
// var：集成测试经 httptest 上游重写注入；生产恒默认值。
var repositoryUserURLs = map[string]string{
	"github":  "https://api.github.com/user",
	"gitcode": "https://api.gitcode.com/api/v5/user",
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validateRepositoryPat PAT 网络验证（github/gitcode 双端点）。
// Python: host_api.py:654-750 _validate_repository_pat（步骤一比一）
func validateRepositoryPat(ctx context.Context, provider string, secret string) (map[string]string, *HostError) {
	validationURL, known := repositoryUserURLs[provider]
	if !known {
		return nil, raiseHostError("unsupported repository provider", "", nil, "authorization_unsupported")
	}
	httpClient := &http.Client{
		Timeout: time.Duration(patValidationTimeoutSeconds * float64(time.Second)),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse // follow_redirects=false
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, validationURL, nil)
	if err != nil {
		return nil, raiseHostError("repository provider credential validation request failed", "", nil, "authorization_failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	response, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded || isTimeoutError(err) {
			return nil, raiseHostError("repository provider credential validation timed out", "", nil, "authorization_failed")
		}
		return nil, raiseHostError("repository provider credential validation request failed", "", nil, "authorization_failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return nil, raiseHostError(
			fmt.Sprintf("repository provider credential validation returned HTTP %d", response.StatusCode),
			"", nil, "credentials_invalid")
	}
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, parseErr := parsePositiveInt(contentLength)
		if parseErr != nil {
			return nil, raiseHostError("repository provider credential response has an invalid size", "", nil, "authorization_failed")
		}
		if size > maxPATResponseBytes {
			return nil, raiseHostError("repository provider credential response exceeds the size limit", "", nil, "authorization_failed")
		}
	}
	content, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return nil, raiseHostError("repository provider credential validation request failed", "", nil, "authorization_failed")
	}
	if len(content) > maxPATResponseBytes {
		return nil, raiseHostError("repository provider credential response exceeds the size limit", "", nil, "authorization_failed")
	}
	var payload map[string]any
	if err := json.Unmarshal(content, &payload); err != nil || payload == nil {
		return nil, raiseHostError("repository provider credential response is invalid", "", nil, "authorization_failed")
	}
	login := firstNonEmptyString(payload["login"], payload["username"])
	displayName := firstNonEmptyString(payload["name"], payload["display_name"], login)
	if login == "" || displayName == "" {
		return nil, raiseHostError("repository provider account response is invalid", "", nil, "authorization_failed")
	}
	for _, value := range []string{login, displayName} {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || len(value) > 256 || containsControlCharacter(value) {
			return nil, raiseHostError("repository provider account response is invalid", "", nil, "authorization_failed")
		}
	}
	return map[string]string{"login": strings.TrimSpace(login), "display_name": strings.TrimSpace(displayName)}, nil
}

// validateRepositoryPatForWrite 写路径包装（异常收敛 credentials_invalid）。
// Python: host_api.py:752-760 _validate_repository_pat_for_write
func validateRepositoryPatForWrite(ctx context.Context, provider string, secret string) (map[string]string, *HostError) {
	account, err := validateRepositoryPat(ctx, provider, secret)
	if err != nil {
		return nil, raiseHostError(
			fmt.Sprintf("%s credential verification failed", provider),
			"", err, "credentials_invalid")
	}
	return account, nil
}

// isTimeoutError 超时类网络错误判定。
func isTimeoutError(err error) bool {
	type timeoutInterface interface{ Timeout() bool }
	if typed, ok := err.(timeoutInterface); ok {
		return typed.Timeout()
	}
	return false
}

// firstNonEmptyString 多候选键取首个非空字符串。
func firstNonEmptyString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	return ""
}

// containsControlCharacter 是否含控制字符。
func containsControlCharacter(value string) bool {
	for _, character := range value {
		if character < 32 {
			return true
		}
	}
	return false
}

// parsePositiveInt 正整数头部解析。
func parsePositiveInt(value string) (int, error) {
	var parsed int
	if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &parsed); err != nil {
		return 0, err
	}
	return parsed, nil
}

// ──────────────────────────── 导出函数（测试缝） ────────────────────────────

// RepositoryUserURLForTest 读取当前 provider user 端点（仅测试注入用）。
func RepositoryUserURLForTest(provider string) string {
	return repositoryUserURLs[provider]
}

// SetRepositoryUserURLForTest 重写 provider user 端点（仅测试注入用）。
func SetRepositoryUserURLForTest(provider string, url string) {
	repositoryUserURLs[provider] = url
}
