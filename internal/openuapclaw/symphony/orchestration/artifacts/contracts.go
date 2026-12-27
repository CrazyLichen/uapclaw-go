package artifacts

// ──────────────────────────── 结构体 ────────────────────────────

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
