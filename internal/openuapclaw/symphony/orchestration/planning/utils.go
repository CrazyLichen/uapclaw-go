package planning

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// CANFeed can_feed 关系类型常量（对齐 utils.py:8 CAN_FEED）。
const CANFeed = "can_feed"

// ──────────────────────────── 导出函数 ────────────────────────────

// EvolutionEdgeKey 构造「源→目标:关系」演化边键（对齐 utils.py:11 evolution_edge_key）。
func EvolutionEdgeKey(sourceID, targetID, relationType string) string {
	return sourceID + "->" + targetID + ":" + relationType
}

// SkillID 归一节点 ID：剥 skill:/capability: 前缀（对齐 utils.py:15 skill_id；
// Python removeprefix 链式两次，顺序照搬）。
func SkillID(nodeID any) string {
	text := pyString(nodeID)
	text = strings.TrimPrefix(text, "skill:")
	return strings.TrimPrefix(text, "capability:")
}

// Clamp 钳制到 [0,1]（对齐 utils.py:20 clamp）。
func Clamp(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// SkillPayload 投影技能为 LLM 判读载荷（对齐 utils.py:24 skill_payload；
// id/name 保留原值不剥前缀，description 截 800）。
func SkillPayload(skill map[string]any) map[string]any {
	currentSkillID := pyString(skill["id"])
	return map[string]any{
		"id":          currentSkillID,
		"name":        pyString(orDefault(skill["name"], currentSkillID)),
		"description": truncateRunes(pyString(skill["description"]), 800),
	}
}

// EligibleCanFeedEdges 过滤可用 can_feed 边并按 (-confidence, source, target)
// 排序（对齐 utils.py:33 eligible_can_feed_edges）。
func EligibleCanFeedEdges(edges []map[string]any, knownSkillIDs map[string]bool, minConfidence float64) []map[string]any {
	eligible := make([]map[string]any, 0, len(edges))
	for _, edge := range edges {
		sourceID := SkillID(edge["source"])
		targetID := SkillID(edge["target"])
		if pyString(edge["type"]) != CANFeed {
			continue
		}
		if pyFloat(edge["confidence"]) < minConfidence {
			continue
		}
		if !knownSkillIDs[sourceID] || !knownSkillIDs[targetID] {
			continue
		}
		eligible = append(eligible, edge)
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		ci, cj := pyFloat(eligible[i]["confidence"]), pyFloat(eligible[j]["confidence"])
		if ci != cj {
			return ci > cj
		}
		si, sj := SkillID(eligible[i]["source"]), SkillID(eligible[j]["source"])
		if si != sj {
			return si < sj
		}
		return SkillID(eligible[i]["target"]) < SkillID(eligible[j]["target"])
	})
	return eligible
}

// NormalizeKnownSkillIDs 归一候选技能短名单：去重、剔除未知/空项；
// nil 入参或过滤后为空返回 nil（对齐 utils.py:60 normalize_known_skill_ids）。
func NormalizeKnownSkillIDs(values []string, knownSkillIDs map[string]bool) []string {
	if values == nil {
		return nil
	}
	output := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, value := range values {
		currentSkillID := strings.TrimSpace(value)
		if currentSkillID != "" && !seen[currentSkillID] && knownSkillIDs[currentSkillID] {
			seen[currentSkillID] = true
			output = append(output, currentSkillID)
		}
	}
	if len(output) == 0 {
		return nil
	}
	return output
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pyString 等价 Python str(value or "")：nil 归空，非串走 fmt。
func pyString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// orDefault 值为 nil/空串时回默认（等价 Python `x or default`）。
func orDefault(value any, def any) any {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok && s == "" {
		return def
	}
	return value
}

// round3 等价 Python round(x, 3)。
func round3(value float64) float64 {
	return math.Round(value*1000) / 1000
}

// truncateRunes 按 rune 截断（等价 Python 字符串切片 [:n]，中文按字符计）。
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// pyFloat 等价 Python float(value or 0.0)：nil 回 0，类型不符回 0（float() 语义）。
func pyFloat(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case bool:
		if v {
			return 1
		}
		return 0
	default:
		return 0
	}
}

// pyBool 等价 Python bool(value)：nil 用 def 回落（供 item.get("required", True) 语义）。
func pyBool(value any, def bool) bool {
	if value == nil {
		return def
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	default:
		return true
	}
}
