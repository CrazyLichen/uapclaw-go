// Package symphony 是 Symphony 能力图谱域的顶层门面：组装 orchestration
// 服务与图引擎，对齐 openjiuwen/symphony/runtime.py（16.6a 批二前置件）。
//
// 子包分工：
//
//	symphony/
//	├── doc.go         # 包文档
//	├── runtime.go     # 顶层 SymphonyRuntime 组合器（runtime.py 一比一对齐）
//	├── graph_engine.go # SymphonyGraphEngine 图谱生命周期门面（graph_engine.py 对齐）
//	├── agent/         # agent 层 SDK（技能检索工具箱）
//	├── discovery/     # 结构化 live Skill 发现面
//	├── flow/          # flow 数据模型与能力包渲染
//	├── interfaces/    # 算法层最小抽象边界
//	├── models/        # 全领域公共数据契约
//	├── observation/   # 观测域（稳定边身份与静态图谱索引）
//	├── orchestration/ # 版本化工件存储、批次级技能变更协调与对外门面
//	├── retrieval/     # 检索域
//	└── shared/        # 公共助手层（脱敏/命名/计时/渲染降级/存储）
//
// 对应 Python 代码：openjiuwen/symphony/。
package symphony
