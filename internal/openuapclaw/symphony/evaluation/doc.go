// Package evaluation 提供 Symphony 技能能力评估（质量度量层）。
//
// 本包一比一移植 openjiuwen/symphony/evaluation/：对能力指纹与调用方提供的
// 执行轨迹（EvaluationCase）运行内置指标评估器，产出可独立解读的
// MetricResult 与按能力聚合的 QualityResult。套件本身不执行被评能力、
// 不计算综合分、不做准入裁决（Python docstring 语义）。
//
// 设计要点：
//   - Evaluator 接口采用单接口同步签名（方案 A，偏差 D-16-9-1：Python
//     sync/awaitable 双形态退役，Go 无 awaitable 概念，取消经 ctx 传递）。
//   - BaseEvaluator/LLMJudgeEvaluator/TraceEvaluator 以嵌入 struct 复刻
//     Python 继承链；LLMJudgeEvaluator 的 LLM 判分为 opt-in（llm_enabled）。
//   - fail-soft 三层：评估器执行失败 → error 结果；LLM 契约失败 → 带
//     previous_invalid_output 修复重试一次；入参/配置错误返回 exception 错误。
//   - 脱敏边界：敏感键/敏感文本脱敏；call_id/case_id 转为 sha256 证据引用。
//   - 未接线预留：traces 轨迹装配与日期窗口过滤对齐上游现状（远端已核实
//     全链无人传 traces），预留缝 ⤴️16.10 观测落地时接线。
//
// 文件目录：
//
//	evaluation/
//	├── doc.go        # 包文档
//	├── base.go       # 契约层（Evaluator 接口/EvaluationContext/BaseEvaluator/
//	│                 #   LLMJudgeEvaluator/脱敏/LLM 提示词与响应契约校验）
//	├── evaluators.go # 9 个内置评估器（确定性 3 + 语义 LLM 6）与延迟统计
//	└── suite.go      # EvaluationSuite（注册/缓存签名/窗口/聚合）、EvaluationWindow
//
// 对应 Python 代码：openjiuwen/symphony/evaluation/
package evaluation
