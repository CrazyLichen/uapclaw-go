package attribution

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/reward"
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

// SkillUsages 技能使用清单读面。
func (r *NodeBackedRuntime) SkillUsages() []*SkillUsage { return r.skillInventory }

// ArtifactImprovement 产物建议读面（nil：未记录）。
func (r *NodeBackedRuntime) ArtifactImprovement() *string { return r.artifactImprovement }

// OnProgressNoop 空进度回调占位（保持 sort 引用）。
var _ = sort.Strings

// SkillEvolutionEnabled 开关读面（tools.py getattr 等价）。
func (r *NodeBackedRuntime) SkillEvolutionEnabled() bool { return r.skillEvolutionEnabled }

// TtseAdviceEnabled 开关读面。
func (r *NodeBackedRuntime) TtseAdviceEnabled() bool { return r.ttseAdvice }

// ArtifactImprovementRequired 义务位读面（tools.py:644）。
func (r *NodeBackedRuntime) ArtifactImprovementRequired() bool { return r.artifactImprovementRequired }

// ──────────────────────────── 编排面（run.py:203-932） ────────────────────────────

// AttributionAgentRunner 归因/摘要 agent 的运行面（run.py:932 run_agent
// 消费的 agent.stream/invoke + rail 状态的 Go 等价窄接口；模型与 rail 的
// harness 装配随引擎批接线，偏差 D-22.10-9）。
type AttributionAgentRunner interface {
	// RunRound 驱动一轮 agent 调用（run_agent 语义：流式驱动、步限到达不算失败）。
	RunRound(ctx context.Context, prompt string) error
	// Spent 本轮已消耗 token（rail.spent）
	Spent() int
	// Exceeded 预算是否超限（rail.exceeded）
	Exceeded() bool
}

// summaryFallbacks 轨迹总结的确定性兜底文案（run.py:479）。
var summaryFallbacks = map[string]map[string]string{
	"zh": {
		"perfect":    "本次轨迹所有判定维度均达标，无需失败归因。",
		"incomplete": "归因未在预算内完成，未产出完整轨迹摘要。",
	},
	"en": {
		"perfect":    "Every judged dimension of this trajectory is fine; no failure attribution is needed.",
		"incomplete": "Attribution did not finish within budget; no complete trajectory summary was produced.",
	},
}

// languageKey 语言键归一（run.py:490）。
func languageKey(language string) string {
	if strings.ToLower(strings.TrimSpace(language)) == "en" {
		return "en"
	}
	return "zh"
}

// trajectorySummaryOf agent 总结或确定性兜底（run.py:494）。
func trajectorySummaryOf(runtime AttributionAgentRuntime, language string, perfect bool) string {
	summary := strings.TrimSpace(runtime.TrajectorySummary())
	if summary != "" {
		return summary
	}
	key := "incomplete"
	if perfect {
		key = "perfect"
	}
	return summaryFallbacks[languageKey(language)][key]
}

// countsOf 各台账写入计数（run.py:513）。
func countsOf(runtime AttributionAgentRuntime) map[string]any {
	reward := runtime.RewardAttributions()
	skill := runtime.SkillAttributions()
	experience := runtime.ExperienceAttributions()
	artifact := 0
	if rewardArtifactImprovement(runtime) {
		artifact = 1
	}
	experienceCount := 0
	if runtime.ExperienceEvolution() != nil {
		experienceCount = 1
	}
	unique := map[string]bool{}
	for id := range reward {
		unique[id] = true
	}
	for id := range skill {
		unique[id] = true
	}
	for id := range experience {
		unique[id] = true
	}
	return map[string]any{
		"attributed":       len(unique),
		"reward":           len(reward),
		"skill_cause":      len(skill),
		"experience_cause": len(experience),
		"marked":           len(runtime.Marks()),
		"invalid":          len(runtime.InvalidSignals()),
		"artifact":         artifact,
		"skill_evolution":  len(runtime.SkillEvolutions()),
		"experience":       experienceCount,
	}
}

// rewardArtifactImprovement 产物建议是否已记录（run.py:528 getattr 等价）。
func rewardArtifactImprovement(runtime AttributionAgentRuntime) bool {
	return runtime.ArtifactImprovementRequired() && runtime.TrajectorySummary() != ""
}

// pendingOf 未收口信号并集（run.py:534）。
func pendingOf(runtime AttributionAgentRuntime, signals []*DiagnosticSignal, skillEvolution, ttseAdvice bool) []string {
	state := CompletionState(runtime, signals, skillEvolution, ttseAdvice)
	set := map[string]bool{}
	for _, key := range []string{"pending_reward_signal_ids", "pending_skill_cause_signal_ids", "pending_experience_cause_signal_ids"} {
		if list, ok := state[key].([]string); ok {
			for _, id := range list {
				set[id] = true
			}
		}
	}
	result := make([]string, 0, len(set))
	for id := range set {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

// BuildRewardUserPrompt 组装 Reward 阶段用户提示（run.py:226）；
// user_request（用户原话）领起。
func BuildRewardUserPrompt(taskDescription string, messageArtifacts [][2]string, fileArtifacts []string, signals []*DiagnosticSignal, userAttribution, language, userRequest string) string {
	if languageKey(language) == "en" {
		messageBlock := "（无）"
		if len(messageArtifacts) > 0 {
			rows := make([]string, 0, len(messageArtifacts))
			for _, artifact := range messageArtifacts {
				rows = append(rows, "- "+artifact[0]+": "+artifact[1])
			}
			messageBlock = strings.Join(rows, "\n")
		}
		_ = messageBlock
		// 英文分支（run.py:236）
		enMessage := "(none)"
		if len(messageArtifacts) > 0 {
			rows := make([]string, 0, len(messageArtifacts))
			for _, artifact := range messageArtifacts {
				rows = append(rows, "- "+artifact[0]+": "+artifact[1])
			}
			enMessage = strings.Join(rows, "\n")
		}
		enFiles := "(none)"
		if len(fileArtifacts) > 0 {
			enFiles = strings.Join(prefixAll(fileArtifacts, "- "), "\n")
		}
		enSignals := "（无）"
		if len(signals) > 0 {
			rows := make([]string, 0, len(signals))
			for _, signal := range signals {
				rows = append(rows, sortedJSON(signal.ToDict()))
			}
			enSignals = strings.Join(rows, "\n")
		}
		requestBlock := ""
		if userRequest != "" {
			requestBlock = "## The User's Own Request (verbatim; the task is judged against it)\n" + userRequest + "\n\n"
		}
		return requestBlock + "## Task Description\n" + taskDescription + "\n\n" +
			"## Task Message Artifacts ((node_id, text) pairs)\n" + enMessage + "\n\n" +
			"## Task File Artifacts (absolute paths in the workspace)\n" + enFiles + "\n\n" +
			"## Process Diagnostic Signals (one JSON per line, verbatim, not translated)\n" + enSignals + "\n\n" +
			"## User Supplementary Notes\n" + firstNonEmpty(userAttribution, "(none)") + "\n\n" +
			"Inspect the artifacts above and complete the evaluation, then call submit_reward to submit the result."
	}
	zhMessage := "（无）"
	if len(messageArtifacts) > 0 {
		rows := make([]string, 0, len(messageArtifacts))
		for _, artifact := range messageArtifacts {
			rows = append(rows, "- "+artifact[0]+": "+artifact[1])
		}
		zhMessage = strings.Join(rows, "\n")
	}
	zhFiles := "（无）"
	if len(fileArtifacts) > 0 {
		zhFiles = strings.Join(prefixAll(fileArtifacts, "- "), "\n")
	}
	zhSignals := "（无）"
	if len(signals) > 0 {
		rows := make([]string, 0, len(signals))
		for _, signal := range signals {
			rows = append(rows, sortedJSON(signal.ToDict()))
		}
		zhSignals = strings.Join(rows, "\n")
	}
	requestBlock := ""
	if userRequest != "" {
		requestBlock = "## 用户本人的请求（原文，按它评价）\n" + userRequest + "\n\n"
	}
	return requestBlock + "## 任务描述\n" + taskDescription + "\n\n" +
		"## 任务消息产物（(node_id, 文本) 对）\n" + zhMessage + "\n\n" +
		"## 任务文件产物（workspace 内绝对路径）\n" + zhFiles + "\n\n" +
		"## 过程诊断信号（每行一条 JSON，原文未翻译）\n" + zhSignals + "\n\n" +
		"## 用户补充信息\n" + firstNonEmpty(userAttribution, "（无）") + "\n\n" +
		"请检查上述产物并完成评价，完成后调用 submit_reward 提交结果。"
}

// prefixAll 全部加前缀。
func prefixAll(values []string, prefix string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, prefix+value)
	}
	return result
}

// RuleJevResult 组装 Reward 跳过态（run.py:279）：用户备注未被 Reward 消费时
// 降级为 uncertain/user 信号追加在规则/JEV 信号之后；空白备注不加。
func RuleJevResult(signals []*DiagnosticSignal, runMeta map[string]any, userAttribution string) *DiagnosisResult {
	note := strings.TrimSpace(userAttribution)
	if note != "" {
		runMeta["user_note_signal"] = true
		signals = append(append([]*DiagnosticSignal(nil), signals...),
			DiagnosticSignalCreate(note, SignalSourceUser, strPtrOrNil(TierUncertain), nil, nil, nil, nil, nil,
				map[string]any{"kind": "user_note"}, nil))
	}
	return &DiagnosisResult{Signals: signals, SignalMode: SignalModeRuleJev, RunMeta: runMeta}
}

// KeepUserFeedback 剔除任务解析判非反馈的用户消息（run.py:432）。
// 返回保留信号与剔除数。
func KeepUserFeedback(signals []*DiagnosticSignal, feedback []string) ([]*DiagnosticSignal, int) {
	// 反馈文本按信号截断口径归一后建集合（run.py:432-440）。
	texts := make(map[string]bool, len(feedback))
	for _, text := range feedback {
		texts[truncate(text, signalTextLimit)] = true
	}
	kept := make([]*DiagnosticSignal, 0, len(signals))
	for _, signal := range signals {
		if signal.Source != SignalSourceKeywordUser || texts[signal.Text] {
			kept = append(kept, signal)
		}
	}
	return kept, len(signals) - len(kept)
}

// RewardDiagnosis Reward 维度信号 + 未被吸收的过程信号（run.py:442）。
// tiers（每维度一个）在 Reward 自行判定时替换分数段档位。
func RewardDiagnosis(reward *RewardResult, signals []*DiagnosticSignal, runMeta map[string]any, tiers []string) *DiagnosisResult {
	rewardSignals := RewardToSignals(reward, signals)
	if tiers != nil {
		for index, signal := range rewardSignals {
			if index < len(tiers) {
				signal.Tier = tiers[index]
			}
		}
	}
	if len(rewardSignals) == 0 {
		return &DiagnosisResult{Signals: signals, SignalMode: SignalModeRuleJev, RunMeta: runMeta}
	}
	taken := map[string]bool{}
	for _, dimension := range reward.Dimensions {
		for _, signalID := range dimension.RelatedSignalIDs {
			taken[signalID] = true
		}
	}
	kept := make([]*DiagnosticSignal, 0)
	for _, signal := range signals {
		if !taken[signal.SignalID] && signal.Tier != TierPerfect {
			kept = append(kept, signal)
		}
	}
	runMeta["process_signals_kept"] = len(kept)
	return &DiagnosisResult{
		RewardOverall: reward.Overall,
		Signals:       append(rewardSignals, kept...),
		SignalMode:    SignalModeReward,
		RunMeta:       runMeta,
		RewardPayload: reward.ToPayload(),
	}
}

// RunDiagnosis 阶段二：关键词信号，有交付物时接 Reward（run.py:312）。
// Reward 成功把信号切到 reward 维度；跳过/失败回落 rule/JEV（rule_jev）。
// 每次回落时非空用户备注降级为 uncertain/user 信号。
// RewardAgentRunner Reward deep agent 的运行面（ATTRIBUTION_REWARD=agent 路径）。
type RewardAgentRunner interface {
	// RunTask 以评审任务驱动 reward deep agent 至提交/收口。
	RunTask(ctx context.Context, task string) error
}

// RewardModelBuilder 诊断模型的编译读面（reward deep agent 需要真模型客户端；
// attribution 不 import swarm/diagnosis，经此窄接口倒置）。
type RewardModelBuilder interface {
	// Build 编译为模型客户端对象（调用方持有生命周期）。
	Build() (*llm.Model, error)
}

// RewardAgentRunnerFactory reward deep agent 装配缝（harness 装配随引擎批
// 在 swarm/diagnosis 侧完成，偏差 D-22.10a-3 同款）。
type RewardAgentRunnerFactory func(language string, model RewardModelBuilder, sink RewardSink, gate *SubmitGate) (RewardAgentRunner, error)

// runRewardAgentDeepPath Reward deep agent 路径（run.py reward agent 分支）：
// sink 收提交载荷，失败/未提交回落 rule_jev（与引擎失败同语义）。
func runRewardAgentDeepPath(signals []*DiagnosticSignal, runMeta map[string]any, userAttribution string,
	taskParse *TaskParseResult, language string, rewardModel RewardModelBuilder, factory RewardAgentRunnerFactory) (*DiagnosisResult, error) {
	if factory == nil || rewardModel == nil {
		runMeta["reward"] = map[string]any{"skipped": "no agent runner injected"}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	sink := &memoryRewardSink{}
	gate := NewSubmitGate()
	runner, err := factory(language, rewardModel, sink, gate)
	if err != nil {
		runMeta["reward"] = map[string]any{"engine": "agent", "failed": "RewardError", "error": truncate(err.Error(), 200)}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	if runErr := runner.RunTask(context.Background(), ReviewTask(taskParse, userAttribution, language)); runErr != nil {
		runMeta["reward"] = map[string]any{"engine": "agent", "failed": "RewardError", "error": truncate(runErr.Error(), 200)}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	if sink.Payload() == nil {
		runMeta["reward"] = map[string]any{"engine": "agent", "failed": "not submitted"}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	runMeta["reward"] = map[string]any{"engine": "agent"}
	payload := sink.Payload()
	reward, err := RewardResultFromPayload(payload)
	if err != nil {
		runMeta["reward"] = map[string]any{"engine": "agent", "failed": "RewardSchemaError", "error": truncate(err.Error(), 200)}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	var tiers []string
	if dimensions, ok := payload["dimensions"].([]map[string]any); ok {
		for _, dimension := range dimensions {
			tiers = append(tiers, stringOf(dimension["tier"]))
		}
	}
	return RewardDiagnosis(reward, signals, runMeta, tiers), nil
}

// logComponentRun 归因编排日志组件常量。
const logComponentRun = logger.ComponentAgentServer

// dumpRunMetaDebug 调试钩子：UAPCLAW_REWARD_DEBUG=1 时把 run_meta 落盘
// （22.10a 真链排障用；生产关闭）。
func dumpRunMetaDebug(runMeta map[string]any) {
	if os.Getenv("UAPCLAW_REWARD_DEBUG") == "" {
		return
	}
	_ = os.WriteFile("/tmp/reward_run_meta_debug.json", []byte(fmt.Sprintf("%v", runMeta)), 0o644)
}

// RunDiagnosis 执行归因诊断的完整流程（关键词信号 → Reward 判定 → 结果汇总）。
func RunDiagnosis(
	runID string,
	language string,
	nodesBySubagent map[string][]*TrajectoryNode,
	userRequests []*TrajectoryNode,
	userAttribution string,
	taskParse *TaskParseResult,
	workspace *string,
	keywordMode string,
	jevClient *JevClient,
	jevThreshold float64,
	jevConcurrency int,
	rewardEngine RewardEngine,
	rewardModel RewardModelRoute,
	rewardAgentFactory RewardAgentRunnerFactory,
) (*DiagnosisResult, error) {
	dumpRunMetaDebug(map[string]any{"_enter": "RunDiagnosis", "has_artifacts": taskParse != nil && (len(taskParse.MessageArtifacts) > 0 || len(taskParse.FileArtifacts) > 0)})
	keywordStarted := time.Now().UnixNano()
	signals, keywordMeta := RunKeywordDiagnosis(nodesBySubagent, userRequests, keywordMode, jevClient, jevThreshold, jevConcurrency)
	EmitSingleLLMEvent(nil, "keyword_diag", "", []int{0}, keywordStarted, time.Now().UnixNano(), nil, nil, nil, 0, nil)
	runMeta := map[string]any{"keyword": keywordMeta}
	if taskParse.UserFeedback != nil && keywordMeta["mode"] == KeywordModeRule {
		kept, dropped := KeepUserFeedback(signals, taskParse.UserFeedback)
		signals = kept
		runMeta["user_messages_not_feedback"] = dropped
	}
	hasArtifacts := len(taskParse.MessageArtifacts) > 0 || len(taskParse.FileArtifacts) > 0
	logger.Info(logComponentRun).
		Int("message_artifacts", len(taskParse.MessageArtifacts)).
		Int("file_artifacts", len(taskParse.FileArtifacts)).
		Bool("has_artifacts", hasArtifacts).
		Msg("[attribution] task parse artifact counts")
	if !hasArtifacts {
		logger.Warn(logComponentRun).Msg("[attribution] reward skipped: no artifacts")
		runMeta["reward"] = map[string]any{"skipped": "no artifacts"}
		dumpRunMetaDebug(runMeta)
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	if rewardEngine == nil {
		runMeta["reward"] = map[string]any{"skipped": "no model injected"}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	if !RewardEnabled() {
		// ATTRIBUTION_REWARD=agent → Reward deep agent 路径（reward_agent.py；
		// 22.10a 接线，run.go:620 挂账回收）。
		dumpRunMetaDebug(runMeta)
		return runRewardAgentDeepPath(signals, runMeta, userAttribution, taskParse, language, rewardModel, rewardAgentFactory)
	}
	payload, rewardMeta, err := RunReward(taskParse, nodesBySubagent, userAttribution, rewardEngine, rewardModel, language)
	dumpRunMetaDebug(runMeta)
	if err != nil {
		logger.Warn(logComponentRun).
			Err(err).
			Msg("[attribution] reward leg failed; falling back to rule_jev")
		runMeta["reward"] = map[string]any{"engine": "reward", "failed": "RewardError", "error": truncate(err.Error(), 200)}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	runMeta["reward"] = rewardMeta
	reward, err := RewardResultFromPayload(payload)
	if err != nil {
		logger.Warn(logComponentRun).
			Err(err).
			Msg("[attribution] reward payload schema invalid; falling back to rule_jev")
		runMeta["reward"] = map[string]any{"engine": "reward", "failed": "RewardSchemaError", "error": truncate(err.Error(), 200)}
		return RuleJevResult(signals, runMeta, userAttribution), nil
	}
	var tiers []string
	for _, dimensionAny := range listOfAny(payload["dimensions"]) {
		dimension, _ := dimensionAny.(map[string]any)
		tiers = append(tiers, stringOf(dimension["tier"]))
	}
	return RewardDiagnosis(reward, signals, runMeta, tiers), nil
}

// RunAttribution 阶段三：一次性 wake 归因（run.py:567）。
// perfect 档信号不进入本阶段（skipped 上报）；runner 由宿主以 harness 装配
// 注入（D-22.10-9）；总超时/token 预算由 runner 承载。
func RunAttribution(
	ctx context.Context,
	model *llm.Model,
	nodesBySubagent map[string][]*TrajectoryNode,
	signals []*DiagnosticSignal,
	taskDescription string,
	rewardOverall *RewardOverall,
	language string,
	swarmMode bool,
	skillEvolution bool,
	ttseAdvice bool,
	runtime AttributionAgentRuntime,
	modelName string,
	buildRunner func(prompt string, tools []*AttributionTool) (AttributionAgentRunner, error),
) *AttributionRunOutcome {
	var activeSignals []*DiagnosticSignal
	var skippedSignalIDs []string
	for _, signal := range signals {
		if signal.Tier == TierPerfect {
			skippedSignalIDs = append(skippedSignalIDs, signal.SignalID)
		} else {
			activeSignals = append(activeSignals, signal)
		}
	}
	outcome := func(completed bool, wakeAttempted bool) *AttributionRunOutcome {
		summary := trajectorySummaryOf(runtime, language, false)
		if completed {
			summary = trajectorySummaryOf(runtime, language, false)
		}
		return &AttributionRunOutcome{
			Status: OutcomeSuccess, Completed: completed,
			SkippedSignalIDs: skippedSignalIDs, WakeAttempted: wakeAttempted,
			Counts: countsOf(runtime), TokenUsage: map[string]any{"attribution": 0},
			TrajectorySummary: &summary,
		}
	}
	if len(activeSignals) == 0 {
		summary := trajectorySummaryOf(runtime, language, true)
		return &AttributionRunOutcome{
			Status: OutcomeSuccess, Completed: true, SkippedSignalIDs: skippedSignalIDs,
			Counts: countsOf(runtime), TokenUsage: map[string]any{"attribution": 0},
			TrajectorySummary: &summary,
		}
	}
	// 有交付物被评审过才须提交产物改进
	if runtime != nil {
		if typed, ok := runtime.(*NodeBackedRuntime); ok {
			reviewed := false
			for _, signal := range activeSignals {
				if signal.Source == SignalSourceReward {
					reviewed = true
					break
				}
			}
			typed.SetArtifactImprovementRequired(reviewed)
		}
	}
	if skillEvolution {
		if typed, ok := runtime.(*NodeBackedRuntime); ok {
			typed.SetSkillInventory(DetectSkillUsage(nodesBySubagent))
		}
	}
	premarks := map[string][]string{}
	if skillEvolution {
		premarks = RulePremarks(activeSignals, nodesBySubagent)
	}
	initialPrompt := BuildAttributionInitialPrompt(
		taskDescription, rewardOverall, activeSignals, runtime.Subjects(), language,
		rewardArtifactImprovement(runtime), skillEvolution, ttseAdvice,
		runtime.SkillUsages(), premarks,
	)
	runner, err := buildRunner(initialPrompt, FilterAttributionTools(BuildAttributionTools(runtime, activeSignals), skillEvolution, ttseAdvice))
	if err != nil {
		return attributionFailure(runtime, language, skippedSignalIDs, FailureKindError, err, false)
	}
	invoke := func(prompt string) error { return runner.RunRound(ctx, prompt) }
	if err := invoke(initialPrompt); err != nil {
		if runner.Exceeded() {
			return attributionCompletedFailed(runtime, language, skippedSignalIDs, runner)
		}
		return attributionFailure(runtime, language, skippedSignalIDs, FailureKindError, err, false)
	}
	check := CompletionState(runtime, activeSignals, skillEvolution, ttseAdvice)
	if check["all_done"] == true {
		result := outcome(true, false)
		result.TokenUsage = map[string]any{"attribution": runner.Spent()}
		result.TrajectorySummary = strPtrOrNil(trajectorySummaryOf(runtime, language, false))
		return result
	}
	wakeText := BuildWakeText(check, language)
	if err := invoke(wakeText); err != nil {
		if runner.Exceeded() {
			return attributionCompletedFailed(runtime, language, skippedSignalIDs, runner)
		}
		return attributionFailure(runtime, language, skippedSignalIDs, FailureKindError, err, false)
	}
	check = CompletionState(runtime, activeSignals, skillEvolution, ttseAdvice)
	completed := check["all_done"] == true
	result := outcome(completed, true)
	result.TokenUsage = map[string]any{"attribution": runner.Spent()}
	result.TrajectorySummary = strPtrOrNil(trajectorySummaryOf(runtime, language, false))
	if !completed {
		result.Status = OutcomeFailed
		result.FailureKind = strPtrOrNil(FailureKindIncomplete)
		result.PendingSignalIDs = pendingOf(runtime, activeSignals, skillEvolution, ttseAdvice)
	}
	return result
}

// attributionCompletedFailed 超预算失败（保部分结果，run.py:757 分支等价）。
func attributionCompletedFailed(runtime AttributionAgentRuntime, language string, skipped []string, runner AttributionAgentRunner) *AttributionRunOutcome {
	summary := trajectorySummaryOf(runtime, language, false)
	return &AttributionRunOutcome{
		Status: OutcomeFailed, FailureKind: strPtrOrNil(FailureKindTokensExceeded),
		Completed: false, Counts: countsOf(runtime),
		TokenUsage:        map[string]any{"attribution": runner.Spent()},
		TrajectorySummary: &summary,
	}
}

// attributionFailure 错误失败（run.py:793 分支等价）。
func attributionFailure(runtime AttributionAgentRuntime, language string, skipped []string, kind string, err error, wakeAttempted bool) *AttributionRunOutcome {
	logger.Error(logComponent).
		Str("model", "-").
		Msg("attribution run failed with an exception")
	detail := truncate(err.Error(), 300)
	summary := trajectorySummaryOf(runtime, language, false)
	return &AttributionRunOutcome{
		Status: OutcomeFailed, FailureKind: strPtrOrNil(kind), ErrorDetail: &detail,
		Completed: false, SkippedSignalIDs: skipped, WakeAttempted: wakeAttempted,
		Counts: countsOf(runtime), TokenUsage: map[string]any{"attribution": 0},
		TrajectorySummary: &summary,
	}
}

// RunTrajectorySummary 摘要专用运行（run.py:803）：普通归因无法运行时
// （任务解析失败/无信号/仅 perfect 信号）仍以读面工具产出叙事总结。
func RunTrajectorySummary(
	ctx context.Context,
	nodesBySubagent map[string][]*TrajectoryNode,
	language string,
	runtime AttributionAgentRuntime,
	modelName string,
	taskHint string,
	buildRunner func(prompt string) (AttributionAgentRunner, error),
) *AttributionRunOutcome {
	activeRuntime := runtime
	if activeRuntime == nil {
		activeRuntime = NewNodeBackedRuntime(nodesBySubagent, language)
	}
	if typed, ok := activeRuntime.(*NodeBackedRuntime); ok {
		typed.skillEvolutionEnabled = false
		typed.ttseAdvice = false
		typed.SetArtifactImprovementRequired(false)
	}
	runner, err := buildRunner(BuildTrajectorySummaryInitialPrompt(taskHint, activeRuntime.Subjects(), language))
	if err != nil {
		return summaryFailure(activeRuntime, language, err, false)
	}
	wakeText := "上一轮未提交摘要。请继续阅读轨迹，并调用 submit_trajectory_summary 提交一段不超过 300 字、不包含具体节点 id 的摘要。"
	if languageKey(language) == "en" {
		wakeText = "The previous round did not submit a summary. Continue reading the trajectory and call submit_trajectory_summary with a paragraph of at most 300 characters and no concrete node ids."
	}
	summaryOf := func() *string {
		if value := strings.TrimSpace(activeRuntime.TrajectorySummary()); value != "" {
			return &value
		}
		return nil
	}
	outcomeOf := func(rounds int) *AttributionRunOutcome {
		value := summaryOf()
		status, failure, completed := OutcomeFailed, strPtrOrNil(FailureKindIncomplete), false
		if runner.Exceeded() {
			failure = strPtrOrNil(FailureKindTokensExceeded)
		} else if value != nil {
			status, failure, completed = OutcomeSuccess, nil, true
		}
		return &AttributionRunOutcome{
			Status: status, FailureKind: failure, Completed: completed,
			WakeAttempted: rounds > 1, Counts: map[string]any{},
			TokenUsage:        map[string]any{"attribution": runner.Spent()},
			TrajectorySummary: value,
		}
	}
	rounds := 0
	rounds++
	if err := runner.RunRound(ctx, BuildTrajectorySummaryInitialPrompt(taskHint, activeRuntime.Subjects(), language)); err != nil {
		return summaryFailure(activeRuntime, language, err, rounds > 1)
	}
	if summaryOf() == nil && !runner.Exceeded() {
		rounds++
		if err := runner.RunRound(ctx, wakeText); err != nil {
			return summaryFailure(activeRuntime, language, err, rounds > 1)
		}
	}
	return outcomeOf(rounds)
}

// summaryFailure 摘要失败（run.py:919 分支等价）。
func summaryFailure(runtime AttributionAgentRuntime, language string, err error, wakeAttempted bool) *AttributionRunOutcome {
	logger.Error(logComponent).Msg("summary run failed")
	detail := truncate(err.Error(), 300)
	var value *string
	if value = summaryOrNil(runtime); value == nil {
		value = strPtrOrNil(trajectorySummaryOf(runtime, language, false))
	}
	return &AttributionRunOutcome{
		Status: OutcomeFailed, FailureKind: strPtrOrNil(FailureKindError), ErrorDetail: &detail,
		Completed: false, WakeAttempted: wakeAttempted, Counts: map[string]any{},
		TokenUsage: map[string]any{"attribution": 0}, TrajectorySummary: value,
	}
}

// summaryOrNil 总结或 nil。
func summaryOrNil(runtime AttributionAgentRuntime) *string {
	if value := strings.TrimSpace(runtime.TrajectorySummary()); value != "" {
		return &value
	}
	return nil
}

// ──────────────────────────── Reward 引擎缝（reward_adapter.py:434 RunReward；
// Go 侧落位归属偏差 D-22.10-11：rewardstage 不 import attribution 的包环约束，
// RunReward 编排归本包） ────────────────────────────

// RewardEngine Reward 引擎窄接口（reward_adapter.py:434 run_reward 消费面）：
// task 为评审依据文本，artifacts 为现存交付物路径，config 为 Reward 配置载荷。
// 真身 = agent_evolving/reward 包 PipelineRun（22.10a 落地，D-22.10-10 销账）。
// NewRewardEngine Reward 引擎真身（reward.Reward，D-22.10-10 回收）。
// evidenceRunnerFactory 由装配层注入：按取证模型路由构造取证 DeepAgent runner
// （D-22.10a-3；attribution 不 import swarm，经此缝倒置依赖）。
func NewRewardEngine(evidenceRunnerFactory func(evidenceRoute any) reward.EvidenceRunner) RewardEngine {
	return &rewardEngineBody{evidenceRunnerFactory: evidenceRunnerFactory}
}

// rewardEngineBody 引擎真身体（PipelineRun 转调）。
type rewardEngineBody struct {
	evidenceRunnerFactory func(evidenceRoute any) reward.EvidenceRunner
}

// Run 执行一次 Reward 评分。
func (e *rewardEngineBody) Run(task string, artifacts []string, config map[string]any, options map[string]any) (map[string]any, error) {
	evidenceRoute := config["producer"]
	if route, ok := config["evidence_model"]; ok && route != nil {
		evidenceRoute = route
	}
	return reward.Reward(context.Background(), task, artifacts, config,
		RewardOptionsFromMap(options), e.evidenceRunnerFactory(evidenceRoute))
}

// RewardOptionsFromMap options map → reward.RewardOptions（run.go:896 调用面
// 的两键载荷；字段名与 Python RewardOptions 对齐）。
func RewardOptionsFromMap(options map[string]any) *reward.RewardOptions {
	out := &reward.RewardOptions{}
	if options == nil {
		return out
	}
	if v, ok := options["txt_response"].(string); ok {
		out.TxtResponse = v
	}
	if v, ok := options["user_note"].(string); ok {
		out.UserNote = v
	}
	if v, ok := options["process_signal"].(string); ok {
		out.ProcessSignal = v
	}
	if v, ok := options["rubric_path"].(string); ok {
		out.RubricPath = v
	}
	if v, ok := options["criteria"].([]map[string]any); ok {
		out.Criteria = v
	}
	if v, ok := options["previous_result"].(map[string]any); ok {
		out.PreviousResult = v
	}
	return out
}

// RewardEngine 奖励评分引擎接口：对任务交付物执行一次评分并返回引擎原始结果。
type RewardEngine interface {
	// Run 执行一次 Reward 评分，返回引擎原生结果（ToRewardPayload 消费）。
	Run(task string, artifacts []string, config map[string]any, options map[string]any) (map[string]any, error)
}

// RunReward 用 Reward 给阶段一交付物评分（reward_adapter.py:434）。
func RunReward(
	taskParse *TaskParseResult,
	nodesBySubagent map[string][]*TrajectoryNode,
	userAttribution string,
	engine RewardEngine,
	rewardModel RewardModelRoute,
	language string,
) (map[string]any, map[string]any, error) {
	task := ReviewTask(taskParse, userAttribution, language)
	artifacts := ExistingPaths(taskParse.FileArtifacts)
	reply := WithSentFiles(FinalReply(taskParse, nodesBySubagent), taskParse, language)
	// 三段回落：REWARD_CONFIG env → ~/.reward/config.json → 诊断模型 route
	// （reward_adapter.py:463 reward_config；22.10a 换掉空配置占位）
	config, err := RewardConfig(rewardModel)
	if err != nil {
		return nil, nil, err
	}
	result, runErr := engine.Run(task, artifacts, config, map[string]any{"txt_response": reply, "user_note": userAttribution})
	if runErr != nil {
		return nil, nil, runErr
	}
	payload, payloadErr := ToRewardPayload(result, language)
	if payloadErr != nil {
		return nil, nil, payloadErr
	}
	claims := 0
	if items, ok := result["sub_category_items"].([]any); ok {
		claims = len(items)
	}
	var warnings []any
	if meta, ok := result["meta"].(map[string]any); ok {
		warnings, _ = meta["warnings"].([]any)
	}
	meta := map[string]any{
		"engine":         "reward",
		"artifacts":      artifacts,
		"reply_chars":    len([]rune(reply)),
		"task_from_user": taskParse.UserRequest != "",
		"requirements":   len(taskParse.Requirements),
		"delivery_round": taskParse.DeliveryRound,
		"claims":         claims,
		"warnings":       warnings,
	}
	return payload, meta, nil
}
