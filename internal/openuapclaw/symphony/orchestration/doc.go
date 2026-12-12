// Package orchestration 提供 Symphony 能力图谱的版本化工件存储、批次级技能变更协调
// 与对外门面（16.2 技能图谱存储与操作）。
//
// 职责：
//   - artifacts.go：GraphArtifactStore 版本化工件存储（stage → activate 原子切版本、
//     mutation 幂等台账、disabled 能力过滤）
//   - mutations.go：变更纯函数层（请求归一化、幂等 journal、inventory 三类归属校验、
//     delta 计算、身份 hash、稳定序列化）
//   - mutation_service.go：GraphMutationCoordinator 变更协调器（校验 → 构建 → 原子发布）
//   - contracts.go：公开结果/进度契约（GraphArtifactStatus、CapabilityGraph 等；
//     GraphMutationDelta/Result 已在 16.1 迁入 models，偏差 D-16-1-a）
//   - graph/models.go：离线 Skill 图构建的数据契约（SkillGraph/GraphLookup/BuildManifest）
//   - graph_engine.go：SymphonyGraphEngine 门面（观测交互降级桩，⤴️16.10）
//
// 注入缝（spec §4，方案 A 拍板）：
//   - InventoryLoader / MatcherFactory / GraphPayloadBuilder 三函数缝：构建管线
//     （matcher、graph build）留 16.3 实装，16.2 测试注入 fake（偏差 D-16-2-d）
//   - 观测四方法（SubmitObservation/GetSnapshot/FlushObservations/Close）空桩，
//     16.10 落观测层后删桩回填（偏差 D-16-2-b）
//
// Python orchestration 目录下构建与编排本体不在本包（一一对文件原则）：
//   - graph/build.py、graph/candidates/、graph/matcher/ ⤴️16.3 构建管线
//   - planning/ ⤴️16.6 编排
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/ + openjiuwen/symphony/graph_engine.py
package orchestration
