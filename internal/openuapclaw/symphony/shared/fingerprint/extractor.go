package fingerprint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// logComponent 组件日志
const extractorLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// extractionSystemPrompt 抽取系统提示词（对齐 extractor.py:29 逐字；提示词一比一纪律）
const extractionSystemPrompt = `Extract a capability fingerprint from the supplied capability definition.

Return one JSON object with these fields:
{
  "description": "concise factual summary",
  "semantic_profile": {
    "summary": "retrieval summary",
    "capabilities": ["atomic capability"],
    "use_cases": ["supported use case"],
    "limitations": ["documented limitation"],
    "keywords": ["search keyword"]
  },
  "inputs": [{"name": "semantic_name", "type": "data_type", "required": true,
              "description": "short description"}],
  "outputs": [{"name": "semantic_name", "type": "data_type",
               "description": "short description"}],
  "classification": "classification path",
  "tags": ["normalized tag"]
}

Use only evidence present in the supplied definition. Inputs are caller-provided runtime values; exclude credentials,
permissions, caches, telemetry, and internal state. Outputs are user-facing or downstream artifacts. Preserve media
semantics instead of classifying an image/audio/video URL as a generic URL. Return JSON only.
`

// ──────────────────────────── 结构体 ────────────────────────────

// ExtractionOutcome 单个隔离抽取结果（对齐 extractor.py:52）
type ExtractionOutcome struct {
	// Fingerprint 抽取指纹
	Fingerprint *models.CapabilityFingerprint
	// IONameVocabulary 学习后的 I/O 名称词汇表
	IONameVocabulary *IONameVocabulary
	// NormalizationDecisions 归一化决策
	NormalizationDecisions []models.NormalizationDecision
	// NormalizationIssues 归一化问题
	NormalizationIssues []models.NormalizationIssue
	// NormalizationInputs 输入重放状态
	NormalizationInputs any
	// NormalizationOutputs 输出重放状态
	NormalizationOutputs any
	// UsedLLM 是否用了 LLM
	UsedLLM bool
}

// CapabilityFingerprintExtractor 语义指纹构建器（逐能力故障隔离；对齐 extractor.py:66）
type CapabilityFingerprintExtractor struct {
	settings              *FingerprintSettings
	llm                   interfaces.SymphonyLLM
	modelResponseObserver interfaces.ModelResponseObserver
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCapabilityFingerprintExtractor 构造（对齐 extractor.py:68 __init__）
func NewCapabilityFingerprintExtractor(settings *FingerprintSettings, llm interfaces.SymphonyLLM,
	modelResponseObserver interfaces.ModelResponseObserver) (*CapabilityFingerprintExtractor, error) {
	if settings == nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonyConfigError,
			exception.WithParam("reason", "fingerprint settings are required"))
	}
	return &CapabilityFingerprintExtractor{
		settings: settings, llm: llm, modelResponseObserver: modelResponseObserver,
	}, nil
}

// ExtractMany 有界批量抽取并保持清单顺序（对齐 extractor.py:76 extract_many）。
// 偏差 D-16-1-d：asyncio.gather/semaphore → 有界 worker 池 + ctx 同步。
func (e *CapabilityFingerprintExtractor) ExtractMany(descriptors []*models.CapabilityDescriptor,
	ioNameVocabulary *IONameVocabulary, isCancelled func() bool,
	onComplete func(*ExtractionOutcome)) []*ExtractionOutcome {
	cancelled := isCancelled
	if cancelled == nil {
		cancelled = func() bool { return false }
	}
	nameVocabulary := ioNameVocabulary
	if nameVocabulary == nil {
		nameVocabulary = BuildIONameVocabulary(descriptors)
	}
	results := make([]*ExtractionOutcome, 0, len(descriptors))
	batchSize := e.settings.BatchSize
	if batchSize < 1 {
		batchSize = 1
	}
	maxConcurrency := e.settings.MaxConcurrency
	if maxConcurrency < 1 {
		maxConcurrency = 1
	}
	for start := 0; start < len(descriptors); start += batchSize {
		if cancelled() {
			break
		}
		end := start + batchSize
		if end > len(descriptors) {
			end = len(descriptors)
		}
		batch := descriptors[start:end]
		// 并发受 max_concurrency 约束，结果按批内顺序收集。
		// 回调串行化：Python 侧为单线程 asyncio，cancelled/onComplete 天然串行；
		// Go 并发 goroutine 下对回调加锁，保证调用方拿到与 Python 相同的串行语义。
		var cbMu sync.Mutex
		batchResults := make([]*ExtractionOutcome, len(batch))
		var wg sync.WaitGroup
		sem := make(chan struct{}, maxConcurrency)
		for i, descriptor := range batch {
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, desc *models.CapabilityDescriptor) {
				defer wg.Done()
				defer func() { <-sem }()
				outcome := e.extractOne(desc, nameVocabulary)
				if onComplete != nil {
					cbMu.Lock()
					onComplete(outcome)
					cbMu.Unlock()
				}
				batchResults[idx] = outcome
			}(i, descriptor)
		}
		wg.Wait()
		results = append(results, batchResults...)
	}
	return results
}

// Extract 抽取单个能力：LLM 失败时保留可用静态结果（对齐 extractor.py:121 extract）
func (e *CapabilityFingerprintExtractor) Extract(descriptor *models.CapabilityDescriptor,
	ioNameVocabulary *IONameVocabulary) (*ExtractionOutcome, error) {
	if descriptor == nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonyInventoryInvalid,
			exception.WithParam("reason", "capability descriptor is required"))
	}
	nameVocabulary := ioNameVocabulary
	if nameVocabulary == nil {
		nameVocabulary = BuildIONameVocabulary([]*models.CapabilityDescriptor{descriptor})
	}
	contentHash := descriptor.ContentHash
	if contentHash == "" {
		contentHash = CapabilityContentHash(descriptor)
	}
	payload := map[string]any{}
	failures := []models.FailureReason{}
	suggestions := []models.ImprovementSuggestion{}
	usedLLM := false
	// 步骤 1：LLM 抽取（显式开关）
	if e.settings.EnableLLMExtraction {
		response, err := e.invokeLLM(descriptor)
		if err != nil {
			// BaseError（框架级失败）向上传播（对齐 except BaseError: raise）
			var baseErr *exception.BaseError
			if asBaseError(err, &baseErr) {
				return nil, err
			}
			failures = append(failures, *newFailureReason("LLM_EXTRACTION_FAILED", "LLM semantic extraction failed.",
				"", nil, map[string]any{"exception_type": fmt.Sprintf("%T", err)}))
			suggestions = append(suggestions, *newSuggestion("CHECK_LLM_EXTRACTION",
				"Check the injected LLM and retry semantic extraction.", models.SuggestionPriorityMedium,
				[]string{"LLM_EXTRACTION_FAILED"}))
		} else {
			parsed := ResponsePayload(response)
			if parsed == nil {
				failures = append(failures, *newFailureReason("LLM_RESPONSE_INVALID", "LLM extraction returned invalid JSON", "", nil, nil))
				suggestions = append(suggestions, *newSuggestion("RETRY_LLM_EXTRACTION",
					"Retry semantic extraction with a JSON-capable model.", models.SuggestionPriorityLow,
					[]string{"LLM_RESPONSE_INVALID"}))
			} else {
				payload = parsed
				usedLLM = true
			}
		}
	}
	// 步骤 2：语义画像
	profile := semanticProfile(descriptor, payload)
	// 步骤 3：I/O 归一化 + 重放状态
	rawInputs := ioSpecsToAny(descriptor.Inputs)
	if len(descriptor.Inputs) == 0 {
		rawInputs = payload["inputs"]
	}
	rawOutputs := ioSpecsToAny(descriptor.Outputs)
	if len(descriptor.Outputs) == 0 {
		rawOutputs = payload["outputs"]
	}
	normalizationInputs := SanitizeIOSpecs(rawInputs)
	normalizationOutputs := SanitizeIOSpecs(rawOutputs)
	learnedVocabulary := nameVocabulary.WithObservedSpecs(normalizationInputs, normalizationOutputs)
	inputNormalization := NormalizeIOSpecsWithAudit(normalizationInputs, "input", nil, learnedVocabulary)
	outputNormalization := NormalizeIOSpecsWithAudit(normalizationOutputs, "output", nil, learnedVocabulary)
	// 步骤 4：字段合成
	description := descriptor.Description
	if description == "" {
		description = textValue(payload["description"])
	}
	classification := descriptor.Classification
	if classification == "" {
		classification = classificationValue(payload["classification"])
	}
	tags := dedupeStrings(append(append([]string{}, descriptor.Tags...), stringsList(payload["tags"])...))
	evidence, _ := models.NewEvidenceRef("capability_definition",
		fmt.Sprintf("capability:%s", descriptor.CapabilityID),
		"Provider-supplied capability metadata and semantic definition.",
		map[string]any{"content_hash": contentHash})
	// 步骤 5：指纹构造
	baseDescriptor, _ := models.NewCapabilityDescriptor(
		descriptor.CapabilityID, NormalizeCapabilityType(descriptor.CapabilityType, "skill"),
		descriptor.Name, description, descriptor.Source, descriptor.Available,
		inputNormalization.Items, outputNormalization.Items, classification, tags, contentHash, "", descriptor.Metadata)
	fingerprint := &models.CapabilityFingerprint{
		CapabilityDescriptor: baseDescriptor,
		SemanticProfile:      profile,
		Failures:             failures,
		Evidence:             []models.EvidenceRef{*evidence},
		Suggestions:          suggestions,
	}
	if err := fingerprint.Validate(); err != nil {
		return nil, err
	}
	return &ExtractionOutcome{
		Fingerprint:            fingerprint,
		IONameVocabulary:       learnedVocabulary,
		NormalizationDecisions: append(append([]models.NormalizationDecision{}, inputNormalization.Decisions...), outputNormalization.Decisions...),
		NormalizationIssues:    append(append([]models.NormalizationIssue{}, inputNormalization.Issues...), outputNormalization.Issues...),
		NormalizationInputs:    normalizationInputs,
		NormalizationOutputs:   normalizationOutputs,
		UsedLLM:                usedLLM,
	}, nil
}

// Renormalize 以最终确定性词汇表调和并发抽取（对齐 extractor.py:185 静态方法）
func Renormalize(outcome *ExtractionOutcome, ioNameVocabulary *IONameVocabulary) (*ExtractionOutcome, error) {
	if outcome.IONameVocabulary.ContentHash == ioNameVocabulary.ContentHash {
		return outcome, nil
	}
	fingerprint := outcome.Fingerprint
	inputs := NormalizeIOSpecsWithAudit(outcome.NormalizationInputs, "input", nil, ioNameVocabulary)
	outputs := NormalizeIOSpecsWithAudit(outcome.NormalizationOutputs, "output", nil, ioNameVocabulary)
	// 对齐 model_copy(update={"inputs":..., "outputs":...}) + model_validate
	data, err := json.Marshal(fingerprint)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	payload["inputs"] = itemsToAny(inputs.Items)
	payload["outputs"] = itemsToAny(outputs.Items)
	normalizedData, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	normalized := &models.CapabilityFingerprint{}
	if err := json.Unmarshal(normalizedData, normalized); err != nil {
		return nil, err
	}
	return &ExtractionOutcome{
		Fingerprint:            normalized,
		IONameVocabulary:       ioNameVocabulary,
		NormalizationDecisions: append(append([]models.NormalizationDecision{}, inputs.Decisions...), outputs.Decisions...),
		NormalizationIssues:    append(append([]models.NormalizationIssue{}, inputs.Issues...), outputs.Issues...),
		NormalizationInputs:    outcome.NormalizationInputs,
		NormalizationOutputs:   outcome.NormalizationOutputs,
		UsedLLM:                outcome.UsedLLM,
	}, nil
}

// CapabilityContentHash 无资产哈希时的语义字段哈希（对齐 extractor.py:316）
func CapabilityContentHash(descriptor *models.CapabilityDescriptor) string {
	data, _ := json.Marshal(descriptor)
	var payload map[string]any
	_ = json.Unmarshal(data, &payload)
	delete(payload, "content_hash")
	// semantic_content 有意参与增量失效
	payload["semantic_content"] = descriptor.SemanticContent
	canonical, _ := json.Marshal(payload)
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// ResponsePayload 响应负载解析（对齐 extractor.py:379 _response_payload：
// parser_content → content → 自身；dict 直取；_parse_json_object 兜底）
func ResponsePayload(response any) map[string]any {
	candidate := response
	// assistant-message 对象形态：取 parser_content / content 字段
	if obj, ok := response.(map[string]any); ok {
		if pc, exists := obj["parser_content"]; exists && pc != nil {
			candidate = pc
		} else if c, exists := obj["content"]; exists {
			candidate = c
		}
	} else if structCandidate := extractContentField(response); structCandidate != nil {
		candidate = structCandidate
	}
	if m, ok := candidate.(map[string]any); ok {
		return m
	}
	return parseJSONObject(valueString(candidate))
}

// extractContentField 反射取 parser_content/content 字段（assistant-message 对象形态）
func extractContentField(response any) any {
	type contentGetter interface {
		Content() any
	}
	if getter, ok := response.(contentGetter); ok {
		return getter.Content()
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// extractOne 抽取主体（含逐能力故障隔离，对齐 extract_bounded 的 except 分支）
func (e *CapabilityFingerprintExtractor) extractOne(descriptor *models.CapabilityDescriptor,
	nameVocabulary *IONameVocabulary) *ExtractionOutcome {
	outcome, err := e.Extract(descriptor, nameVocabulary)
	if err != nil {
		var baseErr *exception.BaseError
		if asBaseError(err, &baseErr) {
			// 配置等框架级失败：与 Python 一致向上传播——此处以 panic 传播给上层 recover
			panic(err)
		}
		return failedExtractionOutcome(descriptor, err, nameVocabulary)
	}
	return outcome
}

// invokeLLM LLM 调用（对齐 extractor.py:236 _invoke_llm）
func (e *CapabilityFingerprintExtractor) invokeLLM(descriptor *models.CapabilityDescriptor) (any, error) {
	if e.llm == nil {
		return "", nil
	}
	semanticDefinition := withoutFrontmatter(descriptor.SemanticContent)
	bodyLimit := e.settings.BodyLimit
	if bodyLimit < 0 {
		bodyLimit = 0
	}
	truncated := len(semanticDefinition) > bodyLimit
	definition := semanticDefinition
	if truncated {
		definition = semanticDefinition[:bodyLimit]
	}
	declaredInputs := ioSpecsToAny(descriptor.Inputs)
	declaredOutputs := ioSpecsToAny(descriptor.Outputs)
	extractionContext := map[string]any{
		"capability_id":        descriptor.CapabilityID,
		"capability_type":      descriptor.CapabilityType,
		"name":                 descriptor.Name,
		"description":          descriptor.Description,
		"declared_inputs":      declaredInputs,
		"declared_outputs":     declaredOutputs,
		"classification":       descriptor.Classification,
		"tags":                 stringsToAny(descriptor.Tags),
		"definition":           definition,
		"definition_truncated": truncated,
	}
	safeContext := models.RedactSensitiveJSON(extractionContext)
	contextJSON, _ := json.Marshal(safeContext)
	temperature := 0.0
	var maxTokens *float64
	if e.settings.LLMMaxTokens != nil {
		t := float64(*e.settings.LLMMaxTokens)
		maxTokens = &t
	}
	response, err := e.llm.Invoke(context.Background(), interfaces.ListMessages(
		interfaces.SymphonyMessage{"role": "system", "content": extractionSystemPrompt},
		interfaces.SymphonyMessage{"role": "user", "content": string(contextJSON)},
	), &interfaces.InvokeOptions{Temperature: &temperature, MaxTokens: maxTokens, Timeout: e.settings.LLMTimeout})
	if err != nil {
		return nil, err
	}
	// 观察者（失败仅告警）
	e.observeResponse(response)
	// 截断检测（对齐 finish_reason == "length"）
	finishReason := ""
	if m, ok := response.(map[string]any); ok {
		finishReason = valueString(m["finish_reason"])
	}
	if finishReason == "length" {
		return nil, exception.BuildError(exception.StatusComponentSymphonyLLMCallFailed,
			exception.WithParam("reason", "capability fingerprint extraction response was truncated (finish_reason=length)"))
	}
	return response, nil
}

// observeResponse 观察者分发（对齐 _observe_response：异常吞掉仅告警）
func (e *CapabilityFingerprintExtractor) observeResponse(response any) {
	if e.modelResponseObserver == nil {
		return
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warn(extractorLogComponent).
					Msg("Symphony fingerprint model response observer failed.")
			}
		}()
		_ = e.modelResponseObserver(response, "fingerprint_extraction", "capability_extraction")
	}()
}

// withoutFrontmatter 去除 frontmatter（对齐 extractor.py:290）
func withoutFrontmatter(value string) string {
	lines := splitLinesKeepEnds(value)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return value
	}
	for index := 1; index < len(lines); index++ {
		trimmed := strings.TrimRight(lines[index], "\r\n")
		if trimmed == "---" || trimmed == "..." {
			return strings.Join(lines[index+1:], "")
		}
	}
	return value
}

// semanticProfile 语义画像合成（对齐 extractor.py:330 _semantic_profile）
func semanticProfile(descriptor *models.CapabilityDescriptor, payload map[string]any) *models.SemanticProfile {
	profile := map[string]any{}
	if raw, ok := payload["semantic_profile"].(map[string]any); ok {
		profile = raw
	}
	summary := textValue(profile["summary"])
	if summary == "" {
		summary = descriptor.Description
	}
	if summary == "" {
		summary = descriptor.Name
	}
	p, err := models.NewSemanticProfile(summary,
		stringsList(profile["capabilities"]),
		stringsList(profile["use_cases"]),
		stringsList(profile["limitations"]),
		dedupeStrings(append(append([]string{}, descriptor.Tags...), stringsList(profile["keywords"])...)))
	if err != nil {
		return &models.SemanticProfile{}
	}
	return p
}

// classificationValue 分类取值（对齐 extractor.py:346 _classification：串直取/列表取首）
func classificationValue(value any) string {
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	values := stringsList(value)
	if len(values) > 0 {
		return values[0]
	}
	return ""
}

// stringsList 字符串列表提取（对齐 extractor.py:355 _strings）
func stringsList(value any) []string {
	if s, ok := value.(string); ok {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return []string{}
		}
		return []string{trimmed}
	}
	list, ok := value.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, item := range list {
		text := textValue(item)
		if text != "" {
			out = append(out, text)
		}
	}
	return out
}

// textValue 文本提取（对齐 extractor.py:369 _text）
func textValue(value any) string {
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// dedupeStrings 去重保序（对齐 extractor.py:374 _deduplicate；models 包已有同名——此处薄包装）
func dedupeStrings(values []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// parseJSONObject JSON 解析（对齐 extractor.py:380 _parse_json_object：损坏 JSON 走 repair）。
// 复用共享单点 llmjson.ParseLLMJSON（json.loads → repair_json 双段语义一致）。
func parseJSONObject(content string) map[string]any {
	m, _ := llmjson.ParseLLMJSON(content)
	return m
}

// responseText 响应文本拼接（对齐 extractor.py:408 _response_text）
func responseText(response any) string {
	if s, ok := response.(string); ok {
		return s
	}
	list, ok := response.([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, item := range list {
		switch v := item.(type) {
		case string:
			b.WriteString(v)
		case map[string]any:
			if text, ok := v["text"].(string); ok {
				b.WriteString(text)
			}
		}
	}
	return b.String()
}

// failedExtractionOutcome 失败指纹结果（对齐 extractor.py:431）
func failedExtractionOutcome(descriptor *models.CapabilityDescriptor, exc error,
	ioNameVocabulary *IONameVocabulary) *ExtractionOutcome {
	contentHash := descriptor.ContentHash
	if contentHash == "" {
		contentHash = CapabilityContentHash(descriptor)
	}
	evidence, _ := models.NewEvidenceRef("extraction_error",
		fmt.Sprintf("capability:%s", descriptor.CapabilityID),
		"Semantic extraction failed without retaining source or exception text.",
		map[string]any{"content_hash": contentHash})
	failure := models.FailureReason{
		Code: "FINGERPRINT_EXTRACTION_FAILED", Message: "Capability fingerprint extraction failed.",
		Severity: models.FailureSeverityError,
		Evidence: []models.EvidenceRef{*evidence},
		Details:  map[string]any{"exception_type": fmt.Sprintf("%T", exc)},
	}
	suggestion := models.ImprovementSuggestion{
		Code: "CHECK_CAPABILITY_DEFINITION", Message: "Check the capability definition and retry fingerprint extraction.",
		Priority: models.SuggestionPriorityMedium, RelatedFailures: []string{failure.Code},
	}
	baseDescriptor, _ := models.NewCapabilityDescriptor(
		descriptor.CapabilityID, NormalizeCapabilityType(descriptor.CapabilityType, "skill"),
		descriptor.Name, descriptor.Description, descriptor.Source, descriptor.Available,
		descriptor.Inputs, descriptor.Outputs, descriptor.Classification, descriptor.Tags, contentHash, "", descriptor.Metadata)
	profile, _ := models.NewSemanticProfile(orStr(descriptor.Description, descriptor.Name), nil, nil, nil, descriptor.Tags)
	fingerprint := &models.CapabilityFingerprint{
		CapabilityDescriptor: baseDescriptor,
		SemanticProfile:      profile,
		Failures:             []models.FailureReason{failure},
		Evidence:             []models.EvidenceRef{*evidence},
		Suggestions:          []models.ImprovementSuggestion{suggestion},
	}
	_ = fingerprint.Validate()
	return &ExtractionOutcome{Fingerprint: fingerprint, IONameVocabulary: ioNameVocabulary}
}

// newFailureReason 构造 FailureReason
func newFailureReason(code, message string, _ string, evidence []models.EvidenceRef, details map[string]any) *models.FailureReason {
	f, _ := models.NewFailureReason(code, message, models.FailureSeverityError, evidence, details)
	return f
}

// newSuggestion 构造 ImprovementSuggestion
func newSuggestion(code, message string, priority models.SuggestionPriority, related []string) *models.ImprovementSuggestion {
	s, _ := models.NewImprovementSuggestion(code, message, priority, related, nil)
	return s
}

// ioSpecsToAny I/O 列表转 any
func ioSpecsToAny(items []models.CapabilityIO) any {
	if len(items) == 0 {
		return nil
	}
	out := make([]any, 0, len(items))
	for i := range items {
		data, _ := json.Marshal(items[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		out = append(out, m)
	}
	return out
}

// itemsToAny 归一化 I/O 转 any
func itemsToAny(items []models.CapabilityIO) []any {
	out := make([]any, 0, len(items))
	for i := range items {
		data, _ := json.Marshal(items[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		out = append(out, m)
	}
	return out
}

// stringsToAny 字符串列表转 any
func stringsToAny(values []string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

// orStr 空串回退
func orStr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// asBaseError BaseError 断言
func asBaseError(err error, target **exception.BaseError) bool {
	if base, ok := err.(*exception.BaseError); ok {
		*target = base
		return true
	}
	return false
}
