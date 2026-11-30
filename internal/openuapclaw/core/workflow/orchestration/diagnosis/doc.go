// Package diagnosis 诊断工作流编排域（领域三十一 ProblemDiagnosisWorkflow）。
//
// 根包 internal/openuapclaw/core/workflow 是工作流引擎（Workflow/Pregel/组件）；
// 本包所在的 orchestration 目录承载各类型工作流的编排装配层，未来其他工作流
// 照此平铺（orchestration/<name>）。诊断工作流的三级链路（历史 KB→业务 KB→
// 诊断 Agent）+ 图内中断 + 越用越准的完整设计见
// docs/superpowers/specs/2026-11-26-ticket-workflow-design.md。
//
// 依赖方向（单向）：swarm/server → 本包 → core/workflow → swarm/schema。
// runner（31.10，swarm/server/runtime）与本包五节点（31.3-31.8）均为消费方。
//
// 子包布局（2026-11-30 用户拍板）：公共跨节点载体留根，节点专属文件进各自
// 子包——"归并自治"等节点边界决策获得编译期约束（guidance 不得 import intent
// 的漏斗归并，跨包引用必须显式）。31.5 起新节点各建子包
// （kbsearch/agent/confirm/settle）。
//
// 根包文件目录：
//
//	diagnosis/
//	├── doc.go                  # 包文档（域根：模块地图 + 子包索引）
//	├── diagnosis_state.go      # DiagnosisState 强类型图状态 + 序列化唯一映射点（spec §3.9）
//	├── diagnosis_input.go      # ProblemInput 归一化结构 + 校验（spec §4.3）
//	├── diagnosis_config.go     # WorkflowConfig 自有配置加载（diagnosis_workflow.yaml）
//	└── diagnosis_semantics.go # 共享语义纯函数（NormalizeText/BuildQueryText/IsReady/WorkflowInputsPassThrough）
//
// 子包：
//
//	diagnosis/intent/          # IntentNode 专属（节点/漏斗/视觉抽取；见其 doc.go）
//	diagnosis/guidance/        # 判别式引导纯方法层（渲染/LLM/schema 映射/引导归并；见其 doc.go）
//
// 后续归属：31.2 判定纯函数补入根 diagnosis_semantics（判方向/归属/单活跃）、
// 31.5-31.8 kbsearch/agent/confirm/settle 子包、31.9 图装配。
//
// 对应设计文档：docs/superpowers/specs/2026-11-26-ticket-workflow-design.md
// 本批 spec：docs/superpowers/specs/2026-11-29-domain31-31.1-diagnosis-foundation-design.md
package diagnosis
