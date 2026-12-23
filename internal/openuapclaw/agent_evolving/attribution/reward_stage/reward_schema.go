package rewardstage

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
)

// SchemaVersion Reward 提交的线协议版本（reward_schema.py:20）。
const SchemaVersion = "attribution.reward.v1"

// RewardSchemaError 一次提交的 Reward 载荷未通过格式校验（reward_schema.py:23）。
type RewardSchemaError struct {
	// Errors 全部格式错误
	Errors []string
}

// Error 实现 error 接口。
func (e *RewardSchemaError) Error() string { return strings.Join(e.Errors, "; ") }

// ──────────────────────────── 结构体 ────────────────────────────

// RewardResult 一次校验通过的 Reward 提交（reward_schema.py:135）。
type RewardResult struct {
	// Overall 总分与评语
	Overall *attribution.RewardOverall
	// Dimensions 维度列表
	Dimensions []*attribution.RewardDimension
	// Categories 类别列表（展示用）
	Categories []map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ValidateRewardPayload 返回格式错误列表；空列表即有效（reward_schema.py:26）。
func ValidateRewardPayload(payload any) []string {
	var errors []string
	obj, ok := payload.(map[string]any)
	if !ok {
		return []string{"payload must be an object"}
	}
	overall, hasOverall := obj["overall"].(map[string]any)
	if !hasOverall {
		errors = append(errors, "overall is required and must be an object")
	} else {
		if strings.TrimSpace(stringOfAny(overall["comment"])) == "" {
			errors = append(errors, "overall.comment is required")
		}
		totalScore, isNumber := obj["overall"].(map[string]any)["total_score"].(float64)
		if !isNumber {
			errors = append(errors, "overall.total_score is required and must be a number")
		} else if totalScore < 0 || totalScore > 100 {
			errors = append(errors, "overall.total_score must be within [0, 100]")
		}
	}
	if categories, exists := obj["categories"]; exists && categories != nil {
		list, isList := categories.([]any)
		if !isList {
			errors = append(errors, "categories must be a list")
		} else {
			for index, item := range list {
				category, isMap := item.(map[string]any)
				if !isMap || strings.TrimSpace(stringOfAny(category["name"])) == "" {
					errors = append(errors, fmt.Sprintf("categories[%d].name is required", index))
					continue
				}
				if score, exists := category["score"]; exists && score != nil {
					if _, isNumber := score.(float64); !isNumber {
						errors = append(errors, fmt.Sprintf("categories[%d].score must be a number", index))
					}
				}
			}
		}
	}
	dimensions, isList := obj["dimensions"].([]any)
	if !isList || len(dimensions) == 0 {
		errors = append(errors, "dimensions is required and must be a non-empty list")
	} else {
		for index, item := range dimensions {
			dimension, isMap := item.(map[string]any)
			if !isMap {
				errors = append(errors, fmt.Sprintf("dimensions[%d] must be an object", index))
				continue
			}
			for _, key := range []string{"category", "requirement", "comment"} {
				if strings.TrimSpace(stringOfAny(dimension[key])) == "" {
					errors = append(errors, fmt.Sprintf("dimensions[%d].%s is required", index, key))
				}
			}
			score, isNumber := dimension["score"].(float64)
			if !isNumber {
				errors = append(errors, fmt.Sprintf("dimensions[%d].score is required and must be a number", index))
			} else if score < 0 || score > 100 {
				errors = append(errors, fmt.Sprintf("dimensions[%d].score must be within [0, 100]", index))
			}
			if related, exists := dimension["related_signal_ids"]; exists && related != nil {
				if _, isList := related.([]any); !isList {
					errors = append(errors, fmt.Sprintf("dimensions[%d].related_signal_ids must be a list", index))
				}
			}
		}
	}
	return errors
}

// ParseRewardPayload 解析并校验提交载荷，失败抛 RewardSchemaError
// （reward_schema.py:79）。
func ParseRewardPayload(payload any) (*attribution.RewardOverall, []*attribution.RewardDimension, error) {
	errors := ValidateRewardPayload(payload)
	if len(errors) > 0 {
		return nil, nil, &RewardSchemaError{Errors: errors}
	}
	obj := payload.(map[string]any)
	overall := obj["overall"].(map[string]any)
	totalScore := int(anyToFloat(overall["total_score"]))
	resultOverall := &attribution.RewardOverall{
		Comment:    stringOfAny(overall["comment"]),
		TotalScore: totalScore,
	}
	dimensions := make([]*attribution.RewardDimension, 0, len(obj["dimensions"].([]any)))
	for _, item := range obj["dimensions"].([]any) {
		dimension := item.(map[string]any)
		var related []string
		if list, ok := dimension["related_signal_ids"].([]any); ok {
			for _, entry := range list {
				related = append(related, stringOfAny(entry))
			}
		}
		dimensions = append(dimensions, &attribution.RewardDimension{
			Category:         stringOfAny(dimension["category"]),
			Requirement:      stringOfAny(dimension["requirement"]),
			Comment:          stringOfAny(dimension["comment"]),
			Score:            anyToFloat(dimension["score"]),
			RelatedSignalIDs: related,
		})
	}
	return resultOverall, dimensions, nil
}

// RewardResultFromPayload 从载荷构造 RewardResult（reward_schema.py:155）。
func RewardResultFromPayload(payload any) (*RewardResult, error) {
	overall, dimensions, err := ParseRewardPayload(payload)
	if err != nil {
		return nil, err
	}
	categories := []map[string]any{}
	if obj, ok := payload.(map[string]any); ok {
		if list, isList := obj["categories"].([]any); isList && len(list) > 0 {
			for _, item := range list {
				if category, isMap := item.(map[string]any); isMap {
					copied := map[string]any{}
					for key, value := range category {
						copied[key] = value
					}
					categories = append(categories, copied)
				}
			}
		}
	}
	return &RewardResult{Overall: overall, Dimensions: dimensions, Categories: categories}, nil
}

// ToPayload 还原为线协议载荷（reward_schema.py:168）。
func (r *RewardResult) ToPayload() map[string]any {
	dimensions := make([]map[string]any, 0, len(r.Dimensions))
	for _, dimension := range r.Dimensions {
		dimensions = append(dimensions, map[string]any{
			"category":           dimension.Category,
			"requirement":        dimension.Requirement,
			"comment":            dimension.Comment,
			"score":              dimension.Score,
			"related_signal_ids": append([]string(nil), dimension.RelatedSignalIDs...),
		})
	}
	return map[string]any{
		"schema_version": SchemaVersion,
		"overall":        r.Overall.ToDict(),
		"categories":     r.Categories,
		"dimensions":     dimensions,
	}
}

// RewardToSignals 把 Reward 维度转换为归因信号（reward_schema.py:189）。
// node_ids 从各维度引用的过程信号收集（锚点，非成因定位）。
func RewardToSignals(reward *RewardResult, relatedSignals []*attribution.DiagnosticSignal) []*attribution.DiagnosticSignal {
	byID := map[string]*attribution.DiagnosticSignal{}
	for _, signal := range relatedSignals {
		byID[signal.SignalID] = signal
	}
	signals := make([]*attribution.DiagnosticSignal, 0, len(reward.Dimensions))
	for _, dimension := range reward.Dimensions {
		var nodeIDs []string
		var tsNs *int64
		var messageID *string
		for _, signalID := range dimension.RelatedSignalIDs {
			signal := byID[signalID]
			if signal == nil {
				continue
			}
			for _, nodeID := range signal.NodeIDs {
				if !containsStr(nodeIDs, nodeID) {
					nodeIDs = append(nodeIDs, nodeID)
				}
			}
			if tsNs == nil && signal.TsNs != nil {
				tsNs = signal.TsNs
			}
			if messageID == nil && signal.MessageID != nil {
				messageID = signal.MessageID
			}
		}
		tier := attribution.RewardTier(dimension.Score)
		score := dimension.Score
		metadata := map[string]any{"category": dimension.Category, "related_signal_ids": append([]string(nil), dimension.RelatedSignalIDs...)}
		signals = append(signals, attribution.DiagnosticSignalCreate(
			dimension.Requirement+"\n"+dimension.Comment,
			attribution.SignalSourceReward,
			strPtr(tier),
			nodeIDs,
			&score, tsNs, messageID, nil, metadata, nil,
		))
	}
	return signals
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// stringOfAny any 转字符串（nil 返回空串）。
func stringOfAny(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// anyToFloat any 宽松转浮点（非法返回 0）。
func anyToFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	default:
		return 0
	}
}

// containsStr 切片包含判断。
func containsStr(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// strPtr 字符串指针。
func strPtr(text string) *string { return &text }

// sortStrings 排序助手（保持 sort 引用）。
var _ = sort.Strings

// int64Ptr 取值指针（测试与转换共用）。
func int64Ptr(v int64) *int64 { return &v }
