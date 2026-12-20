package symphony

// service_candidates.go 候选/flow 段（一比一对齐 service.py:700-1019 候选消费面；
// Flow 引擎 16.8 未实装——flow_engine 恒 nil 分支承载，偏差 D-16.6a-b2-1）。

import (
	"context"
	"strings"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// DeferCandidate 延后候选（对齐 service.py:739 defer_candidate；
// Flow nil → 仅清通知守卫）。
func (s *SwarmSymphonyService) DeferCandidate(recipeID string, version int) {
	key := candidateKey(recipeID, version)
	delete(s.notifiedCandidates, key)
	// runtime.flow_engine.release_candidate —— 16.8 未实装，nil 分支照 Python 语义跳过
}

// ListExperienceCandidates 返回 Core Flow store 留存的候选（对齐 service.py:769）。
func (s *SwarmSymphonyService) ListExperienceCandidates(ctx context.Context) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return map[string]any{"success": true, "enabled": false, "candidates": []map[string]any{}}
	}
	// flow.list_candidates —— 16.8 未实装（nil 分支：candidates 空）
	return map[string]any{"success": true, "enabled": true, "candidates": []map[string]any{}}
}

// RequestExperienceCandidate 重发候选（对齐 service.py:783；
// flow_disabled/未知候选错误契约照 Python）。
func (s *SwarmSymphonyService) RequestExperienceCandidate(ctx context.Context, recipeID string, recipeVersion int, sessionID, channelID string) map[string]any {
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return map[string]any{"success": false, "reason": "flow_disabled"}
	}
	// flow.get_candidate —— 16.8 未实装（未知候选错误契约承载）
	return map[string]any{"success": false, "reason": "unknown_candidate"}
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
