package attribution

import (
	"sort"
	"strings"
)

// CompletionRuntime 收口判定所需的运行时只读面（closure.py 对 NodeBackedRuntime
// 的 duck-typing getattr 访问等价接口，由 NodeBackedRuntime 实现）。
type CompletionRuntime interface {
	// RewardAttributions reward 台账：signal_id → 条目列表
	RewardAttributions() map[string][]map[string]any
	// SkillAttributions skill 台账：signal_id → 条目列表
	SkillAttributions() map[string][]map[string]any
	// ExperienceAttributions experience 台账：signal_id → 条目列表
	ExperienceAttributions() map[string][]map[string]any
	// Marks 信号主题标记：signal_id → (类别 → 标记)
	Marks() map[string]map[string]SignalMark
	// InvalidSignals 已判无效信号集合
	InvalidSignals() map[string]bool
	// SkillEvolutions 技能演化提案：skill_key → 提案 payload
	SkillEvolutions() map[string]map[string]any
	// ExperienceEvolution 经验演化提案（nil：尚未记录）
	ExperienceEvolution() map[string]any
	// TrajectorySummary 轨迹总结文本
	TrajectorySummary() string
}

// CompletionState 返回一次运行各待办组的收口状态（closure.py:17）；
// 所有组皆空时 all_done 为 true。
func CompletionState(runtime CompletionRuntime, signals []*DiagnosticSignal, skillEvolution, ttseAdvice bool) map[string]any {
	active := make(map[string]bool, len(signals))
	for _, signal := range signals {
		active[signal.SignalID] = true
	}
	invalid := runtime.InvalidSignals()
	marks := runtime.Marks()

	// reward 组：来源为 reward、未判无效且未写入台账的信号
	var rewardPending []string
	for _, signal := range signals {
		if signal.Source != SignalSourceReward {
			continue
		}
		if invalid[signal.SignalID] || len(runtime.RewardAttributions()[signal.SignalID]) > 0 {
			continue
		}
		rewardPending = append(rewardPending, signal.SignalID)
	}
	sort.Strings(rewardPending)

	// skill 组：仅在开关开启时存在义务
	var markedSkill []string
	if skillEvolution {
		for signalID, categories := range marks {
			if active[signalID] && !invalid[signalID] {
				if _, ok := categories[MarkCategorySkill]; ok {
					markedSkill = append(markedSkill, signalID)
				}
			}
		}
	}
	sort.Strings(markedSkill)
	var skillCausePending []string
	for _, signalID := range markedSkill {
		if len(runtime.SkillAttributions()[signalID]) == 0 {
			skillCausePending = append(skillCausePending, signalID)
		}
	}
	sort.Strings(skillCausePending)
	skillKeys := make(map[string]bool)
	for signalID, categories := range marks {
		mark, ok := categories[MarkCategorySkill]
		if !ok || !containsString(markedSkill, signalID) || mark.SkillKey == nil {
			continue
		}
		skillKeys[*mark.SkillKey] = true
	}
	var missingSkillGlobals []string
	for key := range skillKeys {
		if _, ok := runtime.SkillEvolutions()[key]; !ok {
			missingSkillGlobals = append(missingSkillGlobals, key)
		}
	}
	sort.Strings(missingSkillGlobals)

	// experience 组：仅在开关开启时存在义务
	var markedExperience []string
	if ttseAdvice {
		for signalID, categories := range marks {
			if active[signalID] && !invalid[signalID] {
				if _, ok := categories[MarkCategoryExperience]; ok {
					markedExperience = append(markedExperience, signalID)
				}
			}
		}
	}
	sort.Strings(markedExperience)
	var experienceCausePending []string
	for _, signalID := range markedExperience {
		if len(runtime.ExperienceAttributions()[signalID]) == 0 {
			experienceCausePending = append(experienceCausePending, signalID)
		}
	}
	sort.Strings(experienceCausePending)
	missingExperienceEvolution := len(markedExperience) > 0 && runtime.ExperienceEvolution() == nil

	missingTrajectorySummary := strings.TrimSpace(runtime.TrajectorySummary()) == ""

	allDone := len(rewardPending) == 0 &&
		len(skillCausePending) == 0 &&
		len(experienceCausePending) == 0 &&
		len(missingSkillGlobals) == 0 &&
		!missingExperienceEvolution &&
		!missingTrajectorySummary
	return map[string]any{
		"all_done":                            allDone,
		"pending_reward_signal_ids":           rewardPending,
		"pending_skill_cause_signal_ids":      skillCausePending,
		"pending_experience_cause_signal_ids": experienceCausePending,
		"missing_skill_globals":               missingSkillGlobals,
		"missing_experience_evolution":        missingExperienceEvolution,
		"missing_trajectory_summary":          missingTrajectorySummary,
	}
}

// containsString 判断有序切片是否包含目标串。
func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
