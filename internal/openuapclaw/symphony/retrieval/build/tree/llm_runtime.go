package tree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// llm_runtime.go 对齐 llm_runtime.py（294 行）：模型限额、重试、缓存观测与
// JSON 解析重试。console Panel 输出走 D-16-1-c 降级桩（no-op）。

// ──────────────────────────── 结构体 ────────────────────────────

// TreeLLMRuntime LLM 调用运行时（对齐 TreeLLMRuntime；D-L1 嵌入形态持 builder）。
type TreeLLMRuntime struct {
	// builder 所属构建器
	builder *TreeBuilder
}

// NewTreeLLMRuntime 构造（对齐 __init__）。
func NewTreeLLMRuntime(builder *TreeBuilder) *TreeLLMRuntime {
	return &TreeLLMRuntime{builder: builder}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// AutoBatchSize 按模型上下文窗口估算批量（对齐 auto_batch_size：缓存命中直返；
// ctx-预留-单技能均值估算，钳制 [50,1000]）。
func (r *TreeLLMRuntime) AutoBatchSize() int {
	builder := r.builder
	state := builder.state
	if state.BatchSizeCache != nil {
		return *state.BatchSizeCache
	}
	ctxWindow, _ := r.ModelLimits()
	available := ctxWindow - PromptOverheadTokens - OutputReserveTokens
	batchSize := available / AvgTokensPerSkill
	clamped := maxInt(50, minInt(batchSize, 1000))
	state.BatchSizeCache = &clamped
	return clamped
}

// GetMaxOutputTokens 输出上限（带缓存；override>0 优先，否则 min(max_out, 4096)）。
func (r *TreeLLMRuntime) GetMaxOutputTokens() int {
	builder := r.builder
	state := builder.state
	if state.MaxOutputTokensCache != nil {
		return *state.MaxOutputTokensCache
	}
	_, maxOut := r.ModelLimits()
	buildConfig := builder.settings.ManagerConfig.Build
	maxOutputOverride := buildConfig.MaxOutputTokens
	var resolved int
	if maxOutputOverride > 0 {
		resolved = maxOutputOverride
	} else {
		resolved = minInt(maxOut, 4096)
	}
	state.MaxOutputTokensCache = &resolved
	return resolved
}

// MergedExtraBody 合并额外请求体（对齐 merged_extra_body：thinking 关闭/
// chat_template_kwargs enable_thinking=false/temperature 0/top_p 1/seed 可选）。
func (r *TreeLLMRuntime) MergedExtraBody() map[string]any {
	merged := map[string]any{
		"thinking":             map[string]any{"type": "disabled"},
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
		"temperature":          0.0,
		"top_p":                1.0,
	}
	llmSeed := r.builder.settings.LLMSeed
	if llmSeed != nil {
		merged["seed"] = *llmSeed
	}
	return merged
}

// ModelLimits 解析模型限额（对齐 model_limits：配置双正优先；模型名大上下文
// 标记匹配；gpt-5 特判；默认回退）。
func (r *TreeLLMRuntime) ModelLimits() (int, int) {
	builder := r.builder
	buildConfig := builder.settings.ManagerConfig.Build
	ctxCfg := buildConfig.ContextWindow
	outCfg := buildConfig.MaxOutputTokens
	if ctxCfg > 0 && outCfg > 0 {
		return ctxCfg, outCfg
	}
	modelName := strings.ToLower(builder.model)
	largeContextMarkers := []string{"gpt-4.1", "gpt-4o", "claude", "doubao"}
	for _, marker := range largeContextMarkers {
		if strings.Contains(modelName, marker) {
			return 128000, 32768
		}
	}
	if strings.Contains(modelName, "gpt-5") {
		return 200000, 65536
	}
	return DefaultContextWindow, DefaultMaxOutputTokens
}

// NormalizePromptForFingerprint 提示词指纹归一（对齐 normalize_prompt_for_fingerprint：
// 行界归一 \r\n|\r→\n、逐行 rstrip、strip 首尾）。
func (r *TreeLLMRuntime) NormalizePromptForFingerprint(prompt string) string {
	normalized := strings.ReplaceAll(prompt, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	var lines []string
	for _, line := range strings.Split(normalized, "\n") {
		lines = append(lines, strings.TrimRight(line, " \t\x0b\x0c\r "))
	}
	return trimSpacePy(strings.Join(lines, "\n"))
}

// PromptFingerprint 提示词指纹（对齐 prompt_fingerprint：版本+模型+归一提示词
// 拼接后 sha256 前 16 hex）。
func (r *TreeLLMRuntime) PromptFingerprint(prompt string) string {
	builder := r.builder
	pieces := []string{
		builder.settings.PromptFingerprintVersion,
		builder.model,
		r.NormalizePromptForFingerprint(prompt),
	}
	digestInput := strings.Join(pieces, "\n")
	digest := sha256.Sum256([]byte(digestInput))
	return hex.EncodeToString(digest[:])[:16]
}

// ExtractCacheHit 提取缓存命中标记（对齐 extract_cache_hit：候选 metadata 逐个
// 尝试，首个非 nil 胜出）。
func (r *TreeLLMRuntime) ExtractCacheHit(response *ChatResponse) *bool {
	for _, mapping := range responseMetadataCandidates(response) {
		if parsed := extractCacheHitFromMapping(mapping); parsed != nil {
			return parsed
		}
	}
	return nil
}

// RecordCacheObservation 记录缓存观测（对齐 record_cache_observation：true→hits/
// false→misses/nil→unknown）。
func (r *TreeLLMRuntime) RecordCacheObservation(cacheHit *bool) {
	state := r.builder.state
	state.CounterLock.Lock()
	defer state.CounterLock.Unlock()
	r.recordCacheObservationLocked(cacheHit)
}

// recordCacheObservationLocked 无锁版本（CallLLM 持锁路径复用，对齐 Python 在
// 外层 with counter_lock 内直改计数）。
func (r *TreeLLMRuntime) recordCacheObservationLocked(cacheHit *bool) {
	state := r.builder.state
	bucket := "unknown"
	if cacheHit != nil && *cacheHit {
		bucket = "hits"
	} else if cacheHit != nil && !*cacheHit {
		bucket = "misses"
	}
	switch bucket {
	case "hits":
		state.CacheHits++
	case "misses":
		state.CacheMisses++
	default:
		state.CacheUnknown++
	}
}

// CallLLM 调用 LLM（对齐 call_llm：计数/指纹登记/信号量/截断告警/上下文超限
// 半批回退/瞬态重试/熔断记录，失败返回 "{}"）。
func (r *TreeLLMRuntime) CallLLM(prompt string, isRetry bool, retryLeft *int) string {
	builder := r.builder
	settings := builder.settings
	state := builder.state
	if state.Client == nil {
		panic("openai is required to build the tree. Please install the openai package first.")
	}
	managerConfig := settings.ManagerConfig
	if retryLeft == nil {
		n := managerConfig.Build.NumRetries
		retryLeft = &n
	}
	maxTokens := r.GetMaxOutputTokens()
	promptFingerprint := r.PromptFingerprint(prompt)
	state.CounterLock.Lock()
	state.LLMCalls++
	if isRetry {
		state.RetryCalls++
	}
	if settings.CacheObservability {
		state.PromptFingerprints[promptFingerprint] = true
	}
	state.CounterLock.Unlock()

	state.acquireSemaphore()
	response, err := state.Client.ChatCompletion(context.Background(), &ChatRequest{
		Model:          builder.model,
		Messages:       []ChatMessage{{Role: "user", Content: prompt}},
		MaxTokens:      maxTokens,
		TimeoutSeconds: managerConfig.Build.Timeout,
		ExtraBody:      r.MergedExtraBody(),
	})
	state.releaseSemaphore()
	if err != nil {
		if isAuthError(err) {
			console.Print("[red]Authentication failed - check API key[/red]")
			panic(err) // 对齐 raise：鉴权失败直接上抛
		}
		errText := strings.ToLower(err.Error())
		if isContextExceeded(errText) {
			console.Print(fmt.Sprintf("[red]Context window exceeded: %v[/red]", err))
			if state.BatchSizeCache != nil && *state.BatchSizeCache > 50 {
				halved := maxInt(50, *state.BatchSizeCache/2)
				state.BatchSizeCache = &halved
				console.Print(fmt.Sprintf("[yellow]Reduced batch size to %d[/yellow]", halved))
			}
			r.recordFailure(err)
			return "{}"
		}
		if isTransientError(err, errText) && *retryLeft > 0 {
			n := *retryLeft - 1
			return r.CallLLM(prompt, true, &n)
		}
		console.Print(fmt.Sprintf("[red]LLM call failed: %v[/red]", err))
		r.recordFailure(err)
		return "{}"
	}
	if len(response.Choices) == 0 {
		console.Print("[red]LLM call failed: empty choices[/red]")
		r.recordFailure(fmt.Errorf("empty choices"))
		return "{}"
	}
	finishReason := response.Choices[0].FinishReason
	if finishReason == "length" {
		state.SetTruncated(true)
		console.Print(fmt.Sprintf("[bold red]OUTPUT TRUNCATED![/bold red] The LLM response was cut off at %d tokens (finish_reason='length'). Consider reducing batch size or increasing max_tokens.", maxTokens))
	} else {
		state.SetTruncated(false)
	}
	state.CounterLock.Lock()
	state.ConsecutiveFailures = 0
	if settings.CacheObservability {
		// 对齐 Python：record_cache_observation 在外层锁内直改计数，不再加锁
		r.recordCacheObservationLocked(nil)
	}
	state.CounterLock.Unlock()
	content := response.Choices[0].MessageContent
	if content == "" {
		return "{}"
	}
	return content
}

// CallLLMJSON 调用 LLM 并解析 JSON dict（对齐 call_llm_json：max_retries 次数
// 限制、截断跳过重试、耗尽返回空 dict）。
func (r *TreeLLMRuntime) CallLLMJSON(prompt string, maxRetries int, isRetry bool) map[string]any {
	state := r.builder.state
	attemptsRemaining := maxRetries
	attemptIndex := 0
	for attemptsRemaining > 0 {
		state.SetTruncated(false)
		response := r.CallLLM(prompt, isRetry || attemptIndex > 0, nil)
		parsed := ParseJSONFromResponse(response, map[string]any{})
		if m, ok := parsed.(map[string]any); ok {
			return m
		}
		if state.GetTruncated() {
			console.Print("[yellow]Skipping retry because the model output was truncated[/yellow]")
			return map[string]any{}
		}
		console.Print(fmt.Sprintf("[yellow]Expected a JSON object but received %s (attempt %d/%d)[/yellow]", pythonTypeName(parsed), attemptIndex+1, maxRetries))
		attemptIndex++
		attemptsRemaining--
	}
	console.Print("[red]All retries exhausted, returning empty dict[/red]")
	return map[string]any{}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isAuthError 鉴权失败判定（对齐 AuthenticationError isinstance：HTTP 401/403）。
func isAuthError(err error) bool {
	var apiErr *apiHTTPError
	if ok := asAPIHTTPError(err, &apiErr); ok {
		return apiErr.Status == 401 || apiErr.Status == 403
	}
	return false
}

// isContextExceeded 上下文超限标记（对齐四 marker 子串匹配）。
func isContextExceeded(errText string) bool {
	for _, marker := range []string{"context length", "maximum context", "too many tokens", "max context"} {
		if strings.Contains(errText, marker) {
			return true
		}
	}
	return false
}

// isTransientError 瞬态判定（对齐 _is_transient_error：API 超时/连接错误类型或
// "timed out"/"timeout" 文本标记）。
func isTransientError(err error, errText string) bool {
	var apiErr *apiHTTPError
	if ok := asAPIHTTPError(err, &apiErr); ok {
		return apiErr.Status == 408 || apiErr.Status == 429 || apiErr.Status >= 500
	}
	return strings.Contains(errText, "timed out") || strings.Contains(errText, "timeout")
}

// recordFailure 记录失败并触发熔断（对齐 _record_failure：连续失败计数达到
// max_consecutive_failures 时抛 RuntimeError）。
func (r *TreeLLMRuntime) recordFailure(err error) {
	state := r.builder.state
	state.CounterLock.Lock()
	state.ConsecutiveFailures++
	failures := state.ConsecutiveFailures
	state.CounterLock.Unlock()
	if failures >= r.builder.settings.MaxConsecutiveFailures {
		panic(fmt.Sprintf("Circuit breaker: %d consecutive LLM failures (cause: %v)", failures, err))
	}
}

// responseMetadataCandidates 响应元数据候选（对齐 _response_metadata_candidates：
// Python 从对象 attr/model_dump 取；Go 侧 ChatResponse 无隐藏参数面，恒空——
// 缓存观测在直连客户端下走 unknown 分支，行为等价）。
func responseMetadataCandidates(response *ChatResponse) []map[string]any {
	return nil
}

// extractCacheHitFromMapping 递归提取缓存标记（对齐 extract_cache_hit_from_mapping：
// 六别名/广度优先队列/ coerce）。
func extractCacheHitFromMapping(mapping map[string]any) *bool {
	aliases := map[string]bool{
		"cache_hit": true, "cachehit": true, "is_cached": true, "cached": true,
		"x-litellm-cache-hit": true, "litellm_cache_hit": true,
	}
	pending := []any{mapping}
	for len(pending) > 0 {
		candidate := pending[0]
		pending = pending[1:]
		m, ok := candidate.(map[string]any)
		if !ok {
			continue
		}
		for rawKey, rawValue := range m {
			key := strings.ToLower(trimSpacePy(rawKey))
			if aliases[key] {
				if coerced := coerceCacheFlag(rawValue); coerced != nil {
					return coerced
				}
			}
			if sub, ok := rawValue.(map[string]any); ok {
				pending = append(pending, sub)
			}
		}
	}
	return nil
}

// coerceCacheFlag 缓存标记类型强转（对齐 _coerce_cache_flag）。
func coerceCacheFlag(value any) *bool {
	switch v := value.(type) {
	case bool:
		return &v
	case float64:
		b := v != 0
		return &b
	case int:
		b := v != 0
		return &b
	case string:
		normalized := strings.ToLower(trimSpacePy(v))
		switch normalized {
		case "1", "true", "hit", "yes":
			b := true
			return &b
		case "0", "false", "miss", "no":
			b := false
			return &b
		}
	}
	return nil
}

// pythonTypeName Python 风格类型名（对齐 type(parsed).__name__）。
func pythonTypeName(v any) string {
	switch v.(type) {
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	case string:
		return "str"
	case float64, int:
		return "int"
	case bool:
		return "bool"
	default:
		return "NoneType"
	}
}

// minInt 钳制助手。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// PrintCacheStats 缓存统计输出（对齐 print_cache_stats：观测开关关闭直返；
// 六项指标按 dict 序渲染）。
func (r *TreeLLMRuntime) PrintCacheStats() {
	builder := r.builder
	settings := builder.settings
	state := builder.state
	if !settings.CacheObservability {
		return
	}
	knownTotal := state.CacheHits + state.CacheMisses
	observedHitRate := 0.0
	if knownTotal > 0 {
		observedHitRate = float64(state.CacheHits) / float64(knownTotal) * 100.0
	}
	lowerBoundHitRate := 0.0
	if state.LLMCalls > 0 {
		lowerBoundHitRate = float64(state.CacheHits) / float64(state.LLMCalls) * 100.0
	}
	type metricEntry struct {
		label string
		value string
	}
	metrics := []metricEntry{
		{"LLM calls", pyStr(state.LLMCalls)},
		{"Retry calls", pyStr(state.RetryCalls)},
		{"Cache hits/misses/unknown", fmt.Sprintf("%d/%d/%d", state.CacheHits, state.CacheMisses, state.CacheUnknown)},
		{"Observed hit rate (known only)", fmt.Sprintf("%.1f%%", observedHitRate)},
		{"Estimated hit rate lower bound", fmt.Sprintf("%.1f%%", lowerBoundHitRate)},
		{"Unique prompt fingerprints", pyStr(len(state.PromptFingerprints))},
	}
	lines := make([]string, 0, len(metrics))
	for _, m := range metrics {
		lines = append(lines, fmt.Sprintf("%s: %s", m.label, m.value))
	}
	console.Print(shared.NewRichPanel(pyJoin("\n", lines)))
}
