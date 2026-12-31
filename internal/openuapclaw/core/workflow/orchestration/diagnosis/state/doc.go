// Package state 诊断工作流跨节点共享载体叶子子包（31.9 提取）。
//
// 提取原因：装配层落 diagnosis 根包且需 import intent/kbsearch 节点子包，
// 而节点子包消费 DiagnosisState/语义纯函数/WorkflowConfig/ProblemInput——
// 不提取则根↔子包双向 import 成环。本包为叶子：被根包（装配）与全部节点
// 子包 import，自身不 import 任何 orchestration 兄弟包。
//
// 文件目录：
//
//	state/
//	├── doc.go                      # 包文档
//	├── diagnosis_state.go          # DiagnosisState 强类型图状态 + 序列化唯一映射点（主 spec §3.9）
//	├── diagnosis_semantics.go      # 共享语义纯函数（NormalizeText/BuildQueryText/IsReady 等；ShouldRewrite 已退役——改写只留首轮+confirm 重入两触发点）
//	├── diagnosis_config.go         # WorkflowConfig 自有配置加载（diagnosis_workflow.yaml）
//	├── diagnosis_input.go          # ProblemInput 归一化结构 + 校验（spec §4.3；intent/runner 两侧消费）
//	├── diagnosis_pending.go        # DiagnosisPendingState runner 挂起态 + 专用键（31.10 拍板 5；唯一映射点同款）
//	├── diagnosis_semantics_send.go # ──────────────────────────── 枚举 ────────────────────────────
//	└── history_model_context.go    # History 共享件：History ↔ BaseMessage 转换 + 真实 SessionModelContext 装配
//
// 对应设计文档：docs/superpowers/specs/2026-12-01-domain31-31.9-graph-assembly-design.md §3
// （实施偏差：ProblemInput 因 intent 节点直消费随本批入叶子包，spec §3 原定留根包，收口批勘误）
package state
