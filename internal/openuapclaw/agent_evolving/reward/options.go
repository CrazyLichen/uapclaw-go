package reward

// RewardOptions 一次评分调用除任务与交付物之外的可选输入（options.py:12-37）；
// 每个字段都可缺省。
type RewardOptions struct {
	// TxtResponse agent 的最终文本回复（答案在回复里时被评分）（options.py:16）
	TxtResponse string
	// UserNote 用户对作品的要求（options.py:17）
	UserNote string
	// ProcessSignal 运行中遇到的环境错误与跨轮用户反馈；都会成为评分标准里的
	// 检查项，各归其关注维度（options.py:18-19）
	ProcessSignal string
	// RubricPath 保存评分标准的文件（options.py:20-22）
	RubricPath string
	// PreviousResult 同一任务的更早结果 JSON（options.py:23-24）
	PreviousResult map[string]any
	// Criteria 调用方给定的评分标准（批处理），按原样使用（options.py:25）
	Criteria []map[string]any
	// Log 每一步的日志行（options.py:26）
	Log func(string)
	// Warnings 进结果 warnings 的备注（options.py:27）
	Warnings []string
	// progress 本轮进度卡（progress.py:72 contextvar _current 的显式载体；
	// 偏差 D-22.10a-6：Python contextvar → Go 显式字段随 options 传递）
	progress *Progress
}

// ForRun 一次评分的私有副本：Log 恒可调用，Warnings 是阶段可追加的新列表
// （options.py:39-41）。
func (o *RewardOptions) ForRun() *RewardOptions {
	copied := *o
	if copied.Log == nil {
		copied.Log = Quiet
	}
	copied.Warnings = append([]string{}, o.Warnings...)
	return &copied
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Quiet 缺省日志：什么都不说（options.py:8-9）。
func Quiet(string) {}
