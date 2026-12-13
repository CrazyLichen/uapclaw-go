package tree

// types.go 对齐 types.py：子树构建工作项与子节点分组包装。

// ──────────────────────────── 结构体 ────────────────────────────

// QueuedNode 待构建子树工作项（对齐 QueuedNode frozen dataclass）。
type QueuedNode struct {
	// Node 目标节点
	Node *TreeNode
	// Skills 挂到该子树的技能 dict 列表
	Skills []map[string]any
	// Depth 深度
	Depth int
	// ParentContext 父上下文（可为 nil）
	ParentContext map[string]any
}

// ChildGroup 子节点与挂载技能的可变包装（对齐 ChildGroup dataclass）。
type ChildGroup struct {
	// Node 子节点
	Node *TreeNode
	// Skills 挂在该子节点下的技能 dict 列表
	Skills []map[string]any
	// ConfiguredChildren 配置驱动的子节点（可为 nil）
	ConfiguredChildren map[string]map[string]any
}
