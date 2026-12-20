package planning

// models.go 编排规划数据模型（一比一对齐 models.py；Python dataclass frozen
// → Go 普通 struct，不可变约定靠调用方自律，见 spec 偏差 D-16.6a-3）。

// ArtifactRef 编排器可用的归一运行时产物（对齐 models.py:9 ArtifactRef）。
type ArtifactRef struct {
	// Name 产物名
	Name string
	// Type 产物类型（默认 unknown）
	Type string
	// Source 产物来源（默认 user_query）
	Source string
}

// Key 返回 (name,type) 产物键（对齐 models.py:18 key property）。
func (a *ArtifactRef) Key() [2]string {
	return [2]string{a.Name, a.Type}
}

// NewArtifactRef 构造产物引用（承载 Python dataclass 默认 type=unknown/source=user_query）。
func NewArtifactRef(name string) *ArtifactRef {
	return &ArtifactRef{Name: name, Type: "unknown", Source: "user_query"}
}

// ToDict 投影（对齐 models.py:21）。
func (a *ArtifactRef) ToDict() map[string]any {
	return map[string]any{"name": a.Name, "type": a.Type, "source": a.Source}
}

// PlanStep 候选编排计划中的一个技能调用步骤（对齐 models.py:25 PlanStep）。
type PlanStep struct {
	// SkillID 技能 ID
	SkillID string
	// Name 技能名
	Name string
	// Inputs 输入列表
	Inputs []map[string]any
	// Outputs 输出列表
	Outputs []map[string]any
	// CapabilityType 能力类型（默认 skill）
	CapabilityType string
	// MissingInputs 缺失输入
	MissingInputs []map[string]any
	// FilledInputs 已填充输入
	FilledInputs []map[string]any
}

// ToDict 投影（对齐 models.py:37，字段序照 Python）。
func (p *PlanStep) ToDict() map[string]any {
	return map[string]any{
		"skill_id":        p.SkillID,
		"capability_type": p.CapabilityType,
		"name":            p.Name,
		"inputs":          p.Inputs,
		"outputs":         p.Outputs,
		"missing_inputs":  p.MissingInputs,
		"filled_inputs":   p.FilledInputs,
	}
}

// OrchestrationPlan 候选技能编排计划（对齐 models.py:49 OrchestrationPlan）。
type OrchestrationPlan struct {
	// Steps 计划步骤
	Steps []*PlanStep
	// ProducedArtifacts 产出产物
	ProducedArtifacts []*ArtifactRef
	// MissingInputs 全局缺失输入
	MissingInputs []map[string]any
	// CanFeedEdges 依赖边
	CanFeedEdges []map[string]any
	// GoalScore 目标分
	GoalScore float64
	// EdgeConfidence 边置信度
	EdgeConfidence float64
	// ConsumedUserArtifacts 消费用户产物数
	ConsumedUserArtifacts int
	// Status 状态（ready/needs_input/no_plan）
	Status string
	// Reasons 排序理由
	Reasons []string
}

// ToDict 投影（对齐 models.py:63；goal_score/edge_confidence round 三位，
// stages 内联 plan_stages——Python models.py:64 延迟导入的 Go 同包直调）。
func (p *OrchestrationPlan) ToDict() map[string]any {
	steps := make([]map[string]any, 0, len(p.Steps))
	for index, step := range p.Steps {
		item := map[string]any{"step": index + 1}
		for key, value := range step.ToDict() {
			item[key] = value
		}
		steps = append(steps, item)
	}
	artifacts := make([]map[string]any, 0, len(p.ProducedArtifacts))
	for _, artifact := range p.ProducedArtifacts {
		artifacts = append(artifacts, artifact.ToDict())
	}
	return map[string]any{
		"status":                  p.Status,
		"goal_score":              round3(p.GoalScore),
		"edge_confidence":         round3(p.EdgeConfidence),
		"consumed_user_artifacts": p.ConsumedUserArtifacts,
		"stages":                  PlanStages(p.Steps, p.CanFeedEdges),
		"steps":                   steps,
		"produced_artifacts":      artifacts,
		"missing_inputs":          p.MissingInputs,
		"can_feed_edges":          p.CanFeedEdges,
		"reasons":                 p.Reasons,
	}
}

// SearchState 内部前向搜索状态（对齐 models.py:82 SearchState）。
type SearchState struct {
	// SkillIDs 已选技能序列
	SkillIDs []string
	// Edges 已选边索引序列（对 canFeedEdges 下标）
	Edges []int
	// ScoreReasons 打分理由
	ScoreReasons []string
}
