// Package orchestration 提供 Symphony 能力图谱的版本化工件存储、批次级技能变更协调
// 与对外门面（16.2 技能图谱存储与操作）。
//
// 职责：
//   - artifacts/：GraphArtifactStore 版本化工件存储（stage → activate 原子切版本、
//     mutation 幂等台账、disabled 能力过滤；子包以破 observation 导入环）
//   - helpers.go：与 artifacts 子包共享的轻量助手本地副本（Go 包边界）
//   - mutations.go：变更纯函数层（请求归一化、幂等 journal、inventory 三类归属校验、
//     delta 计算、身份 hash、稳定序列化）
//   - mutation_service.go：GraphMutationCoordinator 变更协调器（校验 → 构建 → 原子发布）
//   - contracts.go：公开进度契约（CapabilityGraph/OrchestrationPlan 等；GraphMutationDelta/Result
//     已在 16.1 迁入 models，偏差 D-16-1-a）
//   - graph/models.go：离线 Skill 图构建的数据契约（SkillGraph/GraphLookup/BuildManifest）
//   - service.go：OrchestrationService 真身（build 单飞互斥/快照短路/乐观发布/
//     进度派发器；plan 保持 D-16-2-c 转发 ⤴️16.6）
//   - config.go：OrchestrationConfig + SymphonyFlowConfig（一比一 config.py）
//   - service_plan.go：在线编排计划（service.py:238 plan 及模块级助手）
//   - planned_graph.go：公开编排计划的最小 JGF v2 投影（planned_graph.py）
//   - model/model.go：invoke_json/model_identity/使用上下文（model.py；因
//     graph/matcher → orchestration 导入环落为子包，语言层偏差已登记）
//
// graph_engine.go 已于 16.10 迁回 `internal/openuapclaw/symphony` 包根（对齐 Python
// symphony/graph_engine.py，回收偏差 D-16-2-h）；本包不再承载图引擎门面。
// 注入缝：InventoryLoader / MatcherFactory / SnapshotFactory / GraphPayloadBuilder 四函数缝
// 已随 16.3 实装；观测四方法已于 16.10 由真实 observation 包回填（D-16-2-b 回收）。
//
// Python orchestration 目录下编排本体不在本包（一一对文件原则）：
//   - planning/ ⤴️16.6 编排
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/
package orchestration
