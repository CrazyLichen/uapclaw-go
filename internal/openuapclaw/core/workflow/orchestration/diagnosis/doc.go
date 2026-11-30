// Package diagnosis 诊断工作流编排域（领域三十一 ProblemDiagnosisWorkflow）。
//
// 根包 internal/openuapclaw/core/workflow 是工作流引擎（Workflow/Pregel/组件）；
// 本包所在的 orchestration 目录承载各类型工作流的编排装配层，未来其他工作流
// 照此平铺（orchestration/<name>）。诊断工作流的三级链路（历史 KB→业务 KB→
// 诊断 Agent）+ 图内中断 + 越用越准的完整设计见
// docs/superpowers/specs/2026-11-26-ticket-workflow-design.md。
//
// 依赖方向（单向）：swarm/server → 本包 → core/workflow → swarm/schema。
// runner（31.10，swarm/server/runtime）与本包六节点（31.3-31.8）均为消费方。
//
// 文件目录：
//
//	diagnosis/
//	├── doc.go               # 包文档
//	├── intent_semantics.go    # IntentNode 纯函数（NormalizeText/BuildQueryText/IsReady）
//	├── component_funnel.go    # 组件归属三级漏斗（别名/embedding 近邻/MergeUserInput/漏斗③解析）
//	├── vision_extract.go      # VisionExtractor 视觉现象特征抽取（models.vision 直调+llmjson 修复链）
//	├── intent_node.go         # IntentNode 节点组件（挂起/恢复/轮数/固定模板中断卡）
//	├── diagnosis_input.go   # ProblemInput 归一化结构 + 校验（spec §4.3）
//	└── diagnosis_state.go   # DiagnosisState 强类型图状态 + 序列化唯一映射点（spec §3.9）
//
// 后续归属：31.2 判定纯函数（diagnosis_semantics.go）、31.3-31.8 六节点
// （intent/guidance/kbsearch/agent/confirm/settle_node）、31.9 图装配。
//
// 对应设计文档：docs/superpowers/specs/2026-11-26-ticket-workflow-design.md
// 本批 spec：docs/superpowers/specs/2026-11-29-domain31-31.1-diagnosis-foundation-design.md
package diagnosis
