//go:build integration

// Package workflow_diagnosis_graph 领域 31 · 31.9 三真实节点图装配全链集成。
//
// 跨子系统：swarm/server/kbadmin（NewIntegrationDomain 系统库域 + factory）+
// core/retrieval（GraphKB 真实 GraphRetriever + 双索引真实写入 + 编排层 rerank
// 真触发）+ core/workflow（根包 NewDiagnosisWorkflow 图装配 + pregel 引擎 +
// 条件边路由）+ core/session（NodeSession/interaction 挂起 + 跨 Invoke 恢复）。
// 网络边界替身（规则 7 允许）：embedding/rerank httptest 端点（env
// UAPCLAW_IT_EMBED_URL / UAPCLAW_IT_RERANK_URL 可覆盖为部署环境真实站点）、
// guidance LLM InvokeFn 脚本桩；其余全真实（SQLite 台账 + 向量库 + 真实
// Indexer/GraphRetriever + 真实图引擎挂起/恢复管线）。真模型套件 ⤴️31.12。
//
// 用例索引：I2/I3 intent 卡双形态恢复→单向命中确认出口；I4/I7 多向判别引导
// 多轮挂起恢复→改写→agent 出口；I5/I6/I9 chunk 无三元组无命中→scope 升级
// business→business 无果→agent 出口（全链冒烟）；I1 漏斗②聚合清单+描述向量
// 预计算+卡选项预排序。断线重弹依赖 runner history 层 ⤴️31.10（31.9 spec
// 计划 I8 顺延登记）。
package workflow_diagnosis_graph
