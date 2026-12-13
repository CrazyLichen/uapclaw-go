package shared

// rich 渲染降级桩（对齐 shared/rich_compat.py 87 行）。
//
// 偏差 D-16-1-c：Python 为条件双分支（rich 已安装 → 真渲染；ModuleNotFoundError →
// 全静默 no-op 空壳）。Go 无 rich、无 ImportError 运行时分支，故恒实现 no-op 分支。
// 消费点全部位于 16.5 taxonomy 构建链；回收条件：16.5 落地时拍板是否补 Go 进度渲染。

// RichConsole 终端渲染降级桩（rich Console 的 no-op 等价）
type RichConsole struct{}

// Print 静默输出（对齐 Console.print 的 no-op 分支）
func (RichConsole) Print(args ...any) {}

// RichPanel 面板降级桩（rich Panel 的 no-op 等价）
type RichPanel struct {
	// Renderable 被包裹的渲染对象
	Renderable any
}

// RichProgress 进度条降级桩（rich Progress 的 no-op 等价）
type RichProgress struct {
	nextTaskID int
}

// AddTask 添加任务并返回递增 ID（对齐 Progress.add_task）
func (p *RichProgress) AddTask(args ...any) int {
	id := p.nextTaskID
	p.nextTaskID++
	return id
}

// Update 更新任务（对齐 Progress.update 的 no-op 分支）
func (p *RichProgress) Update(args ...any) {}

// RichTree 树形渲染降级桩（rich Tree 的 no-op 等价，保留结构语义）
type RichTree struct {
	// Label 树标签
	Label string
	// Children 子节点
	Children []*RichTree
}

// rich 列族降级桩（SpinnerColumn/TextColumn/BarColumn/TaskProgressColumn 的 no-op 等价）
type (
	// RichSpinnerColumn 进度旋转列桩
	RichSpinnerColumn struct{}
	// RichTextColumn 文本列桩
	RichTextColumn struct{}
	// RichBarColumn 进度条列桩
	RichBarColumn struct{}
	// RichTaskProgressColumn 任务进度列桩
	RichTaskProgressColumn struct{}
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewRichPanel 构造（对齐 Panel.__init__）
func NewRichPanel(renderable any) *RichPanel { return &RichPanel{Renderable: renderable} }

// Fit 构造适配面板（对齐 Panel.fit classmethod）
func Fit(renderable any) *RichPanel { return NewRichPanel(renderable) }

// NewRichTree 构造（对齐 RichTree.__init__）
func NewRichTree(label string, args ...any) *RichTree { return &RichTree{Label: label} }

// Add 添加子节点并返回该子节点（对齐 RichTree.add）
func (t *RichTree) Add(label string, args ...any) *RichTree {
	child := NewRichTree(label, args...)
	t.Children = append(t.Children, child)
	return child
}
