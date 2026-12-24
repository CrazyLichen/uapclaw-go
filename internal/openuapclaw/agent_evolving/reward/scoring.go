package reward

import (
	"math"
	"strconv"
)

// ──────────────────────────── 常量 ────────────────────────────

// Stat statuses 四态（scoring.py:5）。
var Statuses = []string{"met", "partial", "unmet", "unknown"}

// valueTable 状态分值（scoring.py:7 VALUE）。
var valueTable = map[string]float64{"met": 1.0, "partial": 0.5, "unmet": 0.0}

// FloorWeight 基础项权重（scoring.py:9；其余归挑战项）。
const FloorWeight = 0.5

// FloorFailCap 基础项未达成时维度分上限（scoring.py:11）。
const FloorFailCap = 25

// ──────────────────────────── 导出函数 ────────────────────────────

// IsFloor claim 是否基础项（scoring.py:14-15）。
func IsFloor(claim map[string]any) bool {
	if level := stringOf(claim["level"]); level != "" {
		return level == "floor"
	}
	return true
}

// Score 维度分 0-100，纯代码计算（scoring.py:18-42）。基础项与挑战项各自取
// met=1/partial=0.5/unmet=0 的均值，按 FloorWeight:(1-FloorWeight) 加权。
// unknown 不计入；全部 unknown 或无 statuses → 不计分（nil，Go 用 ok=false）。
// 基础项有 unmet 时封顶 FloorFailCap。
func Score(criterion map[string]any, statuses []string) (int, bool) {
	if len(statuses) == 0 || allUnknown(statuses) {
		return 0, false
	}
	claims := anyItems(criterion["claims"])
	var floorValues, challengeValues []float64
	for i, status := range statuses {
		if status == "unknown" {
			continue
		}
		isFloor := true
		if i < len(claims) {
			if claim, ok := claims[i].(map[string]any); ok {
				isFloor = IsFloor(claim)
			}
		}
		if isFloor {
			floorValues = append(floorValues, valueTable[status])
		} else {
			challengeValues = append(challengeValues, challengeValue(status))
		}
	}
	floorPart, challengePart := mean(floorValues), mean(challengeValues)
	var value int
	switch {
	case len(floorValues) == 0:
		value = int(math.Round(100 * challengePart)) // 只有挑战项（或基础项全 unknown）
	case len(challengeValues) == 0:
		value = int(math.Round(100 * floorPart)) // 只有基础项落定（如纯要求 rubric）
	default:
		value = int(math.Round(100 * (FloorWeight*floorPart + (1-FloorWeight)*challengePart)))
	}
	for i, status := range statuses {
		if status != "unmet" || i >= len(claims) {
			continue
		}
		if claim, ok := claims[i].(map[string]any); ok && IsFloor(claim) {
			value = minInt(value, FloorFailCap)
			break
		}
	}
	return value, true
}

// Total 总分 0-100：有分维度的平均；无可计分维度 → 不计分（scoring.py:45-48）。
func Total(results []map[string]any) (int, bool) {
	scored := []int{}
	for _, r := range results {
		if score, ok := r["score"].(int); ok {
			scored = append(scored, score)
		} else if f, isFloat := r["score"].(float64); isFloat {
			scored = append(scored, int(f))
		}
	}
	if len(scored) == 0 {
		return 0, false
	}
	sum := 0
	for _, s := range scored {
		sum += s
	}
	return int(math.Round(float64(sum) / float64(len(scored)))), true
}

// ToResult 判定结果组装（scoring.py:51-64）。verdict 为判定者的 JSON 回复。
func ToResult(criterion map[string]any, verdict map[string]any, evidence any) map[string]any {
	rows := map[int]map[string]any{}
	for _, raw := range anyItems(verdict["claims"]) {
		if row, ok := raw.(map[string]any); ok {
			rows[intOf(row["index"])] = row
		}
	}
	claims := []map[string]any{}
	statusList := []string{}
	for index, rawClaim := range anyItems(criterion["claims"]) {
		claim, _ := rawClaim.(map[string]any)
		if claim == nil {
			claim = map[string]any{}
		}
		merged := map[string]any{}
		for k, v := range claim {
			merged[k] = v
		}
		row := rows[index]
		status := "unknown"
		if row != nil {
			if s := stringOf(row["status"]); contains(Statuses, s) {
				status = s
			}
			if reason := stringOf(row["reason"]); reason != "" {
				merged["reason"] = reason
			} else if _, has := merged["reason"]; !has {
				merged["reason"] = ""
			}
		} else if _, has := merged["reason"]; !has {
			merged["reason"] = ""
		}
		merged["status"] = status
		claims = append(claims, merged)
		statusList = append(statusList, status)
	}
	score, scored := Score(criterion, statusList)
	out := map[string]any{
		"id": stringOf(criterion["id"]), "name": stringOf(criterion["name"]),
		"goal": stringOf(criterion["goal"]), "score": score, "scored": scored,
		"summary": stringOf(verdict["summary"]),
		"claims":  toAnyMaps(claims), "evidence": evidence,
	}
	if kind := stringOf(criterion["kind"]); kind != "" {
		out["kind"] = kind
	}
	return out
}

// ClaimGains {"<维度id>#<序>": 达成该子项总分能涨多少}（scoring.py:67-79）；
// unknown 也算（展示它达成了会加多少分）。
func ClaimGains(results []map[string]any) map[string]float64 {
	var scored []map[string]any
	for _, r := range results {
		if _, ok := r["score"].(int); ok {
			scored = append(scored, r)
		}
	}
	gains := map[string]float64{}
	for _, r := range scored {
		score := intOf(r["score"])
		claimMaps := []map[string]any{}
		for _, raw := range anyItems(r["claims"]) {
			if c, ok := raw.(map[string]any); ok {
				claimMaps = append(claimMaps, c)
			}
		}
		statuses := make([]string, 0, len(claimMaps))
		for _, c := range claimMaps {
			statuses = append(statuses, stringOf(c["status"]))
		}
		for index, claim := range claimMaps {
			if stringOf(claim["status"]) == "met" {
				continue
			}
			raised := append(append(append([]string{}, statuses[:index]...), "met"), statuses[index+1:]...)
			raisedScore, ok := Score(r, raised)
			if !ok {
				continue
			}
			gains[stringOf(r["id"])+"#"+itoa(index)] = math.Round(float64(raisedScore-score)/float64(len(scored))*10) / 10
		}
	}
	return gains
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// challengeValue 挑战项分值（与 valueTable 同值；独立函数便于日后分级）。
func challengeValue(status string) float64 { return valueTable[status] }

// allUnknown 是否全部 unknown。
func allUnknown(statuses []string) bool {
	for _, s := range statuses {
		if s != "unknown" {
			return false
		}
	}
	return true
}

// mean 均值；空切片为 0。
func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0.0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// toAnyMaps []map[string]any → []any。
func toAnyMaps(claims []map[string]any) []any {
	out := make([]any, 0, len(claims))
	for _, c := range claims {
		out = append(out, c)
	}
	return out
}

// minInt 两整数取小。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// itoa 整数转字符串（strconv.Itoa 别名）。
func itoa(n int) string { return strconv.Itoa(n) }

