package system_one

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/otel"
)

// logComponent 日志组件常量。
const logComponent = logger.ComponentAgentCore

// retryableStatusCodes 可重试状态码闭集（client.py:30）
var retryableStatusCodes = map[int]bool{429: true, 529: true}

// reservedHeaders 不可被自定义头覆盖的保留头（client.py:31）
var reservedHeaders = map[string]bool{"authorization": true, "content-type": true}

// JevSystemOneClient System One 决策服务的线协议客户端（client.py:85）。
type JevSystemOneClient struct {
	// apiKey 鉴权 key
	apiKey string
	// apiBase 服务根地址（去尾斜杠）
	apiBase string
	// modelName 模型名
	modelName string
	// timeout 请求超时秒数
	timeout float64
	// maxRetries 429/529 重试次数
	maxRetries int
	// retryBackoff 重试退避基数秒数
	retryBackoff float64
	// endpointPath 端点路径（默认 /v1/systemone）
	endpointPath string
	// customHeaders 额外自定义头
	customHeaders map[string]string
	// httpClient 出站客户端（22.1 otel 收编构造）
	httpClient *http.Client
}

// JevSystemOneClientConfig 客户端构造参数。
type JevSystemOneClientConfig struct {
	// APIKey 鉴权 key（必填）
	APIKey string
	// APIBase 服务根地址（必填）
	APIBase string
	// ModelName 模型名（必填）
	ModelName string
	// Timeout 请求超时秒数（默认 360）
	Timeout float64
	// MaxRetries 重试次数（默认 2，不可为负）
	MaxRetries int
	// RetryBackoff 退避基数秒数（默认 0.5，不可为负）
	RetryBackoff float64
	// EndpointPath 端点路径（默认 /v1/systemone，须为不带查询/片段/穿越的绝对路径）
	EndpointPath string
	// CustomHeaders 额外自定义头
	CustomHeaders map[string]string
}

// NewJevSystemOneClient 构造客户端并校验参数（client.py:93）。
func NewJevSystemOneClient(config JevSystemOneClientConfig) (*JevSystemOneClient, error) {
	if config.APIKey == "" {
		return nil, fmt.Errorf("api_key is required for JevSystemOneClient.")
	}
	if config.APIBase == "" {
		return nil, fmt.Errorf("api_base is required for JevSystemOneClient.")
	}
	if config.ModelName == "" {
		return nil, fmt.Errorf("model_name cannot be empty.")
	}
	if config.MaxRetries < 0 {
		return nil, fmt.Errorf("max_retries cannot be negative.")
	}
	if config.RetryBackoff < 0 {
		return nil, fmt.Errorf("retry_backoff cannot be negative.")
	}
	endpointPath := config.EndpointPath
	if endpointPath == "" {
		endpointPath = SystemOneEndpoint
	}
	if !validEndpointPath(endpointPath) {
		return nil, fmt.Errorf("endpoint_path must be an absolute URL path without query, fragment or traversal.")
	}
	timeout := config.Timeout
	if timeout == 0 {
		timeout = 360.0
	}
	backoff := config.RetryBackoff
	if backoff == 0 && config.RetryBackoff == 0 {
		backoff = 0.5
	}
	// max_retries 默认 2（client.py:93）；显式传 0 也按默认（与 backoff 同口径，
	// Python max_retries 负数报错、0 走默认分支）。
	maxRetries := config.MaxRetries
	if maxRetries == 0 {
		maxRetries = 2
	}
	return &JevSystemOneClient{
		apiKey:        config.APIKey,
		apiBase:       trimSuffix(config.APIBase, "/"),
		modelName:     config.ModelName,
		timeout:       timeout,
		maxRetries:    maxRetries,
		retryBackoff:  backoff,
		endpointPath:  endpointPath,
		customHeaders: config.CustomHeaders,
		httpClient:    otel.NewHTTPClient(time.Duration(timeout * float64(time.Second))),
	}, nil
}

// SystemOne 评估 state 与类型化问题并返回类型化答案（client.py:165）。
// state 支持 string/映射/列表；问题以线协议字典传入（调用方按
// noul/choice/score 形状构造）。429/529 按 Retry-After 或指数退避重试。
func (c *JevSystemOneClient) SystemOne(state any, questions map[string]any, requestTimeout *float64) (*SystemOneResponse, error) {
	if c.modelName == "" {
		return nil, fmt.Errorf("model cannot be empty.")
	}
	if len(questions) == 0 {
		return nil, fmt.Errorf("invalid System One request: questions cannot be empty.")
	}
	request := map[string]any{
		"state":     convertState(state),
		"model":     c.modelName,
		"questions": questions,
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("invalid System One request: %w", err)
	}
	headers := make(map[string]string, len(c.customHeaders)+2)
	for key, value := range c.customHeaders {
		if !reservedHeaders[key] {
			headers[key] = value
		}
	}
	headers["Authorization"] = "Bearer " + c.apiKey
	headers["Content-Type"] = "application/json"
	url := c.apiBase + c.endpointPath

	logger.Info(logComponent).
		Str("event_type", "llm.call.start").
		Str("model_name", c.modelName).
		Str("model_provider", "jev").
		Msg("Before request Jev System One, request params ready.")

	response, requestErr := c.postWithRetry(url, body, headers, requestTimeout)
	loggableBody := ""
	statusCode := 0
	if response != nil {
		statusCode = response.statusCode
		loggableBody = loggableBodyOf(response)
	}
	if requestErr != nil {
		logger.Error(logComponent).
			Str("event_type", "llm.call.error").
			Str("model_name", c.modelName).
			Str("model_provider", "jev").
			Int("status_code", statusCode).
			Str("response", loggableBody).
			Msg("Jev System One request failed.")
		return nil, fmt.Errorf("Jev System One request failed: %w", requestErr)
	}
	var result SystemOneResponse
	if err := json.Unmarshal(response.body, &result); err != nil {
		logger.Error(logComponent).
			Str("event_type", "llm.call.error").
			Str("model_name", c.modelName).
			Str("model_provider", "jev").
			Int("status_code", statusCode).
			Msg("Jev System One response validation failed.")
		return nil, &InvalidResponseError{cause: err}
	}
	logger.Info(logComponent).
		Str("event_type", "llm.call.end").
		Str("model_name", c.modelName).
		Str("model_provider", "jev").
		Int("status_code", statusCode).
		Msg("Jev System One response received.")
	return &result, nil
}

// Close 释放底层出站客户端（client.py:160 aclose 等价）。
func (c *JevSystemOneClient) Close() {
	if transport, ok := c.httpClient.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// retryableResponse 单次 HTTP 往返的收敛载体。
type retryableResponse struct {
	statusCode int
	header     http.Header
	body       []byte
}

// postWithRetry 429/529 按 Retry-After 或指数退避重试（client.py:263）。
func (c *JevSystemOneClient) postWithRetry(url string, body []byte, headers map[string]string, requestTimeout *float64) (*retryableResponse, error) {
	timeout := c.timeout
	if requestTimeout != nil {
		timeout = *requestTimeout
	}
	var lastResponse *retryableResponse
	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		response, err := c.doOnce(url, body, headers, timeout)
		if err != nil {
			lastErr = err
			lastResponse = nil
		} else {
			lastResponse = response
			lastErr = nil
			if !retryableStatusCodes[response.statusCode] || attempt == c.maxRetries {
				break
			}
			retryAfter := retryAfterSeconds(response.header)
			delay := c.retryBackoff * float64(int64(1)<<uint(attempt))
			if retryAfter != nil {
				delay = *retryAfter
			}
			logger.Warn(logComponent).
				Str("event_type", "llm.call.error").
				Str("model_name", c.modelName).
				Str("model_provider", "jev").
				Int("status_code", response.statusCode).
				Msg("Jev System One returned a retryable status, retrying.")
			time.Sleep(time.Duration(delay * float64(time.Second)))
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	if lastResponse == nil {
		return nil, fmt.Errorf("System One retry loop returned no response.")
	}
	if lastResponse.statusCode < 200 || lastResponse.statusCode >= 300 {
		return nil, &HTTPStatusError{StatusCode: lastResponse.statusCode, body: loggableBodyOfBody(lastResponse.body)}
	}
	return lastResponse, nil
}

// doOnce 执行一次 POST 往返。
func (c *JevSystemOneClient) doOnce(url string, body []byte, headers map[string]string, timeout float64) (*retryableResponse, error) {
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	client := otel.NewHTTPClient(time.Duration(timeout * float64(time.Second)))
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	buffer := &bytes.Buffer{}
	if _, err := buffer.ReadFrom(response.Body); err != nil {
		return nil, err
	}
	return &retryableResponse{statusCode: response.StatusCode, header: response.Header, body: buffer.Bytes()}, nil
}

// convertState 递归转换 state 中的嵌套值为 JSON 兼容形态（client.py:34）。
func convertState(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, item := range typed {
			result[key] = convertState(item)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, item := range typed {
			result[i] = convertState(item)
		}
		return result
	default:
		return value
	}
}

// validEndpointPath 端点路径合法性（client.py:126）：绝对路径、无查询/
// 片段/穿越段。
func validEndpointPath(path string) bool {
	if len(path) == 0 || path[0] != '/' || (len(path) > 1 && path[1] == '/') {
		return false
	}
	for _, char := range path {
		if char == ' ' || char == '\t' || char == '\n' || char == '?' || char == '#' || char == '\\' {
			return false
		}
	}
	for _, part := range splitPath(path) {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// splitPath 按斜杠切分路径段。
func splitPath(path string) []string {
	var parts []string
	current := ""
	for _, char := range path {
		if char == '/' {
			parts = append(parts, current)
			current = ""
			continue
		}
		current += string(char)
	}
	parts = append(parts, current)
	return parts
}

// retryAfterSeconds 解析 retry-after-ms 或 Retry-After 头为秒（client.py:55）。
func retryAfterSeconds(header http.Header) *float64 {
	if milliseconds := finiteNonnegative(header.Get("retry-after-ms")); milliseconds != nil {
		seconds := *milliseconds / 1000
		return &seconds
	}
	value := header.Get("Retry-After")
	seconds := finiteNonnegative(value)
	if seconds != nil {
		return seconds
	}
	if value != "" {
		if at, err := http.ParseTime(value); err == nil {
			delay := time.Until(at).Seconds()
			if delay < 0 {
				delay = 0
			}
			return &delay
		}
	}
	return nil
}

// finiteNonnegative 宽松解析非负有限浮点（client.py:45）。
func finiteNonnegative(value string) *float64 {
	if value == "" {
		return nil
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
		return nil
	}
	return &number
}

// loggableBodyOf 取响应体用于日志（client.py:76 简化：非 2xx 回显前 200 字符）。
func loggableBodyOf(response *retryableResponse) string {
	if response == nil {
		return ""
	}
	return loggableBodyOfBody(response.body)
}

// loggableBodyOfBody 截断响应体文本。
func loggableBodyOfBody(body []byte) string {
	text := string(body)
	runes := []rune(text)
	if len(runes) > 200 {
		return string(runes[:200])
	}
	return text
}

// trimSuffix 去除尾部斜杠（单层）。
func trimSuffix(s, suffix string) string {
	if len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)]
	}
	return s
}

// ──────────────────────────── 错误类型 ────────────────────────────

// HTTPStatusError 非 éxito 状态码响应错误（供调用方按失败种类分类）。
type HTTPStatusError struct {
	// StatusCode HTTP 状态码
	StatusCode int
	// body 响应体文本
	body string
}

// Error 实现 error 接口。
func (e *HTTPStatusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.body) }

// InvalidResponseError 响应校验失败错误。
type InvalidResponseError struct {
	cause error
}

// Error 实现 error 接口。
func (e *InvalidResponseError) Error() string { return fmt.Sprintf("invalid response: %v", e.cause) }

// Unwrap 暴露底层错误。
func (e *InvalidResponseError) Unwrap() error { return e.cause }
