package attribution

import (
	"sort"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// NodeBackedRuntime 以节点池背书的 AttributionAgentRuntime（run.py:60），
// 供测试与宿主使用。写入进内存桶，调用方在运行后读取；需要持久化的宿主
// 可传自己的运行时实现替代。
type NodeBackedRuntime struct {
	// nodes 按主体分组的节点池（含 whole/user_requests 语义时由构造方传入）
	nodes map[string][]*TrajectoryNode
	// userRequests 用户原话节点（SlicedNodes.user_requests 的等价注入）
	userRequests []*TrajectoryNode
	// language 渲染语言
	language string
	// nodeIndex node_id → 节点
	nodeIndex map[string]*TrajectoryNode

	// rewardAttributions reward 台账：signal_id → 条目
	rewardAttributions map[string][]map[string]any
	// skillAttributions skill 台账
	skillAttributions map[string][]map[string]any
	// experienceAttributions experience 台账
	experienceAttributions map[string][]map[string]any
	// marks 信号主题标记
	marks map[string]map[string]SignalMark
	// invalidSignals 已判无效信号
	invalidSignals map[string]bool
	// artifactImprovement 产物改进建议（可空）
	artifactImprovement *string
	// artifactImprovementRequired 是否必须提交产物改进建议
	artifactImprovementRequired bool
	// skillEvolutions 技能演进提案
	skillEvolutions map[string]map[string]any
	// experienceEvolution 经验演化判定（nil：未记录）
	experienceEvolution map[string]any
	// trajectorySummary 轨迹总结（nil：未记录）
	trajectorySummary *string
	// skillInventory 技能使用清单
	skillInventory []*SkillUsage
	// skillEvolutionEnabled 技能演化开关
	skillEvolutionEnabled bool
	// ttseAdvice 经验建议开关
	ttseAdvice bool
}

// NewNodeBackedRuntime 构造（run.py:76）。
func NewNodeBackedRuntime(nodesBySubagent map[string][]*TrajectoryNode, language string) *NodeBackedRuntime {
	index := make(map[string]*TrajectoryNode)
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			index[node.NodeID] = node
		}
	}
	return &NodeBackedRuntime{
		nodes:                       nodesBySubagent,
		language:                    language,
		nodeIndex:                   index,
		rewardAttributions:          map[string][]map[string]any{},
		skillAttributions:           map[string][]map[string]any{},
		experienceAttributions:      map[string][]map[string]any{},
		marks:                       map[string]map[string]SignalMark{},
		invalidSignals:              map[string]bool{},
		artifactImprovementRequired: true,
		skillEvolutions:             map[string]map[string]any{},
		skillEvolutionEnabled:       true,
		ttseAdvice:                  true,
	}
}

// SetUserRequests 注入用户原话节点（SlicedNodes.user_requests 等价）。
func (r *NodeBackedRuntime) SetUserRequests(requests []*TrajectoryNode) {
	r.userRequests = requests
}

// SetSkillInventory 注入技能使用清单（run.py:629 setattr 等价）。
func (r *NodeBackedRuntime) SetSkillInventory(usages []*SkillUsage) {
	r.skillInventory = usages
}

// SetArtifactImprovementRequired 设置产物改进建议义务位。
func (r *NodeBackedRuntime) SetArtifactImprovementRequired(required bool) {
	r.artifactImprovementRequired = required
}

// ──────────────────────────── 只读面 ────────────────────────────

// Subjects 参与 subagent 身份列表（run.py:97）。
func (r *NodeBackedRuntime) Subjects() []*SubjectRef {
	subagents := sortedKeys(r.nodes)
	result := make([]*SubjectRef, 0, len(subagents))
	for _, subagent := range subagents {
		nodes := r.nodes[subagent]
		if len(nodes) == 0 {
			continue
		}
		result = append(result, &SubjectRef{ID: subagent, DisplayName: nodes[0].DisplayName, Kind: nodes[0].Kind})
	}
	return result
}

// SearchKeyword 全池关键词检索（run.py:107）。
func (r *NodeBackedRuntime) SearchKeyword(keyword string) map[string]any {
	return SearchKeyword(r.nodes, keyword)
}

// RenderTrajectory 按 subagent 渲染（run.py:110）：未找到返回 error。
func (r *NodeBackedRuntime) RenderTrajectory(subagent string) map[string]any {
	nodes, ok := r.nodes[subagent]
	if !ok {
		return map[string]any{"error": "subagent not found: " + subagent}
	}
	return RenderTrajectoryView(nodes, r.language)
}

// RenderPartialTrajectory 片段渲染（run.py:115）：subagent 取自 from_id，
// 未找到返回 error。
func (r *NodeBackedRuntime) RenderPartialTrajectory(fromID, toID string) map[string]any {
	subagent := strings.Split(fromID, ":")[0]
	if index := strings.LastIndex(fromID, ":"); index >= 0 {
		subagent = fromID[:index]
	}
	nodes, ok := r.nodes[subagent]
	if !ok {
		return map[string]any{"error": "subagent not found: " + subagent}
	}
	return RenderPartialView(nodes, fromID, toID, r.language)
}

// RenderNodeDetail 单节点详情（run.py:121）：未找到返回 error。
func (r *NodeBackedRuntime) RenderNodeDetail(nodeID string) map[string]any {
	node, ok := r.nodeIndex[nodeID]
	if !ok {
		return map[string]any{"error": "node not found: " + nodeID}
	}
	return RenderNodeDetail(node)
}

// RenderNodeField 字段窗口（run.py:126）：未找到返回 error。
func (r *NodeBackedRuntime) RenderNodeField(nodeID, fieldName string, start, limit int) map[string]any {
	node, ok := r.nodeIndex[nodeID]
	if !ok {
		return map[string]any{"error": "node not found: " + nodeID}
	}
	return RenderNodeField(node, fieldName, start, limit)
}

// ──────────────────────────── 收口只读面（CompletionRuntime） ────────────────────────────

// RewardAttributions reward 台账读面。
func (r *NodeBackedRuntime) RewardAttributions() map[string][]map[string]any {
	return r.rewardAttributions
}

// SkillAttributions skill 台账读面。
func (r *NodeBackedRuntime) SkillAttributions() map[string][]map[string]any {
	return r.skillAttributions
}

// ExperienceAttributions experience 台账读面。
func (r *NodeBackedRuntime) ExperienceAttributions() map[string][]map[string]any {
	return r.experienceAttributions
}

// Marks 标记读面。
func (r *NodeBackedRuntime) Marks() map[string]map[string]SignalMark { return r.marks }

// InvalidSignals 无效信号读面。
func (r *NodeBackedRuntime) InvalidSignals() map[string]bool { return r.invalidSignals }

// SkillEvolutions 技能提案读面。
func (r *NodeBackedRuntime) SkillEvolutions() map[string]map[string]any { return r.skillEvolutions }

// ExperienceEvolution 经验判定读面。
func (r *NodeBackedRuntime) ExperienceEvolution() map[string]any { return r.experienceEvolution }

// TrajectorySummary 总结读面。
func (r *NodeBackedRuntime) TrajectorySummary() string {
	if r.trajectorySummary == nil {
		return ""
	}
	return *r.trajectorySummary
}

// ──────────────────────────── 写面 ────────────────────────────

// MarkSignalTopic 打主题标记（run.py:137）：已标同类返回 updated。
func (r *NodeBackedRuntime) MarkSignalTopic(signalID, category string, skillKey *string, relation *string) string {
	marks, ok := r.marks[signalID]
	if !ok {
		marks = map[string]SignalMark{}
		r.marks[signalID] = marks
	}
	status := "recorded"
	if _, exists := marks[category]; exists {
		status = "updated"
	}
	marks[category] = SignalMark{Category: category, SkillKey: skillKey, Relation: relation, Source: "agent"}
	return status
}

// MarkSignalInvalid 标记无效（run.py:166）。
func (r *NodeBackedRuntime) MarkSignalInvalid(signalID string) string {
	r.invalidSignals[signalID] = true
	return "marked"
}

// recordBucket 台账写入（run.py:188）：补 attr_id，整桶覆盖。
func recordBucket(bucket map[string][]map[string]any, signalID string, entries []map[string]any) string {
	status := "recorded"
	if _, exists := bucket[signalID]; exists {
		status = "updated"
	}
	stored := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		copyEntry := make(map[string]any, len(entry)+1)
		for key, value := range entry {
			copyEntry[key] = value
		}
		if stringOf(copyEntry["attr_id"]) == "" {
			copyEntry["attr_id"] = NewAttrID()
		}
		stored = append(stored, copyEntry)
	}
	bucket[signalID] = stored
	return status
}

// RecordRewardFailure reward 失败归因（run.py:191）。
func (r *NodeBackedRuntime) RecordRewardFailure(signalID string, entries []map[string]any) string {
	return recordBucket(r.rewardAttributions, signalID, entries)
}

// RecordSkillCause 技能成因（run.py:194）。
func (r *NodeBackedRuntime) RecordSkillCause(signalID string, entries []map[string]any) string {
	return recordBucket(r.skillAttributions, signalID, entries)
}

// RecordExperienceCause 经验成因（run.py:197）。
func (r *NodeBackedRuntime) RecordExperienceCause(signalID string, entries []map[string]any) string {
	return recordBucket(r.experienceAttributions, signalID, entries)
}

// RecordArtifactImprovement 产物改进建议（run.py:170）。
func (r *NodeBackedRuntime) RecordArtifactImprovement(md string) string {
	status := "recorded"
	if r.artifactImprovement != nil {
		status = "updated"
	}
	r.artifactImprovement = &md
	return status
}

// RecordSkillEvolution 技能演进提案（run.py:175）。
func (r *NodeBackedRuntime) RecordSkillEvolution(key, md string, confidence float64) string {
	status := "recorded"
	if _, exists := r.skillEvolutions[key]; exists {
		status = "updated"
	}
	r.skillEvolutions[key] = map[string]any{"md_string": md, "confidence": confidence}
	return status
}

// RecordExperienceEvolution 经验演化判定（run.py:180）。
func (r *NodeBackedRuntime) RecordExperienceEvolution(outcome string, suggestions []string) string {
	status := "recorded"
	if r.experienceEvolution != nil {
		status = "updated"
	}
	r.experienceEvolution = map[string]any{"outcome": outcome, "suggestions": append([]string(nil), suggestions...)}
	return status
}

// RecordTrajectorySummary 轨迹总结（run.py:185）。
func (r *NodeBackedRuntime) RecordTrajectorySummary(summary string) string {
	status := "recorded"
	if r.trajectorySummary != nil {
		status = "updated"
	}
	r.trajectorySummary = &summary
	return status
}

// OnProgress 进度回调：内存运行时为空实现（run.py:190）。
func (r *NodeBackedRuntime) OnProgress() {}

// SkillKeys 使用过的技能键集合（run.py:144）。
func (r *NodeBackedRuntime) SkillKeys() map[string]bool {
	result := make(map[string]bool, len(r.skillInventory))
	for _, usage := range r.skillInventory {
		result[usage.SkillKey] = true
	}
	return result
}

// OnProgressNoop 空进度回调占位（保持 sort 引用）。
var _ = sort.Strings

// SkillEvolutionEnabled 开关读面（tools.py getattr 等价）。
func (r *NodeBackedRuntime) SkillEvolutionEnabled() bool { return r.skillEvolutionEnabled }

// TtseAdviceEnabled 开关读面。
func (r *NodeBackedRuntime) TtseAdviceEnabled() bool { return r.ttseAdvice }

// ArtifactImprovementRequired 义务位读面（tools.py:644）。
func (r *NodeBackedRuntime) ArtifactImprovementRequired() bool { return r.artifactImprovementRequired }
