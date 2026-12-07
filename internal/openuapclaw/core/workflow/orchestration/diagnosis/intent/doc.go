// Package intent IntentNode 专属子包（诊断工作流节点子包化 2026-11-30）。
//
// 职责：数据接收——入口归一化（ProblemInput 契约）+ 状态装载 + 附件视觉抽取
// （spec 31.3 §1-6）。2026-12-06 收窄勘误：组件归属三级漏斗/组件卡/恢复归并
// 整体退役（用户拍板——节点不做组件判定，首跑即就绪流向 kbsearch）；组件概念
// 在链上只剩 settle 的 LLM 抽取（case metadata component 键）。
// 共享载体（DiagnosisState/NormalizeText/IsReady 等）从根包 diagnosis 引入。
//
// 文件目录：
//
//	intent/
//	├── doc.go                         # 包文档
//	├── intent_log.go                  # logComponent 常量（根包同名常量的子包副本）
//	├── intent_node.go                 # IntentNode 节点组件（装载/特征归集/saveState；无挂起路径）
//	└── vision_extract.go              # VisionExtractor 视觉现象特征抽取（models.vision 直调+llmjson 修复链）
//
// 对应设计文档：docs/superpowers/specs/2026-11-29-domain31-31.3-intent-node-design.md
package intent
