package orchestration

import "fmt"

// ──────────────────────────── 结构体 ────────────────────────────

// ProgressCallback 进度回调（对齐 graph_engine.py:23；Go 由 orchestration 持有以避免包环）。
type ProgressCallback func(OrchestrationProgress) any

// GraphArtifactStatus 版本化能力图谱工件的当前状态。
// 对齐 orchestration/contracts.py:11
type GraphArtifactStatus struct {
	// Exists 工件是否存在
	Exists bool `json:"exists"`
	// Fresh 内容是否与期望快照一致
	Fresh bool `json:"fresh"`
	// Version 当前版本
	Version string `json:"version,omitempty"`
	// GeneratedAt 生成时间
	GeneratedAt string `json:"generated_at,omitempty"`
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version,omitempty"`
	// Building 是否正在构建
	Building bool `json:"building,omitempty"`
}

// GraphBuildResult 发布能力图谱工件的结果。
// 对齐 orchestration/contracts.py:22
type GraphBuildResult struct {
	// Version 版本标识
	Version string
	// GraphPath 图谱工件路径
	GraphPath string
	// GeneratedAt 生成时间
	GeneratedAt string
}

// CapabilityGraph 能力图谱工件的公开 map 兼容视图。
// 对齐 orchestration/contracts.py:57
type CapabilityGraph map[string]any

// OrchestrationPlan 在线编排结果的公开 map 兼容视图。
// 对齐 orchestration/contracts.py:67
type OrchestrationPlan map[string]any

// OrchestrationProgress 类型化进度事件，保持与 dict 回调兼容。
// 对齐 orchestration/contracts.py:77
type OrchestrationProgress map[string]any

// ──────────────────────────── 导出函数 ────────────────────────────

// ToDict 返回图谱副本（CapabilityGraph.to_dict）
func (g CapabilityGraph) ToDict() map[string]any {
	out := make(map[string]any, len(g))
	for k, v := range g {
		out[k] = v
	}
	return out
}

// ToDict 返回编排结果副本（OrchestrationPlan.to_dict）
func (p OrchestrationPlan) ToDict() map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

// NewOrchestrationProgress 构造进度事件（OrchestrationProgress.__init__）
func NewOrchestrationProgress(event string, details map[string]any) OrchestrationProgress {
	p := OrchestrationProgress{"event": event}
	for k, v := range details {
		p[k] = v
	}
	return p
}

// Event 返回事件名（OrchestrationProgress.event）
func (p OrchestrationProgress) Event() (string, error) {
	event, ok := p["event"]
	if !ok {
		return "", fmt.Errorf("orchestration progress: 缺少 event 键")
	}
	s, ok := event.(string)
	if !ok {
		return "", fmt.Errorf("orchestration progress: event 必须为字符串")
	}
	return s, nil
}

// Details 返回除 event 外的全部字段（OrchestrationProgress.details）
func (p OrchestrationProgress) Details() map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		if k != "event" {
			out[k] = v
		}
	}
	return out
}
