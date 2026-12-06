// Package guidance 诊断表象判别运行时（31.6b 刷新后职责）。
//
// 31.4 时期本包承载「判别式引导」双链路：GenerateQuestions（判别澄清问题卡）
// 与 MatchSymptom（表象认同判别）。31.5b 判定树（kbsearch.JudgeTree：根因×表象
// 二维）落地后，判别澄清问题卡被「表象选择卡 + confirm 循环」替代，
// GenerateQuestions 链路于 31.6b 按规则 8 删除（含 guidancePrompt/RenderCandidatesPrompt/
// ClampQuestions 与 guidance_zh.md 模板）；本包现仅承载 MatchSymptom——
// KBSearchNode 表象选择卡收到用户自由文本时，LLM 判别其是否认同某候选表象
// （同意→锁定表象走单表象流程；不同意→Extras 重查过滤循环）。
//
// invoke 为共用缝（构造期注入；真实 *llm.Model 由装配侧包一层传入，替身只落
// 注入缝）。31.6b 修订：NewGuidanceRuntime 回归纯文本 Invoke——原 questions
// StructuredJSON schema 属已删死链路，且会强制 MatchSymptom 输出变形（表象
// 自由文本判别恒失败）。
//
// 文件目录：
//
//	guidance/
//	├── doc.go               # 包文档
//	├── guidance.go          # GuidanceRuntime/MatchSymptom/parseMatchSymptom
//	└── guidance_merge.go   # MergeGuidanceAnswers（判别/表象卡应答归并，kbsearch 消费）
//
// 对应 Python 代码：无（Go 侧 31.4 新增域件）。
package guidance
