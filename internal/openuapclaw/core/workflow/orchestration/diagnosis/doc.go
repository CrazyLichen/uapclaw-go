// Package diagnosis 诊断工作流编排域（领域三十一 ProblemDiagnosisWorkflow）。
//
// 根包 internal/openuapclaw/core/workflow 是工作流引擎（Workflow/Pregel/组件）；
// 本包所在的 orchestration 目录承载各类型工作流的编排装配层，未来其他工作流
// 照此平铺（orchestration/<name>）。诊断工作流的三级链路（历史 KB→业务 KB→
// 诊断 Agent）+ 图内中断 + 越用越准的完整设计见
// docs/superpowers/specs/2026-11-26-ticket-workflow-design.md。
//
// 依赖方向（单向，31.9 起）：swarm/server → diagnosis(根,图装配) →
// intent / kbsearch → diagnosis/state（叶子）；根 → state。
// runner（31.10，swarm/server/runtime）消费根包装配门面。
//
// 子包布局（2026-12-01 31.9 提取）：跨节点共享载体（状态/语义纯函数/配置/
// 输入归一化）收进叶子子包 diagnosis/state——根包装配需 import intent/kbsearch，
// 不提取则根↔子包双向 import 成环。节点专属文件仍在各自子包。
//
// 根包文件目录：
//
//	diagnosis/
//	├── doc.go                  # 包文档（域根：模块地图 + 子包索引）
//	├── graph_assembly.go       # NewDiagnosisWorkflow 三节点图装配（31.9）
//	└── graph_router.go        # 条件边 router（表驱动 + 缺位动作边界出口）
//
// 子包：
//
//	diagnosis/state/           # 跨节点共享载体叶子包（DiagnosisState/语义纯函数/
//	                           # WorkflowConfig/ProblemInput；见其 doc.go）
//	diagnosis/intent/          # IntentNode 专属（节点/漏斗/视觉抽取；见其 doc.go）
//	diagnosis/guidance/        # 判别式引导纯方法层（渲染/LLM/schema 映射/引导归并；见其 doc.go）
//	diagnosis/kbsearch/        # History/Business 双检索节点（方向判定/引用/改写闩锁；见其 doc.go）
//	diagnosis/confirm/         # ConfirmNode 统一确认节点（三层判定/结论呈现防重播；见其 doc.go）
//	diagnosis/settle/          # SettleNode 沉淀节点（表驱动落库/抽取/归一去重；见其 doc.go）
//
// 后续归属：31.6 AgentNode 节点子包（实施时入图，装配处注释占位解除）；
// 31.10 runner 信箱层（send 输入形态判定 ClassifySendInput / pending 优先
// 恢复寻址复用 interrupt.MatchAnswers）。
//
// 对应设计文档：docs/superpowers/specs/2026-11-26-ticket-workflow-design.md
// 本批 spec：docs/superpowers/specs/2026-12-01-domain31-31.9-graph-assembly-design.md
package diagnosis
