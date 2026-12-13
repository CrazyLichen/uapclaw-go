package evalerrors

// EvaluationInfrastructureError 评估器无法为用例取得可信评分。
// Python: evaluator/errors.py EvaluationInfrastructureError。
type EvaluationInfrastructureError struct {
	// Msg 错误消息
	Msg string
}

// Error 实现 error 接口。
func (e *EvaluationInfrastructureError) Error() string { return e.Msg }

// ──────────────────────────── 全局变量 ────────────────────────────
// 编译期兜底：真身满足 error 接口。
var _ error = (*EvaluationInfrastructureError)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewEvaluationInfrastructureError 构造评估基础设施错误。
// Python: errors.py EvaluationInfrastructureError(msg)。
func NewEvaluationInfrastructureError(msg string) *EvaluationInfrastructureError {
	return &EvaluationInfrastructureError{Msg: msg}
}
