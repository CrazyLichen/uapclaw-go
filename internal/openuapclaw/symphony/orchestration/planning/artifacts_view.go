package planning

// artifacts_view.go 规划层工件视图（偏差 D-16.6a-10：Python planning 与
// orchestration/artifacts.py 同包模块互引无环；Go 子包禁止反向导入根包，
// 故以本视图结构体承载 planning 消费面，orchestration 根在构造时转换。
// SkillByID 语义对齐 artifacts.py:36，与根包 GraphArtifacts.SkillByID 等价）。

// Artifacts 规划层工件视图。
type Artifacts struct {
	// GraphDirStr 图谱根目录
	GraphDirStr string
	// Skills 能力列表
	Skills []map[string]any
	// Graph 图谱（nodes/edges）
	Graph map[string]any
}

// NewArtifacts 构造视图（由 orchestration 根包转换调用）。
func NewArtifacts(graphDir string, skills []map[string]any, graph map[string]any) *Artifacts {
	if graph == nil {
		graph = map[string]any{}
	}
	return &Artifacts{GraphDirStr: graphDir, Skills: skills, Graph: graph}
}

// GraphDir 图谱根目录（对齐 Python artifacts.graph_dir 属性）。
func (a *Artifacts) GraphDir() string { return a.GraphDirStr }

// SkillByID id→能力字典（对齐 artifacts.py:36 skill_by_id；空 id 剔除）。
func (a *Artifacts) SkillByID() map[string]map[string]any {
	out := make(map[string]map[string]any, len(a.Skills))
	for _, item := range a.Skills {
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		out[id] = item
	}
	return out
}
