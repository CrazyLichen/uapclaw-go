package symphony

// service_candidates.go 候选/flow 段（一比一对齐 service.py:94-1019 候选消费面；
// 16.8a 真数据源——D-16.6a-b2-1 桩回收）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// DeferCandidate 延后候选（对齐 service.py:944 defer_candidate；
// release 失败 warn 降级照 Python try/except）。
func (s *SwarmSymphonyService) DeferCandidate(recipeID string, version int) {
	key := candidateKey(recipeID, version)
	s.stateMu.Lock()
	delete(s.notifiedCandidates, key)
	s.stateMu.Unlock()
	runtime := s.runtime
	if runtime == nil || runtime.FlowEngine == nil {
		return
	}
	runtime.FlowEngine.ReleaseCandidate(recipeID, version)
}

// ListExperienceCandidates 返回 Core Flow store 留存的候选（对齐 service.py:980）。
func (s *SwarmSymphonyService) ListExperienceCandidates(ctx context.Context) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return map[string]any{"success": true, "enabled": false, "candidates": []map[string]any{}}
	}
	runtime, runtimeErr := s.runtimeFor(config, nil)
	if runtimeErr == nil && runtime != nil && runtime.FlowEngine != nil {
		return map[string]any{
			"success":    true,
			"enabled":    true,
			"candidates": candidatesPayload(runtime.FlowEngine.ListCandidates()),
		}
	}
	return map[string]any{"success": true, "enabled": true, "candidates": []map[string]any{}}
}

// RequestExperienceCandidate 重发候选（对齐 service.py:994 request_experience_candidate；
// 经既有 Host question 流重发）。
func (s *SwarmSymphonyService) RequestExperienceCandidate(ctx context.Context, recipeID string, recipeVersion int, sessionID, channelID string) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return map[string]any{"success": false, "reason": "flow_disabled"}
	}
	var candidate *flow.CombinationCandidate
	if runtime, runtimeErr := s.runtimeFor(config, nil); runtimeErr == nil && runtime != nil && runtime.FlowEngine != nil {
		candidate = runtime.FlowEngine.GetCandidate(recipeID, recipeVersion)
	}
	if candidate == nil {
		return map[string]any{"success": false, "reason": "candidate_not_found"}
	}
	if err := s.notifyCandidate(ctx, candidate, sessionID, channelID); err != nil {
		// Python: _notify_candidate 异常向上传播由调用方兜底；此处同形承载
		return map[string]any{"success": false, "reason": "push_failed"}
	}
	return map[string]any{"success": true}
}

// ExperienceRequestID 候选稳定请求 ID（对齐 service.py:82 experience_request_id：
// sha256(f"{recipe_id}:{version}") 前 20 位 → symphony_experience_<digest>）。
func ExperienceRequestID(recipeID string, version int) string {
	digest := sha256.Sum256([]byte(recipeID + ":" + itoa(version)))
	return "symphony_experience_" + hex.EncodeToString(digest[:])[:20]
}

// uniqueCandidates 候选去重保序（对齐 service.py:94 _unique_candidates）。
func uniqueCandidates(candidates []flow.CombinationCandidate) []flow.CombinationCandidate {
	output := []flow.CombinationCandidate{}
	seen := map[string]bool{}
	for i := range candidates {
		key := candidateKey(candidates[i].RecipeID, candidates[i].Version)
		if seen[key] {
			continue
		}
		seen[key] = true
		output = append(output, candidates[i])
	}
	return output
}

// CandidateQuestion 候选审批卡 payload（对齐 service.py:100-165 候选问题构造：
// chat.ask_user_question + evolution_meta approval/install）。
func CandidateQuestion(candidate *flow.CombinationCandidate, requestID string) map[string]any {
	packageName := candidate.Name
	if packageName == "" {
		packageName = "组合技能包"
	}
	applicability := candidate.Applicability
	if applicability == "" {
		applicability = "适合需要多个技能配合完成的类似任务。"
	}
	structure := structureText(candidate.Structure)
	question := strings.Join([]string{
		"系统发现这套能力组合在类似任务中表现稳定，可以保存为技能包，以后遇到类似任务时直接使用。",
		"",
		"**技能包名称**",
		packageName,
		"",
		"**适用场景**",
		applicability,
		"",
		"**包含的技能及执行顺序**",
		structure,
	}, "\n")
	return map[string]any{
		"event_type": "chat.ask_user_question",
		"request_id": requestID,
		"questions": []map[string]any{
			{
				"header":       "发现可复用的技能包",
				"question":     question,
				"options":      candidateOptions(),
				"multi_select": false,
			},
		},
		"evolution_meta": map[string]any{
			"event_kind":     "approval",
			"rail_kind":      "symphony_experience",
			"approval_kind":  "install",
			"request_id":     requestID,
			"recipe_id":      candidate.RecipeID,
			"recipe_version": candidate.Version,
		},
	}
}

// candidateOptions 审批卡选项族（对齐 service.py:136-152 两选项）。
func candidateOptions() []map[string]any {
	return []map[string]any{
		{
			"label":       "创建技能包",
			"value":       "install",
			"description": "保存这套能力组合，供以后直接使用。",
		},
		{
			"label":       "暂不创建",
			"value":       "defer",
			"description": "保留这条推荐，本次不创建技能包。",
		},
	}
}

// structureText 组合结构文本（对齐 service.py:116 structure 变量：
// 每项 "`source` → `target`"（relation 丢弃），空 → "根据任务需要组合使用"）。
func structureText(structure [][3]string) string {
	lines := make([]string, 0, len(structure))
	for _, item := range structure {
		lines = append(lines, "`"+item[0]+"` → `"+item[1]+"`")
	}
	if len(lines) == 0 {
		return "根据任务需要组合使用"
	}
	return strings.Join(lines, "\n")
}

// candidatesPayload 候选载荷族（对齐 service.py:167 _candidate_payload）。
func candidatesPayload(candidates []flow.CombinationCandidate) []map[string]any {
	payloads := make([]map[string]any, 0, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		structure := make([][]string, 0, len(c.Structure))
		for _, item := range c.Structure {
			structure = append(structure, []string{item[0], item[1], item[2]})
		}
		payloads = append(payloads, map[string]any{
			"recipe_id":       c.RecipeID,
			"recipe_version":  c.Version,
			"name":            c.Name,
			"applicability":   c.Applicability,
			"structure":       structure,
			"execution_count": c.ExecutionCount,
			"success_count":   c.SuccessCount,
			"success_rate":    c.SuccessRate,
		})
	}
	return payloads
}

// candidateKey 候选守卫键（service.py (recipe_id, version) 元组承载）。
func candidateKey(recipeID string, version int) string {
	return recipeID + "\x00" + itoa(version)
}

// itoa int 字符串化（本文件局部）。
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	negative := v < 0
	if negative {
		v = -v
	}
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	if negative {
		return "-" + digits
	}
	return digits
}

// trimCandidateID 保留（候选 ID 归一锚）。
var _ = strings.TrimSpace
