// Package settle 提供诊断工作流沉淀节点（31.8 SettleNode）——"越用越准"闭环的
// 终点、唯一的系统库写入口：ConfirmNode 确认解决应答触发，按来源路径查表落库
// 历史库（案例文档 + 三元组边 + 排查检查点），使下一次同类问题的检索召回更准。
//
// 核心设计（spec 2026-12-16-domain31-31.8-settle-node-design.md）：
//   - 落库动作**表驱动**（scope+conclusion.Citations 查表，节点体零 if/else
//     路径分支；新增路径=加表项）；
//   - 轻判重删除（决议 2）：history 命中→hit_count+1；business/agent 直接入库，
//     "重复问题"信息聚合交给实体归一+边级去重；
//   - 摘要+三元组一次 LLM 调用五项输出（决议 6），排查凭据（31.6 起日志承载）不进归档不进抽取；
//   - 写入面=专用 extractor=nil 的 GraphKnowledgeBase 实例（绕 readonly/sealed
//     护栏直调，决议 1；护栏管 kb_admin 管理面，沉淀是设计内唯一合法写路径），
//     三元组经 GraphKnowledgeBase.AddTripleIndex 显式落边；
//   - 边级去重=(subject,predicate,object) 字段全等→hit_count+1；实体归一=
//     caption 近邻阈值归并（表象+根因双侧，决议 7）；
//   - abandon（未解决放弃）不进本节点（router 层职责），不沉淀不演进。
//
// 文件目录：
//
//	settle/
//	├── doc.go            # 包文档
//	├── settle_table.go   # 落库动作表（表驱动核心）
//	├── settle_compact.go # 沉淀正文组装（章节标签四段，与 QueryText 共用常量）
//	├── settle_extract.go # 摘要+三元组抽取编排（LLM 一次调用五项输出）
//	├── settle_dedup.go   # 实体归一+边级去重纯函数
//	├── settle_archive.go # AddDocuments+AddTripleIndex 归档执行（Deps 装配）
//	└── settle_node.go    # 组件本体（WorkflowComponent 基座）
//
// 对应 Python 代码：无上游（平台自有业务编排流，spec §6.2 声明）。
package settle
