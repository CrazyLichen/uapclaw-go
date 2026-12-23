package attribution

// ──────────────────────────── 结构体 ────────────────────────────

// AttributionAgentRuntime 归因 agent 依赖的宿主运行时协议（agent.py:267
// Protocol）。工具层只经此接口访问节点池与台账；宿主可传 NodeBackedRuntime
// 或自带持久化的实现。
// 与 CompletionRuntime 的关系：收口判定所需的只读面由其承担，本协议扩展
// 出写面与检索渲染面。
type AttributionAgentRuntime interface {
	CompletionRuntime

	// Subjects 参与 subagent 身份列表
	Subjects() []*SubjectRef
	// SearchKeyword 全池关键词检索
	SearchKeyword(keyword string) map[string]any
	// RenderTrajectory 按 subagent 渲染轨迹（overview/summary 路由）
	RenderTrajectory(subagent string) map[string]any
	// RenderPartialTrajectory 渲染两端节点之间的片段
	RenderPartialTrajectory(fromID, toID string) map[string]any
	// RenderNodeDetail 单节点详情
	RenderNodeDetail(nodeID string) map[string]any
	// RenderNodeField 节点字段字符窗口
	RenderNodeField(nodeID, fieldName string, start, limit int) map[string]any
	// MarkSignalTopic 给信号标主题（skill/experience），返回 recorded/updated
	MarkSignalTopic(signalID, category string, skillKey *string, relation *string) string
	// MarkSignalInvalid 标记信号无效
	MarkSignalInvalid(signalID string) string
	// RecordRewardFailure 记录 reward 失败归因
	RecordRewardFailure(signalID string, entries []map[string]any) string
	// RecordSkillCause 记录技能成因
	RecordSkillCause(signalID string, entries []map[string]any) string
	// RecordExperienceCause 记录经验成因
	RecordExperienceCause(signalID string, entries []map[string]any) string
	// RecordArtifactImprovement 记录产物改进建议
	RecordArtifactImprovement(md string) string
	// RecordSkillEvolution 记录技能演进提案
	RecordSkillEvolution(key, md string, confidence float64) string
	// RecordExperienceEvolution 记录经验演化判定
	RecordExperienceEvolution(outcome string, suggestions []string) string
	// RecordTrajectorySummary 记录轨迹总结
	RecordTrajectorySummary(summary string) string
	// SkillKeys 本次轨迹使用过的技能键集合
	SkillKeys() map[string]bool
	// OnProgress 进度回调（写入后的宿主通知点）
	OnProgress()
	// SkillEvolutionEnabled 技能演化开关
	SkillEvolutionEnabled() bool
	// TtseAdviceEnabled 经验（TTSE）建议开关
	TtseAdviceEnabled() bool
	// ArtifactImprovementRequired 是否必须提交产物改进建议
	ArtifactImprovementRequired() bool
}
