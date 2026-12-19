package context

import (
	"crypto/sha256"

	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
)

// ──────────────────────────── 结构体 ────────────────────────────

// BuildReportParams build_context_usage_report 的参数面（Python kwargs → 结构体）。
// 落在 usage 包由 context 包引用会反向，故落本包；engine 侧经能力接口透传。
type BuildReportParams struct {
	// SystemPromptSections 系统提示词分节，nil 走整条系统消息
	SystemPromptSections []usage.SystemPromptSection
	// Model 模型名，空则用 mc.modelName
	Model string
	// Provider 模型提供方
	Provider string
	// Deployment 部署端点
	Deployment string
	// ContextSnapshotID 外部指定的快照标识
	ContextSnapshotID string
	// Attribution 归属字典
	Attribution map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildContextUsageReport 构建或复用最终窗口的本地 token 报表。
// 报表缓存只跳过 tokenizer 调用，不跳过最终窗口装配或上下文处理器；
// 返回的报表是拷贝值，可被单次模型调用安全持有而上下文继续演进。
// Python: SessionModelContext.build_context_usage_report (context.py L910-1071)
func (mc *SessionModelContext) BuildContextUsageReport(window *iface.ContextWindow, params BuildReportParams) (*usage.ContextWindowTokenReport, error) {
	mc.usageMu.Lock()
	defer mc.usageMu.Unlock()

	var frozenSections []usage.SystemPromptSection
	if params.SystemPromptSections != nil {
		frozenSections = params.SystemPromptSections
	} else {
		frozenSections = []usage.SystemPromptSection{}
	}
	signatures := mc.usageComponentSignatures(window, frozenSections)
	attribution := map[string]any{}
	for k, v := range params.Attribution {
		attribution[k] = v
	}
	// context_owner_id 缺省回落 usageOwnerID（Python :934-935）
	if v, ok := attribution["context_owner_id"].(string); !ok || v == "" {
		attribution["context_owner_id"] = mc.usageOwnerID
	}
	resolvedModel := params.Model
	if resolvedModel == "" {
		resolvedModel = mc.modelName
	}
	measurementCounter := mc.tokenCounter
	if measurementCounter == nil {
		// 计数器缺失时用量遥测必须可用：显式 fallback 计数器（Python :941-948）
		measurementCounter = token.NewStringLengthCounter(resolvedModel, "counter_unavailable")
	}
	// cache_identity = owner:model:provider:deployment:counter类型:tokenizer:窗口:签名 JSON（Python :949-959）
	var counterTokenizer string
	if reporter, ok := measurementCounter.(token.MeasurementReporter); ok {
		counterTokenizer = reporter.MeasurementTokenizer()
	}
	signatureJSON, _ := json.Marshal(signatures)
	cacheIdentity := fmt.Sprintf("%s:%s:%s:%s:%s:%s:%d:%s",
		attribution["context_owner_id"], resolvedModel, params.Provider, params.Deployment,
		fmt.Sprintf("%T", measurementCounter), counterTokenizer,
		mc.contextWindowTokens, string(signatureJSON))
	cacheKey := fmt.Sprintf("%x", sha256.Sum256([]byte(cacheIdentity)))

	previous := mc.lastUsageReport
	changes := mc.usageContextChanges(previous, signatures)
	componentRevisions := mc.updateUsageComponentRevisions(previous, signatures)
	snapshotID := params.ContextSnapshotID
	if snapshotID == "" {
		snapshotID = uuid.New().String()
	}

	// 缓存命中：只更新请求级字段，计量结果全量复用（Python :962-1027）
	if cached, ok := mc.usageReportCache[cacheKey]; ok {
		report := *cached
		report.ContextSnapshotID = snapshotID
		report.MessageRevision = mc.messageRevision
		report.ComponentSignatures = signatures
		report.ContextOwnerID, _ = attribution["context_owner_id"].(string)
		report.ProductSessionID, _ = attribution["product_session_id"].(string)
		if v, ok := attribution["execution_session_id"].(string); ok && v != "" {
			report.ExecutionSessionID = v
		} else {
			report.ExecutionSessionID = mc.sessionID
		}
		report.AgentID, _ = attribution["agent_id"].(string)
		report.TeamID, _ = attribution["team_id"].(string)
		report.MemberName, _ = attribution["member_name"].(string)
		report.InvocationID, _ = attribution["invocation_id"].(string)
		report.ParentInvocationID, _ = attribution["parent_invocation_id"].(string)
		report.DelegationID, _ = attribution["delegation_id"].(string)
		report.AgentPath = agentPathFromAttribution(attribution)
		report.Depth = depthFromAttribution(attribution)
		report.CacheIdentity, _ = attribution["cache_identity"].(string)
		report.ParentCacheIdentity, _ = attribution["parent_cache_identity"].(string)
		report.CacheMode, _ = attribution["cache_mode"].(string)
		report.CacheScope, _ = attribution["cache_scope"].(string)
		report.PromptRevision = componentRevisions["system_prompt"]
		report.SkillsRevision = componentRevisions["skills"]
		report.AttachmentRevision = componentRevisions["attachments"]
		report.ToolsSignature = signatures["tools"]
		report.TokenizerIdentity = counterTokenizer
		report.ContextChanges = changes
		// 缓存命中的 measurement_cache：hit=full，全部已计分类复用（Python :998-1010）
		reused := make([]string, 0, len(cached.Parts))
		for name, part := range cached.Parts {
			if part.Source != "not_reported" {
				reused = append(reused, name)
			}
		}
		sort.Strings(reused)
		report.MeasurementCache = map[string]any{
			"hit":                "full",
			"reused_parts":       reused,
			"recomputed_parts":   []string{},
			"message_revision":   mc.messageRevision,
			"measurement_version": cached.Measurement.MeasurementVersion,
		}
		report.ContextWindow.ContextSnapshotID = snapshotID
		reportCopy := report
		mc.lastUsageReport = &reportCopy
		return &reportCopy, nil
	}

	// 未命中：经 analyzer 现量路径量测（Python :1029-1068）
	cacheInfo := map[string]any{}
	var limitPtr *int
	if mc.contextWindowTokens > 0 {
		limit := mc.contextWindowTokens
		limitPtr = &limit
	}
	analyzer := usage.NewContextUsageAnalyzer(measurementCounter, resolvedModel, limitPtr)
	var sectionsParam []usage.SystemPromptSection
	if len(frozenSections) > 0 {
		sectionsParam = frozenSections
	}
	snapshot := analyzer.Analyze(window, usage.AnalyzeParams{
		SessionID:            mc.sessionID,
		Phase:                usage.PhasePreCall,
		Provider:             params.Provider,
		SystemPromptSections: sectionsParam,
		Deployment:           params.Deployment,
		MeasurementCache:     mc.usageMeasurementCache,
		MeasurementCacheInfo: cacheInfo,
		ContextSnapshotID:    snapshotID,
		ContextChanges:       changes,
		Attribution:          attribution,
	})

	measurementCache := map[string]any{}
	for k, v := range snapshot.MeasurementCache {
		measurementCache[k] = v
	}
	measurementCache["message_revision"] = mc.messageRevision
	measurementCache["measurement_version"] = snapshot.Measurement.MeasurementVersion

	report := &usage.ContextWindowTokenReport{
		ContextSnapshotID:    snapshotID,
		ContextID:            mc.contextID,
		SessionID:            mc.sessionID,
		ExecutionSessionID:   mc.sessionID,
		ContextOwnerID:       attributionString(attribution, "context_owner_id"),
		AgentID:              attributionString(attribution, "agent_id"),
		TeamID:               attributionString(attribution, "team_id"),
		MemberName:           attributionString(attribution, "member_name"),
		InvocationID:         attributionString(attribution, "invocation_id"),
		ParentInvocationID:   attributionString(attribution, "parent_invocation_id"),
		DelegationID:         attributionString(attribution, "delegation_id"),
		AgentPath:            agentPathFromAttribution(attribution),
		Depth:                depthFromAttribution(attribution),
		CacheIdentity:        attributionString(attribution, "cache_identity"),
		ParentCacheIdentity:  attributionString(attribution, "parent_cache_identity"),
		CacheMode:            attributionString(attribution, "cache_mode"),
		CacheScope:           attributionString(attribution, "cache_scope"),
		MessageRevision:      mc.messageRevision,
		PromptRevision:       componentRevisions["system_prompt"],
		SkillsRevision:       componentRevisions["skills"],
		AttachmentRevision:   componentRevisions["attachments"],
		ToolsSignature:       signatures["tools"],
		TokenizerIdentity:    counterTokenizer,
		ComponentSignatures:  signatures,
		ContextWindow:        snapshot.ContextWindow,
		Parts:                snapshot.Parts,
		Measurement:          *snapshot.Measurement,
		ContextChanges:       changes,
		MeasurementCache:     measurementCache,
	}
	if product, ok := attribution["product_session_id"].(string); ok {
		report.ProductSessionID = product
	}

	// 写双缓存 + 上限裁剪（Python :1065-1070）
	reportCopy := *report
	mc.usageReportCache[cacheKey] = &reportCopy
	mc.usageReportCacheKeys = append(mc.usageReportCacheKeys, cacheKey)
	if len(mc.usageReportCache) > 32 {
		oldest := mc.usageReportCacheKeys[0]
		mc.usageReportCacheKeys = mc.usageReportCacheKeys[1:]
		delete(mc.usageReportCache, oldest)
	}
	mc.lastUsageReport = report
	if len(mc.usageMeasurementCache) > 512 {
		keys := make([]string, 0, len(mc.usageMeasurementCache))
		for k := range mc.usageMeasurementCache {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys[:128] {
			delete(mc.usageMeasurementCache, k)
		}
	}
	return report, nil
}

// MessageRevision 返回保留消息的单调修订号。
// Python: message_revision (context.py L903-904)
func (mc *SessionModelContext) MessageRevision() int {
	mc.usageMu.Lock()
	defer mc.usageMu.Unlock()
	return mc.messageRevision
}

// SetContextUsageOwner 设置用量缓存的命名空间缺省值。
// Python: set_context_usage_owner (context.py L1073-1077)
func (mc *SessionModelContext) SetContextUsageOwner(contextOwnerID string) {
	if contextOwnerID == "" {
		return
	}
	mc.usageMu.Lock()
	mc.usageOwnerID = contextOwnerID
	mc.usageMu.Unlock()
}

// ClearUsageCaches 清空用量报表/计量缓存（压缩、清空、恢复快照时调用）。
// Python: context.py L256-258 与 L1569-1570
func (mc *SessionModelContext) ClearUsageCaches() {
	mc.usageMu.Lock()
	mc.usageMeasurementCache = map[string]token.TokenMeasurement{}
	mc.usageReportCache = map[string]*usage.ContextWindowTokenReport{}
	mc.usageReportCacheKeys = nil
	mc.lastUsageReport = nil
	mc.usageMu.Unlock()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// markMessageChanged 修订号自增并记录变更类型。
// Python: _mark_message_changed (context.py L906-908)
func (mc *SessionModelContext) markMessageChanged(kind string) {
	mc.usageMu.Lock()
	mc.messageRevision++
	mc.lastMessageMutation = kind
	mc.usageMu.Unlock()
}

// usageComponentSignatures 组件签名（system_prompt/skills/attachments/tools/messages）。
// Python: _usage_component_signatures (context.py L1120-1143)
func (mc *SessionModelContext) usageComponentSignatures(window *iface.ContextWindow, sections []usage.SystemPromptSection) map[string]string {
	var attachmentMessages, ordinaryMessages []llm_schema.BaseMessage
	for _, message := range window.ContextMessages {
		metadata := message.GetMetadata()
		if metadata != nil {
			if _, ok := metadata["_context_usage_category"]; ok {
				attachmentMessages = append(attachmentMessages, message)
				continue
			}
		}
		ordinaryMessages = append(ordinaryMessages, message)
	}
	var skillsSections []usage.SystemPromptSection
	for _, section := range sections {
		if section.Category == usage.CategorySkills {
			skillsSections = append(skillsSections, section)
		}
	}
	return map[string]string{
		"system_prompt": usageSignature(map[string]any{"messages": window.SystemMessages, "sections": sections}),
		"skills":        usageSignature(skillsSections),
		"attachments":   usageSignature(attachmentMessages),
		"tools":         usageSignature(window.Tools),
		"messages":      usageSignature(ordinaryMessages),
	}
}

// usageSignature 组件签名：归一化 JSON 的 sha256。
// Python: _usage_signature (context.py L1145-1149)
func usageSignature(value any) string {
	payload, _ := json.Marshal(usageCanonicalize(value))
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

// usageCanonicalize 序列化前归一：map 键排序、列表递归。
// Python: _usage_canonicalize (context.py L1151-1163)
func usageCanonicalize(value any) any {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(v))
		for _, key := range keys {
			out[key] = usageCanonicalize(v[key])
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = usageCanonicalize(item)
		}
		return out
	}
	return value
}

// usageContextChanges 相对上次报表的变化 diff。
// Python: _usage_context_changes (context.py L1165-1188)
func (mc *SessionModelContext) usageContextChanges(previous *usage.ContextWindowTokenReport, signatures map[string]string) map[string]any {
	var event string
	changed := map[string]bool{}
	if previous == nil {
		event = "initial"
		changed = map[string]bool{
			"system_prompt": false,
			"skills":        false,
			"attachments":   false,
			"tools":         false,
		}
	} else {
		old := previous.ComponentSignatures
		changed = map[string]bool{
			"system_prompt": old["system_prompt"] != signatures["system_prompt"],
			"skills":        old["skills"] != signatures["skills"],
			"attachments":   old["attachments"] != signatures["attachments"],
			"tools":         old["tools"] != signatures["tools"],
		}
		if old["messages"] != signatures["messages"] {
			event = mc.lastMessageMutation
			if event == "initial" {
				event = "replace"
			}
		} else {
			event = "unchanged"
		}
	}
	return map[string]any{
		"message_event":           event,
		"system_prompt_changed":   changed["system_prompt"],
		"skills_changed":          changed["skills"],
		"attachments_changed":     changed["attachments"],
		"tools_changed":           changed["tools"],
		"stable_prefix_changed":   changed["system_prompt"] || changed["skills"] || changed["attachments"] || changed["tools"],
	}
}

// updateUsageComponentRevisions 组件修订计数：签名变化才自增。
// Python: _update_usage_component_revisions (context.py L1079-1087)
func (mc *SessionModelContext) updateUsageComponentRevisions(previous *usage.ContextWindowTokenReport, signatures map[string]string) map[string]int {
	for name := range mc.usageComponentRevisions {
		if previous == nil || previous.ComponentSignatures[name] != signatures[name] {
			mc.usageComponentRevisions[name]++
		}
	}
	out := make(map[string]int, len(mc.usageComponentRevisions))
	for k, v := range mc.usageComponentRevisions {
		out[k] = v
	}
	return out
}

// attributionString 归属字典字符串取值。
func attributionString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// agentPathFromAttribution 归属 agent_path 提取。
func agentPathFromAttribution(m map[string]any) []string {
	raw, _ := m["agent_path"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// depthFromAttribution 归属 depth 提取。
func depthFromAttribution(m map[string]any) int {
	switch v := m["depth"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}
