package symphony

// llm_usage.go Token 用量统计/连接探测/observer 工厂
// （一比一对齐 llm.py:327-606；身份哈希段 llm.py:502-536 已随 llm.go 落）。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// ModelConnectionProbeTimeoutSeconds 连接探测超时秒（对齐 llm.py:20）。
const ModelConnectionProbeTimeoutSeconds = 25

// ModelConnectionProbeMaxTokens 连接探测 token 上限（对齐 llm.py:21）。
const ModelConnectionProbeMaxTokens = 16

// ──────────────────────────── 结构体 ────────────────────────────

// LLMTokenUsageRecord 单次 LLM 请求的 token 用量（对齐 llm.py:327）。
type LLMTokenUsageRecord struct {
	Stage            string
	Operation        string
	Backend          string
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Source           string
}

// ToDict 投影（对齐 llm.py:336，键序照原文）。
func (r *LLMTokenUsageRecord) ToDict() map[string]any {
	return map[string]any{
		"stage":             r.Stage,
		"operation":         r.Operation,
		"backend":           r.Backend,
		"model":             r.Model,
		"prompt_tokens":     r.PromptTokens,
		"completion_tokens": r.CompletionTokens,
		"total_tokens":      r.TotalTokens,
		"source":            r.Source,
	}
}

// LLMTokenUsageTracker 线程安全用量累加器（对齐 llm.py:352）。
type LLMTokenUsageTracker struct {
	mu      sync.Mutex
	records []*LLMTokenUsageRecord
}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// tokenUsageTracker 全局用量追踪器（对齐 _TOKEN_USAGE_TRACKER）
	tokenUsageTracker = NewLLMTokenUsageTracker()
	// usageStage 当前统计 stage（ContextVar → context；批内无跨请求并发消费，
	// 以 mutex+变量承载并注明语言层差异 D-16.6a-2 同族）
	usageMu        sync.RWMutex
	usageStage     = "unknown"
	usageOperation any
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLLMTokenUsageTracker 构造。
func NewLLMTokenUsageTracker() *LLMTokenUsageTracker { return &LLMTokenUsageTracker{} }

// Add 追加一条记录（对齐 llm.py:358 add）。
func (t *LLMTokenUsageTracker) Add(record *LLMTokenUsageRecord) {
	// dataclass 默认 source="provider"（llm.py:334）——零值承载
	if record.Source == "" {
		record.Source = "provider"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.records = append(t.records, record)
}

// Reset 清空（对齐 llm.py:362 reset）。
func (t *LLMTokenUsageTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.records = nil
}

// Records 记录副本（对齐 llm.py:366 records）。
func (t *LLMTokenUsageTracker) Records() []*LLMTokenUsageRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]*LLMTokenUsageRecord, len(t.records))
	copy(out, t.records)
	return out
}

// Summary 聚合汇总（对齐 llm.py:370 summary：total/by_stage/by_operation/records，
// by_* 键排序）。
func (t *LLMTokenUsageTracker) Summary() map[string]any {
	records := t.Records()
	totals := emptyUsageTotals()
	byStage := map[string]map[string]any{}
	byOperation := map[string]map[string]any{}
	for _, record := range records {
		for _, bucket := range []map[string]any{
			totals,
			bucketFor(byStage, record.Stage),
			bucketFor(byOperation, record.Stage+"."+record.Operation),
		} {
			bucket["request_count"] = bucket["request_count"].(int) + 1
			bucket["prompt_tokens"] = bucket["prompt_tokens"].(int) + record.PromptTokens
			bucket["completion_tokens"] = bucket["completion_tokens"].(int) + record.CompletionTokens
			bucket["total_tokens"] = bucket["total_tokens"].(int) + record.TotalTokens
		}
	}
	return map[string]any{
		"total":        totals,
		"by_stage":     sortedBuckets(byStage),
		"by_operation": sortedBuckets(byOperation),
		"records":      recordDicts(records),
	}
}

// LLMUsageContext 进入用量统计 stage/operation 标注作用域（对齐 llm.py:415；
// 返回还原函数——Python contextmanager 的 Go 承载）。
func LLMUsageContext(stage string, operation any) func() {
	usageMu.Lock()
	usageStage = stage
	usageOperation = operation
	usageMu.Unlock()
	return func() {
		usageMu.Lock()
		usageStage = "unknown"
		usageOperation = nil
		usageMu.Unlock()
	}
}

// ResetLLMTokenUsage 清空全局用量（对齐 llm.py:427）。
func ResetLLMTokenUsage() { tokenUsageTracker.Reset() }

// GetLLMTokenUsageSummary 全局用量汇总（对齐 llm.py:431）。
func GetLLMTokenUsageSummary() map[string]any { return tokenUsageTracker.Summary() }

// ProbeModelConnection 验证配置的模型连接并保留错误契约（对齐 llm.py:437；
// Go 真身 swarm/common.ProbeModelConnection——invoker 注入式）。
func ProbeModelConnection(ctx context.Context, config *LLMConfig) error {
	model, err := config.CreateModel()
	if err != nil {
		return wrapProbeError(err)
	}
	invoker := func(maxTokens int, extraKwargs map[string]any) (any, error) {
		invokeOpts := []model_clients.InvokeOption{}
		if timeout, ok := extraKwargs["timeout"].(int); ok {
			invokeOpts = append(invokeOpts, model_clients.WithInvokeTimeout(float64(timeout)))
		}
		invokeOpts = append(invokeOpts, model_clients.WithInvokeMaxTokens(maxTokens))
		response, err := model.Invoke(ctx, model_clients.NewDictsMessagesParam([]map[string]any{
			{"role": "system", "content": "ping"},
			{"role": "user", "content": "connection probe"},
		}), invokeOpts...)
		if err != nil {
			return nil, err
		}
		// 对齐 Python probe_configured_model_connection 的属性读取链：
		// .content / .reasoning_content（reasoning 模型小额预算可能只产思维链）
		// / .usage_metadata.output_tokens（端点有效性证明）——map 形态承载
		probeResponse := map[string]any{"content": response.Content.Text()}
		if response.ReasoningContent != "" {
			probeResponse["reasoning_content"] = response.ReasoningContent
		}
		if response.UsageMetadata != nil {
			probeResponse["usage_metadata"] = map[string]any{
				"output_tokens": response.UsageMetadata.OutputTokens,
			}
		}
		return probeResponse, nil
	}
	_, probeErr := swarmcommon.ProbeModelConnection(invoker, []int{ModelConnectionProbeMaxTokens}, map[string]any{
		"timeout": ModelConnectionProbeTimeoutSeconds,
	})
	if probeErr != nil {
		return wrapProbeError(probeErr)
	}
	return nil
}

// CreateModelResponseObserver 桥接原生模型响应到既有用量追踪器
// （对齐 llm.py:475；返回 interfaces.ModelResponseObserver 闭包形态由适配层
// adapter.go 承载——此处返回内部回调，签名见 llm.py:477 observe(response, stage, operation)）。
func CreateModelResponseObserver(config *LLMConfig) func(response any, stage string, operation any) {
	return func(response any, stage string, operation any) {
		restore := LLMUsageContext(stage, operation)
		defer restore()
		opText := pyStrOf(operation)
		if opText == "" {
			opText = "orchestration"
		}
		recordUsageFromResponse(config, response, opText)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// emptyUsageTotals 空汇总桶（对齐 llm.py:394）。
func emptyUsageTotals() map[string]any {
	return map[string]any{"request_count": 0, "prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
}

// bucketFor 取桶（defaultdict 语义）。
func bucketFor(source map[string]map[string]any, key string) map[string]any {
	bucket, exists := source[key]
	if !exists {
		bucket = emptyUsageTotals()
		source[key] = bucket
	}
	return bucket
}

// sortedBuckets 键排序投影（对齐 dict(sorted(...))）。
func sortedBuckets(source map[string]map[string]any) map[string]map[string]any {
	keys := make([]string, 0, len(source))
	for key := range source {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make(map[string]map[string]any, len(keys))
	for _, key := range keys {
		out[key] = source[key]
	}
	return out
}

// recordDicts 批量投影。
func recordDicts(records []*LLMTokenUsageRecord) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, record := range records {
		out = append(out, record.ToDict())
	}
	return out
}

// recordUsageFromResponse 从响应提取用量并记账（对齐 llm.py:537；
// usage/raw.usage/usage_metadata 三级回落 + source 标注）。
func recordUsageFromResponse(config *LLMConfig, response any, operation string) {
	usage := extractField(response, "usage")
	source := "provider"
	if usage == nil {
		if raw := extractField(response, "raw"); raw != nil {
			usage = extractField(raw, "usage")
		}
	}
	if usage == nil {
		usage = extractField(response, "usage_metadata")
		if usage != nil {
			source = "usage_metadata"
		}
	}
	promptTokens := usageInt(usage, "prompt_tokens", "input_tokens")
	completionTokens := usageInt(usage, "completion_tokens", "output_tokens")
	totalTokens := usageInt(usage, "total_tokens")
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}
	finalSource := source
	if usage == nil {
		finalSource = "provider_missing_usage"
	}
	recordTokenUsage(config, operation, promptTokens, completionTokens, totalTokens, finalSource)
}

// recordTokenUsage 记账（对齐 llm.py:566；operation 覆盖序 + max(0,·)）。
func recordTokenUsage(config *LLMConfig, operation string, promptTokens, completionTokens, totalTokens int, source string) {
	usageMu.RLock()
	stage := usageStage
	operationOverride := usageOperation
	usageMu.RUnlock()
	finalOperation := operation
	if operationOverride != nil {
		finalOperation = pyStrOf(operationOverride)
	}
	tokenUsageTracker.Add(&LLMTokenUsageRecord{
		Stage:            stage,
		Operation:        finalOperation,
		Backend:          config.Backend(),
		Model:            config.Model,
		PromptTokens:     maxInt0(promptTokens),
		CompletionTokens: maxInt0(completionTokens),
		TotalTokens:      maxInt0(totalTokens),
		Source:           source,
	})
}

// usageInt 多名尝试取 int（对齐 llm.py:590 _usage_int；dict/属性双形态）。
func usageInt(usage any, names ...string) int {
	if usage == nil {
		return 0
	}
	for _, name := range names {
		value := extractField(usage, name)
		if m, isMap := usage.(map[string]any); isMap {
			value = m[name]
		}
		switch v := value.(type) {
		case int:
			return v
		case int64:
			return int(v)
		case float64:
			return int(v)
		case string:
			var parsed int
			if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &parsed); err == nil {
				return parsed
			}
		}
	}
	return 0
}

// extractField 属性/字典双形态取字段（getattr 承载）。
func extractField(value any, name string) any {
	if value == nil {
		return nil
	}
	if m, isMap := value.(map[string]any); isMap {
		return m[name]
	}
	data, err := jsonMarshalNoEscape(value)
	if err != nil {
		return nil
	}
	var probe map[string]any
	if jsonUnmarshalInto(data, &probe) != nil {
		return nil
	}
	return probe[name]
}

// maxInt0 钳非负。
func maxInt0(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

// wrapProbeError 探测失败包装（对齐 llm.py:458-470：BaseError 透传语义在 Go
// 无异常分类——统一 MODEL_CALL_FAILED 文案承载，语言层偏差登记）。
func wrapProbeError(err error) error {
	reason := strings.TrimSpace(err.Error())
	if reason == "" {
		reason = fmt.Sprintf("%T", err)
	}
	return fmt.Errorf("%s", reason)
}

var _ = corellm.Model{} // 保留 import（CreateModel 链）
