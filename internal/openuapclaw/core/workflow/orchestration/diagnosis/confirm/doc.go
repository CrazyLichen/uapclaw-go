// Package confirm 诊断工作流 ConfirmNode 统一确认节点（领域 31 §3.7）。
//
// 三链路（history/business/agent）统一汇点：零 LLM 生成、零检索，职责 =
// transformer 统一取数 → 流式发方案段 → 标准中断挂起（工单模式由 runner
// 拦截不推卡）→ 恢复应答三层判定 → 条件边路由（confirmed→settle / 其余按
// ProposalSource 退回源节点）。产出与确认分离（决议 10），重放不重播长文。
//
// 文件目录：
//
//	confirm/
//	├── doc.go           # 包文档
//	├── inputs.go        # ConfirmInputs transformer 统一取数（深度序探测）
//	├── classify.go      # 三层确认判定（保留字/LLM 三态/兜底）
//	├── confirm_node.go  # ConfirmNode 组件执行体
//	├── router.go        # NewConfirmRouter 两行表条件边
//	└── confirm_state.go # confirmState confirm 节点私有态（spec 31.8 决议 14：判定结果与防重播标记
//
// 对应 Python 代码：无上游对应物（领域 31 自有设计，主 spec §3.1/§3.2）
package confirm
