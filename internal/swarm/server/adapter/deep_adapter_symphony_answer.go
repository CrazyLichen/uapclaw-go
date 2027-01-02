package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	team "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/team"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// ──────────────────────────── 常量 ────────────────────────────

var forbiddenSymphonyArtifactFields = map[string]bool{
	"artifact_path": true,
	"artifact_root": true,
	"target_dir":    true,
	"target_path":   true,
	"output_dir":    true,
	"output_path":   true,
	"output_root":   true,
	"package_dir":   true,
	"package_path":  true,
}

var allowedTransportContextFields = map[string]bool{
	"project_dir":  true,
	"cwd":          true,
	"trusted_dirs": true,
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleSymphonyExperienceAnswer 处理经验回答并返回受理结果。
func (d *DeepAdapter) handleSymphonyExperienceAnswer(ctx context.Context, requestID string, answers []ApprovalAnswer, params map[string]any) map[string]any {
	if params == nil {
		return map[string]any{"accepted": false, "resolved": false, "reason": "client_path_rejected"}
	}
	meta := evolutionMetaFromParams(params)
	if containsClientArtifactField(params) {
		return map[string]any{"accepted": false, "resolved": false, "reason": "client_path_rejected"}
	}
	recipeIDValue := meta["recipe_id"]
	if recipeIDValue == nil || toStringSymphony(recipeIDValue) == "" {
		recipeIDValue = params["recipe_id"]
	}
	var versionValue any
	if value, exists := meta["recipe_version"]; exists {
		versionValue = value
	} else {
		versionValue = params["recipe_version"]
	}
	recipeID, recipeVersion, err := swarmsymphony.ParseRecipeReference(recipeIDValue, versionValue)
	if err != nil {
		return map[string]any{"accepted": false, "resolved": false, "reason": err.Error()}
	}
	service := swarmtools.GetSwarmSymphonyService()
	if service == nil {
		return map[string]any{"accepted": false, "resolved": false, "reason": "service_unavailable"}
	}
	if !answersSelectOption(answers, []string{"安装", "install"}) {
		service.DeferCandidate(recipeID, recipeVersion)
		return map[string]any{
			"accepted":       true,
			"resolved":       true,
			"installed":      false,
			"deferred":       true,
			"recipe_id":      recipeID,
			"recipe_version": recipeVersion,
			"request_id":     requestID,
		}
	}
	packageID := strings.TrimSpace(toStringSymphony(params["package_id"]))
	integrity := strings.TrimSpace(toStringSymphony(params["integrity"]))
	var manager swarmsymphony.SkillInstallManager
	if d.skillManager != nil {
		manager = d.skillManager
	}
	receipt := service.InstallCandidate(ctx, requestID, recipeID, recipeVersion, packageID, integrity, manager)
	refreshWarnings := make([]string, 0)
	if receipt.Installed && receipt.NewlyInstalledValue() {
		if refreshErr := d.RefreshSkillRails(ctx); refreshErr != nil {
			refreshWarnings = append(refreshWarnings, "agent_skill_rails")
			logger.Warn(logComponent).Err(refreshErr).Msg("[JiuWenSwarmDeepAdapter] Agent Skill rail refresh failed")
		}
		// team skill views 刷新（对齐 Python try/except：失败追加 refresh_warnings）
		if _, refreshErr := team.ReloadTeamSkillViewsAcrossManagers(ctx, ""); refreshErr != nil {
			refreshWarnings = append(refreshWarnings, "team_skill_views")
			logger.Warn(logComponent).Err(refreshErr).Msg("[JiuWenSwarmDeepAdapter] Team Skill view refresh failed")
		}
		if graphResult := service.StartRefreshGraph(ctx, false); graphResult == nil {
			refreshWarnings = append(refreshWarnings, "static_skill_graph")
			logger.Warn(logComponent).Msg("[JiuWenSwarmDeepAdapter] Skill Graph refresh failed")
		} else if success, ok := graphResult["success"].(bool); ok && !success {
			refreshWarnings = append(refreshWarnings, "static_skill_graph")
			logger.Warn(logComponent).Str("detail", toStringSymphony(graphResult["detail"])).Msg("[JiuWenSwarmDeepAdapter] Skill Graph refresh failed")
		}
	}
	result := receipt.ToMap()
	result["accepted"] = true
	result["resolved"] = true
	if len(refreshWarnings) > 0 {
		result["refresh_warnings"] = refreshWarnings
	}
	return result
}

// evolutionMetaFromParams 从参数中提取演化元数据（优先 evolution_meta，其次 _evolution_meta）。
func evolutionMetaFromParams(params map[string]any) map[string]any {
	if params == nil {
		return map[string]any{}
	}
	for _, key := range []string{"evolution_meta", "_evolution_meta"} {
		if raw, ok := params[key].(map[string]any); ok {
			copied := make(map[string]any, len(raw))
			for k, v := range raw {
				copied[k] = v
			}
			return copied
		}
	}
	return map[string]any{}
}

// containsClientArtifactField 判断参数顶层是否含客户端产物字段。
func containsClientArtifactField(params map[string]any) bool {
	return containsArtifactValue(params, true)
}

// containsArtifactValue 递归判断值中是否含禁止出现的产物字段（顶层跳过允许的传输上下文键）。
func containsArtifactValue(value any, topLevel bool) bool {
	switch typed := value.(type) {
	case map[string]any:
		for rawKey, item := range typed {
			key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", rawKey))), "-", "_")
			if topLevel && allowedTransportContextFields[key] {
				continue
			}
			if forbiddenSymphonyArtifactFields[key] || containsArtifactValue(item, false) {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if containsArtifactValue(item, false) {
				return true
			}
		}
	case []map[string]any:
		for _, item := range typed {
			if containsArtifactValue(item, false) {
				return true
			}
		}
	}
	return false
}

// answersSelectOption 判断审批答案是否选择了给定标签之一（忽略大小写与空白）。
func answersSelectOption(answers []ApprovalAnswer, labels []string) bool {
	normalized := make(map[string]bool, len(labels))
	for _, label := range labels {
		normalized[strings.ToLower(strings.TrimSpace(label))] = true
	}
	for _, answer := range answers {
		for _, option := range answer.SelectedOptions {
			if normalized[strings.ToLower(strings.TrimSpace(option))] {
				return true
			}
		}
	}
	return false
}

// toStringSymphony 把任意值转为字符串（nil 返回空串）。
func toStringSymphony(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}
