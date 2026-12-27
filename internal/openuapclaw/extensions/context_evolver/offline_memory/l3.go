package offlinememory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/output_parsers"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// L3ActionsResult L3 动作列表结果。
// Python: l3.py:47 L3ActionsResult
type L3ActionsResult struct {
	// Actions 原始 LLM 动作列表（字段随 verdict 变化）
	Actions []map[string]any
}

// L3MergeGroup 一组待合并的近重复 playbook 条目。
// Python: l3.py:237 L3MergeGroup
type L3MergeGroup struct {
	// KeepID 保留条目 ID
	KeepID string
	// MergeIDs 待并入并废弃的条目 ID 列表
	MergeIDs []string
	// MergedDescription 合并后的描述
	MergedDescription string
}

// L3MergesResult L3 去重合并结果。
// Python: l3.py:243 L3MergesResult
type L3MergesResult struct {
	// Merges 合并组列表
	Merges []L3MergeGroup
}

// MergeResult 一次成功合并的结果（替代 Python (keep_id, valid_merge_ids) tuple）。
type MergeResult struct {
	// KeepID 保留条目 ID
	KeepID string
	// MergeIDs 实际被合并废弃的条目 ID 列表
	MergeIDs []string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// EvidenceCap 每个 playbook 条目保留的最大 sample_id 数
	EvidenceCap = 10
	// MinSamplesForDeprecation 触发废弃所需的最小样本总数
	MinSamplesForDeprecation = 3
)

// dedupSystemPrompt 去重合并系统提示词（Python 原文逐字对齐，含字面转义）。
// Python: l3.py:209 _DEDUP_SYSTEM_PROMPT
const dedupSystemPrompt = `You are consolidating a playbook of structural team-improvement insights for a multi-agent system. You are shown every currently active item (id, category, description, support/contradict counts). Some items may be near-duplicates — the same underlying insight, phrased differently, possibly proposed independently across different episodes.

Group items that represent the SAME underlying insight (same category, same core claim) — even if worded differently or with slightly different specifics — into merge groups. Do NOT merge items that are genuinely different insights just because they share a category.

For each merge group, pick the clearest existing id as "keep_id", list the OTHER ids in "merge_ids", and write one consolidated "merged_description" capturing the shared insight (prefer the clearer or more complete existing wording over inventing new phrasing).

If nothing should be merged, return an empty "merges" list — this is expected and fine when the playbook is already clean; do not force a merge to produce output.

Respond with a JSON object:
{"merges": [{"keep_id": "...", "merge_ids": ["...", "..."], "merged_description": "..."}]}
`

// ──────────────────────────── 导出函数 ────────────────────────────

// ProposeActions 调用模型对单个已完成 episode 提取结构化动作。
// Python: l3.py:55 propose_actions
func ProposeActions(
	ctx context.Context,
	model *llm.Model,
	taskCategory, mode, episodeEvidenceBlock, playbookBlock string,
	retries int,
) (*L3ActionsResult, error) {
	if retries <= 0 {
		retries = 3
	}
	messages := model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(L3SystemPrompt),
		llmschema.NewUserMessage(BuildL3UserPrompt(taskCategory, mode, episodeEvidenceBlock, playbookBlock)),
	)
	parser := output_parsers.NewJsonOutputParser()
	var lastErr error
	for attempt := 0; attempt < retries; attempt++ {
		response, err := model.Invoke(ctx, messages)
		if err != nil {
			return nil, err
		}
		parsed, parseErr := parser.Parse(response)
		if parseErr == nil {
			result, valErr := validateL3ActionsResult(parsed)
			if valErr == nil {
				return result, nil
			}
			err = valErr
		} else {
			err = parseErr
		}
		lastErr = err
		logger.Warn(logComponent).
			Err(err).
			Int("attempt", attempt+1).
			Int("retries", retries).
			Msg("L3 propose_actions call failed")
	}
	return nil, exception.NewBaseError(
		exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError,
		exception.WithMsg(fmt.Sprintf("L3 propose_actions failed after %d attempts: %v", retries, lastErr)),
	)
}

// ApplyActions 按动作列表原地修改 playbook（纯状态变更，无 LLM 调用）。
// Python: l3.py:107 apply_actions
func ApplyActions(
	playbook map[string]any,
	actions []map[string]any,
	sampleID, taskCategory string,
	taxonomyPath *string,
) (map[string]any, map[string]int) {
	items := ensurePlaybookItems(playbook)
	counts := map[string]int{
		"reinforced":   0,
		"contradicted": 0,
		"added":        0,
		"skipped":      0,
	}
	now := l3Now()
	for _, act := range actions {
		verdictVal, hasVerdict := act["verdict"]
		verdict, _ := verdictVal.(string)
		switch {
		case hasVerdict && (verdict == "reinforce" || verdict == "contradict"):
			itemID := getStringOr(act, "item_id", "")
			rawItem, exists := items[itemID]
			item, isMap := rawItem.(map[string]any)
			if !exists || !isMap || item == nil {
				logger.Warn(logComponent).
					Str("item_id", itemID).
					Msg("action references unknown item_id, skipping")
				counts["skipped"]++
				continue
			}
			key := "support_count"
			if verdict == "contradict" {
				key = "contradict_count"
			}
			item[key] = getIntOr(item, key, 0) + 1
			evidence := append([]any(nil), asAnySlice(item["evidence_sample_ids"])...)
			evidence = append(evidence, sampleID)
			if len(evidence) > EvidenceCap {
				evidence = evidence[len(evidence)-EvidenceCap:]
			}
			item["evidence_sample_ids"] = evidence
			item["last_updated"] = now
			if verdict == "reinforce" {
				counts["reinforced"]++
			} else {
				counts["contradicted"]++
			}
		case hasVerdict && verdict == "new":
			itemID := NewItemID(items)
			newItem := map[string]any{
				"category":              actionField(act, "category"),
				"description":           actionField(act, "description"),
				"action":                actionField(act, "action"),
				"recommended_role_type": actionField(act, "recommended_role_type"),
				"trigger_condition":     actionField(act, "trigger_condition"),
				"expertise":             actionField(act, "expertise"),
				"support_count":         1,
				"contradict_count":      0,
				"evidence_sample_ids":   []any{sampleID},
				"task_category":         taskCategory,
				"first_seen":            now,
				"last_updated":          now,
				"status":                "active",
			}
			items[itemID] = newItem
			if getStringOr(newItem, "category", "") == "agent_change" && taxonomyPath != nil {
				desc := getStringOr(newItem, "expertise", "")
				if desc == "" {
					desc = getStringOr(newItem, "description", "")
				}
				if err := syncRecommendedRoleType(
					getStringOr(newItem, "recommended_role_type", ""), desc, *taxonomyPath,
				); err != nil {
					logger.Warn(logComponent).Err(err).
						Str("taxonomy_path", *taxonomyPath).
						Msg("sync recommended_role_type failed")
				}
			}
			counts["added"]++
		default:
			logger.Warn(logComponent).
				Str("verdict", fmt.Sprint(verdictVal)).
				Msg("dropping action with unknown verdict")
			counts["skipped"]++
		}
	}
	return playbook, counts
}

// FormatItemsForDedup 将活动 playbook 条目格式化给去重提示词（按 id 排序）。
// Python: l3.py:246 format_items_for_dedup
func FormatItemsForDedup(items map[string]any) string {
	active := make([]string, 0, len(items))
	for id, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if getStringOr(item, "status", "active") != "active" {
			continue
		}
		active = append(active, id)
	}
	if len(active) == 0 {
		return "(no active items)"
	}
	sort.Strings(active)
	lines := make([]string, 0, len(active))
	for _, id := range active {
		item := items[id].(map[string]any)
		lines = append(lines, fmt.Sprintf(
			"- id=%s [%s] support=%d contradict=%d: %s",
			id,
			getStringOr(item, "category", ""),
			getIntOr(item, "support_count", 0),
			getIntOr(item, "contradict_count", 0),
			getStringOr(item, "description", ""),
		))
	}
	return strings.Join(lines, "\n")
}

// ProposeMerges 调用模型对活动条目做近重复合并分组。
// Python: l3.py:265 propose_merges
func ProposeMerges(
	ctx context.Context,
	model *llm.Model,
	taskCategory, itemsBlock string,
	retries int,
) (*L3MergesResult, error) {
	if retries <= 0 {
		retries = 3
	}
	messages := model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(dedupSystemPrompt),
		llmschema.NewUserMessage(fmt.Sprintf("Task category: %s\n\nActive items:\n%s", taskCategory, itemsBlock)),
	)
	parser := output_parsers.NewJsonOutputParser()
	var lastErr error
	for attempt := 0; attempt < retries; attempt++ {
		response, err := model.Invoke(ctx, messages)
		if err != nil {
			return nil, err
		}
		parsed, parseErr := parser.Parse(response)
		if parseErr == nil {
			result, valErr := validateL3MergesResult(parsed)
			if valErr == nil {
				return result, nil
			}
			err = valErr
		} else {
			err = parseErr
		}
		lastErr = err
		logger.Warn(logComponent).
			Err(err).
			Int("attempt", attempt+1).
			Int("retries", retries).
			Msg("L3 propose_merges call failed")
	}
	return nil, exception.NewBaseError(
		exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError,
		exception.WithMsg(fmt.Sprintf("L3 propose_merges failed after %d attempts: %v", retries, lastErr)),
	)
}

// ApplyDeprecationPass 确定性废弃：矛盾数 >= 支持数且总样本 >= 3 的活动条目置 deprecated。
// Python: l3.py:294 apply_deprecation_pass
func ApplyDeprecationPass(items map[string]any) []string {
	deprecated := []string{}
	now := l3Now()
	for itemID, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if getStringOr(item, "status", "active") != "active" {
			continue
		}
		support := getIntOr(item, "support_count", 0)
		contradict := getIntOr(item, "contradict_count", 0)
		if contradict >= support && (support+contradict) >= MinSamplesForDeprecation {
			item["status"] = "deprecated"
			item["last_updated"] = now
			deprecated = append(deprecated, itemID)
		}
	}
	sort.Strings(deprecated)
	return deprecated
}

// ApplyMerges 应用合并组：累加计数、并集 evidence 截断、改描述、废弃被并条目。
// Python: l3.py:316 apply_merges
func ApplyMerges(items map[string]any, merges []any) []MergeResult {
	applied := []MergeResult{}
	now := l3Now()
	for _, merge := range merges {
		keepID := mergeString(merge, "keep_id")
		rawKeep, exists := items[keepID]
		keepItem, isMap := rawKeep.(map[string]any)
		if !exists || !isMap || keepItem == nil || getStringOr(keepItem, "status", "active") != "active" {
			logger.Warn(logComponent).
				Str("keep_id", keepID).
				Msg("merge keep_id not found or not active, skipping this group")
			continue
		}

		validMergeIDs := []string{}
		for _, mergeID := range mergeStringSlice(merge, "merge_ids") {
			if mergeID == keepID {
				continue
			}
			rawMerged, ok := items[mergeID]
			mergedItem, isMap := rawMerged.(map[string]any)
			if !ok || !isMap || mergedItem == nil || getStringOr(mergedItem, "status", "active") != "active" {
				continue
			}
			keepItem["support_count"] = getIntOr(keepItem, "support_count", 0) + getIntOr(mergedItem, "support_count", 0)
			keepItem["contradict_count"] = getIntOr(keepItem, "contradict_count", 0) + getIntOr(mergedItem, "contradict_count", 0)
			combined := append([]any(nil), asAnySlice(keepItem["evidence_sample_ids"])...)
			seen := make(map[string]struct{}, len(combined))
			for _, ev := range combined {
				seen[fmt.Sprint(ev)] = struct{}{}
			}
			for _, ev := range asAnySlice(mergedItem["evidence_sample_ids"]) {
				key := fmt.Sprint(ev)
				if _, exists := seen[key]; exists {
					continue
				}
				combined = append(combined, ev)
				seen[key] = struct{}{}
			}
			if len(combined) > EvidenceCap {
				combined = combined[len(combined)-EvidenceCap:]
			}
			keepItem["evidence_sample_ids"] = combined

			mergedItem["status"] = "deprecated"
			mergedItem["merged_into"] = keepID
			mergedItem["last_updated"] = now
			validMergeIDs = append(validMergeIDs, mergeID)
		}

		if len(validMergeIDs) > 0 {
			newDesc := strings.TrimSpace(mergeString(merge, "merged_description"))
			if newDesc != "" {
				keepItem["description"] = newDesc
			}
			keepItem["last_updated"] = now
			applied = append(applied, MergeResult{KeepID: keepID, MergeIDs: validMergeIDs})
		}
	}
	return applied
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// l3Now 返回 UTC RFC3339Nano 时间戳（对齐 datetime.now(timezone.utc).isoformat()）。
func l3Now() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// ensurePlaybookItems 获取或初始化 playbook["items"]。
func ensurePlaybookItems(playbook map[string]any) map[string]any {
	if raw, ok := playbook["items"]; ok {
		if items, ok := raw.(map[string]any); ok && items != nil {
			return items
		}
	}
	items := map[string]any{}
	playbook["items"] = items
	return items
}

// actionField 读取动作字段，缺失返回 ""（对齐 dict.get(key, "")）。
func actionField(act map[string]any, key string) any {
	v, ok := act[key]
	if !ok {
		return ""
	}
	return v
}

// syncRecommendedRoleType 将 agent_change 新推荐的 role_type 同步进 taxonomy YAML。
// Python: l3.py:88 _sync_recommended_role_type
func syncRecommendedRoleType(roleType, description, taxonomyPath string) error {
	if roleType == "" {
		return nil
	}
	taxonomy, err := LoadYAML(taxonomyPath)
	if err != nil {
		return err
	}
	if _, exists := taxonomy[roleType]; exists {
		return nil
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = "Recommended role type (auto-synced from playbook item)."
	}
	taxonomy[roleType] = desc
	if err := SaveYAML(taxonomyPath, taxonomy); err != nil {
		return err
	}
	logger.Info(logComponent).
		Str("role_type", roleType).
		Str("taxonomy_path", taxonomyPath).
		Msg("synced new recommended_role_type into taxonomy")
	return nil
}

// validateL3ActionsResult 校验并构造 L3ActionsResult。
func validateL3ActionsResult(raw any) (*L3ActionsResult, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("validation error: expected JSON object, got %T", raw)
	}
	result := &L3ActionsResult{Actions: []map[string]any{}}
	v, exists := m["actions"]
	if !exists {
		return result, nil
	}
	if v == nil {
		return nil, fmt.Errorf("validation error: actions must be list, got null")
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("validation error: actions must be list, got %T", v)
	}
	for _, item := range arr {
		action, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("validation error: action must be dict, got %T", item)
		}
		result.Actions = append(result.Actions, action)
	}
	return result, nil
}

// validateL3MergesResult 校验并构造 L3MergesResult。
func validateL3MergesResult(raw any) (*L3MergesResult, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("validation error: expected JSON object, got %T", raw)
	}
	result := &L3MergesResult{Merges: []L3MergeGroup{}}
	v, exists := m["merges"]
	if !exists {
		return result, nil
	}
	if v == nil {
		return nil, fmt.Errorf("validation error: merges must be list, got null")
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("validation error: merges must be list, got %T", v)
	}
	for i, rawGroup := range arr {
		groupMap, ok := rawGroup.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("validation error: merges[%d] must be dict, got %T", i, rawGroup)
		}
		group := L3MergeGroup{MergeIDs: []string{}}
		if val, exists := groupMap["keep_id"]; exists && val != nil {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("validation error: keep_id must be string, got %T", val)
			}
			group.KeepID = s
		}
		if val, exists := groupMap["merge_ids"]; exists && val != nil {
			ids, ok := val.([]any)
			if !ok {
				return nil, fmt.Errorf("validation error: merge_ids must be list, got %T", val)
			}
			for _, rawID := range ids {
				s, ok := rawID.(string)
				if !ok {
					return nil, fmt.Errorf("validation error: merge_ids item must be string, got %T", rawID)
				}
				group.MergeIDs = append(group.MergeIDs, s)
			}
		}
		if val, exists := groupMap["merged_description"]; exists && val != nil {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("validation error: merged_description must be string, got %T", val)
			}
			group.MergedDescription = s
		}
		result.Merges = append(result.Merges, group)
	}
	return result, nil
}

// mergeString 从 map 或 L3MergeGroup 读取字符串字段（对齐 _merge_value）。
func mergeString(merge any, key string) string {
	switch m := merge.(type) {
	case map[string]any:
		return getStringOr(m, key, "")
	case map[string]string:
		return m[key]
	case *L3MergeGroup:
		if m == nil {
			return ""
		}
		switch key {
		case "keep_id":
			return m.KeepID
		case "merged_description":
			return m.MergedDescription
		}
	case L3MergeGroup:
		return mergeString(&m, key)
	}
	return ""
}

// mergeStringSlice 从 map 或 L3MergeGroup 读取字符串切片字段（merge_ids）。
func mergeStringSlice(merge any, key string) []string {
	switch m := merge.(type) {
	case map[string]any:
		if key != "merge_ids" {
			return nil
		}
		return stringsFromAnyGeneric(asAnySlice(m[key]))
	case map[string]string:
		if key != "merge_ids" {
			return nil
		}
		return nil
	case *L3MergeGroup:
		if m == nil || key != "merge_ids" {
			return nil
		}
		return m.MergeIDs
	case L3MergeGroup:
		return mergeStringSlice(&m, key)
	}
	return nil
}

// stringsFromAnyGeneric 将 []any 转为 []string（保留字符串元素；非字符串用 fmt.Sprint）。
func stringsFromAnyGeneric(items []any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		} else {
			out = append(out, fmt.Sprint(item))
		}
	}
	return out
}
