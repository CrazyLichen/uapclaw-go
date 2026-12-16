package usage

import (
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SystemPromptSection 系统提示词分节三元组（category, text, carrier）。
// Python: analyzer.py analyze 的 system_prompt_sections 参数元素
type SystemPromptSection struct {
	// Category 分类（system_prompt / skills / memory 等，归一后生效）
	Category string
	// Text 分节内容
	Text string
	// Carrier 承载体标识，缺省 system_message
	Carrier string
}

// AnalyzeParams analyze/analyze_from_report 的公共参数面（Python kwargs → 结构体）。
type AnalyzeParams struct {
	// RequestID 请求标识
	RequestID string
	// SessionID 会话标识
	SessionID string
	// Phase 采集时点，缺省 PhasePreCall
	Phase string
	// Provider 模型提供方
	Provider string
	// AgentID agent 标识
	AgentID string
	// Sequence 会话内序号
	Sequence int
	// ProviderInputTokens provider 权威输入量，nil 表示未上报
	ProviderInputTokens *int
	// Usage provider 上报的本轮用量（装配 request_kv_cache 段），nil 表示未上报
	Usage *llm_schema.UsageMetadata
	// SystemPromptSections 系统提示词分节，nil 走整条系统消息路径
	SystemPromptSections []SystemPromptSection
	// KVCache KV cache 四段
	KVCache map[string]any
	// Deployment 部署端点
	Deployment string
	// MeasurementCache 量测缓存（SessionModelContext 持有），nil 表示不用缓存
	MeasurementCache map[string]token.TokenMeasurement
	// MeasurementCacheInfo 命中信息收集器（reused_parts/recomputed_parts），nil 表示不收集
	MeasurementCacheInfo map[string]any
	// ContextSnapshotID 快照标识
	ContextSnapshotID string
	// ContextChanges 变化段
	ContextChanges map[string]any
	// Attribution 归属字典
	Attribution map[string]any
}

// ContextUsageAnalyzer 本地分类估算 + provider 权威总量对账。
// Python: usage/analyzer.py ContextUsageAnalyzer
type ContextUsageAnalyzer struct {
	// tokenCounter token 计数器
	tokenCounter token.TokenCounter
	// model 计量所用模型名
	model string
	// contextWindowLimit 窗口上限，nil 表示未知
	contextWindowLimit *int
}

// fragmentAlloc 分摊结果（category + 计量 + carrier）。
// Python: _split_fragment_measurement 返回元素
type fragmentAlloc struct {
	category    string
	measurement token.TokenMeasurement
	carrier     string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewContextUsageAnalyzer 构造分析器。
// Python: ContextUsageAnalyzer(token_counter, *, model="", context_window_limit=None)
func NewContextUsageAnalyzer(counter token.TokenCounter, model string, contextWindowLimit *int) *ContextUsageAnalyzer {
	// 计数器不可用时按 Python :1573 语义落 StringLengthCounter 兜底
	if counter == nil {
		counter = token.NewStringLengthCounter(model, "counter_unavailable")
	}
	return &ContextUsageAnalyzer{
		tokenCounter:       counter,
		model:              model,
		contextWindowLimit: contextWindowLimit,
	}
}

// Analyze 现量路径（report 缺失时的 fallback）。
// Python: ContextUsageAnalyzer.analyze (analyzer.py L39-228)
func (a *ContextUsageAnalyzer) Analyze(window *ceiface.ContextWindow, params AnalyzeParams) ContextUsageSnapshot {
	parts := map[string]ContextPartUsage{}

	// ① 系统提示词/技能分桶（:61-102）
	grouped := map[string][]token.TokenMeasurement{
		CategorySystemPrompt: {},
		CategorySkills:       {},
	}
	carriers := map[string][]string{
		CategorySystemPrompt: {},
		CategorySkills:       {},
	}
	if params.SystemPromptSections == nil {
		grouped[CategorySystemPrompt] = append(grouped[CategorySystemPrompt],
			a.measureCached(CategorySystemPrompt, "system_prompt", func() token.TokenMeasurement {
				return token.Measure(a.tokenCounter, func() (int, error) {
					return a.tokenCounter.CountMessages(window.SystemMessages, a.model)
				}, a.model)
			}, params.MeasurementCache, params.MeasurementCacheInfo))
		carriers[CategorySystemPrompt] = append(carriers[CategorySystemPrompt], "system_message")
		grouped[CategorySkills] = append(grouped[CategorySkills], token.NotReportedMeasurement())
	} else {
		for _, section := range params.SystemPromptSections {
			normalized := normalizeCategory(section.Category)
			if normalized != CategorySystemPrompt && normalized != CategorySkills {
				normalized = CategorySystemPrompt
			}
			carrier := section.Carrier
			if carrier == "" {
				carrier = "system_message"
			}
			grouped[normalized] = append(grouped[normalized],
				a.measureCached(normalized, map[string]any{"text": section.Text, "carrier": carrier}, func() token.TokenMeasurement {
					return token.Measure(a.tokenCounter, func() (int, error) {
						return a.tokenCounter.Count(section.Text, a.model)
					}, a.model)
				}, params.MeasurementCache, params.MeasurementCacheInfo))
			carriers[normalized] = append(carriers[normalized], carrier)
		}
	}

	// ② 消息分类：附件 fragment 分摊 / 归类 / 普通消息（:104-142）
	ordinaryMessages := make([]llm_schema.BaseMessage, 0)
	for _, message := range window.ContextMessages {
		metadata := message.GetMetadata()
		if metadata == nil {
			metadata = map[string]any{}
		}
		fragments, _ := metadata["_context_usage_fragments"].([]any)
		if len(fragments) > 0 {
			attachmentMeasurement := a.measureCached("attachments", message, func() token.TokenMeasurement {
				return token.Measure(a.tokenCounter, func() (int, error) {
					return a.tokenCounter.CountMessages([]llm_schema.BaseMessage{message}, a.model)
				}, a.model)
			}, params.MeasurementCache, params.MeasurementCacheInfo)
			for _, alloc := range a.splitFragmentMeasurement(attachmentMeasurement, fragments) {
				grouped[alloc.category] = append(grouped[alloc.category], alloc.measurement)
				carriers[alloc.category] = append(carriers[alloc.category], alloc.carrier)
			}
			continue
		}
		attachmentCategory, _ := metadata["_context_usage_category"].(string)
		if attachmentCategory == "" {
			ordinaryMessages = append(ordinaryMessages, message)
			continue
		}
		normalized := normalizeCategory(attachmentCategory)
		if normalized == CategorySystemPrompt || normalized == CategorySkills {
			grouped[normalized] = append(grouped[normalized],
				a.measureCached(normalized, message, func() token.TokenMeasurement {
					return token.Measure(a.tokenCounter, func() (int, error) {
						return a.tokenCounter.CountMessages([]llm_schema.BaseMessage{message}, a.model)
					}, a.model)
				}, params.MeasurementCache, params.MeasurementCacheInfo))
			carrier, _ := metadata["_context_usage_carrier"].(string)
			if carrier == "" {
				carrier = "context_message"
			}
			carriers[normalized] = append(carriers[normalized], carrier)
		} else {
			ordinaryMessages = append(ordinaryMessages, message)
		}
	}

	// ③ 分类装配（:144-172）
	for _, category := range []string{CategorySystemPrompt, CategorySkills} {
		parts[category] = a.part(category, mergeMeasurements(grouped[category]), mergeCarriers(carriers[category]))
	}
	parts[CategoryTools] = a.part(CategoryTools,
		a.measureCached(CategoryTools, "tools", func() token.TokenMeasurement {
			return token.Measure(a.tokenCounter, func() (int, error) {
				return a.tokenCounter.CountTools(window.Tools, a.model)
			}, a.model)
		}, params.MeasurementCache, params.MeasurementCacheInfo),
		"tools")
	parts[CategoryMessages] = a.part(CategoryMessages,
		a.measureCached(CategoryMessages, "ordinary_messages", func() token.TokenMeasurement {
			return token.Measure(a.tokenCounter, func() (int, error) {
				return a.tokenCounter.CountMessages(ordinaryMessages, a.model)
			}, a.model)
		}, params.MeasurementCache, params.MeasurementCacheInfo),
		"context_message")

	// ④ provider 权威总量对账 + 总量/占比（:174-201）
	localTotal := 0
	for _, part := range parts {
		localTotal += part.Tokens
	}
	attributeProviderRemainderToMessages(parts, params.ProviderInputTokens, a.usesFallbackMeasurement())
	totalTokens := localTotal
	if params.ProviderInputTokens != nil {
		totalTokens = *params.ProviderInputTokens
	}
	totalSource := mergeSource(parts)
	if params.ProviderInputTokens != nil {
		totalSource = "provider_usage"
	}
	inputDenominator := localTotal
	if params.ProviderInputTokens != nil {
		inputDenominator = *params.ProviderInputTokens
	}
	for name, part := range parts {
		part.PercentageOfWindow = ratio(&part.Tokens, a.contextWindowLimit)
		part.PercentageOfInput = ratio(&part.Tokens, &inputDenominator)
		parts[name] = part
	}

	// ⑤ 窗口用量段（:189-199）
	windowUsage := ContextWindowUsage{
		LimitTokens:               a.contextWindowLimit,
		InputTokens:               &totalTokens,
		TokensSource:              totalSource,
		LocalEstimatedInputTokens: localTotal,
		ContextSnapshotID:         params.ContextSnapshotID,
	}
	if params.ProviderInputTokens != nil {
		delta := *params.ProviderInputTokens - localTotal
		windowUsage.ReconciliationDeltaTokens = &delta
	}
	if a.contextWindowLimit != nil && totalTokens > 0 {
		occupancy := float64(totalTokens) / float64(*a.contextWindowLimit)
		windowUsage.OccupancyRate = &occupancy
	}

	// ⑥ 快照组装（:202-228）
	categorySource := mergeSource(parts)
	tokenizerIdent := mergeTokenizer(parts)
	snapshot := ContextUsageSnapshot{
		EventType:             EventTypeContextUsage,
		SchemaVersion:         SchemaVersion,
		Phase:                 phaseOrDefault(params.Phase),
		RequestID:             params.RequestID,
		SessionID:             params.SessionID,
		AgentID:               params.AgentID,
		Sequence:              params.Sequence,
		RequestCache:          RequestCacheFromUsage(params.Usage),
		Provider:              params.Provider,
		Model:                 a.model,
		Deployment:            params.Deployment,
		Timestamp:             time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
		ContextSnapshotID:     params.ContextSnapshotID,
		ContextChanges:        emptyIfNil(params.ContextChanges),
		MeasurementCache:      publicCacheInfo(params.MeasurementCacheInfo),
		ContextWindow:         windowUsage,
		Parts:                 parts,
		KVCache:               emptyIfNilAny(params.KVCache),
		SessionKVCacheHitRate: sessionKVCacheHitRate(params.KVCache),
		Measurement: &ContextUsageMeasurement{
			CategorySource:     categorySource,
			TotalSource:        totalSource,
			Tokenizer:          tokenizerIdent,
			Estimated:          anyEstimated(parts),
			AuthoritativeTotal: params.ProviderInputTokens != nil,
			MeasurementVersion: MeasurementVersionV1,
			ContextSnapshotID:  params.ContextSnapshotID,
		},
	}
	// 归属字段最后覆盖：Python 在构造参数里展开 _attribution_fields(attribution)
	applyAttributionFields(&snapshot, params.Attribution)
	// 前端 product_session_id 必填非空：归属未提供时回落 session_id（22.5 兜底语义）
	if snapshot.ProductSessionID == "" {
		snapshot.ProductSessionID = snapshot.SessionID
	}
	return snapshot
}

// AnalyzeFromReport 报表路径：不调 tokenizer，post_call/post_compact 用，
// 并发上下文变更不会替换已冻结的报表。
// Python: ContextUsageAnalyzer.analyze_from_report (analyzer.py L273-354)
func (a *ContextUsageAnalyzer) AnalyzeFromReport(report *ContextWindowTokenReport, params AnalyzeParams) ContextUsageSnapshot {
	parts := make(map[string]ContextPartUsage, len(report.Parts))
	for name, part := range report.Parts {
		parts[name] = part
	}
	localTotal := report.ContextWindow.LocalEstimatedInputTokens
	proportional := a.usesFallbackMeasurement() || isFallbackSource(report.Measurement.CategorySource)
	attributeProviderRemainderToMessages(parts, params.ProviderInputTokens, proportional)
	totalTokens := localTotal
	if params.ProviderInputTokens != nil {
		totalTokens = *params.ProviderInputTokens
	}
	totalSource := report.ContextWindow.TokensSource
	if params.ProviderInputTokens != nil {
		totalSource = "provider_usage"
	}
	denominator := localTotal
	if params.ProviderInputTokens != nil {
		denominator = *params.ProviderInputTokens
	}
	limit := report.ContextWindow.LimitTokens
	for name, part := range parts {
		part.PercentageOfWindow = ratio(&part.Tokens, limit)
		part.PercentageOfInput = ratio(&part.Tokens, &denominator)
		parts[name] = part
	}

	// context_window 用 report 值 + update 五字段（:311-322）
	contextWindow := report.ContextWindow
	contextWindow.InputTokens = &totalTokens
	contextWindow.TokensSource = totalSource
	if limit != nil && totalTokens > 0 {
		occupancy := float64(totalTokens) / float64(*limit)
		contextWindow.OccupancyRate = &occupancy
	}
	if params.ProviderInputTokens != nil {
		delta := *params.ProviderInputTokens - localTotal
		contextWindow.ReconciliationDeltaTokens = &delta
	}
	contextWindow.ContextSnapshotID = report.ContextSnapshotID

	// measurement 用 report 值 + update 五字段（:323-334）
	measurement := report.Measurement
	measurement.CategorySource = mergeSource(parts)
	measurement.TotalSource = totalSource
	measurement.Estimated = anyEstimated(parts)
	measurement.AuthoritativeTotal = params.ProviderInputTokens != nil
	measurement.ContextSnapshotID = report.ContextSnapshotID

	snapshot := ContextUsageSnapshot{
		EventType:             EventTypeContextUsage,
		SchemaVersion:         SchemaVersion,
		Phase:                 phaseOrDefault(params.Phase),
		RequestID:             params.RequestID,
		SessionID:             params.SessionID,
		AgentID:               params.AgentID,
		Sequence:              params.Sequence,
		RequestCache:          RequestCacheFromUsage(params.Usage),
		Provider:              params.Provider,
		Model:                 a.model,
		Deployment:            params.Deployment,
		Timestamp:             time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
		ContextSnapshotID:     report.ContextSnapshotID,
		ContextChanges:        report.ContextChanges,
		MeasurementCache:      report.MeasurementCacheInfo,
		ContextWindow:         contextWindow,
		Parts:                 parts,
		KVCache:               emptyIfNilAny(params.KVCache),
		SessionKVCacheHitRate: sessionKVCacheHitRate(params.KVCache),
		Measurement:           &measurement,
	}
	// 归属回退：attribution 为空时用 report 自身字段（Python :339 attribution or report.model_dump()）
	attribution := params.Attribution
	if attribution == nil {
		attribution = attributionFromReport(report)
	}
	applyAttributionFields(&snapshot, attribution)
	// 前端 product_session_id 必填非空：归属未提供时回落 session_id（22.5 兜底语义）
	if snapshot.ProductSessionID == "" {
		snapshot.ProductSessionID = snapshot.SessionID
	}
	return snapshot
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// phaseOrDefault phase 缺省 pre_call。
// Python: analyze 的 phase: str = "pre_call"
func phaseOrDefault(phase string) string {
	if phase == "" {
		return PhasePreCall
	}
	return phase
}

// splitFragmentMeasurement 把整条承载消息的计量按片段文本长度比例分摊，
// 余数记到最后一片，保持承载总量不变。
// Python: _split_fragment_measurement (analyzer.py L230-271)
func (a *ContextUsageAnalyzer) splitFragmentMeasurement(measurement token.TokenMeasurement, fragments []any) []fragmentAlloc {
	valid := make([]map[string]any, 0, len(fragments))
	for _, fragment := range fragments {
		if m, ok := fragment.(map[string]any); ok {
			valid = append(valid, m)
		}
	}
	if len(valid) == 0 {
		return []fragmentAlloc{{category: CategorySystemPrompt, measurement: measurement, carrier: "context_message"}}
	}
	weights := make([]int, len(valid))
	totalWeight := 0
	for i, fragment := range valid {
		text, _ := fragment["text"].(string)
		weights[i] = len([]rune(text))
		if weights[i] < 1 {
			weights[i] = 1
		}
		totalWeight += weights[i]
	}
	remaining := measurement.Tokens
	result := make([]fragmentAlloc, 0, len(valid))
	for index, fragment := range valid {
		tokens := remaining
		if index != len(valid)-1 {
			tokens = measurement.Tokens * weights[index] / totalWeight
		}
		remaining -= tokens
		rawCategory, _ := fragment["category"].(string)
		if rawCategory == "" {
			rawCategory = CategorySystemPrompt
		}
		normalized := normalizeCategory(rawCategory)
		if normalized != CategorySystemPrompt && normalized != CategorySkills {
			normalized = CategorySystemPrompt
		}
		carrier, _ := fragment["carrier"].(string)
		if carrier == "" {
			carrier = "context_message"
		}
		result = append(result, fragmentAlloc{
			category: normalized,
			measurement: token.TokenMeasurement{
				Tokens:                 tokens,
				Source:                 measurement.Source,
				Estimated:              measurement.Estimated,
				Tokenizer:              measurement.Tokenizer,
				Model:                  measurement.Model,
				FallbackReason:         measurement.FallbackReason,
				FallbackTokenizerModel: measurement.FallbackTokenizerModel,
			},
			carrier: carrier,
		})
	}
	return result
}

// isFallbackSource 来源是否非模型原生 tokenizer（后缀 _fallback）。
// Python: _is_fallback_source (analyzer.py L398-409)
func isFallbackSource(source string) bool {
	normalized := strings.ToLower(strings.TrimSpace(source))
	return strings.HasSuffix(normalized, "_fallback")
}

// usesFallbackMeasurement 计数器是否 fallback 计量。
// Python: _uses_fallback_measurement (analyzer.py L410-412)
func (a *ContextUsageAnalyzer) usesFallbackMeasurement() bool {
	if reporter, ok := a.tokenCounter.(token.MeasurementReporter); ok {
		return isFallbackSource(reporter.MeasurementSource())
	}
	return false
}

// attributeProviderRemainderToMessages provider 权威总量对账。
// proportional=true：本地为 fallback 计量，按比例缩放全部分类 + 最大余数补齐；
// proportional=false：固定分类不动、差额全部记 messages（residual 形态）。
// Python: _attribute_provider_remainder_to_messages (analyzer.py L413-495)
func attributeProviderRemainderToMessages(parts map[string]ContextPartUsage, providerInputTokens *int, proportional bool) {
	if providerInputTokens == nil {
		return
	}
	providerTotal := *providerInputTokens
	if providerTotal < 0 {
		providerTotal = 0
	}
	if proportional {
		localTotal := 0
		for _, part := range parts {
			if part.Tokens > 0 {
				localTotal += part.Tokens
			}
		}
		// 自定义计数器完全没有本地计量时：权威总量显式标记为未归属（:469-477）
		if localTotal == 0 {
			messages := parts[CategoryMessages]
			messages.Tokens = providerTotal
			messages.Source = "provider_usage_unattributed"
			messages.MeasurementSource = "provider_usage_unattributed"
			messages.Estimated = true
			messages.FallbackReason = "provider_total_without_local_measurement"
			parts[CategoryMessages] = messages
			return
		}
		// 固定声明序（system_prompt/tools/skills/messages）替代 Python dict 插入序，
		// 保证 map 迭代无序下的 tie-break 稳定
		fixedOrder := []string{CategorySystemPrompt, CategoryTools, CategorySkills, CategoryMessages}
		names := make([]string, 0, len(parts))
		partOrder := map[string]int{}
		orderIndex := 0
		for _, name := range fixedOrder {
			if _, ok := parts[name]; ok {
				names = append(names, name)
				partOrder[name] = orderIndex
				orderIndex++
			}
		}
		scaledTokens := map[string]float64{}
		allocations := map[string]int{}
		for _, name := range names {
			part := parts[name]
			tokens := part.Tokens
			if tokens < 0 {
				tokens = 0
			}
			scaledTokens[name] = float64(providerTotal) * float64(tokens) / float64(localTotal)
			allocations[name] = int(scaledTokens[name])
		}
		remaining := providerTotal
		for _, name := range names {
			remaining -= allocations[name]
		}
		// 最大余数排序保持分类合计严格等于权威总量
		sort.SliceStable(names, func(i, j int) bool {
			di := scaledTokens[names[i]] - float64(allocations[names[i]])
			dj := scaledTokens[names[j]] - float64(allocations[names[j]])
			if di != dj {
				return di > dj
			}
			return partOrder[names[i]] < partOrder[names[j]]
		})
		if remaining > len(names) {
			remaining = len(names)
		}
		for _, name := range names[:remaining] {
			allocations[name]++
		}
		for name, part := range parts {
			if part.Tokens <= 0 && allocations[name] <= 0 {
				continue
			}
			part.Tokens = allocations[name]
			part.Source = "provider_usage_proportional"
			part.MeasurementSource = "provider_usage_proportional"
			part.Estimated = true
			part.FallbackReason = "provider_total_proportional_reconciliation"
			parts[name] = part
		}
		return
	}
	// 非比例：固定分类不动，差额记 messages（:479-495）
	messages, ok := parts[CategoryMessages]
	if !ok {
		return
	}
	fixedTokens := 0
	for name, part := range parts {
		if name != CategoryMessages {
			fixedTokens += part.Tokens
		}
	}
	residualTokens := providerTotal - fixedTokens
	messages.Tokens = residualTokens
	if residualTokens < 0 {
		messages.Tokens = 0
	}
	messages.Source = "provider_usage_residual"
	messages.MeasurementSource = "provider_usage_residual"
	messages.Estimated = true
	if residualTokens >= 0 {
		messages.FallbackReason = "provider_total_residual"
	} else {
		messages.FallbackReason = "provider_total_below_fixed_categories"
	}
	parts[CategoryMessages] = messages
}

// sessionKVCacheHitRate 从 kv_cache.session.weighted_hit_rate 读命中率。
// Python: _session_kv_cache_hit_rate (analyzer.py L497-507)
func sessionKVCacheHitRate(kvCache map[string]any) *float64 {
	if kvCache == nil {
		return nil
	}
	sessionUsage, ok := kvCache["session"].(map[string]any)
	if !ok {
		return nil
	}
	value, ok := sessionUsage["weighted_hit_rate"].(float64)
	if !ok {
		return nil
	}
	return &value
}

// measureCached 单逻辑输入量测，仅复用 token 结果。
// Python: _measure_cached (analyzer.py L509-536)
func (a *ContextUsageAnalyzer) measureCached(partName string, value any, measure func() token.TokenMeasurement,
	measurementCache map[string]token.TokenMeasurement, cacheInfo map[string]any) token.TokenMeasurement {
	if measurementCache == nil {
		measurement := measure()
		recordCacheInfo(cacheInfo, partName, false)
		return measurement
	}
	key := a.measurementKey(partName, value)
	if cached, ok := measurementCache[key]; ok {
		recordCacheInfo(cacheInfo, partName, true)
		return cached
	}
	measurement := measure()
	measurementCache[key] = measurement
	recordCacheInfo(cacheInfo, partName, false)
	return measurement
}

// measurementKey 计量缓存键：counter 类型/tokenizer/model/"measurement-v1"/part/payload 的 sha256。
// Python: _measurement_key (analyzer.py L538-550)
func (a *ContextUsageAnalyzer) measurementKey(partName string, value any) string {
	payload, _ := json.Marshal(canonicalize(value))
	counterType := fmt.Sprintf("%T", a.tokenCounter)
	counterTokenizer := ""
	if reporter, ok := a.tokenCounter.(token.MeasurementReporter); ok {
		counterTokenizer = reporter.MeasurementTokenizer()
	}
	identity := strings.Join([]string{
		counterType,
		counterTokenizer,
		a.model,
		"measurement-v1",
		partName,
		string(payload),
	}, ":")
	sum := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("%x", sum)
}

// canonicalize 序列化前归一：map 键排序、列表递归。
// Python: _canonicalize (analyzer.py L552-566)
func canonicalize(value any) any {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(v))
		for _, key := range keys {
			out[key] = canonicalize(v[key])
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = canonicalize(item)
		}
		return out
	}
	return value
}

// recordCacheInfo 命中信息记账。Python: _record_cache_info (analyzer.py L568-576)
func recordCacheInfo(cacheInfo map[string]any, partName string, hit bool) {
	if cacheInfo == nil {
		return
	}
	bucket := "recomputed_parts"
	if hit {
		bucket = "reused_parts"
	}
	existing, _ := cacheInfo[bucket].([]string)
	for _, name := range existing {
		if name == partName {
			return
		}
	}
	cacheInfo[bucket] = append(existing, partName)
}

// publicCacheInfo 命中信息公共化（hit: full/partial/miss）。Python: _public_cache_info (analyzer.py L577-584)
func publicCacheInfo(cacheInfo map[string]any) map[string]any {
	if len(cacheInfo) == 0 {
		return map[string]any{"hit": "miss", "reused_parts": []string{}, "recomputed_parts": []string{}}
	}
	reused, _ := cacheInfo["reused_parts"].([]string)
	recomputed, _ := cacheInfo["recomputed_parts"].([]string)
	sortedReused := append([]string{}, reused...)
	sortedRecomputed := append([]string{}, recomputed...)
	sort.Strings(sortedReused)
	sort.Strings(sortedRecomputed)
	hit := "miss"
	switch {
	case len(sortedReused) > 0 && len(sortedRecomputed) == 0:
		hit = "full"
	case len(sortedReused) > 0:
		hit = "partial"
	}
	return map[string]any{"hit": hit, "reused_parts": sortedReused, "recomputed_parts": sortedRecomputed}
}

// normalizeCategory 归一分类：未知落 SYSTEM_PROMPT，MEMORY 折进 SYSTEM_PROMPT。
// Python: _normalize_category (analyzer.py L586-594)
func normalizeCategory(category string) string {
	switch category {
	case CategorySystemPrompt, CategoryTools, CategorySkills, CategoryMessages:
		return category
	case CategoryMemory:
		return CategorySystemPrompt
	}
	return CategorySystemPrompt
}

// mergeMeasurements 聚合多条计量：单一来源保持，混合记 "mixed"。
// Python: _merge_measurements (analyzer.py L596-613)
func mergeMeasurements(measurements []token.TokenMeasurement) token.TokenMeasurement {
	if len(measurements) == 0 {
		return token.NotReportedMeasurement()
	}
	sources := map[string]bool{}
	tokenizers := map[string]bool{}
	reasons := map[string]bool{}
	fallbackModels := map[string]bool{}
	total := 0
	estimated := false
	for _, item := range measurements {
		sources[item.Source] = true
		if item.Tokenizer != "" {
			tokenizers[item.Tokenizer] = true
		}
		if item.FallbackReason != "" {
			reasons[item.FallbackReason] = true
		}
		if item.FallbackTokenizerModel != "" {
			fallbackModels[item.FallbackTokenizerModel] = true
		}
		total += item.Tokens
		if item.Estimated {
			estimated = true
		}
	}
	out := token.TokenMeasurement{
		Tokens:    total,
		Estimated: estimated,
	}
	if len(sources) == 1 {
		for source := range sources {
			out.Source = source
		}
	} else {
		out.Source = "mixed"
	}
	out.Tokenizer = singleOrMixed(tokenizers)
	out.FallbackReason = singleOrMixed(reasons)
	out.FallbackTokenizerModel = singleOrMixed(fallbackModels)
	return out
}

// mergeCarriers 聚合承载体：单一保持，混合记 "mixed"，全空缺省 system_message。
// Python: _merge_carriers (analyzer.py L615-620)
func mergeCarriers(carriers []string) string {
	values := map[string]bool{}
	for _, carrier := range carriers {
		if carrier != "" {
			values[carrier] = true
		}
	}
	if len(values) == 0 {
		return "system_message"
	}
	if len(values) == 1 {
		for value := range values {
			return value
		}
	}
	return "mixed"
}

// mergeSource 聚合来源：单一保持，混合记 "mixed"，全 not_reported 记 not_reported。
// Python: _merge_source (analyzer.py L622-626)
func mergeSource(parts map[string]ContextPartUsage) string {
	sources := map[string]bool{}
	for _, part := range parts {
		if part.Source != "not_reported" {
			sources[part.Source] = true
		}
	}
	if len(sources) == 1 {
		for source := range sources {
			return source
		}
	}
	if len(sources) > 1 {
		return "mixed"
	}
	return "not_reported"
}

// mergeTokenizer 聚合计分器标识。Python: _merge_tokenizer (analyzer.py L627-631)
func mergeTokenizer(parts map[string]ContextPartUsage) *string {
	tokenizers := map[string]bool{}
	for _, part := range parts {
		if part.Tokenizer != "" {
			tokenizers[part.Tokenizer] = true
		}
	}
	if len(tokenizers) == 1 {
		for value := range tokenizers {
			return &value
		}
	}
	if len(tokenizers) > 1 {
		mixed := "mixed"
		return &mixed
	}
	return nil
}

// ratio 安全比值。Python: _ratio (analyzer.py L632-636)
func ratio(numerator, denominator *int) *float64 {
	if numerator == nil || denominator == nil || *denominator <= 0 {
		return nil
	}
	value := float64(*numerator) / float64(*denominator)
	return &value
}

// part 构造分类条目。Python: _part (analyzer.py L379-397)
func (a *ContextUsageAnalyzer) part(category string, measurement token.TokenMeasurement, carrier string) ContextPartUsage {
	return ContextPartUsage{
		Category:               category,
		Tokens:                 measurement.Tokens,
		Estimated:              measurement.Estimated,
		Tokenizer:              measurement.Tokenizer,
		Carrier:                carrier,
		Source:                 measurement.Source,
		MeasurementSource:      measurement.Source,
		FallbackReason:         measurement.FallbackReason,
		FallbackTokenizerModel: measurement.FallbackTokenizerModel,
	}
}

// attributionFromReport 从报表自身提取稳定归属键。
// Python :339 attribution or report.model_dump()——report 的归属键尚未落库前为空集，
// 键内容随报表归属字段落地补齐（Task 5 report 装配时同步）。
func attributionFromReport(report *ContextWindowTokenReport) map[string]any {
	return map[string]any{}
}

// anyEstimated 是否存在估算分类。
// Python: any(part.estimated for part in parts.values() if part.source != "not_reported")
func anyEstimated(parts map[string]ContextPartUsage) bool {
	for _, part := range parts {
		if part.Source != "not_reported" && part.Estimated {
			return true
		}
	}
	return false
}

// emptyIfNil nil map 补成空 map（JSON 序列化为 {} 而非 null）。
func emptyIfNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// emptyIfNilAny 同 emptyIfNil（kv_cache 用）。
func emptyIfNilAny(m map[string]any) map[string]any {
	return emptyIfNil(m)
}

// singleOrMixed 单元素集合取值，多元素记 mixed，空集空串。
func singleOrMixed(values map[string]bool) string {
	if len(values) == 1 {
		for value := range values {
			return value
		}
	}
	if len(values) > 1 {
		return "mixed"
	}
	return ""
}
// ──────────────────────────── 非导出函数 ────────────────────────────

// applyAttributionFields 把归属字典里存在的稳定 owner/血缘字段写进快照。
// 只覆盖键存在的项，其余保留调用方算出的缺省值。
// Python: ContextUsageAnalyzer._attribution_fields (analyzer.py L357-380)
func applyAttributionFields(snapshot *ContextUsageSnapshot, attribution map[string]any) {
	if snapshot == nil || attribution == nil {
		return
	}
	if v, ok := attributionString(attribution, "product_session_id"); ok {
		snapshot.ProductSessionID = v
	}
	if v, ok := attributionString(attribution, "execution_session_id"); ok {
		snapshot.ExecutionSessionID = v
	}
	if v, ok := attributionString(attribution, "context_owner_id"); ok {
		snapshot.ContextOwnerID = v
	}
	if v, ok := attributionString(attribution, "agent_id"); ok {
		snapshot.AgentID = v
	}
	if v, ok := attributionString(attribution, "team_id"); ok {
		snapshot.TeamID = v
	}
	if v, ok := attributionString(attribution, "member_name"); ok {
		snapshot.MemberName = v
	}
	if v, ok := attributionString(attribution, "invocation_id"); ok {
		snapshot.InvocationID = v
	}
	if v, ok := attributionString(attribution, "parent_invocation_id"); ok {
		snapshot.ParentInvocationID = v
	}
	if v, ok := attributionString(attribution, "delegation_id"); ok {
		snapshot.DelegationID = v
	}
	if v, ok := attributionString(attribution, "cache_identity"); ok {
		snapshot.CacheIdentity = v
	}
	if v, ok := attributionString(attribution, "parent_cache_identity"); ok {
		snapshot.ParentCacheIdentity = v
	}
	if v, ok := attributionString(attribution, "cache_mode"); ok {
		snapshot.CacheMode = v
	}
	if v, ok := attributionString(attribution, "cache_scope"); ok {
		snapshot.CacheScope = v
	}
	if path, ok := attributionAgentPath(attribution); ok {
		snapshot.AgentPath = path
	}
	if depth, ok := attributionIntValue(attribution, "depth"); ok {
		snapshot.Depth = depth
	}
}

// attributionString 读取归属字典里的字符串值。
// Python 的 _attribution_fields 是 `if name in values` 而非类型守卫：键存在即覆盖，
// 值为 None 时也要把字段清成零值（pydantic Optional[str] 收 None）。
// 非字符串值同样按零值覆盖，保持"键存在即生效"的语义。
// Python: usage/analyzer.py L357-373
func attributionString(m map[string]any, key string) (string, bool) {
	raw, ok := m[key]
	if !ok {
		return "", false
	}
	s, _ := raw.(string)
	return s, true
}

// attributionAgentPath 读取归属字典里的 agent_path（[]string 或 []any）。
func attributionAgentPath(m map[string]any) ([]string, bool) {
	raw, ok := m["agent_path"]
	if !ok {
		return nil, false
	}
	switch v := raw.(type) {
	case []string:
		return append([]string{}, v...), true
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	}
	// 键存在但形状不符（含 nil）：按 Python 的 `values.get(name)` 覆盖为空列表。
	return nil, true
}

// attributionIntValue 读取归属字典里的整数值（兼容 int/int64/float64）。
func attributionIntValue(m map[string]any, key string) (int, bool) {
	raw, ok := m[key]
	if !ok {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	}
	// 键存在但形状不符（含 nil）：按 Python 的 `values.get(name)` 覆盖为零值。
	return 0, true
}

